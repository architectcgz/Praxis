// Package memory 管理作用域隔离的纯 Markdown 长期记忆存储、预算告警注入与纯 Go 中英文排序检索。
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
	profileFileName      = "profile.md"
	notesDirName         = "notes"
	roomsDirName         = "rooms"
	agentsDirName        = "agents"
	maxMemoryFileBytes   = 256 * 1024
	defaultBudgetBytes   = 8192
	budgetWarningPercent = 80
	maxSlugLen           = 64
	defaultSearchLimit   = 10
	maxSearchLimit       = 30

	defaultProfileContent = `# Owner Profile

<!-- Personal preferences, habits, ongoing projects, and key dates maintained for C2C chat. -->
`
)

// WriteMode 标识长期记忆写入模式：局部精确替换、末尾追加或全量覆写。
type WriteMode string

const (
	WriteModePatch     WriteMode = "patch"
	WriteModeAppend    WriteMode = "append"
	WriteModeOverwrite WriteMode = "overwrite"
)

// WriteRequest 描述一次带作用域权限校验的长期记忆写入参数。
type WriteRequest struct {
	Target  string
	Mode    WriteMode
	Content string
	OldText string
	NewText string
}

// WriteResult 返回写入成功后的规范化目标标识与当前文件大小。
type WriteResult struct {
	Target    string    `json:"target"`
	Mode      WriteMode `json:"mode"`
	SizeBytes int       `json:"sizeBytes"`
}

// EntryInfo 描述当前作用域可见的单个记忆文件元信息。
type EntryInfo struct {
	Target    string    `json:"target"`
	Writable  bool      `json:"writable"`
	SizeBytes int64     `json:"sizeBytes"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// SearchMatch 表示单条按 BM25 相关性排序的记忆检索命中片段。
type SearchMatch struct {
	Target  string  `json:"target"`
	Line    int     `json:"line"`
	Score   float64 `json:"score"`
	Snippet string  `json:"snippet"`
}

type scopeKind uint8

const (
	scopeC2C scopeKind = iota + 1
	scopeGroupRoom
	scopeJob
)

type resolvedTarget struct {
	canonical string
	path      string
	writable  bool
	deletable bool
}

// Store 独占数据根下 memory/ 目录的安全持久化存储，零 SQLite 依赖，通过单锁串行化读写。
type Store struct {
	dir         string
	profilePath string
	notesDir    string
	roomsDir    string
	agentsDir   string
	mu          sync.Mutex
}

// NewStore 构造指向指定 memory 目录的长期记忆存储。
func NewStore(dir string) *Store {
	clean := filepath.Clean(dir)
	return &Store{
		dir:         clean,
		profilePath: filepath.Join(clean, profileFileName),
		notesDir:    filepath.Join(clean, notesDirName),
		roomsDir:    filepath.Join(clean, roomsDirName),
		agentsDir:   filepath.Join(clean, agentsDirName),
	}
}

// EnsureInitialized 准备 memory 子目录并以不覆写方式初始化 profile.md。
func (s *Store) EnsureInitialized() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	dirs := []string{
		s.dir,
		s.notesDir,
		s.roomsDir,
		s.agentsDir,
	}
	for _, dir := range dirs {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return core.NewError(
				core.ErrInternal,
				"初始化记忆存储目录失败。",
				fmt.Errorf("create memory directory %q: %w", dir, err),
			)
		}
	}
	file, err := os.OpenFile(s.profilePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return core.NewError(
			core.ErrInternal,
			"创建默认个人档案失败。",
			fmt.Errorf("create default profile: %w", err),
		)
	}
	if _, err := file.WriteString(defaultProfileContent); err != nil {
		_ = file.Close()
		_ = os.Remove(s.profilePath)
		return core.NewError(
			core.ErrInternal,
			"写入默认个人档案失败。",
			fmt.Errorf("write default profile: %w", err),
		)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(s.profilePath)
		return core.NewError(
			core.ErrInternal,
			"刷盘默认个人档案失败。",
			fmt.Errorf("sync default profile: %w", err),
		)
	}
	if err := file.Close(); err != nil {
		return core.NewError(
			core.ErrInternal,
			"关闭默认个人档案失败。",
			fmt.Errorf("close default profile: %w", err),
		)
	}
	return nil
}

// ScopedView 强制隔离私聊伴侣、多智能体群聊与定时任务的长期记忆可见边界与读写权限。
type ScopedView struct {
	store   *Store
	kind    scopeKind
	roomID  string
	agentID string
}

// ForC2C 构造主私聊视图：RW profile.md / notes/*.md / agents/<agentID>.md，RO rooms/*.md。
func (s *Store) ForC2C(agentID string) *ScopedView {
	if strings.TrimSpace(agentID) == "" {
		agentID = core.AgentPrimaryID
	}
	return &ScopedView{
		store:   s,
		kind:    scopeC2C,
		agentID: agentID,
	}
}

// ForGroupRoom 构造多智能体群聊视图：严格封锁 profile.md 与 notes/*.md，仅 RW rooms/<roomID>.md 与 agents/<agentID>.md。
func (s *Store) ForGroupRoom(roomID, agentID string) *ScopedView {
	return &ScopedView{
		store:   s,
		kind:    scopeGroupRoom,
		roomID:  strings.TrimSpace(roomID),
		agentID: strings.TrimSpace(agentID),
	}
}

// ForJob 构造无人值守定时任务视图：RO profile.md 与 notes/*.md，RW agents/<agentID>.md。
func (s *Store) ForJob(agentID string) *ScopedView {
	if strings.TrimSpace(agentID) == "" {
		agentID = core.AgentPrimaryID
	}
	return &ScopedView{
		store:   s,
		kind:    scopeJob,
		agentID: agentID,
	}
}

// Read 读取当前作用域允许访问的指定记忆文件；不存在时 profile/room/agent 返回空串，笔记返回 ErrNotFound。
func (v *ScopedView) Read(target string) (string, error) {
	resolved, err := v.resolveTarget(target, false)
	if err != nil {
		return "", err
	}
	v.store.mu.Lock()
	defer v.store.mu.Unlock()

	data, err := readBoundedFile(resolved.path)
	if errors.Is(err, os.ErrNotExist) {
		if strings.HasPrefix(resolved.canonical, "note:") {
			return "", core.NewError(
				core.ErrNotFound,
				fmt.Sprintf("记忆笔记 %q 不存在。", resolved.canonical),
				fmt.Errorf("memory target %q not found", resolved.canonical),
			)
		}
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// List 列出当前作用域内所有可读记忆文件及其读写权限、体积与更新时间。
func (v *ScopedView) List() ([]EntryInfo, error) {
	v.store.mu.Lock()
	defer v.store.mu.Unlock()

	files := v.accessibleFilesLocked()
	entries := make([]EntryInfo, 0, len(files))
	for _, f := range files {
		info, err := os.Lstat(f.path)
		if err != nil {
			continue
		}
		if platform.IsLinkMode(info.Mode()) || !info.Mode().IsRegular() {
			continue
		}
		entries = append(entries, EntryInfo{
			Target:    f.canonical,
			Writable:  f.writable,
			SizeBytes: info.Size(),
			UpdatedAt: info.ModTime().UTC(),
		})
	}
	slices.SortFunc(entries, func(a, b EntryInfo) int {
		return cmp.Compare(a.Target, b.Target)
	})
	return entries, nil
}

// Write 按 patch / append / overwrite 模式原子写入当前作用域允许修改的记忆文件。
func (v *ScopedView) Write(req WriteRequest) (WriteResult, error) {
	resolved, err := v.resolveTarget(req.Target, true)
	if err != nil {
		return WriteResult{}, err
	}

	mode := req.Mode
	if mode == "" {
		mode = WriteModeAppend
	}
	switch mode {
	case WriteModePatch:
		if req.OldText == "" {
			return WriteResult{}, core.NewError(
				core.ErrInvalidInput,
				"patch 模式必须提供非空的 old_text。",
				errors.New("memory patch requires non-empty old_text"),
			)
		}
	case WriteModeAppend, WriteModeOverwrite:
		if strings.TrimSpace(req.Content) == "" {
			return WriteResult{}, core.NewError(
				core.ErrInvalidInput,
				"写入的记忆内容不能为空。",
				errors.New("memory write content cannot be empty"),
			)
		}
	default:
		return WriteResult{}, core.NewError(
			core.ErrInvalidInput,
			"写入模式仅支持 patch、append 或 overwrite。",
			fmt.Errorf("unsupported memory write mode %q", mode),
		)
	}

	v.store.mu.Lock()
	defer v.store.mu.Unlock()

	if err := os.MkdirAll(filepath.Dir(resolved.path), 0o700); err != nil {
		return WriteResult{}, core.NewError(
			core.ErrInternal,
			"创建记忆目录失败。",
			fmt.Errorf("create memory parent dir: %w", err),
		)
	}

	var next string
	switch mode {
	case WriteModeOverwrite:
		next = req.Content
	case WriteModeAppend:
		existing, readErr := readBoundedFile(resolved.path)
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return WriteResult{}, readErr
		}
		next = joinMemoryContent(string(existing), req.Content)
	case WriteModePatch:
		existing, readErr := readBoundedFile(resolved.path)
		if errors.Is(readErr, os.ErrNotExist) {
			return WriteResult{}, core.NewError(
				core.ErrNotFound,
				fmt.Sprintf("待局部修改的记忆文件 %q 不存在。", resolved.canonical),
				fmt.Errorf("memory target %q does not exist for patch", resolved.canonical),
			)
		}
		if readErr != nil {
			return WriteResult{}, readErr
		}
		patched, patchErr := applyUniquePatch(string(existing), req.OldText, req.NewText)
		if patchErr != nil {
			return WriteResult{}, patchErr
		}
		next = patched
	}

	writtenBytes, err := writeFileAtomic(resolved.path, next)
	if err != nil {
		return WriteResult{}, err
	}
	return WriteResult{
		Target:    resolved.canonical,
		Mode:      mode,
		SizeBytes: writtenBytes,
	}, nil
}

// Delete 删除当前作用域允许删除的记忆文件（拒绝删除 profile.md 及越权文件）。
func (v *ScopedView) Delete(target string) error {
	resolved, err := v.resolveTarget(target, true)
	if err != nil {
		return err
	}
	if !resolved.deletable {
		return core.NewError(
			core.ErrInvalidInput,
			"核心个人档案 profile.md 不允许删除，请使用 memory_write 的 patch 或 overwrite 模式修改。",
			errors.New("profile.md cannot be deleted"),
		)
	}

	v.store.mu.Lock()
	defer v.store.mu.Unlock()

	if _, err := platform.LstatFile(resolved.path); err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return core.NewError(
				core.ErrNotFound,
				fmt.Sprintf("记忆文件 %q 不存在。", resolved.canonical),
				fmt.Errorf("memory target %q not found", resolved.canonical),
			)
		}
		return core.NewError(
			core.ErrInternal,
			"检查待删除记忆文件失败。",
			fmt.Errorf("inspect memory file %q: %w", resolved.path, err),
		)
	}
	if err := os.Remove(resolved.path); err != nil {
		return core.NewError(
			core.ErrInternal,
			"删除记忆文件失败。",
			fmt.Errorf("remove memory file %q: %w", resolved.path, err),
		)
	}
	_ = platform.SyncDir(filepath.Dir(resolved.path))
	return nil
}

// PromptBlock 组装当前作用域应注入系统提示词的记忆文本块；
// 超过 budgetBytes 80% 时附加 [Memory Budget Warning] 提醒智能体整理，绝不静默截断丢弃记忆。
func (v *ScopedView) PromptBlock(budgetBytes int) string {
	if v == nil || v.store == nil {
		return ""
	}
	if budgetBytes <= 0 {
		budgetBytes = defaultBudgetBytes
	}

	v.store.mu.Lock()
	defer v.store.mu.Unlock()

	type section struct {
		title string
		body  string
	}
	var sections []section
	addIfNonEmpty := func(title, path string) {
		if path == "" {
			return
		}
		data, err := readBoundedFile(path)
		if err != nil {
			return
		}
		text := strings.TrimSpace(string(data))
		if text != "" {
			sections = append(sections, section{title: title, body: text})
		}
	}

	switch v.kind {
	case scopeC2C, scopeJob:
		addIfNonEmpty("Owner Profile (profile.md)", v.store.profilePath)
		if ValidSlug(v.agentID) {
			addIfNonEmpty(
				fmt.Sprintf("Agent Memory (agents/%s.md)", v.agentID),
				filepath.Join(v.store.agentsDir, v.agentID+".md"),
			)
		}
	case scopeGroupRoom:
		if ValidSlug(v.roomID) {
			addIfNonEmpty(
				fmt.Sprintf("Room Memory (rooms/%s.md)", v.roomID),
				filepath.Join(v.store.roomsDir, v.roomID+".md"),
			)
		}
		if ValidSlug(v.agentID) {
			addIfNonEmpty(
				fmt.Sprintf("Agent Memory (agents/%s.md)", v.agentID),
				filepath.Join(v.store.agentsDir, v.agentID+".md"),
			)
		}
	}

	if len(sections) == 0 {
		return ""
	}

	var b strings.Builder
	for i, sec := range sections {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "### %s\n%s", sec.title, sec.body)
	}
	assembled := b.String()
	usedBytes := len(assembled)
	if usedBytes*100 > budgetBytes*budgetWarningPercent {
		pct := usedBytes * 100 / budgetBytes
		warning := fmt.Sprintf(
			"[Memory Budget Warning: injected memory is %d/%d bytes (%d%%). "+
				"Consolidate stale entries via memory_write(mode=\"patch\") or move details to topic notes.]\n\n",
			usedBytes,
			budgetBytes,
			pct,
		)
		return warning + assembled
	}
	return assembled
}

func (v *ScopedView) resolveTarget(raw string, requireWrite bool) (resolvedTarget, error) {
	if v == nil || v.store == nil {
		return resolvedTarget{}, core.NewError(
			core.ErrInternal,
			"记忆存储视图未初始化。",
			errors.New("memory scoped view is nil"),
		)
	}
	cleaned := strings.TrimSpace(raw)
	if cleaned == "" {
		return resolvedTarget{}, core.NewError(
			core.ErrInvalidInput,
			"记忆目标不能为空。",
			errors.New("memory target is required"),
		)
	}
	lower := strings.ToLower(strings.TrimSuffix(cleaned, ".md"))

	switch {
	case lower == "profile":
		return v.resolveProfile(requireWrite)

	case lower == "agent":
		return v.resolveAgent(v.agentID, requireWrite)

	case strings.HasPrefix(lower, "agent:"):
		return v.resolveAgent(strings.TrimPrefix(lower, "agent:"), requireWrite)

	case strings.HasPrefix(lower, "agents/"):
		return v.resolveAgent(strings.TrimPrefix(lower, "agents/"), requireWrite)

	case lower == "room":
		return v.resolveRoom(v.roomID, requireWrite)

	case strings.HasPrefix(lower, "room:"):
		return v.resolveRoom(strings.TrimPrefix(lower, "room:"), requireWrite)

	case strings.HasPrefix(lower, "rooms/"):
		return v.resolveRoom(strings.TrimPrefix(lower, "rooms/"), requireWrite)

	case strings.HasPrefix(lower, "note:"):
		return v.resolveNote(strings.TrimPrefix(lower, "note:"), requireWrite)

	case strings.HasPrefix(lower, "notes/"):
		return v.resolveNote(strings.TrimPrefix(lower, "notes/"), requireWrite)

	default:
		return v.resolveNote(lower, requireWrite)
	}
}

func (v *ScopedView) resolveProfile(requireWrite bool) (resolvedTarget, error) {
	switch v.kind {
	case scopeC2C:
		return resolvedTarget{
			canonical: "profile",
			path:      v.store.profilePath,
			writable:  true,
			deletable: false,
		}, nil
	case scopeJob:
		if requireWrite {
			return resolvedTarget{}, unauthorizedMemoryErr("定时任务仅允许只读访问 profile.md。", "job cannot modify profile.md")
		}
		return resolvedTarget{
			canonical: "profile",
			path:      v.store.profilePath,
			writable:  false,
			deletable: false,
		}, nil
	default:
		return resolvedTarget{}, unauthorizedMemoryErr(
			"群聊房间严禁访问主人个人档案 profile.md。",
			"group room cannot access profile.md",
		)
	}
}

func (v *ScopedView) resolveNote(slug string, requireWrite bool) (resolvedTarget, error) {
	if v.kind == scopeGroupRoom {
		return resolvedTarget{}, unauthorizedMemoryErr("群聊房间严禁访问主人私人笔记 notes/*.md。", "group room cannot access notes")
	}
	if !ValidSlug(slug) {
		return resolvedTarget{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("记忆笔记名称 %q 格式非法，仅支持小写字母、数字、连字符与下划线。", slug),
			fmt.Errorf("invalid memory note slug %q", slug),
		)
	}
	if v.kind == scopeJob && requireWrite {
		return resolvedTarget{}, unauthorizedMemoryErr("定时任务仅允许只读访问 notes/*.md。", "job cannot modify notes")
	}
	writable := v.kind == scopeC2C
	return resolvedTarget{
		canonical: "note:" + slug,
		path:      filepath.Join(v.store.notesDir, slug+".md"),
		writable:  writable,
		deletable: writable,
	}, nil
}

func (v *ScopedView) resolveRoom(roomID string, requireWrite bool) (resolvedTarget, error) {
	if !ValidSlug(roomID) {
		return resolvedTarget{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("房间记忆标识 %q 格式非法。", roomID),
			fmt.Errorf("invalid room memory id %q", roomID),
		)
	}
	switch v.kind {
	case scopeC2C:
		if requireWrite {
			return resolvedTarget{}, unauthorizedMemoryErr("私聊模式仅允许只读查看群聊房间记忆。", "c2c cannot modify room memory")
		}
		return resolvedTarget{
			canonical: "room:" + roomID,
			path:      filepath.Join(v.store.roomsDir, roomID+".md"),
			writable:  false,
			deletable: false,
		}, nil
	case scopeGroupRoom:
		if roomID != v.roomID {
			return resolvedTarget{}, unauthorizedMemoryErr("群聊仅允许访问当前房间自身的记忆文件。", "cross-room memory access denied")
		}
		return resolvedTarget{
			canonical: "room:" + roomID,
			path:      filepath.Join(v.store.roomsDir, roomID+".md"),
			writable:  true,
			deletable: true,
		}, nil
	default:
		return resolvedTarget{}, unauthorizedMemoryErr("定时任务不允许访问群聊房间记忆。", "job cannot access room memory")
	}
}

func (v *ScopedView) resolveAgent(agentID string, _ bool) (resolvedTarget, error) {
	if !ValidSlug(agentID) {
		return resolvedTarget{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体记忆标识 %q 格式非法。", agentID),
			fmt.Errorf("invalid agent memory id %q", agentID),
		)
	}
	if agentID != v.agentID {
		return resolvedTarget{}, unauthorizedMemoryErr("仅允许访问当前智能体自身的记忆文件。", "cross-agent memory access denied")
	}
	return resolvedTarget{
		canonical: "agent:" + agentID,
		path:      filepath.Join(v.store.agentsDir, agentID+".md"),
		writable:  true,
		deletable: true,
	}, nil
}

func (v *ScopedView) accessibleFilesLocked() []resolvedTarget {
	var files []resolvedTarget
	appendDir := func(dir, prefix string, writable, deletable bool) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, entry := range entries {
			if entry.IsDir() || platform.IsLinkMode(entry.Type()) {
				continue
			}
			slug, ok := strings.CutSuffix(entry.Name(), ".md")
			if !ok || !ValidSlug(slug) {
				continue
			}
			files = append(files, resolvedTarget{
				canonical: prefix + slug,
				path:      filepath.Join(dir, entry.Name()),
				writable:  writable,
				deletable: deletable,
			})
		}
	}

	switch v.kind {
	case scopeC2C:
		files = append(files, resolvedTarget{
			canonical: "profile",
			path:      v.store.profilePath,
			writable:  true,
		})
		appendDir(v.store.notesDir, "note:", true, true)
		appendDir(v.store.roomsDir, "room:", false, false)
		if ValidSlug(v.agentID) {
			files = append(files, resolvedTarget{
				canonical: "agent:" + v.agentID,
				path:      filepath.Join(v.store.agentsDir, v.agentID+".md"),
				writable:  true,
				deletable: true,
			})
		}
	case scopeGroupRoom:
		if ValidSlug(v.roomID) {
			files = append(files, resolvedTarget{
				canonical: "room:" + v.roomID,
				path:      filepath.Join(v.store.roomsDir, v.roomID+".md"),
				writable:  true,
				deletable: true,
			})
		}
		if ValidSlug(v.agentID) {
			files = append(files, resolvedTarget{
				canonical: "agent:" + v.agentID,
				path:      filepath.Join(v.store.agentsDir, v.agentID+".md"),
				writable:  true,
				deletable: true,
			})
		}
	case scopeJob:
		files = append(files, resolvedTarget{
			canonical: "profile",
			path:      v.store.profilePath,
			writable:  false,
		})
		appendDir(v.store.notesDir, "note:", false, false)
		if ValidSlug(v.agentID) {
			files = append(files, resolvedTarget{
				canonical: "agent:" + v.agentID,
				path:      filepath.Join(v.store.agentsDir, v.agentID+".md"),
				writable:  true,
				deletable: true,
			})
		}
	}
	return files
}

// ValidSlug 校验合法的记忆文件标识（小写字母或数字开头，仅含小写字母、数字、连字符与下划线）。
func ValidSlug(name string) bool {
	if len(name) == 0 || len(name) > maxSlugLen {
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

func unauthorizedMemoryErr(userMsg, reason string) error {
	return core.NewError(core.ErrUnauthorized, userMsg, errors.New(reason))
}

func applyUniquePatch(existing, oldText, newText string) (string, error) {
	normExisting := strings.ReplaceAll(existing, "\r\n", "\n")
	normOld := strings.ReplaceAll(oldText, "\r\n", "\n")
	normNew := strings.ReplaceAll(newText, "\r\n", "\n")

	count := strings.Count(normExisting, normOld)
	if count == 0 {
		return "", core.NewError(
			core.ErrNotFound,
			"在目标记忆文件中未找到与 old_text 完全匹配的片段。",
			errors.New("patch old_text not found in memory file"),
		)
	}
	if count > 1 {
		return "", core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("old_text 在记忆文件中命中了 %d 处，请提供更多上下文确保唯一匹配。", count),
			fmt.Errorf("patch old_text matched %d times; expected unique match", count),
		)
	}
	return strings.Replace(normExisting, normOld, normNew, 1), nil
}

func readBoundedFile(path string) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if platform.IsLinkMode(info.Mode()) || !info.Mode().IsRegular() {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"记忆文件必须是普通文件，不支持符号链接。",
			fmt.Errorf("memory file %q must be a regular file", path),
		)
	}
	if info.Size() > maxMemoryFileBytes {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"记忆文件体积超出 256 KiB 限制。",
			fmt.Errorf("memory file %q exceeds %d bytes", path, maxMemoryFileBytes),
		)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, core.NewError(
			core.ErrInternal,
			"读取记忆文件失败。",
			fmt.Errorf("read memory file %q: %w", path, err),
		)
	}
	return data, nil
}

func writeFileAtomic(path, content string) (int, error) {
	if !utf8.ValidString(content) {
		return 0, core.NewError(
			core.ErrInvalidInput,
			"记忆内容必须是有效的 UTF-8 文本。",
			errors.New("memory content must be valid UTF-8"),
		)
	}
	normalized := strings.ReplaceAll(content, "\r\n", "\n")
	if normalized != "" && !strings.HasSuffix(normalized, "\n") {
		normalized += "\n"
	}
	if len(normalized) > maxMemoryFileBytes {
		return 0, core.NewError(
			core.ErrInvalidInput,
			"记忆内容超出 256 KiB 大小限制。",
			fmt.Errorf("memory content exceeds %d bytes", maxMemoryFileBytes),
		)
	}

	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".mem-*.tmp")
	if err != nil {
		return 0, core.NewError(
			core.ErrInternal,
			"创建临时记忆文件失败。",
			fmt.Errorf("create temp memory file: %w", err),
		)
	}
	tmpPath := tmp.Name()
	cleanup := func(primary error, needClose bool) (int, error) {
		if needClose {
			_ = tmp.Close()
		}
		_ = os.Remove(tmpPath)
		return 0, core.NewError(core.ErrInternal, "写入记忆文件失败。", primary)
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
	return len(normalized), nil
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
