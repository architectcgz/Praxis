package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"praxis/core"
)

var errBashTimedOut = errors.New("bash command timed out")

const bashInputSchema = `{
  "type": "object",
  "properties": {
    "command": {
      "type": "string",
      "minLength": 1,
      "maxLength": %[1]d,
      "description": "要执行的 Bash 命令或多行脚本；maxLength 按字符计，实际 UTF-8 输入不得超过 %[1]d 字节"
    },
    "path": {
      "type": "string",
      "description": "脚本起始工作目录，可以是任意本地绝对路径或相对于当前项目根目录的路径；省略时使用项目根目录"
    },
    "timeout": {
      "type": "number",
      "exclusiveMinimum": 0,
      "maximum": %[2]d,
      "description": "超时时间，单位为秒；省略时为 %[3]d 秒，最长 %[2]d 秒"
    }
  },
  "required": ["command"],
  "additionalProperties": false
}`

const (
	bashDefaultTimeoutSeconds = 120
	bashMaxTimeoutSeconds     = 600
	bashMaxCommandBytes       = 128 * 1024
	bashExitWait              = time.Second
)

type bashArguments struct {
	Command string   `json:"command"`
	Path    string   `json:"path"`
	Timeout *float64 `json:"timeout"`
}

// NewBash 构造仅主代理可用的本地命令执行工具（不限制路径且不提供操作系统级进程沙箱）。
func NewBash(shell string) Tool {
	return Function[bashArguments]{
		Name:             ToolNameBash,
		Role:             core.AgentRolePrimary,
		InitiallyExposed: true,
		Description: "仅用于执行构建、检查、git 或专用工具无法覆盖的本地 Bash 命令与脚本，返回合并后的 stdout 和 stderr；" +
			"搜索文件内容请优先使用 search_files，读取文件请优先使用 read_file，修改文件请优先使用 apply_patch。" +
			"输入 command，可选 path 和 timeout（秒）；相对 path 按项目根目录解析，也支持任意本机绝对路径。" +
			"不限制路径且不提供操作系统级进程沙箱，只在用户显式授权或审批通过时执行。" +
			fmt.Sprintf(
				"输出或编码结果超过 %d 字节时，将完整正文写入当前会话临时文件并返回 outputFile 与 size，可用 read_file 分段读取。",
				InlineResultBytes,
			) +
			"脚本受当前执行的取消和超时控制；不适合启动长期后台进程。",
		InputSchema: json.RawMessage(fmt.Sprintf(
			bashInputSchema,
			bashMaxCommandBytes,
			bashMaxTimeoutSeconds,
			bashDefaultTimeoutSeconds,
		)),
		DefaultArguments: func() bashArguments {
			return bashArguments{
				Path:    ".",
				Timeout: new(float64(bashDefaultTimeoutSeconds)),
			}
		},
		PrepareArguments: func(args bashArguments, env Environment) (bashArguments, *CallError) {
			if strings.TrimSpace(args.Command) == "" {
				return args, invalidToolCallError("command", "required", "bash requires command.", nil)
			}
			if strings.ContainsRune(args.Command, '\x00') {
				return args, invalidToolCallError(
					"command",
					"invalid",
					"bash command must not contain NUL bytes.",
					nil,
				)
			}
			if len(args.Command) > bashMaxCommandBytes {
				return args, invalidToolCallError(
					"command",
					"invalid",
					fmt.Sprintf("bash command must not exceed %d UTF-8 bytes.", bashMaxCommandBytes),
					nil,
				)
			}
			if args.Timeout == nil || *args.Timeout <= 0 || *args.Timeout > float64(bashMaxTimeoutSeconds) {
				return args, invalidToolCallError(
					"timeout",
					"invalid",
					fmt.Sprintf("bash timeout must be > 0 and <= %d seconds.", bashMaxTimeoutSeconds),
					nil,
				)
			}
			// 可选起始工作目录：省略时默认当前项目根目录，纯词法规范化为绝对路径并冻结供审批展示与执行。
			normalizedPath, pathErr := preparePath(env.ProjectPath, args.Path, true)
			if pathErr != nil {
				return args, pathErr
			}
			args.Path = normalizedPath
			return args, nil
		},
		Execute: func(ctx context.Context, args bashArguments, env Environment) ToolResult {
			return runBash(ctx, args, env, shell)
		},
	}
}

type bashOutput struct {
	Output     string `json:"output,omitempty"`
	OutputFile string `json:"outputFile,omitempty"`
	Size       int64  `json:"size,omitzero"`
	Message    string `json:"message,omitempty"`
	ExitCode   *int   `json:"exitCode"`
	TimedOut   bool   `json:"timedOut,omitzero"`
}

// runBash 在指定工作目录执行 Bash，超过内联上限的合并输出流式转存至当前会话私有临时文件。
func runBash(
	ctx context.Context,
	args bashArguments,
	env Environment,
	shell string,
) ToolResult {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	if shell == "" {
		return toolExecutionFailedResult(
			"Bash executable is not available.",
			errors.New("bash executable is not available"),
		)
	}
	if info, err := os.Stat(shell); err != nil || !info.Mode().IsRegular() {
		cause := err
		if cause == nil {
			cause = errors.New("bash executable is not a regular file")
		}
		return toolExecutionFailedResult("Bash executable is not available.", cause)
	}
	// 执行前实检起始工作目录存在且为目录。
	if _, pathErr := statTarget(args.Path, pathKindDir); pathErr != nil {
		return pathErr.Result()
	}

	runCtx, cancel := context.WithTimeoutCause(
		ctx,
		time.Duration(*args.Timeout*float64(time.Second)),
		errBashTimedOut,
	)
	defer cancel()

	command := exec.CommandContext(runCtx, shell, "--noprofile", "--norc", "-c", args.Command)
	command.Dir = args.Path
	command.WaitDelay = bashExitWait

	writer := newSpillWriter(env.OutputDirectory, InlineResultBytes)
	command.Stdout = writer
	command.Stderr = writer

	runErr := command.Run()
	content, file, saveErr := writer.Finish()
	if saveErr != nil {
		return newOutputSaveFailedResult(saveErr)
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		if file.Path != "" {
			_ = os.Remove(file.Path)
		}
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}

	timedOut := runErr != nil && errors.Is(context.Cause(runCtx), errBashTimedOut)
	output := bashOutput{
		Output:     content,
		OutputFile: file.Path,
		Size:       file.Size,
		TimedOut:   timedOut,
	}
	if file.Path != "" {
		output.Message = spillOutputNotice
	}
	if !timedOut {
		if runErr != nil {
			exitErr, ok := errors.AsType[*exec.ExitError](runErr)
			if !ok {
				if file.Path != "" {
					_ = os.Remove(file.Path)
				}
				return toolExecutionFailedResult(
					"Failed to start the bash process.",
					fmt.Errorf("start bash: %w", runErr),
				)
			}
			// 非零退出码属于正常交付结果，不作为工具系统错误码。
			output.ExitCode = new(exitErr.ExitCode())
		} else {
			output.ExitCode = new(0)
		}
	}

	encoded, err := encodeBashOutput(output, env.OutputDirectory, InlineResultBytes)
	if err != nil {
		if file.Path != "" {
			_ = os.Remove(file.Path)
		}
		return newOutputSaveFailedResult(err)
	}
	if timedOut {
		return ToolResult{
			Text:  string(encoded),
			Error: &core.Failure{Code: string(core.ErrToolTimeout)},
			Cause: errBashTimedOut,
		}
	}
	return NewToolSuccess(string(encoded))
}

func encodeBashOutput(output bashOutput, directory string, inlineBytes int) ([]byte, error) {
	encoded, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	if len(encoded) <= inlineBytes || output.OutputFile != "" {
		return encoded, nil
	}
	// JSON 转义可能导致原本未超限的正文编码后超过内联上限，此时仍完整落盘转存。
	file, err := saveSpillFile(directory, output.Output)
	if err != nil {
		return nil, err
	}
	output.Output = ""
	output.OutputFile = file.Path
	output.Size = file.Size
	output.Message = spillOutputNotice
	return json.Marshal(output)
}
