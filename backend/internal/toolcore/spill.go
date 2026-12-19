package toolcore

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	// InlineLimitBytes 是工具输出允许直接内联在消息中的最大字节数（50 KiB）。
	InlineLimitBytes = 50 * 1024
	// MaxSpillBytes 是单次工具调用允许转存至磁盘的硬字节上限（10 MiB）。
	MaxSpillBytes = 10 * 1024 * 1024

	inlinePreviewBytes = 4 * 1024
)

// OutputSpill 管理超长工具输出到 <DataRoot>/tmp/tool-output/<roomID>/output-<id>.txt 的转存与清理。
type OutputSpill struct {
	Root string
}

// NewOutputSpill 构造基于指定转存根目录的输出管理器。
func NewOutputSpill(root string) *OutputSpill {
	return &OutputSpill{
		Root: filepath.Clean(root),
	}
}

// RoomDir 返回指定房间的工具输出转存子目录。
func (s *OutputSpill) RoomDir(roomID string) string {
	safeRoom := roomID
	if !platform.ValidResourceName(safeRoom) {
		safeRoom = "misc"
	}
	return filepath.Join(s.Root, safeRoom)
}

// BoundResult 对超过 InlineLimitBytes 的工具文本自动转存磁盘（受 MaxSpillBytes 硬上限保护），
// 并返回带文件位置提示的精简回执；未超限时原样返回。
func (s *OutputSpill) BoundResult(roomID string, result ToolResult) (ToolResult, error) {
	if s == nil || len(result.Text) <= InlineLimitBytes {
		return result, nil
	}

	payload := result.Text
	truncated := false
	if len(payload) > MaxSpillBytes {
		payload = cutUTF8(payload, MaxSpillBytes)
		truncated = true
	}

	filePath, written, err := writeSpillFile(s.RoomDir(roomID), payload)
	if err != nil {
		return ToolResult{}, core.NewError(
			core.ErrInternal,
			"工具已执行完成，但保存完整输出到临时文件失败。",
			fmt.Errorf("save spilled tool output: %w", err),
		)
	}

	result.SpilledPath = filePath
	result.Text = formatSpillNotice(result.Text, filePath, written, int64(len(result.Text)), truncated)
	return result, nil
}

// NewWriter 构造支持流式写入（如 shell stdout/stderr）的自动溢盘写入器，强制执行 10 MiB 磁盘硬上限。
func (s *OutputSpill) NewWriter(roomID string) *SpillWriter {
	return &SpillWriter{
		dir: s.RoomDir(roomID),
	}
}

// CleanupOld 按保留时长与总容量上限清理旧转存文件，跳过符号链接并回收空房间目录。
func (s *OutputSpill) CleanupOld(maxAge time.Duration, maxTotalBytes int64) error {
	if s == nil || s.Root == "" {
		return nil
	}
	if _, err := platform.LstatDir(s.Root); err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return nil
		}
		return core.NewError(
			core.ErrInternal,
			"检查工具输出临时目录失败。",
			fmt.Errorf("inspect spill root %q: %w", s.Root, err),
		)
	}

	type fileEntry struct {
		path    string
		size    int64
		modTime time.Time
	}

	now := time.Now()
	var kept []fileEntry
	var totalBytes int64
	var subDirs []string

	err := filepath.WalkDir(s.Root, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if p == s.Root {
			return nil
		}
		if platform.IsLinkMode(d.Type()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			subDirs = append(subDirs, p)
			return nil
		}
		info, statErr := d.Info()
		if statErr != nil || !info.Mode().IsRegular() {
			return nil
		}
		if maxAge > 0 && now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(p)
			return nil
		}
		kept = append(kept, fileEntry{
			path:    p,
			size:    info.Size(),
			modTime: info.ModTime(),
		})
		totalBytes += info.Size()
		return nil
	})
	if err != nil {
		return core.NewError(
			core.ErrInternal,
			"清理旧工具输出文件失败。",
			fmt.Errorf("walk spill root %q: %w", s.Root, err),
		)
	}

	if maxTotalBytes > 0 && totalBytes > maxTotalBytes {
		slices.SortFunc(kept, func(a, b fileEntry) int {
			if c := a.modTime.Compare(b.modTime); c != 0 {
				return c
			}
			return cmp.Compare(a.path, b.path)
		})
		for _, item := range kept {
			if totalBytes <= maxTotalBytes {
				break
			}
			if os.Remove(item.path) == nil {
				totalBytes -= item.size
			}
		}
	}

	for i := len(subDirs) - 1; i >= 0; i-- {
		_ = os.Remove(subDirs[i])
	}
	return nil
}

// SpillWriter 在超过 InlineLimitBytes 前仅缓冲在内存，超限后流式转存到临时文件并硬截断于 MaxSpillBytes。
type SpillWriter struct {
	dir        string
	buffer     bytes.Buffer
	preview    bytes.Buffer
	file       *os.File
	written    int64
	totalBytes int64
	truncated  bool
	err        error
}

// Write 接收流式输出字节；超过 MaxSpillBytes 后继续计数但不写盘，避免阻塞上游子进程管道。
func (w *SpillWriter) Write(p []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	w.totalBytes += int64(len(p))
	if w.preview.Len() < inlinePreviewBytes {
		remain := inlinePreviewBytes - w.preview.Len()
		take := min(len(p), remain)
		_, _ = w.preview.Write(p[:take])
	}

	if w.file == nil && w.buffer.Len()+len(p) <= InlineLimitBytes {
		_, _ = w.buffer.Write(p)
		w.written += int64(len(p))
		return len(p), nil
	}

	if w.file == nil {
		w.file, w.err = createSpillFile(w.dir)
		if w.err != nil {
			return 0, w.err
		}
		if w.buffer.Len() > 0 {
			n, writeErr := w.file.Write(w.buffer.Bytes())
			w.written = int64(n)
			w.buffer.Reset()
			if writeErr != nil {
				w.err = writeErr
				return 0, writeErr
			}
		}
	}

	if w.written >= MaxSpillBytes {
		w.truncated = true
		return len(p), nil
	}

	allowed := int(min(int64(len(p)), MaxSpillBytes-w.written))
	if allowed < len(p) {
		w.truncated = true
	}
	n, writeErr := w.file.Write(p[:allowed])
	w.written += int64(n)
	if writeErr != nil {
		w.err = writeErr
		return 0, writeErr
	}
	return len(p), nil
}

// Finish 结束写入并关闭临时文件；未溢盘时返回完整内联文本，已溢盘时返回提示文本与文件路径。
func (w *SpillWriter) Finish() (inlineText, spilledPath string, totalBytes int64, truncated bool, err error) {
	if w.file == nil {
		return w.buffer.String(), "", w.totalBytes, false, w.err
	}
	path := w.file.Name()
	closeErr := w.file.Close()
	w.file = nil
	if w.err != nil || closeErr != nil {
		_ = os.Remove(path)
		primary := w.err
		if primary == nil {
			primary = closeErr
		}
		return "", "", w.totalBytes, w.truncated, primary
	}
	notice := formatSpillNotice(w.preview.String(), path, w.written, w.totalBytes, w.truncated)
	return notice, path, w.totalBytes, w.truncated, nil
}

func writeSpillFile(dir, content string) (string, int64, error) {
	file, err := createSpillFile(dir)
	if err != nil {
		return "", 0, err
	}
	path := file.Name()
	n, writeErr := io.WriteString(file, content)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		if writeErr != nil {
			return "", 0, writeErr
		}
		return "", 0, closeErr
	}
	return path, int64(n), nil
}

func createSpillFile(dir string) (*os.File, error) {
	if err := ensureSpillDir(dir); err != nil {
		return nil, err
	}
	return os.CreateTemp(dir, "output-*.txt")
}

func ensureSpillDir(dir string) error {
	if _, err := platform.LstatDir(dir); err == nil {
		return nil
	} else if !errors.Is(err, platform.ErrPathNotFound) {
		return fmt.Errorf("inspect spill directory %q: %w", dir, err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if _, err := platform.LstatDir(dir); err != nil {
		return fmt.Errorf("verify spill directory %q: %w", dir, err)
	}
	return nil
}

func formatSpillNotice(previewSource, path string, savedBytes, totalBytes int64, truncated bool) string {
	preview := cutUTF8(previewSource, inlinePreviewBytes)
	truncNote := ""
	if truncated {
		truncNote = fmt.Sprintf(
			" (truncated to %d bytes hard cap from %d total bytes)",
			savedBytes,
			totalBytes,
		)
	}
	return fmt.Sprintf(
		"%s\n\n[output spilled to %s (%d bytes%s); use read_file to inspect]",
		preview,
		path,
		savedBytes,
		truncNote,
	)
}

func cutUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	cut := maxBytes
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}
