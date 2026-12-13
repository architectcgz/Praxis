package session

import (
	"sync/atomic"

	"praxis/core"
)

// agentLastResult 将单次结算的终态结果与全历史累计前缀和作为不可变整体发布。
type agentLastResult struct {
	outcome core.RunOutcome
	totals  core.AgentTotals
}

// AgentSummary 是打开会话时的只读 Agent 摘要快照，不向外暴露可变的运行期 Agent 实体。
type AgentSummary struct {
	ID          string
	Header      core.HistoryHeader
	HasHistory  bool
	LastOutcome core.RunOutcome
	Totals      core.AgentTotals
}

// Agent 由主、子代理共用，持有不可变身份与原子发布的结算摘要；运行期实时状态归所属 Run 所有。
type Agent struct {
	id         string
	header     core.HistoryHeader
	hasHistory atomic.Bool
	lastResult atomic.Pointer[agentLastResult]
}

func newAgent(
	id string,
	header core.HistoryHeader,
	hasHistory bool,
	outcome core.RunOutcome,
	totals core.AgentTotals,
) *Agent {
	a := &Agent{
		id:     id,
		header: header,
	}
	a.hasHistory.Store(hasHistory)
	a.lastResult.Store(&agentLastResult{
		outcome: outcome,
		totals:  totals,
	})
	return a
}

// ID 返回不可变 Agent 标识。
func (a *Agent) ID() string { return a.id }

// Header 返回静态身份头值拷贝。
func (a *Agent) Header() core.HistoryHeader { return a.header }

// HasHistory 报告该 Agent 是否已存在至少一条已落盘的业务历史记录（供主任务判定首问资格）。
func (a *Agent) HasHistory() bool { return a.hasHistory.Load() }

// Totals 返回最近一次已刷盘结算的全历史累计前缀和。
func (a *Agent) Totals() core.AgentTotals { return a.lastResult.Load().totals }

// LastOutcome 返回最近一次已结算终态；尚未结算过时返回空字符串。
func (a *Agent) LastOutcome() core.RunOutcome { return a.lastResult.Load().outcome }

// RecordSettlement 仅在冷开恢复或该 Agent 的 run_summary 刷盘成功后整体发布终态与累计值。
func (a *Agent) RecordSettlement(outcome core.RunOutcome, totals core.AgentTotals) {
	a.hasHistory.Store(true)
	a.lastResult.Store(&agentLastResult{
		outcome: outcome,
		totals:  totals,
	})
}

// RecordTotals 在空闲期主动压缩等非 Run 结算落盘成功后原子更新累计前缀和并保留原终态结果。
func (a *Agent) RecordTotals(totals core.AgentTotals) {
	a.hasHistory.Store(true)
	for {
		prev := a.lastResult.Load()
		var outcome core.RunOutcome
		if prev != nil {
			outcome = prev.outcome
		}
		next := &agentLastResult{
			outcome: outcome,
			totals:  totals,
		}
		if a.lastResult.CompareAndSwap(prev, next) {
			return
		}
	}
}

func (a *Agent) markHasHistory() {
	a.hasHistory.Store(true)
}

func (a *Agent) summary() AgentSummary {
	last := a.lastResult.Load()
	return AgentSummary{
		ID:          a.id,
		Header:      a.header,
		HasHistory:  a.hasHistory.Load(),
		LastOutcome: last.outcome,
		Totals:      last.totals,
	}
}
