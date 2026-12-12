package session

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sync"

	"praxis/core"
	"praxis/internal/storage/jsonl"
)

var errSessionLogClosed = errors.New("session log is closed")

// HistoryPage 表示单次反向分页读取结果，Entries 按从旧到新顺序排列。
type HistoryPage struct {
	Entries    []core.HistoryEntry
	NextCursor *int64
	HasMore    bool
}

// SessionLog 管理单个会话下已打开 Agent 的 JSONL 文件句柄与读写入口。
// agents 索引由读写锁保护，每个 agentLog 持有独立互斥锁，互不跨 Agent 阻塞。
type SessionLog struct {
	agentsDir string
	backupDir string

	mu     sync.RWMutex
	closed bool
	agents map[string]*agentLog
}

type agentLog struct {
	mu        sync.Mutex
	path      string
	file      *jsonl.File
	headerEnd int64
}

func newSessionLog(agentsDir, backupDir string) *SessionLog {
	return &SessionLog{
		agentsDir: agentsDir,
		backupDir: backupDir,
		agents:    make(map[string]*agentLog),
	}
}

// Append 单写者追加单条业务历史记录（首次写自动落 HistoryHeader 并缓存 headerEnd），返回物理偏移。
func (l *SessionLog) Append(
	ctx context.Context,
	agentID string,
	header core.HistoryHeader,
	entry core.HistoryEntry,
) (int64, error) {
	return l.appendEntry(ctx, agentID, header, entry, false)
}

// AppendAndSync 追加单条业务历史记录并强制刷盘（用于终态 run_summary），返回物理偏移。
func (l *SessionLog) AppendAndSync(
	ctx context.Context,
	agentID string,
	header core.HistoryHeader,
	entry core.HistoryEntry,
) (int64, error) {
	return l.appendEntry(ctx, agentID, header, entry, true)
}

// AppendBatchAndSync 将多条业务历史记录原子追加至已有非空 Agent 日志并立即刷盘，返回各条目物理偏移。
// 若目标 Agent 已常驻于当前 SessionLog 则复用既有句柄；否则临时打开写入后立即关闭，保持常驻句柄数不变。
// 调用方须保证 len(entries) > 0；对未常驻文件调用时，调用方须确保期间无并发读写该文件。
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

	l.mu.RLock()
	if l.closed {
		l.mu.RUnlock()
		return nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	al, opened := l.agents[agentID]
	l.mu.RUnlock()

	if opened {
		al.mu.Lock()
		defer al.mu.Unlock()
		if al.file == nil {
			return nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
		}
		if al.headerEnd == 0 {
			return nil, corruptedHistoryError(
				al.path,
				errors.New("cannot append batch to empty agent log without header"),
			)
		}
		written, err := al.file.AppendBatch(ctx, lines, true)
		if err != nil {
			return nil, err
		}
		return lineOffsets(written), nil
	}

	path := filepath.Join(l.agentsDir, agentID+".jsonl")
	file, err := jsonl.Open(ctx, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, core.NewError(
				core.ErrNotFound,
				map[string]any{core.ErrParamResource: "agent"},
				err,
			)
		}
		return nil, err
	}
	if file.Size() == 0 {
		closeErr := file.Close(context.Background())
		primary := corruptedHistoryError(
			path,
			errors.New("cannot append batch to empty agent log without header"),
		)
		if closeErr != nil {
			return nil, errors.Join(primary, closeErr)
		}
		return nil, primary
	}

	written, appendErr := file.AppendBatch(ctx, lines, true)
	closeErr := file.Close(context.Background())
	if appendErr != nil {
		if closeErr != nil {
			return nil, errors.Join(appendErr, closeErr)
		}
		return nil, appendErr
	}
	if closeErr != nil {
		return nil, closeErr
	}
	return lineOffsets(written), nil
}

func lineOffsets(lines []jsonl.Line) []int64 {
	offsets := make([]int64, len(lines))
	for i, line := range lines {
		offsets[i] = line.Offset
	}
	return offsets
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
	al, err := l.openedAgent(agentID)
	if err != nil {
		return 0, err
	}

	al.mu.Lock()
	defer al.mu.Unlock()
	if al.file == nil {
		return 0, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}

	if al.headerEnd == 0 {
		headerLine, err := encodeHeader(header)
		if err != nil {
			return 0, err
		}
		written, err := al.file.AppendBatch(ctx, [][]byte{headerLine, entryLine}, syncDisk)
		if err != nil {
			return 0, err
		}
		al.headerEnd = written[0].Offset + written[0].Length
		return written[1].Offset, nil
	}

	var line jsonl.Line
	if syncDisk {
		line, err = al.file.AppendAndSync(ctx, entryLine)
	} else {
		line, err = al.file.Append(ctx, entryLine)
	}
	if err != nil {
		return 0, err
	}
	return line.Offset, nil
}

// ReadContextHistory 从文件尾倒扫至最近 summary 并按 retainedOffsets 补齐保留项，按旧到新返回。
func (l *SessionLog) ReadContextHistory(ctx context.Context, agentID string) ([]core.HistoryEntry, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	al, err := l.openedAgent(agentID)
	if err != nil {
		return nil, err
	}

	al.mu.Lock()
	defer al.mu.Unlock()
	if al.file == nil {
		return nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	if al.headerEnd == 0 || al.file.Size() <= al.headerEnd {
		return []core.HistoryEntry{}, nil
	}

	tailRev := make([]core.HistoryEntry, 0, 32)
	var latestSummary *core.HistoryEntry
	err = al.file.ScanBackward(ctx, al.headerEnd, nil, func(line jsonl.Line) (bool, error) {
		entry, decodeErr := decodeEntry(al.path, line.Offset, line.Data)
		if decodeErr != nil {
			return false, decodeErr
		}
		tailRev = append(tailRev, entry)
		if entry.Kind == core.HistoryKindSummary {
			summaryCopy := entry
			latestSummary = &summaryCopy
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
		line, readErr := al.file.ReadAtOffset(ctx, off)
		if readErr != nil {
			return nil, readErr
		}
		entry, decodeErr := decodeEntry(al.path, line.Offset, line.Data)
		if decodeErr != nil {
			return nil, decodeErr
		}
		retained = append(retained, entry)
	}

	// 按 [summary] + retainedOffsets 原文 + summary 后续条目 组装完整上下文历史。
	combined := make([]core.HistoryEntry, 0, 1+len(retained)+len(tailRev)-1)
	combined = append(combined, tailRev[0])
	combined = append(combined, retained...)
	combined = append(combined, tailRev[1:]...)
	return combined, nil
}

// ReadBackward 校验物理游标 before 后倒序分页读取，跨页边界自动保持工具声明与回执成对；调用方须保证 limit > 0。
func (l *SessionLog) ReadBackward(
	ctx context.Context,
	agentID string,
	before *int64,
	limit int,
) (HistoryPage, error) {
	if err := contextError(ctx); err != nil {
		return HistoryPage{}, err
	}
	al, err := l.openedAgent(agentID)
	if err != nil {
		return HistoryPage{}, err
	}

	al.mu.Lock()
	defer al.mu.Unlock()
	if al.file == nil {
		return HistoryPage{}, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	size := al.file.Size()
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
		ok, err := al.file.IsLineBoundary(ctx, cursor)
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
	} else if al.headerEnd == 0 || size <= al.headerEnd {
		return HistoryPage{Entries: []core.HistoryEntry{}}, nil
	}

	entriesRev := make([]core.HistoryEntry, 0, min(limit+1, 64))
	err = al.file.ScanBackward(ctx, al.headerEnd, before, func(line jsonl.Line) (bool, error) {
		entry, decodeErr := decodeEntry(al.path, line.Offset, line.Data)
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

// CreateAgentLogFile 为新派发的子代理创建 0 字节日志文件并打开常驻句柄；已存在时返回 request.conflict。
func (l *SessionLog) CreateAgentLogFile(ctx context.Context, agentID string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	l.mu.RLock()
	if l.closed {
		l.mu.RUnlock()
		return core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	_, exists := l.agents[agentID]
	l.mu.RUnlock()
	if exists {
		return agentConflictError("already_exists", fmt.Errorf("agent %s log already open", agentID))
	}

	path := filepath.Join(l.agentsDir, agentID+".jsonl")
	if err := jsonl.Create(ctx, path); err != nil {
		if errors.Is(err, os.ErrExist) {
			return agentConflictError("already_exists", err)
		}
		return err
	}

	file, err := jsonl.Open(ctx, path)
	if err != nil {
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			return errors.Join(err, fmt.Errorf("rollback agent log %s: %w", path, removeErr))
		}
		return err
	}

	al := &agentLog{
		path: path,
		file: file,
	}
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		closeErr := file.Close(context.Background())
		removeErr := os.Remove(path)
		if errors.Is(removeErr, os.ErrNotExist) {
			removeErr = nil
		}
		primary := core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
		if cleanupErr := errors.Join(closeErr, removeErr); cleanupErr != nil {
			return errors.Join(primary, fmt.Errorf("cleanup agent log %s after close: %w", path, cleanupErr))
		}
		return primary
	}
	if _, exists := l.agents[agentID]; exists {
		l.mu.Unlock()
		primary := agentConflictError("already_exists", fmt.Errorf("agent %s log already open", agentID))
		if closeErr := file.Close(context.Background()); closeErr != nil {
			return errors.Join(primary, closeErr)
		}
		return primary
	}
	l.agents[agentID] = al
	l.mu.Unlock()
	return nil
}

// HasAgentLogFile 检查指定 Agent 的日志文件是否已打开并常驻于当前会话内存表。
func (l *SessionLog) HasAgentLogFile(agentID string) bool {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.closed {
		return false
	}
	_, ok := l.agents[agentID]
	return ok
}

// OpenAgentLogFile 按需为已存在的历史 Agent 日志打开常驻 JSONL 文件句柄（已打开时幂等返回 nil）。
func (l *SessionLog) OpenAgentLogFile(ctx context.Context, agentID string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	_, _, err := l.openAgentLog(ctx, agentID)
	return err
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

// Close 刷盘并关闭该会话下全部已打开的 Agent JSONL 文件句柄；重复调用幂等返回 nil。
func (l *SessionLog) Close(ctx context.Context) error {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return nil
	}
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
		if al.file != nil {
			if err := al.file.Close(ctx); err != nil {
				errs = append(errs, err)
			}
			al.file = nil
		}
		al.mu.Unlock()
	}
	return errors.Join(errs...)
}

func (l *SessionLog) openedAgent(agentID string) (*agentLog, error) {
	l.mu.RLock()
	defer l.mu.RUnlock()
	if l.closed {
		return nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	al, ok := l.agents[agentID]
	if !ok {
		return nil, core.NewError(
			core.ErrNotFound,
			map[string]any{core.ErrParamResource: "agent"},
			fmt.Errorf("agent %s log is not open", agentID),
		)
	}
	return al, nil
}

func (l *SessionLog) openAgentLog(
	ctx context.Context,
	agentID string,
) (*agentLog, *core.HistoryHeader, error) {
	l.mu.RLock()
	if l.closed {
		l.mu.RUnlock()
		return nil, nil, core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
	}
	// 尝试先从内存中读。
	if existing, ok := l.agents[agentID]; ok {
		l.mu.RUnlock()
		return existing, nil, nil
	}
	l.mu.RUnlock()
	// 内存中不存在时从日志文件读取。
	path := filepath.Join(l.agentsDir, agentID+".jsonl")
	al, header, err := openAgentLogFile(ctx, path, l.backupDir)
	if err != nil {
		return nil, nil, err
	}

	l.mu.Lock()
	// 如果打开过程中 session 已经关闭，释放句柄并直接返回。
	if l.closed {
		l.mu.Unlock()
		primary := core.NewError(core.ErrStorageError, nil, errSessionLogClosed)
		if closeErr := al.file.Close(context.Background()); closeErr != nil {
			return nil, nil, errors.Join(primary, closeErr)
		}
		return nil, nil, primary
	}
	if existing, ok := l.agents[agentID]; ok {
		l.mu.Unlock()
		if closeErr := al.file.Close(context.Background()); closeErr != nil {
			return nil, nil, closeErr
		}
		return existing, nil, nil
	}
	l.agents[agentID] = al
	l.mu.Unlock()
	return al, header, nil
}

// openAgentLogFile 打开已存在的 Agent JSONL 文件，先校验首行 agent_meta 合法与版本兼容，再执行尾部半行修复。
func openAgentLogFile(
	ctx context.Context,
	path string,
	backupDir string,
) (*agentLog, *core.HistoryHeader, error) {
	file, err := jsonl.Open(ctx, path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, core.NewError(
				core.ErrNotFound,
				map[string]any{core.ErrParamResource: "agent"},
				err,
			)
		}
		return nil, nil, err
	}

	firstLine, hasLine, err := file.ReadFirstLine(ctx)
	if err != nil {
		return nil, nil, errors.Join(err, file.Close(context.Background()))
	}
	if !hasLine {
		return &agentLog{
			path: path,
			file: file,
		}, nil, nil
	}
	header, err := decodeHeader(path, firstLine.Data)
	if err != nil {
		return nil, nil, errors.Join(err, file.Close(context.Background()))
	}
	headerEnd := firstLine.Offset + firstLine.Length
	if !firstLine.HasTrailingNewline() {
		if err := file.AppendNewlineAndSync(ctx); err != nil {
			return nil, nil, errors.Join(err, file.Close(context.Background()))
		}
		headerEnd++
	} else if file.Size() > headerEnd {
		if err := file.RecoverTail(ctx, backupDir); err != nil {
			return nil, nil, errors.Join(err, file.Close(context.Background()))
		}
	}
	return &agentLog{
		path:      path,
		file:      file,
		headerEnd: headerEnd,
	}, &header, nil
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
		cursor := entriesRev[0].Offset
		nextCursor = &cursor
		hasMore = true
	}
	return HistoryPage{
		Entries:    entriesRev,
		NextCursor: nextCursor,
		HasMore:    hasMore,
	}
}
