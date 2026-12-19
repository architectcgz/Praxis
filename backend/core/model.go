package core

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
)

// MaxReasoningStateBytes 限制单条协议级推理续传状态的原始字节上限。
const MaxReasoningStateBytes = 1024 * 1024

// Protocol 标识上游大模型服务商使用的 API 协议族。
type Protocol string

const (
	ProtocolOpenAIChat      Protocol = "openai_chat"
	ProtocolOpenAIResponses Protocol = "openai_responses"
	ProtocolAnthropic       Protocol = "anthropic"
)

// Valid 判断上游协议族是否受支持。
func (p Protocol) Valid() bool {
	switch p {
	case ProtocolOpenAIChat, ProtocolOpenAIResponses, ProtocolAnthropic:
		return true
	default:
		return false
	}
}

// ModelCapabilities 描述官方端点、中转站与国产模型兼容所需的协议级特性开关。
type ModelCapabilities struct {
	MaxTokensField     string `json:"maxTokensField,omitempty" yaml:"maxTokensField,omitempty"`
	PromptCache        *bool  `json:"promptCache,omitempty" yaml:"promptCache,omitempty"`
	StreamIncludeUsage *bool  `json:"streamIncludeUsage,omitempty" yaml:"streamIncludeUsage,omitempty"`
	StrictSchema       *bool  `json:"strictSchema,omitempty" yaml:"strictSchema,omitempty"`
	ReasoningFormat    string `json:"reasoningFormat,omitempty" yaml:"reasoningFormat,omitempty"`
	ThinkingMode       string `json:"thinkingMode,omitempty" yaml:"thinkingMode,omitempty"`
	StructuredOutput   string `json:"structuredOutput,omitempty" yaml:"structuredOutput,omitempty"`
}

// PromptCacheEnabled 返回 Prompt Cache 开关值；未显式配置时采用 fallback 默认值。
func (c ModelCapabilities) PromptCacheEnabled(fallback bool) bool {
	if c.PromptCache != nil {
		return *c.PromptCache
	}
	return fallback
}

// StreamIncludeUsageEnabled 返回流式用量回传开关值；未显式配置时采用 fallback 默认值。
func (c ModelCapabilities) StreamIncludeUsageEnabled(fallback bool) bool {
	if c.StreamIncludeUsage != nil {
		return *c.StreamIncludeUsage
	}
	return fallback
}

// StrictSchemaEnabled 返回严格 JSON Schema 开关值；未显式配置时采用 fallback 默认值。
func (c ModelCapabilities) StrictSchemaEnabled(fallback bool) bool {
	if c.StrictSchema != nil {
		return *c.StrictSchema
	}
	return fallback
}

// MergeCapabilities 将模型级特性覆盖合并到服务商级默认特性上，返回新的值副本。
func MergeCapabilities(base, override ModelCapabilities) ModelCapabilities {
	merged := base
	if override.MaxTokensField != "" {
		merged.MaxTokensField = override.MaxTokensField
	}
	if override.PromptCache != nil {
		merged.PromptCache = override.PromptCache
	}
	if override.StreamIncludeUsage != nil {
		merged.StreamIncludeUsage = override.StreamIncludeUsage
	}
	if override.StrictSchema != nil {
		merged.StrictSchema = override.StrictSchema
	}
	if override.ReasoningFormat != "" {
		merged.ReasoningFormat = override.ReasoningFormat
	}
	if override.ThinkingMode != "" {
		merged.ThinkingMode = override.ThinkingMode
	}
	if override.StructuredOutput != "" {
		merged.StructuredOutput = override.StructuredOutput
	}
	return merged
}

// ProviderConfig 保存配置加载边界已校验的服务商连接信息与凭据；APIKey 不参与 JSON 序列化。
type ProviderConfig struct {
	ID           string            `json:"id"`
	Name         string            `json:"name,omitempty"`
	Protocol     Protocol          `json:"protocol"`
	BaseURL      string            `json:"baseUrl"`
	APIKey       string            `json:"-"`
	Headers      map[string]string `json:"headers,omitempty"`
	Capabilities ModelCapabilities `json:"capabilities,omitzero"`
}

// ModelChoice 定位目录中的模型与可选推理档位。
type ModelChoice struct {
	ProviderID     string `json:"providerId"`
	ModelID        string `json:"modelId"`
	ReasoningLevel string `json:"reasoningLevel,omitempty"`
}

// Ref 返回 "providerId/modelId" 形式的短模型引用。
func (c ModelChoice) Ref() string {
	if c.ProviderID == "" || c.ModelID == "" {
		return ""
	}
	return c.ProviderID + "/" + c.ModelID
}

// ParseModelRef 解析 "providerId/modelId" 格式的模型引用字符串。
func ParseModelRef(ref string) (ModelChoice, error) {
	trimmed := strings.TrimSpace(ref)
	providerID, modelID, ok := strings.Cut(trimmed, "/")
	if !ok || strings.TrimSpace(providerID) == "" || strings.TrimSpace(modelID) == "" {
		return ModelChoice{}, NewError(
			ErrInvalidInput,
			"模型名称格式须为 provider/model。",
			fmt.Errorf("invalid model reference %q: expected provider/model", ref),
		)
	}
	return ModelChoice{
		ProviderID: strings.TrimSpace(providerID),
		ModelID:    strings.TrimSpace(modelID),
	}, nil
}

// ModelSpec 保存合并服务商参数后的只读模型规格，单次运行期间冻结不变。
type ModelSpec struct {
	ProviderID            string            `json:"providerId"`
	ModelID               string            `json:"modelId"`
	Name                  string            `json:"name,omitempty"`
	Protocol              Protocol          `json:"protocol"`
	BaseURL               string            `json:"baseUrl"`
	Headers               map[string]string `json:"headers,omitempty"`
	ContextWindow         int               `json:"contextWindow"`
	MaxOutputTokens       int               `json:"maxOutputTokens"`
	ReasoningLevels       []string          `json:"reasoningLevels,omitempty"`
	DefaultReasoningLevel string            `json:"defaultReasoningLevel,omitempty"`
	ReasoningLevel        string            `json:"reasoningLevel,omitempty"`
	Capabilities          ModelCapabilities `json:"capabilities,omitzero"`
}

// Ref 返回该模型规格对应的 "providerId/modelId" 标识。
func (s ModelSpec) Ref() string {
	return s.ProviderID + "/" + s.ModelID
}

// Choice 返回当前模型规格对应的完整选择坐标。
func (s ModelSpec) Choice() ModelChoice {
	return ModelChoice{
		ProviderID:     s.ProviderID,
		ModelID:        s.ModelID,
		ReasoningLevel: s.ReasoningLevel,
	}
}

// ModelCatalog 保存加载期冻结的不可变服务商与模型目录，供运行期无锁读取。
type ModelCatalog struct {
	providers     map[string]ProviderConfig
	specs         []ModelSpec
	byChoice      map[ModelChoice]ModelSpec
	defaultChoice ModelChoice
}

// NewModelCatalog 按已校验的服务商与模型列表构造不可变目录，并预展开全部推理档位索引。
func NewModelCatalog(
	providers []ProviderConfig,
	specs []ModelSpec,
	defaultChoice ModelChoice,
) *ModelCatalog {
	providerMap := make(map[string]ProviderConfig, len(providers))
	for _, p := range providers {
		cloned := p
		if len(p.Headers) > 0 {
			cloned.Headers = maps.Clone(p.Headers)
		}
		providerMap[p.ID] = cloned
	}

	clonedSpecs := make([]ModelSpec, 0, len(specs))
	byChoice := make(map[ModelChoice]ModelSpec, len(specs)*2)
	for _, spec := range specs {
		item := spec
		item.ReasoningLevel = spec.DefaultReasoningLevel
		if len(spec.Headers) > 0 {
			item.Headers = maps.Clone(spec.Headers)
		}
		if len(spec.ReasoningLevels) > 0 {
			item.ReasoningLevels = slices.Clone(spec.ReasoningLevels)
		}
		clonedSpecs = append(clonedSpecs, item)

		baseKey := ModelChoice{
			ProviderID: item.ProviderID,
			ModelID:    item.ModelID,
		}
		byChoice[baseKey] = item
		for _, level := range item.ReasoningLevels {
			levelKey := ModelChoice{
				ProviderID:     item.ProviderID,
				ModelID:        item.ModelID,
				ReasoningLevel: level,
			}
			levelSpec := item
			levelSpec.ReasoningLevel = level
			byChoice[levelKey] = levelSpec
		}
	}

	return &ModelCatalog{
		providers:     providerMap,
		specs:         clonedSpecs,
		byChoice:      byChoice,
		defaultChoice: defaultChoice,
	}
}

// List 返回全部只读模型规格列表；调用方不得原地修改返回值。
func (c *ModelCatalog) List() []ModelSpec {
	if c == nil {
		return nil
	}
	return c.specs
}

// DefaultChoice 返回目录默认模型选择坐标；空目录返回零值。
func (c *ModelCatalog) DefaultChoice() ModelChoice {
	if c == nil {
		return ModelChoice{}
	}
	return c.defaultChoice
}

// Default 返回全局默认模型规格；目录为空时返回 (零值, false)。
func (c *ModelCatalog) Default() (ModelSpec, bool) {
	if c == nil || c.defaultChoice.ProviderID == "" {
		return ModelSpec{}, false
	}
	spec, ok := c.byChoice[c.defaultChoice]
	return spec, ok
}

// Provider 按服务商 ID 查询只读服务商配置。
func (c *ModelCatalog) Provider(id string) (ProviderConfig, bool) {
	if c == nil {
		return ProviderConfig{}, false
	}
	p, ok := c.providers[id]
	return p, ok
}

// ProviderAPIKey 返回指定服务商的 API Key；未配置时返回空字符串。
func (c *ModelCatalog) ProviderAPIKey(id string) string {
	if c == nil {
		return ""
	}
	return c.providers[id].APIKey
}

// Resolve 按 ModelChoice 解析冻结模型规格；未配置时返回 ErrNotFound。
func (c *ModelCatalog) Resolve(choice ModelChoice) (ModelSpec, error) {
	if c != nil {
		if spec, ok := c.byChoice[choice]; ok {
			return spec, nil
		}
	}
	return ModelSpec{}, NewError(
		ErrNotFound,
		fmt.Sprintf("未配置模型 %s/%s。", choice.ProviderID, choice.ModelID),
		fmt.Errorf(
			"model %q for provider %q (reasoning=%q) is not configured",
			choice.ModelID,
			choice.ProviderID,
			choice.ReasoningLevel,
		),
	)
}

// ResolveRef 解析 "provider/model" 引用与可选推理档位；ref 为空时回退至默认模型。
func (c *ModelCatalog) ResolveRef(ref, reasoningLevel string) (ModelSpec, error) {
	trimmed := strings.TrimSpace(ref)
	if trimmed == "" {
		if c == nil || c.defaultChoice.ProviderID == "" {
			return ModelSpec{}, NewError(
				ErrNotFound,
				"尚未配置默认模型，请先在 config.yaml 中添加模型配置。",
				fmt.Errorf("default model is not configured"),
			)
		}
		choice := c.defaultChoice
		if level := strings.TrimSpace(reasoningLevel); level != "" {
			choice.ReasoningLevel = level
		}
		return c.Resolve(choice)
	}
	choice, err := ParseModelRef(trimmed)
	if err != nil {
		return ModelSpec{}, err
	}
	choice.ReasoningLevel = strings.TrimSpace(reasoningLevel)
	return c.Resolve(choice)
}

// Usage 记录单次模型请求或运行汇总的 token 用量；nil 表示未上报，&0 表示明确零值。
type Usage struct {
	Input      *int64 `json:"in,omitempty"`
	Output     *int64 `json:"out,omitempty"`
	CacheRead  *int64 `json:"cacheRead,omitempty"`
	CacheWrite *int64 `json:"cacheWrite,omitempty"`
	Reasoning  *int64 `json:"reasoning,omitempty"`
}

// HasUsage 判断是否至少包含一项上报的 token 统计。
func (u Usage) HasUsage() bool {
	return u.Input != nil ||
		u.Output != nil ||
		u.CacheRead != nil ||
		u.CacheWrite != nil ||
		u.Reasoning != nil
}

// Add 将两份 token 用量按已上报分项累加，返回新的汇总值。
func (u Usage) Add(other Usage) Usage {
	return Usage{
		Input:      addOptInt64(u.Input, other.Input),
		Output:     addOptInt64(u.Output, other.Output),
		CacheRead:  addOptInt64(u.CacheRead, other.CacheRead),
		CacheWrite: addOptInt64(u.CacheWrite, other.CacheWrite),
		Reasoning:  addOptInt64(u.Reasoning, other.Reasoning),
	}
}

func addOptInt64(a, b *int64) *int64 {
	if a == nil && b == nil {
		return nil
	}
	var sum int64
	if a != nil {
		sum += *a
	}
	if b != nil {
		sum += *b
	}
	return &sum
}

// Timings 记录单次模型调用的首字延迟与总耗时（毫秒）。
type Timings struct {
	TTFTMS  int64 `json:"ttftMs,omitempty"`
	TotalMS int64 `json:"totalMs,omitempty"`
}

// ToolDefinition 是协议中立的模型可见工具定义，构造后只读共享。
type ToolDefinition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
	ReadOnly    bool            `json:"readOnly,omitempty"`
}
