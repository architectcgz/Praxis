package bindings

import (
	"time"

	"praxis/core"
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
	Text            string                `json:"text,omitempty"`
	RetainedOffsets []int64               `json:"retainedOffsets,omitempty"`
	LoadedTools     []string              `json:"loadedTools,omitempty"`
	Compaction      *core.CompactionStats `json:"compaction,omitempty"`

	// error / interrupted 扁平字段。
	Stage   core.ModelRequestStage `json:"stage,omitempty"`
	Error   *core.Failure          `json:"error,omitempty"`
	Partial []ContentBlock         `json:"partial,omitempty"`

	// run_summary 扁平字段（DurationMS 用指针区分 0ms 结算与非 run_summary 省略）。
	Outcome    core.RunOutcome `json:"outcome,omitempty"`
	DurationMS *int64          `json:"durationMs,omitempty"`
	Run        *core.RunStats  `json:"run,omitempty"`
}

// HistoryPage 是面向桌面前端的历史反向分页响应。
type HistoryPage struct {
	Entries    []HistoryEntry `json:"entries"`
	NextCursor *int64         `json:"nextCursor,omitempty"`
	HasMore    bool           `json:"hasMore"`
}

func projectHistoryPage(page core.HistoryPage) HistoryPage {
	return HistoryPage{
		Entries:    projectHistoryEntries(page.Entries),
		NextCursor: page.NextCursor,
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
			out.Model = msg.Model
			out.StopReason = msg.StopReason
			out.Timing = projectTiming(msg.Timing)
			out.Usage = msg.Usage
		}

	case core.HistoryKindSummary:
		if entry.Summary != nil {
			sum := entry.Summary
			out.Text = sum.Text
			out.RetainedOffsets = sum.RetainedOffsets
			out.LoadedTools = sum.LoadedTools
			out.Model = sum.Model
			out.Timing = projectTiming(sum.Timing)
			out.Usage = sum.Usage
			out.Compaction = sum.Compaction
		}

	case core.HistoryKindError:
		if entry.ModelRequestError != nil {
			modelErr := entry.ModelRequestError
			out.Stage = modelErr.Stage
			out.Error = &modelErr.Error
			out.Partial = projectContentBlocks(modelErr.Partial)
			out.Timing = projectTiming(modelErr.Timing)
		}

	case core.HistoryKindInterrupted:
		if entry.ModelRequestInterrupted != nil {
			interrupted := entry.ModelRequestInterrupted
			out.Stage = interrupted.Stage
			out.Partial = projectContentBlocks(interrupted.Partial)
			out.Timing = projectTiming(interrupted.Timing)
		}

	case core.HistoryKindRunSummary:
		if entry.RunSummary != nil {
			rs := entry.RunSummary
			out.Outcome = rs.Outcome
			out.DurationMS = &rs.DurationMS
			out.Error = rs.Error
			out.Run = &rs.Run
		}
	}
	return out
}

func projectTiming(timing *core.Timing) *core.Timing {
	if timing == nil {
		return nil
	}
	return &core.Timing{
		DurationMS:      timing.DurationMS,
		FirstResponseMS: timing.FirstResponseMS,
	}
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
			Error:       block.Error,
			Timing:      projectTiming(block.Timing),
			LoadedTools: block.LoadedTools,
		})
	}
	return out
}
