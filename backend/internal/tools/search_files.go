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
	searchFilesDefaultMaxResults = 100
	searchFilesMaxResults        = 500
	searchFilesTimeout           = 30 * time.Second
	searchFilesExitWait          = time.Second
	searchFilesMaxLineBytes      = 512
	searchFilesMaxStderrBytes    = 4096
	searchFilesMaxJSONLineBytes  = 256 * 1024
	searchFilesReadBufferBytes   = 32 * 1024
	searchFilesMaxFileSize       = "10M"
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
      "description": "Regex or literal pattern to search for (literal when fixedStrings is true)"
    },
    "path": {
      "type": "string",
      "description": "Directory or file to search (absolute or relative to the active working directory); defaults to the working directory"
    },
    "glob": {
      "type": "string",
      "description": "Optional file path glob filter (for example *.go or !vendor/**)"
    },
    "fixedStrings": {
      "type": "boolean",
      "description": "Treat pattern as a literal string rather than a regular expression when true"
    },
    "ignoreCase": {
      "type": "boolean",
      "description": "Perform case-insensitive matching when true"
    },
    "maxResults": {
      "type": "integer",
      "minimum": 1,
      "maximum": %d,
      "description": "Maximum number of matching lines to return; defaults to %d and allows up to %d"
    }
  },
  "required": ["pattern"],
  "additionalProperties": false
}`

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

// NewSearchFiles 构造基于随包 ripgrep 的本地只读搜索工具，支持跨目录搜索、免审批并发与委派给子代理。
func NewSearchFiles(rgPath string) Tool {
	schema := json.RawMessage(
		fmt.Sprintf(
			searchFilesInputSchema,
			searchFilesMaxResults,
			searchFilesDefaultMaxResults,
			searchFilesMaxResults,
		),
	)
	return Function[searchFilesArguments]{
		Name: ToolNameSearchFiles,
		Description: "Preferred read-only code and text search tool powered by bundled ripgrep " +
			"(faster than shell grep/find/Select-String, approval-free, and safe to run concurrently). " +
			"Respects .gitignore (including outside git repos) and does not follow symlinks. " +
			"Relative paths resolve from the current working directory; absolute paths are also supported. Supports glob, " +
			"fixedStrings, ignoreCase, and maxResults; returns JSON matches with path (relative inside working directory, " +
			"absolute outside), line, and text.",
		InputSchema:       schema,
		InputSchemaObject: decodeStaticSchemaObject(schema),
		IsReadOnly:        true,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   true,
		DefaultArguments: func() searchFilesArguments {
			return searchFilesArguments{
				Path:       ".",
				MaxResults: new(searchFilesDefaultMaxResults),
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
			if args.MaxResults == nil || *args.MaxResults < 1 || *args.MaxResults > searchFilesMaxResults {
				return args, invalidToolCallError(
					"maxResults",
					"invalid",
					fmt.Sprintf("search_files maxResults must be between 1 and %d.", searchFilesMaxResults),
					nil,
				)
			}
			// 可选路径：省略时默认当前项目根目录，纯词法规范化为绝对路径并冻结。
			normalizedPath, pathErr := preparePath(env.WorkDir, args.Path, true)
			if pathErr != nil {
				return args, pathErr
			}
			args.Path = normalizedPath
			return args, nil
		},
		Execute: func(ctx context.Context, args searchFilesArguments, env Environment) ToolResult {
			return runSearchFiles(ctx, args, env, rgPath)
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
	// 执行前实检目标存在且为目录或普通文件：目录直接作 command.Dir 搜 "."，单文件切到父目录搜文件名。
	targetInfo, pathErr := statTarget(args.Path, pathKindFileOrDir)
	if pathErr != nil {
		return pathErr.Result()
	}

	searchDir := args.Path
	rgTarget := "."
	if !targetInfo.IsDir() {
		searchDir = filepath.Dir(args.Path)
		rgTarget = filepath.Base(args.Path)
	}

	runCtx, cancelCause := context.WithCancelCause(ctx)
	defer cancelCause(nil)
	runCtx, cancelTimeout := context.WithTimeoutCause(runCtx, searchFilesTimeout, errSearchTimedOut)
	defer cancelTimeout()

	// 严格使用结构化白名单参数并通过 -- 隔断模式与路径，杜绝透传 --pre 等危险原生标志。
	rgArgs := []string{
		"--json",
		"--no-follow",
		"--no-require-git",
		"--color=never",
		"--max-filesize=" + searchFilesMaxFileSize,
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
	rgArgs = append(rgArgs, "--", args.Pattern, rgTarget)

	command := exec.CommandContext(runCtx, rgPath, rgArgs...)
	command.Dir = searchDir
	command.WaitDelay = searchFilesExitWait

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

	matches, truncated, readErr := readRipgrepMatches(stdout, *args.MaxResults, searchDir, env.WorkDir)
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
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
			switch exitErr.ExitCode() {
			case 1:
				return jsonResult(searchFilesOutput{
					Matches: []searchFilesMatch{},
				})
			case 2:
				// 扫描目录时遇到个别无权限或特殊保留名文件会使 rg 返回退出码 2；已收集有效匹配时予以保留。
				if len(matches) > 0 {
					return jsonResult(searchFilesOutput{
						Matches:   matches,
						Truncated: false,
					})
				}
			}
		}
		cause := waitErr
		if detail := strings.TrimSpace(stderr.String()); detail != "" {
			cause = fmt.Errorf("ripgrep failed: %s", detail)
		}
		message := "Search failed. Verify that pattern is a valid regular expression " +
			"(or set fixedStrings to true) and that path and glob are valid."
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
	searchDir string,
	projectRoot string,
) ([]searchFilesMatch, bool, error) {
	buffered := bufio.NewReaderSize(reader, searchFilesReadBufferBytes)
	matches := make([]searchFilesMatch, 0, min(maxResults, 64))
	for {
		line, oversized, err := readBoundedLine(buffered, searchFilesMaxJSONLineBytes)
		if !oversized && len(line) > 0 {
			match, ok := decodeRipgrepMatchLine(line, searchDir, projectRoot)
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

func decodeRipgrepMatchLine(line []byte, searchDir, projectRoot string) (searchFilesMatch, bool) {
	var event rgJSONEvent
	if err := json.Unmarshal(line, &event); err != nil || event.Type != "match" {
		return searchFilesMatch{}, false
	}
	var data rgMatchData
	if err := json.Unmarshal(event.Data, &data); err != nil || data.Path.Text == "" {
		return searchFilesMatch{}, false
	}
	displayPath := formatSearchDisplayPath(data.Path.Text, searchDir, projectRoot)
	text := strings.TrimRight(data.Lines.Text, "\r\n")
	text = truncateUTF8(text, searchFilesMaxLineBytes)
	return searchFilesMatch{
		Path: displayPath,
		Line: data.LineNumber,
		Text: text,
	}, true
}

func formatSearchDisplayPath(rawPath, searchDir, projectRoot string) string {
	cleaned := filepath.Clean(rawPath)
	absPath := cleaned
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(searchDir, cleaned)
	}
	absPath = filepath.Clean(absPath)
	if platform.IsWithinRoot(projectRoot, absPath) {
		if rel, err := filepath.Rel(projectRoot, absPath); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(absPath)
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
