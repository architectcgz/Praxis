// Package history 管理会话下各 Agent 的 JSONL 历史延迟创建、只读分页、上下文组装、探针与物理尾部恢复。
package history

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	sessionsDirName = "sessions"
	agentsDirName   = "agents"
)

var errSessionLogClosed = errors.New("session log is closed")

// Store 定位会话历史根目录与崩溃半行备份目录，不持有 SQLite 连接，构造时不创建任何目录或文件。
type Store struct {
	sessionsDir string
	backupDir   string
}

// New 构造指向用户数据根 root 的历史存储对象（历史位于 sessions/，半行备份位于 root）。
func New(root string) *Store {
	cleanRoot := filepath.Clean(root)
	return &Store{
		sessionsDir: filepath.Join(cleanRoot, sessionsDirName),
		backupDir:   cleanRoot,
	}
}

// MainLogPath 计算指定会话主代理 JSONL 日志文件的绝对路径，查询不创建目录或文件。
func (s *Store) MainLogPath(sessionID string) string {
	return filepath.Join(s.agentsDir(sessionID), platform.PrimaryAgentID(sessionID)+".jsonl")
}

// IsEmptySession 谨慎确认会话是否存在任何历史事实：仅在明确无历史事实时返回 true；
// 遇权限错误、符号链接、异常项、损坏或版本不兼容文件等无法确认的情况均返回错误，避免误删数据。
func (s *Store) IsEmptySession(ctx context.Context, sessionID string) (bool, error) {
	if err := contextError(ctx); err != nil {
		return false, err
	}

	agentsDir, exists, err := s.inspectAgentsDir(sessionID)
	if err != nil {
		return false, err
	}
	if !exists {
		return true, nil
	}

	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return true, nil
		}
		return false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("read session agents directory %s: %w", agentsDir, err),
		)
	}

	mainFileName := platform.PrimaryAgentID(sessionID) + ".jsonl"
	for _, entry := range entries {
		if err := contextError(ctx); err != nil {
			return false, err
		}
		name := entry.Name()
		path := filepath.Join(agentsDir, name)
		if platform.IsLinkMode(entry.Type()) || entry.IsDir() || !strings.HasSuffix(name, ".jsonl") {
			return false, core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("unexpected entry %s in session agents directory", path),
			)
		}

		expectedRole := core.AgentRoleSubagent
		if name == mainFileName {
			expectedRole = core.AgentRolePrimary
		}
		hasFacts, err := fileHasHistoryFacts(ctx, path, expectedRole)
		if err != nil {
			return false, err
		}
		if hasFacts {
			return false, nil
		}
	}
	return true, nil
}

// fileHasHistoryFacts 单次只读打开单个日志文件，基于同一次 Stat 长度判断是否含有效头之后的业务记录；
// 空文件或仅含完整有效头返回 false，不可读、半行、损坏或版本不兼容返回错误。
func fileHasHistoryFacts(ctx context.Context, path string, expectedRole core.AgentRole) (bool, error) {
	file, size, err := openRegularFile(ctx, path, os.O_RDONLY)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	if size == 0 {
		return false, attachCloseError(nil, file.Close(), path)
	}

	first, hasLine, readErr := readFirstLineFile(ctx, file, path, size)
	closeErr := file.Close()
	if readErr != nil {
		return false, attachCloseError(readErr, closeErr, path)
	}
	if closeErr != nil {
		return false, attachCloseError(nil, closeErr, path)
	}
	if !hasLine {
		return false, nil
	}
	if !first.hasTrailingNewline() {
		return false, corruptedHistoryError(path, errIncompleteTail)
	}
	if _, err := decodeHeader(path, first.data, expectedRole); err != nil {
		return false, err
	}
	return first.length < size, nil
}

// Delete 删除应用数据目录内指定会话的历史目录；目录缺失即成功，拒绝符号链接越界。
func (s *Store) Delete(ctx context.Context, sessionID string) error {
	if err := contextError(ctx); err != nil {
		return err
	}

	if _, err := platform.LstatDir(s.sessionsDir); err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return nil
		}
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect sessions root %s for delete: %w", s.sessionsDir, err),
		)
	}

	dir := s.sessionDir(sessionID)
	if _, err := platform.LstatDir(dir); err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return nil
		}
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect session directory %s for delete: %w", dir, err),
		)
	}

	if err := os.RemoveAll(dir); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("remove session directory %s: %w", dir, err),
		)
	}
	if err := platform.SyncDir(s.sessionsDir); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync sessions root %s after delete: %w", s.sessionsDir, err),
		)
	}
	return nil
}

func (s *Store) sessionDir(sessionID string) string {
	return filepath.Join(s.sessionsDir, sessionID)
}

func (s *Store) agentsDir(sessionID string) string {
	return filepath.Join(s.sessionsDir, sessionID, agentsDirName)
}

// inspectAgentsDir 逐级校验 sessions/<sessionID>/agents 目录存在性且不含符号链接；
// 任意一级缺失返回 exists=false, err=nil，非缺失异常一律返回 storage 错误。
func (s *Store) inspectAgentsDir(sessionID string) (string, bool, error) {
	agentsDir := s.agentsDir(sessionID)
	for _, dir := range []string{s.sessionsDir, s.sessionDir(sessionID), agentsDir} {
		if _, err := platform.LstatDir(dir); err != nil {
			if errors.Is(err, platform.ErrPathNotFound) {
				return agentsDir, false, nil
			}
			return "", false, core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("inspect history directory %s: %w", dir, err),
			)
		}
	}
	return agentsDir, true, nil
}

// HistoryPage 表示单次反向分页读取结果，Entries 按从旧到新顺序排列。
type HistoryPage struct {
	Entries    []core.HistoryEntry
	NextCursor *int64
	HasMore    bool
}

// SessionLog 持有单个已打开会话的 Agent 日志索引；短锁仅维护索引，每个 agentLog 独立串行读写与关闭。
type SessionLog struct {
	sessionsDir string
	sessionDir  string
	agentsDir   string
	backupDir   string
	mainAgentID string

	mu     sync.Mutex
	closed bool
	agents map[string]*agentLog

	closeOnce sync.Once
	closeErr  error
}

type agentLog struct {
	mu        sync.Mutex
	path      string
	file      *logFile
	headerEnd int64
	evicted   bool
	closed    bool
}

func newSessionLog(sessionsDir, sessionDir, agentsDir, backupDir, mainAgentID string) *SessionLog {
	return &SessionLog{
		sessionsDir: sessionsDir,
		sessionDir:  sessionDir,
		agentsDir:   agentsDir,
		backupDir:   backupDir,
		mainAgentID: mainAgentID,
		agents:      make(map[string]*agentLog),
	}
}

// Append 追加单条业务历史记录（首次写入时创建目录、文件与首行头），返回业务行物理偏移。
func (l *SessionLog) Append(
	ctx context.Context,
	agentID string,
	header core.HistoryHeader,
	entry core.HistoryEntry,
) (int64, error) {
	return l.appendEntry(ctx, agentID, header, entry, false)
}

// AppendAndSync 追加单条业务历史记录并强制刷盘（用于用户输入与终态 run_summary），返回物理偏移。
func (l *SessionLog) AppendAndSync(
	ctx context.Context,
	agentID string,
	header core.HistoryHeader,
	entry core.HistoryEntry,
) (int64, error) {
	return l.appendEntry(ctx, agentID, header, entry, true)
}

// AppendBatchAndSync 将多条恢复补写记录原子追加至已有非空日志并立即刷盘；
// 若目标 Agent 已常驻则复用既有句柄，否则临时打开写完即关闭，保持常驻句柄数不变。
func (l *SessionLog) AppendBatchAndSync(
	ctx context.Context,
	agentID string,
	entries []core.HistoryEntry,
) ([]int64, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	lines := make([][]byte, len(entries))
	for i, entry := range entries {
		line, err := encodeEntry(entry)
		if err != nil {
			return nil, err
		}
		lines[i] = line
	}

	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	al, opened := l.agents[agentID]
	l.mu.Unlock()

	if opened {
		al.mu.Lock()
		if al.closed {
			al.mu.Unlock()
			return nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
		}
		if !al.evicted {
			defer al.mu.Unlock()
			if al.file == nil || al.headerEnd == 0 {
				return nil, corruptedHistoryError(
					al.path,
					errors.New("cannot append batch to empty agent log without header"),
				)
			}
			written, err := al.file.appendBatch(ctx, lines, true)
			if err != nil {
				return nil, err
			}
			return lineOffsets(written), nil
		}
		al.mu.Unlock()
	}

	path := filepath.Join(l.agentsDir, agentID+".jsonl")
	file, err := openLogFile(ctx, path, os.O_RDWR)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, agentNotFoundError(err)
		}
		return nil, err
	}
	if file.size == 0 {
		primary := corruptedHistoryError(
			path,
			errors.New("cannot append batch to empty agent log without header"),
		)
		return nil, attachSecondaryError(primary, "close", file.closeNoSync())
	}

	written, appendErr := file.appendBatch(ctx, lines, true)
	closeErr := file.closeNoSync()
	if appendErr != nil {
		return nil, attachSecondaryError(appendErr, "close", closeErr)
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return lineOffsets(written), nil
}

// ReadContextHistory 从文件尾倒扫至最近 summary 并按 retainedOffsets 补齐保留项，按旧到新返回。
// 已知空成员直接返回空切片且不创建文件；未知成员返回 generic.not_found。
func (l *SessionLog) ReadContextHistory(ctx context.Context, agentID string) ([]core.HistoryEntry, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	al, err := l.acquireExistingAgent(agentID)
	if err != nil {
		return nil, err
	}
	defer al.mu.Unlock()

	if al.file == nil || al.headerEnd == 0 || al.file.size <= al.headerEnd {
		return []core.HistoryEntry{}, nil
	}

	tailRev := make([]core.HistoryEntry, 0, 32)
	var latestSummary *core.HistoryEntry
	err = al.file.scanBackward(ctx, al.headerEnd, nil, func(line logLine) (bool, error) {
		entry, decodeErr := decodeEntry(al.path, line.offset, line.data)
		if decodeErr != nil {
			return false, decodeErr
		}
		tailRev = append(tailRev, entry)
		if entry.Kind == core.HistoryKindSummary {
			latestSummary = new(entry)
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return nil, err
	}

	slices.Reverse(tailRev)
	if latestSummary == nil || len(latestSummary.Summary.RetainedOffsets) == 0 {
		return tailRev, nil
	}

	retained := make([]core.HistoryEntry, 0, len(latestSummary.Summary.RetainedOffsets))
	for _, off := range latestSummary.Summary.RetainedOffsets {
		if off < al.headerEnd || off >= latestSummary.Offset {
			return nil, corruptedHistoryError(
				al.path,
				fmt.Errorf(
					"summary retained offset %d out of range [%d, %d)",
					off,
					al.headerEnd,
					latestSummary.Offset,
				),
			)
		}
		line, readErr := al.file.readAtOffset(ctx, off)
		if readErr != nil {
			return nil, readErr
		}
		entry, decodeErr := decodeEntry(al.path, line.offset, line.data)
		if decodeErr != nil {
			return nil, decodeErr
		}
		retained = append(retained, entry)
	}

	// 按 [summary] + retainedOffsets 原文 + summary 后续条目 组装完整上下文历史。
	combined := make([]core.HistoryEntry, 0, len(retained)+len(tailRev))
	combined = append(combined, tailRev[0])
	combined = append(combined, retained...)
	combined = append(combined, tailRev[1:]...)
	return combined, nil
}

// ReadBackward 校验物理游标 before 后倒序分页读取，跨页边界自动保持工具声明与回执成对。
// 已知空成员返回空页且不创建文件；未知成员返回 generic.not_found。
func (l *SessionLog) ReadBackward(
	ctx context.Context,
	agentID string,
	before *int64,
	limit int,
) (HistoryPage, error) {
	if err := contextError(ctx); err != nil {
		return HistoryPage{}, err
	}
	al, err := l.acquireExistingAgent(agentID)
	if err != nil {
		return HistoryPage{}, err
	}
	defer al.mu.Unlock()

	var size int64
	if al.file != nil {
		size = al.file.size
	}
	if before != nil {
		cursor := *before
		if cursor < al.headerEnd || cursor > size {
			return HistoryPage{}, core.NewError(
				core.ErrInvalidValue,
				map[string]any{
					core.ErrParamField:  "before",
					core.ErrParamReason: "out_of_range",
				},
				fmt.Errorf("history cursor %d out of range [%d, %d]", cursor, al.headerEnd, size),
			)
		}
		if al.file == nil {
			return HistoryPage{Entries: []core.HistoryEntry{}}, nil
		}
		ok, err := al.file.isLineBoundary(ctx, cursor)
		if err != nil {
			return HistoryPage{}, err
		}
		if !ok {
			return HistoryPage{}, core.NewError(
				core.ErrInvalidValue,
				map[string]any{
					core.ErrParamField:  "before",
					core.ErrParamReason: "not_boundary",
				},
				fmt.Errorf("history cursor %d is not a line boundary", cursor),
			)
		}
		if cursor == al.headerEnd {
			return HistoryPage{Entries: []core.HistoryEntry{}}, nil
		}
	} else if al.file == nil || al.headerEnd == 0 || size <= al.headerEnd {
		return HistoryPage{Entries: []core.HistoryEntry{}}, nil
	}

	entriesRev := make([]core.HistoryEntry, 0, min(limit+1, 64))
	err = al.file.scanBackward(ctx, al.headerEnd, before, func(line logLine) (bool, error) {
		entry, decodeErr := decodeEntry(al.path, line.offset, line.data)
		if decodeErr != nil {
			return false, decodeErr
		}
		entriesRev = append(entriesRev, entry)
		return needMoreForPage(entriesRev, limit, al.headerEnd), nil
	})
	if err != nil {
		return HistoryPage{}, err
	}
	return buildPageFromRev(entriesRev, al.headerEnd), nil
}

// OpenAgentLogFile 懒打开已发现的历史成员日志（已打开或已知空主代理幂等返回 nil），读操作绝不创建文件。
// 同一 Agent 并发懒开由槽位锁串行化，关闭后不泄露句柄也不注册。
func (l *SessionLog) OpenAgentLogFile(ctx context.Context, agentID string) error {
	if err := contextError(ctx); err != nil {
		return err
	}

	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
		}
		if existing, ok := l.agents[agentID]; ok {
			l.mu.Unlock()
			existing.mu.Lock()
			closed, evicted := existing.closed, existing.evicted
			existing.mu.Unlock()
			if closed {
				return core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
			}
			if evicted {
				continue
			}
			return nil
		}

		// 在锁内先独占新槽位并登记进索引，避免同 Agent 并发重复打开或重复恢复尾部。
		al := &agentLog{path: filepath.Join(l.agentsDir, agentID+".jsonl")}
		al.mu.Lock()
		l.agents[agentID] = al
		l.mu.Unlock()

		expectedRole := core.AgentRoleSubagent
		if agentID == l.mainAgentID {
			expectedRole = core.AgentRolePrimary
		}
		file, headerEnd, _, err := openExistingAgentLog(ctx, al.path, l.backupDir, expectedRole)
		if err != nil {
			al.evicted = true
			al.mu.Unlock()
			l.evictAgent(agentID, al)
			if errors.Is(err, os.ErrNotExist) {
				return agentNotFoundError(err)
			}
			return err
		}

		al.file = file
		al.headerEnd = headerEnd
		al.mu.Unlock()
		return nil
	}
}

// Close 刷盘并关闭全部已登记句柄；重复或并发调用均等待首次关闭完成并幂等返回同一结果。
func (l *SessionLog) Close(ctx context.Context) error {
	l.closeOnce.Do(func() {
		l.closeErr = l.closeAll(ctx)
	})
	return l.closeErr
}

func (l *SessionLog) closeAll(ctx context.Context) error {
	l.mu.Lock()
	l.closed = true
	agents := make([]*agentLog, 0, len(l.agents))
	for _, al := range l.agents {
		agents = append(agents, al)
	}
	clear(l.agents)
	l.mu.Unlock()

	var errs []error
	for _, al := range agents {
		al.mu.Lock()
		al.closed = true
		if al.file != nil {
			if err := al.file.close(ctx); err != nil {
				errs = append(errs, err)
			}
			al.file = nil
		}
		al.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (l *SessionLog) appendEntry(
	ctx context.Context,
	agentID string,
	header core.HistoryHeader,
	entry core.HistoryEntry,
	syncDisk bool,
) (int64, error) {
	if err := contextError(ctx); err != nil {
		return 0, err
	}
	entryLine, err := encodeEntry(entry)
	if err != nil {
		return 0, err
	}

	al, createdSlot, err := l.acquireAgentForAppend(agentID)
	if err != nil {
		return 0, err
	}
	committedSlot := !createdSlot
	defer func() {
		if !committedSlot {
			al.evicted = true
			al.mu.Unlock()
			l.evictAgent(agentID, al)
			return
		}
		al.mu.Unlock()
	}()

	if al.file == nil {
		headerLine, err := encodeHeader(header)
		if err != nil {
			return 0, err
		}
		file, err := createAndOpenLogFile(ctx, l.sessionsDir, l.sessionDir, l.agentsDir, al.path, syncDisk)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				return 0, agentConflictError("already_exists", err)
			}
			return 0, err
		}
		written, err := file.appendBatch(ctx, [][]byte{headerLine, entryLine}, syncDisk)
		if err != nil {
			return 0, attachSecondaryError(err, "cleanup", cleanupNewLogFile(file))
		}
		al.file = file
		al.headerEnd = written[0].offset + written[0].length
		committedSlot = true
		return written[1].offset, nil
	}

	if al.headerEnd == 0 {
		headerLine, err := encodeHeader(header)
		if err != nil {
			return 0, err
		}
		written, err := al.file.appendBatch(ctx, [][]byte{headerLine, entryLine}, syncDisk)
		if err != nil {
			return 0, err
		}
		al.headerEnd = written[0].offset + written[0].length
		return written[1].offset, nil
	}

	line, err := al.file.appendSingle(ctx, entryLine, syncDisk)
	if err != nil {
		return 0, err
	}
	return line.offset, nil
}

func (l *SessionLog) acquireAgentForAppend(agentID string) (*agentLog, bool, error) {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return nil, false, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
		}
		if existing, ok := l.agents[agentID]; ok {
			l.mu.Unlock()
			existing.mu.Lock()
			if existing.closed {
				existing.mu.Unlock()
				return nil, false, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
			}
			if existing.evicted {
				existing.mu.Unlock()
				continue
			}
			return existing, false, nil
		}

		al := &agentLog{path: filepath.Join(l.agentsDir, agentID+".jsonl")}
		al.mu.Lock()
		l.agents[agentID] = al
		l.mu.Unlock()
		return al, true, nil
	}
}

func (l *SessionLog) acquireExistingAgent(agentID string) (*agentLog, error) {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	al, ok := l.agents[agentID]
	l.mu.Unlock()
	if !ok {
		return nil, agentNotFoundError(fmt.Errorf("agent %s log is not open", agentID))
	}

	al.mu.Lock()
	if al.closed {
		al.mu.Unlock()
		return nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	if al.evicted {
		al.mu.Unlock()
		return nil, agentNotFoundError(fmt.Errorf("agent %s log is not open", agentID))
	}
	return al, nil
}

func (l *SessionLog) evictAgent(agentID string, target *agentLog) {
	l.mu.Lock()
	if l.agents[agentID] == target {
		delete(l.agents, agentID)
	}
	l.mu.Unlock()
}

// openExistingAgentLog 打开已存在日志文件；有完整首行时先核验头、版本与角色位置再修复尾部半行，
// 整文件仅含未换行残片时按契约备份截断至 0 字节。
func openExistingAgentLog(
	ctx context.Context,
	path string,
	backupDir string,
	expectedRole core.AgentRole,
) (*logFile, int64, *core.HistoryHeader, error) {
	file, err := openLogFile(ctx, path, os.O_RDWR)
	if err != nil {
		return nil, 0, nil, err
	}

	firstLine, hasLine, err := file.readFirstLine(ctx)
	if err != nil {
		return nil, 0, nil, attachSecondaryError(err, "close", file.closeNoSync())
	}
	if !hasLine {
		return file, 0, nil, nil
	}
	if !firstLine.hasTrailingNewline() {
		if err := file.recoverTail(ctx, backupDir); err != nil {
			return nil, 0, nil, attachSecondaryError(err, "close", file.closeNoSync())
		}
		return file, 0, nil, nil
	}

	header, err := decodeHeader(path, firstLine.data, expectedRole)
	if err != nil {
		return nil, 0, nil, attachSecondaryError(err, "close", file.closeNoSync())
	}
	headerEnd := firstLine.offset + firstLine.length
	if file.size > headerEnd {
		if err := file.recoverTail(ctx, backupDir); err != nil {
			return nil, 0, nil, attachSecondaryError(err, "close", file.closeNoSync())
		}
	}
	return file, headerEnd, &header, nil
}

func lineOffsets(lines []logLine) []int64 {
	offsets := make([]int64, len(lines))
	for i, line := range lines {
		offsets[i] = line.offset
	}
	return offsets
}

// needMoreForPage 判断倒序收集中的页是否还需要继续向左读（含跨页工具回执自动带出前一条声明）。
func needMoreForPage(entriesRev []core.HistoryEntry, limit int, headerEnd int64) bool {
	if len(entriesRev) < limit {
		return true
	}
	if len(entriesRev) == limit {
		earliest := entriesRev[len(entriesRev)-1]
		return isToolMessage(earliest) && earliest.Offset > headerEnd
	}
	return false
}

func isToolMessage(entry core.HistoryEntry) bool {
	return entry.Kind == core.HistoryKindMessage && entry.Message.Role == core.MessageRoleTool
}

func buildPageFromRev(entriesRev []core.HistoryEntry, headerEnd int64) HistoryPage {
	slices.Reverse(entriesRev)
	var nextCursor *int64
	hasMore := false
	if len(entriesRev) > 0 && entriesRev[0].Offset > headerEnd {
		nextCursor = new(entriesRev[0].Offset)
		hasMore = true
	}
	return HistoryPage{
		Entries:    entriesRev,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}
}

func attachSecondaryError(primary error, action string, secondary error) error {
	if secondary == nil {
		return primary
	}
	if primary != nil {
		return fmt.Errorf("%w (%s failed: %v)", primary, action, secondary)
	}
	return secondary
}

func agentNotFoundError(cause error) *core.Error {
	return core.NewError(
		core.ErrNotFound,
		map[string]any{core.ErrParamResource: "agent"},
		cause,
	)
}

func agentConflictError(reason string, cause error) *core.Error {
	return core.NewError(
		core.ErrConflict,
		map[string]any{
			core.ErrParamResource: "agent",
			core.ErrParamReason:   reason,
		},
		cause,
	)
}
