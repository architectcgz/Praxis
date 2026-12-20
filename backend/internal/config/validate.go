package config

import (
	"cmp"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	defaultStreamIntervalMS = 400
	minStreamIntervalMS     = 150
	maxStreamIntervalMS     = 5000

	defaultDebounceMS = 1200
	maxDebounceMS     = 10000

	defaultTelegramStreamIntervalMS = 600
	defaultTelegramDebounceMS       = 800
	defaultTelegramGroupMaxBotHops  = 5
	maxTelegramGroupMaxBotHops      = 20
	defaultTelegramAPIBaseURL       = "https://api.telegram.org"

	defaultApprovalTimeoutSec = 300
	minApprovalTimeoutSec     = 10
	maxApprovalTimeoutSec     = 3600
	defaultMaxAutoRetries     = 2
	maxAutoRetriesLimit       = 5

	defaultMissedOnceTTLMin         = 30
	defaultHeartbeatIntervalMinutes = 60
	minHeartbeatIntervalMinutes     = 5
	maxHeartbeatIntervalMinutes     = 1440
	defaultHeartbeatMinIdleMinutes  = 180
	defaultHeartbeatCooldownMinutes = 180
	minHeartbeatIdleMinutes         = 10
	maxHeartbeatIdleMinutes         = 10080
	defaultHeartbeatQuietHours      = "23:00-08:30"
	defaultHeartbeatMaxPerDay       = 3
	maxHeartbeatPerDay              = 50

	defaultTurnTimeoutSec = 180
	defaultProfileBudget  = 8192
	defaultRoomMemoryMax  = 8192
	defaultAgentMemoryMax = 4096
	defaultMCPTimeoutSec  = 60
	minMCPTimeoutSec      = 1
	maxMCPTimeoutSec      = 600
	maxConfigIDLen        = 128
	maxMCPServerNameLen   = 64

	defaultHumanMaxBubbles          = 3
	maxHumanMaxBubbles              = 4
	defaultHumanBurstMaxRunes       = 160
	minHumanBurstMaxRunes           = 40
	maxHumanBurstMaxRunes           = 600
	defaultHumanMinDelayMS          = 450
	defaultHumanPerRuneDelayMS      = 35
	defaultHumanMaxDelayMS          = 2200
	maxHumanDelayLimitMS            = 8000
	defaultValenceHalfLifeHours     = 4.0
	defaultPlayfulnessHalfLifeHours = 6.0
)

type configDocument struct {
	WorkDir      string                    `yaml:"workDir"`
	DefaultModel string                    `yaml:"defaultModel"`
	Providers    []providerYAML            `yaml:"providers"`
	Telegram     *telegramYAML             `yaml:"telegram"`
	QQ           *qqYAML                   `yaml:"qq"`
	Approval     *approvalYAML             `yaml:"approval"`
	Proactive    *proactiveYAML            `yaml:"proactive"`
	Proxy        *proxyYAML                `yaml:"proxy"`
	Skills       *skillsYAML               `yaml:"skills"`
	Rooms        *roomsYAML                `yaml:"rooms"`
	MCPServers   map[string]*mcpServerYAML `yaml:"mcpServers"`
	HumanLike    *humanLikeYAML            `yaml:"humanlike"`
}

type providerYAML struct {
	ID           string                 `yaml:"id"`
	Name         string                 `yaml:"name"`
	Protocol     core.Protocol          `yaml:"protocol"`
	BaseURL      string                 `yaml:"baseUrl"`
	APIKey       string                 `yaml:"apiKey"`
	Headers      map[string]string      `yaml:"headers"`
	Capabilities core.ModelCapabilities `yaml:"capabilities"`
	Models       []modelYAML            `yaml:"models"`
}

type modelYAML struct {
	ID                    string                 `yaml:"id"`
	Name                  string                 `yaml:"name"`
	ContextWindow         int                    `yaml:"contextWindow"`
	MaxOutputTokens       int                    `yaml:"maxOutputTokens"`
	ReasoningLevels       []string               `yaml:"reasoningLevels"`
	DefaultReasoningLevel string                 `yaml:"defaultReasoningLevel"`
	Capabilities          core.ModelCapabilities `yaml:"capabilities"`
}

type telegramYAML struct {
	Enabled          bool     `yaml:"enabled"`
	BotToken         string   `yaml:"botToken"`
	OwnerUserID      string   `yaml:"ownerUserId"`
	AllowedGroupIDs  []string `yaml:"allowedGroupIds"`
	Stream           *bool    `yaml:"stream"`
	StreamIntervalMS *int     `yaml:"streamIntervalMs"`
	DebounceMS       *int     `yaml:"debounceMs"`
	GroupMaxBotHops  *int     `yaml:"groupMaxBotHops"`
	APIBaseURL       string   `yaml:"apiBaseUrl"`
}

type qqYAML struct {
	Enabled          bool   `yaml:"enabled"`
	AppID            string `yaml:"appId"`
	ClientSecret     string `yaml:"clientSecret"`
	OwnerOpenID      string `yaml:"ownerOpenId"`
	Sandbox          bool   `yaml:"sandbox"`
	Stream           *bool  `yaml:"stream"`
	Markdown         string `yaml:"markdown"`
	StreamIntervalMS *int   `yaml:"streamIntervalMs"`
	DebounceMS       *int   `yaml:"debounceMs"`
}

type approvalYAML struct {
	Mode           core.ApprovalMode `yaml:"mode"`
	TimeoutSeconds *int              `yaml:"timeoutSeconds"`
	Allowlist      []string          `yaml:"allowlist"`
	ReviewModel    string            `yaml:"reviewModel"`
	MaxAutoRetries *int              `yaml:"maxAutoRetries"`
}

type proactiveYAML struct {
	Timezone              string                      `yaml:"timezone"`
	MissedOnceTTLMinutes  *int                        `yaml:"missedOnceTTLMinutes"`
	DefaultSchedulePolicy core.ScheduleApprovalPolicy `yaml:"defaultSchedulePolicy"`
	Heartbeat             *heartbeatYAML              `yaml:"heartbeat"`
}

type heartbeatYAML struct {
	Enabled         *bool   `yaml:"enabled"`
	IntervalMinutes *int    `yaml:"intervalMinutes"`
	MinIdleMinutes  *int    `yaml:"minIdleMinutes"`
	CooldownMinutes *int    `yaml:"cooldownMinutes"`
	QuietHours      *string `yaml:"quietHours"`
	MaxPerDay       *int    `yaml:"maxPerDay"`
}

type proxyYAML struct {
	Mode ProxyMode `yaml:"mode"`
	URL  string    `yaml:"url"`
}

type skillsYAML struct {
	TrustedWorkspaces []string `yaml:"trustedWorkspaces"`
}

type roomsYAML struct {
	TurnTimeoutSeconds  *int `yaml:"turnTimeoutSeconds"`
	ProfileBudgetBytes  *int `yaml:"profileBudgetBytes"`
	RoomMemoryMaxBytes  *int `yaml:"roomMemoryMaxBytes"`
	AgentMemoryMaxBytes *int `yaml:"agentMemoryMaxBytes"`
}

type humanLikeYAML struct {
	Enabled      *bool                  `yaml:"enabled"`
	UtilityModel string                 `yaml:"utilityModel"`
	Delivery     *humanLikeDeliveryYAML `yaml:"delivery"`
	Mood         *humanLikeMoodYAML     `yaml:"mood"`
}

type humanLikeDeliveryYAML struct {
	Mode              string `yaml:"mode"`
	MaxBubbles        *int   `yaml:"maxBubbles"`
	BurstMaxRunes     *int   `yaml:"burstMaxRunes"`
	StripCasualPeriod *bool  `yaml:"stripCasualPeriod"`
	MinDelayMS        *int   `yaml:"minDelayMs"`
	PerRuneDelayMS    *int   `yaml:"perRuneDelayMs"`
	MaxDelayMS        *int   `yaml:"maxDelayMs"`
}

type humanLikeMoodYAML struct {
	Enabled                  *bool    `yaml:"enabled"`
	ValenceHalfLifeHours     *float64 `yaml:"valenceHalfLifeHours"`
	PlayfulnessHalfLifeHours *float64 `yaml:"playfulnessHalfLifeHours"`
}

type mcpServerYAML struct {
	Enabled        *bool             `yaml:"enabled"`
	Transport      string            `yaml:"transport"`
	Type           string            `yaml:"type"`
	Executable     string            `yaml:"executable"`
	Program        string            `yaml:"command"`
	Args           []string          `yaml:"args"`
	Env            map[string]string `yaml:"env"`
	WorkDir        string            `yaml:"workDir"`
	URL            string            `yaml:"url"`
	Headers        map[string]string `yaml:"headers"`
	TimeoutSeconds *int              `yaml:"timeoutSeconds"`
	TrustReadOnly  bool              `yaml:"trustReadOnly"`
	AllowTools     []string          `yaml:"allowTools"`
	DenyTools      []string          `yaml:"denyTools"`
}

func buildSnapshot(
	root DataRoot,
	doc configDocument,
	agents core.AgentDefinitions,
) (*Snapshot, error) {
	workDir, err := parseWorkDir(root.HomeDir, doc.WorkDir)
	if err != nil {
		return nil, err
	}
	catalog, err := parseModelCatalog(doc.Providers, doc.DefaultModel)
	if err != nil {
		return nil, err
	}
	if err := validateAgentModels(agents, catalog); err != nil {
		return nil, err
	}
	tgCfg, err := parseTelegramConfig(doc.Telegram)
	if err != nil {
		return nil, err
	}
	qqCfg, err := parseQQConfig(doc.QQ)
	if err != nil {
		return nil, err
	}
	approvalCfg, err := parseApprovalConfig(doc.Approval, catalog)
	if err != nil {
		return nil, err
	}
	proactiveCfg, err := parseProactiveConfig(doc.Proactive)
	if err != nil {
		return nil, err
	}
	proxyCfg, err := parseProxyConfig(doc.Proxy)
	if err != nil {
		return nil, err
	}
	skillsCfg, err := parseSkillsConfig(doc.Skills, root.HomeDir)
	if err != nil {
		return nil, err
	}
	roomsCfg, err := parseRoomsConfig(doc.Rooms)
	if err != nil {
		return nil, err
	}
	mcpCfg, err := parseMCPConfig(doc.MCPServers)
	if err != nil {
		return nil, err
	}
	humanLikeCfg, err := parseHumanLikeConfig(doc.HumanLike, catalog)
	if err != nil {
		return nil, err
	}

	return &Snapshot{
		Root:      root,
		WorkDir:   workDir,
		Catalog:   catalog,
		Agents:    agents,
		Telegram:  tgCfg,
		QQ:        qqCfg,
		Approval:  approvalCfg,
		Proactive: proactiveCfg,
		Proxy:     proxyCfg,
		Skills:    skillsCfg,
		Rooms:     roomsCfg,
		MCP:       mcpCfg,
		HumanLike: humanLikeCfg,
	}, nil
}

func parseHumanLikeConfig(raw *humanLikeYAML, catalog *core.ModelCatalog) (HumanLikeConfig, error) {
	cfg := HumanLikeConfig{
		Enabled: true,
		Delivery: HumanLikeDeliveryConfig{
			Mode:              HumanLikeDeliveryAuto,
			MaxBubbles:        defaultHumanMaxBubbles,
			BurstMaxRunes:     defaultHumanBurstMaxRunes,
			StripCasualPeriod: true,
			MinDelayMS:        defaultHumanMinDelayMS,
			PerRuneDelayMS:    defaultHumanPerRuneDelayMS,
			MaxDelayMS:        defaultHumanMaxDelayMS,
		},
		Mood: HumanLikeMoodConfig{
			Enabled:                  true,
			ValenceHalfLifeHours:     defaultValenceHalfLifeHours,
			PlayfulnessHalfLifeHours: defaultPlayfulnessHalfLifeHours,
		},
	}
	if raw == nil {
		return cfg, nil
	}
	if raw.Enabled != nil {
		cfg.Enabled = *raw.Enabled
	}
	if ref := strings.TrimSpace(raw.UtilityModel); ref != "" {
		if _, err := catalog.ResolveRef(ref, ""); err != nil {
			return HumanLikeConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("humanlike.utilityModel 指向未配置的模型 %q。", ref),
				fmt.Errorf("unknown humanlike.utilityModel %q: %w", ref, err),
			)
		}
		cfg.UtilityModel = ref
	}
	if raw.Delivery != nil {
		if m := strings.ToLower(strings.TrimSpace(raw.Delivery.Mode)); m != "" {
			switch HumanLikeDeliveryMode(m) {
			case HumanLikeDeliveryAuto, HumanLikeDeliveryBurst, HumanLikeDeliveryStream:
				cfg.Delivery.Mode = HumanLikeDeliveryMode(m)
			default:
				return HumanLikeConfig{}, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("humanlike.delivery.mode 仅支持 auto、burst 或 stream，当前为 %q。", m),
					fmt.Errorf("invalid humanlike.delivery.mode %q", m),
				)
			}
		}
		if raw.Delivery.MaxBubbles != nil {
			v := *raw.Delivery.MaxBubbles
			if v < 1 || v > maxHumanMaxBubbles {
				return HumanLikeConfig{}, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("humanlike.delivery.maxBubbles 必须在 1 到 %d 之间。", maxHumanMaxBubbles),
					fmt.Errorf("humanlike.delivery.maxBubbles %d out of range", v),
				)
			}
			cfg.Delivery.MaxBubbles = v
		}
		if raw.Delivery.BurstMaxRunes != nil {
			v := *raw.Delivery.BurstMaxRunes
			if v < minHumanBurstMaxRunes || v > maxHumanBurstMaxRunes {
				return HumanLikeConfig{}, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf(
						"humanlike.delivery.burstMaxRunes 必须在 %d 到 %d 之间。",
						minHumanBurstMaxRunes,
						maxHumanBurstMaxRunes,
					),
					fmt.Errorf("humanlike.delivery.burstMaxRunes %d out of range", v),
				)
			}
			cfg.Delivery.BurstMaxRunes = v
		}
		if raw.Delivery.StripCasualPeriod != nil {
			cfg.Delivery.StripCasualPeriod = *raw.Delivery.StripCasualPeriod
		}
		if raw.Delivery.MinDelayMS != nil {
			v := *raw.Delivery.MinDelayMS
			if v < 0 || v > maxHumanDelayLimitMS {
				return HumanLikeConfig{}, core.NewError(
					core.ErrInvalidInput,
					"humanlike.delivery.minDelayMs 超出合理范围。",
					fmt.Errorf("humanlike.delivery.minDelayMs %d out of range", v),
				)
			}
			cfg.Delivery.MinDelayMS = v
		}
		if raw.Delivery.PerRuneDelayMS != nil {
			v := *raw.Delivery.PerRuneDelayMS
			if v < 0 || v > 500 {
				return HumanLikeConfig{}, core.NewError(
					core.ErrInvalidInput,
					"humanlike.delivery.perRuneDelayMs 必须在 0 到 500 之间。",
					fmt.Errorf("humanlike.delivery.perRuneDelayMs %d out of range", v),
				)
			}
			cfg.Delivery.PerRuneDelayMS = v
		}
		if raw.Delivery.MaxDelayMS != nil {
			v := *raw.Delivery.MaxDelayMS
			if v < 0 || v > maxHumanDelayLimitMS {
				return HumanLikeConfig{}, core.NewError(
					core.ErrInvalidInput,
					"humanlike.delivery.maxDelayMs 超出合理范围。",
					fmt.Errorf("humanlike.delivery.maxDelayMs %d out of range", v),
				)
			}
			cfg.Delivery.MaxDelayMS = v
		}
		if cfg.Delivery.MaxDelayMS < cfg.Delivery.MinDelayMS {
			cfg.Delivery.MaxDelayMS = cfg.Delivery.MinDelayMS
		}
	}
	if raw.Mood != nil {
		if raw.Mood.Enabled != nil {
			cfg.Mood.Enabled = *raw.Mood.Enabled
		}
		if raw.Mood.ValenceHalfLifeHours != nil {
			v := *raw.Mood.ValenceHalfLifeHours
			if v <= 0 || v > 168 {
				return HumanLikeConfig{}, core.NewError(
					core.ErrInvalidInput,
					"humanlike.mood.valenceHalfLifeHours 必须在 (0, 168] 之间。",
					fmt.Errorf("invalid valenceHalfLifeHours %v", v),
				)
			}
			cfg.Mood.ValenceHalfLifeHours = v
		}
		if raw.Mood.PlayfulnessHalfLifeHours != nil {
			v := *raw.Mood.PlayfulnessHalfLifeHours
			if v <= 0 || v > 168 {
				return HumanLikeConfig{}, core.NewError(
					core.ErrInvalidInput,
					"humanlike.mood.playfulnessHalfLifeHours 必须在 (0, 168] 之间。",
					fmt.Errorf("invalid playfulnessHalfLifeHours %v", v),
				)
			}
			cfg.Mood.PlayfulnessHalfLifeHours = v
		}
	}
	return cfg, nil
}

func parseWorkDir(homeDir, raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return homeDir, nil
	}
	normalized, err := platform.NormalizePath(homeDir, raw)
	if err != nil {
		return "", core.NewError(
			core.ErrInvalidInput,
			"config.yaml 中的 workDir 路径不合法。",
			fmt.Errorf("invalid workDir: %w", err),
		)
	}
	return normalized, nil
}

func parseModelCatalog(rawProviders []providerYAML, defaultModelRef string) (*core.ModelCatalog, error) {
	providers := make([]core.ProviderConfig, 0, len(rawProviders))
	seenProviders := make(map[string]struct{}, len(rawProviders))
	var specs []core.ModelSpec
	var firstChoice core.ModelChoice

	for _, rp := range rawProviders {
		id := strings.TrimSpace(rp.ID)
		if !validConfigID(id) {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("模型服务商 ID %q 格式非法。", rp.ID),
				fmt.Errorf("invalid provider id %q", rp.ID),
			)
		}
		if _, dup := seenProviders[id]; dup {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("模型服务商 ID %q 重复。", id),
				fmt.Errorf("duplicate provider id %q", id),
			)
		}
		seenProviders[id] = struct{}{}

		if !rp.Protocol.Valid() {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("服务商 %q 的协议 %q 不受支持。", id, rp.Protocol),
				fmt.Errorf("provider %q has unsupported protocol %q", id, rp.Protocol),
			)
		}
		baseURL, err := validateBaseURL(id, rp.BaseURL)
		if err != nil {
			return nil, err
		}
		if strings.ContainsFunc(rp.APIKey, unicode.IsControl) {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("服务商 %q 的 API Key 包含非法控制字符。", id),
				fmt.Errorf("provider %q apiKey contains control characters", id),
			)
		}
		if err := validateHTTPHeaders(rp.Headers, fmt.Sprintf("provider %q", id)); err != nil {
			return nil, err
		}

		name := strings.TrimSpace(rp.Name)
		if name == "" {
			name = id
		}
		var headers map[string]string
		if len(rp.Headers) > 0 {
			headers = maps.Clone(rp.Headers)
		}
		provider := core.ProviderConfig{
			ID:           id,
			Name:         name,
			Protocol:     rp.Protocol,
			BaseURL:      baseURL,
			APIKey:       rp.APIKey,
			Headers:      headers,
			Capabilities: rp.Capabilities,
		}
		providers = append(providers, provider)

		seenModels := make(map[string]struct{}, len(rp.Models))
		for _, rm := range rp.Models {
			spec, err := parseModelSpec(provider, rm, seenModels)
			if err != nil {
				return nil, err
			}
			if firstChoice.ProviderID == "" {
				firstChoice = spec.Choice()
			}
			specs = append(specs, spec)
		}
	}

	defaultChoice := firstChoice
	if trimmed := strings.TrimSpace(defaultModelRef); trimmed != "" {
		parsed, err := core.ParseModelRef(trimmed)
		if err != nil {
			return nil, err
		}
		found := false
		for _, spec := range specs {
			if spec.ProviderID == parsed.ProviderID && spec.ModelID == parsed.ModelID {
				defaultChoice = spec.Choice()
				found = true
				break
			}
		}
		if !found {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("defaultModel 引用的模型 %q 未在 providers 中定义。", trimmed),
				fmt.Errorf("defaultModel %q not found in catalog", trimmed),
			)
		}
	}
	return core.NewModelCatalog(providers, specs, defaultChoice), nil
}

func parseModelSpec(
	provider core.ProviderConfig,
	rm modelYAML,
	seen map[string]struct{},
) (core.ModelSpec, error) {
	providerID := provider.ID
	modelID := strings.TrimSpace(rm.ID)
	if modelID == "" || strings.ContainsFunc(modelID, unicode.IsControl) {
		return core.ModelSpec{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("服务商 %q 下存在空或非法的模型 ID。", providerID),
			fmt.Errorf("provider %q has invalid model id %q", providerID, rm.ID),
		)
	}
	if _, dup := seen[modelID]; dup {
		return core.ModelSpec{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("服务商 %q 下存在重复模型 %q。", providerID, modelID),
			fmt.Errorf("duplicate model %q for provider %q", modelID, providerID),
		)
	}
	seen[modelID] = struct{}{}

	if rm.ContextWindow <= 0 {
		return core.ModelSpec{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("模型 %s/%s 的 contextWindow 必须大于 0。", providerID, modelID),
			fmt.Errorf("model %s/%s contextWindow must be positive", providerID, modelID),
		)
	}
	if rm.MaxOutputTokens <= 0 || rm.MaxOutputTokens >= rm.ContextWindow {
		return core.ModelSpec{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("模型 %s/%s 的 maxOutputTokens 必须大于 0 且小于 contextWindow。", providerID, modelID),
			fmt.Errorf("model %s/%s maxOutputTokens out of range", providerID, modelID),
		)
	}

	levels, err := cleanStringList(rm.ReasoningLevels, fmt.Sprintf("model %s/%s reasoningLevels", providerID, modelID))
	if err != nil {
		return core.ModelSpec{}, err
	}
	defaultLevel := strings.TrimSpace(rm.DefaultReasoningLevel)
	if len(levels) == 0 && defaultLevel != "" {
		return core.ModelSpec{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("模型 %s/%s 配置了 defaultReasoningLevel 但未声明 reasoningLevels。", providerID, modelID),
			fmt.Errorf("model %s/%s defaultReasoningLevel requires reasoningLevels", providerID, modelID),
		)
	}
	if len(levels) > 0 && defaultLevel != "" && !slices.Contains(levels, defaultLevel) {
		return core.ModelSpec{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("模型 %s/%s 的默认推理档位 %q 不在 reasoningLevels 中。", providerID, modelID, defaultLevel),
			fmt.Errorf("model %s/%s defaultReasoningLevel %q not in list", providerID, modelID, defaultLevel),
		)
	}

	name := strings.TrimSpace(rm.Name)
	if name == "" {
		name = modelID
	}
	return core.ModelSpec{
		ProviderID:            providerID,
		ModelID:               modelID,
		Name:                  name,
		Protocol:              provider.Protocol,
		BaseURL:               provider.BaseURL,
		Headers:               provider.Headers,
		ContextWindow:         rm.ContextWindow,
		MaxOutputTokens:       rm.MaxOutputTokens,
		ReasoningLevels:       levels,
		DefaultReasoningLevel: defaultLevel,
		ReasoningLevel:        defaultLevel,
		Capabilities:          core.MergeCapabilities(provider.Capabilities, rm.Capabilities),
	}, nil
}

func validateAgentModels(agents core.AgentDefinitions, catalog *core.ModelCatalog) error {
	for _, agent := range agents.All() {
		if agent.Model == "" {
			continue
		}
		if _, err := catalog.ResolveRef(agent.Model, agent.ReasoningLevel); err != nil {
			return core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("智能体 %q 指定的模型 %q 未在 config.yaml 中配置。", agent.ID, agent.Model),
				fmt.Errorf("agent %q references unknown model %q: %w", agent.ID, agent.Model, err),
			)
		}
	}
	return nil
}

func parseTelegramConfig(raw *telegramYAML) (TelegramConfig, error) {
	cfg := TelegramConfig{
		Stream:           true,
		StreamIntervalMS: defaultTelegramStreamIntervalMS,
		DebounceMS:       defaultTelegramDebounceMS,
		GroupMaxBotHops:  defaultTelegramGroupMaxBotHops,
		APIBaseURL:       defaultTelegramAPIBaseURL,
	}
	if raw == nil {
		return cfg, nil
	}

	token := strings.TrimSpace(raw.BotToken)
	if strings.ContainsFunc(token, unicode.IsControl) || strings.ContainsAny(token, " \t/?#") {
		return TelegramConfig{}, core.NewError(
			core.ErrInvalidInput,
			"telegram.botToken 包含非法字符。",
			errors.New("telegram.botToken contains invalid characters"),
		)
	}
	if raw.Enabled && token == "" {
		return TelegramConfig{}, core.NewError(
			core.ErrInvalidInput,
			"已启用的 Telegram 通道缺少 botToken。",
			errors.New("enabled telegram channel requires botToken"),
		)
	}

	ownerID := strings.TrimSpace(raw.OwnerUserID)
	if ownerID != "" {
		parsed, err := strconv.ParseInt(ownerID, 10, 64)
		if err != nil || parsed <= 0 {
			return TelegramConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("telegram.ownerUserId %q 必须是正整数用户 ID。", raw.OwnerUserID),
				fmt.Errorf("invalid telegram.ownerUserId %q", raw.OwnerUserID),
			)
		}
		ownerID = strconv.FormatInt(parsed, 10)
	}

	allowedGroups, err := cleanStringList(raw.AllowedGroupIDs, "telegram.allowedGroupIds")
	if err != nil {
		return TelegramConfig{}, err
	}
	for i, groupID := range allowedGroups {
		parsed, parseErr := strconv.ParseInt(groupID, 10, 64)
		if parseErr != nil || parsed == 0 {
			return TelegramConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("telegram.allowedGroupIds 中的群组 ID %q 必须是有效整数。", groupID),
				fmt.Errorf("invalid telegram.allowedGroupIds entry %q", groupID),
			)
		}
		allowedGroups[i] = strconv.FormatInt(parsed, 10)
	}

	if raw.Stream != nil {
		cfg.Stream = *raw.Stream
	}
	if raw.StreamIntervalMS != nil {
		v := *raw.StreamIntervalMS
		if v < minStreamIntervalMS || v > maxStreamIntervalMS {
			return TelegramConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf(
					"telegram.streamIntervalMs 须在 %d~%d 之间。",
					minStreamIntervalMS,
					maxStreamIntervalMS,
				),
				fmt.Errorf("telegram.streamIntervalMs %d out of range", v),
			)
		}
		cfg.StreamIntervalMS = v
	}
	if raw.DebounceMS != nil {
		v := *raw.DebounceMS
		if v < 0 || v > maxDebounceMS {
			return TelegramConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("telegram.debounceMs 须在 0~%d 之间。", maxDebounceMS),
				fmt.Errorf("telegram.debounceMs %d out of range", v),
			)
		}
		cfg.DebounceMS = v
	}
	if raw.GroupMaxBotHops != nil {
		v := *raw.GroupMaxBotHops
		if v < 0 || v > maxTelegramGroupMaxBotHops {
			return TelegramConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("telegram.groupMaxBotHops 须在 0~%d 之间。", maxTelegramGroupMaxBotHops),
				fmt.Errorf("telegram.groupMaxBotHops %d out of range", v),
			)
		}
		cfg.GroupMaxBotHops = v
	}
	if strings.TrimSpace(raw.APIBaseURL) != "" {
		apiBaseURL, urlErr := validateTelegramAPIBaseURL(raw.APIBaseURL)
		if urlErr != nil {
			return TelegramConfig{}, urlErr
		}
		cfg.APIBaseURL = apiBaseURL
	}

	cfg.Enabled = raw.Enabled
	cfg.BotToken = token
	cfg.OwnerUserID = ownerID
	cfg.AllowedGroupIDs = allowedGroups
	return cfg, nil
}

func validateTelegramAPIBaseURL(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", core.NewError(
			core.ErrInvalidInput,
			"telegram.apiBaseUrl 包含非法控制字符。",
			errors.New("telegram.apiBaseUrl contains control characters"),
		)
	}
	normalized := strings.TrimRight(trimmed, "/")
	parsed, err := url.Parse(normalized)
	if err != nil ||
		strings.ContainsAny(normalized, "?#") ||
		parsed.User != nil ||
		parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", core.NewError(
			core.ErrInvalidInput,
			"telegram.apiBaseUrl 必须是合法的 http/https 地址。",
			errors.New("telegram.apiBaseUrl must be http/https without userinfo/query/fragment"),
		)
	}
	return normalized, nil
}

func parseQQConfig(raw *qqYAML) (QQConfig, error) {
	cfg := QQConfig{
		Stream:           true,
		Markdown:         QQMarkdownAuto,
		StreamIntervalMS: defaultStreamIntervalMS,
		DebounceMS:       defaultDebounceMS,
	}
	if raw == nil {
		return cfg, nil
	}

	appID := strings.TrimSpace(raw.AppID)
	if strings.ContainsFunc(appID, unicode.IsControl) {
		return QQConfig{}, core.NewError(
			core.ErrInvalidInput,
			"qq.appId 包含非法控制字符。",
			errors.New("qq.appId contains control characters"),
		)
	}
	secret := strings.TrimSpace(raw.ClientSecret)
	if strings.ContainsFunc(secret, unicode.IsControl) {
		return QQConfig{}, core.NewError(
			core.ErrInvalidInput,
			"qq.clientSecret 包含非法控制字符。",
			errors.New("qq.clientSecret contains control characters"),
		)
	}
	ownerOpenID := strings.TrimSpace(raw.OwnerOpenID)
	if strings.ContainsFunc(ownerOpenID, unicode.IsControl) {
		return QQConfig{}, core.NewError(
			core.ErrInvalidInput,
			"qq.ownerOpenId 包含非法控制字符。",
			errors.New("qq.ownerOpenId contains control characters"),
		)
	}
	mdMode, err := parseQQMarkdownMode(raw.Markdown)
	if err != nil {
		return QQConfig{}, err
	}
	if raw.Stream != nil {
		cfg.Stream = *raw.Stream
	}
	if raw.StreamIntervalMS != nil {
		v := *raw.StreamIntervalMS
		if v < minStreamIntervalMS || v > maxStreamIntervalMS {
			return QQConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("qq.streamIntervalMs 须在 %d~%d 之间。", minStreamIntervalMS, maxStreamIntervalMS),
				fmt.Errorf("qq.streamIntervalMs %d out of range", v),
			)
		}
		cfg.StreamIntervalMS = v
	}
	if raw.DebounceMS != nil {
		v := *raw.DebounceMS
		if v < 0 || v > maxDebounceMS {
			return QQConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("qq.debounceMs 须在 0~%d 之间。", maxDebounceMS),
				fmt.Errorf("qq.debounceMs %d out of range", v),
			)
		}
		cfg.DebounceMS = v
	}
	if raw.Enabled {
		if appID == "" {
			return QQConfig{}, core.NewError(
				core.ErrInvalidInput,
				"已启用的 QQ 通道缺少 appId。",
				errors.New("enabled qq channel requires appId"),
			)
		}
		if secret == "" {
			return QQConfig{}, core.NewError(
				core.ErrInvalidInput,
				"已启用的 QQ 通道缺少 clientSecret。",
				errors.New("enabled qq channel requires clientSecret"),
			)
		}
	}

	cfg.Enabled = raw.Enabled
	cfg.AppID = appID
	cfg.ClientSecret = secret
	cfg.OwnerOpenID = ownerOpenID
	cfg.Sandbox = raw.Sandbox
	cfg.Markdown = mdMode
	return cfg, nil
}

func parseQQMarkdownMode(raw string) (QQMarkdownMode, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto":
		return QQMarkdownAuto, nil
	case "on", "true":
		return QQMarkdownOn, nil
	case "off", "false":
		return QQMarkdownOff, nil
	default:
		return "", core.NewError(
			core.ErrInvalidInput,
			"qq.markdown 模式仅支持 auto、on 或 off。",
			fmt.Errorf("qq invalid markdown mode %q", raw),
		)
	}
}

func parseApprovalConfig(raw *approvalYAML, catalog *core.ModelCatalog) (ApprovalConfig, error) {
	cfg := ApprovalConfig{
		Mode:           core.ApprovalAsk,
		Timeout:        time.Duration(defaultApprovalTimeoutSec) * time.Second,
		MaxAutoRetries: defaultMaxAutoRetries,
	}
	if raw == nil {
		return cfg, nil
	}
	if mode := core.ApprovalMode(strings.TrimSpace(string(raw.Mode))); mode != "" {
		if !mode.Valid() {
			return ApprovalConfig{}, core.NewError(
				core.ErrInvalidInput,
				"approval.mode 仅支持 ask、auto 或 bypass。",
				fmt.Errorf("invalid approval.mode %q", mode),
			)
		}
		cfg.Mode = mode
	}
	if raw.TimeoutSeconds != nil {
		v := *raw.TimeoutSeconds
		if v < minApprovalTimeoutSec || v > maxApprovalTimeoutSec {
			return ApprovalConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("approval.timeoutSeconds 须在 %d~%d 秒之间。", minApprovalTimeoutSec, maxApprovalTimeoutSec),
				fmt.Errorf("approval.timeoutSeconds %d out of range", v),
			)
		}
		cfg.Timeout = time.Duration(v) * time.Second
	}
	allowlist, err := cleanStringList(raw.Allowlist, "approval.allowlist")
	if err != nil {
		return ApprovalConfig{}, err
	}
	cfg.Allowlist = allowlist

	if reviewModel := strings.TrimSpace(raw.ReviewModel); reviewModel != "" {
		if _, err := catalog.ResolveRef(reviewModel, ""); err != nil {
			return ApprovalConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("approval.reviewModel 引用的模型 %q 未配置。", reviewModel),
				fmt.Errorf("approval.reviewModel %q not found: %w", reviewModel, err),
			)
		}
		cfg.ReviewModel = reviewModel
	}
	if raw.MaxAutoRetries != nil {
		v := *raw.MaxAutoRetries
		if v < 0 || v > maxAutoRetriesLimit {
			return ApprovalConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("approval.maxAutoRetries 须在 0~%d 之间。", maxAutoRetriesLimit),
				fmt.Errorf("approval.maxAutoRetries %d out of range", v),
			)
		}
		cfg.MaxAutoRetries = v
	}
	return cfg, nil
}

func parseProactiveConfig(raw *proactiveYAML) (ProactiveConfig, error) {
	cfg := ProactiveConfig{
		Timezone:              "Local",
		Location:              time.Local,
		MissedOnceTTL:         time.Duration(defaultMissedOnceTTLMin) * time.Minute,
		DefaultSchedulePolicy: core.ScheduleReadOnly,
		Heartbeat: HeartbeatConfig{
			Enabled:         true,
			IntervalMinutes: defaultHeartbeatIntervalMinutes,
			MinIdleMinutes:  defaultHeartbeatMinIdleMinutes,
			CooldownMinutes: defaultHeartbeatCooldownMinutes,
			QuietHours:      defaultHeartbeatQuietHours,
			MaxPerDay:       defaultHeartbeatMaxPerDay,
		},
	}
	if raw == nil {
		return cfg, nil
	}
	if tz := strings.TrimSpace(raw.Timezone); tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return ProactiveConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("proactive.timezone 时区 %q 无效。", tz),
				fmt.Errorf("invalid timezone %q: %w", tz, err),
			)
		}
		cfg.Timezone = tz
		cfg.Location = loc
	}
	if raw.MissedOnceTTLMinutes != nil {
		v := *raw.MissedOnceTTLMinutes
		if v < 0 || v > 1440 {
			return ProactiveConfig{}, core.NewError(
				core.ErrInvalidInput,
				"proactive.missedOnceTTLMinutes 须在 0~1440 分钟之间。",
				fmt.Errorf("missedOnceTTLMinutes %d out of range", v),
			)
		}
		cfg.MissedOnceTTL = time.Duration(v) * time.Minute
	}
	if policy := core.ScheduleApprovalPolicy(strings.TrimSpace(string(raw.DefaultSchedulePolicy))); policy != "" {
		if !policy.Valid() {
			return ProactiveConfig{}, core.NewError(
				core.ErrInvalidInput,
				"proactive.defaultSchedulePolicy 仅支持 readonly、allowlist 或 bypass。",
				fmt.Errorf("invalid defaultSchedulePolicy %q", policy),
			)
		}
		cfg.DefaultSchedulePolicy = policy
	}
	if raw.Heartbeat == nil {
		return cfg, nil
	}

	hb := raw.Heartbeat
	if hb.Enabled != nil {
		cfg.Heartbeat.Enabled = *hb.Enabled
	}
	if hb.IntervalMinutes != nil {
		v := *hb.IntervalMinutes
		if v < minHeartbeatIntervalMinutes || v > maxHeartbeatIntervalMinutes {
			return ProactiveConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf(
					"proactive.heartbeat.intervalMinutes 须在 %d~%d 之间。",
					minHeartbeatIntervalMinutes,
					maxHeartbeatIntervalMinutes,
				),
				fmt.Errorf("heartbeat intervalMinutes %d out of range", v),
			)
		}
		cfg.Heartbeat.IntervalMinutes = v
	}
	if hb.MinIdleMinutes != nil {
		v := *hb.MinIdleMinutes
		if v < minHeartbeatIdleMinutes || v > maxHeartbeatIdleMinutes {
			return ProactiveConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf(
					"proactive.heartbeat.minIdleMinutes 须在 %d~%d 之间。",
					minHeartbeatIdleMinutes,
					maxHeartbeatIdleMinutes,
				),
				fmt.Errorf("heartbeat minIdleMinutes %d out of range", v),
			)
		}
		cfg.Heartbeat.MinIdleMinutes = v
	}
	if hb.CooldownMinutes != nil {
		v := *hb.CooldownMinutes
		if v < minHeartbeatIdleMinutes || v > maxHeartbeatIdleMinutes {
			return ProactiveConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf(
					"proactive.heartbeat.cooldownMinutes 须在 %d~%d 之间。",
					minHeartbeatIdleMinutes,
					maxHeartbeatIdleMinutes,
				),
				fmt.Errorf("heartbeat cooldownMinutes %d out of range", v),
			)
		}
		cfg.Heartbeat.CooldownMinutes = v
	}
	if hb.QuietHours != nil {
		window := strings.TrimSpace(*hb.QuietHours)
		if window != "" && !validQuietHours(window) {
			return ProactiveConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("proactive.heartbeat.quietHours %q 须满足 HH:MM-HH:MM 格式。", window),
				fmt.Errorf("invalid quietHours %q", window),
			)
		}
		cfg.Heartbeat.QuietHours = window
	}
	if hb.MaxPerDay != nil {
		v := *hb.MaxPerDay
		if v < 1 || v > maxHeartbeatPerDay {
			return ProactiveConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("proactive.heartbeat.maxPerDay 须在 1~%d 之间。", maxHeartbeatPerDay),
				fmt.Errorf("heartbeat maxPerDay %d out of range", v),
			)
		}
		cfg.Heartbeat.MaxPerDay = v
	}
	return cfg, nil
}

func parseProxyConfig(raw *proxyYAML) (ProxyConfig, error) {
	if raw == nil {
		return ProxyConfig{Mode: ProxyModeEnvironment}, nil
	}
	mode := ProxyMode(strings.TrimSpace(string(raw.Mode)))
	if mode == "" {
		mode = ProxyModeEnvironment
	}
	switch mode {
	case ProxyModeEnvironment, ProxyModeDirect:
		return ProxyConfig{Mode: mode}, nil
	case ProxyModeExplicit:
		rawURL := strings.TrimSpace(raw.URL)
		if rawURL == "" {
			return ProxyConfig{}, core.NewError(
				core.ErrInvalidInput,
				"proxy.mode 为 explicit 时必须填写 proxy.url。",
				errors.New("proxy.url is required when proxy.mode is explicit"),
			)
		}
		parsed, err := url.Parse(rawURL)
		if err != nil ||
			strings.ContainsAny(rawURL, "?#") ||
			parsed.Hostname() == "" ||
			parsed.Path != "" ||
			(parsed.Scheme != "http" && parsed.Scheme != "https") {
			return ProxyConfig{}, core.NewError(
				core.ErrInvalidInput,
				"proxy.url 必须是合法的 http/https 代理地址。",
				errors.New("proxy.url must be an absolute http/https URL without path, query, or fragment"),
			)
		}
		return ProxyConfig{
			Mode: ProxyModeExplicit,
			URL:  parsed,
		}, nil
	default:
		return ProxyConfig{}, core.NewError(
			core.ErrInvalidInput,
			"proxy.mode 仅支持 environment、direct 或 explicit。",
			fmt.Errorf("invalid proxy.mode %q", mode),
		)
	}
}

func parseSkillsConfig(raw *skillsYAML, homeDir string) (SkillsConfig, error) {
	if raw == nil || len(raw.TrustedWorkspaces) == 0 {
		return SkillsConfig{}, nil
	}
	out := make([]string, 0, len(raw.TrustedWorkspaces))
	seen := make(map[string]struct{}, len(raw.TrustedWorkspaces))
	for _, entry := range raw.TrustedWorkspaces {
		if strings.TrimSpace(entry) == "" {
			continue
		}
		norm, err := platform.NormalizePath(homeDir, entry)
		if err != nil {
			return SkillsConfig{}, core.NewError(
				core.ErrInvalidInput,
				"skills.trustedWorkspaces 包含非法目录路径。",
				fmt.Errorf("invalid trusted workspace path: %w", err),
			)
		}
		key := platform.PathKey(norm)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, norm)
	}
	return SkillsConfig{TrustedWorkspaces: out}, nil
}

func parseRoomsConfig(raw *roomsYAML) (RoomsConfig, error) {
	cfg := RoomsConfig{
		TurnTimeout:         time.Duration(defaultTurnTimeoutSec) * time.Second,
		ProfileBudgetBytes:  defaultProfileBudget,
		RoomMemoryMaxBytes:  defaultRoomMemoryMax,
		AgentMemoryMaxBytes: defaultAgentMemoryMax,
	}
	if raw == nil {
		return cfg, nil
	}
	if raw.TurnTimeoutSeconds != nil {
		v := *raw.TurnTimeoutSeconds
		if v < 10 || v > 1800 {
			return RoomsConfig{}, core.NewError(
				core.ErrInvalidInput,
				"rooms.turnTimeoutSeconds 须在 10~1800 秒之间。",
				fmt.Errorf("rooms.turnTimeoutSeconds %d out of range", v),
			)
		}
		cfg.TurnTimeout = time.Duration(v) * time.Second
	}
	if raw.ProfileBudgetBytes != nil && *raw.ProfileBudgetBytes > 0 {
		cfg.ProfileBudgetBytes = *raw.ProfileBudgetBytes
	}
	if raw.RoomMemoryMaxBytes != nil && *raw.RoomMemoryMaxBytes > 0 {
		cfg.RoomMemoryMaxBytes = *raw.RoomMemoryMaxBytes
	}
	if raw.AgentMemoryMaxBytes != nil && *raw.AgentMemoryMaxBytes > 0 {
		cfg.AgentMemoryMaxBytes = *raw.AgentMemoryMaxBytes
	}
	return cfg, nil
}

func parseMCPConfig(rawServers map[string]*mcpServerYAML) (MCPConfig, error) {
	if len(rawServers) == 0 {
		return MCPConfig{}, nil
	}
	names := make([]string, 0, len(rawServers))
	for name := range rawServers {
		names = append(names, name)
	}
	slices.Sort(names)

	seen := make(map[string]struct{}, len(names))
	servers := make([]MCPServerConfig, 0, len(names))
	for _, rawName := range names {
		name := strings.TrimSpace(rawName)
		if name == "" || len(name) > maxMCPServerNameLen || strings.ContainsFunc(name, unicode.IsControl) {
			return MCPConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("MCP Server 名称 %q 格式非法。", rawName),
				fmt.Errorf("invalid mcp server name %q", rawName),
			)
		}
		if _, dup := seen[name]; dup {
			return MCPConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("MCP Server 名称 %q 重复。", name),
				fmt.Errorf("duplicate mcp server name %q", name),
			)
		}
		seen[name] = struct{}{}

		entry := rawServers[rawName]
		if entry == nil {
			continue
		}
		parsed, err := parseMCPServer(name, *entry)
		if err != nil {
			return MCPConfig{}, err
		}
		servers = append(servers, parsed)
	}
	slices.SortFunc(servers, func(a, b MCPServerConfig) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return MCPConfig{Servers: servers}, nil
}

func parseMCPServer(name string, entry mcpServerYAML) (MCPServerConfig, error) {
	if entry.Enabled != nil && !*entry.Enabled {
		return MCPServerConfig{
			Name:    name,
			Enabled: false,
		}, nil
	}
	timeout := time.Duration(defaultMCPTimeoutSec) * time.Second
	if entry.TimeoutSeconds != nil && *entry.TimeoutSeconds != 0 {
		v := *entry.TimeoutSeconds
		if v < minMCPTimeoutSec || v > maxMCPTimeoutSec {
			return MCPServerConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("MCP Server %q 的 timeoutSeconds 须在 %d~%d 秒之间。", name, minMCPTimeoutSec, maxMCPTimeoutSec),
				fmt.Errorf("mcp server %q timeoutSeconds %d out of range", name, v),
			)
		}
		timeout = time.Duration(v) * time.Second
	}

	execBin := strings.TrimSpace(entry.Executable)
	if execBin == "" {
		execBin = strings.TrimSpace(entry.Program)
	}
	endpoint := strings.TrimSpace(entry.URL)
	transport, err := resolveMCPTransport(name, entry.Transport, entry.Type, execBin, endpoint)
	if err != nil {
		return MCPServerConfig{}, err
	}

	allowTools, err := cleanStringList(entry.AllowTools, fmt.Sprintf("mcpServers.%s.allowTools", name))
	if err != nil {
		return MCPServerConfig{}, err
	}
	denyTools, err := cleanStringList(entry.DenyTools, fmt.Sprintf("mcpServers.%s.denyTools", name))
	if err != nil {
		return MCPServerConfig{}, err
	}

	cfg := MCPServerConfig{
		Name:          name,
		Enabled:       true,
		Transport:     transport,
		Timeout:       timeout,
		TrustReadOnly: entry.TrustReadOnly,
		AllowTools:    allowTools,
		DenyTools:     denyTools,
	}

	switch transport {
	case MCPTransportStdio:
		if execBin == "" || strings.ContainsFunc(execBin, unicode.IsControl) {
			return MCPServerConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("MCP stdio 服务 %q 缺少合法可执行程序。", name),
				fmt.Errorf("mcp stdio server %q requires valid executable", name),
			)
		}
		for _, arg := range entry.Args {
			if strings.ContainsRune(arg, '\x00') {
				return MCPServerConfig{}, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("MCP stdio 服务 %q 的 args 包含非法 NUL 字节。", name),
					fmt.Errorf("mcp stdio server %q arg contains NUL", name),
				)
			}
		}
		for k, v := range entry.Env {
			if k == "" || strings.ContainsRune(k, '=') || strings.ContainsFunc(k, unicode.IsControl) {
				return MCPServerConfig{}, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("MCP stdio 服务 %q 的环境变量名非法。", name),
					fmt.Errorf("mcp stdio server %q invalid env key", name),
				)
			}
			if strings.ContainsRune(v, '\x00') {
				return MCPServerConfig{}, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("MCP stdio 服务 %q 的环境变量值包含非法 NUL 字节。", name),
					fmt.Errorf("mcp stdio server %q env value contains NUL", name),
				)
			}
		}
		if wd := strings.TrimSpace(entry.WorkDir); wd != "" {
			if strings.ContainsFunc(wd, unicode.IsControl) {
				return MCPServerConfig{}, core.NewError(
					core.ErrInvalidInput,
					fmt.Sprintf("MCP stdio 服务 %q 的 workDir 包含非法字符。", name),
					fmt.Errorf("mcp stdio server %q invalid workDir", name),
				)
			}
			cfg.WorkDir = filepath.Clean(filepath.FromSlash(strings.ReplaceAll(wd, "\\", "/")))
		}
		cfg.Executable = execBin
		cfg.Args = slices.Clone(entry.Args)
		if len(entry.Env) > 0 {
			cfg.Env = maps.Clone(entry.Env)
		}

	case MCPTransportStreamableHTTP:
		if endpoint == "" || strings.ContainsFunc(endpoint, unicode.IsControl) {
			return MCPServerConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("MCP HTTP 服务 %q 缺少合法 url。", name),
				fmt.Errorf("mcp http server %q requires valid url", name),
			)
		}
		parsed, err := url.Parse(endpoint)
		if err != nil ||
			strings.ContainsRune(endpoint, '#') ||
			parsed.Hostname() == "" ||
			(parsed.Scheme != "http" && parsed.Scheme != "https") {
			return MCPServerConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("MCP HTTP 服务 %q 的 url 必须是合法的 http/https 地址。", name),
				fmt.Errorf("mcp http server %q url must be http/https without fragment", name),
			)
		}
		if err := validateHTTPHeaders(entry.Headers, fmt.Sprintf("mcp server %q", name)); err != nil {
			return MCPServerConfig{}, err
		}
		cfg.URL = endpoint
		if len(entry.Headers) > 0 {
			cfg.Headers = maps.Clone(entry.Headers)
		}
	}
	return cfg, nil
}

func resolveMCPTransport(name, transport, typ, execBin, endpoint string) (MCPTransport, error) {
	raw := strings.TrimSpace(transport)
	if raw == "" {
		raw = strings.TrimSpace(typ)
	}
	if raw == "" {
		switch {
		case execBin != "" && endpoint == "":
			return MCPTransportStdio, nil
		case endpoint != "" && execBin == "":
			return MCPTransportStreamableHTTP, nil
		default:
			return "", core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("MCP 服务 %q 须明确配置 executable/command（stdio）或 url（streamable_http）。", name),
				fmt.Errorf("mcp server %q ambiguous transport", name),
			)
		}
	}
	switch strings.ToLower(raw) {
	case string(MCPTransportStdio):
		return MCPTransportStdio, nil
	case string(MCPTransportStreamableHTTP), "streamable-http", "http":
		return MCPTransportStreamableHTTP, nil
	default:
		return "", core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("MCP 服务 %q 的传输协议 %q 不受支持。", name, raw),
			fmt.Errorf("mcp server %q unsupported transport %q", name, raw),
		)
	}
}

func validateBaseURL(providerID, raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsFunc(trimmed, unicode.IsControl) {
		return "", core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("服务商 %q 缺少合法的 baseUrl。", providerID),
			fmt.Errorf("provider %q baseUrl is required", providerID),
		)
	}
	normalized := strings.TrimRight(trimmed, "/")
	parsed, err := url.Parse(normalized)
	if err != nil ||
		strings.ContainsAny(normalized, "?#") ||
		parsed.User != nil ||
		parsed.Hostname() == "" ||
		(parsed.Scheme != "http" && parsed.Scheme != "https") {
		return "", core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("服务商 %q 的 baseUrl 必须是合法的 http/https 地址。", providerID),
			fmt.Errorf("provider %q baseUrl must be http/https without userinfo/query/fragment", providerID),
		)
	}
	return normalized, nil
}

func validateHTTPHeaders(headers map[string]string, owner string) error {
	for k, v := range headers {
		if !validHTTPHeaderName(k) {
			return core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("%s 包含非法的 HTTP 请求头名称。", owner),
				fmt.Errorf("%s has invalid HTTP header name", owner),
			)
		}
		if strings.ContainsAny(v, "\r\n\x00") {
			return core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("%s 的 HTTP 请求头 %q 包含非法控制字符。", owner, k),
				fmt.Errorf("%s header %q contains invalid control characters", owner, k),
			)
		}
	}
	return nil
}

func validHTTPHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c <= 0x20 || c >= 0x7f || strings.ContainsRune("()<>@,;:\\\"/[]?={}", rune(c)) {
			return false
		}
	}
	return true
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
		if !isAlphaNum && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

func validQuietHours(window string) bool {
	start, end, ok := strings.Cut(window, "-")
	if !ok {
		return false
	}
	return validClockHM(strings.TrimSpace(start)) && validClockHM(strings.TrimSpace(end))
}

func validClockHM(value string) bool {
	if len(value) != 5 || value[2] != ':' {
		return false
	}
	h, err1 := strconv.Atoi(value[:2])
	m, err2 := strconv.Atoi(value[3:])
	return err1 == nil && err2 == nil && h >= 0 && h <= 23 && m >= 0 && m <= 59
}
