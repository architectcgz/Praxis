package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/toolcore"
)

const (
	searchFilesDefaultMaxResults = 100
	searchFilesMaxResults        = 500
	searchFilesTimeout           = 30 * time.Second
	searchFilesExitWait          = time.Second
	searchFilesMaxLineBytes      = 512
	searchFilesMaxJSONLineBytes  = 256 * 1024
	searchFilesMaxFileBytes      = 2 << 20
	searchFilesBinaryProbeBytes  = 8 * 1024
)

var (
	errSearchLimitReached = errors.New("search_files max results reached")
	errSearchTimedOut     = errors.New("search_files timed out")
)

var skippedSearchDirs = map[string]struct{}{
	".git":         {},
	"node_modules": {},
	"vendor":       {},
	".hg":          {},
	".svn":         {},
	"__pycache__":  {},
	".venv":        {},
	"dist":         {},
	"target":       {},
}

var searchFilesSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "pattern": {
      "type": "string",
      "minLength": 1,
      "description": "Regex or literal text pattern to search for."
    },
    "path": {
      "type": "string",
      "description": "Directory or file to search (absolute or relative to working directory); defaults to '.'."
    },
    "glob": {
      "type": "string",
      "description": "Optional filename or relative path glob filter (e.g. '*.go' or '!*_gen.go')."
    },
    "fixedStrings": {
      "type": "boolean",
      "description": "Treat pattern as a literal string rather than a regular expression."
    },
    "ignoreCase": {
      "type": "boolean",
      "description": "Perform case-insensitive matching."
    },
    "maxResults": {
      "type": "integer",
      "minimum": 1,
      "maximum": 500,
      "description": "Maximum matching lines to return (default 100, max 500)."
    }
  },
  "required": ["pattern"],
  "additionalProperties": false
}`)

type searchFilesArgs struct {
	Pattern      string `json:"pattern"`
	Path         string `json:"path"`
	Glob         string `json:"glob,omitempty"`
	FixedStrings bool   `json:"fixedStrings,omitzero"`
	IgnoreCase   bool   `json:"ignoreCase,omitzero"`
	MaxResults   *int   `json:"maxResults,omitempty"`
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

// ResolveRipgrepBinary 探测可选的 ripgrep 快速路径（先查可执行文件同级目录，再查 PATH），缺失时返回空串。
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

// NewSearchFiles 构造纯 Go 文本搜索工具（PATH 存在 rg 时优先走 ripgrep 快速路径，无 rg 时自动纯 Go 遍历永不报错）。
func NewSearchFiles(guard toolcore.PathGuard) toolcore.Tool {
	return toolcore.Function[searchFilesArgs]{
		Name: ToolNameSearchFiles,
		Description: "Search text or regex matches across files in a directory or single file " +
			"(read-only, approval-free, skips symlinks and sensitive files).",
		InputSchema:  searchFilesSchema,
		ReadOnly:     true,
		SkipApproval: true,
		DefaultArgs: func() searchFilesArgs {
			return searchFilesArgs{
				Path:       ".",
				MaxResults: new(searchFilesDefaultMaxResults),
			}
		},
		ValidateArgs: func(_ context.Context, env toolcore.Environment, args searchFilesArgs) (searchFilesArgs, error) {
			if args.Pattern == "" || strings.ContainsRune(args.Pattern, '\x00') {
				return args, core.NewError(
					core.ErrInvalidInput,
					"搜索模式 pattern 不能为空且不能包含 NUL 字节。",
					errors.New("search_files pattern is required"),
				)
			}
			if strings.ContainsAny(args.Glob, "\x00\r\n") {
				return args, core.NewError(
					core.ErrInvalidInput,
					"glob 过滤表达式包含非法控制字符。",
					errors.New("search_files glob contains invalid characters"),
				)
			}
			if args.MaxResults == nil {
				args.MaxResults = new(searchFilesDefaultMaxResults)
			}
			if *args.MaxResults < 1 || *args.MaxResults > searchFilesMaxResults {
				return args, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("maxResults 必须在 1 到 %d 之间。", searchFilesMaxResults),
					fmt.Errorf("search_files maxResults %d out of range", *args.MaxResults),
				)
			}
			if strings.TrimSpace(args.Path) == "" {
				args.Path = "."
			}
			resolved, err := guard.ResolveRead(env, args.Path)
			if err != nil {
				return args, err
			}
			args.Path = resolved
			return args, nil
		},
		Execute: func(
			ctx context.Context,
			env toolcore.Environment,
			args searchFilesArgs,
		) (toolcore.ToolResult, error) {
			return executeSearchFiles(ctx, env, guard, args)
		},
	}
}

func executeSearchFiles(
	ctx context.Context,
	env toolcore.Environment,
	guard toolcore.PathGuard,
	args searchFilesArgs,
) (toolcore.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
	}
	info, err := os.Stat(args.Path)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrNotFound,
			"搜索目标路径不存在。",
			fmt.Errorf("stat %q: %w", args.Path, err),
		)
	}

	if rgPath := ResolveRipgrepBinary(); rgPath != "" {
		res, ok, rgErr := tryRipgrepSearch(ctx, env, guard, rgPath, args, info)
		if ok {
			return res, rgErr
		}
	}
	return runPureGoSearch(ctx, env, guard, args, info)
}

func tryRipgrepSearch(
	ctx context.Context,
	env toolcore.Environment,
	guard toolcore.PathGuard,
	rgPath string,
	args searchFilesArgs,
	info os.FileInfo,
) (toolcore.ToolResult, bool, error) {
	searchDir := args.Path
	rgTarget := "."
	if !info.IsDir() {
		searchDir = filepath.Dir(args.Path)
		rgTarget = filepath.Base(args.Path)
	}

	runCtx, cancelCause := context.WithCancelCause(ctx)
	defer cancelCause(nil)
	runCtx, cancelTimeout := context.WithTimeoutCause(runCtx, searchFilesTimeout, errSearchTimedOut)
	defer cancelTimeout()

	rgArgs := []string{
		"--json",
		"--no-follow",
		"--no-require-git",
		"--color=never",
		"--max-filesize=2M",
		"--glob=!.env*",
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

	proc := exec.CommandContext(runCtx, rgPath, rgArgs...)
	proc.Dir = searchDir
	proc.WaitDelay = searchFilesExitWait

	stdout, err := proc.StdoutPipe()
	if err != nil {
		return toolcore.ToolResult{}, false, nil
	}
	if err := proc.Start(); err != nil {
		return toolcore.ToolResult{}, false, nil
	}

	matches, truncated, readErr := readRipgrepMatches(stdout, *args.MaxResults, searchDir, env, guard)
	if truncated {
		cancelCause(errSearchLimitReached)
	}
	_ = stdout.Close()
	waitErr := proc.Wait()

	if ctxErr := ctx.Err(); ctxErr != nil {
		return toolcore.ToolResult{}, true, core.WrapError(core.ErrorKindOf(ctxErr), "", ctxErr)
	}
	if truncated {
		res, err := jsonResult(searchFilesOutput{
			Matches:   matches,
			Truncated: true,
		})
		return res, true, err
	}
	if errors.Is(context.Cause(runCtx), errSearchTimedOut) {
		return toolcore.ToolResult{}, true, core.NewError(
			core.ErrTimeout,
			"文件搜索超时，请缩小目录范围或使用更精确的过滤条件。",
			errSearchTimedOut,
		)
	}
	if readErr != nil {
		return toolcore.ToolResult{}, false, nil
	}
	if waitErr != nil {
		if exitErr, ok := errors.AsType[*exec.ExitError](waitErr); ok {
			if exitErr.ExitCode() == 1 || (exitErr.ExitCode() == 2 && len(matches) > 0) {
				res, err := jsonResult(searchFilesOutput{Matches: nonNilMatches(matches)})
				return res, true, err
			}
		}
		return toolcore.ToolResult{}, false, nil
	}
	res, err := jsonResult(searchFilesOutput{Matches: nonNilMatches(matches)})
	return res, true, err
}

func runPureGoSearch(
	ctx context.Context,
	env toolcore.Environment,
	guard toolcore.PathGuard,
	args searchFilesArgs,
	info os.FileInfo,
) (toolcore.ToolResult, error) {
	matcher, err := buildLineMatcher(args.Pattern, args.FixedStrings, args.IgnoreCase)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"搜索正则表达式语法非法，可修正正则或开启 fixedStrings 进行字面匹配。",
			fmt.Errorf("compile search regex %q: %w", args.Pattern, err),
		)
	}

	runCtx, cancel := context.WithTimeoutCause(ctx, searchFilesTimeout, errSearchTimedOut)
	defer cancel()

	matches := make([]searchFilesMatch, 0, min(*args.MaxResults, 64))
	truncated := false
	searchRoot := args.Path
	if !info.IsDir() {
		searchRoot = filepath.Dir(args.Path)
	}

	scanFile := func(filePath string) error {
		if err := runCtx.Err(); err != nil {
			return err
		}
		if _, err := guard.ResolveRead(env, filePath); err != nil {
			return nil
		}
		if args.Glob != "" && !matchesSearchGlob(searchRoot, filePath, args.Glob) {
			return nil
		}
		fileMatches, hitLimit, scanErr := searchSingleFile(
			runCtx,
			filePath,
			env.WorkDir,
			matcher,
			*args.MaxResults-len(matches),
		)
		if scanErr != nil {
			return scanErr
		}
		matches = append(matches, fileMatches...)
		if hitLimit || len(matches) >= *args.MaxResults {
			truncated = true
			return errSearchLimitReached
		}
		return nil
	}

	var walkErr error
	if !info.IsDir() {
		walkErr = scanFile(args.Path)
	} else {
		walkErr = filepath.WalkDir(args.Path, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if runCtx.Err() != nil {
				return runCtx.Err()
			}
			if platform.IsLinkMode(d.Type()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if p != args.Path {
					if _, skip := skippedSearchDirs[d.Name()]; skip {
						return filepath.SkipDir
					}
					if _, guardErr := guard.ResolveRead(env, p); guardErr != nil {
						return filepath.SkipDir
					}
				}
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			if strings.HasPrefix(strings.ToLower(d.Name()), ".env") {
				return nil
			}
			return scanFile(p)
		})
	}

	if ctxErr := ctx.Err(); ctxErr != nil {
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(ctxErr), "", ctxErr)
	}
	if errors.Is(context.Cause(runCtx), errSearchTimedOut) {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrTimeout,
			"文件搜索超时，请缩小目录范围或使用更精确的过滤条件。",
			errSearchTimedOut,
		)
	}
	if walkErr != nil && !errors.Is(walkErr, errSearchLimitReached) {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"执行文件搜索失败。",
			fmt.Errorf("search files under %q: %w", args.Path, walkErr),
		)
	}
	return jsonResult(searchFilesOutput{
		Matches:   nonNilMatches(matches),
		Truncated: truncated,
	})
}

func buildLineMatcher(pattern string, fixedStrings, ignoreCase bool) (func(string) bool, error) {
	if fixedStrings {
		if ignoreCase {
			needle := strings.ToLower(pattern)
			return func(line string) bool {
				return strings.Contains(strings.ToLower(line), needle)
			}, nil
		}
		return func(line string) bool {
			return strings.Contains(line, pattern)
		}, nil
	}
	expr := pattern
	if ignoreCase {
		expr = "(?i)" + expr
	}
	re, err := regexp.Compile(expr)
	if err != nil {
		return nil, err
	}
	return re.MatchString, nil
}

func searchSingleFile(
	ctx context.Context,
	filePath string,
	workDir string,
	match func(string) bool,
	remain int,
) ([]searchFilesMatch, bool, error) {
	if remain <= 0 {
		return nil, true, nil
	}
	info, err := os.Lstat(filePath)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > searchFilesMaxFileBytes {
		return nil, false, nil
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, false, nil
	}
	defer func() { _ = file.Close() }()

	probe := make([]byte, min(info.Size(), searchFilesBinaryProbeBytes))
	n, _ := io.ReadFull(file, probe)
	if bytes.IndexByte(probe[:n], 0) >= 0 {
		return nil, false, nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, false, nil
	}

	display := formatDisplayPath(filePath, workDir)
	reader := bufio.NewReaderSize(file, 32*1024)
	var (
		found   []searchFilesMatch
		lineNum int
	)
	for {
		if ctx.Err() != nil {
			return found, false, ctx.Err()
		}
		rawLine, oversized, readErr := readBoundedLine(reader, searchFilesMaxJSONLineBytes)
		if len(rawLine) > 0 || !errors.Is(readErr, io.EOF) {
			lineNum++
			if !oversized && len(rawLine) > 0 {
				text := strings.TrimRight(string(rawLine), "\r\n")
				if match(text) {
					if len(found) >= remain {
						return found, true, nil
					}
					found = append(found, searchFilesMatch{
						Path: display,
						Line: lineNum,
						Text: truncateUTF8(text, searchFilesMaxLineBytes),
					})
				}
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return found, false, nil
			}
			return found, false, nil
		}
	}
}

func matchesSearchGlob(searchRoot, filePath, rawGlob string) bool {
	negate := false
	glob := strings.TrimSpace(rawGlob)
	if strings.HasPrefix(glob, "!") {
		negate = true
		glob = strings.TrimPrefix(glob, "!")
	}
	if glob == "" {
		return true
	}
	rel, err := filepath.Rel(searchRoot, filePath)
	if err != nil {
		rel = filepath.Base(filePath)
	}
	relSlash := filepath.ToSlash(rel)
	base := filepath.Base(filePath)

	matched := false
	if ok, err := path.Match(glob, base); err == nil && ok {
		matched = true
	} else if ok, err := path.Match(glob, relSlash); err == nil && ok {
		matched = true
	} else if strings.Contains(glob, "**/") {
		suffix := strings.TrimPrefix(glob, "**/")
		if ok, err := path.Match(suffix, base); err == nil && ok {
			matched = true
		} else if ok, err := path.Match(suffix, relSlash); err == nil && ok {
			matched = true
		}
	}
	if negate {
		return !matched
	}
	return matched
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

func readRipgrepMatches(
	reader io.Reader,
	maxResults int,
	searchDir string,
	env toolcore.Environment,
	guard toolcore.PathGuard,
) ([]searchFilesMatch, bool, error) {
	buffered := bufio.NewReaderSize(reader, 32*1024)
	matches := make([]searchFilesMatch, 0, min(maxResults, 64))
	for {
		line, oversized, err := readBoundedLine(buffered, searchFilesMaxJSONLineBytes)
		if !oversized && len(line) > 0 {
			if m, ok := decodeRipgrepMatchLine(line, searchDir, env, guard); ok {
				if len(matches) >= maxResults {
					return matches, true, nil
				}
				matches = append(matches, m)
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

func decodeRipgrepMatchLine(
	line []byte,
	searchDir string,
	env toolcore.Environment,
	guard toolcore.PathGuard,
) (searchFilesMatch, bool) {
	var event rgJSONEvent
	if err := json.Unmarshal(line, &event); err != nil || event.Type != "match" {
		return searchFilesMatch{}, false
	}
	var data rgMatchData
	if err := json.Unmarshal(event.Data, &data); err != nil || data.Path.Text == "" {
		return searchFilesMatch{}, false
	}
	absPath := filepath.Clean(data.Path.Text)
	if !filepath.IsAbs(absPath) {
		absPath = filepath.Join(searchDir, absPath)
	}
	if _, err := guard.ResolveRead(env, absPath); err != nil {
		return searchFilesMatch{}, false
	}
	text := truncateUTF8(strings.TrimRight(data.Lines.Text, "\r\n"), searchFilesMaxLineBytes)
	return searchFilesMatch{
		Path: formatDisplayPath(absPath, env.WorkDir),
		Line: data.LineNumber,
		Text: text,
	}, true
}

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

func formatDisplayPath(absPath, workDir string) string {
	cleanAbs := filepath.Clean(absPath)
	if workDir != "" && platform.IsWithinRoot(workDir, cleanAbs) {
		if rel, err := filepath.Rel(workDir, cleanAbs); err == nil {
			return filepath.ToSlash(rel)
		}
	}
	return filepath.ToSlash(cleanAbs)
}

func nonNilMatches(matches []searchFilesMatch) []searchFilesMatch {
	if matches == nil {
		return []searchFilesMatch{}
	}
	return matches
}
