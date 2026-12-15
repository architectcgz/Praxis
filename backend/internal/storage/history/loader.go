package history

import (
	"cmp"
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
	// DefaultFirstPageLimit 是会话冷加载时主代理首屏分页的默认条数。
	DefaultFirstPageLimit = 50
	// maxOpenConcurrency 限制冷开会话跨 Agent 文件并发扫描的最大协程数。
	maxOpenConcurrency = 8
)

// UnfinishedRun 表示崩溃前尚未以结算边界闭合的散落历史片段与前置累计值。
// Entries 按从旧到新顺序排列，由业务层计算补齐条目后调用 SessionLog.AppendBatchAndSync 落盘闭合。
type UnfinishedRun struct {
	PrevTotal core.AgentTotals
	Entries   []core.HistoryEntry
}

// AgentProbe 表示历史子代理只读扫描的结果摘要，不占用常驻文件句柄。
// 若该子代理末行并非结算边界，则 Unfinished 非空，由业务层完成统计与补写闭合。
type AgentProbe struct {
	AgentID     string
	Header      core.HistoryHeader
	HasHistory  bool
	LastOutcome core.RunOutcome
	Totals      core.AgentTotals
	Unfinished  *UnfinishedRun
}

// LoadedSession 封装冷加载会话得到的日志持有者、主代理首屏快照与全部历史子代理扫描摘要。
// 若主代理末行并非结算边界，则 MainUnfinished 非空，由业务层完成统计与补写闭合。
type LoadedSession struct {
	Log             *SessionLog
	MainHeader      *core.HistoryHeader
	MainLastOutcome core.RunOutcome
	MainTotals      core.AgentTotals
	MainFirstPage   core.HistoryPage
	MainUnfinished  *UnfinishedRun
	Subagents       []AgentProbe
}

type subagentTarget struct {
	agentID string
	path    string
}

type primaryLoadResult struct {
	file        *logFile
	headerEnd   int64
	header      *core.HistoryHeader
	lastOutcome core.RunOutcome
	totals      core.AgentTotals
	firstPage   core.HistoryPage
	unfinished  *UnfinishedRun
	err         error
}

type subagentLoadResult struct {
	probe AgentProbe
	found bool
	err   error
}

// OpenSession 冷加载指定会话历史：空会话或目录缺失不创建目录与文件，主文件缺失不漏扫子代理；
// 存在历史子代理时以有界并发并行装载主代理与全部历史子代理，单文件按需复用首屏并以行首前缀过滤顺扫统计；
// 对未闭合 Run 仅扫出片段与前置累计，业务补写与统计计算留交上层 Session。
func (s *Store) OpenSession(
	ctx context.Context,
	sessionID string,
	mainAgentID string,
) (*LoadedSession, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	agentsDir, exists, err := s.inspectAgentsDir(sessionID)
	if err != nil {
		return nil, err
	}
	mainPath := filepath.Join(agentsDir, mainAgentID+".jsonl")
	sessionLog := newSessionLog(s.sessionsDir, s.sessionDir(sessionID), agentsDir, s.backupDir, mainAgentID)

	if !exists {
		// 会话尚无任何历史目录：登记主代理为已知空成员，不创建目录或文件。
		sessionLog.agents[mainAgentID] = &agentLog{path: mainPath}
		return &LoadedSession{
			Log:           sessionLog,
			MainFirstPage: core.HistoryPage{Entries: []core.HistoryEntry{}},
			Subagents:     []AgentProbe{},
		}, nil
	}

	targets, err := discoverSubagentTargets(ctx, agentsDir, mainAgentID)
	if err != nil {
		return nil, err
	}

	var mainRes primaryLoadResult
	var subResults []subagentLoadResult
	if len(targets) == 0 {
		mainRes = loadPrimaryAgent(ctx, mainPath, s.backupDir)
	} else {
		mainRes, subResults = loadAgentsParallel(ctx, mainPath, targets, s.backupDir)
	}

	if openErr := selectOpenError(ctx, mainRes.err, subResults); openErr != nil {
		if mainRes.file != nil {
			openErr = attachSecondaryError(openErr, "close main history file", mainRes.file.closeNoSync())
		}
		return nil, openErr
	}

	sessionLog.agents[mainAgentID] = &agentLog{
		path:      mainPath,
		file:      mainRes.file,
		headerEnd: mainRes.headerEnd,
	}

	subagents := make([]AgentProbe, 0, len(subResults))
	for _, item := range subResults {
		if item.found {
			subagents = append(subagents, item.probe)
		}
	}
	slices.SortFunc(subagents, func(a, b AgentProbe) int {
		return cmp.Or(a.Header.At.Compare(b.Header.At), cmp.Compare(a.AgentID, b.AgentID))
	})

	return &LoadedSession{
		Log:             sessionLog,
		MainHeader:      mainRes.header,
		MainLastOutcome: mainRes.lastOutcome,
		MainTotals:      mainRes.totals,
		MainFirstPage:   mainRes.firstPage,
		MainUnfinished:  mainRes.unfinished,
		Subagents:       subagents,
	}, nil
}

func discoverSubagentTargets(
	ctx context.Context,
	agentsDir string,
	mainAgentID string,
) ([]subagentTarget, error) {
	dirEntries, err := os.ReadDir(agentsDir)
	if err != nil {
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("scan session agents directory %s: %w", agentsDir, err),
		)
	}

	targets := make([]subagentTarget, 0)
	for _, entry := range dirEntries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := entry.Name()
		agentID, ok := strings.CutSuffix(name, ".jsonl")
		if !ok || entry.IsDir() || agentID == mainAgentID {
			continue
		}
		path := filepath.Join(agentsDir, name)
		if platform.IsLinkMode(entry.Type()) {
			return nil, corruptedHistoryError(
				path,
				fmt.Errorf("subagent log %s must not be a symlink", path),
			)
		}
		if !platform.ValidResourceID(agentID) {
			return nil, corruptedHistoryError(
				path,
				fmt.Errorf("invalid subagent log filename %q", name),
			)
		}
		targets = append(targets, subagentTarget{
			agentID: agentID,
			path:    path,
		})
	}
	return targets, nil
}

// loadAgentsParallel 以有界并发并行执行主代理加载与全部历史子代理只读扫描。
// 每个任务仅写入自身独立结果槽位，零共享可变状态；任一任务出错即取消同组其余协程并等待全部退出。
func loadAgentsParallel(
	ctx context.Context,
	mainPath string,
	targets []subagentTarget,
	backupDir string,
) (primaryLoadResult, []subagentLoadResult) {
	groupCtx, cancelGroup := context.WithCancel(ctx)
	defer cancelGroup()

	subResults := make([]subagentLoadResult, len(targets))
	var mainRes primaryLoadResult

	sem := make(chan struct{}, min(maxOpenConcurrency, 1+len(targets)))
	acquire := func() bool {
		select {
		case <-groupCtx.Done():
			return false
		default:
		}
		select {
		case sem <- struct{}{}:
			return true
		case <-groupCtx.Done():
			return false
		}
	}

	var wg sync.WaitGroup
	if acquire() {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			mainRes = loadPrimaryAgent(groupCtx, mainPath, backupDir)
			if mainRes.err != nil {
				cancelGroup()
			}
		}()
	}

	for i, target := range targets {
		if !acquire() {
			break
		}
		wg.Add(1)
		go func(idx int, item subagentTarget) {
			defer wg.Done()
			defer func() { <-sem }()
			probe, found, err := probeSubagent(groupCtx, item.path, item.agentID, backupDir)
			subResults[idx] = subagentLoadResult{
				probe: probe,
				found: found,
				err:   err,
			}
			if err != nil {
				cancelGroup()
			}
		}(i, target)
	}

	wg.Wait()
	return mainRes, subResults
}

// selectOpenError 按确定顺序挑选首个真实错误：外层未取消时跳过同组取消导致的级联 context.Canceled，
// 确保真实损坏或 I/O 错误不会被并发兄弟协程的取消错误遮盖。
func selectOpenError(ctx context.Context, mainErr error, subResults []subagentLoadResult) error {
	outerCanceled := ctx.Err() != nil
	var fallback error
	consider := func(err error) error {
		if err == nil {
			return nil
		}
		if fallback == nil {
			fallback = err
		}
		if !outerCanceled && errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}

	if err := consider(mainErr); err != nil {
		return err
	}
	for _, item := range subResults {
		if err := consider(item.err); err != nil {
			return err
		}
	}
	if fallback != nil && outerCanceled {
		return ctx.Err()
	}
	return fallback
}

func loadPrimaryAgent(ctx context.Context, path, backupDir string) primaryLoadResult {
	file, headerEnd, header, exists, err := openExistingAgentLog(ctx, path, backupDir, core.AgentRolePrimary)
	if err != nil {
		return primaryLoadResult{err: err}
	}
	if !exists {
		return primaryLoadResult{
			firstPage: core.HistoryPage{Entries: []core.HistoryEntry{}},
		}
	}

	page, err := readBackwardFilePage(ctx, file, headerEnd, nil, DefaultFirstPageLimit)
	if err != nil {
		return primaryLoadResult{
			err: attachSecondaryError(err, "close main history file", file.closeNoSync()),
		}
	}
	if len(page.Entries) == 0 {
		return primaryLoadResult{
			file:      file,
			headerEnd: headerEnd,
			header:    header,
			firstPage: page,
		}
	}

	last := page.Entries[len(page.Entries)-1]
	if isSettledBoundary(last) {
		var totals core.AgentTotals
		var lastOutcome core.RunOutcome
		if page.HasMore {
			prefixTotals, prefixOutcome, scanErr := scanTotalsForward(ctx, file, headerEnd, *page.NextCursor)
			if scanErr != nil {
				return primaryLoadResult{
					err: attachSecondaryError(scanErr, "close main history file", file.closeNoSync()),
				}
			}
			totals = prefixTotals
			lastOutcome = prefixOutcome
		}
		for _, entry := range page.Entries {
			accumulateSettledEntry(&totals, &lastOutcome, entry)
		}
		return primaryLoadResult{
			file:        file,
			headerEnd:   headerEnd,
			header:      header,
			lastOutcome: lastOutcome,
			totals:      totals,
			firstPage:   page,
		}
	}

	unfinished, err := collectPrimaryUnfinished(ctx, file, headerEnd, page)
	if err != nil {
		return primaryLoadResult{
			err: attachSecondaryError(err, "close main history file", file.closeNoSync()),
		}
	}
	return primaryLoadResult{
		file:       file,
		headerEnd:  headerEnd,
		header:     header,
		firstPage:  page,
		unfinished: unfinished,
	}
}

func collectPrimaryUnfinished(
	ctx context.Context,
	file *logFile,
	headerEnd int64,
	page core.HistoryPage,
) (*UnfinishedRun, error) {
	unfinishedRev := make([]core.HistoryEntry, 0, len(page.Entries))
	hitBoundary := false
	for i := len(page.Entries) - 1; i >= 0; i-- {
		entry := page.Entries[i]
		if isSettledBoundary(entry) {
			hitBoundary = true
			break
		}
		unfinishedRev = append(unfinishedRev, entry)
	}
	if !hitBoundary && page.HasMore {
		moreRev, err := scanUntilSettledBoundary(ctx, file, headerEnd, page.NextCursor)
		if err != nil {
			return nil, err
		}
		unfinishedRev = append(unfinishedRev, moreRev...)
	}
	slices.Reverse(unfinishedRev)

	unfinishedStart := unfinishedRev[0].Offset
	var prevTotal core.AgentTotals
	var unusedOutcome core.RunOutcome
	if unfinishedStart > headerEnd {
		if page.HasMore {
			prefixEnd := min(unfinishedStart, *page.NextCursor)
			prefixTotals, _, err := scanTotalsForward(ctx, file, headerEnd, prefixEnd)
			if err != nil {
				return nil, err
			}
			prevTotal = prefixTotals
		}
		for _, entry := range page.Entries {
			if entry.Offset >= unfinishedStart {
				break
			}
			accumulateSettledEntry(&prevTotal, &unusedOutcome, entry)
		}
	}

	return &UnfinishedRun{
		PrevTotal: prevTotal,
		Entries:   unfinishedRev,
	}, nil
}

// probeSubagent 单次只读打开子代理日志：核验首行头与版本、按需修复尾部半行，
// 探测末行并顺扫前置已结算增量累加 Totals；末行非结算边界时复用同一只读句柄倒扫未闭合片段。
func probeSubagent(
	ctx context.Context,
	path string,
	agentID string,
	backupDir string,
) (probe AgentProbe, found bool, retErr error) {
	file, exists, err := openLogFileIfExists(ctx, path, os.O_RDONLY)
	if err != nil {
		return AgentProbe{}, false, err
	}
	if !exists {
		return AgentProbe{}, false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("open history file %s: %w", path, os.ErrNotExist),
		)
	}
	defer func() {
		if file != nil {
			if closeErr := file.closeNoSync(); closeErr != nil {
				retErr = attachSecondaryError(retErr, "close", closeErr)
				probe = AgentProbe{}
				found = false
			}
		}
	}()

	firstLine, hasFirst, err := file.readFirstLine(ctx)
	if err != nil || !hasFirst {
		return AgentProbe{}, false, err
	}
	if !firstLine.hasTrailingNewline() {
		// 整文件仅含未换行首行残片：先关闭只读句柄，再按契约备份并截断为空。
		closeErr := file.closeNoSync()
		file = nil
		if closeErr != nil {
			return AgentProbe{}, false, closeErr
		}
		if recErr := recoverTailPath(ctx, path, backupDir); recErr != nil {
			return AgentProbe{}, false, recErr
		}
		return AgentProbe{}, false, nil
	}

	header, err := decodeHeader(path, firstLine.data, core.AgentRoleSubagent)
	if err != nil {
		return AgentProbe{}, false, err
	}
	headerEnd := firstLine.offset + firstLine.length

	tail, err := file.probeLastLine(ctx, headerEnd)
	if err != nil {
		return AgentProbe{}, false, err
	}
	if tail.incomplete {
		closeErr := file.closeNoSync()
		file = nil
		if closeErr != nil {
			return AgentProbe{}, false, closeErr
		}
		if recErr := recoverTailPath(ctx, path, backupDir); recErr != nil {
			return AgentProbe{}, false, recErr
		}
		file, exists, err = openLogFileIfExists(ctx, path, os.O_RDONLY)
		if err != nil {
			return AgentProbe{}, false, err
		}
		if !exists {
			return AgentProbe{}, false, core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("reopen history file %s after tail recovery: %w", path, os.ErrNotExist),
			)
		}
		if file.size < headerEnd {
			return AgentProbe{}, false, corruptedHistoryError(
				path,
				errors.New("history file shrank below header after tail recovery"),
			)
		}
		tail, err = file.probeLastLine(ctx, headerEnd)
		if err != nil {
			return AgentProbe{}, false, err
		}
		if tail.incomplete {
			return AgentProbe{}, false, corruptedHistoryError(path, errIncompleteTail)
		}
	}
	if !tail.found {
		return AgentProbe{
			AgentID:    agentID,
			Header:     header,
			HasHistory: false,
		}, true, nil
	}

	lastEntry, err := decodeEntry(path, tail.line.offset, tail.line.data)
	if err != nil {
		return AgentProbe{}, false, err
	}
	return probeSubagentTail(ctx, file, agentID, header, headerEnd, lastEntry)
}

func probeSubagentTail(
	ctx context.Context,
	file *logFile,
	agentID string,
	header core.HistoryHeader,
	headerEnd int64,
	lastEntry core.HistoryEntry,
) (AgentProbe, bool, error) {
	if isSettledBoundary(lastEntry) {
		totals, lastOutcome, err := scanTotalsForward(ctx, file, headerEnd, lastEntry.Offset)
		if err != nil {
			return AgentProbe{}, false, err
		}
		accumulateSettledEntry(&totals, &lastOutcome, lastEntry)
		return AgentProbe{
			AgentID:     agentID,
			Header:      header,
			HasHistory:  true,
			LastOutcome: lastOutcome,
			Totals:      totals,
		}, true, nil
	}

	unfinishedRev := []core.HistoryEntry{lastEntry}
	if lastEntry.Offset > headerEnd {
		moreRev, err := scanUntilSettledBoundary(ctx, file, headerEnd, &lastEntry.Offset)
		if err != nil {
			return AgentProbe{}, false, err
		}
		unfinishedRev = append(unfinishedRev, moreRev...)
	}
	slices.Reverse(unfinishedRev)

	var prevTotal core.AgentTotals
	if unfinishedStart := unfinishedRev[0].Offset; unfinishedStart > headerEnd {
		totals, _, err := scanTotalsForward(ctx, file, headerEnd, unfinishedStart)
		if err != nil {
			return AgentProbe{}, false, err
		}
		prevTotal = totals
	}
	return AgentProbe{
		AgentID:    agentID,
		Header:     header,
		HasHistory: true,
		Unfinished: &UnfinishedRun{
			PrevTotal: prevTotal,
			Entries:   unfinishedRev,
		},
	}, true, nil
}

// scanTotalsForward 顺序扫描 [startOffset, endOffset) 区间，按行首前缀快速跳过非统计行，
// 仅对 run_summary 与 summary 执行严格解码并累加全历史统计与最近执行终态。
func scanTotalsForward(
	ctx context.Context,
	file *logFile,
	startOffset int64,
	endOffset int64,
) (core.AgentTotals, core.RunOutcome, error) {
	var totals core.AgentTotals
	var lastOutcome core.RunOutcome
	if endOffset <= startOffset {
		return totals, lastOutcome, nil
	}
	err := file.scanForward(ctx, startOffset, endOffset, func(line logLine) (bool, error) {
		candidate, kindErr := isStatEntryLine(file.path, line.offset, line.data)
		if kindErr != nil {
			return false, kindErr
		}
		if !candidate {
			return true, nil
		}
		entry, decodeErr := decodeEntry(file.path, line.offset, line.data)
		if decodeErr != nil {
			return false, decodeErr
		}
		accumulateSettledEntry(&totals, &lastOutcome, entry)
		return true, nil
	})
	return totals, lastOutcome, err
}

// scanUntilSettledBoundary 从指定游标向左扫描日志直至遇到上一条结算边界（或 headerEnd），
// 返回倒序未闭合条目。
func scanUntilSettledBoundary(
	ctx context.Context,
	file *logFile,
	headerEnd int64,
	before *int64,
) ([]core.HistoryEntry, error) {
	var entriesRev []core.HistoryEntry
	err := file.scanBackward(
		ctx,
		headerEnd,
		before,
		func(line logLine) (bool, error) {
			entry, decodeErr := decodeEntry(file.path, line.offset, line.data)
			if decodeErr != nil {
				return false, decodeErr
			}
			if isSettledBoundary(entry) {
				return false, nil
			}
			entriesRev = append(entriesRev, entry)
			return true, nil
		},
	)
	return entriesRev, err
}

// isSettledBoundary 判断条目是否为已闭合的结算边界（run_summary 或空闲主动压缩产生的独立 summary）。
func isSettledBoundary(entry core.HistoryEntry) bool {
	if entry.Kind == core.HistoryKindRunSummary {
		return true
	}
	return entry.Kind == core.HistoryKindSummary && entry.Summary.Compaction != nil
}

// accumulateSettledEntry 按契约累加单条已结算增量：
// run_summary 计入单次 Run 与终态；带 Compaction 的独立 summary 计入空闲压缩请求与用量；
// Run 内自动压缩的 summary（Compaction == nil）已包含于其后 run_summary，绝不重复计数。
func accumulateSettledEntry(totals *core.AgentTotals, lastOutcome *core.RunOutcome, entry core.HistoryEntry) {
	switch entry.Kind {
	case core.HistoryKindRunSummary:
		totals.AddRun(entry.RunSummary.Run)
		*lastOutcome = entry.RunSummary.Outcome
	case core.HistoryKindSummary:
		if entry.Summary.Compaction != nil {
			totals.AddModelUsage(entry.Summary.Compaction.ModelRequests, entry.Summary.Compaction.Usage)
		}
	}
}
