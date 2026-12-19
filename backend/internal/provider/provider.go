// Package provider 定义统一模型协议抽象接口、请求/响应/流事件契约、用量校验、Schema 对象解码、跨协议工具 ID 映射与体积估算。
package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/provider/httpclient"
	"praxis/internal/tools"
)

// ToolCall 是 Provider 与调用方共享的协议中立工具调用声明。
type ToolCall struct {
	ID   string
	Name string
	// Arguments 保留模型返回的参数 JSON 原文，合法性在工具准备边界校验。
	Arguments string
}

// OutputSchema 定义结构化输出的 Schema 名称与 JSON Schema 载荷，不含协议专属字段。
type OutputSchema struct {
	Name   string
	Schema json.RawMessage
}

// Request 是发送给 Provider 的协议中立单次模型请求，不含 API Key 与业务运行标识；
// 输出上限统一沿用配置边界已校验的 Model.MaxOutputTokens。
type Request struct {
	// PromptCacheKey 用于同会话多轮的 Prompt Cache 路由，留空时不发送。
	PromptCacheKey string
	Model          core.ModelConfig
	SystemPrompt   string
	Messages       []core.HistoryEntry
	Tools          []tools.ToolDefinition
	DeferredTools  []tools.ToolDefinition
	LoadedTools    []string
	// OutputSchema 非空时启用严格 JSON Schema 输出。
	OutputSchema *OutputSchema
}

// Response 是非流式 Complete 直接返回的完整协议中立模型响应，与流式组装后的语义严格对齐。
type Response struct {
	Blocks     []core.ContentBlock
	Text       string
	ToolCalls  []ToolCall
	StopReason StopReason
	Usage      core.Usage
}

// StreamEventKind 标识上游 SSE 流解码后的 7 种内部统一流事件类型。
type StreamEventKind string

const (
	StreamTextDelta StreamEventKind = "text_delta"
	// StreamThinkingDelta 承载仅供展示的思考过程增量，不回传模型。
	StreamThinkingDelta StreamEventKind = "thinking_delta"
	StreamToolCall      StreamEventKind = "tool_call"
	// StreamReasoningState 承载协议级推理状态密文，仅限后端同源模型续传，绝不暴露给客户端。
	StreamReasoningState StreamEventKind = "reasoning_state"
	StreamUsage          StreamEventKind = "usage"
	StreamComplete       StreamEventKind = "complete"
	StreamError          StreamEventKind = "error"
)

// StopReason 复用核心层统一停止原因枚举，消除跨层转换。
type StopReason = core.StopReason

const (
	StopCompleted StopReason = core.StopReasonCompleted
	StopToolCalls StopReason = core.StopReasonToolCalls
	StopTruncated StopReason = core.StopReasonTruncated
	StopFiltered  StopReason = core.StopReasonFiltered
	StopPaused    StopReason = core.StopReasonPaused
	StopRefused   StopReason = core.StopReasonRefused
	StopSequence  StopReason = core.StopReasonStopSequence
	StopUnknown   StopReason = core.StopReasonUnknown
)

// StreamEvent 是单次流式模型请求产出的协议中立事件。
type StreamEvent struct {
	Kind           StreamEventKind
	Text           string
	ToolCall       ToolCall
	Usage          core.Usage
	StopReason     StopReason
	Err            error
	ReasoningState *core.ReasoningState
	// OutputIndex 保存上游协议内容块的原始顺序，供流式消费方保序组装。
	OutputIndex *int
}

// Provider 定义模型协议统一抽象接口，每次 Complete 或 Stream 严格只发起一次上游 HTTP 请求。
type Provider interface {
	// Complete 发起单次非流式 JSON 请求（stream: false）并直接返回解码后的完整响应。
	Complete(ctx context.Context, req Request) (Response, error)
	// Stream 发起单次流式 SSE 请求（stream: true）并返回有界缓冲事件通道。
	// 调用方提前停止消费时必须取消 ctx 并排空通道直至关闭，以回收连接与协程。
	Stream(ctx context.Context, req Request) (<-chan StreamEvent, error)
}

// IsRetryable 判断协议层返回的错误是否可由上层重试包装器按指数退避重试。
func IsRetryable(err error) bool {
	return httpclient.IsRetryable(err)
}

// ActiveTools 结合初始工具、延迟工具与已加载列表计算本轮实际激活的排序工具目录。
func ActiveTools(request Request) []tools.ToolDefinition {
	if len(request.LoadedTools) == 0 {
		return request.Tools
	}
	definitions := slices.Clone(request.Tools)
	loaded := make(map[string]bool, len(request.LoadedTools))
	for _, name := range request.LoadedTools {
		loaded[name] = true
	}
	for _, definition := range request.DeferredTools {
		if loaded[definition.Name] {
			definitions = append(definitions, definition)
		}
	}
	slices.SortFunc(definitions, func(left, right tools.ToolDefinition) int {
		return cmp.Compare(left.Name, right.Name)
	})
	return definitions
}

// CanReplayReasoningState 判断推理续传状态来源是否与目标 Provider、协议及模型完全一致。
func CanReplayReasoningState(target core.ModelConfig, state *core.ReasoningState) bool {
	return state != nil &&
		state.ProviderID == target.ProviderID &&
		state.Protocol == target.APIFormat &&
		state.ModelID == target.ModelID
}

// DialogueOf 提取参与模型编码的历史条目角色与内容块；摘要条目作为 user 角色历史资料参与编码。
func DialogueOf(entry core.HistoryEntry) (core.MessageRole, []core.ContentBlock) {
	switch entry.Kind {
	case core.HistoryKindMessage:
		return entry.Message.Role, entry.Message.Content
	case core.HistoryKindSummary:
		return core.MessageRoleUser, []core.ContentBlock{
			core.NewTextBlock(entry.Summary.Text),
		}
	default:
		return "", nil
	}
}

// EstimateTextTokens 按字符类别估算文本 Token 数：
// ASCII 字母/空格/制表符每 4 字符计 1 token，其他 ASCII 每 2 字符计 1 token，非 ASCII 字符每字符计 2 token。
func EstimateTextTokens(text string) int {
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

// EstimateTokens 按目标协议真实编码口径估算完整请求的输入 Token 体积，供 context 预算评估复用。
// 跳过所有不回传模型的 thinking 块与跨源不匹配的 reasoning_state，并按协议差异计入工具定义与 OutputSchema。
func EstimateTokens(req Request) int {
	total := 0
	if req.SystemPrompt != "" {
		total += EstimateTextTokens(req.SystemPrompt) + 4
	}

	ids := NormalizeToolCallIDs(req.Messages)
	deferredByName := make(map[string]tools.ToolDefinition, len(req.DeferredTools))
	for _, def := range req.DeferredTools {
		deferredByName[def.Name] = def
	}
	deliveredByResponses := make(map[string]bool)

	for _, entry := range req.Messages {
		role, blocks := DialogueOf(entry)
		if role == "" || len(blocks) == 0 {
			continue
		}
		total += 4
		for _, block := range blocks {
			switch block.Kind {
			case core.ContentBlockThinking:
				continue
			case core.ContentBlockText:
				total += EstimateTextTokens(block.Text)
			case core.ContentBlockToolCall:
				total += EstimateTextTokens(ids[block.CallID]) +
					EstimateTextTokens(block.Name) +
					EstimateTextTokens(block.Input) + 6
			case core.ContentBlockToolResult:
				total += EstimateTextTokens(ids[block.CallID]) + 6
				if req.Model.APIFormat == core.ProviderProtocolOpenAIResponses &&
					len(deferredByName) > 0 && block.Name == tools.ToolNameLoadTools {
					if block.Error == nil {
						for _, name := range block.LoadedTools {
							if def, ok := deferredByName[name]; ok {
								total += estimateToolDefinitionTokens(def)
								deliveredByResponses[name] = true
							}
						}
					}
					continue
				}
				if req.Model.APIFormat == core.ProviderProtocolAnthropicMessages &&
					block.Error == nil && len(block.LoadedTools) > 0 {
					refCount := 0
					for _, name := range block.LoadedTools {
						if _, ok := deferredByName[name]; ok {
							total += EstimateTextTokens(name) + 6
							refCount++
						}
					}
					if refCount > 0 {
						continue
					}
				}
				total += EstimateTextTokens(block.Text)
			case core.ContentBlockReasoningState:
				if req.Model.APIFormat == core.ProviderProtocolOpenAIChatCompletions {
					continue
				}
				if CanReplayReasoningState(req.Model, block.State) {
					total += EstimateTextTokens(string(block.State.Payload))
				}
			}
		}
	}

	switch req.Model.APIFormat {
	case core.ProviderProtocolAnthropicMessages:
		for _, def := range req.Tools {
			total += estimateToolDefinitionTokens(def)
		}
		for _, def := range req.DeferredTools {
			total += estimateToolDefinitionTokens(def) + 2
		}
	case core.ProviderProtocolOpenAIResponses:
		for _, def := range req.Tools {
			total += estimateToolDefinitionTokens(def)
		}
		loaded := make(map[string]bool, len(req.LoadedTools))
		for _, name := range req.LoadedTools {
			loaded[name] = true
		}
		for _, def := range req.DeferredTools {
			if loaded[def.Name] && !deliveredByResponses[def.Name] {
				total += estimateToolDefinitionTokens(def)
			}
		}
	default:
		for _, def := range ActiveTools(req) {
			total += estimateToolDefinitionTokens(def)
		}
	}

	if req.OutputSchema != nil {
		total += EstimateTextTokens(req.OutputSchema.Name) +
			EstimateTextTokens(string(req.OutputSchema.Schema)) + 8
	}
	return total
}

func estimateToolDefinitionTokens(def tools.ToolDefinition) int {
	return EstimateTextTokens(def.Name) +
		EstimateTextTokens(def.Description) +
		EstimateTextTokens(string(def.InputSchema)) + 8
}

// DecodeSchemaObject 将 JSON Schema 字节解码为顶层对象映射，拒绝 null 或非对象载荷。
func DecodeSchemaObject(raw json.RawMessage) (map[string]any, error) {
	var object map[string]any
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	if object == nil {
		return nil, fmt.Errorf("JSON schema must be an object")
	}
	return object, nil
}

// ValidateUsage 校验解码后的可选用量计数不包含负数；发现负数时记录脱敏日志并返回 false，防止写入存储边界触发损坏错。
func ValidateUsage(usage core.Usage, protocol core.ProviderProtocol) bool {
	for _, count := range []*int64{
		usage.InputTokens,
		usage.OutputTokens,
		usage.CacheReadInputTokens,
		usage.CacheCreationInputTokens,
	} {
		if count != nil && *count < 0 {
			slog.Warn("ignoring invalid model usage", "protocol", string(protocol), "reason", "negative_count")
			return false
		}
	}
	return true
}
