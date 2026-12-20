package platform

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"praxis/core"
)

const (
	redactedValue    = "[REDACTED]"
	truncatedSuffix  = "...[truncated]"
	logMaxFileBytes  = 10 << 20
	logMaxBackups    = 3
	logMaxEntryBytes = 64 << 10
)

// Logger 封装面向 praxis.log 的结构化 JSON 诊断日志写入与生命周期管理。
// 调用方仅在 OpenLogger 成功返回非空实例后调用其方法。
type Logger struct {
	slog *slog.Logger
	sink *rotatingFile
}

// OpenLogger 打开或创建 praxis.log，启用敏感字段脱敏、单条长度限制与按体积轮转；
// mirrorStderr 为 true 时同时向标准错误输出人类可读的本地时间脱敏日志，便于常驻控制台调试。
func OpenLogger(path string, mirrorStderr bool) (*Logger, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, core.NewError(
			core.ErrInternal,
			"创建日志目录失败。",
			fmt.Errorf("create log directory: %w", err),
		)
	}
	file, size, err := openLogFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY)
	if err != nil {
		return nil, core.NewError(core.ErrInternal, "打开日志文件失败。", err)
	}

	sink := &rotatingFile{
		path:          path,
		maxFileBytes:  logMaxFileBytes,
		maxBackups:    logMaxBackups,
		maxEntryBytes: logMaxEntryBytes,
		file:          file,
		size:          size,
	}
	maxFieldBytes := logMaxEntryBytes / 2
	fileHandler := slog.NewJSONHandler(sink, &slog.HandlerOptions{
		Level: slog.LevelInfo,
		ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
			return sanitizeAttr(groups, attr, maxFieldBytes)
		},
	})
	var rootHandler slog.Handler = fileHandler
	if mirrorStderr {
		consoleHandler := slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
			Level: slog.LevelInfo,
			ReplaceAttr: func(groups []string, attr slog.Attr) slog.Attr {
				if len(groups) == 0 && attr.Key == slog.TimeKey && attr.Value.Kind() == slog.KindTime {
					return slog.String(slog.TimeKey, attr.Value.Time().Local().Format("15:04:05"))
				}
				return sanitizeAttr(groups, attr, 512)
			},
		})
		rootHandler = multiHandler{handlers: []slog.Handler{fileHandler, consoleHandler}}
	}
	return &Logger{
		slog: slog.New(rootHandler),
		sink: sink,
	}, nil
}

type multiHandler struct {
	handlers []slog.Handler
}

func (m multiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	for _, h := range m.handlers {
		if h.Enabled(ctx, level) {
			return true
		}
	}
	return false
}

func (m multiHandler) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	for _, h := range m.handlers {
		if h.Enabled(ctx, r.Level) {
			if err := h.Handle(ctx, r.Clone()); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func (m multiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		next[i] = h.WithAttrs(attrs)
	}
	return multiHandler{handlers: next}
}

func (m multiHandler) WithGroup(name string) slog.Handler {
	next := make([]slog.Handler, len(m.handlers))
	for i, h := range m.handlers {
		next[i] = h.WithGroup(name)
	}
	return multiHandler{handlers: next}
}

// Slog 返回底层带脱敏与轮转能力的 *slog.Logger，供启动装配期注册为进程默认日志器。
func (l *Logger) Slog() *slog.Logger {
	return l.slog
}

// Close 刷盘并关闭底层诊断日志文件；重复关闭幂等返回 nil，关闭后写入静默丢弃。
func (l *Logger) Close() error {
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
		return core.NewError(
			core.ErrInternal,
			"关闭日志文件失败。",
			fmt.Errorf("close log file: %w", err),
		)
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
	if _, err := LstatFile(path); err != nil && !errors.Is(err, ErrPathNotFound) {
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
			return slog.String(attr.Key, truncateUTF8WithSuffix(attr.Value.String(), maxFieldBytes, truncatedSuffix))
		}
	}
	if attr.Key != "" && isSensitiveKey(attr.Key) {
		return slog.String(attr.Key, redactedValue)
	}
	val := attr.Value.Resolve()
	switch val.Kind() {
	case slog.KindString:
		return slog.String(attr.Key, truncateUTF8WithSuffix(val.String(), maxFieldBytes, truncatedSuffix))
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
			return slog.String(attr.Key, truncateUTF8WithSuffix(err.Error(), maxFieldBytes, truncatedSuffix))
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

// TruncateUTF8 按最大 UTF-8 字节数截断字符串并附加省略号，避免切裂多字节字符。
func TruncateUTF8(s string, maxBytes int) string {
	return truncateUTF8WithSuffix(s, maxBytes, "...")
}

// TruncateRunes 按最大 Unicode 字符数截断字符串，超限时附加省略号。
func TruncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return string(runes[:maxRunes]) + "..."
}

func truncateUTF8WithSuffix(s string, maxBytes int, suffix string) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= len(suffix) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut]
	}
	cut := maxBytes - len(suffix)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + suffix
}
