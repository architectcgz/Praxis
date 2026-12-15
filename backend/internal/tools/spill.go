package tools

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	spillOutputNotice = "Full tool output was saved to a temporary file. " +
		"Use read_file with startLine/endLine or offset/limit to inspect it; temporary files may be cleaned up."
	toolOutputSaveFailedMessage = "The tool has already run, but saving its output failed. " +
		"Do not rerun the operation solely to recover its output."
)

// OutputSpill 管理超长工具输出的当前会话私有临时目录与内联截断转存。
type OutputSpill struct {
	Root string
}

// NewOutputSpill 构造基于指定临时根目录的工具输出转存管理器。
func NewOutputSpill(baseDir string) OutputSpill {
	return OutputSpill{Root: filepath.Clean(baseDir)}
}

// SessionDir 返回指定会话私有的工具输出转存目录路径。
func (s OutputSpill) SessionDir(sessionID string) string {
	return filepath.Join(s.Root, sessionID)
}

// BoundResult 按 InlineResultBytes 限制工具回执内联字节体积，超限时将完整正文转存至当前会话私有临时文件；
// 转存失败时统一产出带勿重跑提示的 tool_output_save_failed 回执。
func (s OutputSpill) BoundResult(sessionID string, result ToolResult) ToolResult {
	if len(result.Text) <= InlineResultBytes {
		return result
	}
	file, err := saveSpillFile(s.SessionDir(sessionID), result.Text)
	if err != nil {
		return newOutputSaveFailedResult(preserveSpillCause(err, result.Cause))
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
		return newOutputSaveFailedResult(preserveSpillCause(err, result.Cause))
	}
	result.Text = string(encoded)
	return result
}

func preserveSpillCause(saveErr, toolCause error) error {
	if toolCause == nil {
		return saveErr
	}
	return fmt.Errorf("%w (tool cause: %v)", saveErr, toolCause)
}

// newOutputSaveFailedResult 统一构造临时输出转存失败回执，保留勿重跑提示与内部诊断根因。
func newOutputSaveFailedResult(cause error) ToolResult {
	result := NewToolFailure(
		core.Failure{Code: string(core.ErrToolOutputSaveFailed)},
		toolOutputSaveFailedMessage,
	)
	result.Cause = cause
	return result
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
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(file.Name())
		return spillFile{}, combineFileCloseError(writeErr, closeErr)
	}
	return spillFile{Path: file.Name(), Size: int64(size)}, nil
}

func createSpillFile(directory string) (*os.File, error) {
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

// spillWriter 在达到 InlineResultBytes 前保留内存缓冲，超限后将已有与后续字节流式转存到临时文件。
// 同一实例同时作为 exec.Cmd 的 stdout 与 stderr 时，由 os/exec 内部保证串行写入。
type spillWriter struct {
	directory string
	buffer    bytes.Buffer
	file      *os.File
	size      int64
	err       error
}

func newSpillWriter(directory string) *spillWriter {
	return &spillWriter{
		directory: directory,
	}
}

func (w *spillWriter) Write(value []byte) (int, error) {
	if w.err != nil {
		return 0, w.err
	}
	if w.file == nil && w.buffer.Len()+len(value) <= InlineResultBytes {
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
	closeErr := w.file.Close()
	if w.err != nil || closeErr != nil {
		_ = os.Remove(w.file.Name())
		return "", spillFile{}, combineFileCloseError(w.err, closeErr)
	}
	return "", spillFile{Path: w.file.Name(), Size: w.size}, nil
}

func combineFileCloseError(primaryErr, closeErr error) error {
	if primaryErr != nil && closeErr != nil {
		return fmt.Errorf("%w (close failed: %v)", primaryErr, closeErr)
	}
	if primaryErr != nil {
		return primaryErr
	}
	return closeErr
}
