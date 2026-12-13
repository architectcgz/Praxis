package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	searchFilesMaxLineBytes     = 512
	searchFilesMaxStderrBytes   = 4096
	searchFilesMaxJSONLineBytes = 256 * 1024
	searchFilesReadBufferBytes  = 32 * 1024
)

var (
	errSearchLimitReached = errors.New("search_files max results reached")
	errSearchTimedOut     = errors.New("search_files timed out")
)

const searchFilesInputSchema = `{
  "type": "object",
  "properties": {
    "pattern": {
      "type": "string",
      "minLength": 1,
      "description": "要搜索的正则表达式或纯文本模式（fixedStrings 为 true 时按字面文本匹配）"
    },
    "path": {
      "type": "string",
      "description": "搜索根目录或目标文件，可以是绝对路径或相对于项目根目录的路径；省略时搜索整个项目根目录"
    },
    "glob": {
      "type": "string",
      "description": "可选的文件路径通配符过滤（例如 *.go 或 !vendor/**）"
    },
    "fixedStrings": {
      "type": "boolean",
      "description": "为 true 时将 pattern 视为字面文本而非正则表达式"
    },
    "ignoreCase": {
      "type": "boolean",
      "description": "为 true 时忽略大小写匹配"
    },
    "maxResults": {
      "type": "integer",
      "minimum": 1,
      "maximum": %d,
      "description": "最多返回的匹配行条数，省略时为 %d，上限为 %d"
    }
  },
  "required": ["pattern"],
  "additionalProperties": false
}`

// SearchFilesLimits 定义 search_files 工具的默认与最大结果数、超时与进程退出等待上限。
type SearchFilesLimits struct {
	DefaultMaxResults int
	MaxResults        int
	Timeout           time.Duration
	ExitWait          time.Duration
}

type searchFilesArguments struct {
	Pattern      string `json:"pattern"`
	Path         string `json:"path"`
	Glob         string `json:"glob,omitempty"`
	FixedStrings bool   `json:"fixedStrings,omitzero"`
	IgnoreCase   bool   `json:"ignoreCase,omitzero"`
	MaxResults   *int   `json:"maxResults"`
}

// ResolveRipgrepBinary 解析随应用分发的 ripgrep 二进制路径；优先当前可执行文件同级目录，开发期回退 PATH。
func ResolveRipgrepBinary() string {
	binaryName := "rg"
	if runtime.GOOS == "windows" {
		binaryName = "rg.exe"
	}
	if executable, err := os.Executable(); err == nil {
		bundled := filepath.Join(filepath.Dir(executable), binaryName)
		if info, statErr := os.Stat(bundled); statErr == nil && info.Mode().IsRegular() {
			return bundled
		}
	}
	if found, err := exec.LookPath(binaryName); err == nil {
		if info, statErr := os.Stat(found); statErr == nil && info.Mode().IsRegular() {
			return found
		}
	}
	return ""
}

// NewSearchFiles 构造基于随包 ripgrep 的项目目录只读搜索工具，支持免审批并发与委派给子代理。
func NewSearchFiles(rgPath string, limits SearchFilesLimits) Tool {
	return Function[searchFilesArguments]{
		Name: ToolNameSearchFiles,
		Description: "在当前项目目录内按正则表达式或纯文本只读搜索文件内容，自动遵循 .gitignore 且不跟随符号链接。" +
			"支持 path、glob、fixedStrings、ignoreCase 和 maxResults 参数，返回包含相对路径、行号与匹配行的 JSON 对象。",
		InputSchema: json.RawMessage(
			fmt.Sprintf(searchFilesInputSchema, limits.MaxResults, limits.DefaultMaxResults, limits.MaxResults),
		),
		IsReadOnly:       true,
		SkipApproval:     true,
		InitiallyExposed: true,
		AllowDelegation:  true,
		DefaultArguments: func() searchFilesArguments {
			return searchFilesArguments{
				Path:       ".",
				MaxResults: new(limits.DefaultMaxResults),
			}
		},
		PrepareArguments: func(args searchFilesArguments, env Environment) (searchFilesArguments, *CallError) {
			if args.Pattern == "" || strings.ContainsRune(args.Pattern, '\x00') {
				return args, invalidToolCallError(
					"pattern",
					"invalid",
					"search_files requires a non-empty pattern without NUL bytes.",
					nil,
				)
			}
			if strings.ContainsAny(args.Glob, "\x00\r\n") {
				return args, invalidToolCallError(
					"glob",
					"invalid",
					"search_files glob contains invalid characters.",
					nil,
				)
			}
			if args.MaxResults == nil || *args.MaxResults < 1 || *args.MaxResults > limits.MaxResults {
				return args, invalidToolCallError(
					"maxResults",
					"invalid",
					fmt.Sprintf("search_files maxResults must be between 1 and %d.", limits.MaxResults),
					nil,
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
		Execute: func(ctx context.Context, args searchFilesArguments, env Environment) ToolResult {
			return runSearchFiles(ctx, args, env, rgPath, limits)
		},
	}
}

type searchFilesMatch struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	Text string `json:"text"`
}

type searchFilesOutput struct {
	Matches   []searchFilesMatch `json:"matches"`
	Truncated bool               `json:"truncated,omitzero"`
}

type rgJSONEvent struct {
	Type string          `json:"type"`
	Data json.RawMessage `json:"data"`
}

type rgMatchData struct {
	Path       rgTextField `json:"path"`
	Lines      rgTextField `json:"lines"`
	LineNumber int         `json:"line_number"`
}

type rgTextField struct {
	Text string `json:"text"`
}

func runSearchFiles(
	ctx context.Context,
	args searchFilesArguments,
	env Environment,
	rgPath string,
	limits SearchFilesLimits,
) ToolResult {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	if rgPath == "" {
		return toolExecutionFailedResult(
			"ripgrep executable is not available.",
			errors.New("ripgrep executable is not available"),
		)
	}
	if info, err := os.Stat(rgPath); err != nil || !info.Mode().IsRegular() {
		cause := err
		if cause == nil {
			cause = errors.New("ripgrep executable is not a regular file")
		}
		return toolExecutionFailedResult("ripgrep executable is not available.", cause)
	}
	realRoot, err := filepath.EvalSymlinks(env.ProjectPath)
	if err != nil {
		return toolExecutionFailedResult(
			"Failed to access the project root directory.",
			fmt.Errorf("resolve project root: %w", err),
		)
	}
	realRoot = filepath.Clean(realRoot)

	realTarget, err := platform.ResolveInRoot(env.ProjectPath, args.Path)
	if err != nil {
		return classifyPathError("path", err).Result()
	}
	targetInfo, err := os.Lstat(realTarget)
	if err != nil {
		cause := fmt.Errorf("inspect search path: %w", err)
		if errors.Is(err, os.ErrNotExist) {
			return toolExecutionFailedResult("The requested search path does not exist.", cause)
		}
		return toolExecutionFailedResult("Failed to inspect the requested search path.", cause)
	}
	if platform.IsLinkMode(targetInfo.Mode()) {
		return classifyPathError("path", platform.ErrSymlinkNotAllowed).Result()
	}
	if !targetInfo.IsDir() && !targetInfo.Mode().IsRegular() {
		return invalidToolCallError(
			"path",
			"invalid",
			"search_files path must be a regular file or directory.",
			errors.New("search_files path must be a regular file or directory"),
		).Result()
	}
	relTarget, err := filepath.Rel(realRoot, realTarget)
	if err != nil {
		return toolExecutionFailedResult(
			"Failed to resolve the search path.",
			fmt.Errorf("resolve relative search path: %w", err),
		)
	}

	runCtx, cancelCause := context.WithCancelCause(ctx)
	defer cancelCause(nil)
	runCtx, cancelTimeout := context.WithTimeoutCause(runCtx, limits.Timeout, errSearchTimedOut)
	defer cancelTimeout()

	// 严格使用结构化白名单参数并通过 -- 隔断模式与路径，杜绝透传 --pre 等危险原生标志。
	rgArgs := []string{
		"--json",
		"--no-follow",
		"--color=never",
	}
	if args.FixedStrings {
		rgArgs = append(rgArgs, "--fixed-strings")
	}
	if args.IgnoreCase {
		rgArgs = append(rgArgs, "--ignore-case")
	}
	if args.Glob != "" {
		rgArgs = append(rgArgs, "--glob="+args.Glob)
	}
	rgArgs = append(rgArgs, "--", args.Pattern, relTarget)

	command := exec.CommandContext(runCtx, rgPath, rgArgs...)
	command.Dir = realRoot
	command.WaitDelay = limits.ExitWait

	stdout, err := command.StdoutPipe()
	if err != nil {
		return toolExecutionFailedResult("Failed to start ripgrep.", fmt.Errorf("open ripgrep stdout: %w", err))
	}
	var stderr boundedBuffer
	stderr.limit = searchFilesMaxStderrBytes
	command.Stderr = &stderr

	if err := command.Start(); err != nil {
		return toolExecutionFailedResult("Failed to start ripgrep.", fmt.Errorf("start ripgrep: %w", err))
	}

	matches, truncated, readErr := readRipgrepMatches(stdout, *args.MaxResults, realRoot)
	if truncated {
		cancelCause(errSearchLimitReached)
	}
	_ = stdout.Close()
	waitErr := command.Wait()

	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	if truncated {
		return jsonResult(searchFilesOutput{
			Matches:   matches,
			Truncated: true,
		})
	}
	if errors.Is(context.Cause(runCtx), errSearchTimedOut) {
		return toolTimeoutResult(
			"The search timed out. Narrow the path, glob, or pattern and try again.",
			errSearchTimedOut,
		)
	}
	if readErr != nil {
		return toolExecutionFailedResult(
			"Failed to read search output.",
			fmt.Errorf("read ripgrep output: %w", readErr),
		)
	}
	if waitErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok && exitErr.ExitCode() == 1 {
			return jsonResult(searchFilesOutput{
				Matches: []searchFilesMatch{},
			})
		}
		cause := waitErr
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			cause = fmt.Errorf("ripgrep failed: %s", detail)
		}
		message := "Search failed. Verify that pattern is a valid regular expression (or set fixedStrings to true) and that path and glob are valid."
		if args.FixedStrings {
			message = "Search failed. Verify that path and glob are valid."
		}
		return toolExecutionFailedResult(message, cause)
	}
	return jsonResult(searchFilesOutput{
		Matches:   matches,
		Truncated: false,
	})
}

func readRipgrepMatches(
	reader io.Reader,
	maxResults int,
	projectRoot string,
) ([]searchFilesMatch, bool, error) {
	buffered := bufio.NewReaderSize(reader, searchFilesReadBufferBytes)
	matches := make([]searchFilesMatch, 0, min(maxResults, 64))
	for {
		line, oversized, err := readBoundedLine(buffered, searchFilesMaxJSONLineBytes)
		if !oversized && len(line) > 0 {
			match, ok := decodeRipgrepMatchLine(line, projectRoot)
			if ok {
				if len(matches) >= maxResults {
					return matches, true, nil
				}
				matches = append(matches, match)
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return matches, false, nil
			}
			return matches, false, err
		}
	}
}

// readBoundedLine 按上限读取单行 JSON 输出；单行超限时丢弃剩余字节直到换行，避免超长压缩行耗尽内存。
func readBoundedLine(reader *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var line []byte
	oversized := false
	for {
		fragment, err := reader.ReadSlice('\n')
		if len(line) == 0 && !oversized && err == nil && len(fragment) <= maxBytes {
			return fragment, false, nil
		}
		if !oversized {
			if len(line)+len(fragment) <= maxBytes {
				line = append(line, fragment...)
			} else {
				oversized = true
				line = nil
			}
		}
		if err == nil {
			return line, oversized, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		return line, oversized, err
	}
}

func decodeRipgrepMatchLine(line []byte, projectRoot string) (searchFilesMatch, bool) {
	var event rgJSONEvent
	if err := json.Unmarshal(line, &event); err != nil || event.Type != "match" {
		return searchFilesMatch{}, false
	}
	var data rgMatchData
	if err := json.Unmarshal(event.Data, &data); err != nil || data.Path.Text == "" {
		return searchFilesMatch{}, false
	}
	displayPath := formatSearchDisplayPath(data.Path.Text, projectRoot)
	text := strings.TrimRight(data.Lines.Text, "\r\n")
	text = truncateUTF8(text, searchFilesMaxLineBytes)
	return searchFilesMatch{
		Path: displayPath,
		Line: data.LineNumber,
		Text: text,
	}, true
}

func formatSearchDisplayPath(rawPath, projectRoot string) string {
	cleaned := filepath.Clean(rawPath)
	if filepath.IsAbs(cleaned) {
		if rel, err := filepath.Rel(projectRoot, cleaned); err == nil {
			cleaned = rel
		}
	}
	return filepath.ToSlash(cleaned)
}

func truncateUTF8(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	end := 0
	for index := 0; index < len(text) && index < maxBytes; {
		_, size := utf8.DecodeRuneInString(text[index:])
		if index+size > maxBytes {
			break
		}
		index += size
		end = index
	}
	return text[:end] + "..."
}

type boundedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedBuffer) Write(data []byte) (int, error) {
	if b.buf.Len() < b.limit {
		remaining := b.limit - b.buf.Len()
		if len(data) <= remaining {
			_, _ = b.buf.Write(data)
		} else {
			_, _ = b.buf.Write(data[:remaining])
		}
	}
	return len(data), nil
}

func (b *boundedBuffer) String() string {
	return b.buf.String()
}
