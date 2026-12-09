// Package context 负责模型上下文窗口构建与增量演进、实测前缀锚点预算估算，以及策略内聚的自动摘要压缩。
package context

import (
	"maps"
	"slices"

	"praxis/core"
)

// ModelContext 是单次模型推理的协议中立上下文窗口，仅保留参与模型编码的摘要与消息条目。
// 归单次 ReAct 循环栈帧独占访问，无需内部锁；底层 HistoryEntry 载荷视为只读，绝不原地改写。
type ModelContext struct {
	SystemPrompt string
	Entries      []core.HistoryEntry
}

// Build 将历史切片（通常来自 Session.ReadContextHistory）组装为初始 ModelContext。
// 与 ModelContext.Append 共用同一套单条目过滤规则：剥离 thinking 块，跳过非对话条目。
func Build(systemPrompt string, history []core.HistoryEntry) ModelContext {
	modelCtx := ModelContext{
		SystemPrompt: systemPrompt,
		Entries:      make([]core.HistoryEntry, 0, len(history)),
	}
	for _, entry := range history {
		modelCtx.Append(entry)
	}
	return modelCtx
}

// Append 按与 Build 完全一致的单条目过滤规则，将已落盘且带物理偏移的新条目增量追加至当前上下文。
func (c *ModelContext) Append(entry core.HistoryEntry) {
	if normalized, keep := normalizeEntry(entry); keep {
		c.Entries = append(c.Entries, normalized)
	}
}

// LoadedTools 合并活跃摘要中的 LoadedTools 与后续无错误 tool_result 的 LoadedTools，
// 返回去重排序后的已加载延迟工具名称列表。
func (c ModelContext) LoadedTools() []string {
	loaded := make(map[string]struct{})
	for _, entry := range c.Entries {
		switch entry.Kind {
		case core.HistoryKindSummary:
			if entry.Summary == nil {
				continue
			}
			for _, name := range entry.Summary.LoadedTools {
				if name != "" {
					loaded[name] = struct{}{}
				}
			}

		case core.HistoryKindMessage:
			if entry.Message == nil {
				continue
			}
			for _, block := range entry.Message.Content {
				if block.Kind != core.ContentBlockToolResult || block.Error != nil {
					continue
				}
				for _, name := range block.LoadedTools {
					if name != "" {
						loaded[name] = struct{}{}
					}
				}
			}
		}
	}
	if len(loaded) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(loaded))
}

// normalizeEntry 执行冷建与热演进共用的单条目规范化：
// 仅保留有效 summary 与 message 条目，并剥离不回传模型的 thinking 块（保留 reasoning_state 交协议层判定）。
func normalizeEntry(entry core.HistoryEntry) (core.HistoryEntry, bool) {
	switch entry.Kind {
	case core.HistoryKindSummary:
		if entry.Summary == nil || entry.Summary.Text == "" {
			return core.HistoryEntry{}, false
		}
		return entry, true

	case core.HistoryKindMessage:
		if entry.Message == nil || len(entry.Message.Content) == 0 {
			return core.HistoryEntry{}, false
		}
		filtered, changed := stripThinkingBlocks(entry.Message.Content)
		if len(filtered) == 0 {
			return core.HistoryEntry{}, false
		}
		if !changed {
			return entry, true
		}
		msgCopy := *entry.Message
		msgCopy.Content = filtered
		entry.Message = &msgCopy
		return entry, true

	default:
		// ModelRequestError、ModelRequestInterrupted 与 RunSummary 不参与模型输入重放。
		return core.HistoryEntry{}, false
	}
}

func stripThinkingBlocks(blocks []core.ContentBlock) ([]core.ContentBlock, bool) {
	hasThinking := false
	for _, block := range blocks {
		if block.Kind == core.ContentBlockThinking {
			hasThinking = true
			break
		}
	}
	if !hasThinking {
		return blocks, false
	}
	filtered := make([]core.ContentBlock, 0, len(blocks))
	for _, block := range blocks {
		if block.Kind != core.ContentBlockThinking {
			filtered = append(filtered, block)
		}
	}
	return filtered, true
}
