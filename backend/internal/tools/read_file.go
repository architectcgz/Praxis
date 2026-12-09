package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"unicode/utf8"

	"praxis/internal/platform"
)

const readFileInputSchema = `{
  "type": "object",
  "properties": {
    "path": {
      "type": "string",
      "description": "项目文件或当前会话工具输出文件的路径，可以是绝对路径或相对于项目根目录的路径"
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

// ReadFileLimits 定义 read_file 的默认读取、单次最大读取与内联编码字节上限。
type ReadFileLimits struct {
	DefaultReadBytes  int
	MaxReadBytes      int
	InlineResultBytes int
}

type readFileArguments struct {
	Path   string `json:"path"`
	Offset int64  `json:"offset,omitzero"`
	Limit  *int   `json:"limit"`
	root   string
}

func (a *readFileArguments) PathArgument() *string { return &a.Path }

// NewReadFile 构造项目目录与当前会话私有输出目录内的只读 UTF-8 文件读取工具。
func NewReadFile(limits ReadFileLimits) Tool {
	return Function[readFileArguments]{
		Name: ToolNameReadFile,
		Description: "读取项目目录或当前会话工具输出目录内已知 UTF-8 普通文件；不要用它列目录。" +
			"输入 path，可选 offset 和 limit（单位均为 UTF-8 字节）；相对路径按项目根目录解析。" +
			"返回包含 path、offset、limit、size 和 content 的 JSON 对象；内容未读完时提供 nextOffset。" +
			fmt.Sprintf(
				"单次最多读取 %d 字节原文，编码后的结果最多内联 %d 字节。",
				limits.MaxReadBytes,
				limits.InlineResultBytes,
			),
		InputSchema: json.RawMessage(
			fmt.Sprintf(readFileInputSchema, utf8.UTFMax, limits.MaxReadBytes, limits.DefaultReadBytes),
		),
		IsReadOnly:       true,
		SkipApproval:     true,
		InitiallyExposed: true,
		AllowDelegation:  true,
		DefaultArguments: func() readFileArguments {
			return readFileArguments{Limit: new(limits.DefaultReadBytes)}
		},
		PrepareArguments: func(args readFileArguments, env Environment) (readFileArguments, error) {
			if args.Path == "" {
				return args, invalidToolCallError("path", "required", errors.New("read_file requires path"))
			}
			if args.Offset < 0 {
				return args, invalidToolCallError(
					"offset",
					"invalid",
					errors.New("read_file offset cannot be negative"),
				)
			}
			if args.Limit == nil || *args.Limit < utf8.UTFMax || *args.Limit > limits.MaxReadBytes {
				return args, invalidToolCallError(
					"limit",
					"invalid",
					fmt.Errorf(
						"read_file limit must be between %d and %d bytes",
						utf8.UTFMax,
						limits.MaxReadBytes,
					),
				)
			}
			normalizedPath, root, err := normalizeReadablePath(args.Path, env)
			if err != nil {
				return args, classifyPathError("path", err)
			}
			args.Path = normalizedPath
			args.root = root
			return args, nil
		},
		Execute: func(ctx context.Context, args readFileArguments, env Environment) (ToolResult, error) {
			return readFile(ctx, args, env, limits)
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

// readFile 分段读取项目目录或当前会话私有输出目录内的普通 UTF-8 文件。
func readFile(
	ctx context.Context,
	args readFileArguments,
	env Environment,
	limits ReadFileLimits,
) (ToolResult, error) {
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}
	realPath, err := resolveReadableFile(args.root, args.Path, env.OutputDirectory)
	if err != nil {
		return ToolResult{}, err
	}
	file, err := os.Open(realPath)
	if err != nil {
		return ToolResult{}, toolExecutionFailedError("", fmt.Errorf("open file: %w", err))
	}
	defer file.Close()

	fileInfo, err := file.Stat()
	if err != nil {
		return ToolResult{}, toolExecutionFailedError("", fmt.Errorf("stat file: %w", err))
	}
	if !fileInfo.Mode().IsRegular() {
		return ToolResult{}, invalidToolCallError("path", "invalid", platform.ErrNotRegularFile)
	}
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}

	fileSize := fileInfo.Size()
	offset := min(args.Offset, fileSize)
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		return ToolResult{}, toolExecutionFailedError("", fmt.Errorf("seek file: %w", err))
	}
	available := fileSize - offset
	// 多读最多 UTFMax-1 字节，用于识别落在读取上限边界上的多字节 UTF-8 字符。
	readLimit := min(available, int64(*args.Limit+utf8.UTFMax-1))
	raw, err := io.ReadAll(io.LimitReader(file, readLimit))
	if err != nil {
		return ToolResult{}, toolExecutionFailedError("", fmt.Errorf("read file: %w", err))
	}
	if err := ctx.Err(); err != nil {
		return ToolResult{}, err
	}

	contentEnd, err := contentEndAtLimit(raw, *args.Limit)
	if err != nil {
		return ToolResult{}, toolExecutionFailedError("", err)
	}
	encoded, err := encodeBoundedReadOutput(
		args,
		offset,
		fileSize,
		raw[:contentEnd],
		limits.InlineResultBytes,
	)
	if err != nil {
		return ToolResult{}, toolExecutionFailedError("", err)
	}
	return NewToolSuccess(string(encoded)), nil
}

// normalizeReadablePath 在 Prepare 阶段按项目根目录与当前会话私有输出目录做纯词法防逃逸，并锁定命中的根目录。
func normalizeReadablePath(path string, env Environment) (string, string, error) {
	normalized, projectErr := normalizePathInRoot(env.ProjectPath, path)
	if projectErr == nil {
		return normalized, env.ProjectPath, nil
	}
	if errors.Is(projectErr, platform.ErrPathOutsideRoot) && env.OutputDirectory != "" {
		if spillPath, spillErr := normalizePathInRoot(env.OutputDirectory, path); spillErr == nil {
			return spillPath, env.OutputDirectory, nil
		}
	}
	return "", "", projectErr
}

// resolveReadableFile 在执行前对 Prepare 锁定的目标根目录做真实符号链接与普通文件实检。
func resolveReadableFile(root, targetPath, outputDir string) (string, error) {
	if outputDir != "" && root == outputDir {
		if _, err := platform.LstatDir(root); err != nil {
			return "", classifyPathError("path", err)
		}
	}
	realPath, err := platform.ResolveInRoot(root, targetPath)
	if err != nil {
		return "", classifyPathError("path", err)
	}
	// 打开前核验为普通文件，避免 Unix 下 os.Open 阻塞在 FIFO 等特殊文件上。
	info, err := os.Stat(realPath)
	if err != nil {
		return "", toolExecutionFailedError("", fmt.Errorf("inspect file: %w", err))
	}
	if !info.Mode().IsRegular() {
		return "", invalidToolCallError("path", "invalid", platform.ErrNotRegularFile)
	}
	return realPath, nil
}

// contentEndAtLimit 返回不超过 limit 字节的完整 UTF-8 字符边界。
func contentEndAtLimit(content []byte, limit int) (int, error) {
	end := 0
	for index := 0; index < len(content) && index < limit; {
		runeValue, size := utf8.DecodeRune(content[index:])
		if runeValue == utf8.RuneError && size == 1 {
			return 0, errors.New("read_file supports UTF-8 text files only")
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
			return nil, errors.New("read_file could not encode its result")
		}
		if len(candidate) <= inlineBytes {
			best, encoded, low = middle, candidate, middle+1
			continue
		}
		high = middle - 1
	}
	if best < 0 {
		return nil, errors.New("read_file result metadata exceeds the size limit")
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
