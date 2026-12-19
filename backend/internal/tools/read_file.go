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
	"strings"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/toolcore"
)

const (
	readFileDefaultBytes = 32 * 1024
	readFileMaxBytes     = 48 * 1024
)

var readFileSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "File path to read (absolute or relative to the working directory)."
    },
    "startLine": {
      "type": "integer",
      "minimum": 1,
      "description": "1-based inclusive start line (cannot be combined with offset)."
    },
    "endLine": {
      "type": "integer",
      "minimum": 1,
      "description": "1-based inclusive end line (cannot be combined with offset)."
    },
    "offset": {
      "type": "integer",
      "minimum": 0,
      "description": "0-based byte offset for chunked reading (cannot be combined with startLine/endLine)."
    },
    "limit": {
      "type": "integer",
      "minimum": 4,
      "maximum": 49152,
      "description": "Maximum raw bytes to read (default 32768, max 49152)."
    }
  },
  "required": ["path"],
  "additionalProperties": false
}`)

type readFileArgs struct {
	Path      string `json:"path"`
	StartLine *int   `json:"startLine,omitempty"`
	EndLine   *int   `json:"endLine,omitempty"`
	Offset    *int64 `json:"offset,omitempty"`
	Limit     *int   `json:"limit,omitempty"`
}

type readFileOutput struct {
	Path            string `json:"path"`
	StartLine       *int   `json:"startLine,omitempty"`
	EndLine         *int   `json:"endLine,omitempty"`
	Offset          *int64 `json:"offset,omitempty"`
	Size            int64  `json:"size"`
	Content         string `json:"content"`
	NextLine        *int   `json:"nextLine,omitempty"`
	NextOffset      *int64 `json:"nextOffset,omitempty"`
	EncodingWarning string `json:"encodingWarning,omitempty"`
}

// NewReadFile 构造基于 PathGuard 的本地只读文件读取工具，支持行区间/字节偏移读取与非 UTF-8 兜底。
func NewReadFile(guard toolcore.PathGuard) toolcore.Tool {
	return toolcore.Function[readFileArgs]{
		Name: ToolNameReadFile,
		Description: "Read a local regular file by 1-based line range (startLine/endLine) " +
			"or 0-based byte offset. Preferred over shell commands; protects sensitive paths.",
		InputSchema:  readFileSchema,
		ReadOnly:     true,
		SkipApproval: true,
		DefaultArgs: func() readFileArgs {
			return readFileArgs{Limit: new(readFileDefaultBytes)}
		},
		ValidateArgs: func(_ context.Context, env toolcore.Environment, args readFileArgs) (readFileArgs, error) {
			hasLines := args.StartLine != nil || args.EndLine != nil
			if args.Offset != nil && hasLines {
				return args, core.NewError(
					core.ErrInvalidInput,
					"read_file 不能同时指定 offset 与 startLine/endLine。",
					errors.New("read_file cannot combine offset with line range"),
				)
			}
			if args.StartLine != nil && *args.StartLine < 1 {
				return args, core.NewError(
					core.ErrInvalidInput,
					"startLine 必须大于等于 1。",
					errors.New("startLine must be >= 1"),
				)
			}
			if args.EndLine != nil && *args.EndLine < 1 {
				return args, core.NewError(
					core.ErrInvalidInput,
					"endLine 必须大于等于 1。",
					errors.New("endLine must be >= 1"),
				)
			}
			if args.StartLine != nil && args.EndLine != nil && *args.EndLine < *args.StartLine {
				return args, core.NewError(
					core.ErrInvalidInput,
					"endLine 不能小于 startLine。",
					errors.New("endLine cannot be less than startLine"),
				)
			}
			if args.Offset != nil && *args.Offset < 0 {
				return args, core.NewError(
					core.ErrInvalidInput,
					"offset 不能为负数。",
					errors.New("offset cannot be negative"),
				)
			}
			if args.Limit == nil {
				args.Limit = new(readFileDefaultBytes)
			}
			if *args.Limit < utf8.UTFMax || *args.Limit > readFileMaxBytes {
				return args, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("limit 必须在 %d 到 %d 字节之间。", utf8.UTFMax, readFileMaxBytes),
					errors.New("read_file limit out of range"),
				)
			}
			resolved, err := guard.ResolveRead(env, args.Path)
			if err != nil {
				return args, err
			}
			args.Path = resolved
			return args, nil
		},
		Execute: func(ctx context.Context, _ toolcore.Environment, args readFileArgs) (toolcore.ToolResult, error) {
			return executeReadFile(ctx, args)
		},
	}
}

func executeReadFile(ctx context.Context, args readFileArgs) (toolcore.ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
	}
	info, err := os.Stat(args.Path)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrNotFound,
			"目标文件不可访问或不存在。",
			fmt.Errorf("stat %q: %w", args.Path, err),
		)
	}
	if !info.Mode().IsRegular() {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"read_file 仅支持读取普通文件，查看目录请使用 list_dir。",
			fmt.Errorf("path %q is not a regular file", args.Path),
		)
	}

	file, err := os.Open(args.Path)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"打开目标文件失败。",
			fmt.Errorf("open %q: %w", args.Path, err),
		)
	}
	defer func() { _ = file.Close() }()

	if args.Offset != nil {
		return readFileBytes(file, args.Path, info.Size(), *args.Offset, *args.Limit)
	}
	return readFileLines(ctx, file, args.Path, info.Size(), args.StartLine, args.EndLine, *args.Limit)
}

func readFileBytes(file *os.File, path string, size, rawOffset int64, limit int) (toolcore.ToolResult, error) {
	offset := min(rawOffset, size)
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"定位文件偏移失败。",
			fmt.Errorf("seek %q: %w", path, err),
		)
	}
	raw, err := io.ReadAll(io.LimitReader(file, int64(limit+utf8.UTFMax-1)))
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"读取文件内容失败。",
			fmt.Errorf("read %q: %w", path, err),
		)
	}
	if bytes.IndexByte(raw, 0) >= 0 {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"目标文件包含 NUL 字节，疑似二进制文件，不支持文本读取。",
			fmt.Errorf("binary file detected: %q", path),
		)
	}

	end := trimToByteBoundary(raw, limit)
	text, warning := decodeTextFallback(raw[:end])
	out := readFileOutput{
		Path:            path,
		Offset:          new(offset),
		Size:            size,
		Content:         text,
		EncodingWarning: warning,
	}
	if next := offset + int64(end); next < size {
		out.NextOffset = new(next)
	}
	return jsonResult(out)
}

func readFileLines(
	ctx context.Context,
	file *os.File,
	path string,
	size int64,
	rawStart, endLine *int,
	limit int,
) (toolcore.ToolResult, error) {
	startLine := 1
	if rawStart != nil {
		startLine = *rawStart
	}
	reader := bufio.NewReaderSize(file, 32*1024)
	var offset int64
	curLine := 1

	for curLine < startLine {
		if err := ctx.Err(); err != nil {
			return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
		}
		frag, err := reader.ReadSlice('\n')
		offset += int64(len(frag))
		if err == nil {
			curLine++
			continue
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return jsonResult(readFileOutput{
				Path:      path,
				StartLine: new(startLine),
				Size:      max(size, offset),
			})
		}
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"读取文件内容失败。",
			fmt.Errorf("scan %q: %w", path, err),
		)
	}

	var (
		buf        []byte
		linesRead  int
		reachedEOF bool
		partial    bool
	)
	for endLine == nil || curLine <= *endLine {
		if err := ctx.Err(); err != nil {
			return toolcore.ToolResult{}, core.WrapError(core.ErrorKindOf(err), "", err)
		}
		remain := limit - len(buf)
		if remain <= 0 {
			break
		}
		line, complete, eof, err := readLineBounded(reader, remain+utf8.UTFMax-1)
		if err != nil {
			return toolcore.ToolResult{}, core.NewError(
				core.ErrInternal,
				"读取文件内容失败。",
				fmt.Errorf("read line %q: %w", path, err),
			)
		}
		if len(line) == 0 && eof {
			reachedEOF = true
			break
		}
		if complete && len(buf)+len(line) <= limit {
			buf = append(buf, line...)
			linesRead++
			curLine++
			if eof {
				reachedEOF = true
				break
			}
			continue
		}
		if linesRead > 0 {
			break
		}
		end := trimToByteBoundary(line, limit)
		buf = append(buf, line[:end]...)
		linesRead = 1
		partial = true
		break
	}

	if bytes.IndexByte(buf, 0) >= 0 {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInvalidInput,
			"目标文件包含 NUL 字节，疑似二进制文件，不支持文本读取。",
			fmt.Errorf("binary file detected: %q", path),
		)
	}
	text, warning := decodeTextFallback(buf)
	out := readFileOutput{
		Path:            path,
		Size:            max(size, offset+int64(len(buf))),
		Content:         text,
		EncodingWarning: warning,
	}
	if linesRead > 0 {
		lastLine := startLine + linesRead - 1
		out.StartLine = new(startLine)
		out.EndLine = new(lastLine)
		if partial && offset+int64(len(buf)) < out.Size {
			out.NextOffset = new(offset + int64(len(buf)))
		} else if !reachedEOF && offset+int64(len(buf)) < out.Size {
			out.NextLine = new(lastLine + 1)
		}
	}
	return jsonResult(out)
}

func readLineBounded(r *bufio.Reader, maxBytes int) ([]byte, bool, bool, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		line = append(line, frag...)
		switch {
		case err == nil:
			return line, true, false, nil
		case errors.Is(err, io.EOF):
			return line, true, true, nil
		case errors.Is(err, bufio.ErrBufferFull):
			if len(line) >= maxBytes {
				return line, false, false, nil
			}
		default:
			return nil, false, false, err
		}
	}
}

func trimToByteBoundary(raw []byte, limit int) int {
	if len(raw) <= limit {
		return len(raw)
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(raw[cut]) {
		cut--
	}
	if cut == 0 {
		return limit
	}
	return cut
}

func decodeTextFallback(raw []byte) (string, string) {
	if utf8.Valid(raw) {
		return string(raw), ""
	}
	return strings.ToValidUTF8(string(raw), "\uFFFD"), "file contains non-UTF-8 bytes replaced with U+FFFD"
}
