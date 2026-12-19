package tools

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/toolcore"
)

const (
	shellDefaultTimeoutSeconds = 120
	shellMaxTimeoutSeconds     = 600
	bashMaxScriptBytes         = 128 * 1024
	// PowerShell 经 CreateProcessW 传递参数，受 Windows 32K 命令行长度限制。
	powerShellMaxScriptBytes = 24 * 1024
	shellExitWait            = time.Second
)

var errShellTimedOut = errors.New("shell execution timed out")

// ShellKind 标识宿主机探测到的原生 Shell 形态，用于决定调用参数与语法提示。
type ShellKind uint8

const (
	ShellBash ShellKind = iota + 1
	ShellPOSIX
	ShellPowerShellCore
	ShellPowerShellDesktop
)

// ShellSpec 描述宿主机可用原生 Shell 的可执行文件路径与形态。
type ShellSpec struct {
	Path string
	Kind ShellKind
}

// DetectShell 按宿主机操作系统自动探测原生 Shell（Windows 优先 pwsh -> powershell；Unix 优先 bash -> sh）。
func DetectShell() ShellSpec {
	if runtime.GOOS == "windows" {
		if p, err := exec.LookPath("pwsh.exe"); err == nil {
			return ShellSpec{Path: p, Kind: ShellPowerShellCore}
		}
		if p, err := exec.LookPath("powershell.exe"); err == nil {
			return ShellSpec{Path: p, Kind: ShellPowerShellDesktop}
		}
		if p, err := exec.LookPath("bash.exe"); err == nil {
			return ShellSpec{Path: p, Kind: ShellBash}
		}
		return ShellSpec{}
	}
	if p, err := exec.LookPath("bash"); err == nil {
		return ShellSpec{Path: p, Kind: ShellBash}
	}
	if p, err := exec.LookPath("sh"); err == nil {
		return ShellSpec{Path: p, Kind: ShellPOSIX}
	}
	return ShellSpec{}
}

const shellSchemaTemplate = `{
  "type": "object",
  "properties": {
    "command": {
      "type": "string",
      "minLength": 1,
      "maxLength": %[1]d,
      "description": "Shell script to execute (UTF-8 bytes <= %[1]d)."
    },
    "path": {
      "type": "string",
      "description": "Working directory (relative to active working directory or absolute); defaults to '.'."
    },
    "timeout": {
      "type": "number",
      "exclusiveMinimum": 0,
      "maximum": %[2]d,
      "description": "Execution timeout in seconds (default %[3]d, max %[2]d)."
    }
  },
  "required": ["command"],
  "additionalProperties": false
}`

type shellArgs struct {
	Script  string   `json:"command"`
	Path    string   `json:"path"`
	Timeout *float64 `json:"timeout,omitempty"`
}

type shellOutput struct {
	Output      string `json:"output,omitempty"`
	SpilledPath string `json:"spilledPath,omitempty"`
	TotalBytes  int64  `json:"totalBytes,omitzero"`
	Truncated   bool   `json:"truncated,omitzero"`
	ExitCode    *int   `json:"exitCode"`
	TimedOut    bool   `json:"timedOut,omitzero"`
}

// NewShell 构造宿主机原生 Shell 执行工具：强制审批门控、支持 Windows 代码页 UTF-8 兜底与 OutputSpill 溢盘转存。
func NewShell(spec ShellSpec) toolcore.Tool {
	maxBytes := maxScriptBytes(spec.Kind)
	schema := json.RawMessage(fmt.Sprintf(
		shellSchemaTemplate,
		maxBytes,
		shellMaxTimeoutSeconds,
		shellDefaultTimeoutSeconds,
	))
	return toolcore.Function[shellArgs]{
		Name:         ToolNameShell,
		Description:  describeShell(spec.Kind),
		InputSchema:  schema,
		ReadOnly:     false,
		SkipApproval: false,
		DefaultArgs: func() shellArgs {
			return shellArgs{
				Path:    ".",
				Timeout: new(float64(shellDefaultTimeoutSeconds)),
			}
		},
		ValidateArgs: func(_ context.Context, env toolcore.Environment, args shellArgs) (shellArgs, error) {
			if strings.TrimSpace(args.Script) == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"shell 执行内容不能为空。",
					errors.New("shell script is required"),
				)
			}
			if strings.ContainsRune(args.Script, '\x00') {
				return args, core.NewError(
					core.ErrInvalidInput,
					"shell 执行内容不能包含 NUL 字节。",
					errors.New("shell script must not contain NUL bytes"),
				)
			}
			if len(args.Script) > maxBytes {
				return args, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("shell 执行内容不能超过 %d 字节。", maxBytes),
					fmt.Errorf("shell script exceeds %d bytes", maxBytes),
				)
			}
			if args.Timeout == nil {
				args.Timeout = new(float64(shellDefaultTimeoutSeconds))
			}
			if *args.Timeout <= 0 || *args.Timeout > float64(shellMaxTimeoutSeconds) {
				return args, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("timeout 必须大于 0 且不超过 %d 秒。", shellMaxTimeoutSeconds),
					errors.New("shell timeout out of range"),
				)
			}
			rawDir := strings.TrimSpace(args.Path)
			if rawDir == "" {
				rawDir = "."
			}
			normDir, err := platform.NormalizePath(env.WorkDir, rawDir)
			if err != nil {
				return args, core.NewError(
					core.ErrInvalidInput,
					"shell 工作目录路径格式非法。",
					fmt.Errorf("normalize shell path %q: %w", args.Path, err),
				)
			}
			args.Path = normDir
			return args, nil
		},
		DescribeCall: func(args shellArgs, _ toolcore.Environment) (string, string) {
			summary := fmt.Sprintf("shell (%s) in %s", shellLabel(spec.Kind), args.Path)
			preview := truncateUTF8(strings.TrimSpace(args.Script), 320)
			return summary, preview
		},
		Execute: func(ctx context.Context, env toolcore.Environment, args shellArgs) (toolcore.ToolResult, error) {
			return executeShellScript(ctx, env, args, spec)
		},
	}
}

func executeShellScript(
	ctx context.Context,
	env toolcore.Environment,
	args shellArgs,
	spec ShellSpec,
) (toolcore.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
	}
	if spec.Path == "" {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"当前宿主机未找到可用的 Shell 可执行程序。",
			errors.New("shell executable is not configured"),
		)
	}
	info, err := os.Stat(args.Path)
	if err != nil || !info.IsDir() {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"shell 指定的工作目录不存在或不是目录。",
			fmt.Errorf("invalid shell workDir %q", args.Path),
		)
	}

	runCtx, cancel := context.WithTimeoutCause(
		ctx,
		time.Duration(*args.Timeout*float64(time.Second)),
		errShellTimedOut,
	)
	defer cancel()

	proc := buildShellExec(runCtx, spec, args.Script)
	proc.Dir = args.Path
	proc.WaitDelay = shellExitWait

	var (
		spillWriter *toolcore.SpillWriter
		fallbackBuf *limitedMemoryWriter
		baseWriter  io.Writer
	)
	if env.Spill != nil {
		spillWriter = env.Spill.NewWriter(env.RoomID)
		baseWriter = spillWriter
	} else {
		fallbackBuf = &limitedMemoryWriter{limit: toolcore.InlineLimitBytes}
		baseWriter = fallbackBuf
	}

	outputWriter, flushOutput := newShellOutputWriter(baseWriter)
	proc.Stdout = outputWriter
	proc.Stderr = outputWriter

	runErr := proc.Run()
	var flushErr error
	if flushOutput != nil {
		flushErr = flushOutput()
	}

	var (
		inlineText  string
		spilledPath string
		totalBytes  int64
		truncated   bool
		finishErr   error
	)
	if spillWriter != nil {
		inlineText, spilledPath, totalBytes, truncated, finishErr = spillWriter.Finish()
	} else {
		inlineText = fallbackBuf.buf.String()
		totalBytes = fallbackBuf.total
		truncated = fallbackBuf.truncated
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		if spilledPath != "" {
			_ = os.Remove(spilledPath)
		}
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(ctxErr), "", ctxErr)
	}
	if flushErr != nil || finishErr != nil {
		if spilledPath != "" {
			_ = os.Remove(spilledPath)
		}
		primary := flushErr
		if primary == nil {
			primary = finishErr
		}
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"保存 shell 执行输出失败。",
			fmt.Errorf("finish shell output: %w", primary),
		)
	}

	timedOut := runErr != nil && errors.Is(context.Cause(runCtx), errShellTimedOut)
	out := shellOutput{
		Output:      inlineText,
		SpilledPath: spilledPath,
		TotalBytes:  totalBytes,
		Truncated:   truncated,
		TimedOut:    timedOut,
	}
	if !timedOut {
		if runErr != nil {
			exitErr, ok := errors.AsType[*exec.ExitError](runErr)
			if !ok {
				if spilledPath != "" {
					_ = os.Remove(spilledPath)
				}
				return toolcore.ToolResult{}, core.NewError(
					core.ErrInternal,
					"启动宿主机 Shell 进程失败。",
					fmt.Errorf("start shell %q: %w", spec.Path, runErr),
				)
			}
			out.ExitCode = new(exitErr.ExitCode())
		} else {
			out.ExitCode = new(0)
		}
	}

	res, err := jsonResult(out)
	if err != nil {
		return toolcore.ToolResult{}, err
	}
	res.SpilledPath = spilledPath
	if timedOut {
		return res, core.NewError(
			core.ErrTimeout,
			fmt.Sprintf("shell 执行超时（超过 %.0f 秒）。", *args.Timeout),
			errShellTimedOut,
		)
	}
	return res, nil
}

func buildShellExec(ctx context.Context, spec ShellSpec, script string) *exec.Cmd {
	switch spec.Kind {
	case ShellPowerShellCore, ShellPowerShellDesktop:
		return exec.CommandContext(ctx, spec.Path, "-NoProfile", "-NonInteractive", "-Command", script)
	case ShellBash:
		return exec.CommandContext(ctx, spec.Path, "--noprofile", "--norc", "-c", script)
	default:
		return exec.CommandContext(ctx, spec.Path, "-c", script)
	}
}

func maxScriptBytes(kind ShellKind) int {
	if kind == ShellPowerShellCore || kind == ShellPowerShellDesktop {
		return powerShellMaxScriptBytes
	}
	return bashMaxScriptBytes
}

func shellLabel(kind ShellKind) string {
	switch kind {
	case ShellPowerShellCore:
		return "pwsh"
	case ShellPowerShellDesktop:
		return "powershell"
	case ShellBash:
		return "bash"
	default:
		return "sh"
	}
}

func describeShell(kind ShellKind) string {
	var b strings.Builder
	b.WriteString(
		"Run local shell scripts for builds, checks, git, or tasks without a dedicated tool; " +
			"returns combined stdout and stderr. Prefer read_file, write_file, edit_file, list_dir, " +
			"and search_files for routine file work. Requires explicit approval. ",
	)
	switch kind {
	case ShellPowerShellCore:
		b.WriteString("Native shell: PowerShell 7+ (pwsh), supporting && and || operators. ")
	case ShellPowerShellDesktop:
		b.WriteString(
			"Native shell: Windows PowerShell 5.1 (powershell.exe); avoid && or || operators " +
				"(use ; with $? or if statements instead). ",
		)
	case ShellBash:
		b.WriteString("Native shell: Bash (--noprofile --norc). ")
	default:
		b.WriteString("Native shell: POSIX sh. ")
	}
	b.WriteString("Large outputs spill automatically to a temp file readable via read_file.")
	return b.String()
}

type limitedMemoryWriter struct {
	buf       bytes.Buffer
	limit     int
	total     int64
	truncated bool
}

func (w *limitedMemoryWriter) Write(p []byte) (int, error) {
	w.total += int64(len(p))
	remain := w.limit - w.buf.Len()
	if remain > 0 {
		take := min(len(p), remain)
		_, _ = w.buf.Write(p[:take])
		if take < len(p) {
			w.truncated = true
		}
	} else {
		w.truncated = true
	}
	return len(p), nil
}
