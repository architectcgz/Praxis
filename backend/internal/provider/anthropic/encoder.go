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

type encodedBlock struct {
	role       string
	raw        json.RawMessage
	toolResult bool
}

// encodeContext 将历史块平铺编码并按相邻同角色合并消息；tool_result 仅影响自身角色，不覆盖其他内容。
// 上下文结构由消息写入与恢复边界保证，此处不复查。
func encodeContext(
	ctx context.ModelContext,
	target model.Config,
	deferred map[tools.ToolName]bool,
) (anthropicContext, error) {
	result := anthropicContext{
		System:     ctx.SystemPrompt,
		Referenced: make(map[tools.ToolName]bool),
	}
	ids := provider.BuildToolCallIDMap(ctx)

	var currentRole string
	var content, toolResults []json.RawMessage
	flushMessage := func() {
		if currentRole == "" {
			return
		}
		// 合并相邻同角色块后，工具回执必须放在用户正文之前。
		if len(toolResults) > 0 {
			content = append(toolResults, content...)
		}
		result.Messages = append(result.Messages, anthropicMessage{
			Role:    currentRole,
			Content: content,
		})
		content, toolResults = nil, nil
	}

	for entryIndex, entry := range ctx.Entries {
		entryRole, blocks := entry.Dialogue()
		for blockIndex, block := range blocks {
			encoded, keep, err := encodeBlock(entryRole, block, target, ids, deferred, result.Referenced)
			if err != nil {
				return anthropicContext{}, fmt.Errorf(
					"anthropic context entry %d block %d: %w",
					entryIndex,
					blockIndex,
					err,
				)
			}
			if !keep {
				continue
			}
			if encoded.role != currentRole {
				flushMessage()
				currentRole = encoded.role
			}
			if encoded.toolResult {
				toolResults = append(toolResults, encoded.raw)
			} else {
				content = append(content, encoded.raw)
			}
		}
	}
	flushMessage()
	return result, nil
}

func encodeBlock(
	entryRole sessionentry.Role,
	block sessionentry.ContentBlock,
	target model.Config,
	ids map[string]string,
	deferred, referenced map[tools.ToolName]bool,
) (encodedBlock, bool, error) {
	switch entryRole {
	case sessionentry.RoleUser, sessionentry.RoleAssistant:
	case sessionentry.RoleTool:
		if _, ok := block.(sessionentry.ToolResultBlock); !ok {
			return encodedBlock{}, false, errors.New("anthropic tool role requires tool results")
		}
	default:
		return encodedBlock{}, false, errors.New("anthropic unsupported message role")
	}

	messageRole := string(entryRole)
	var content any
	var raw json.RawMessage
	toolResult := false

	switch block := block.(type) {
	case sessionentry.ThinkingBlock:
		return encodedBlock{}, false, nil
	case sessionentry.TextBlock:
		content = requestTextBlock{Type: "text", Text: block.Text}
	case sessionentry.ToolCallBlock:
		if entryRole != sessionentry.RoleAssistant {
			return encodedBlock{}, false, errors.New("anthropic tool_use requires assistant role")
		}
		content = requestToolUseBlock{
			Type:  "tool_use",
			ID:    ids[block.CallID],
			Name:  string(block.Name),
			Input: json.RawMessage(block.Arguments),
		}
	case sessionentry.ToolResultBlock:
		messageRole = "user"
		toolResult = true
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
		if !provider.CanReplayReasoningState(target, state) {
			return encodedBlock{}, false, nil
		}
		raw = state.Payload
		// 已持久化的原始载荷不由编码器构造，保留用户消息的原有分类检查。
		if messageRole == "user" && raw != nil {
			var header blockHeader
			if err := json.Unmarshal(raw, &header); err != nil {
				return encodedBlock{}, false, err
			}
			toolResult = header.Type == "tool_result"
		}
	default:
		return encodedBlock{}, false, fmt.Errorf("unsupported block type %T", block)
	}

	if raw == nil {
		var err error
		raw, err = json.Marshal(content)
		if err != nil {
			return encodedBlock{}, false, err
		}
	}
	return encodedBlock{
		role:       messageRole,
		raw:        raw,
		toolResult: toolResult,
	}, true, nil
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
