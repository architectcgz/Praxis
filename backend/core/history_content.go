package core

import (
	"encoding/json"
	"errors"
	"slices"
)

// ContentBlockKind 标识消息内容块的判别类型。
type ContentBlockKind string

const (
	ContentBlockText           ContentBlockKind = "text"
	ContentBlockThinking       ContentBlockKind = "thinking"
	ContentBlockReasoningState ContentBlockKind = "reasoning_state"
	ContentBlockToolCall       ContentBlockKind = "tool_call"
	ContentBlockToolResult     ContentBlockKind = "tool_result"
)

// ContentBlock 表示消息正文或部分流式输出中的单个有序内容块，按 Kind 判别有效字段。
type ContentBlock struct {
	Kind        ContentBlockKind `json:"kind"`
	Text        string           `json:"text,omitempty"`
	State       *ReasoningState  `json:"state,omitempty"`
	CallID      string           `json:"callId,omitempty"`
	Name        string           `json:"name,omitempty"`
	Input       string           `json:"input,omitempty"`
	Error       *Failure         `json:"error,omitempty"`
	Timing      *Timing          `json:"timing,omitempty"`
	LoadedTools []string         `json:"loadedTools,omitempty"`
}

// NewTextBlock 构造正文内容块。
func NewTextBlock(text string) ContentBlock {
	return ContentBlock{
		Kind: ContentBlockText,
		Text: text,
	}
}

// NewThinkingBlock 构造展示用思考内容块（不回传模型）。
func NewThinkingBlock(text string) ContentBlock {
	return ContentBlock{
		Kind: ContentBlockThinking,
		Text: text,
	}
}

// NewReasoningStateBlock 构造协议级推理续传状态块（不向前端暴露）。
func NewReasoningStateBlock(state *ReasoningState) ContentBlock {
	return ContentBlock{
		Kind:  ContentBlockReasoningState,
		State: state,
	}
}

// NewToolCallBlock 构造助手工具调用声明块。
func NewToolCallBlock(callID, name, input string) ContentBlock {
	return ContentBlock{
		Kind:   ContentBlockToolCall,
		CallID: callID,
		Name:   name,
		Input:  input,
	}
}

// NewToolResultBlock 构造工具执行回执块。
func NewToolResultBlock(
	callID string,
	name string,
	text string,
	failure *Failure,
	timing *Timing,
	loadedTools []string,
) ContentBlock {
	return ContentBlock{
		Kind:        ContentBlockToolResult,
		CallID:      callID,
		Name:        name,
		Text:        text,
		Error:       failure,
		Timing:      timing,
		LoadedTools: slices.Clone(loadedTools),
	}
}

// MarshalJSON 按内容块 Kind 输出严格对齐 contract-history-jsonl 的扁平 JSON 形状。
func (b ContentBlock) MarshalJSON() ([]byte, error) {
	switch b.Kind {
	case ContentBlockText, ContentBlockThinking:
		return json.Marshal(struct {
			Kind ContentBlockKind `json:"kind"`
			Text string           `json:"text"`
		}{
			Kind: b.Kind,
			Text: b.Text,
		})
	case ContentBlockReasoningState:
		return json.Marshal(struct {
			Kind  ContentBlockKind `json:"kind"`
			State *ReasoningState  `json:"state"`
		}{
			Kind:  b.Kind,
			State: b.State,
		})
	case ContentBlockToolCall:
		return json.Marshal(struct {
			Kind   ContentBlockKind `json:"kind"`
			CallID string           `json:"callId"`
			Name   string           `json:"name"`
			Input  string           `json:"input"`
		}{
			Kind:   b.Kind,
			CallID: b.CallID,
			Name:   b.Name,
			Input:  b.Input,
		})
	case ContentBlockToolResult:
		return json.Marshal(struct {
			Kind        ContentBlockKind `json:"kind"`
			CallID      string           `json:"callId"`
			Name        string           `json:"name"`
			Text        string           `json:"text"`
			Error       *Failure         `json:"error,omitempty"`
			Timing      *Timing          `json:"timing,omitempty"`
			LoadedTools []string         `json:"loadedTools,omitempty"`
		}{
			Kind:        b.Kind,
			CallID:      b.CallID,
			Name:        b.Name,
			Text:        b.Text,
			Error:       b.Error,
			Timing:      b.Timing,
			LoadedTools: b.LoadedTools,
		})
	default:
		return nil, NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "contentBlock.kind", ErrParamReason: "invalid"},
			errors.New("unknown content block kind"),
		)
	}
}

// Validate 检查内容块的 Kind 与对应必填字段完整性。
func (b ContentBlock) Validate() error {
	switch b.Kind {
	case ContentBlockText, ContentBlockThinking:
		return nil

	case ContentBlockReasoningState:
		if b.State == nil {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.state", ErrParamReason: "missing"},
				errors.New("reasoning_state block requires state"),
			)
		}
		return b.State.Validate()

	case ContentBlockToolCall:
		if b.CallID == "" {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.callId", ErrParamReason: "invalid"},
				errors.New("tool_call block requires callId"),
			)
		}
		if b.Name == "" {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.name", ErrParamReason: "invalid"},
				errors.New("tool_call block requires name"),
			)
		}
		return nil

	case ContentBlockToolResult:
		if b.CallID == "" {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.callId", ErrParamReason: "invalid"},
				errors.New("tool_result block requires callId"),
			)
		}
		if b.Name == "" {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.name", ErrParamReason: "invalid"},
				errors.New("tool_result block requires name"),
			)
		}
		if b.Error != nil && b.Error.Code == "" {
			return NewError(
				ErrInvalidValue,
				map[string]any{ErrParamField: "contentBlock.error.code", ErrParamReason: "invalid"},
				errors.New("tool_result error code is required"),
			)
		}
		return nil

	default:
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "contentBlock.kind", ErrParamReason: "invalid"},
			errors.New("content block kind is invalid"),
		)
	}
}

// FilterOutReasoningState 返回剔除 reasoning_state 块后的切片；若原切片不含该块则直接返回原切片。
func FilterOutReasoningState(blocks []ContentBlock) []ContentBlock {
	hasReasoningState := false
	for _, block := range blocks {
		if block.Kind == ContentBlockReasoningState {
			hasReasoningState = true
			break
		}
	}
	if !hasReasoningState {
		return blocks
	}
	filtered := make([]ContentBlock, 0, len(blocks))
	for _, block := range blocks {
		if block.Kind != ContentBlockReasoningState {
			filtered = append(filtered, block)
		}
	}
	return filtered
}
