package context

import (
	"encoding/json"
	"fmt"
	"maps"
	sessionentry "praxis/internal/entry"
	"praxis/internal/tools"
	"slices"
	"unicode/utf8"
)

// ModelContext 是本轮模型输入的只读引用视图，与 Session 共享 Entry 对象及内部载荷。
// 请求可以选择不同的条目列表，但不复制、改写或重排已接纳的历史。
type ModelContext struct {
	SystemPrompt string
	Entries      []*sessionentry.Entry
}

// ModelContextFromEntries 从最近摘要及之后的活跃历史中筛选模型上下文条目。
func ModelContextFromEntries(systemPrompt string, entries []*sessionentry.Entry) ModelContext {
	return ModelContext{
		SystemPrompt: systemPrompt,
		Entries:      ModelEntries(entries),
	}
}

// ModelEntries 保持 Session 提供的顺序，只保留参与模型对话的条目。
func ModelEntries(entries []*sessionentry.Entry) []*sessionentry.Entry {
	selected := make([]*sessionentry.Entry, 0, len(entries))
	for _, entry := range entries {
		messageRole, blocks := entry.Dialogue()
		if messageRole != sessionentry.RoleUser && messageRole != sessionentry.RoleAssistant && messageRole != sessionentry.RoleTool {
			continue
		}
		for _, block := range blocks {
			if _, thinking := block.(sessionentry.ThinkingBlock); !thinking {
				selected = append(selected, entry)
				break
			}
		}
	}
	return selected
}

// EstimateTokens 估算文本 token 数：英文字母、空格和制表符每 4 个字符计 1 token，
// 其他 ASCII 字符每 2 个计 1 token，两类分别向上取整；非 ASCII 字符以及中文每个计 2 token。
// 未接入各模型 tokenizer；该估算用于压缩预警和本地保护，Provider 才是窗口校验的权威。
func EstimateTokens(text string) int {
	asciiWord, asciiSymbol, nonASCII := 0, 0, 0
	for _, value := range text {
		switch {
		case 'a' <= value && value <= 'z', 'A' <= value && value <= 'Z', value == ' ', value == '\t':
			asciiWord++
		case value < utf8.RuneSelf:
			asciiSymbol++
		default:
			nonASCII++
		}
	}
	return (asciiWord+3)/4 + (asciiSymbol+1)/2 + nonASCII*2
}

// EstimatedTokens 估算上下文正文和结构开销，工具定义需由请求边界另行预留。
func (c ModelContext) EstimatedTokens() (int, error) {
	type modelEntry struct {
		Role    sessionentry.Role
		Content sessionentry.Content
	}
	values := make([]modelEntry, 0, len(c.Entries))
	for _, entry := range c.Entries {
		messageRole, blocks := entry.Dialogue()
		value := modelEntry{Role: messageRole}
		for _, block := range blocks {
			if _, thinking := block.(sessionentry.ThinkingBlock); !thinking {
				value.Content = append(value.Content, block)
			}
		}
		if len(value.Content) > 0 {
			values = append(values, value)
		}
	}
	payload, err := json.Marshal(struct {
		SystemPrompt string
		Entries      []modelEntry
	}{
		SystemPrompt: c.SystemPrompt,
		Entries:      values,
	})
	if err != nil {
		return 0, err
	}
	return EstimateTokens(string(payload)), nil
}

// ContextWindowExceededError 表示一次请求连同输出预留会超出模型的上下文窗口。
// 请求前容量评估或 Provider 在无法容纳必要内容时返回它，loop 据此分类为资源上限失败。
type ContextWindowExceededError struct {
	EstimatedInputTokens int
	MaxOutputTokens      int
	ContextWindow        int
}

func (e *ContextWindowExceededError) Error() string {
	return fmt.Sprintf(
		"estimated %d input tokens plus %d reserved output tokens exceed the model context window %d",
		e.EstimatedInputTokens, e.MaxOutputTokens, e.ContextWindow,
	)
}

// NearContextLimit 将输入与输出预留一起计入模型窗口，达到阈值时触发压缩评估或收尾提醒。
func NearContextLimit(inputTokens, maxOutputTokens, contextWindow, thresholdPercent int) bool {
	threshold := percent(contextWindow, thresholdPercent)
	return inputTokens+maxOutputTokens >= threshold
}

// LoadedTools 合并活跃摘要与成功工具回执的加载事实，连续压缩仍保留完整集合。
func (c ModelContext) LoadedTools() []tools.ToolName {
	loaded := make(map[tools.ToolName]bool)
	for _, entry := range c.Entries {
		if summary, ok := entry.Payload.(sessionentry.Summary); ok {
			for _, name := range summary.LoadedTools {
				loaded[name] = true
			}
		}
		_, blocks := entry.Dialogue()
		for _, block := range blocks {
			if result, ok := block.(sessionentry.ToolResultBlock); ok && !result.IsError {
				for _, name := range result.LoadedTools {
					loaded[name] = true
				}
			}
		}
	}
	return slices.Sorted(maps.Keys(loaded))
}
