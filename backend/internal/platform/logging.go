package platform

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"praxis/core"
)

const (
	redactedValue   = "[REDACTED]"
	truncatedSuffix = "...[truncated]"
)

// LogOptions 配置诊断日志文件的体积上限、轮转保留份数与单条最大字节数。
type LogOptions struct {
	MaxFileBytes  int64
	MaxBackups    int
	MaxEntryBytes int
}

// Logger 封装面向 praxis.log 的结构化 JSON 诊断日志写入与生命周期管理。
type Logger struct {
	slog *slog.Logger
	sink *rotatingFile
}

// OpenLogger 打开或创建 praxis.log，启用敏感字段脱敏、单条长度限制与按体积轮转。
func OpenLogger(path string, opts LogOptions) (*Logger, error) {
	file, size, err := openLogFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY)
	if err != nil {
		return nil, core.NewError(core.ErrStorageError, nil, err)
	}

	sink := &rotatingFile{
		path:          path,
		maxFileBytes:  opts.MaxFileBytes,
		maxBackups:    opts.MaxBackups,
		maxEntryBytes: opts.MaxEntryBytes,
		file:          file,
		size:          size,
	}
	maxFieldBytes := opts.MaxEntryBytes / 2
	handler := slog.NewJSONHandler(sink, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			return sanitizeAttr(groups, attr, maxFieldBytes)
		},
	})
	return &Logger{
		slog: slog.New(handler),
		sink: sink,
	}, nil
}

// Info 写入 INFO 级别单行 JSON 诊断日志。
func (l *Logger) Info(msg string, attrs ...any) {
	if l != nil {
		l.slog.Info(msg, attrs...)
	}
}

// Warn 写入 WARN 级别单行 JSON 诊断日志。
func (l *Logger) Warn(msg string, attrs ...any) {
	if l != nil {
		l.slog.Warn(msg, attrs...)
	}
}

// Error 写入 ERROR 级别单行 JSON 诊断日志。
func (l *Logger) Error(msg string, attrs ...any) {
	if l != nil {
		l.slog.Error(msg, attrs...)
	}
}

// Close 刷盘并关闭底层诊断日志文件；重复关闭幂等返回 nil，关闭后写入静默丢弃。
func (l *Logger) Close() error {
	if l == nil {
		return nil
	}
	return l.sink.close()
}

type rotatingFile struct {
	path          string
	maxFileBytes  int64
	maxBackups    int
	maxEntryBytes int

	mu     sync.Mutex
	file   *os.File
	size   int64
	closed bool
}

// Write 接收 slog.JSONHandler 编好的整行 JSON，串行执行超长兜底、按大小轮转与静默降级写入。
func (w *rotatingFile) Write(p []byte) (int, error) {
	line := p
	if len(line) > w.maxEntryBytes {
		line = fmt.Appendf(
			nil,
			"{\"time\":%q,\"level\":\"WARN\",\"msg\":\"log entry truncated\",\"originalBytes\":%d}\n",
			time.Now().UTC().Format(time.RFC3339Nano),
			len(p),
		)
	}

	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return len(p), nil
	}
	if w.size > 0 && w.size+int64(len(line)) > w.maxFileBytes {
		w.rotateLocked()
	}
	if w.file == nil {
		_, _ = os.Stderr.Write(line)
		return len(p), nil
	}
	written, err := w.file.Write(line)
	if written > 0 {
		w.size += int64(written)
	}
	if err != nil {
		_, _ = os.Stderr.Write(line)
	}
	return len(p), nil
}

func (w *rotatingFile) close() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil
	}
	w.closed = true
	if w.file == nil {
		return nil
	}
	file := w.file
	w.file = nil
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return core.NewError(core.ErrStorageError, nil, fmt.Errorf("close log file: %w", err))
	}
	return nil
}

func (w *rotatingFile) rotateLocked() {
	if w.file != nil {
		_ = w.file.Sync()
		_ = w.file.Close()
		w.file = nil
	}
	_ = os.Remove(fmt.Sprintf("%s.%d", w.path, w.maxBackups))
	for i := w.maxBackups - 1; i >= 1; i-- {
		src := fmt.Sprintf("%s.%d", w.path, i)
		dst := fmt.Sprintf("%s.%d", w.path, i+1)
		_ = os.Remove(dst)
		_ = os.Rename(src, dst)
	}
	firstBackup := w.path + ".1"
	_ = os.Remove(firstBackup)
	if err := os.Rename(w.path, firstBackup); err != nil {
		if reopened, size, reopenErr := openLogFile(w.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY); reopenErr == nil {
			w.file = reopened
			w.size = size
		}
		return
	}
	if file, size, err := openLogFile(w.path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY); err == nil {
		w.file = file
		w.size = size
	}
}

func openLogFile(path string, flag int) (*os.File, int64, error) {
	if info, err := os.Lstat(path); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return nil, 0, errors.New("log path must not be a symlink")
		}
		if info.IsDir() {
			return nil, 0, errors.New("log path must not be a directory")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, 0, fmt.Errorf("inspect log path: %w", err)
	}
	file, err := os.OpenFile(path, flag, 0o600)
	if err != nil {
		return nil, 0, fmt.Errorf("open log file: %w", err)
	}
	if err := file.Chmod(0o600); err != nil {
		_ = file.Close()
		return nil, 0, fmt.Errorf("restrict log file permissions: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, 0, fmt.Errorf("stat log file: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, 0, errors.New("log path is not a regular file")
	}
	return file, info.Size(), nil
}

func sanitizeAttr(groups []string, attr slog.Attr, maxFieldBytes int) slog.Attr {
	if len(groups) == 0 {
		switch attr.Key {
		case slog.TimeKey:
			if attr.Value.Kind() == slog.KindTime {
				return slog.Time(attr.Key, attr.Value.Time().UTC())
			}
			return attr
		case slog.LevelKey:
			return attr
		case slog.MessageKey:
			return slog.String(attr.Key, truncateUTF8(attr.Value.String(), maxFieldBytes))
		}
	}
	if attr.Key != "" && isSensitiveKey(attr.Key) {
		return slog.String(attr.Key, redactedValue)
	}
	val := attr.Value.Resolve()
	switch val.Kind() {
	case slog.KindString:
		return slog.String(attr.Key, truncateUTF8(val.String(), maxFieldBytes))
	case slog.KindGroup:
		subAttrs := val.Group()
		nextGroups := groups
		if attr.Key != "" {
			nextGroups = append(groups[:len(groups):len(groups)], attr.Key)
		}
		sanitized := make([]slog.Attr, len(subAttrs))
		for i, sub := range subAttrs {
			sanitized[i] = sanitizeAttr(nextGroups, sub, maxFieldBytes)
		}
		return slog.Attr{
			Key:   attr.Key,
			Value: slog.GroupValue(sanitized...),
		}
	case slog.KindAny:
		if err, ok := val.Any().(error); ok && err != nil {
			return slog.String(attr.Key, truncateUTF8(err.Error(), maxFieldBytes))
		}
	}
	return slog.Attr{
		Key:   attr.Key,
		Value: val,
	}
}

var keyNormReplacer = strings.NewReplacer("_", "", "-", "", " ", "")

func isSensitiveKey(key string) bool {
	norm := keyNormReplacer.Replace(strings.ToLower(key))
	if norm == "token" || strings.HasSuffix(norm, "token") {
		return true
	}
	for _, needle := range sensitiveKeyNeedles {
		if strings.Contains(norm, needle) {
			return true
		}
	}
	return false
}

var sensitiveKeyNeedles = []string{
	"apikey",
	"authorization",
	"authheader",
	"secret",
	"password",
	"passwd",
	"passphrase",
	"credential",
	"privatekey",
	"cookie",
	"bearer",
}

func truncateUTF8(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(truncatedSuffix) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - len(truncatedSuffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + truncatedSuffix
}
