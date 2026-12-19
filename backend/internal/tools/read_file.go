package tools

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

var (
	errReadNonUTF8          = errors.New("read_file supports UTF-8 text files only")
	errReadMetadataTooLarge = errors.New("read_file result metadata exceeds the size limit")
)

const readFileInputSchema = `{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "File path to read (absolute or relative to the active working directory)"
    },
    "startLine": {
      "type": "integer",
      "minimum": 1,
      "description": "1-based inclusive start line for line-range reading; cannot be combined with offset"
    },
    "endLine": {
      "type": "integer",
      "minimum": 1,
      "description": "1-based inclusive end line (omitted reads to EOF or limit; defaults startLine to 1); no offset"
    },
    "offset": {
      "type": "integer",
      "minimum": 0,
      "description": "0-based UTF-8 byte offset for byte-range reading; cannot be combined with startLine/endLine"
    },
    "limit": {
      "type": "integer",
      "minimum": %d,
      "maximum": %d,
      "description": "Maximum UTF-8 bytes to read (defaults to %d); encoded output is still capped by inline limit"
    }
  },
  "required": ["path"],
  "additionalProperties": false
}`

const (
	readFileDefaultBytes    = 32 * 1024
	readFileMaxBytes        = 50 * 1024
	readFileLineBufferBytes = 32 * 1024
)

type readFileArguments struct {
	Path      string `json:"path"`
	StartLine *int   `json:"startLine,omitempty"`
	EndLine   *int   `json:"endLine,omitempty"`
	Offset    *int64 `json:"offset,omitempty"`
	Limit     *int   `json:"limit"`
}

// NewReadFile 构造本地只读 UTF-8 文件读取工具，支持按 1 基行号区间或 UTF-8 字节偏移分段读取。
func NewReadFile() Tool {
	schema := json.RawMessage(
		fmt.Sprintf(readFileInputSchema, utf8.UTFMax, readFileMaxBytes, readFileDefaultBytes),
	)
	return Function[readFileArguments]{
		Name: ToolNameReadFile,
		Description: "Preferred tool for reading local UTF-8 regular files (use instead of shell commands like cat/head/tail/sed or Get-Content); " +
			"do not use it to list directories. Supports two mutually exclusive modes: " +
			"1) Line mode: pass startLine/endLine (1-based inclusive) to inspect exact line ranges; " +
			"2) Byte mode: pass offset (0-based UTF-8 bytes) to continue very long lines or spilled logs. " +
			"Omitting both reads complete lines from line 1 up to limit. Relative paths resolve from the current working directory; " +
			"absolute paths are also supported. Line mode returns JSON with startLine/endLine, size, content, and " +
			"nextLine (or nextOffset if a single line exceeds limit). Byte mode returns offset, size, content, and " +
			"nextOffset when truncated. " +
			fmt.Sprintf(
				"Reads up to %d raw bytes per call; encoded output is capped at %d inline bytes.",
				readFileMaxBytes,
				InlineResultBytes,
			),
		InputSchema:       schema,
		InputSchemaObject: decodeStaticSchemaObject(schema),
		IsReadOnly:        true,
		SkipApproval:      true,
		InitiallyExposed:  true,
		AllowDelegation:   true,
		DefaultArguments: func() readFileArguments {
			return readFileArguments{Limit: new(readFileDefaultBytes)}
		},
		PrepareArguments: func(args readFileArguments, env Environment) (readFileArguments, *CallError) {
			hasLineRange := args.StartLine != nil || args.EndLine != nil
			if args.Offset != nil && hasLineRange {
				return args, invalidToolCallError(
					"startLine",
					"invalid",
					"read_file cannot combine offset with startLine or endLine.",
					nil,
				)
			}
			if args.StartLine != nil && *args.StartLine < 1 {
				return args, invalidToolCallError(
					"startLine",
					"invalid",
					"read_file startLine must be at least 1.",
					nil,
				)
			}
			if args.EndLine != nil && *args.EndLine < 1 {
				return args, invalidToolCallError(
					"endLine",
					"invalid",
					"read_file endLine must be at least 1.",
					nil,
				)
			}
			if args.StartLine != nil && args.EndLine != nil && *args.EndLine < *args.StartLine {
				return args, invalidToolCallError(
					"endLine",
					"invalid",
					"read_file endLine cannot be less than startLine.",
					nil,
				)
			}
			if args.Offset != nil && *args.Offset < 0 {
				return args, invalidToolCallError(
					"offset",
					"invalid",
					"read_file offset cannot be negative.",
					nil,
				)
			}
			if args.Limit == nil || *args.Limit < utf8.UTFMax || *args.Limit > readFileMaxBytes {
				return args, invalidToolCallError(
					"limit",
					"invalid",
					fmt.Sprintf(
						"read_file limit must be between %d and %d bytes.",
						utf8.UTFMax,
						readFileMaxBytes,
					),
					nil,
				)
			}
			// 必填路径：不接受空值，纯词法规范化为绝对路径并冻结。
			normalizedPath, pathErr := preparePath(env.WorkDir, args.Path, false)
			if pathErr != nil {
				return args, pathErr
			}
			args.Path = normalizedPath
			return args, nil
		},
		Execute: func(ctx context.Context, args readFileArguments, _ Environment) ToolResult {
			return readFile(ctx, args)
		},
	}
}

// readFileOffsetOutput 是显式按字节偏移读取模式的返回结构。
type readFileOffsetOutput struct {
	Offset     int64  `json:"offset"`
	Size       int64  `json:"size"`
	Content    string `json:"content"`
	NextOffset *int64 `json:"nextOffset,omitempty"`
}

// readFileLineOutput 是按 1 基行号区间读取模式的返回结构；
// 整行截断时返回 nextLine，仅当单行自身超限被拦腰截断时返回 nextOffset 供字节模式续读。
type readFileLineOutput struct {
	StartLine  *int   `json:"startLine,omitempty"`
	EndLine    *int   `json:"endLine,omitempty"`
	Size       int64  `json:"size"`
	Content    string `json:"content"`
	NextLine   *int   `json:"nextLine,omitempty"`
	NextOffset *int64 `json:"nextOffset,omitempty"`
}

// readFile 分段读取本地普通 UTF-8 文件；显式传 offset 时走字节随机读，否则走按行顺序读。
func readFile(ctx context.Context, args readFileArguments) ToolResult {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}
	// 执行前实检为存在的普通文件，避免 Unix 下 os.Open 阻塞在 FIFO 等特殊文件上。
	if _, pathErr := statTarget(args.Path, pathKindFile); pathErr != nil {
		return pathErr.Result()
	}
	file, err := os.Open(args.Path)
	if err != nil {
		cause := fmt.Errorf("open file: %w", err)
		switch {
		case errors.Is(err, os.ErrNotExist):
			return toolExecutionFailedResult("The requested file does not exist.", cause)
		case errors.Is(err, os.ErrPermission):
			return toolExecutionFailedResult("Permission denied while opening the requested file.", cause)
		default:
			return toolExecutionFailedResult("Failed to open the requested file.", cause)
		}
	}
	defer file.Close()

	fileInfo, err := file.Stat()
	if err != nil {
		return toolExecutionFailedResult("Failed to inspect the requested file.", fmt.Errorf("stat file: %w", err))
	}
	if !fileInfo.Mode().IsRegular() {
		return invalidToolCallError(
			"path",
			"invalid",
			"Path must refer to a regular file.",
			platform.ErrNotRegularFile,
		).Result()
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}

	if args.Offset != nil {
		return readFileByOffset(ctx, file, fileInfo.Size(), *args.Offset, *args.Limit)
	}
	return readFileByLines(ctx, file, fileInfo.Size(), args.StartLine, args.EndLine, *args.Limit)
}

// readFileByOffset 按 UTF-8 字节偏移直接 Seek 并读取，供大文件或单行超长文本续读使用。
func readFileByOffset(ctx context.Context, file *os.File, fileSize, rawOffset int64, limit int) ToolResult {
	offset := min(rawOffset, fileSize)
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return toolExecutionFailedResult("Failed to seek within the requested file.", fmt.Errorf("seek file: %w", err))
	}
	available := fileSize - offset
	// 多读最多 UTFMax-1 字节，用于识别落在读取上限边界上的多字节 UTF-8 字符。
	readLimit := min(available, int64(limit+utf8.UTFMax-1))
	raw, err := io.ReadAll(io.LimitReader(file, readLimit))
	if err != nil {
		return toolExecutionFailedResult("Failed to read the requested file.", fmt.Errorf("read file: %w", err))
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}

	contentEnd, err := contentEndAtLimit(raw, limit)
	if err != nil {
		return toolExecutionFailedResult("read_file supports UTF-8 text files only.", err)
	}
	output := readFileOffsetOutput{
		Offset: offset,
		Size:   fileSize,
	}
	encoded, err := output.encode(raw[:contentEnd])
	if err != nil {
		return encodeReadFileErrorResult(err)
	}
	return NewToolSuccess(string(encoded))
}

// readFileByLines 按 1 基行号区间顺序读取整行；当首行自身超过字节上限时按合法 UTF-8 边界截断。
func readFileByLines(
	ctx context.Context,
	file *os.File,
	fileSize int64,
	rawStartLine *int,
	endLine *int,
	limit int,
) ToolResult {
	startLine := 1
	if rawStartLine != nil {
		startLine = *rawStartLine
	}
	explicitLineRange := rawStartLine != nil || endLine != nil

	reader := bufio.NewReaderSize(file, readFileLineBufferBytes)
	startOffset := int64(0)
	currentLine := 1
	for currentLine < startLine {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
		}
		fragment, err := reader.ReadSlice('\n')
		startOffset += int64(len(fragment))
		switch {
		case err == nil:
			currentLine++
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF):
			output := readFileLineOutput{
				StartLine: new(startLine),
				Size:      max(fileSize, startOffset),
			}
			encoded, encodeErr := output.marshalInline()
			if encodeErr != nil {
				return encodeReadFileErrorResult(encodeErr)
			}
			return NewToolSuccess(string(encoded))
		default:
			return toolExecutionFailedResult("Failed to read the requested file.", fmt.Errorf("read file: %w", err))
		}
	}

	remainingBytes := max(fileSize-startOffset, 0)
	buf := make([]byte, 0, int(min(remainingBytes, int64(limit))))
	lineEnds := make([]int, 0, 64)
	partialLine := false
	reachedEOF := false

	for endLine == nil || currentLine <= *endLine {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
		}
		remaining := limit - len(buf)
		if remaining <= 0 {
			break
		}
		lineBytes, complete, eof, err := readNextLineBounded(reader, remaining+utf8.UTFMax-1)
		if err != nil {
			return toolExecutionFailedResult("Failed to read the requested file.", fmt.Errorf("read file: %w", err))
		}
		if len(lineBytes) == 0 && eof {
			reachedEOF = true
			break
		}
		if complete && len(buf)+len(lineBytes) <= limit {
			buf = append(buf, lineBytes...)
			lineEnds = append(lineEnds, len(buf))
			currentLine++
			if eof {
				reachedEOF = true
				break
			}
			continue
		}
		// 已收集至少 1 个完整行时直接按整行边界收口，不把下一行拦腰截断。
		if len(lineEnds) > 0 {
			break
		}
		// 单行自身超出 limit：在当前行内按完整 UTF-8 字符边界截断，并通过 nextOffset 允许续读。
		contentEnd, utf8Err := contentEndAtLimit(lineBytes, limit)
		if utf8Err != nil {
			return toolExecutionFailedResult("read_file supports UTF-8 text files only.", utf8Err)
		}
		buf = append(buf, lineBytes[:contentEnd]...)
		partialLine = true
		break
	}

	output := readFileLineOutput{
		Size: max(fileSize, startOffset+int64(len(buf))),
	}
	var (
		encoded   []byte
		encodeErr error
	)
	switch {
	case len(buf) == 0:
		if explicitLineRange {
			output.StartLine = new(startLine)
		}
		encoded, encodeErr = output.marshalInline()
	case partialLine:
		encoded, encodeErr = output.encodePartialLine(buf, startLine, startOffset)
	default:
		if !utf8.Valid(buf) {
			return toolExecutionFailedResult("read_file supports UTF-8 text files only.", errReadNonUTF8)
		}
		encoded, encodeErr = output.encodeLines(buf, startLine, startOffset, lineEnds, reachedEOF)
	}
	if encodeErr != nil {
		return encodeReadFileErrorResult(encodeErr)
	}
	return NewToolSuccess(string(encoded))
}

// readNextLineBounded 读取下一行至换行符、EOF 或达到 maxBytes 上限。
func readNextLineBounded(reader *bufio.Reader, maxBytes int) ([]byte, bool, bool, error) {
	var line []byte
	for {
		fragment, err := reader.ReadSlice('\n')
		line = append(line, fragment...)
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

func encodeReadFileErrorResult(err error) ToolResult {
	if errors.Is(err, errReadMetadataTooLarge) {
		return toolExecutionFailedResult("read_file result metadata exceeds the inline size limit.", err)
	}
	return toolExecutionFailedResult("Failed to encode read_file output.", err)
}

func (o readFileOffsetOutput) encode(content []byte) ([]byte, error) {
	return encodeBoundedUTF8(content, func(text string) ([]byte, error) {
		candidate := o
		candidate.Content = text
		if contentEnd := o.Offset + int64(len(text)); contentEnd < o.Size {
			candidate.NextOffset = new(contentEnd)
		}
		return marshalReadFileJSON(candidate)
	})
}

func (o readFileLineOutput) marshalInline() ([]byte, error) {
	encoded, err := marshalReadFileJSON(o)
	if err != nil {
		return nil, err
	}
	if len(encoded) > InlineResultBytes {
		return nil, errReadMetadataTooLarge
	}
	return encoded, nil
}

// encodeLines 优先按完整行边界控制编码后字节不超过内联上限，仅当首行超限时回退按 UTF-8 字符二分。
func (o readFileLineOutput) encodeLines(
	content []byte,
	startLine int,
	startOffset int64,
	lineEnds []int,
	reachedEOF bool,
) ([]byte, error) {
	marshalLines := func(lineCount int, hasMore bool) ([]byte, error) {
		endLine := startLine + lineCount - 1
		candidate := o
		candidate.StartLine = new(startLine)
		candidate.EndLine = new(endLine)
		candidate.Content = string(content[:lineEnds[lineCount-1]])
		if hasMore {
			candidate.NextLine = new(endLine + 1)
		}
		return marshalReadFileJSON(candidate)
	}

	// 快速路径：绝大多数情况下全部完整行编码后直接落在内联上限内，无需二分。
	hasMoreAll := !reachedEOF && startOffset+int64(len(content)) < o.Size
	fullEncoded, err := marshalLines(len(lineEnds), hasMoreAll)
	if err != nil {
		return nil, err
	}
	if len(fullEncoded) <= InlineResultBytes {
		return fullEncoded, nil
	}

	// 按完整行边界二分，保留不超出内联上限的最大整行数。
	low, high, best := 1, len(lineEnds)-1, 0
	var bestEncoded []byte
	for low <= high {
		middle := low + (high-low)/2
		candidate, encodeErr := marshalLines(middle, true)
		if encodeErr != nil {
			return nil, encodeErr
		}
		if len(candidate) <= InlineResultBytes {
			best, bestEncoded, low = middle, candidate, middle+1
			continue
		}
		high = middle - 1
	}
	if best > 0 {
		return bestEncoded, nil
	}
	// 首行经 JSON 转义后仍超内联上限，回退到首行内的 UTF-8 字符边界二分。
	return o.encodePartialLine(content[:lineEnds[0]], startLine, startOffset)
}

func (o readFileLineOutput) encodePartialLine(content []byte, lineNumber int, startOffset int64) ([]byte, error) {
	return encodeBoundedUTF8(content, func(text string) ([]byte, error) {
		candidate := o
		candidate.StartLine = new(lineNumber)
		candidate.EndLine = new(lineNumber)
		candidate.Content = text
		if contentEnd := startOffset + int64(len(text)); contentEnd < o.Size {
			candidate.NextOffset = new(contentEnd)
		}
		return marshalReadFileJSON(candidate)
	})
}

func marshalReadFileJSON(value any) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode read_file output: %w", err)
	}
	return encoded, nil
}

// encodeBoundedUTF8 优先直出完整文本，仅在 JSON 编码超出内联上限时按 UTF-8 字符边界二分截断。
func encodeBoundedUTF8(content []byte, marshal func(string) ([]byte, error)) ([]byte, error) {
	fullEncoded, err := marshal(string(content))
	if err != nil {
		return nil, err
	}
	if len(fullEncoded) <= InlineResultBytes {
		return fullEncoded, nil
	}

	ends := utf8RuneEnds(content)
	low, high, best := 0, len(ends)-1, -1
	var bestEncoded []byte
	for low <= high {
		middle := low + (high-low)/2
		candidate, encodeErr := marshal(string(content[:ends[middle]]))
		if encodeErr != nil {
			return nil, encodeErr
		}
		if len(candidate) <= InlineResultBytes {
			best, bestEncoded, low = middle, candidate, middle+1
			continue
		}
		high = middle - 1
	}
	if best < 0 || (len(content) > 0 && ends[best] == 0) {
		return nil, errReadMetadataTooLarge
	}
	return bestEncoded, nil
}

// contentEndAtLimit 返回不超过 limit 字节的完整 UTF-8 字符边界。
func contentEndAtLimit(content []byte, limit int) (int, error) {
	end := 0
	for index := 0; index < len(content) && index < limit; {
		runeValue, size := utf8.DecodeRune(content[index:])
		if runeValue == utf8.RuneError && size == 1 {
			return 0, errReadNonUTF8
		}
		if index+size > limit {
			break
		}
		index += size
		end = index
	}
	return end, nil
}

func utf8RuneEnds(content []byte) []int {
	ends := make([]int, 1, len(content)+1)
	for index := 0; index < len(content); {
		_, size := utf8.DecodeRune(content[index:])
		index += size
		ends = append(ends, index)
	}
	return ends
}
