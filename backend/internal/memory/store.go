// Package memory 管理本地可读的长期个人档案 profile.md 与命名 Markdown 笔记的读写与检索。
package memory

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	profileFileName       = "profile.md"
	notesDirName          = "notes"
	maxMemoryFileBytes    = 256 * 1024
	maxProfilePromptBytes = 16 * 1024
	maxNoteNameLen        = 64
	defaultSearchLimit    = 10
	maxSearchLimit        = 30

	defaultProfileContent = `# User Profile

## Preferences & Communication Style
- (Fill in or let Praxis record communication preferences, tone, and habits here.)

## Ongoing Projects & Context
- (Current work, active repositories, and goals.)

## Important Facts
- (Dates, routines, and durable context worth remembering across conversations.)
`
)

// NoteInfo 描述单个命名笔记的摘要元信息。
type NoteInfo struct {
	Name      string    `json:"name"`
	SizeBytes int64     `json:"sizeBytes"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SearchMatch 表示单条记忆关键词命中片段。
type SearchMatch struct {
	Target  string `json:"target"`
	Line    int    `json:"line"`
	Snippet string `json:"snippet"`
}

// Store 独占数据根下 memory/ 目录的安全读写与检索，通过单锁串行化保护主/子并发访问。
type Store struct {
	dir         string
	profilePath string
	notesDir    string
	mu          sync.Mutex
}

// NewStore 构造指向指定 memory 目录的长期记忆存储。
func NewStore(dir string) *Store {
	clean := filepath.Clean(dir)
	return &Store{
		dir:         clean,
		profilePath: filepath.Join(clean, profileFileName),
		notesDir:    filepath.Join(clean, notesDirName),
	}
}

// EnsureInitialized 准备 memory/、memory/notes/ 目录并以不覆写方式初始化 profile.md。
func (s *Store) EnsureInitialized() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, dir := range []string{s.dir, s.notesDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return core.NewError(core.ErrStorageError, nil, fmt.Errorf("create memory directory %q: %w", dir, err))
		}
	}
	file, err := os.OpenFile(s.profilePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return core.NewError(core.ErrStorageError, nil, fmt.Errorf("create default profile: %w", err))
	}
	if _, err := file.WriteString(defaultProfileContent); err != nil {
		_ = file.Close()
		_ = os.Remove(s.profilePath)
		return core.NewError(core.ErrStorageError, nil, fmt.Errorf("write default profile: %w", err))
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(s.profilePath)
		return core.NewError(core.ErrStorageError, nil, fmt.Errorf("sync default profile: %w", err))
	}
	if err := file.Close(); err != nil {
		return core.NewError(core.ErrStorageError, nil, fmt.Errorf("close default profile: %w", err))
	}
	return nil
}

// ReadProfile 读取核心个人档案 profile.md；缺失时返回空字符串。
func (s *Store) ReadProfile() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := readBoundedFile(s.profilePath)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// PromptProfile 读取并按提示词上限裁剪 profile.md，供每次主 Run 注入系统提示词。
func (s *Store) PromptProfile() string {
	text, err := s.ReadProfile()
	if err != nil {
		return ""
	}
	text = strings.TrimSpace(text)
	if len(text) <= maxProfilePromptBytes {
		return text
	}
	cut := maxProfilePromptBytes
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return strings.TrimSpace(text[:cut]) + "\n...(truncated)"
}

// WriteProfile 原子覆盖或追加更新核心个人档案 profile.md。
func (s *Store) WriteProfile(content string, appendMode bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := content
	if appendMode {
		existing, err := readBoundedFile(s.profilePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		next = joinMemoryContent(string(existing), content)
	}
	return writeFileAtomic(s.profilePath, next)
}

// ReadNote 读取指定命名笔记 notes/<name>.md；不存在时返回 generic.not_found。
func (s *Store) ReadNote(name string) (string, error) {
	notePath, err := s.resolveNotePath(name)
	if err != nil {
		return "", err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	data, err := readBoundedFile(notePath)
	if errors.Is(err, os.ErrNotExist) {
		return "", core.NewError(
			core.ErrNotFound,
			map[string]any{core.ErrParamResource: "memory_note"},
			fmt.Errorf("memory note %q not found", name),
		)
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// WriteNote 原子覆盖或追加写入指定命名笔记 notes/<name>.md。
func (s *Store) WriteNote(name, content string, appendMode bool) error {
	notePath, err := s.resolveNotePath(name)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := os.MkdirAll(s.notesDir, 0o700); err != nil {
		return core.NewError(core.ErrStorageError, nil, fmt.Errorf("create notes directory: %w", err))
	}
	next := content
	if appendMode {
		existing, err := readBoundedFile(notePath)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		next = joinMemoryContent(string(existing), content)
	}
	return writeFileAtomic(notePath, next)
}

// ListNotes 按更新时间倒序列出 notes/ 下的全部 Markdown 笔记。
func (s *Store) ListNotes() ([]NoteInfo, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	entries, err := os.ReadDir(s.notesDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, core.NewError(core.ErrStorageError, nil, fmt.Errorf("list memory notes: %w", err))
	}
	notes := make([]NoteInfo, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || platform.IsLinkMode(entry.Type()) {
			continue
		}
		name, ok := strings.CutSuffix(entry.Name(), ".md")
		if !ok || !ValidNoteName(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		notes = append(notes, NoteInfo{
			Name:      name,
			SizeBytes: info.Size(),
			UpdatedAt: info.ModTime().UTC(),
		})
	}
	slices.SortFunc(notes, func(a, b NoteInfo) int {
		if c := b.UpdatedAt.Compare(a.UpdatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.Name, b.Name)
	})
	return notes, nil
}

// Search 在 profile.md 与全部命名笔记中按大小写无关关键词检索匹配行及上下文片段。
func (s *Store) Search(query string, limit int) ([]SearchMatch, error) {
	terms := splitSearchTerms(query)
	if len(terms) == 0 {
		return nil, core.NewError(
			core.ErrInvalidValue,
			map[string]any{
				core.ErrParamField:  "query",
				core.ErrParamReason: "required",
			},
			errors.New("memory search query is required"),
		)
	}
	if limit <= 0 {
		limit = defaultSearchLimit
	}
	if limit > maxSearchLimit {
		limit = maxSearchLimit
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	type searchFile struct {
		target string
		path   string
	}
	files := []searchFile{{target: "profile", path: s.profilePath}}
	if entries, err := os.ReadDir(s.notesDir); err == nil {
		for _, entry := range entries {
			if entry.IsDir() || platform.IsLinkMode(entry.Type()) {
				continue
			}
			name, ok := strings.CutSuffix(entry.Name(), ".md")
			if !ok || !ValidNoteName(name) {
				continue
			}
			files = append(files, searchFile{
				target: "note:" + name,
				path:   filepath.Join(s.notesDir, entry.Name()),
			})
		}
	}

	var matches []SearchMatch
	for _, f := range files {
		data, err := readBoundedFile(f.path)
		if err != nil {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
		for idx, line := range lines {
			lower := strings.ToLower(line)
			if !matchesAnyTerm(lower, terms) {
				continue
			}
			matches = append(matches, SearchMatch{
				Target:  f.target,
				Line:    idx + 1,
				Snippet: buildSnippet(lines, idx),
			})
			if len(matches) >= limit {
				return matches, nil
			}
		}
	}
	return matches, nil
}

// ValidNoteName 校验安全笔记标识（小写字母/数字开头，仅含小写字母、数字、连字符与下划线）。
func ValidNoteName(name string) bool {
	if len(name) == 0 || len(name) > maxNoteNameLen {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return !platform.IsWindowsReservedName(name)
}

func (s *Store) resolveNotePath(name string) (string, error) {
	if !ValidNoteName(name) {
		return "", core.NewError(
			core.ErrInvalidValue,
			map[string]any{
				core.ErrParamField:  "name",
				core.ErrParamReason: "invalid",
			},
			fmt.Errorf("invalid memory note name %q", name),
		)
	}
	return filepath.Join(s.notesDir, name+".md"), nil
}

func readBoundedFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if platform.IsLinkMode(info.Mode()) || !info.Mode().IsRegular() {
		return nil, core.NewError(core.ErrStorageError, nil, fmt.Errorf("memory file %q must be a regular file", path))
	}
	if info.Size() > maxMemoryFileBytes {
		return nil, core.NewError(core.ErrStorageError, nil, fmt.Errorf("memory file %q exceeds %d bytes", path, maxMemoryFileBytes))
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, core.NewError(core.ErrStorageError, nil, fmt.Errorf("read memory file %q: %w", path, err))
	}
	return data, nil
}

func writeFileAtomic(path, content string) error {
	if !utf8.ValidString(content) {
		return core.NewError(
			core.ErrInvalidValue,
			map[string]any{core.ErrParamField: "content", core.ErrParamReason: "invalid_utf8"},
			errors.New("memory content must be valid UTF-8"),
		)
	}
	if len(content) > maxMemoryFileBytes {
		return core.NewError(
			core.ErrInvalidValue,
			map[string]any{core.ErrParamField: "content", core.ErrParamReason: "too_large"},
			fmt.Errorf("memory content exceeds %d bytes", maxMemoryFileBytes),
		)
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if normalized != "" && !strings.HasSuffix(normalized, "\n") {
		normalized += "\n"
	}

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".mem-*.tmp")
	if err != nil {
		return core.NewError(core.ErrStorageError, nil, fmt.Errorf("create temp memory file: %w", err))
	}
	tmpPath := tmp.Name()
	cleanup := func(primary error, needClose bool) error {
		if needClose {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpPath)
		return core.NewError(core.ErrStorageError, nil, primary)
	}

	if _, err := tmp.WriteString(normalized); err != nil {
		return cleanup(fmt.Errorf("write temp memory file: %w", err), true)
	}
	if err := tmp.Sync(); err != nil {
		return cleanup(fmt.Errorf("sync temp memory file: %w", err), true)
	}
	if err := tmp.Close(); err != nil {
		return cleanup(fmt.Errorf("close temp memory file: %w", err), false)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return cleanup(fmt.Errorf("replace memory file %q: %w", path, err), false)
	}
	_ = platform.SyncDir(dir)
	return nil
}

func joinMemoryContent(existing, addition string) string {
	left := strings.TrimRight(strings.ReplaceAll(existing, "\r\n", "\n"), "\n")
	right := strings.TrimLeft(strings.ReplaceAll(addition, "\r\n", "\n"), "\n")
	if left == "" {
		return right
	}
	if right == "" {
		return left
	}
	return left + "\n\n" + right
}

func splitSearchTerms(query string) []string {
	fields := strings.Fields(strings.ToLower(strings.TrimSpace(query)))
	return fields
}

func matchesAnyTerm(lowerLine string, terms []string) bool {
	for _, term := range terms {
		if strings.Contains(lowerLine, term) {
			return true
		}
	}
	return false
}

func buildSnippet(lines []string, center int) string {
	start := max(0, center-1)
	end := min(len(lines), center+2)
	snippet := strings.TrimSpace(strings.Join(lines[start:end], "\n"))
	if len(snippet) > 400 {
		cut := 400
		for cut > 0 && !utf8.RuneStart(snippet[cut]) {
			cut--
		}
		snippet = snippet[:cut] + "..."
	}
	return snippet
}
