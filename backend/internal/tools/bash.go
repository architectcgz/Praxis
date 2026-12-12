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
	"praxis/internal/platform"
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
      "description": "脚本起始工作目录，可以是绝对路径或相对于项目根目录的路径"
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

// BashLimits 定义 bash 工具的超时、命令长度、子进程退出等待与内联输出上限。
type BashLimits struct {
	DefaultTimeoutSeconds int
	MaxTimeoutSeconds     int
	MaxCommandBytes       int
	ExitWait              time.Duration
	InlineResultBytes     int
}

type bashArguments struct {
	Command string   `json:"command"`
	Path    string   `json:"path"`
	Timeout *float64 `json:"timeout"`
}

// NewBash 构造仅主代理可用的项目目录本地命令执行工具（不提供操作系统级进程沙箱）。
func NewBash(shell string, limits BashLimits) Tool {
	return Function[bashArguments]{
		Name:             ToolNameBash,
		Role:             core.AgentRolePrimary,
		InitiallyExposed: true,
		Description: "在已授权的项目目录内执行 Bash 命令或多行脚本，返回合并后的 stdout 和 stderr。" +
			"输入 command，可选 path 和 timeout（秒）；相对 path 按项目根目录解析。" +
			"仅校验起始工作目录位于项目内，不提供操作系统级进程沙箱，只在用户显式授权或审批通过时执行。" +
			fmt.Sprintf(
				"输出或编码结果超过 %d 字节时，将完整正文写入当前会话临时文件并返回 outputFile 与 size，可用 read_file 分段读取。",
				limits.InlineResultBytes,
			) +
			"脚本受当前执行的取消和超时控制；不适合启动长期后台进程。",
		InputSchema: json.RawMessage(fmt.Sprintf(
			bashInputSchema,
			limits.MaxCommandBytes,
			limits.MaxTimeoutSeconds,
			limits.DefaultTimeoutSeconds,
		)),
		DefaultArguments: func() bashArguments {
			return bashArguments{
				Path:    ".",
				Timeout: new(float64(limits.DefaultTimeoutSeconds)),
			}
		},
		PrepareArguments: func(args bashArguments, env Environment) (bashArguments, error) {
			if strings.TrimSpace(args.Command) == "" {
				return args, invalidToolCallError("command", "required", errors.New("bash requires command"))
			}
			if strings.ContainsRune(args.Command, '\x00') {
				return args, invalidToolCallError(
					"command",
					"invalid",
					errors.New("bash command must not contain NUL bytes"),
				)
			}
			if len(args.Command) > limits.MaxCommandBytes {
				return args, invalidToolCallError(
					"command",
					"invalid",
					fmt.Errorf("bash command must not exceed %d UTF-8 bytes", limits.MaxCommandBytes),
				)
			}
			if args.Timeout == nil || *args.Timeout <= 0 || *args.Timeout > float64(limits.MaxTimeoutSeconds) {
				return args, invalidToolCallError(
					"timeout",
					"invalid",
					fmt.Errorf("bash timeout must be > 0 and <= %d seconds", limits.MaxTimeoutSeconds),
				)
			}
			if strings.TrimSpace(args.Path) == "" {
				args.Path = "."
			}
			normalizedPath, err := normalizePathInRoot(env.ProjectPath, args.Path)
			if err != nil {
				return args, classifyPathError("path", err)
			}
			args.Path = normalizedPath
			return args, nil
		},
		Execute: func(ctx context.Context, args bashArguments, env Environment) (ToolResult, error) {
			return runBash(ctx, args, env, shell, limits)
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

// runBash 在项目目录内执行 Bash，超过内联上限的合并输出流式转存至当前会话私有临时文件。
func runBash(
	ctx context.Context,
	args bashArguments,
	env Environment,
	shell string,
	limits BashLimits,
) (ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	if shell == "" {
		return ToolResult{}, toolExecutionFailedError(errors.New("bash executable is not available"))
	}
	if info, err := os.Stat(shell); err != nil || !info.Mode().IsRegular() {
		return ToolResult{}, toolExecutionFailedError(errors.New("bash executable is not available"))
	}
	realWorkdir, err := platform.ResolveInRoot(env.ProjectPath, args.Path)
	if err != nil {
		return ToolResult{}, classifyPathError("path", err)
	}
	if _, err := platform.LstatDir(realWorkdir); err != nil {
		return ToolResult{}, classifyPathError("path", err)
	}

	runCtx, cancel := context.WithTimeoutCause(
		ctx,
		time.Duration(*args.Timeout*float64(time.Second)),
		errBashTimedOut,
	)
	defer cancel()

	command := exec.CommandContext(runCtx, shell, "--noprofile", "--norc", "-c", args.Command)
	command.Dir = realWorkdir
	command.WaitDelay = limits.ExitWait

	writer := newSpillWriter(env.OutputDirectory, limits.InlineResultBytes)
	command.Stdout = writer
	command.Stderr = writer

	runErr := command.Run()
	content, file, saveErr := writer.Finish()
	if saveErr != nil {
		result := NewToolFailure(
			core.Failure{Code: string(core.ErrToolOutputSaveFailed)},
			"The command has already run, but saving its output failed. "+
				"Do not rerun the command solely to recover its output.",
		)
		result.SideEffect = true
		return result, core.NewError(core.ErrToolOutputSaveFailed, nil, saveErr)
	}
	if ctx.Err() != nil {
		if file.Path != "" {
			_ = os.Remove(file.Path)
		}
		return ToolResult{}, ctx.Err()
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
				return ToolResult{}, toolExecutionFailedError(fmt.Errorf("start bash: %w", runErr))
			}
			// 非零退出码属于正常交付结果，不作为工具系统错误码。
			output.ExitCode = new(exitErr.ExitCode())
		} else {
			output.ExitCode = new(0)
		}
	}

	encoded, err := encodeBashOutput(output, env.OutputDirectory, limits.InlineResultBytes)
	if err != nil {
		if file.Path != "" {
			_ = os.Remove(file.Path)
		}
		result := NewToolFailure(
			core.Failure{Code: string(core.ErrToolOutputSaveFailed)},
			"The command has already run, but saving its result failed. "+
				"Do not rerun the command solely to recover its output.",
		)
		result.SideEffect = true
		return result, core.NewError(core.ErrToolOutputSaveFailed, nil, err)
	}
	if timedOut {
		return ToolResult{
			Text:       string(encoded),
			Error:      &core.Failure{Code: string(core.ErrToolTimeout)},
			SideEffect: true,
		}, nil
	}
	result := NewToolSuccess(string(encoded))
	result.SideEffect = true
	return result, nil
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
