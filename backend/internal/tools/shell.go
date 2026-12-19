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

var (
	errBashTimedOut       = errors.New("bash command timed out")
	errPowerShellTimedOut = errors.New("powershell command timed out")
)

const shellInputSchema = `{
  "type": "object",
  "properties": {
    "command": {
      "type": "string",
      "minLength": 1,
      "maxLength": %[1]d,
      "description": "%[4]s"
    },
    "path": {
      "type": "string",
      "description": "Working directory (absolute or relative to the active working directory); defaults to the current working directory"
    },
    "timeout": {
      "type": "number",
      "exclusiveMinimum": 0,
      "maximum": %[2]d,
      "description": "Timeout in seconds; defaults to %[3]d and allows up to %[2]d"
    }
  },
  "required": ["command"],
  "additionalProperties": false
}`

const (
	shellDefaultTimeoutSeconds = 120
	shellMaxTimeoutSeconds     = 600
	bashMaxCommandBytes        = 128 * 1024
	// PowerShell 直接经 CreateProcessW 传递 -Command 参数，受 Windows 32K 命令行上限约束。
	powerShellMaxCommandBytes = 24 * 1024
	shellExitWait             = time.Second
)

// PowerShellEdition 区分宿主机探测到的 PowerShell 形态，用于生成精准语法与编码提示。
type PowerShellEdition uint8

const (
	// PowerShellDesktop 表示 Windows 系统自带的 Windows PowerShell 5.1（powershell.exe）。
	PowerShellDesktop PowerShellEdition = iota + 1
	// PowerShellCore 表示 PowerShell 7+（pwsh）。
	PowerShellCore
)

// PowerShellSpec 描述启动期探测到的 PowerShell 可执行文件路径与版本形态。
type PowerShellSpec struct {
	Path    string
	Edition PowerShellEdition
}

type shellArguments struct {
	Command string   `json:"command"`
	Path    string   `json:"path"`
	Timeout *float64 `json:"timeout"`
}

type shellRunnerSpec struct {
	toolName           string
	displayName        string
	executable         string
	maxCommandBytes    int
	commandFieldDesc   string
	description        string
	exposeInitially    bool
	timeoutErr         error
	buildCommand       func(ctx context.Context, executable, script string) *exec.Cmd
	unavailableMessage string
	startFailedMessage string
}

// NewBash 构造仅主代理可用的本地 Bash 命令执行工具（不限制路径且不提供操作系统级进程沙箱）。
func NewBash(shell string) Tool {
	return newShellTool(shellRunnerSpec{
		toolName:        ToolNameBash,
		displayName:     "bash",
		executable:      shell,
		maxCommandBytes: bashMaxCommandBytes,
		commandFieldDesc: fmt.Sprintf(
			"Bash command or script to run; maxLength is in chars, UTF-8 input must not exceed %d bytes",
			bashMaxCommandBytes,
		),
		description: "Run local Bash commands or scripts only for builds, checks, git, or tasks without a " +
			"dedicated tool; returns combined stdout and stderr. Prefer search_files for searching code, " +
			"read_file for inspecting files, and apply_patch for editing files. Accepts command plus optional " +
			"path (relative to the working directory or absolute) and timeout (seconds). Paths are unrestricted and no OS-level " +
			"process sandbox is provided; execution requires authorization or approval. " +
			fmt.Sprintf(
				"If output or encoded result exceeds %d bytes, full output is saved to a session temp file "+
					"with outputFile and size returned for reading via read_file. ",
				InlineResultBytes,
			) +
			"Subject to cancellation and timeout; not suitable for long-running background daemons.",
		exposeInitially: true,
		timeoutErr:      errBashTimedOut,
		buildCommand: func(ctx context.Context, executable, script string) *exec.Cmd {
			return exec.CommandContext(ctx, executable, "--noprofile", "--norc", "-c", script)
		},
		unavailableMessage: "Bash executable is not available.",
		startFailedMessage: "Failed to start the bash process.",
	})
}

// NewPowerShell 构造仅主代理可用的 Windows PowerShell 命令执行工具（不限制路径且不提供操作系统级进程沙箱）。
// 当宿主机同时存在 bash 时由调用方置 exposeInitially 为 false（延迟加载），无 bash 时置为 true（初始直出）。
func NewPowerShell(spec PowerShellSpec, exposeInitially bool) Tool {
	return newShellTool(shellRunnerSpec{
		toolName:        ToolNamePowerShell,
		displayName:     "powershell",
		executable:      spec.Path,
		maxCommandBytes: powerShellMaxCommandBytes,
		commandFieldDesc: fmt.Sprintf(
			"PowerShell command or script to run; maxLength is in chars, UTF-8 input must not exceed %d bytes",
			powerShellMaxCommandBytes,
		),
		description:     powerShellDescription(spec.Edition, exposeInitially),
		exposeInitially: exposeInitially,
		timeoutErr:      errPowerShellTimedOut,
		buildCommand: func(ctx context.Context, executable, script string) *exec.Cmd {
			return exec.CommandContext(ctx, executable, "-NoProfile", "-NonInteractive", "-Command", script)
		},
		unavailableMessage: "PowerShell executable is not available.",
		startFailedMessage: "Failed to start the PowerShell process.",
	})
}

func powerShellDescription(edition PowerShellEdition, exposeInitially bool) string {
	var builder strings.Builder
	if exposeInitially {
		builder.WriteString(
			"Run local Windows PowerShell commands or scripts only for builds, checks, git, or tasks without a " +
				"dedicated tool; returns combined stdout and stderr. ",
		)
	} else {
		builder.WriteString(
			"Run local Windows PowerShell commands or scripts for Windows-native tasks; prefer the initially " +
				"available bash tool for routine cross-platform commands. Returns combined stdout and stderr. ",
		)
	}
	if edition == PowerShellCore {
		builder.WriteString(
			"Runs on PowerShell 7+ (pwsh), which supports && and || pipeline chain operators. ",
		)
	} else {
		builder.WriteString(
			"Runs on Windows PowerShell 5.1 (powershell.exe): do NOT use && or || chain operators (use ; with " +
				"$?/$LASTEXITCODE or if statements instead). When processing non-ASCII text on a non-UTF-8 console " +
				"code page, specify UTF-8 encoding explicitly (such as [Console]::OutputEncoding or -Encoding UTF8) " +
				"when needed. ",
		)
	}
	builder.WriteString(
		"Prefer search_files for searching code, read_file for inspecting files, and apply_patch for editing " +
			"files. Accepts command plus optional path (relative to the working directory or absolute) and timeout (seconds). " +
			"Paths are unrestricted and no OS-level process sandbox is provided; execution requires authorization " +
			"or approval. ",
	)
	fmt.Fprintf(
		&builder,
		"If output or encoded result exceeds %d bytes, full output is saved to a session temp file "+
			"with outputFile and size returned for reading via read_file. ",
		InlineResultBytes,
	)
	builder.WriteString("Subject to cancellation and timeout; not suitable for long-running background daemons.")
	return builder.String()
}

func newShellTool(spec shellRunnerSpec) Tool {
	schema := json.RawMessage(fmt.Sprintf(
		shellInputSchema,
		spec.maxCommandBytes,
		shellMaxTimeoutSeconds,
		shellDefaultTimeoutSeconds,
		spec.commandFieldDesc,
	))
	return Function[shellArguments]{
		Name:              spec.toolName,
		Role:              core.AgentRolePrimary,
		InitiallyExposed:  spec.exposeInitially,
		Description:       spec.description,
		InputSchema:       schema,
		InputSchemaObject: decodeStaticSchemaObject(schema),
		DefaultArguments: func() shellArguments {
			return shellArguments{
				Path:    ".",
				Timeout: new(float64(shellDefaultTimeoutSeconds)),
			}
		},
		PrepareArguments: func(args shellArguments, env Environment) (shellArguments, *CallError) {
			if strings.TrimSpace(args.Command) == "" {
				return args, invalidToolCallError(
					"command",
					"required",
					fmt.Sprintf("%s requires command.", spec.displayName),
					nil,
				)
			}
			if strings.ContainsRune(args.Command, '\x00') {
				return args, invalidToolCallError(
					"command",
					"invalid",
					fmt.Sprintf("%s command must not contain NUL bytes.", spec.displayName),
					nil,
				)
			}
			if len(args.Command) > spec.maxCommandBytes {
				return args, invalidToolCallError(
					"command",
					"invalid",
					fmt.Sprintf("%s command must not exceed %d UTF-8 bytes.", spec.displayName, spec.maxCommandBytes),
					nil,
				)
			}
			if args.Timeout == nil || *args.Timeout <= 0 || *args.Timeout > float64(shellMaxTimeoutSeconds) {
				return args, invalidToolCallError(
					"timeout",
					"invalid",
					fmt.Sprintf("%s timeout must be > 0 and <= %d seconds.", spec.displayName, shellMaxTimeoutSeconds),
					nil,
				)
			}
			// 可选起始工作目录：省略时默认当前项目根目录，纯词法规范化为绝对路径并冻结供审批展示与执行。
			normalizedPath, pathErr := preparePath(env.WorkDir, args.Path, true)
			if pathErr != nil {
				return args, pathErr
			}
			args.Path = normalizedPath
			return args, nil
		},
		Execute: func(ctx context.Context, args shellArguments, env Environment) ToolResult {
			return runShellCommand(ctx, args, env, spec)
		},
	}
}

type shellOutput struct {
	Output     string `json:"output,omitempty"`
	OutputFile string `json:"outputFile,omitempty"`
	Size       int64  `json:"size,omitzero"`
	Message    string `json:"message,omitempty"`
	ExitCode   *int   `json:"exitCode"`
	TimedOut   bool   `json:"timedOut,omitzero"`
}

// runShellCommand 在指定工作目录执行本地终端命令，超过内联上限的合并输出流式转存至当前会话私有临时文件。
func runShellCommand(
	ctx context.Context,
	args shellArguments,
	env Environment,
	spec shellRunnerSpec,
) ToolResult {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	if spec.executable == "" {
		return toolExecutionFailedResult(
			spec.unavailableMessage,
			fmt.Errorf("%s executable is not available", spec.displayName),
		)
	}
	if info, err := os.Stat(spec.executable); err != nil || !info.Mode().IsRegular() {
		cause := err
		if cause == nil {
			cause = fmt.Errorf("%s executable is not a regular file", spec.displayName)
		}
		return toolExecutionFailedResult(spec.unavailableMessage, cause)
	}
	// 执行前实检起始工作目录存在且为目录。
	if _, pathErr := statTarget(args.Path, pathKindDir); pathErr != nil {
		return pathErr.Result()
	}

	runCtx, cancel := context.WithTimeoutCause(
		ctx,
		time.Duration(*args.Timeout*float64(time.Second)),
		spec.timeoutErr,
	)
	defer cancel()

	command := spec.buildCommand(runCtx, spec.executable, args.Command)
	command.Dir = args.Path
	command.WaitDelay = shellExitWait

	writer := newSpillWriter(env.OutputDirectory)
	outputWriter, flushOutput := newShellOutputWriter(writer)
	command.Stdout = outputWriter
	command.Stderr = outputWriter

	runErr := command.Run()
	var flushErr error
	if flushOutput != nil {
		flushErr = flushOutput()
	}
	content, file, saveErr := writer.Finish()
	if ctxErr := ctx.Err(); ctxErr != nil {
		if file.Path != "" {
			_ = os.Remove(file.Path)
		}
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	var ioErr error
	switch {
	case flushErr != nil && saveErr != nil && flushErr != saveErr:
		ioErr = fmt.Errorf("%w (finish failed: %v)", flushErr, saveErr)
	case flushErr != nil:
		ioErr = flushErr
	default:
		ioErr = saveErr
	}
	if ioErr != nil {
		if file.Path != "" {
			_ = os.Remove(file.Path)
		}
		return newOutputSaveFailedResult(ioErr)
	}

	timedOut := runErr != nil && errors.Is(context.Cause(runCtx), spec.timeoutErr)
	output := shellOutput{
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
					spec.startFailedMessage,
					fmt.Errorf("start %s: %w", spec.displayName, runErr),
				)
			}
			// 非零退出码属于正常交付结果，不作为工具系统错误码。
			output.ExitCode = new(exitErr.ExitCode())
		} else {
			output.ExitCode = new(0)
		}
	}

	encoded, err := encodeShellOutput(output, env.OutputDirectory)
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
			Cause: spec.timeoutErr,
		}
	}
	return NewToolSuccess(string(encoded))
}

func encodeShellOutput(output shellOutput, directory string) ([]byte, error) {
	encoded, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	if len(encoded) <= InlineResultBytes || output.OutputFile != "" {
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
