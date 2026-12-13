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

// LoadModels 只读解析并校验 models.json 与 auth.json，返回不可变模型目录与只读凭据容器。
func LoadModels(ctx context.Context, root DataRoot) (*core.ModelCatalog, Credentials, error) {
	if err := contextError(ctx); err != nil {
		return nil, Credentials{}, err
	}
	modelsData, err := readConfigFile(root.ModelsFile)
	if err != nil {
		return nil, Credentials{}, err
	}
	var doc modelsDocument
	if err := decodeJSONObject(root.ModelsFile, modelsData, &doc); err != nil {
		return nil, Credentials{}, err
	}
	catalog, providerIDs, err := buildModelCatalog(root.ModelsFile, doc)
	if err != nil {
		return nil, Credentials{}, err
	}

	if err := contextError(ctx); err != nil {
		return nil, Credentials{}, err
	}
	authData, err := readConfigFile(root.AuthFile)
	if err != nil {
		return nil, Credentials{}, err
	}
	rawAuth := map[string]json.RawMessage{}
	if err := decodeJSONObject(root.AuthFile, authData, &rawAuth); err != nil {
		return nil, Credentials{}, err
	}
	credentials, err := buildCredentials(root.AuthFile, rawAuth, providerIDs)
	if err != nil {
		return nil, Credentials{}, err
	}
	return catalog, credentials, nil
}

func buildModelCatalog(path string, doc modelsDocument) (*core.ModelCatalog, map[string]struct{}, error) {
	groups, groupOrder, err := validateModelGroups(path, doc.Groups)
	if err != nil {
		return nil, nil, err
	}

	providerIDs := make(map[string]struct{}, len(doc.Providers))
	entries := make([]core.ModelCatalogEntry, 0)
	var defaultOption core.ModelOption
	defaultMatched := false

	for _, provider := range doc.Providers {
		if !validConfigID(provider.ID) {
			return nil, nil, invalidConfigError(
				path,
				"providers.id",
				"invalid_id",
				0,
				fmt.Errorf("models config: invalid provider id %q", provider.ID),
			)
		}
		if _, exists := providerIDs[provider.ID]; exists {
			return nil, nil, invalidConfigError(
				path,
				"providers.id",
				"duplicate",
				0,
				fmt.Errorf("models config: duplicate provider id %q", provider.ID),
			)
		}
		providerIDs[provider.ID] = struct{}{}

		providerName, err := normalizeDisplayName(path, "providers.displayName", provider.DisplayName)
		if err != nil {
			return nil, nil, err
		}
		if err := validateBaseURL(path, provider.ID, provider.BaseURL); err != nil {
			return nil, nil, err
		}

		modelsSeen := make(map[string]struct{}, len(provider.Models))
		for _, item := range provider.Models {
			entry, err := validateModelEntry(
				path,
				provider.ID,
				providerName,
				provider.BaseURL,
				item,
				groupOrder,
				modelsSeen,
			)
			if err != nil {
				return nil, nil, err
			}
			// 未指定 defaultModel 时按文件顺序取首个可用模型，不受分组排序影响。
			if doc.DefaultModel == nil && len(entries) == 0 {
				defaultOption = entry.Option
			}
			if doc.DefaultModel != nil &&
				doc.DefaultModel.ProviderID == provider.ID &&
				doc.DefaultModel.ModelID == item.ID {
				defaultOption = entry.Option
				defaultMatched = true
			}
			entries = append(entries, entry)
		}
	}

	if doc.DefaultModel != nil && !defaultMatched {
		return nil, nil, invalidConfigError(
			path,
			"defaultModel",
			"unknown_model",
			0,
			fmt.Errorf(
				"models config: defaultModel references unknown model %q for provider %q",
				doc.DefaultModel.ModelID,
				doc.DefaultModel.ProviderID,
			),
		)
	}

	orderCatalogEntries(entries, groupOrder, len(groups))
	return core.NewModelCatalog(groups, entries, defaultOption), providerIDs, nil
}

func validateModelGroups(path string, raw []modelGroupFile) ([]core.ModelGroup, map[string]int, error) {
	groups := make([]core.ModelGroup, 0, len(raw))
	order := make(map[string]int, len(raw))
	for _, item := range raw {
		if !validConfigID(item.ID) {
			return nil, nil, invalidConfigError(
				path,
				"groups.id",
				"invalid_id",
				0,
				fmt.Errorf("models config: invalid group id %q", item.ID),
			)
		}
		if _, exists := order[item.ID]; exists {
			return nil, nil, invalidConfigError(
				path,
				"groups.id",
				"duplicate",
				0,
				fmt.Errorf("models config: duplicate group id %q", item.ID),
			)
		}
		displayName, err := normalizeDisplayName(path, "groups.displayName", item.DisplayName)
		if err != nil {
			return nil, nil, err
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
	path string,
	providerID string,
	providerName string,
	baseURL string,
	item modelFile,
	groupOrder map[string]int,
	modelsSeen map[string]struct{},
) (core.ModelCatalogEntry, error) {
	if item.ID == "" {
		return core.ModelCatalogEntry{}, invalidConfigError(
			path,
			"models.id",
			"required",
			0,
			fmt.Errorf("models config: provider %q model id is required", providerID),
		)
	}
	if !noSurroundingWhitespace(item.ID) || strings.ContainsFunc(item.ID, unicode.IsControl) {
		return core.ModelCatalogEntry{}, invalidConfigError(
			path,
			"models.id",
			"invalid",
			0,
			fmt.Errorf("models config: provider %q model id %q is invalid", providerID, item.ID),
		)
	}
	if _, exists := modelsSeen[item.ID]; exists {
		return core.ModelCatalogEntry{}, invalidConfigError(
			path,
			"models.id",
			"duplicate",
			0,
			fmt.Errorf("models config: duplicate model %q for provider %q", item.ID, providerID),
		)
	}
	modelsSeen[item.ID] = struct{}{}

	displayName, err := normalizeDisplayName(path, "models.displayName", item.DisplayName)
	if err != nil {
		return core.ModelCatalogEntry{}, err
	}
	if item.GroupID != "" {
		if _, exists := groupOrder[item.GroupID]; !exists {
			return core.ModelCatalogEntry{}, invalidConfigError(
				path,
				"models.groupId",
				"unknown_group",
				0,
				fmt.Errorf(
					"models config: model %q for provider %q references unknown group %q",
					item.ID,
					providerID,
					item.GroupID,
				),
			)
		}
	}
	if !item.APIFormat.Valid() {
		return core.ModelCatalogEntry{}, invalidConfigError(
			path,
			"models.apiFormat",
			"unsupported_protocol",
			0,
			fmt.Errorf("models config: model %q has unsupported apiFormat %q", item.ID, item.APIFormat),
		)
	}
	if err := validateModelCapabilities(path, item); err != nil {
		return core.ModelCatalogEntry{}, err
	}

	option := core.ModelOption{
		GroupID:               item.GroupID,
		ProviderID:            providerID,
		ModelID:               item.ID,
		Label:                 displayName,
		ProviderName:          providerName,
		ReasoningLevels:       item.ReasoningLevels,
		DefaultReasoningLevel: item.DefaultReasoningLevel,
	}
	cfg := core.ModelConfig{
		ProviderID:      providerID,
		ModelID:         item.ID,
		ReasoningLevel:  item.DefaultReasoningLevel,
		ReasoningLevels: item.ReasoningLevels,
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

func validateModelCapabilities(path string, item modelFile) error {
	if item.ContextWindow <= 0 {
		return invalidConfigError(
			path,
			"models.contextWindow",
			"invalid_limits",
			0,
			fmt.Errorf("models config: model %q contextWindow must be positive", item.ID),
		)
	}
	if item.MaxOutputTokens <= 0 || item.MaxOutputTokens >= item.ContextWindow {
		return invalidConfigError(
			path,
			"models.maxOutputTokens",
			"invalid_limits",
			0,
			fmt.Errorf(
				"models config: model %q maxOutputTokens must be positive and less than contextWindow",
				item.ID,
			),
		)
	}
	if item.APIFormat != core.ProviderProtocolAnthropicMessages && item.Thinking != (core.ModelThinking{}) {
		return invalidConfigError(
			path,
			"models.thinking",
			"unsupported_thinking",
			0,
			fmt.Errorf("models config: model %q thinking requires anthropic_messages", item.ID),
		)
	}
	switch item.Thinking.Mode {
	case "", "adaptive":
	case "enabled":
		if item.MaxOutputTokens <= 1024 {
			return invalidConfigError(
				path,
				"models.maxOutputTokens",
				"invalid_limits",
				0,
				fmt.Errorf(
					"models config: model %q enabled thinking requires maxOutputTokens > 1024",
					item.ID,
				),
			)
		}
	default:
		return invalidConfigError(
			path,
			"models.thinking.mode",
			"unsupported_thinking",
			0,
			fmt.Errorf("models config: model %q has unsupported thinking mode %q", item.ID, item.Thinking.Mode),
		)
	}
	return validateReasoningLevels(path, item)
}

func validateReasoningLevels(path string, item modelFile) error {
	levels := item.ReasoningLevels
	if len(levels) == 0 {
		if item.DefaultReasoningLevel != "" {
			return invalidConfigError(
				path,
				"models.defaultReasoningLevel",
				"unsupported_level",
				0,
				fmt.Errorf("models config: model %q defaultReasoningLevel requires reasoningLevels", item.ID),
			)
		}
		return nil
	}
	seen := make(map[string]struct{}, len(levels))
	for _, level := range levels {
		if level == "" || !noSurroundingWhitespace(level) || strings.ContainsFunc(level, unicode.IsControl) {
			return invalidConfigError(
				path,
				"models.reasoningLevels",
				"invalid",
				0,
				fmt.Errorf("models config: model %q contains invalid reasoning level", item.ID),
			)
		}
		if _, exists := seen[level]; exists {
			return invalidConfigError(
				path,
				"models.reasoningLevels",
				"duplicate",
				0,
				fmt.Errorf("models config: model %q has duplicate reasoning level %q", item.ID, level),
			)
		}
		seen[level] = struct{}{}
		if item.APIFormat == core.ProviderProtocolAnthropicMessages {
			if !isAnthropicEffortLevel(level) {
				return invalidConfigError(
					path,
					"models.reasoningLevels",
					"unsupported_level",
					0,
					fmt.Errorf("models config: model %q has unsupported Anthropic effort level %q", item.ID, level),
				)
			}
			if level == "off" && !item.Thinking.SupportsDisabled {
				return invalidConfigError(
					path,
					"models.reasoningLevels",
					"unsupported_thinking",
					0,
					fmt.Errorf("models config: model %q off reasoning requires thinking.supportsDisabled", item.ID),
				)
			}
		}
	}
	if !slices.Contains(levels, item.DefaultReasoningLevel) {
		return invalidConfigError(
			path,
			"models.defaultReasoningLevel",
			"unsupported_level",
			0,
			fmt.Errorf(
				"models config: model %q defaultReasoningLevel %q is not in reasoningLevels",
				item.ID,
				item.DefaultReasoningLevel,
			),
		)
	}
	return nil
}

func isAnthropicEffortLevel(level string) bool {
	switch level {
	case "off", "low", "medium", "high", "xhigh", "max":
		return true
	default:
		return false
	}
}

func validateBaseURL(path, providerID, value string) error {
	if value == "" {
		return invalidConfigError(
			path,
			"providers.baseUrl",
			"required",
			0,
			fmt.Errorf("models config: provider %q baseUrl is required", providerID),
		)
	}
	if !noSurroundingWhitespace(value) || strings.HasSuffix(value, "/") {
		return invalidConfigError(
			path,
			"providers.baseUrl",
			"invalid_url",
			0,
			fmt.Errorf("models config: provider %q baseUrl must be normalized without trailing slash", providerID),
		)
	}
	parsed, err := url.Parse(value)
	if err != nil ||
		strings.ContainsAny(value, "?#") ||
		parsed.User != nil ||
		parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return invalidConfigError(
			path,
			"providers.baseUrl",
			"invalid_url",
			0,
			fmt.Errorf(
				"models config: provider %q baseUrl must be an http/https URL without userinfo, query, or fragment",
				providerID,
			),
		)
	}
	return nil
}

func buildCredentials(
	path string,
	raw map[string]json.RawMessage,
	configuredProviders map[string]struct{},
) (Credentials, error) {
	keys := make(map[string]string, len(configuredProviders))
	// 仅对 models.json 实际配置的 providerID 按需解码校验，自动忽略 $schema 等未知键及未引用的旧 Provider。
	for _, providerID := range slices.Sorted(maps.Keys(configuredProviders)) {
		rawEntry, exists := raw[providerID]
		if !exists {
			continue
		}
		trimmed := bytes.TrimSpace(rawEntry)
		if len(trimmed) == 0 || trimmed[0] != '{' {
			return Credentials{}, invalidConfigError(
				path,
				"",
				"invalid_type",
				0,
				fmt.Errorf("auth config: provider %q credential entry must be a JSON object", providerID),
			)
		}
		var entry authEntryFile
		if err := json.Unmarshal(trimmed, &entry); err != nil {
			return Credentials{}, invalidConfigError(
				path,
				"",
				"invalid_type",
				0,
				fmt.Errorf(
					"auth config: provider %q credential entry has unexpected JSON type: %w",
					providerID,
					err,
				),
			)
		}
		if entry.Type != credentialTypeAPIKey {
			return Credentials{}, invalidConfigError(
				path,
				"type",
				"unsupported_credential_type",
				0,
				fmt.Errorf("auth config: provider %q has unsupported credential type %q", providerID, entry.Type),
			)
		}
		// API Key 原样保留不裁剪；仅拒绝空串、纯空白或含控制字符的无效密钥，且日志严禁输出密钥原文。
		if strings.TrimSpace(entry.Key) == "" {
			return Credentials{}, invalidConfigError(
				path,
				"key",
				"required",
				0,
				fmt.Errorf("auth config: provider %q credential key is required", providerID),
			)
		}
		if strings.ContainsFunc(entry.Key, unicode.IsControl) {
			return Credentials{}, invalidConfigError(
				path,
				"key",
				"invalid",
				0,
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

func normalizeDisplayName(path, field, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", invalidConfigError(
			path,
			field,
			"required",
			0,
			fmt.Errorf("models config: %s is required", field),
		)
	}
	if strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", invalidConfigError(
			path,
			field,
			"invalid",
			0,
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
