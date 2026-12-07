package jsonl

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"praxis/core"
)

// ErrIncompleteTail 标识非空日志文件尾部缺少换行符（存在未闭合半行）。
var ErrIncompleteTail = errors.New("jsonl file has an incomplete trailing line")

// checkRegularFile 通过 Lstat 核验路径为普通文件，拒绝符号链接与目录。
func checkRegularFile(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect jsonl file %s: %w", path, err),
		)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("jsonl path %s must not be a symlink", path),
		)
	}
	if !info.Mode().IsRegular() {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("jsonl path %s must be a regular file", path),
		)
	}
	return nil
}

func recoverTailFile(
	ctx context.Context,
	file *os.File,
	path string,
	backupDir string,
	size int64,
) (int64, error) {
	if size == 0 {
		return 0, nil
	}

	var last [1]byte
	if err := readFullAt(file, last[:], size-1); err != nil {
		return 0, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("read trailing byte of %s: %w", path, err),
		)
	}
	if last[0] == '\n' {
		return size, nil
	}
	if backupDir == "" {
		return 0, core.NewError(
			core.ErrStorageCorrupted,
			map[string]any{core.ErrParamPath: path},
			fmt.Errorf("tail of %s: %w", path, ErrIncompleteTail),
		)
	}

	offset, err := findLastLineStart(ctx, file, size)
	if err != nil {
		return 0, err
	}
	if err := backupAndTruncateTail(ctx, file, path, backupDir, offset, size); err != nil {
		return 0, err
	}
	return offset, nil
}

func findLastLineStart(ctx context.Context, file *os.File, size int64) (int64, error) {
	buf := make([]byte, readBlockSize)
	searchEnd := size - 1
	for searchEnd > 0 {
		if err := contextError(ctx); err != nil {
			return 0, err
		}
		chunkStart := max(int64(0), searchEnd-readBlockSize)
		chunkLen := int(searchEnd - chunkStart)
		if err := readFullAt(file, buf[:chunkLen], chunkStart); err != nil {
			return 0, core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("scan incomplete tail at offset %d: %w", chunkStart, err),
			)
		}
		if idx := bytes.LastIndexByte(buf[:chunkLen], '\n'); idx >= 0 {
			return chunkStart + int64(idx) + 1, nil
		}
		searchEnd = chunkStart
	}
	return 0, nil
}

// backupAndTruncateTail 严格先将半行备份并同步备份文件与备份目录，再截断并同步原文件。
func backupAndTruncateTail(
	ctx context.Context,
	file *os.File,
	path string,
	backupDir string,
	offset int64,
	size int64,
) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	backup, err := os.CreateTemp(backupDir, "incomplete-tail-*")
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create incomplete tail backup in %s: %w", backupDir, err),
		)
	}
	backupPath := backup.Name()
	keepBackup := false
	defer func() {
		if !keepBackup {
			_ = backup.Close()
			_ = os.Remove(backupPath)
		}
	}()

	tailLen := size - offset
	section := io.NewSectionReader(file, offset, tailLen)
	copied, err := io.Copy(backup, section)
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("copy incomplete tail from %s offset %d: %w", path, offset, err),
		)
	}
	if copied != tailLen {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("short copy of incomplete tail from %s: %d != %d", path, copied, tailLen),
		)
	}
	if err := syncFile(backup); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync incomplete tail backup %s: %w", backupPath, err),
		)
	}
	if err := backup.Close(); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close incomplete tail backup %s: %w", backupPath, err),
		)
	}
	if err := syncDir(backupDir); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync backup directory %s: %w", backupDir, err),
		)
	}
	keepBackup = true

	if err := file.Truncate(offset); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("truncate jsonl %s to offset %d: %w", path, offset, err),
		)
	}
	if err := syncFile(file); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync truncated jsonl %s: %w", path, err),
		)
	}
	return nil
}
