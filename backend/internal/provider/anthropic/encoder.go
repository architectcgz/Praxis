package anthropicmessages

import (
	"encoding/json"
	"errors"
	"fmt"
	"praxis/internal/context"
	sessionentry "praxis/internal/entry"
	"praxis/internal/model"
	"praxis/internal/provider"
	"praxis/internal/tools"
)

type anthropicContext struct {
	System     string
	Messages   []anthropicMessage
	Referenced map[tools.ToolName]bool
}

// encodeContext 按 block 语义拆分消息；tool_result 仅影响自身角色，不覆盖其他内容。
// 上下文结构由消息写入与恢复边界保证，此处不复查。
func encodeContext(ctx context.ModelContext, config model.Config, deferred map[tools.ToolName]bool) (anthropicContext, error) {
	result := anthropicContext{
		System:     ctx.SystemPrompt,
		Referenced: make(map[tools.ToolName]bool),
	}
	ids := provider.BuildToolCallIDMap(ctx)
	for index, entry := range ctx.Entries {
		messages, err := anthropicEntry(entry, config, ids, deferred, result.Referenced)
		if err != nil {
			return anthropicContext{}, fmt.Errorf("anthropic context entry %d: %w", index, err)
		}
		for _, message := range messages {
			// 相邻同角色消息按官方规则合并，多工具结果必须位于同一个 user message。
			last := len(result.Messages) - 1
			if last >= 0 && result.Messages[last].Role == message.Role {
				result.Messages[last].Content = append(result.Messages[last].Content, message.Content...)
			} else {
				result.Messages = append(result.Messages, message)
			}
		}
	}

	for index := range result.Messages {
		message := &result.Messages[index]
		if message.Role != "user" {
			continue
		}
		results := make([]json.RawMessage, 0, len(message.Content))
		others := make([]json.RawMessage, 0, len(message.Content))
		for _, raw := range message.Content {
			var block blockHeader
			if err := json.Unmarshal(raw, &block); err != nil {
				return anthropicContext{}, err
			}
			if block.Type == "tool_result" {
				results = append(results, raw)
			} else {
				others = append(others, raw)
			}
		}
		message.Content = append(results, others...)
	}

	return result, nil
}

func anthropicEntry(entry *sessionentry.Entry, config model.Config, ids map[string]string, deferred, referenced map[tools.ToolName]bool) ([]anthropicMessage, error) {
	var messages []anthropicMessage
	entryRole, blocks := entry.Dialogue()
	for index, block := range blocks {
		messageRole := string(entryRole)
		var content any
		var raw json.RawMessage
		switch block := block.(type) {
		case sessionentry.ThinkingBlock:
			continue
		case sessionentry.TextBlock:
			if entryRole == sessionentry.RoleTool {
				return nil, errors.New("anthropic tool role requires tool results")
			}
			content = requestTextBlock{Type: "text", Text: block.Text}
		case sessionentry.ToolCallBlock:
			if entryRole != sessionentry.RoleAssistant {
				return nil, errors.New("anthropic tool_use requires assistant role")
			}
			content = requestToolUseBlock{
				Type:  "tool_use",
				ID:    ids[block.CallID],
				Name:  string(block.Name),
				Input: json.RawMessage(block.Arguments),
			}
		case sessionentry.ToolResultBlock:
			messageRole = "user"
			result := requestToolResultBlock{
				Type:      "tool_result",
				ToolUseID: ids[block.CallID],
				Content:   block.Text,
				IsError:   block.IsError,
			}
			if !block.IsError && len(block.LoadedTools) > 0 {
				refs := make([]requestToolReferenceBlock, 0, len(block.LoadedTools))
				for _, name := range block.LoadedTools {
					if deferred[name] {
						refs = append(refs, requestToolReferenceBlock{
							Type:     "tool_reference",
							ToolName: string(name),
						})
						referenced[name] = true
					}
				}
				if len(refs) > 0 {
					result.Content = refs
				}
			}
			content = result
		case sessionentry.ReasoningStateBlock:
			state := block.State
			if !config.CanReplayReasoningState(state) {
				continue
			}
			raw = state.Payload
		default:
			return nil, fmt.Errorf("context block %d has unsupported type %T", index, block)
		}
		if messageRole != "user" && messageRole != "assistant" {
			return nil, errors.New("anthropic unsupported message role")
		}
		if raw == nil {
			var err error
			raw, err = json.Marshal(content)
			if err != nil {
				return nil, err
			}
		}
		last := len(messages) - 1
		if last >= 0 && messages[last].Role == messageRole {
			messages[last].Content = append(messages[last].Content, raw)
		} else {
			messages = append(messages, anthropicMessage{Role: messageRole, Content: []json.RawMessage{raw}})
		}
	}
	return messages, nil
}

func sensitiveStateValues(ctx context.ModelContext) []string {
	var values []string
	for _, entry := range ctx.Entries {
		_, blocks := entry.Dialogue()
		for _, block := range blocks {
			state, ok := block.(sessionentry.ReasoningStateBlock)
			if !ok {
				continue
			}
			var content struct {
				Signature string `json:"signature"`
				Data      string `json:"data"`
			}
			if json.Unmarshal(state.State.Payload, &content) == nil {
				values = append(values, content.Signature, content.Data)
			}
		}
	}
	return values
}
