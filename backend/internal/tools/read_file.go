package tools

import (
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
      "description": "要读取的文件路径，可以是任意本地绝对路径或相对于当前项目根目录的路径"
    },
    "offset": {
      "type": "integer",
      "minimum": 0,
      "description": "以 UTF-8 字节计的零基偏移量"
    },
    "limit": {
      "type": "integer",
      "minimum": %d,
      "maximum": %d,
      "description": "读取原文的最大 UTF-8 字节数，省略时为 %d 字节；编码后结果仍受内联上限约束"
    }
  },
  "required": ["path"],
  "additionalProperties": false
}`

const (
	readFileDefaultBytes = 32 * 1024
	readFileMaxBytes     = 50 * 1024
)

type readFileArguments struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitzero"`
	Limit  *int   `json:"limit"`
}

// NewReadFile 构造本地只读 UTF-8 文件读取工具，相对路径默认以当前项目根目录解析，支持绝对与跨目录路径。
func NewReadFile() Tool {
	return Function[readFileArguments]{
		Name: ToolNameReadFile,
		Description: "读取本地已知 UTF-8 普通文件；不要用它列目录。" +
			"输入 path，可选 offset 和 limit（单位均为 UTF-8 字节）；相对路径按项目根目录解析，也支持任意本机绝对路径。" +
			"返回包含 path、offset、limit、size 和 content 的 JSON 对象；内容未读完时提供 nextOffset。" +
			fmt.Sprintf(
				"单次最多读取 %d 字节原文，编码后的结果最多内联 %d 字节。",
				readFileMaxBytes,
				InlineResultBytes,
			),
		InputSchema: json.RawMessage(
			fmt.Sprintf(readFileInputSchema, utf8.UTFMax, readFileMaxBytes, readFileDefaultBytes),
		),
		IsReadOnly:       true,
		SkipApproval:     true,
		InitiallyExposed: true,
		AllowDelegation:  true,
		DefaultArguments: func() readFileArguments {
			return readFileArguments{Limit: new(readFileDefaultBytes)}
		},
		PrepareArguments: func(args readFileArguments, env Environment) (readFileArguments, *CallError) {
			if args.Offset < 0 {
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
			normalizedPath, pathErr := preparePath(env.ProjectPath, args.Path, false)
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

type readFileOutput struct {
	Path       string `json:"path"`
	Offset     int64  `json:"offset"`
	Limit      int    `json:"limit"`
	Size       int64  `json:"size"`
	Content    string `json:"content"`
	NextOffset *int64 `json:"nextOffset,omitempty"`
}

// readFile 分段读取本地普通 UTF-8 文件。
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

	fileSize := fileInfo.Size()
	offset := min(args.Offset, fileSize)
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return toolExecutionFailedResult("Failed to seek within the requested file.", fmt.Errorf("seek file: %w", err))
	}
	available := fileSize - offset
	// 多读最多 UTFMax-1 字节，用于识别落在读取上限边界上的多字节 UTF-8 字符。
	readLimit := min(available, int64(*args.Limit+utf8.UTFMax-1))
	raw, err := io.ReadAll(io.LimitReader(file, readLimit))
	if err != nil {
		return toolExecutionFailedResult("Failed to read the requested file.", fmt.Errorf("read file: %w", err))
	}
	if ctxErr := ctx.Err(); ctxErr != nil {
		return NewToolInterrupted(core.ToolInterruptCanceled, toolCanceledMessage, ctxErr)
	}

	contentEnd, err := contentEndAtLimit(raw, *args.Limit)
	if err != nil {
		return toolExecutionFailedResult("read_file supports UTF-8 text files only.", err)
	}
	encoded, err := encodeBoundedReadOutput(
		args,
		offset,
		fileSize,
		raw[:contentEnd],
		InlineResultBytes,
	)
	if err != nil {
		if errors.Is(err, errReadMetadataTooLarge) {
			return toolExecutionFailedResult("read_file result metadata exceeds the inline size limit.", err)
		}
		return toolExecutionFailedResult("Failed to encode read_file output.", err)
	}
	return NewToolSuccess(string(encoded))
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

// encodeBoundedReadOutput 保留 JSON 编码总字节不超过内联上限的最长 UTF-8 前缀。
func encodeBoundedReadOutput(
	args readFileArguments,
	offset int64,
	fileSize int64,
	content []byte,
	inlineBytes int,
) ([]byte, error) {
	ends := utf8RuneEnds(content)
	low, high, best := 0, len(ends)-1, -1
	var encoded []byte
	for low <= high {
		middle := low + (high-low)/2
		contentEnd := ends[middle]
		candidate, err := encodeReadFileOutput(args, offset, fileSize, string(content[:contentEnd]))
		if err != nil {
			return nil, fmt.Errorf("encode read_file output: %w", err)
		}
		if len(candidate) <= inlineBytes {
			best, encoded, low = middle, candidate, middle+1
			continue
		}
		high = middle - 1
	}
	if best < 0 {
		return nil, errReadMetadataTooLarge
	}
	return encoded, nil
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

func encodeReadFileOutput(
	args readFileArguments,
	offset int64,
	fileSize int64,
	content string,
) ([]byte, error) {
	contentEnd := offset + int64(len(content))
	output := readFileOutput{
		Path:    args.Path,
		Offset:  offset,
		Limit:   *args.Limit,
		Size:    fileSize,
		Content: content,
	}
	if contentEnd < fileSize {
		output.NextOffset = new(contentEnd)
	}
	return json.Marshal(output)
}
