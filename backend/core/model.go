package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// MaxReasoningStateBytes 限制单条协议级推理续传状态的原始字节上限。
const MaxReasoningStateBytes = 1024 * 1024

// ProviderProtocol 标识模型服务商使用的上游 API 协议。
type ProviderProtocol string

const (
	ProviderProtocolAnthropicMessages     ProviderProtocol = "anthropic_messages"
	ProviderProtocolOpenAIResponses       ProviderProtocol = "openai_responses"
	ProviderProtocolOpenAIChatCompletions ProviderProtocol = "openai_chat_completions"
)

// Valid 判断上游模型 API 协议是否受支持。
func (p ProviderProtocol) Valid() bool {
	switch p {
	case ProviderProtocolAnthropicMessages,
		ProviderProtocolOpenAIResponses,
		ProviderProtocolOpenAIChatCompletions:
		return true
	default:
		return false
	}
}

// ModelThinking 保存模型的思考配置与禁用能力；推理档位由 ReasoningLevels 独立表达。
type ModelThinking struct {
	Mode             string `json:"mode,omitempty"`
	BudgetTokens     int    `json:"budgetTokens,omitzero"`
	SupportsDisabled bool   `json:"supportsDisabled,omitzero"`
}

// ModelChoice 定位目录中的模型与可选推理档位；推理档位留空表示使用模型默认档位。
type ModelChoice struct {
	ProviderID     string `json:"providerId"`
	ModelID        string `json:"modelId"`
	ReasoningLevel string `json:"reasoningLevel,omitempty"`
}

// ModelGroup 描述模型目录中的展示分组。
type ModelGroup struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

// ModelOption 是面向界面与宿主展示的只读模型目录选项。
type ModelOption struct {
	GroupID               string   `json:"groupId,omitempty"`
	ProviderID            string   `json:"providerId"`
	ModelID               string   `json:"modelId"`
	Label                 string   `json:"label"`
	ProviderName          string   `json:"providerName"`
	ReasoningLevels       []string `json:"reasoningLevels,omitempty"`
	DefaultReasoningLevel string   `json:"defaultReasoningLevel,omitempty"`
}

// DefaultChoice 返回该模型选项对应的默认模型选择坐标。
func (o ModelOption) DefaultChoice() ModelChoice {
	return ModelChoice{
		ProviderID:     o.ProviderID,
		ModelID:        o.ModelID,
		ReasoningLevel: o.DefaultReasoningLevel,
	}
}

// ModelConfig 保存启动期已校验的只读模型运行参数，单次 Run 期间保持不变。
type ModelConfig struct {
	ProviderID      string           `json:"providerId"`
	ModelID         string           `json:"modelId"`
	ReasoningLevel  string           `json:"reasoningLevel,omitempty"`
	ReasoningLevels []string         `json:"reasoningLevels,omitempty"`
	Thinking        ModelThinking    `json:"thinking,omitzero"`
	APIFormat       ProviderProtocol `json:"apiFormat"`
	ContextWindow   int              `json:"contextWindow"`
	MaxOutputTokens int              `json:"maxOutputTokens"`
	BaseURL         string           `json:"baseUrl"`
}

// Choice 返回当前模型配置对应的选择坐标。
func (c ModelConfig) Choice() ModelChoice {
	return ModelChoice{
		ProviderID:     c.ProviderID,
		ModelID:        c.ModelID,
		ReasoningLevel: c.ReasoningLevel,
	}
}

// CanReplayReasoningState 判断推理状态来源是否与目标 Provider、协议和模型完全一致。
func (c ModelConfig) CanReplayReasoningState(state *ReasoningState) bool {
	return state != nil &&
		state.ProviderID == c.ProviderID &&
		state.Protocol == c.APIFormat &&
		state.ModelID == c.ModelID
}

// ModelCatalogEntry 保存一条已在配置加载边界校验并排序的模型目录项与运行配置。
type ModelCatalogEntry struct {
	Option ModelOption
	Config ModelConfig
}

// ModelCatalog 保存启动期加载完成的只读模型分组目录，不含凭据与 I/O 能力。
type ModelCatalog struct {
	groups       []ModelGroup
	options      []ModelOption
	models       map[ModelChoice]ModelConfig
	defaultModel ModelOption
}

// NewModelCatalog 按已校验分组与条目构造不可变模型目录，并在加载期展开全部推理档位索引。
func NewModelCatalog(
	groups []ModelGroup,
	entries []ModelCatalogEntry,
	defaultModel ModelOption,
) *ModelCatalog {
	catalog := &ModelCatalog{
		groups:       groups,
		options:      make([]ModelOption, 0, len(entries)),
		models:       make(map[ModelChoice]ModelConfig, len(entries)),
		defaultModel: defaultModel,
	}
	for _, entry := range entries {
		config := entry.Config
		// 空推理档位定位默认配置，显式档位在构建期展开，查询不修改任何参数。
		key := ModelChoice{
			ProviderID: config.ProviderID,
			ModelID:    config.ModelID,
		}
		catalog.models[key] = config
		for _, level := range config.ReasoningLevels {
			levelKey := ModelChoice{
				ProviderID:     config.ProviderID,
				ModelID:        config.ModelID,
				ReasoningLevel: level,
			}
			levelConfig := config
			levelConfig.ReasoningLevel = level
			catalog.models[levelKey] = levelConfig
		}
		catalog.options = append(catalog.options, entry.Option)
	}
	return catalog
}

// Groups 返回只读模型分组切片；目录为空时返回 nil。
func (c *ModelCatalog) Groups() []ModelGroup {
	if c == nil {
		return nil
	}
	return c.groups
}

// ListModels 返回只读模型选项切片；调用方不得原地修改返回值。
func (c *ModelCatalog) ListModels() []ModelOption {
	if c == nil {
		return nil
	}
	return c.options
}

// DefaultModel 返回全局默认模型选项；空目录返回零值。
func (c *ModelCatalog) DefaultModel() ModelOption {
	if c == nil {
		return ModelOption{}
	}
	return c.defaultModel
}

// Get 按选择坐标查询冻结模型配置；不存在时返回 model.not_configured 错误。
func (c *ModelCatalog) Get(choice ModelChoice) (ModelConfig, error) {
	if c != nil {
		if config, ok := c.models[choice]; ok {
			return config, nil
		}
	}
	params := map[string]any{}
	if choice.ProviderID != "" {
		params[ErrParamProviderID] = choice.ProviderID
	}
	if choice.ModelID != "" {
		params[ErrParamModelID] = choice.ModelID
	}
	return ModelConfig{}, NewError(
		ErrModelNotConfigured,
		params,
		fmt.Errorf(
			"model %q for provider %q with reasoning level %q is not configured",
			choice.ModelID,
			choice.ProviderID,
			choice.ReasoningLevel,
		),
	)
}

// ReasoningState 保存协议级推理续传状态，仅在同源 Provider、协议与模型间原样回传。
type ReasoningState struct {
	ProviderID string           `json:"providerId"`
	Protocol   ProviderProtocol `json:"protocol"`
	ModelID    string           `json:"modelId"`
	Payload    json.RawMessage  `json:"payload"`
}

// Validate 检查推理续传状态的边界完整性（来源标识、受支持协议与非空限长 JSON 载荷）。
func (s ReasoningState) Validate() error {
	if s.ProviderID == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "reasoningState.providerId", ErrParamReason: "invalid"},
			errors.New("reasoning state providerId is required"),
		)
	}
	if !s.Protocol.Valid() {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "reasoningState.protocol", ErrParamReason: "invalid"},
			errors.New("reasoning state protocol is invalid"),
		)
	}
	if s.ModelID == "" {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "reasoningState.modelId", ErrParamReason: "invalid"},
			errors.New("reasoning state modelId is required"),
		)
	}
	if len(s.Payload) == 0 || len(s.Payload) > MaxReasoningStateBytes || !json.Valid(s.Payload) {
		return NewError(
			ErrInvalidValue,
			map[string]any{ErrParamField: "reasoningState.payload", ErrParamReason: "invalid"},
			errors.New("reasoning state payload must be valid non-empty json within size limit"),
		)
	}
	return nil
}

// Usage 记录单次模型请求的已知 token 用量；nil 表示上游未上报，&0 表示明确零值。
type Usage struct {
	InputTokens              *int64 `json:"inputTokens,omitempty"`
	OutputTokens             *int64 `json:"outputTokens,omitempty"`
	CacheReadInputTokens     *int64 `json:"cacheReadInputTokens,omitempty"`
	CacheCreationInputTokens *int64 `json:"cacheCreationInputTokens,omitempty"`
}

// Reported 判断本次模型请求是否至少上报了任意一个 token 分项。
func (u Usage) Reported() bool {
	return u.InputTokens != nil ||
		u.OutputTokens != nil ||
		u.CacheReadInputTokens != nil ||
		u.CacheCreationInputTokens != nil
}

// Timing 是一次模型请求或工具执行的只读耗时快照；发布后严禁原地修改。
type Timing struct {
	StartedAt       time.Time `json:"startedAt"`
	FinishedAt      time.Time `json:"finishedAt,omitzero"`
	DurationMS      int64     `json:"durationMs,omitempty"`
	FirstResponseMS int64     `json:"firstResponseMs,omitempty"`
}
