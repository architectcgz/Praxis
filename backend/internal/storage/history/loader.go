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

	"praxis/core"
	"praxis/internal/platform"
)

// DefaultFirstPageLimit 是会话冷加载时主代理首屏分页的默认条数。
const DefaultFirstPageLimit = 50

// UnfinishedRun 表示崩溃前尚未以 run_summary 闭合的散落历史片段与上一基准累计值。
// Entries 按从旧到新顺序排列，由业务层计算补齐条目与新累计后调用 SessionLog.AppendBatchAndSync 落盘闭合。
type UnfinishedRun struct {
	PrevTotal core.AgentTotals
	Entries   []core.HistoryEntry
}

// AgentProbe 表示历史子代理首尾轻量探针的结果摘要，不占用常驻文件句柄。
// 若该子代理末行并非 run_summary，则 Unfinished 非空，由业务层完成统计与补写闭合。
type AgentProbe struct {
	AgentID     string
	Header      core.HistoryHeader
	HasHistory  bool
	LastOutcome core.RunOutcome
	Totals      core.AgentTotals
	Unfinished  *UnfinishedRun
}

// LoadedSession 封装冷加载会话得到的日志持有者、主代理首屏快照与全部历史子代理探针摘要。
// 若主代理末行并非 run_summary，则 MainUnfinished 非空，由业务层完成统计与补写闭合。
type LoadedSession struct {
	Log             *SessionLog
	MainHeader      *core.HistoryHeader
	MainLastOutcome core.RunOutcome
	MainTotals      core.AgentTotals
	MainFirstPage   HistoryPage
	MainUnfinished  *UnfinishedRun
	Subagents       []AgentProbe
}

// OpenSession 冷加载指定会话历史：空会话或目录缺失不创建目录与文件，主文件缺失不漏扫子代理；
// 主代理存在时打开常驻句柄、先核验首行头及版本再修复尾部并加载首屏，历史子代理仅做首尾只读探针；
// 对未闭合 Run 仅扫出片段与前序累计，业务补写与统计计算留交上层 Session。
func (s *Store) OpenSession(
	ctx context.Context,
	sessionID string,
	mainAgentID string,
) (loaded *LoadedSession, retErr error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}

	agentsDir, exists, err := s.inspectAgentsDir(sessionID)
	if err != nil {
		return nil, err
	}
	mainPath := filepath.Join(agentsDir, mainAgentID+".jsonl")
	sessionLog := newSessionLog(s.sessionsDir, s.sessionDir(sessionID), agentsDir, s.backupDir, mainAgentID)
	succeeded := false
	defer func() {
		if !succeeded {
			closeErr := sessionLog.Close(context.Background())
			retErr = attachSecondaryError(retErr, "close session log", closeErr)
		}
	}()

	if !exists {
		// 会话尚无任何历史目录：登记主代理为已知空成员，不创建目录或文件。
		sessionLog.agents[mainAgentID] = &agentLog{path: mainPath}
		succeeded = true
		return &LoadedSession{
			Log:           sessionLog,
			MainFirstPage: HistoryPage{Entries: []core.HistoryEntry{}},
			Subagents:     []AgentProbe{},
		}, nil
	}

	var (
		mainHeader      *core.HistoryHeader
		mainLastOutcome core.RunOutcome
		mainTotals      core.AgentTotals
		mainUnfinished  *UnfinishedRun
		page            = HistoryPage{Entries: []core.HistoryEntry{}}
	)

	file, headerEnd, header, err := openExistingAgentLog(ctx, mainPath, s.backupDir, core.AgentRolePrimary)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		// 主日志缺失按无主历史处理，仍继续扫描并探测同目录下其余历史子代理日志。
		sessionLog.agents[mainAgentID] = &agentLog{path: mainPath}
	} else {
		mainLog := &agentLog{
			path:      mainPath,
			file:      file,
			headerEnd: headerEnd,
		}
		sessionLog.agents[mainAgentID] = mainLog
		mainHeader = header

		page, err = sessionLog.ReadBackward(ctx, mainAgentID, nil, DefaultFirstPageLimit)
		if err != nil {
			return nil, err
		}
		if len(page.Entries) > 0 {
			// 会话空闲期主动压缩会在上一条 run_summary 之后写入独立 summary；
			// 向前跳过尾部连续 summary 并记录最新非空 Total：命中 run_summary 或首屏全为 summary
			// 且末条携带 Total 时均视为已闭合，仅在前面存在未结算记录时按未闭合 Run 恢复。
			var latestTotal *core.AgentTotals
			tail := len(page.Entries) - 1
			last := page.Entries[tail]
			for tail >= 0 && page.Entries[tail].Kind == core.HistoryKindSummary {
				if latestTotal == nil && page.Entries[tail].Summary.Total != nil {
					latestTotal = page.Entries[tail].Summary.Total
				}
				tail--
			}
			switch {
			case tail >= 0 && page.Entries[tail].Kind == core.HistoryKindRunSummary:
				mainLastOutcome = page.Entries[tail].RunSummary.Outcome
				if latestTotal != nil {
					mainTotals = *latestTotal
				} else {
					mainTotals = page.Entries[tail].RunSummary.Total
				}
			case tail < 0 && last.Kind == core.HistoryKindSummary && last.Summary.Total != nil:
				mainTotals = *latestTotal
				if page.HasMore {
					outcome, _, err := scanLastSettled(ctx, mainLog, page.NextCursor, latestTotal)
					if err != nil {
						return nil, err
					}
					mainLastOutcome = outcome
				}
			default:
				unfinished, err := collectMainUnfinished(ctx, mainLog, page)
				if err != nil {
					return nil, err
				}
				mainUnfinished = unfinished
				if mainUnfinished == nil {
					if latestTotal != nil {
						mainTotals = *latestTotal
					}
					if page.HasMore {
						outcome, totals, err := scanLastSettled(ctx, mainLog, page.NextCursor, latestTotal)
						if err != nil {
							return nil, err
						}
						mainLastOutcome = outcome
						mainTotals = totals
					}
				}
			}
		}
	}

	subagents, err := s.probeSubagents(ctx, agentsDir, mainAgentID)
	if err != nil {
		return nil, err
	}

	succeeded = true
	return &LoadedSession{
		Log:             sessionLog,
		MainHeader:      mainHeader,
		MainLastOutcome: mainLastOutcome,
		MainTotals:      mainTotals,
		MainFirstPage:   page,
		MainUnfinished:  mainUnfinished,
		Subagents:       subagents,
	}, nil
}

func collectMainUnfinished(
	ctx context.Context,
	mainLog *agentLog,
	page HistoryPage,
) (*UnfinishedRun, error) {
	unfinishedRev := make([]core.HistoryEntry, 0, len(page.Entries))
	var prevTotal core.AgentTotals
	foundPrev := false
	for i := len(page.Entries) - 1; i >= 0; i-- {
		entry := page.Entries[i]
		if total, ok := isTotalBoundary(entry); ok {
			prevTotal = total
			foundPrev = true
			break
		}
		unfinishedRev = append(unfinishedRev, entry)
	}
	if !foundPrev && page.HasMore {
		moreRev, prev, err := scanUntilRunSummary(
			mainLog.path,
			func(onLine func(logLine) (bool, error)) error {
				return mainLog.file.scanBackward(ctx, mainLog.headerEnd, page.NextCursor, onLine)
			},
		)
		if err != nil {
			return nil, err
		}
		unfinishedRev = append(unfinishedRev, moreRev...)
		prevTotal = prev
	}
	slices.Reverse(unfinishedRev)
	unfinishedRev = trimLeadingSummaries(unfinishedRev)
	if len(unfinishedRev) == 0 {
		return nil, nil
	}
	return &UnfinishedRun{
		PrevTotal: prevTotal,
		Entries:   unfinishedRev,
	}, nil
}

// scanLastSettled 从指定游标向左扫描最近的累计边界与最近一条 run_summary 终态。
func scanLastSettled(
	ctx context.Context,
	mainLog *agentLog,
	before *int64,
	latestTotal *core.AgentTotals,
) (core.RunOutcome, core.AgentTotals, error) {
	var outcome core.RunOutcome
	var totals core.AgentTotals
	hasTotal := false
	if latestTotal != nil {
		totals = *latestTotal
		hasTotal = true
	}
	err := mainLog.file.scanBackward(
		ctx,
		mainLog.headerEnd,
		before,
		func(line logLine) (bool, error) {
			entry, decodeErr := decodeEntry(mainLog.path, line.offset, line.data)
			if decodeErr != nil {
				return false, decodeErr
			}
			if !hasTotal {
				if total, ok := isTotalBoundary(entry); ok {
					totals = total
					hasTotal = true
				}
			}
			if entry.Kind == core.HistoryKindRunSummary {
				outcome = entry.RunSummary.Outcome
				return false, nil
			}
			return true, nil
		},
	)
	return outcome, totals, err
}

func (s *Store) probeSubagents(
	ctx context.Context,
	agentsDir string,
	mainAgentID string,
) ([]AgentProbe, error) {
	dirEntries, err := os.ReadDir(agentsDir)
	if err != nil {
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("scan session agents directory %s: %w", agentsDir, err),
		)
	}

	probes := make([]AgentProbe, 0)
	for _, entry := range dirEntries {
		if err := contextError(ctx); err != nil {
			return nil, err
		}
		name := entry.Name()
		agentID, ok := strings.CutSuffix(name, ".jsonl")
		if !ok || entry.IsDir() || agentID == mainAgentID {
			continue
		}
		path := filepath.Join(agentsDir, name)
		if platform.IsLinkMode(entry.Type()) {
			return nil, core.NewError(
				core.ErrStorageError,
				nil,
				fmt.Errorf("subagent log %s must not be a symlink", path),
			)
		}
		if !platform.ValidResourceID(agentID) {
			return nil, corruptedHistoryError(
				path,
				fmt.Errorf("invalid subagent log filename %q", name),
			)
		}

		probe, found, err := probeSubagent(ctx, path, agentID, s.backupDir)
		if err != nil {
			return nil, err
		}
		if found {
			probes = append(probes, probe)
		}
	}

	slices.SortFunc(probes, func(a, b AgentProbe) int {
		return cmp.Or(a.Header.At.Compare(b.Header.At), cmp.Compare(a.AgentID, b.AgentID))
	})
	return probes, nil
}

// probeSubagent 单次只读读取子代理文件首尾两行；有完整首行时先核验头及版本再按需修复尾部半行，
// 整文件仅含未换行半行时按契约备份截断为空；若末行非 run_summary 则只读倒扫返回未闭合片段。
func probeSubagent(
	ctx context.Context,
	path string,
	agentID string,
	backupDir string,
) (AgentProbe, bool, error) {
	firstLine, lastLine, hasLines, err := readFirstAndLastLinePath(ctx, path)
	var header core.HistoryHeader
	if errors.Is(err, errIncompleteTail) {
		firstOnly, hasFirst, firstErr := readFirstLinePath(ctx, path)
		if firstErr != nil {
			return AgentProbe{}, false, firstErr
		}
		if !hasFirst {
			return AgentProbe{}, false, nil
		}
		if !firstOnly.hasTrailingNewline() {
			if recErr := recoverTailPath(ctx, path, backupDir); recErr != nil {
				return AgentProbe{}, false, recErr
			}
			return AgentProbe{}, false, nil
		}
		header, err = decodeHeader(path, firstOnly.data, core.AgentRoleSubagent)
		if err != nil {
			return AgentProbe{}, false, err
		}
		if recErr := recoverTailPath(ctx, path, backupDir); recErr != nil {
			return AgentProbe{}, false, recErr
		}
		firstLine, lastLine, hasLines, err = readFirstAndLastLinePath(ctx, path)
		if err != nil || !hasLines {
			return AgentProbe{}, false, err
		}
	} else {
		if err != nil || !hasLines {
			return AgentProbe{}, false, err
		}
		if !firstLine.hasTrailingNewline() {
			if recErr := recoverTailPath(ctx, path, backupDir); recErr != nil {
				return AgentProbe{}, false, recErr
			}
			return AgentProbe{}, false, nil
		}
		header, err = decodeHeader(path, firstLine.data, core.AgentRoleSubagent)
		if err != nil {
			return AgentProbe{}, false, err
		}
	}

	// 文件仅含首行 agent_meta，尚无业务记录。
	if lastLine.offset == 0 {
		return AgentProbe{
			AgentID:    agentID,
			Header:     header,
			HasHistory: false,
		}, true, nil
	}

	lastEntry, err := decodeEntry(path, lastLine.offset, lastLine.data)
	if err != nil {
		return AgentProbe{}, false, err
	}
	if lastEntry.Kind == core.HistoryKindRunSummary {
		return AgentProbe{
			AgentID:     agentID,
			Header:      header,
			HasHistory:  true,
			LastOutcome: lastEntry.RunSummary.Outcome,
			Totals:      lastEntry.RunSummary.Total,
		}, true, nil
	}

	unfinished, err := scanUnfinishedRunFromPath(ctx, path, firstLine.offset+firstLine.length)
	if err != nil {
		return AgentProbe{}, false, err
	}
	return AgentProbe{
		AgentID:    agentID,
		Header:     header,
		HasHistory: true,
		Unfinished: unfinished,
	}, true, nil
}

func scanUnfinishedRunFromPath(
	ctx context.Context,
	path string,
	headerEnd int64,
) (*UnfinishedRun, error) {
	unfinishedRev, prevTotal, err := scanUntilRunSummary(
		path,
		func(onLine func(logLine) (bool, error)) error {
			return scanBackwardPath(ctx, path, headerEnd, nil, onLine)
		},
	)
	if err != nil {
		return nil, err
	}
	slices.Reverse(unfinishedRev)
	unfinishedRev = trimLeadingSummaries(unfinishedRev)
	if len(unfinishedRev) == 0 {
		return nil, nil
	}
	return &UnfinishedRun{
		PrevTotal: prevTotal,
		Entries:   unfinishedRev,
	}, nil
}

// scanUntilRunSummary 反向扫描日志直至遇到上一条 run_summary 或带 Total 的独立 summary，
// 返回倒序未闭合条目与前序累计。
func scanUntilRunSummary(
	path string,
	scan func(func(logLine) (bool, error)) error,
) ([]core.HistoryEntry, core.AgentTotals, error) {
	var entriesRev []core.HistoryEntry
	var prevTotal core.AgentTotals
	err := scan(func(line logLine) (bool, error) {
		entry, decodeErr := decodeEntry(path, line.offset, line.data)
		if decodeErr != nil {
			return false, decodeErr
		}
		if total, ok := isTotalBoundary(entry); ok {
			prevTotal = total
			return false, nil
		}
		entriesRev = append(entriesRev, entry)
		return true, nil
	})
	return entriesRev, prevTotal, err
}

// isTotalBoundary 判断条目是否为累计前缀和结算边界（run_summary 或带 Total 的独立 summary）。
func isTotalBoundary(entry core.HistoryEntry) (core.AgentTotals, bool) {
	if entry.Kind == core.HistoryKindRunSummary {
		return entry.RunSummary.Total, true
	}
	if entry.Kind == core.HistoryKindSummary && entry.Summary.Total != nil {
		return *entry.Summary.Total, true
	}
	return core.AgentTotals{}, false
}

// trimLeadingSummaries 裁去未闭合片段开头连续的独立 summary，避免历史旧文件无 Total 的独立摘要串账。
func trimLeadingSummaries(entries []core.HistoryEntry) []core.HistoryEntry {
	start := 0
	for start < len(entries) && entries[start].Kind == core.HistoryKindSummary {
		start++
	}
	return entries[start:]
}
