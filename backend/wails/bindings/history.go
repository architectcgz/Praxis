package bindings

import (
	"slices"
	"time"

	"praxis/core"
	"praxis/sdk"
)

// ContentBlock 是面向桌面前端的展示内容块，类型层面不含 reasoning_state 续传密文。
type ContentBlock struct {
	Kind        core.ContentBlockKind `json:"kind"`
	Text        string                `json:"text,omitempty"`
	CallID      string                `json:"callId,omitempty"`
	Name        string                `json:"name,omitempty"`
	Input       string                `json:"input,omitempty"`
	Error       *core.Failure         `json:"error,omitempty"`
	Timing      *core.Timing          `json:"timing,omitempty"`
	LoadedTools []string              `json:"loadedTools,omitempty"`
}

// HistoryEntry 是严格对齐 contract-history-jsonl 与 contract-events 的扁平展示历史条目：
// 显式携带物理字节偏移 offset，按 kind 展开对应扁平字段，并彻底剔除 reasoning_state。
type HistoryEntry struct {
	Offset int64            `json:"offset"`
	Kind   core.HistoryKind `json:"kind"`
	At     time.Time        `json:"at"`

	// message 扁平字段。
	Role       core.MessageRole   `json:"role,omitempty"`
	Origin     core.MessageOrigin `json:"origin,omitempty"`
	Content    []ContentBlock     `json:"content,omitempty"`
	Model      *core.ModelChoice  `json:"model,omitempty"`
	StopReason core.StopReason    `json:"stopReason,omitempty"`
	Timing     *core.Timing       `json:"timing,omitempty"`
	Usage      *core.Usage        `json:"usage,omitempty"`

	// summary 扁平字段。
	Text            string   `json:"text,omitempty"`
	RetainedOffsets []int64  `json:"retainedOffsets,omitempty"`
	LoadedTools     []string `json:"loadedTools,omitempty"`

	// error / interrupted 扁平字段。
	Stage   core.ModelRequestStage `json:"stage,omitempty"`
	Error   *core.Failure          `json:"error,omitempty"`
	Partial []ContentBlock         `json:"partial,omitempty"`

	// run_summary 扁平字段（DurationMS 用指针区分 0ms 结算与非 run_summary 省略；Total 亦供独立 summary 共用）。
	Outcome    core.RunOutcome   `json:"outcome,omitempty"`
	DurationMS *int64            `json:"durationMs,omitempty"`
	Run        *core.RunStats    `json:"run,omitempty"`
	Total      *core.AgentTotals `json:"total,omitempty"`
}

// HistoryPage 是面向桌面前端的历史反向分页响应。
type HistoryPage struct {
	Entries    []HistoryEntry `json:"entries"`
	NextCursor *int64         `json:"nextCursor,omitempty"`
	HasMore    bool           `json:"hasMore"`
}

func projectHistoryPage(page sdk.HistoryPage) HistoryPage {
	var nextCursor *int64
	if page.NextCursor != nil {
		nextCursor = new(*page.NextCursor)
	}
	return HistoryPage{
		Entries:    projectHistoryEntries(page.Entries),
		NextCursor: nextCursor,
		HasMore:    page.HasMore,
	}
}

func projectHistoryEntries(entries []core.HistoryEntry) []HistoryEntry {
	projected := make([]HistoryEntry, 0, len(entries))
	for _, entry := range entries {
		projected = append(projected, projectHistoryEntry(entry))
	}
	return projected
}

func projectHistoryEntry(entry core.HistoryEntry) HistoryEntry {
	out := HistoryEntry{
		Offset: entry.Offset,
		Kind:   entry.Kind,
		At:     entry.At,
	}
	switch entry.Kind {
	case core.HistoryKindMessage:
		if entry.Message != nil {
			msg := entry.Message
			out.Role = msg.Role
			out.Origin = msg.Origin
			out.Content = projectContentBlocks(msg.Content)
			out.Model = cloneModelChoice(msg.Model)
			out.StopReason = msg.StopReason
			out.Timing = cloneTiming(msg.Timing)
			out.Usage = cloneUsage(msg.Usage)
		}

	case core.HistoryKindSummary:
		if entry.Summary != nil {
			sum := entry.Summary
			out.Text = sum.Text
			out.RetainedOffsets = slices.Clone(sum.RetainedOffsets)
			out.LoadedTools = slices.Clone(sum.LoadedTools)
			out.Model = cloneModelChoice(sum.Model)
			out.Timing = cloneTiming(sum.Timing)
			out.Usage = cloneUsage(sum.Usage)
			out.Total = cloneAgentTotals(sum.Total)
		}

	case core.HistoryKindError:
		if entry.ModelRequestError != nil {
			modelErr := entry.ModelRequestError
			out.Stage = modelErr.Stage
			out.Error = new(sanitizeFailure(modelErr.Error))
			out.Partial = projectContentBlocks(modelErr.Partial)
			out.Timing = cloneTiming(modelErr.Timing)
		}

	case core.HistoryKindInterrupted:
		if entry.ModelRequestInterrupted != nil {
			interrupted := entry.ModelRequestInterrupted
			out.Stage = interrupted.Stage
			out.Partial = projectContentBlocks(interrupted.Partial)
			out.Timing = cloneTiming(interrupted.Timing)
		}

	case core.HistoryKindRunSummary:
		if entry.RunSummary != nil {
			rs := entry.RunSummary
			out.Outcome = rs.Outcome
			out.DurationMS = new(rs.DurationMS)
			out.Error = sanitizeFailurePtr(rs.Error)
			out.Run = new(rs.Run)
			out.Total = new(rs.Total)
		}
	}
	return out
}

func projectContentBlocks(blocks []core.ContentBlock) []ContentBlock {
	if len(blocks) == 0 {
		return nil
	}
	out := make([]ContentBlock, 0, len(blocks))
	for _, block := range blocks {
		if block.Kind == core.ContentBlockReasoningState {
			continue
		}
		out = append(out, ContentBlock{
			Kind:        block.Kind,
			Text:        block.Text,
			CallID:      block.CallID,
			Name:        block.Name,
			Input:       block.Input,
			Error:       sanitizeFailurePtr(block.Error),
			Timing:      cloneTiming(block.Timing),
			LoadedTools: slices.Clone(block.LoadedTools),
		})
	}
	return out
}

func cloneModelChoice(value *core.ModelChoice) *core.ModelChoice {
	if value == nil {
		return nil
	}
	return new(*value)
}

func cloneTiming(value *core.Timing) *core.Timing {
	if value == nil {
		return nil
	}
	return new(*value)
}

func cloneAgentTotals(value *core.AgentTotals) *core.AgentTotals {
	if value == nil {
		return nil
	}
	return new(*value)
}

func cloneUsage(value *core.Usage) *core.Usage {
	if value == nil {
		return nil
	}
	out := core.Usage{}
	if value.InputTokens != nil {
		out.InputTokens = new(*value.InputTokens)
	}
	if value.OutputTokens != nil {
		out.OutputTokens = new(*value.OutputTokens)
	}
	if value.CacheReadInputTokens != nil {
		out.CacheReadInputTokens = new(*value.CacheReadInputTokens)
	}
	if value.CacheCreationInputTokens != nil {
		out.CacheCreationInputTokens = new(*value.CacheCreationInputTokens)
	}
	return &out
}
