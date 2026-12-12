// Package jsonl 提供零业务语义的字节行追加、O(1) 尾行修复与 64 KiB 块缓冲反向读取原语。
package jsonl

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"praxis/core"
	"praxis/internal/platform"
)

const readBlockSize = 64 * 1024

var errFileClosed = errors.New("jsonl file is closed")

// Line 表示日志文件中的一条完整物理字节行（正常落盘行以 '\n' 结尾；仅首行末尾缺换行时可能不含 '\n'）。
type Line struct {
	Offset int64
	Length int64
	Data   []byte
}

// HasTrailingNewline 判断当前行数据是否以 '\n' 结尾。
func (l Line) HasTrailingNewline() bool {
	return len(l.Data) > 0 && l.Data[len(l.Data)-1] == '\n'
}

// Create 以不覆盖方式建立 0 字节空日志文件。
func Create(ctx context.Context, path string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create jsonl directory for %s: %w", path, err),
		)
	}
	if _, err := platform.LstatDir(dir); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("verify jsonl directory %s: %w", dir, err),
		)
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create jsonl file %s: %w", path, err),
		)
	}
	if err := file.Close(); err != nil {
		primary := core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close created jsonl file %s: %w", path, err),
		)
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(primary, fmt.Errorf("remove failed jsonl file %s: %w", path, removeErr))
		}
		return primary
	}
	return nil
}

// File 封装单个 JSONL 文件的追加、刷盘、读取与关闭句柄，本身非并发安全，由上层调用方统一串行化访问。
type File struct {
	path     string
	file     *os.File
	size     int64
	closed   bool
	closeErr error
	broken   error
}

// Open 校验普通文件后以读写模式打开已存在的 JSONL 文件，不修改文件内容。
// 若需修复崩溃尾部半行，由调用方在校验文件头合法后显式调用 RecoverTail。
func Open(ctx context.Context, path string) (*File, error) {
	file, size, err := openFile(ctx, path, os.O_RDWR)
	if err != nil {
		return nil, err
	}
	return &File{
		path: path,
		file: file,
		size: size,
	}, nil
}

// Size 返回当前文件句柄记录的总字节长度。
func (f *File) Size() int64 {
	return f.size
}

// Append 追加写入单条完整字节行（不强制刷盘）；调用方须保证 line 为单行且以 '\n' 结尾。
func (f *File) Append(ctx context.Context, line []byte) (Line, error) {
	return f.appendSingle(ctx, line, false)
}

// AppendAndSync 追加写入单条完整字节行并立即同步刷盘；调用方须保证 line 为单行且以 '\n' 结尾。
func (f *File) AppendAndSync(ctx context.Context, line []byte) (Line, error) {
	return f.appendSingle(ctx, line, true)
}

// AppendBatch 将多条完整字节行合并为一次写入（可选同步刷盘），失败整体回滚至写前偏移；调用方须保证 len(lines) > 0 且每条均为单行且以 '\n' 结尾。
func (f *File) AppendBatch(ctx context.Context, lines [][]byte, sync bool) ([]Line, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	if err := f.usable(); err != nil {
		return nil, err
	}

	var payload []byte
	if len(lines) == 1 {
		payload = lines[0]
	} else {
		totalLen := 0
		for _, line := range lines {
			totalLen += len(line)
		}
		payload = make([]byte, 0, totalLen)
		for _, line := range lines {
			payload = append(payload, line...)
		}
	}

	start, err := f.appendBytes(payload, sync)
	if err != nil {
		return nil, err
	}

	written := make([]Line, len(lines))
	offset := start
	for i, line := range lines {
		length := int64(len(line))
		written[i] = Line{
			Offset: offset,
			Length: length,
			Data:   line,
		}
		offset += length
	}
	return written, nil
}

func (f *File) appendSingle(ctx context.Context, line []byte, sync bool) (Line, error) {
	if err := contextError(ctx); err != nil {
		return Line{}, err
	}
	if err := f.usable(); err != nil {
		return Line{}, err
	}
	start, err := f.appendBytes(line, sync)
	if err != nil {
		return Line{}, err
	}
	return Line{
		Offset: start,
		Length: int64(len(line)),
		Data:   line,
	}, nil
}

func (f *File) appendBytes(data []byte, sync bool) (int64, error) {
	start, err := f.file.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("seek end of jsonl %s: %w", f.path, err),
		)
	}
	n, writeErr := f.file.Write(data)
	if writeErr == nil && n != len(data) {
		writeErr = io.ErrShortWrite
	}
	if writeErr != nil {
		return 0, f.rollbackAppend(
			start,
			core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("append jsonl %s at offset %d: %w", f.path, start, writeErr),
			),
		)
	}

	if sync {
		if syncErr := f.file.Sync(); syncErr != nil {
			return 0, f.rollbackAppend(
				start,
				core.NewError(
					core.ErrStorageError,
					nil,
					fmt.Errorf("sync jsonl %s: %w", f.path, syncErr),
				),
			)
		}
	}
	f.size = start + int64(n)
	return start, nil
}

func (f *File) rollbackAppend(start int64, primary error) error {
	truncErr := f.file.Truncate(start)
	_, seekErr := f.file.Seek(start, io.SeekStart)
	rollbackErr := errors.Join(truncErr, seekErr)
	if rollbackErr != nil {
		combined := errors.Join(
			primary,
			fmt.Errorf("rollback jsonl %s to offset %d: %w", f.path, start, rollbackErr),
		)
		f.broken = combined
		return combined
	}
	f.size = start
	return primary
}

// ReadFirstLine 读取首行；空文件返回 ok=false。
func (f *File) ReadFirstLine(ctx context.Context) (Line, bool, error) {
	if err := contextError(ctx); err != nil {
		return Line{}, false, err
	}
	if err := f.usable(); err != nil {
		return Line{}, false, err
	}
	return readFirstLineFile(ctx, f.file, f.path, f.size)
}

// IsLineBoundary 判断 offset 是否位于行起点边界（offset == 0 或前一字节为 '\n'）；调用方须保证 offset 位于 [0, Size()]。
func (f *File) IsLineBoundary(ctx context.Context, offset int64) (bool, error) {
	if err := contextError(ctx); err != nil {
		return false, err
	}
	if err := f.usable(); err != nil {
		return false, err
	}
	return isLineBoundaryFile(f.file, f.path, offset)
}

// ReadAtOffset 校验行边界并读取从 offset 开始的单条完整行；调用方须保证 offset 位于有效范围内。
func (f *File) ReadAtOffset(ctx context.Context, offset int64) (Line, error) {
	if err := contextError(ctx); err != nil {
		return Line{}, err
	}
	if err := f.usable(); err != nil {
		return Line{}, err
	}
	return readAtOffsetFile(ctx, f.file, f.path, f.size, offset)
}

// ScanBackward 以 64 KiB 块缓冲向左连续切分完整行并回调 visit（按新到旧回调）；
// 调用方须保证 minOffset 位于 [0, Size()]，且非 nil 的 before 已位于 [minOffset, Size()] 并处于行边界。
func (f *File) ScanBackward(
	ctx context.Context,
	minOffset int64,
	before *int64,
	visit func(Line) (bool, error),
) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	if err := f.usable(); err != nil {
		return err
	}
	return scanBackwardFile(ctx, f.file, f.path, f.size, minOffset, before, visit)
}

// AppendNewlineAndSync 在文件末尾补写单个 '\n' 并立即同步刷盘（用于补齐末尾缺少换行符的完整行）。
func (f *File) AppendNewlineAndSync(ctx context.Context) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	if err := f.usable(); err != nil {
		return err
	}
	_, err := f.appendBytes([]byte{'\n'}, true)
	return err
}

// RecoverTail 在已打开句柄上执行 O(1) 物理尾部半行检查与备份截断，并更新记录长度；
// 调用方须先确认文件头合法，避免误改不兼容版本或非本系统文件。
func (f *File) RecoverTail(ctx context.Context, backupDir string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	if err := f.usable(); err != nil {
		return err
	}
	newSize, err := recoverTailFile(ctx, f.file, f.path, backupDir, f.size)
	if err != nil {
		return err
	}
	f.size = newSize
	return nil
}

// Close 同步刷盘并关闭底层文件句柄；重复调用幂等返回首次结果，且即使 ctx 已取消也释放句柄。
func (f *File) Close(ctx context.Context) error {
	if f.closed {
		return f.closeErr
	}
	f.closed = true
	file := f.file
	f.file = nil

	ctxErr := contextError(ctx)
	var syncErr error
	if ctxErr == nil && f.broken == nil {
		if err := file.Sync(); err != nil {
			syncErr = core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("sync jsonl %s on close: %w", f.path, err),
			)
		}
	}
	var closeErr error
	if err := file.Close(); err != nil {
		closeErr = core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close jsonl %s: %w", f.path, err),
		)
	}
	f.closeErr = errors.Join(ctxErr, syncErr, closeErr)
	return f.closeErr
}

func (f *File) usable() error {
	if f.closed {
		return core.NewError(core.ErrStorageError, nil, errFileClosed)
	}
	if f.broken != nil {
		return f.broken
	}
	return nil
}

// AppendNewlineAndSync 在指定文件末尾补写单个 '\n' 并同步刷盘后立即关闭句柄（用于补齐末尾缺少换行符的完整行）。
func AppendNewlineAndSync(ctx context.Context, path string) error {
	file, err := Open(ctx, path)
	if err != nil {
		return err
	}
	appendErr := file.AppendNewlineAndSync(ctx)
	closeErr := file.Close(context.Background())
	return errors.Join(appendErr, closeErr)
}

// RecoverTail 校验普通文件并执行 O(1) 物理尾部半行备份截断；
// 调用方须先确认文件头合法，避免误改不兼容版本或非本系统文件。
func RecoverTail(ctx context.Context, path, backupDir string) error {
	file, size, err := openFile(ctx, path, os.O_RDWR)
	if err != nil {
		return err
	}
	_, recErr := recoverTailFile(ctx, file, path, backupDir, size)
	return joinCloseError(recErr, file.Close(), path)
}

// ReadFirstLine 单次只读打开文件读取首行后立即关闭句柄，不修改文件；空文件返回 ok=false。
func ReadFirstLine(ctx context.Context, path string) (Line, bool, error) {
	file, size, err := openFile(ctx, path, os.O_RDONLY)
	if err != nil {
		return Line{}, false, err
	}
	first, hasLine, readErr := readFirstLineFile(ctx, file, path, size)
	return first, hasLine, joinCloseError(readErr, file.Close(), path)
}

// ReadFirstAndLastLine 单次只读打开文件并读取首行与末行后立即关闭句柄，不修改文件；
// 若多行文件存在尾部半行则返回包装 ErrIncompleteTail 的错误；空文件返回 hasLines=false。
func ReadFirstAndLastLine(ctx context.Context, path string) (Line, Line, bool, error) {
	file, size, err := openFile(ctx, path, os.O_RDONLY)
	if err != nil {
		return Line{}, Line{}, false, err
	}
	first, last, hasLines, readErr := readFirstAndLastLineFile(ctx, file, path, size)
	return first, last, hasLines, joinCloseError(readErr, file.Close(), path)
}

// ScanBackward 单次只读打开文件以 64 KiB 块缓冲向左连续切分完整行并回调 visit（按新到旧回调），完成后立即关闭句柄，不修改文件；
// 调用方须保证 minOffset 位于有效范围内，且非 nil 的 before 已位于有效行边界。
func ScanBackward(
	ctx context.Context,
	path string,
	minOffset int64,
	before *int64,
	visit func(Line) (bool, error),
) error {
	file, size, err := openFile(ctx, path, os.O_RDONLY)
	if err != nil {
		return err
	}
	scanErr := scanBackwardFile(ctx, file, path, size, minOffset, before, visit)
	return joinCloseError(scanErr, file.Close(), path)
}

func openFile(ctx context.Context, path string, flag int) (*os.File, int64, error) {
	if err := contextError(ctx); err != nil {
		return nil, 0, err
	}
	if err := checkRegularFile(path); err != nil {
		return nil, 0, err
	}
	file, err := os.OpenFile(path, flag, 0o600)
	if err != nil {
		return nil, 0, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("open jsonl file %s: %w", path, err),
		)
	}
	info, err := file.Stat()
	if err != nil {
		primary := core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("stat jsonl file %s: %w", path, err),
		)
		return nil, 0, joinCloseError(primary, file.Close(), path)
	}
	if !info.Mode().IsRegular() {
		primary := core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("jsonl path %s is not a regular file", path),
		)
		return nil, 0, joinCloseError(primary, file.Close(), path)
	}
	return file, info.Size(), nil
}

func readFirstLineFile(ctx context.Context, file *os.File, path string, size int64) (Line, bool, error) {
	if err := contextError(ctx); err != nil {
		return Line{}, false, err
	}
	if size == 0 {
		return Line{}, false, nil
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(file, 0, size), readBlockSize)
	line, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return Line{}, false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("read first line of %s: %w", path, err),
		)
	}
	if len(line) == 0 {
		return Line{}, false, nil
	}
	return Line{
		Offset: 0,
		Length: int64(len(line)),
		Data:   line,
	}, true, nil
}

func readLastLineFile(ctx context.Context, file *os.File, path string, size int64) (Line, bool, error) {
	if err := contextError(ctx); err != nil {
		return Line{}, false, err
	}
	if size == 0 {
		return Line{}, false, nil
	}
	var line Line
	var found bool
	err := scanBackwardFile(ctx, file, path, size, 0, nil, func(item Line) (bool, error) {
		line = item
		found = true
		return false, nil
	})
	if err != nil {
		return Line{}, false, err
	}
	return line, found, nil
}

func readFirstAndLastLineFile(
	ctx context.Context,
	file *os.File,
	path string,
	size int64,
) (Line, Line, bool, error) {
	if err := contextError(ctx); err != nil {
		return Line{}, Line{}, false, err
	}
	if size == 0 {
		return Line{}, Line{}, false, nil
	}
	first, hasFirst, err := readFirstLineFile(ctx, file, path, size)
	if err != nil || !hasFirst {
		return Line{}, Line{}, false, err
	}
	if first.Length == size {
		return first, first, true, nil
	}
	last, hasLast, err := readLastLineFile(ctx, file, path, size)
	if err != nil || !hasLast {
		return Line{}, Line{}, false, err
	}
	return first, last, true, nil
}

func isLineBoundaryFile(file *os.File, path string, offset int64) (bool, error) {
	if offset == 0 {
		return true, nil
	}
	var prev [1]byte
	if err := readFullAt(file, prev[:], offset-1); err != nil {
		return false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("check jsonl boundary at offset %d of %s: %w", offset, path, err),
		)
	}
	return prev[0] == '\n', nil
}

func readAtOffsetFile(
	ctx context.Context,
	file *os.File,
	path string,
	size int64,
	offset int64,
) (Line, error) {
	if err := contextError(ctx); err != nil {
		return Line{}, err
	}
	isBoundary, err := isLineBoundaryFile(file, path, offset)
	if err != nil {
		return Line{}, err
	}
	if !isBoundary {
		return Line{}, core.NewError(
			core.ErrStorageCorrupted,
			map[string]any{core.ErrParamPath: path},
			fmt.Errorf("jsonl offset %d of %s is not a line boundary", offset, path),
		)
	}

	reader := bufio.NewReaderSize(io.NewSectionReader(file, offset, size-offset), readBlockSize)
	data, err := reader.ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return Line{}, core.NewError(
			core.ErrStorageCorrupted,
			map[string]any{core.ErrParamPath: path},
			fmt.Errorf("line at offset %d of %s: %w", offset, path, ErrIncompleteTail),
		)
	}
	if err != nil {
		return Line{}, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("read line at offset %d of %s: %w", offset, path, err),
		)
	}
	return Line{
		Offset: offset,
		Length: int64(len(data)),
		Data:   data,
	}, nil
}

func scanBackwardFile(
	ctx context.Context,
	file *os.File,
	path string,
	size int64,
	minOffset int64,
	before *int64,
	visit func(Line) (bool, error),
) error {
	if err := contextError(ctx); err != nil {
		return err
	}

	end := size
	if before != nil {
		end = *before
	}
	if end <= minOffset {
		return nil
	}

	buf := make([]byte, readBlockSize)
	lineEnd := end
	readEnd := end
	var tailParts [][]byte
	tailLen := 0

	for readEnd > minOffset {
		if err := contextError(ctx); err != nil {
			return err
		}
		chunkStart := max(minOffset, readEnd-readBlockSize)
		chunkLen := int(readEnd - chunkStart)
		if err := readFullAt(file, buf[:chunkLen], chunkStart); err != nil {
			return core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("read jsonl %s at offset %d: %w", path, chunkStart, err),
			)
		}
		chunk := buf[:chunkLen]
		segEnd := chunkLen

		for segEnd > 0 {
			searchLimit := segEnd
			if tailLen == 0 {
				if chunk[segEnd-1] != '\n' {
					if chunkStart+int64(segEnd) == size {
						return core.NewError(
							core.ErrStorageCorrupted,
							map[string]any{core.ErrParamPath: path},
							fmt.Errorf("tail of %s: %w", path, ErrIncompleteTail),
						)
					}
					return core.NewError(
						core.ErrStorageCorrupted,
						map[string]any{core.ErrParamPath: path},
						fmt.Errorf("missing newline before offset %d in %s", chunkStart+int64(segEnd), path),
					)
				}
				searchLimit = segEnd - 1
			}

			nlIdx := bytes.LastIndexByte(chunk[:searchLimit], '\n')
			if nlIdx < 0 {
				if chunkStart > minOffset {
					part := make([]byte, segEnd)
					copy(part, chunk[:segEnd])
					tailParts = append(tailParts, part)
					tailLen += segEnd
					break
				}
				data := assembleLine(chunk[:segEnd], tailParts, tailLen)
				line := Line{
					Offset: minOffset,
					Length: lineEnd - minOffset,
					Data:   data,
				}
				_, err := visit(line)
				return err
			}

			lineStart := chunkStart + int64(nlIdx+1)
			data := assembleLine(chunk[nlIdx+1:segEnd], tailParts, tailLen)
			tailParts = nil
			tailLen = 0
			line := Line{
				Offset: lineStart,
				Length: lineEnd - lineStart,
				Data:   data,
			}
			cont, err := visit(line)
			if err != nil || !cont {
				return err
			}
			lineEnd = lineStart
			segEnd = nlIdx + 1
		}
		readEnd = chunkStart
	}
	return nil
}

func assembleLine(head []byte, tailParts [][]byte, tailLen int) []byte {
	data := make([]byte, len(head)+tailLen)
	pos := copy(data, head)
	for i := len(tailParts) - 1; i >= 0; i-- {
		pos += copy(data[pos:], tailParts[i])
	}
	return data
}

func readFullAt(file *os.File, buf []byte, offset int64) error {
	total := 0
	for total < len(buf) {
		n, err := file.ReadAt(buf[total:], offset+int64(total))
		total += n
		if err != nil {
			if errors.Is(err, io.EOF) && total == len(buf) {
				return nil
			}
			return err
		}
		if n == 0 {
			return io.ErrUnexpectedEOF
		}
	}
	return nil
}

func contextError(ctx context.Context) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.ErrRequestTimeout, nil, err)
	}
	return core.NewError(core.ErrRequestCanceled, nil, err)
}

func joinCloseError(primary, closeErr error, path string) error {
	if closeErr == nil {
		return primary
	}
	wrapped := core.NewError(
		core.ErrStorageError,
		nil,
		fmt.Errorf("close jsonl file %s: %w", path, closeErr),
	)
	if primary != nil {
		return errors.Join(primary, wrapped)
	}
	return wrapped
}
