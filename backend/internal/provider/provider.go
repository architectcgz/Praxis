// Package provider 定义统一模型协议接口、请求响应契约、协议路由器、共享 HTTP 传输与流驱动原语。
package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"regexp"
	"strings"
	"unicode/utf8"

	"praxis/core"
)

// ToolCall 表示模型返回的单条协议中立工具调用声明。
type ToolCall struct {
	ID   string
	Name string
	// Arguments 保留模型返回的参数 JSON 原文，由工具准备边界校验合法性。
	Arguments string
}

// OutputSchema 定义结构化 JSON 输出的 Schema 名称、原始字节与预解码对象。
type OutputSchema struct {
	Name         string
	Schema       json.RawMessage
	SchemaObject map[string]any
}

// Message 表示发送给上游模型协议层的单条对话消息。
type Message struct {
	Role           core.MessageRole
	Blocks         []core.ContentBlock
	ReasoningState *core.ReasoningState
}

// Request 是发送给 Provider 的协议中立单次模型请求，工具列表扁平且单次运行期间冻结不变。
type Request struct {
	// PromptCacheKey 用于同房间、同智能体多轮请求的 Prompt Cache 路由，留空时不发送。
	PromptCacheKey string
	Model          core.ModelSpec
	SystemPrompt   string
	Messages       []Message
	Tools          []core.ToolDefinition
	OutputSchema   *OutputSchema
}

// Response 是非流式 Complete 返回的完整协议中立模型响应，与流式组装结果语义一致。
type Response struct {
	Blocks         []core.ContentBlock
	Text           string
	ToolCalls      []ToolCall
	ReasoningState *core.ReasoningState
	StopReason     StopReason
	Usage          core.Usage
}

// StreamEventKind 标识上游 SSE 流解码后的统一流事件类型。
type StreamEventKind string

const (
	StreamTextDelta      StreamEventKind = "text_delta"
	StreamThinkingDelta  StreamEventKind = "thinking_delta"
	StreamToolCall       StreamEventKind = "tool_call"
	StreamReasoningState StreamEventKind = "reasoning_state"
	StreamUsage          StreamEventKind = "usage"
	StreamComplete       StreamEventKind = "complete"
	StreamError          StreamEventKind = "error"
)

// StopReason 标识统一归一化后的模型停止原因，核心终态与 core.Stop* 保持同值。
type StopReason string

const (
	StopEndTurn   StopReason = core.StopEndTurn
	StopToolCalls StopReason = core.StopToolCalls
	StopMaxTokens StopReason = core.StopMaxTokens
	StopSequence  StopReason = core.StopSequence
	StopFiltered  StopReason = "content_filter"
	StopRefused   StopReason = "refusal"
	StopPaused    StopReason = "pause_turn"
	StopUnknown   StopReason = "unknown"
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
	// OutputIndex 保存上游协议内容块的原始序号，供流式消费方保序组装。
	OutputIndex *int
}

// Provider 定义模型协议统一抽象接口，每次 Complete 或 Stream 严格只发起一次上游 HTTP 请求。
type Provider interface {
	Complete(ctx context.Context, req Request) (Response, error)
	Stream(ctx context.Context, req Request) (<-chan StreamEvent, error)
}

// EndpointConfig 保存路由至具体协议适配器时注入的端点地址、API 凭据与额外请求头。
type EndpointConfig struct {
	BaseURL string
	APIKey  string
	Headers map[string]string
}

// Factory 按已解析的端点凭据与共享 HTTP 客户端构造具体协议适配器。
type Factory func(cfg EndpointConfig, client *HTTPClient) Provider

// Credentials 提供按服务商 ID 读取 API Key 的最小凭据接口，*core.ModelCatalog 天然实现本接口。
type Credentials interface {
	ProviderAPIKey(providerID string) string
}

// CredentialsFunc 允许以函数适配动态配置容器（如热重载后的 ModelCatalog）。
type CredentialsFunc func(providerID string) string

// ProviderAPIKey 实现 Credentials 接口。
func (f CredentialsFunc) ProviderAPIKey(providerID string) string {
	return f(providerID)
}

// Router 无状态并发安全地按协议分派 Complete 与 Stream 请求，仅在请求边界注入凭据与头信息。
type Router struct {
	credentials Credentials
	client      *HTTPClient
	factories   map[core.Protocol]Factory
}

// NewRouter 构造无状态模型协议路由器；factories 映射每种受支持协议到对应适配器构造器。
func NewRouter(
	credentials Credentials,
	client *HTTPClient,
	factories map[core.Protocol]Factory,
) *Router {
	return &Router{
		credentials: credentials,
		client:      client,
		factories:   maps.Clone(factories),
	}
}

var _ Provider = (*Router)(nil)

// Complete 按目标模型协议路由并执行单次非流式 JSON 请求。
func (r *Router) Complete(ctx context.Context, req Request) (Response, error) {
	adapter, err := r.resolve(req.Model)
	if err != nil {
		return Response{}, err
	}
	return adapter.Complete(ctx, req)
}

// Stream 按目标模型协议路由并执行单次流式 SSE 请求。
func (r *Router) Stream(ctx context.Context, req Request) (<-chan StreamEvent, error) {
	adapter, err := r.resolve(req.Model)
	if err != nil {
		return nil, err
	}
	return adapter.Stream(ctx, req)
}

func (r *Router) resolve(target core.ModelSpec) (Provider, error) {
	if r == nil || r.credentials == nil {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"模型凭据未初始化，请检查配置。",
			fmt.Errorf("provider credentials store is not configured"),
		)
	}
	apiKey := r.credentials.ProviderAPIKey(target.ProviderID)
	if apiKey == "" {
		return nil, core.NewError(
			core.ErrUnauthorized,
			fmt.Sprintf("服务商 %s 未配置 API Key，请先在 secrets.env 或 config.yaml 中填写。", target.ProviderID),
			fmt.Errorf("API key is not configured for provider %q", target.ProviderID),
		)
	}
	factory, ok := r.factories[target.Protocol]
	if !ok || factory == nil {
		return nil, ContractError(fmt.Errorf("unsupported model protocol %q", target.Protocol))
	}
	return factory(
		EndpointConfig{
			BaseURL: target.BaseURL,
			APIKey:  apiKey,
			Headers: target.Headers,
		},
		r.client,
	), nil
}

// NormalizeBaseURL 对 OpenAI 协议族执行路径感知基址规范化：
// 去除多余尾部斜杠；仅当路径为空或 "/" 时补齐 "/v1/"，其余带自定义版本前缀（如 /v4、/api/paas/v4）原样保留并补齐尾斜杠。
func NormalizeBaseURL(raw string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(raw), "/")
	if trimmed == "" {
		return ""
	}
	parsed, err := url.Parse(trimmed)
	if err != nil {
		return trimmed + "/"
	}
	if parsed.Path == "" || parsed.Path == "/" {
		parsed.Path = "/v1/"
		return parsed.String()
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/") + "/"
	return parsed.String()
}

// CanReplayReasoningState 判断推理续传状态来源是否与目标服务商、协议及模型完全匹配且载荷在上限内。
func CanReplayReasoningState(target core.ModelSpec, state *core.ReasoningState) bool {
	return state != nil &&
		state.ProviderID == target.ProviderID &&
		state.Protocol == target.Protocol &&
		state.ModelID == target.ModelID &&
		len(state.Payload) > 0 &&
		len(state.Payload) <= core.MaxReasoningStateBytes
}

var portableToolCallID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)

// NormalizeToolCallIDs 为单次模型请求建立确定性的 tool_call_id 规范化映射，不修改原始消息切片。
// 满足 1..40 字节 ASCII 字母/数字/下划线/连字符的 ID 原样保留，其余映射为无碰撞的 call_<n>。
func NormalizeToolCallIDs(messages []Message) map[string]string {
	ids := make(map[string]string)
	used := make(map[string]bool)
	for _, msg := range messages {
		for _, block := range msg.Blocks {
			if callID, ok := blockToolCallID(block); ok {
				ids[callID] = callID
				used[callID] = true
			}
		}
	}
	sequence := 1
	for _, msg := range messages {
		for _, block := range msg.Blocks {
			callID, ok := blockToolCallID(block)
			if !ok {
				continue
			}
			if ids[callID] != callID || portableToolCallID.MatchString(callID) {
				continue
			}
			for {
				encoded := fmt.Sprintf("call_%d", sequence)
				sequence++
				if used[encoded] {
					continue
				}
				ids[callID] = encoded
				used[encoded] = true
				break
			}
		}
	}
	return ids
}

func blockToolCallID(block core.ContentBlock) (string, bool) {
	switch block.Kind {
	case core.BlockToolCall, core.BlockToolResult:
		return block.ToolCallID, true
	default:
		return "", false
	}
}

// DecodeSchemaObject 将工具定义的原始 JSON Schema 解码为对象映射，异常或空值时回退为空对象 Schema。
func DecodeSchemaObject(raw json.RawMessage) map[string]any {
	if len(raw) > 0 {
		var obj map[string]any
		if err := json.Unmarshal(raw, &obj); err == nil && obj != nil {
			return obj
		}
	}
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

// EstimateTextTokens 按字符类别估算文本 Token 数：
// ASCII 字母/空格/制表符每 4 字符计 1 token，其他 ASCII 每 2 字符计 1 token，非 ASCII（含中日韩）约 1.2 tokens/rune。
func EstimateTextTokens(text string) int {
	asciiWord, asciiSymbol, nonASCII := 0, 0, 0
	for _, value := range text {
		switch {
		case 'a' <= value && value <= 'z',
			'A' <= value && value <= 'Z',
			value == ' ',
			value == '\t':
			asciiWord++
		case value < utf8.RuneSelf:
			asciiSymbol++
		default:
			nonASCII++
		}
	}
	return (asciiWord+3)/4 + (asciiSymbol+1)/2 + (nonASCII*6+4)/5
}

// EstimateTokens 按目标协议真实编码口径估算完整请求的输入 Token 体积。
func EstimateTokens(req Request) int {
	total := 0
	if req.SystemPrompt != "" {
		total += EstimateTextTokens(req.SystemPrompt) + 4
	}
	ids := NormalizeToolCallIDs(req.Messages)
	for _, msg := range req.Messages {
		if msg.Role == "" || len(msg.Blocks) == 0 {
			continue
		}
		total += 4
		for _, block := range msg.Blocks {
			switch block.Kind {
			case core.BlockThinking:
				continue
			case core.BlockText:
				total += EstimateTextTokens(block.Text)
			case core.BlockToolCall:
				total += EstimateTextTokens(ids[block.ToolCallID]) +
					EstimateTextTokens(block.ToolName) +
					EstimateTextTokens(string(block.ToolInput)) + 6
			case core.BlockToolResult:
				total += EstimateTextTokens(ids[block.ToolCallID]) +
					EstimateTextTokens(block.Text) + 6
			}
		}
		if CanReplayReasoningState(req.Model, msg.ReasoningState) {
			total += EstimateTextTokens(string(msg.ReasoningState.Payload))
		}
	}
	for _, def := range req.Tools {
		total += EstimateTextTokens(def.Name) +
			EstimateTextTokens(def.Description) +
			EstimateTextTokens(string(def.InputSchema)) + 8
	}
	if req.OutputSchema != nil {
		total += EstimateTextTokens(req.OutputSchema.Name) +
			EstimateTextTokens(string(req.OutputSchema.Schema)) + 8
	}
	return total
}

// ValidateUsage 校验解码后的可选用量计数不包含负数，避免污染统计记录。
func ValidateUsage(usage core.Usage, protocol core.Protocol) bool {
	for _, count := range []*int64{
		usage.Input,
		usage.Output,
		usage.CacheRead,
		usage.CacheWrite,
		usage.Reasoning,
	} {
		if count != nil && *count < 0 {
			slog.Warn(
				"ignoring invalid model usage",
				"protocol", string(protocol),
				"reason", "negative_count",
			)
			return false
		}
	}
	return true
}
