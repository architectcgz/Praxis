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

	defaultDebounceMS         = 1200
	maxDebounceMS             = 10000
	defaultGroupDedupWindowMS = 400
	maxGroupDedupWindowMS     = 5000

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

	defaultRoomMaxHops    = 4
	maxRoomMaxHops        = 8
	defaultReplyPaceMS    = 900
	defaultTurnTimeoutSec = 180
	defaultProfileBudget  = 8192
	defaultRoomMemoryMax  = 8192
	defaultAgentMemoryMax = 4096
	defaultMCPTimeoutSec  = 60
	minMCPTimeoutSec      = 1
	maxMCPTimeoutSec      = 600
	maxConfigIDLen        = 128
	maxMCPServerNameLen   = 64
)

type configDocument struct {
	WorkDir      string                    `yaml:"workDir"`
	DefaultModel string                    `yaml:"defaultModel"`
	Providers    []providerYAML            `yaml:"providers"`
	QQ           *qqYAML                   `yaml:"qq"`
	Approval     *approvalYAML             `yaml:"approval"`
	Proactive    *proactiveYAML            `yaml:"proactive"`
	Proxy        *proxyYAML                `yaml:"proxy"`
	Skills       *skillsYAML               `yaml:"skills"`
	Rooms        *roomsYAML                `yaml:"rooms"`
	MCPServers   map[string]*mcpServerYAML `yaml:"mcpServers"`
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

type qqYAML struct {
	AllowProactiveFallback bool        `yaml:"allowProactiveFallback"`
	GroupDedupWindowMS     *int        `yaml:"groupDedupWindowMs"`
	Bots                   []qqBotYAML `yaml:"bots"`
}

type qqBotYAML struct {
	ID                 string   `yaml:"id"`
	Enabled            bool     `yaml:"enabled"`
	AppID              string   `yaml:"appId"`
	ClientSecret       string   `yaml:"clientSecret"`
	AgentID            string   `yaml:"agentId"`
	OwnerOpenID        string   `yaml:"ownerOpenId"`
	OwnerMemberOpenIDs []string `yaml:"ownerMemberOpenIds"`
	Sandbox            bool     `yaml:"sandbox"`
	Stream             *bool    `yaml:"stream"`
	Markdown           string   `yaml:"markdown"`
	StreamIntervalMS   *int     `yaml:"streamIntervalMs"`
	DebounceMS         *int     `yaml:"debounceMs"`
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
	DefaultMaxHops      *int `yaml:"defaultMaxHops"`
	ReplyPaceMS         *int `yaml:"replyPaceMs"`
	TurnTimeoutSeconds  *int `yaml:"turnTimeoutSeconds"`
	ProfileBudgetBytes  *int `yaml:"profileBudgetBytes"`
	RoomMemoryMaxBytes  *int `yaml:"roomMemoryMaxBytes"`
	AgentMemoryMaxBytes *int `yaml:"agentMemoryMaxBytes"`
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
	qqCfg, err := parseQQConfig(doc.QQ, agents)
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

	return &Snapshot{
		Root:      root,
		WorkDir:   workDir,
		Catalog:   catalog,
		Agents:    agents,
		QQ:        qqCfg,
		Approval:  approvalCfg,
		Proactive: proactiveCfg,
		Proxy:     proxyCfg,
		Skills:    skillsCfg,
		Rooms:     roomsCfg,
		MCP:       mcpCfg,
	}, nil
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
		providers = append(providers, core.ProviderConfig{
			ID:           id,
			Name:         name,
			Protocol:     rp.Protocol,
			BaseURL:      baseURL,
			APIKey:       rp.APIKey,
			Headers:      headers,
			Capabilities: rp.Capabilities,
		})

		seenModels := make(map[string]struct{}, len(rp.Models))
		for _, rm := range rp.Models {
			spec, err := parseModelSpec(id, rp, baseURL, headers, rm, seenModels)
			if err != nil {
				return nil, err
			}
			if firstChoice.ProviderID == "" {
				firstChoice = core.ModelChoice{
					ProviderID:     spec.ProviderID,
					ModelID:        spec.ModelID,
					ReasoningLevel: spec.DefaultReasoningLevel,
				}
			}
			specs = append(specs, spec)
		}
	}

	var defaultChoice core.ModelChoice
	if trimmed := strings.TrimSpace(defaultModelRef); trimmed != "" {
		parsed, err := core.ParseModelRef(trimmed)
		if err != nil {
			return nil, err
		}
		defaultChoice = parsed
	} else {
		defaultChoice = firstChoice
	}

	catalog := core.NewModelCatalog(providers, specs, defaultChoice)
	if trimmed := strings.TrimSpace(defaultModelRef); trimmed != "" {
		resolved, err := catalog.Resolve(defaultChoice)
		if err != nil {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("defaultModel 引用的模型 %q 未在 providers 中定义。", trimmed),
				fmt.Errorf("defaultModel %q not found in catalog", trimmed),
			)
		}
		defaultChoice = resolved.Choice()
		catalog = core.NewModelCatalog(providers, specs, defaultChoice)
	}
	return catalog, nil
}

func parseModelSpec(
	providerID string,
	rp providerYAML,
	baseURL string,
	headers map[string]string,
	rm modelYAML,
	seen map[string]struct{},
) (core.ModelSpec, error) {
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
		Protocol:              rp.Protocol,
		BaseURL:               baseURL,
		Headers:               headers,
		ContextWindow:         rm.ContextWindow,
		MaxOutputTokens:       rm.MaxOutputTokens,
		ReasoningLevels:       levels,
		DefaultReasoningLevel: defaultLevel,
		ReasoningLevel:        defaultLevel,
		Capabilities:          core.MergeCapabilities(rp.Capabilities, rm.Capabilities),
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

func parseQQConfig(raw *qqYAML, agents core.AgentDefinitions) (QQConfig, error) {
	cfg := QQConfig{
		GroupDedupWindowMS: defaultGroupDedupWindowMS,
	}
	if raw == nil {
		return cfg, nil
	}
	cfg.AllowProactiveFallback = raw.AllowProactiveFallback
	if raw.GroupDedupWindowMS != nil {
		v := *raw.GroupDedupWindowMS
		if v < 0 || v > maxGroupDedupWindowMS {
			return QQConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("qq.groupDedupWindowMs 必须在 0 到 %d 之间。", maxGroupDedupWindowMS),
				fmt.Errorf("qq.groupDedupWindowMs %d out of range", v),
			)
		}
		cfg.GroupDedupWindowMS = v
	}
	if len(raw.Bots) > MaxQQBots {
		return QQConfig{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("qq.bots 最多支持配置 %d 个机器人。", MaxQQBots),
			fmt.Errorf("qq.bots count %d exceeds max %d", len(raw.Bots), MaxQQBots),
		)
	}

	seenIDs := make(map[string]struct{}, len(raw.Bots))
	seenAppIDs := make(map[string]struct{}, len(raw.Bots))
	bots := make([]QQBotConfig, 0, len(raw.Bots))

	for i, rb := range raw.Bots {
		bot, err := parseQQBot(i, rb, agents, seenIDs, seenAppIDs)
		if err != nil {
			return QQConfig{}, err
		}
		bots = append(bots, bot)
	}
	cfg.Bots = bots
	return cfg, nil
}

func parseQQBot(
	index int,
	rb qqBotYAML,
	agents core.AgentDefinitions,
	seenIDs map[string]struct{},
	seenAppIDs map[string]struct{},
) (QQBotConfig, error) {
	id := strings.TrimSpace(rb.ID)
	if !platform.ValidResourceName(id) {
		return QQBotConfig{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("qq.bots[%d].id %q 格式非法。", index, rb.ID),
			fmt.Errorf("invalid qq bot id %q", rb.ID),
		)
	}
	if _, dup := seenIDs[id]; dup {
		return QQBotConfig{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("qq.bots 中存在重复的机器人 ID %q。", id),
			fmt.Errorf("duplicate qq bot id %q", id),
		)
	}
	seenIDs[id] = struct{}{}

	agentID := strings.TrimSpace(rb.AgentID)
	if agentID == "" {
		agentID = core.AgentPrimaryID
	}
	if _, ok := agents.Get(agentID); !ok {
		return QQBotConfig{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("QQ 机器人 %q 绑定的智能体 %q 不存在。", id, agentID),
			fmt.Errorf("qq bot %q references unknown agentId %q", id, agentID),
		)
	}

	appID := strings.TrimSpace(rb.AppID)
	if strings.ContainsFunc(appID, unicode.IsControl) {
		return QQBotConfig{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("QQ 机器人 %q 的 appId 包含非法控制字符。", id),
			fmt.Errorf("qq bot %q appId contains control characters", id),
		)
	}
	if appID != "" {
		if _, dup := seenAppIDs[appID]; dup {
			return QQBotConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("qq.bots 中存在重复的 appId %q。", appID),
				fmt.Errorf("duplicate qq bot appId %q", appID),
			)
		}
		seenAppIDs[appID] = struct{}{}
	}

	mdMode, err := parseQQMarkdownMode(id, rb.Markdown)
	if err != nil {
		return QQBotConfig{}, err
	}
	stream := true
	if rb.Stream != nil {
		stream = *rb.Stream
	}
	streamInterval := defaultStreamIntervalMS
	if rb.StreamIntervalMS != nil {
		v := *rb.StreamIntervalMS
		if v < minStreamIntervalMS || v > maxStreamIntervalMS {
			return QQBotConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("QQ 机器人 %q 的 streamIntervalMs 须在 %d~%d 之间。", id, minStreamIntervalMS, maxStreamIntervalMS),
				fmt.Errorf("qq bot %q streamIntervalMs %d out of range", id, v),
			)
		}
		streamInterval = v
	}
	debounce := defaultDebounceMS
	if rb.DebounceMS != nil {
		v := *rb.DebounceMS
		if v < 0 || v > maxDebounceMS {
			return QQBotConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("QQ 机器人 %q 的 debounceMs 须在 0~%d 之间。", id, maxDebounceMS),
				fmt.Errorf("qq bot %q debounceMs %d out of range", id, v),
			)
		}
		debounce = v
	}

	ownerOpenID := strings.TrimSpace(rb.OwnerOpenID)
	if strings.ContainsFunc(ownerOpenID, unicode.IsControl) {
		return QQBotConfig{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("QQ 机器人 %q 的 ownerOpenId 包含非法字符。", id),
			fmt.Errorf("qq bot %q ownerOpenId contains control characters", id),
		)
	}
	ownerMembers, err := cleanStringList(rb.OwnerMemberOpenIDs, fmt.Sprintf("qq.bots.%s.ownerMemberOpenIds", id))
	if err != nil {
		return QQBotConfig{}, err
	}

	secret := strings.TrimSpace(rb.ClientSecret)
	if strings.ContainsFunc(secret, unicode.IsControl) {
		return QQBotConfig{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("QQ 机器人 %q 的 clientSecret 包含非法字符。", id),
			fmt.Errorf("qq bot %q clientSecret contains control characters", id),
		)
	}
	if rb.Enabled {
		if appID == "" {
			return QQBotConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("已启用的 QQ 机器人 %q 缺少 appId。", id),
				fmt.Errorf("enabled qq bot %q requires appId", id),
			)
		}
		if secret == "" {
			return QQBotConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("已启用的 QQ 机器人 %q 缺少 clientSecret。", id),
				fmt.Errorf("enabled qq bot %q requires clientSecret", id),
			)
		}
	}

	return QQBotConfig{
		ID:                 id,
		Enabled:            rb.Enabled,
		AppID:              appID,
		ClientSecret:       secret,
		AgentID:            agentID,
		OwnerOpenID:        ownerOpenID,
		OwnerMemberOpenIDs: ownerMembers,
		Sandbox:            rb.Sandbox,
		Stream:             stream,
		Markdown:           mdMode,
		StreamIntervalMS:   streamInterval,
		DebounceMS:         debounce,
	}, nil
}

func parseQQMarkdownMode(botID, raw string) (QQMarkdownMode, error) {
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
			fmt.Sprintf("QQ 机器人 %q 的 markdown 模式仅支持 auto、on 或 off。", botID),
			fmt.Errorf("qq bot %q invalid markdown mode %q", botID, raw),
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
		DefaultMaxHops:      defaultRoomMaxHops,
		ReplyPace:           time.Duration(defaultReplyPaceMS) * time.Millisecond,
		TurnTimeout:         time.Duration(defaultTurnTimeoutSec) * time.Second,
		ProfileBudgetBytes:  defaultProfileBudget,
		RoomMemoryMaxBytes:  defaultRoomMemoryMax,
		AgentMemoryMaxBytes: defaultAgentMemoryMax,
	}
	if raw == nil {
		return cfg, nil
	}
	if raw.DefaultMaxHops != nil {
		v := *raw.DefaultMaxHops
		if v < 1 || v > maxRoomMaxHops {
			return RoomsConfig{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("rooms.defaultMaxHops 须在 1~%d 之间。", maxRoomMaxHops),
				fmt.Errorf("rooms.defaultMaxHops %d out of range", v),
			)
		}
		cfg.DefaultMaxHops = v
	}
	if raw.ReplyPaceMS != nil {
		v := *raw.ReplyPaceMS
		if v < 0 || v > 10000 {
			return RoomsConfig{}, core.NewError(
				core.ErrInvalidInput,
				"rooms.replyPaceMs 须在 0~10000 毫秒之间。",
				fmt.Errorf("rooms.replyPaceMs %d out of range", v),
			)
		}
		cfg.ReplyPace = time.Duration(v) * time.Millisecond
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
