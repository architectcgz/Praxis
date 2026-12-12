package session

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
	"praxis/internal/storage/jsonl"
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

// LoadedSession 封装冷加载会话得到的句柄、主代理快照与全部历史子代理探针摘要。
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

// OpenSession 冷加载指定会话：主代理打开常驻句柄并先校验首行 agent_meta 再做尾部半行修复并加载首屏分页，
// 历史子代理仅做首尾行轻量探针（遇尾部半行先校验首行合法再修复），保持冷开常驻文件句柄数为 1；
// 对未以 run_summary 闭合的 Agent 仅扫出散落记录与前序累计，由上层业务计算并落盘补齐。
func (s *Store) OpenSession(
	ctx context.Context,
	sessionID string,
	mainAgentID string,
) (loaded *LoadedSession, retErr error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}

	agentsDir := s.agentsDir(sessionID)
	sessionLog := newSessionLog(agentsDir, s.backupDir)
	succeeded := false
	defer func() {
		if !succeeded {
			if closeErr := sessionLog.Close(context.Background()); closeErr != nil {
				retErr = errors.Join(retErr, closeErr)
			}
		}
	}()

	mainLog, mainHeader, err := sessionLog.openAgentLog(ctx, mainAgentID)
	if err != nil {
		if errors.Is(err, core.ErrNotFound) {
			return nil, sessionNotFoundError(err)
		}
		return nil, err
	}

	page, err := sessionLog.ReadBackward(ctx, mainAgentID, nil, DefaultFirstPageLimit)
	if err != nil {
		return nil, err
	}
	var mainLastOutcome core.RunOutcome
	var mainTotals core.AgentTotals
	var mainUnfinished *UnfinishedRun
	if len(page.Entries) > 0 {
		last := page.Entries[len(page.Entries)-1]
		if last.Kind == core.HistoryKindRunSummary {
			mainLastOutcome = last.RunSummary.Outcome
			mainTotals = last.RunSummary.Total
		} else {
			unfinished, err := collectMainUnfinished(ctx, mainLog, page)
			if err != nil {
				return nil, err
			}
			mainUnfinished = unfinished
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
		if entry.Kind == core.HistoryKindRunSummary {
			prevTotal = entry.RunSummary.Total
			foundPrev = true
			break
		}
		unfinishedRev = append(unfinishedRev, entry)
	}
	if !foundPrev && page.HasMore {
		moreRev, prev, err := scanUntilRunSummary(
			mainLog.path,
			func(onLine func(jsonl.Line) (bool, error)) error {
				return mainLog.file.ScanBackward(ctx, mainLog.headerEnd, page.NextCursor, onLine)
			},
		)
		if err != nil {
			return nil, err
		}
		unfinishedRev = append(unfinishedRev, moreRev...)
		prevTotal = prev
	}
	slices.Reverse(unfinishedRev)
	return &UnfinishedRun{
		PrevTotal: prevTotal,
		Entries:   unfinishedRev,
	}, nil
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

// probeSubagent 单次只读打开读取子代理文件首尾两行；遇尾部半行先校验首行 agent_meta 合法再修复；
// 若末行非 run_summary 则只读扫描返回未闭合片段。
func probeSubagent(
	ctx context.Context,
	path string,
	agentID string,
	backupDir string,
) (AgentProbe, bool, error) {
	firstLine, lastLine, hasLines, err := jsonl.ReadFirstAndLastLine(ctx, path)
	var header core.HistoryHeader
	if errors.Is(err, jsonl.ErrIncompleteTail) {
		firstOnly, hasFirst, firstErr := jsonl.ReadFirstLine(ctx, path)
		if firstErr != nil {
			return AgentProbe{}, false, firstErr
		}
		if !hasFirst {
			return AgentProbe{}, false, nil
		}
		header, err = decodeHeader(path, firstOnly.Data)
		if err != nil {
			return AgentProbe{}, false, err
		}
		if recErr := jsonl.RecoverTail(ctx, path, backupDir); recErr != nil {
			return AgentProbe{}, false, recErr
		}
		firstLine, lastLine, hasLines, err = jsonl.ReadFirstAndLastLine(ctx, path)
		if err != nil || !hasLines {
			return AgentProbe{}, false, err
		}
	} else {
		if err != nil || !hasLines {
			return AgentProbe{}, false, err
		}
		header, err = decodeHeader(path, firstLine.Data)
		if err != nil {
			return AgentProbe{}, false, err
		}
		if !firstLine.HasTrailingNewline() {
			if nlErr := jsonl.AppendNewlineAndSync(ctx, path); nlErr != nil {
				return AgentProbe{}, false, nlErr
			}
		}
	}

	// 文件仅含首行 agent_meta，尚无业务记录。
	if lastLine.Offset == 0 {
		return AgentProbe{
			AgentID:    agentID,
			Header:     header,
			HasHistory: false,
		}, true, nil
	}

	lastEntry, err := decodeEntry(path, lastLine.Offset, lastLine.Data)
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

	unfinished, err := scanUnfinishedRunFromPath(ctx, path, firstLine.Offset+firstLine.Length)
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
		func(onLine func(jsonl.Line) (bool, error)) error {
			return jsonl.ScanBackward(ctx, path, headerEnd, nil, onLine)
		},
	)
	if err != nil {
		return nil, err
	}
	slices.Reverse(unfinishedRev)
	return &UnfinishedRun{
		PrevTotal: prevTotal,
		Entries:   unfinishedRev,
	}, nil
}

// scanUntilRunSummary 反向扫描日志直至遇到上一条 run_summary，返回倒序未闭合条目与前序累计。
func scanUntilRunSummary(
	path string,
	scan func(func(jsonl.Line) (bool, error)) error,
) ([]core.HistoryEntry, core.AgentTotals, error) {
	var entriesRev []core.HistoryEntry
	var prevTotal core.AgentTotals
	err := scan(func(line jsonl.Line) (bool, error) {
		entry, decodeErr := decodeEntry(path, line.Offset, line.Data)
		if decodeErr != nil {
			return false, decodeErr
		}
		if entry.Kind == core.HistoryKindRunSummary {
			prevTotal = entry.RunSummary.Total
			return false, nil
		}
		entriesRev = append(entriesRev, entry)
		return true, nil
	})
	return entriesRev, prevTotal, err
}
