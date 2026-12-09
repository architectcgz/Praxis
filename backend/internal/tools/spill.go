package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"praxis/core"
	"praxis/internal/platform"
)

const spillOutputNotice = "完整工具输出已保存到临时文件，请使用 read_file 按 offset 和 limit 分段读取；临时文件可能被系统清理。"

// OutputSpill 管理超长工具输出的当前会话私有临时目录与内联截断转存。
type OutputSpill struct {
	Root string
}

// NewOutputSpill 构造基于指定临时根目录的工具输出转存管理器。
func NewOutputSpill(baseDir string) OutputSpill {
	if strings.TrimSpace(baseDir) == "" {
		return OutputSpill{}
	}
	return OutputSpill{Root: filepath.Clean(baseDir)}
}

// SessionDir 返回指定会话私有的工具输出转存目录路径。
func (s OutputSpill) SessionDir(sessionID string) string {
	if s.Root == "" || sessionID == "" {
		return ""
	}
	return filepath.Join(s.Root, sessionID)
}

// BoundResult 限制工具回执的内联字节体积，超出时将完整正文转存至当前会话私有临时文件并返回查阅路径。
func (s OutputSpill) BoundResult(sessionID string, result ToolResult, inlineBytes int) (ToolResult, error) {
	if inlineBytes <= 0 || len(result.Text) <= inlineBytes {
		return result, nil
	}
	file, err := saveSpillFile(s.SessionDir(sessionID), result.Text)
	if err != nil {
		return result, core.NewError(core.ErrToolOutputSaveFailed, nil, err)
	}
	encoded, err := json.Marshal(struct {
		OutputFile string `json:"outputFile"`
		Size       int64  `json:"size"`
		Message    string `json:"message"`
	}{
		OutputFile: file.Path,
		Size:       file.Size,
		Message:    spillOutputNotice,
	})
	if err != nil {
		_ = os.Remove(file.Path)
		return result, core.NewError(core.ErrToolOutputSaveFailed, nil, err)
	}
	result.Text = string(encoded)
	return result, nil
}

type spillFile struct {
	Path string
	Size int64
}

func saveSpillFile(directory, content string) (spillFile, error) {
	file, err := createSpillFile(directory)
	if err != nil {
		return spillFile{}, err
	}
	size, writeErr := io.WriteString(file, content)
	err = errors.Join(writeErr, file.Close())
	if err != nil {
		_ = os.Remove(file.Name())
		return spillFile{}, err
	}
	return spillFile{Path: file.Name(), Size: int64(size)}, nil
}

func createSpillFile(directory string) (*os.File, error) {
	if directory == "" {
		return nil, errors.New("session output directory is required")
	}
	if err := ensureSpillDir(directory); err != nil {
		return nil, err
	}
	return os.CreateTemp(directory, "output-*.txt")
}

func ensureSpillDir(directory string) error {
	if _, err := platform.LstatDir(directory); err == nil {
		return nil
	} else if !errors.Is(err, platform.ErrPathNotFound) {
		return fmt.Errorf("inspect output directory: %w", err)
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		return err
	}
	if _, err := platform.LstatDir(directory); err != nil {
		return fmt.Errorf("verify output directory: %w", err)
	}
	return nil
}

// spillWriter 在达到内联上限前保留内存缓冲，超过上限后将已有与后续字节流式转存到临时文件。
// 同一实例同时作为 exec.Cmd 的 stdout 与 stderr 时，由 os/exec 内部保证串行写入。
type spillWriter struct {
	directory   string
	inlineBytes int
	buffer      bytes.Buffer
	file        *os.File
	size        int64
	err         error
}

func newSpillWriter(directory string, inlineBytes int) *spillWriter {
	return &spillWriter{
		directory:   directory,
		inlineBytes: inlineBytes,
	}
}

func (w *spillWriter) Write(value []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.file == nil && w.buffer.Len()+len(value) <= w.inlineBytes {
		return w.buffer.Write(value)
	}
	if w.file == nil {
		w.file, w.err = createSpillFile(w.directory)
		if w.err != nil {
			return 0, w.err
		}
		var written int
		written, w.err = w.file.Write(w.buffer.Bytes())
		w.size = int64(written)
		w.buffer.Reset()
		if w.err != nil {
			return 0, w.err
		}
	}
	written, err := w.file.Write(value)
	w.size += int64(written)
	w.err = err
	return written, err
}

// Finish 关闭并落定临时文件；写入或关闭失败时清理半成品文件且不暴露路径。
func (w *spillWriter) Finish() (string, spillFile, error) {
	if w.file == nil {
		return w.buffer.String(), spillFile{}, w.err
	}
	err := errors.Join(w.err, w.file.Close())
	if err != nil {
		_ = os.Remove(w.file.Name())
		return "", spillFile{}, err
	}
	return "", spillFile{Path: w.file.Name(), Size: w.size}, nil
}
