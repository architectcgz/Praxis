package history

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

var errFileClosed = errors.New("history log file is closed")

// logLine 表示日志文件中的一条物理字节行（正常落盘行以 '\n' 结尾；单行未闭合文件可能不含 '\n'）。
type logLine struct {
	offset int64
	length int64
	data   []byte
}

func (l logLine) hasTrailingNewline() bool {
	return len(l.data) > 0 && l.data[len(l.data)-1] == '\n'
}

// logFile 封装单个 Agent JSONL 文件的私有读写、追加回滚与关闭句柄，由所属 agentLog 串行保护。
type logFile struct {
	path     string
	file     *os.File
	size     int64
	closed   bool
	closeErr error
	broken   error
}

// createAndOpenLogFile 按 sessions -> 会话 -> agents 逐级创建并核验非符号链接目录，
// 以 O_EXCL 建空文件；若 syncDir 为 true，则在写入任何业务内容前先同步目录项，失败立即关闭并清理。
func createAndOpenLogFile(
	ctx context.Context,
	sessionsDir string,
	sessionDir string,
	agentsDir string,
	path string,
	syncDir bool,
) (*logFile, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	dirs := []string{sessionsDir, sessionDir, agentsDir}
	if err := ensureHistoryDirs(dirs...); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create history file %s: %w", path, err),
		)
	}
	lf := &logFile{
		path: path,
		file: file,
		size: 0,
	}
	if syncDir {
		// 从叶子向上同步，首次创建 sessions 时它的目录项属于数据根。
		for _, dir := range []string{agentsDir, sessionDir, sessionsDir, filepath.Dir(sessionsDir)} {
			if err := platform.SyncDir(dir); err != nil {
				cleanupErr := cleanupNewLogFile(lf)
				primary := core.NewError(
					core.ErrStorageError,
					nil,
					fmt.Errorf("sync history directory %s: %w", dir, err),
				)
				return nil, attachSecondaryError(primary, "cleanup", cleanupErr)
			}
		}
	}
	return lf, nil
}

// ensureHistoryDirs 按层级逐级核验或创建普通目录，禁止通过已存在的中间符号链接向外建目录。
func ensureHistoryDirs(dirs ...string) error {
	for _, dir := range dirs {
		_, err := platform.LstatDir(dir)
		if err == nil {
			continue
		}
		if !errors.Is(err, platform.ErrPathNotFound) {
			return core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("verify history directory %s: %w", dir, err),
			)
		}
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("create history directory %s: %w", dir, err),
			)
		}
		if _, err := platform.LstatDir(dir); err != nil {
			return core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("verify created history directory %s: %w", dir, err),
			)
		}
	}
	return nil
}

func cleanupNewLogFile(lf *logFile) error {
	closeErr := lf.closeNoSync()
	removeErr := os.Remove(lf.path)
	if errors.Is(removeErr, os.ErrNotExist) {
		removeErr = nil
	}
	return errors.Join(closeErr, removeErr)
}

// openLogFile 核验普通文件后以指定模式打开已存在日志文件，绝不隐式建文件或修改内容。
func openLogFile(ctx context.Context, path string, flag int) (*logFile, error) {
	file, size, err := openRegularFile(ctx, path, flag)
	if err != nil {
		return nil, err
	}
	return &logFile{
		path: path,
		file: file,
		size: size,
	}, nil
}

func (f *logFile) appendSingle(ctx context.Context, line []byte, syncDisk bool) (logLine, error) {
	if err := contextError(ctx); err != nil {
		return logLine{}, err
	}
	if err := f.usable(); err != nil {
		return logLine{}, err
	}
	start, err := f.appendBytes(line, syncDisk)
	if err != nil {
		return logLine{}, err
	}
	return logLine{
		offset: start,
		length: int64(len(line)),
		data:   line,
	}, nil
}

// appendBatch 将多条完整行合批写入并在失败时回滚至写前偏移；调用方须保证 len(lines) > 0。
func (f *logFile) appendBatch(ctx context.Context, lines [][]byte, syncDisk bool) ([]logLine, error) {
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

	start, err := f.appendBytes(payload, syncDisk)
	if err != nil {
		return nil, err
	}

	written := make([]logLine, len(lines))
	offset := start
	for i, line := range lines {
		length := int64(len(line))
		written[i] = logLine{
			offset: offset,
			length: length,
			data:   line,
		}
		offset += length
	}
	return written, nil
}

func (f *logFile) appendBytes(data []byte, syncDisk bool) (int64, error) {
	start, err := f.file.Seek(0, io.SeekEnd)
	if err != nil {
		return 0, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("seek end of history file %s: %w", f.path, err),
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
				fmt.Errorf("append history file %s at offset %d: %w", f.path, start, writeErr),
			),
		)
	}

	if syncDisk {
		if syncErr := f.file.Sync(); syncErr != nil {
			return 0, f.rollbackAppend(
				start,
				core.NewError(
					core.ErrStorageError,
					nil,
					fmt.Errorf("sync history file %s: %w", f.path, syncErr),
				),
			)
		}
	}
	f.size = start + int64(n)
	return start, nil
}

// rollbackAppend 将失败追加截断回写前偏移；回滚自身失败时熔断该句柄并保留主次双错诊断。
func (f *logFile) rollbackAppend(start int64, primary error) error {
	truncErr := f.file.Truncate(start)
	_, seekErr := f.file.Seek(start, io.SeekStart)
	if rbErr := errors.Join(truncErr, seekErr); rbErr != nil {
		combined := fmt.Errorf("%w (rollback to offset %d failed: %v)", primary, start, rbErr)
		f.broken = combined
		return combined
	}
	f.size = start
	return primary
}

func (f *logFile) readFirstLine(ctx context.Context) (logLine, bool, error) {
	if err := f.usable(); err != nil {
		return logLine{}, false, err
	}
	return readFirstLineFile(ctx, f.file, f.path, f.size)
}

func (f *logFile) isLineBoundary(ctx context.Context, offset int64) (bool, error) {
	if err := contextError(ctx); err != nil {
		return false, err
	}
	if err := f.usable(); err != nil {
		return false, err
	}
	return isLineBoundaryFile(f.file, f.path, offset)
}

func (f *logFile) readAtOffset(ctx context.Context, offset int64) (logLine, error) {
	if err := f.usable(); err != nil {
		return logLine{}, err
	}
	return readAtOffsetFile(ctx, f.file, f.path, f.size, offset)
}

func (f *logFile) scanBackward(
	ctx context.Context,
	minOffset int64,
	before *int64,
	visit func(logLine) (bool, error),
) error {
	if err := f.usable(); err != nil {
		return err
	}
	return scanBackwardFile(ctx, f.file, f.path, f.size, minOffset, before, visit)
}

func (f *logFile) recoverTail(ctx context.Context, backupDir string) error {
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

// close 刷盘并关闭底层句柄；即使 ctx 已取消也释放句柄，并幂等返回首次关闭结果。
func (f *logFile) close(ctx context.Context) error {
	if f.closed {
		return f.closeErr
	}
	f.closed = true
	file := f.file
	f.file = nil

	ctxErr := contextError(ctx)
	var primary error
	if ctxErr == nil && f.broken == nil {
		if err := file.Sync(); err != nil {
			primary = core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("sync history file %s on close: %w", f.path, err),
			)
		}
	} else if ctxErr != nil {
		primary = ctxErr
	}

	if closeErr := file.Close(); closeErr != nil {
		if primary == nil {
			primary = core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("close history file %s: %w", f.path, closeErr),
			)
		} else {
			primary = fmt.Errorf("%w (close %s failed: %v)", primary, f.path, closeErr)
		}
	}
	f.closeErr = primary
	return primary
}

// closeNoSync 直接关闭底层句柄且不执行 fsync（用于只读路径失败清理、刚同步完的临时打开或待删文件）。
func (f *logFile) closeNoSync() error {
	if f.closed {
		return f.closeErr
	}
	f.closed = true
	file := f.file
	f.file = nil
	if err := file.Close(); err != nil {
		f.closeErr = core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close history file %s: %w", f.path, err),
		)
	}
	return f.closeErr
}

func (f *logFile) usable() error {
	if f.closed {
		return core.NewError(core.ErrStorageError, nil, errFileClosed)
	}
	if f.broken != nil {
		return f.broken
	}
	return nil
}

func recoverTailPath(ctx context.Context, path, backupDir string) error {
	file, size, err := openRegularFile(ctx, path, os.O_RDWR)
	if err != nil {
		return err
	}
	_, recErr := recoverTailFile(ctx, file, path, backupDir, size)
	return attachCloseError(recErr, file.Close(), path)
}

func readFirstLinePath(ctx context.Context, path string) (logLine, bool, error) {
	file, size, err := openRegularFile(ctx, path, os.O_RDONLY)
	if err != nil {
		return logLine{}, false, err
	}
	first, hasLine, readErr := readFirstLineFile(ctx, file, path, size)
	return first, hasLine, attachCloseError(readErr, file.Close(), path)
}

func readFirstAndLastLinePath(ctx context.Context, path string) (logLine, logLine, bool, error) {
	file, size, err := openRegularFile(ctx, path, os.O_RDONLY)
	if err != nil {
		return logLine{}, logLine{}, false, err
	}
	first, last, hasLines, readErr := readFirstAndLastLineFile(ctx, file, path, size)
	return first, last, hasLines, attachCloseError(readErr, file.Close(), path)
}

func scanBackwardPath(
	ctx context.Context,
	path string,
	minOffset int64,
	before *int64,
	visit func(logLine) (bool, error),
) error {
	file, size, err := openRegularFile(ctx, path, os.O_RDONLY)
	if err != nil {
		return err
	}
	scanErr := scanBackwardFile(ctx, file, path, size, minOffset, before, visit)
	return attachCloseError(scanErr, file.Close(), path)
}

func openRegularFile(ctx context.Context, path string, flag int) (*os.File, int64, error) {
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
			fmt.Errorf("open history file %s: %w", path, err),
		)
	}
	info, err := file.Stat()
	if err != nil {
		primary := core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("stat history file %s: %w", path, err),
		)
		return nil, 0, attachCloseError(primary, file.Close(), path)
	}
	if !info.Mode().IsRegular() {
		primary := core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("history path %s is not a regular file", path),
		)
		return nil, 0, attachCloseError(primary, file.Close(), path)
	}
	return file, info.Size(), nil
}

func readFirstLineFile(ctx context.Context, file *os.File, path string, size int64) (logLine, bool, error) {
	if err := contextError(ctx); err != nil {
		return logLine{}, false, err
	}
	if size == 0 {
		return logLine{}, false, nil
	}
	reader := bufio.NewReaderSize(io.NewSectionReader(file, 0, size), readBlockSize)
	data, err := reader.ReadBytes('\n')
	if err != nil && !errors.Is(err, io.EOF) {
		return logLine{}, false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("read first line of %s: %w", path, err),
		)
	}
	if len(data) == 0 {
		return logLine{}, false, nil
	}
	return logLine{
		offset: 0,
		length: int64(len(data)),
		data:   data,
	}, true, nil
}

func readLastLineFile(ctx context.Context, file *os.File, path string, size int64) (logLine, bool, error) {
	if err := contextError(ctx); err != nil {
		return logLine{}, false, err
	}
	if size == 0 {
		return logLine{}, false, nil
	}
	var line logLine
	var found bool
	err := scanBackwardFile(ctx, file, path, size, 0, nil, func(item logLine) (bool, error) {
		line = item
		found = true
		return false, nil
	})
	if err != nil {
		return logLine{}, false, err
	}
	return line, found, nil
}

func readFirstAndLastLineFile(
	ctx context.Context,
	file *os.File,
	path string,
	size int64,
) (logLine, logLine, bool, error) {
	if size == 0 {
		return logLine{}, logLine{}, false, nil
	}
	first, hasFirst, err := readFirstLineFile(ctx, file, path, size)
	if err != nil || !hasFirst {
		return logLine{}, logLine{}, false, err
	}
	if first.length == size {
		return first, first, true, nil
	}
	last, hasLast, err := readLastLineFile(ctx, file, path, size)
	if err != nil || !hasLast {
		return logLine{}, logLine{}, false, err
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
			fmt.Errorf("check history line boundary at offset %d of %s: %w", offset, path, err),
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
) (logLine, error) {
	if err := contextError(ctx); err != nil {
		return logLine{}, err
	}
	isBoundary, err := isLineBoundaryFile(file, path, offset)
	if err != nil {
		return logLine{}, err
	}
	if !isBoundary {
		return logLine{}, corruptedHistoryError(
			path,
			fmt.Errorf("history offset %d of %s is not a line boundary", offset, path),
		)
	}

	reader := bufio.NewReaderSize(io.NewSectionReader(file, offset, size-offset), readBlockSize)
	data, err := reader.ReadBytes('\n')
	if errors.Is(err, io.EOF) {
		return logLine{}, corruptedHistoryError(
			path,
			fmt.Errorf("line at offset %d of %s: %w", offset, path, errIncompleteTail),
		)
	}
	if err != nil {
		return logLine{}, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("read line at offset %d of %s: %w", offset, path, err),
		)
	}
	return logLine{
		offset: offset,
		length: int64(len(data)),
		data:   data,
	}, nil
}

// scanBackwardFile 以 64 KiB 块缓冲向左连续切分完整行（支持单行跨块），按新到旧回调 visit。
func scanBackwardFile(
	ctx context.Context,
	file *os.File,
	path string,
	size int64,
	minOffset int64,
	before *int64,
	visit func(logLine) (bool, error),
) error {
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
				fmt.Errorf("read history file %s at offset %d: %w", path, chunkStart, err),
			)
		}
		chunk := buf[:chunkLen]
		segEnd := chunkLen

		for segEnd > 0 {
			searchLimit := segEnd
			if tailLen == 0 {
				if chunk[segEnd-1] != '\n' {
					if chunkStart+int64(segEnd) == size {
						return corruptedHistoryError(
							path,
							fmt.Errorf("tail of %s: %w", path, errIncompleteTail),
						)
					}
					return corruptedHistoryError(
						path,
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
				line := logLine{
					offset: minOffset,
					length: lineEnd - minOffset,
					data:   data,
				}
				_, err := visit(line)
				return err
			}

			lineStart := chunkStart + int64(nlIdx+1)
			data := assembleLine(chunk[nlIdx+1:segEnd], tailParts, tailLen)
			tailParts = nil
			tailLen = 0
			line := logLine{
				offset: lineStart,
				length: lineEnd - lineStart,
				data:   data,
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

func attachCloseError(primary, closeErr error, path string) error {
	if closeErr == nil {
		return primary
	}
	if primary != nil {
		return fmt.Errorf("%w (close %s failed: %v)", primary, path, closeErr)
	}
	return core.NewError(
		core.ErrStorageError,
		nil,
		fmt.Errorf("close history file %s: %w", path, closeErr),
	)
}
