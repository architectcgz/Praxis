package config

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"praxis/core"
)

const (
	credentialTypeAPIKey = "api_key"
	maxConfigIDLen       = 128
)

// Credentials 保存启动期加载完成的只读 Provider 凭据，仅支持按 providerID 查询，不暴露全量遍历。
type Credentials struct {
	keys map[string]string
}

// ProviderKey 返回指定 Provider 的 API Key；未配置时返回空字符串。
func (c Credentials) ProviderKey(providerID string) string {
	return c.keys[providerID]
}

type modelGroupFile struct {
	ID          string `json:"id"`
	DisplayName string `json:"displayName"`
}

type modelFile struct {
	ID                    string                `json:"id"`
	DisplayName           string                `json:"displayName"`
	GroupID               string                `json:"groupId,omitempty"`
	APIFormat             core.ProviderProtocol `json:"apiFormat"`
	ContextWindow         int                   `json:"contextWindow"`
	MaxOutputTokens       int                   `json:"maxOutputTokens"`
	ReasoningLevels       []string              `json:"reasoningLevels,omitempty"`
	DefaultReasoningLevel string                `json:"defaultReasoningLevel,omitempty"`
	Thinking              core.ModelThinking    `json:"thinking,omitzero"`
}

type modelProviderFile struct {
	ID          string      `json:"id"`
	DisplayName string      `json:"displayName"`
	BaseURL     string      `json:"baseUrl"`
	Models      []modelFile `json:"models"`
}

type modelReferenceFile struct {
	ProviderID string `json:"providerId"`
	ModelID    string `json:"modelId"`
}

type modelsDocument struct {
	Groups       []modelGroupFile    `json:"groups"`
	Providers    []modelProviderFile `json:"providers"`
	DefaultModel *modelReferenceFile `json:"defaultModel,omitempty"`
}

type authEntryFile struct {
	Type string `json:"type"`
	Key  string `json:"key"`
}

type parsedModelCatalog struct {
	catalog     *core.ModelCatalog
	providerIDs map[string]struct{}
}

// loadModels 只读解析并校验 models.json 与 auth.json，返回不可变模型目录与只读凭据容器。
func loadModels(ctx context.Context, modelsPath, authPath string) (*core.ModelCatalog, Credentials, error) {
	parsed, err := loadJSONFile(ctx, modelsPath, buildModelCatalog)
	if err != nil {
		return nil, Credentials{}, err
	}
	credentials, err := loadJSONFile(ctx, authPath, func(raw map[string]json.RawMessage) (Credentials, *configFieldError) {
		return buildCredentials(raw, parsed.providerIDs)
	})
	if err != nil {
		return nil, Credentials{}, err
	}
	return parsed.catalog, credentials, nil
}

func buildModelCatalog(doc modelsDocument) (parsedModelCatalog, *configFieldError) {
	groups, groupOrder, fieldErr := validateModelGroups(doc.Groups)
	if fieldErr != nil {
		return parsedModelCatalog{}, fieldErr
	}

	var defaultProviderID, defaultModelID string
	if doc.DefaultModel != nil {
		defaultProviderID = strings.TrimSpace(doc.DefaultModel.ProviderID)
		defaultModelID = strings.TrimSpace(doc.DefaultModel.ModelID)
	}

	providerIDs := make(map[string]struct{}, len(doc.Providers))
	entries := make([]core.ModelCatalogEntry, 0)
	var defaultOption core.ModelOption
	defaultMatched := false

	for _, provider := range doc.Providers {
		if !validConfigID(provider.ID) {
			return parsedModelCatalog{}, invalidField(
				"providers.id",
				"invalid_id",
				fmt.Errorf("models config: invalid provider id %q", provider.ID),
			)
		}
		if _, exists := providerIDs[provider.ID]; exists {
			return parsedModelCatalog{}, invalidField(
				"providers.id",
				"duplicate",
				fmt.Errorf("models config: duplicate provider id %q", provider.ID),
			)
		}
		providerIDs[provider.ID] = struct{}{}

		providerName, fieldErr := normalizeDisplayName("providers.displayName", provider.DisplayName)
		if fieldErr != nil {
			return parsedModelCatalog{}, fieldErr
		}
		baseURL, fieldErr := normalizeBaseURL(provider.ID, provider.BaseURL)
		if fieldErr != nil {
			return parsedModelCatalog{}, fieldErr
		}

		modelsSeen := make(map[string]struct{}, len(provider.Models))
		for _, item := range provider.Models {
			entry, fieldErr := validateModelEntry(
				provider.ID,
				providerName,
				baseURL,
				item,
				groupOrder,
				modelsSeen,
			)
			if fieldErr != nil {
				return parsedModelCatalog{}, fieldErr
			}
			// 未指定 defaultModel 时按文件顺序取首个可用模型，不受分组排序影响。
			if doc.DefaultModel == nil && len(entries) == 0 {
				defaultOption = entry.Option
			}
			if doc.DefaultModel != nil &&
				defaultProviderID == provider.ID &&
				defaultModelID == entry.Option.ModelID {
				defaultOption = entry.Option
				defaultMatched = true
			}
			entries = append(entries, entry)
		}
	}

	if doc.DefaultModel != nil && !defaultMatched {
		return parsedModelCatalog{}, invalidField(
			"defaultModel",
			"unknown_model",
			fmt.Errorf(
				"models config: defaultModel references unknown model %q for provider %q",
				defaultModelID,
				defaultProviderID,
			),
		)
	}

	orderCatalogEntries(entries, groupOrder, len(groups))
	return parsedModelCatalog{
		catalog:     core.NewModelCatalog(groups, entries, defaultOption),
		providerIDs: providerIDs,
	}, nil
}

func validateModelGroups(raw []modelGroupFile) ([]core.ModelGroup, map[string]int, *configFieldError) {
	groups := make([]core.ModelGroup, 0, len(raw))
	order := make(map[string]int, len(raw))
	for _, item := range raw {
		if !validConfigID(item.ID) {
			return nil, nil, invalidField(
				"groups.id",
				"invalid_id",
				fmt.Errorf("models config: invalid group id %q", item.ID),
			)
		}
		if _, exists := order[item.ID]; exists {
			return nil, nil, invalidField(
				"groups.id",
				"duplicate",
				fmt.Errorf("models config: duplicate group id %q", item.ID),
			)
		}
		displayName, fieldErr := normalizeDisplayName("groups.displayName", item.DisplayName)
		if fieldErr != nil {
			return nil, nil, fieldErr
		}
		order[item.ID] = len(groups)
		groups = append(groups, core.ModelGroup{
			ID:          item.ID,
			DisplayName: displayName,
		})
	}
	return groups, order, nil
}

func validateModelEntry(
	providerID string,
	providerName string,
	baseURL string,
	item modelFile,
	groupOrder map[string]int,
	modelsSeen map[string]struct{},
) (core.ModelCatalogEntry, *configFieldError) {
	modelID := strings.TrimSpace(item.ID)
	if modelID == "" {
		return core.ModelCatalogEntry{}, invalidField(
			"models.id",
			"required",
			fmt.Errorf("models config: provider %q model id is required", providerID),
		)
	}
	if strings.ContainsFunc(modelID, unicode.IsControl) {
		return core.ModelCatalogEntry{}, invalidField(
			"models.id",
			"invalid",
			fmt.Errorf("models config: provider %q model id %q is invalid", providerID, modelID),
		)
	}
	if _, exists := modelsSeen[modelID]; exists {
		return core.ModelCatalogEntry{}, invalidField(
			"models.id",
			"duplicate",
			fmt.Errorf("models config: duplicate model %q for provider %q", modelID, providerID),
		)
	}
	modelsSeen[modelID] = struct{}{}

	displayName, fieldErr := normalizeDisplayName("models.displayName", item.DisplayName)
	if fieldErr != nil {
		return core.ModelCatalogEntry{}, fieldErr
	}
	if item.GroupID != "" {
		if _, exists := groupOrder[item.GroupID]; !exists {
			return core.ModelCatalogEntry{}, invalidField(
				"models.groupId",
				"unknown_group",
				fmt.Errorf(
					"models config: model %q for provider %q references unknown group %q",
					modelID,
					providerID,
					item.GroupID,
				),
			)
		}
	}
	if !item.APIFormat.Valid() {
		return core.ModelCatalogEntry{}, invalidField(
			"models.apiFormat",
			"unsupported_protocol",
			fmt.Errorf("models config: model %q has unsupported apiFormat %q", modelID, item.APIFormat),
		)
	}
	levels, defaultLevel, fieldErr := validateModelCapabilities(modelID, item)
	if fieldErr != nil {
		return core.ModelCatalogEntry{}, fieldErr
	}

	option := core.ModelOption{
		GroupID:               item.GroupID,
		ProviderID:            providerID,
		ModelID:               modelID,
		Label:                 displayName,
		ProviderName:          providerName,
		ReasoningLevels:       levels,
		DefaultReasoningLevel: defaultLevel,
	}
	cfg := core.ModelConfig{
		ProviderID:      providerID,
		ModelID:         modelID,
		ReasoningLevel:  defaultLevel,
		ReasoningLevels: levels,
		Thinking:        item.Thinking,
		APIFormat:       item.APIFormat,
		ContextWindow:   item.ContextWindow,
		MaxOutputTokens: item.MaxOutputTokens,
		BaseURL:         baseURL,
	}
	return core.ModelCatalogEntry{
		Option: option,
		Config: cfg,
	}, nil
}

func validateModelCapabilities(modelID string, item modelFile) ([]string, string, *configFieldError) {
	if item.ContextWindow <= 0 {
		return nil, "", invalidField(
			"models.contextWindow",
			"invalid_limits",
			fmt.Errorf("models config: model %q contextWindow must be positive", modelID),
		)
	}
	if item.MaxOutputTokens <= 0 || item.MaxOutputTokens >= item.ContextWindow {
		return nil, "", invalidField(
			"models.maxOutputTokens",
			"invalid_limits",
			fmt.Errorf(
				"models config: model %q maxOutputTokens must be positive and less than contextWindow",
				modelID,
			),
		)
	}
	if item.APIFormat != core.ProviderProtocolAnthropicMessages && item.Thinking != (core.ModelThinking{}) {
		return nil, "", invalidField(
			"models.thinking",
			"unsupported_thinking",
			fmt.Errorf("models config: model %q thinking requires anthropic_messages", modelID),
		)
	}
	switch item.Thinking.Mode {
	case "", "adaptive":
	case "enabled":
		if item.MaxOutputTokens <= 1024 {
			return nil, "", invalidField(
				"models.maxOutputTokens",
				"invalid_limits",
				fmt.Errorf(
					"models config: model %q enabled thinking requires maxOutputTokens > 1024",
					modelID,
				),
			)
		}
	default:
		return nil, "", invalidField(
			"models.thinking.mode",
			"unsupported_thinking",
			fmt.Errorf("models config: model %q has unsupported thinking mode %q", modelID, item.Thinking.Mode),
		)
	}
	return validateReasoningLevels(modelID, item)
}

func validateReasoningLevels(modelID string, item modelFile) ([]string, string, *configFieldError) {
	defaultLevel := strings.TrimSpace(item.DefaultReasoningLevel)
	if len(item.ReasoningLevels) == 0 {
		if defaultLevel != "" {
			return nil, "", invalidField(
				"models.defaultReasoningLevel",
				"unsupported_level",
				fmt.Errorf("models config: model %q defaultReasoningLevel requires reasoningLevels", modelID),
			)
		}
		return nil, "", nil
	}
	levels := make([]string, 0, len(item.ReasoningLevels))
	seen := make(map[string]struct{}, len(item.ReasoningLevels))
	for _, rawLevel := range item.ReasoningLevels {
		level := strings.TrimSpace(rawLevel)
		if level == "" || strings.ContainsFunc(level, unicode.IsControl) {
			return nil, "", invalidField(
				"models.reasoningLevels",
				"invalid",
				fmt.Errorf("models config: model %q contains invalid reasoning level", modelID),
			)
		}
		if _, exists := seen[level]; exists {
			return nil, "", invalidField(
				"models.reasoningLevels",
				"duplicate",
				fmt.Errorf("models config: model %q has duplicate reasoning level %q", modelID, level),
			)
		}
		seen[level] = struct{}{}
		if item.APIFormat == core.ProviderProtocolAnthropicMessages {
			if !isAnthropicEffortLevel(level) {
				return nil, "", invalidField(
					"models.reasoningLevels",
					"unsupported_level",
					fmt.Errorf("models config: model %q has unsupported Anthropic effort level %q", modelID, level),
				)
			}
			if level == "off" && !item.Thinking.SupportsDisabled {
				return nil, "", invalidField(
					"models.reasoningLevels",
					"unsupported_thinking",
					fmt.Errorf("models config: model %q off reasoning requires thinking.supportsDisabled", modelID),
				)
			}
		}
		levels = append(levels, level)
	}
	if !slices.Contains(levels, defaultLevel) {
		return nil, "", invalidField(
			"models.defaultReasoningLevel",
			"unsupported_level",
			fmt.Errorf(
				"models config: model %q defaultReasoningLevel %q is not in reasoningLevels",
				modelID,
				defaultLevel,
			),
		)
	}
	return levels, defaultLevel, nil
}

func isAnthropicEffortLevel(level string) bool {
	switch level {
	case "off", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

func normalizeBaseURL(providerID, raw string) (string, *configFieldError) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", invalidField(
			"providers.baseUrl",
			"required",
			fmt.Errorf("models config: provider %q baseUrl is required", providerID),
		)
	}
	if strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", invalidField(
			"providers.baseUrl",
			"invalid_url",
			fmt.Errorf("models config: provider %q baseUrl must not contain control characters", providerID),
		)
	}
	normalized := strings.TrimRight(trimmed, "/")
	parsed, err := url.Parse(normalized)
	if err != nil ||
		strings.ContainsAny(normalized, "?#") ||
		parsed.User != nil ||
		parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", invalidField(
			"providers.baseUrl",
			"invalid_url",
			fmt.Errorf(
				"models config: provider %q baseUrl must be an http/https URL without userinfo, query, or fragment",
				providerID,
			),
		)
	}
	return normalized, nil
}

func buildCredentials(
	raw map[string]json.RawMessage,
	configuredProviders map[string]struct{},
) (Credentials, *configFieldError) {
	keys := make(map[string]string, len(configuredProviders))
	// 仅对 models.json 实际配置的 providerID 按需解码校验，自动忽略 $schema 等未知键及未引用的旧 Provider。
	for _, providerID := range slices.Sorted(maps.Keys(configuredProviders)) {
		rawEntry, exists := raw[providerID]
		if !exists {
			continue
		}
		trimmed := bytes.TrimSpace(rawEntry)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return Credentials{}, invalidField(
				"",
				"invalid_type",
				fmt.Errorf("auth config: provider %q credential entry must be a JSON object", providerID),
			)
		}
		var entry authEntryFile
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			return Credentials{}, invalidField(
				"",
				"invalid_type",
				fmt.Errorf(
					"auth config: provider %q credential entry has unexpected JSON type: %w",
					providerID,
					err,
				),
			)
		}
		if entry.Type != credentialTypeAPIKey {
			return Credentials{}, invalidField(
				"type",
				"unsupported_credential_type",
				fmt.Errorf("auth config: provider %q has unsupported credential type %q", providerID, entry.Type),
			)
		}
		// API Key 原样保留不裁剪；仅拒绝空串、纯空白或含控制字符的无效密钥，且日志严禁输出密钥原文。
		if strings.TrimSpace(entry.Key) == "" {
			return Credentials{}, invalidField(
				"key",
				"required",
				fmt.Errorf("auth config: provider %q credential key is required", providerID),
			)
		}
		if strings.ContainsFunc(entry.Key, unicode.IsControl) {
			return Credentials{}, invalidField(
				"key",
				"invalid",
				fmt.Errorf(
					"auth config: provider %q credential key cannot contain control characters",
					providerID,
				),
			)
		}
		keys[providerID] = entry.Key
	}
	return Credentials{keys: keys}, nil
}

func orderCatalogEntries(entries []core.ModelCatalogEntry, groupOrder map[string]int, ungroupedOrder int) {
	rank := func(groupID string) int {
		if groupID == "" {
			return ungroupedOrder
		}
		return groupOrder[groupID]
	}
	slices.SortStableFunc(entries, func(left, right core.ModelCatalogEntry) int {
		if order := cmp.Compare(rank(left.Option.GroupID), rank(right.Option.GroupID)); order != 0 {
			return order
		}
		if order := strings.Compare(left.Option.Label, right.Option.Label); order != 0 {
			return order
		}
		if order := strings.Compare(left.Option.ProviderID, right.Option.ProviderID); order != 0 {
			return order
		}
		return strings.Compare(left.Option.ModelID, right.Option.ModelID)
	})
}

func normalizeDisplayName(field, raw string) (string, *configFieldError) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", invalidField(
			field,
			"required",
			fmt.Errorf("models config: %s is required", field),
		)
	}
	if strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", invalidField(
			field,
			"invalid",
			fmt.Errorf("models config: %s cannot contain control characters", field),
		)
	}
	return trimmed, nil
}

func validConfigID(id string) bool {
	if len(id) == 0 || len(id) > maxConfigIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '-' {
			return false
		}
	}
	return true
}
