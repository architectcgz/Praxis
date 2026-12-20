package config

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"praxis/core"
	"praxis/internal/platform"
)

const maxConfigFileBytes = 4 << 20

// QQMarkdownMode 控制 QQ 通道 Markdown 发送与自动探测降级策略。
type QQMarkdownMode string

const (
	QQMarkdownAuto QQMarkdownMode = "auto"
	QQMarkdownOn   QQMarkdownMode = "on"
	QQMarkdownOff  QQMarkdownMode = "off"
)

// QQConfig 保存单个 QQ 官方机器人的连接凭据、主人标识与流式/防抖参数。
type QQConfig struct {
	Enabled          bool
	AppID            string
	ClientSecret     string
	OwnerOpenID      string
	Stream           bool
	Markdown         QQMarkdownMode
	StreamIntervalMS int
	DebounceMS       int
	Sandbox          bool
}

// TelegramConfig 保存单个 Telegram Bot 的凭据、主人标识、允许群组与流式/防抖/防循环参数。
type TelegramConfig struct {
	Enabled          bool
	BotToken         string
	OwnerUserID      string
	AllowedGroupIDs  []string
	Stream           bool
	StreamIntervalMS int
	DebounceMS       int
	GroupMaxBotHops  int
	APIBaseURL       string
}

// ApprovalConfig 保存交互式工具审批门控的超时、白名单与自动审核模型参数。
type ApprovalConfig struct {
	Mode           core.ApprovalMode
	Timeout        time.Duration
	Allowlist      []string
	ReviewModel    string
	MaxAutoRetries int
}

// HeartbeatConfig 保存主动关怀心跳开关、空闲门槛、冷却周期与免打扰时段。
type HeartbeatConfig struct {
	Enabled         bool
	IntervalMinutes int
	MinIdleMinutes  int
	CooldownMinutes int
	QuietHours      string
	MaxPerDay       int
}

// ProactiveConfig 保存定时任务与主动关怀的默认时区、漏触发容忍期及心跳策略。
type ProactiveConfig struct {
	Timezone              string
	Location              *time.Location
	MissedOnceTTL         time.Duration
	DefaultSchedulePolicy core.ScheduleApprovalPolicy
	Heartbeat             HeartbeatConfig
}

// ProxyMode 标识上游模型与外网访问的代理策略。
type ProxyMode string

const (
	ProxyModeEnvironment ProxyMode = "environment"
	ProxyModeDirect      ProxyMode = "direct"
	ProxyModeExplicit    ProxyMode = "explicit"
)

// ProxyConfig 保存加载期已校验解析的网络代理配置。
type ProxyConfig struct {
	Mode ProxyMode
	URL  *url.URL
}

// SkillsConfig 保存技能发现相关的安全白名单配置。
type SkillsConfig struct {
	TrustedWorkspaces []string
}

// RoomsConfig 保存单轮对话超时与记忆注入字节上限。
type RoomsConfig struct {
	TurnTimeout         time.Duration
	ProfileBudgetBytes  int
	RoomMemoryMaxBytes  int
	AgentMemoryMaxBytes int
}

// MCPTransport 表示标准 MCP Server 使用的传输方式。
type MCPTransport string

const (
	MCPTransportStdio          MCPTransport = "stdio"
	MCPTransportStreamableHTTP MCPTransport = "streamable_http"
)

// MCPServerConfig 保存单个 MCP Server 的传输参数、超时、工具过滤与安全注解策略。
type MCPServerConfig struct {
	Name          string
	Enabled       bool
	Transport     MCPTransport
	Executable    string
	Args          []string
	Env           map[string]string
	WorkDir       string
	URL           string
	Headers       map[string]string
	Timeout       time.Duration
	TrustReadOnly bool
	AllowTools    []string
	DenyTools     []string
}

// MCPConfig 保存按名称升序冻结的全部 MCP Server 配置。
type MCPConfig struct {
	Servers []MCPServerConfig
}

// HumanLikeDeliveryMode 控制私聊出站节奏策略：auto（闲聊连发+技术流式）、burst（始终分条）或 stream（始终流式）。
type HumanLikeDeliveryMode string

const (
	HumanLikeDeliveryAuto   HumanLikeDeliveryMode = "auto"
	HumanLikeDeliveryBurst  HumanLikeDeliveryMode = "burst"
	HumanLikeDeliveryStream HumanLikeDeliveryMode = "stream"
)

// HumanLikeDeliveryConfig 保存闲聊多气泡拆句、去句号与拟人打字停顿参数。
type HumanLikeDeliveryConfig struct {
	Mode              HumanLikeDeliveryMode
	MaxBubbles        int
	BurstMaxRunes     int
	StripCasualPeriod bool
	MinDelayMS        int
	PerRuneDelayMS    int
	MaxDelayMS        int
}

// HumanLikeMoodConfig 保存情绪状态机开关与指数半衰期参数。
type HumanLikeMoodConfig struct {
	Enabled                  bool
	ValenceHalfLifeHours     float64
	PlayfulnessHalfLifeHours float64
}

// HumanLikeConfig 保存独立拟人陪伴子系统的总开关、后台模型、出站节奏与情绪状态配置。
type HumanLikeConfig struct {
	Enabled      bool
	UtilityModel string
	Delivery     HumanLikeDeliveryConfig
	Mood         HumanLikeMoodConfig
}

// Snapshot 是配置加载并交叉校验完成后的全进程不可变配置快照，运行期可无锁读取。
type Snapshot struct {
	Root      DataRoot
	WorkDir   string
	Catalog   *core.ModelCatalog
	Agents    core.AgentDefinitions
	Telegram  TelegramConfig
	QQ        QQConfig
	Approval  ApprovalConfig
	Proactive ProactiveConfig
	Proxy     ProxyConfig
	Skills    SkillsConfig
	Rooms     RoomsConfig
	MCP       MCPConfig
	HumanLike HumanLikeConfig
}

// Holder 以 atomic.Pointer 包装不可变配置快照，支持热路径无锁读取与 /reload 原子切换。
type Holder struct {
	root    DataRoot
	current atomic.Pointer[Snapshot]
}

// NewHolder 用初始只读配置快照构造热重载容器。
func NewHolder(initial *Snapshot) *Holder {
	h := &Holder{}
	if initial != nil {
		h.root = initial.Root
	}
	h.current.Store(initial)
	return h
}

// Get 无锁读取当前生效的只读配置快照。
func (h *Holder) Get() *Snapshot {
	if h == nil {
		return nil
	}
	return h.current.Load()
}

func (h *Holder) swap(next *Snapshot) {
	if h == nil || next == nil {
		return
	}
	h.current.Store(next)
}

// Reload 从磁盘重新加载并校验全部配置，仅在完全通过后原子切换当前快照。
func (h *Holder) Reload(ctx context.Context) (*Snapshot, error) {
	next, err := Load(ctx, h.root)
	if err != nil {
		return nil, err
	}
	h.swap(next)
	return next, nil
}

// Load 一次性读取 secrets.env、config.yaml 与 agents/*/AGENT.md，完成 ${VAR} 展开与交叉校验。
func Load(ctx context.Context, root DataRoot) (*Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, core.WrapError(core.ErrorKindOf(err), "", err)
	}

	secrets, err := loadSecretsFile(root.SecretsFile)
	if err != nil {
		return nil, err
	}
	agents, err := loadAgents(ctx, root.AgentsDir)
	if err != nil {
		return nil, err
	}

	rawBytes, err := readRegularFile(root.ConfigFile)
	if err != nil {
		return nil, err
	}
	doc, err := decodeConfigYAML(root.ConfigFile, rawBytes, secrets)
	if err != nil {
		return nil, err
	}
	return buildSnapshot(root, doc, agents)
}

func readRegularFile(path string) ([]byte, error) {
	if _, err := platform.LstatFile(path); err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return nil, core.NewError(
				core.ErrNotFound,
				fmt.Sprintf("配置文件不存在：%s", path),
				fmt.Errorf("read config %q: %w", path, err),
			)
		}
		if errors.Is(err, platform.ErrSymlinkNotAllowed) || errors.Is(err, platform.ErrNotRegularFile) {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("配置文件路径不支持符号链接或非常规文件：%s", path),
				fmt.Errorf("inspect config %q: %w", path, err),
			)
		}
		return nil, core.NewError(
			core.ErrInternal,
			fmt.Sprintf("读取配置文件失败：%s", path),
			fmt.Errorf("inspect config %q: %w", path, err),
		)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, core.NewError(
			core.ErrInternal,
			fmt.Sprintf("打开配置文件失败：%s", path),
			fmt.Errorf("open config %q: %w", path, err),
		)
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, maxConfigFileBytes+1))
	if err != nil {
		return nil, core.NewError(
			core.ErrInternal,
			fmt.Sprintf("读取配置文件失败：%s", path),
			fmt.Errorf("read config %q: %w", path, err),
		)
	}
	if len(data) > maxConfigFileBytes {
		return nil, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("配置文件过大（超过 4 MiB）：%s", path),
			fmt.Errorf("config file %q exceeds %d bytes", path, maxConfigFileBytes),
		)
	}
	return data, nil
}

// loadSecretsFile 解析本地 secrets.env；文件不存在时返回空映射，仅使用系统环境变量。
func loadSecretsFile(path string) (map[string]string, error) {
	if _, err := platform.LstatFile(path); err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return nil, nil
		}
		return nil, core.NewError(
			core.ErrInvalidInput,
			"凭据文件 secrets.env 路径异常。",
			fmt.Errorf("inspect secrets file %q: %w", path, err),
		)
	}
	raw, err := readRegularFile(path)
	if err != nil {
		return nil, err
	}
	if !utf8.Valid(raw) {
		return nil, core.NewError(
			core.ErrInvalidInput,
			"凭据文件 secrets.env 必须是有效 UTF-8 编码。",
			fmt.Errorf("secrets file %q is not valid UTF-8", path),
		)
	}

	vars := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(raw))
	lineNum := 0
	for scanner.Scan() {
		lineNum++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("secrets.env 第 %d 行格式非法，应为 KEY=VALUE。", lineNum),
				fmt.Errorf("invalid secrets.env line %d", lineNum),
			)
		}
		key = strings.TrimSpace(key)
		if !validEnvKey(key) {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("secrets.env 第 %d 行变量名 %q 不合法。", lineNum, key),
				fmt.Errorf("invalid env key %q at secrets.env line %d", key, lineNum),
			)
		}
		vars[key] = unquoteEnvValue(strings.TrimSpace(val))
	}
	if err := scanner.Err(); err != nil {
		return nil, core.NewError(
			core.ErrInternal,
			"读取 secrets.env 失败。",
			fmt.Errorf("scan secrets file %q: %w", path, err),
		)
	}
	return vars, nil
}

func decodeConfigYAML(path string, raw []byte, secrets map[string]string) (configDocument, error) {
	if !utf8.Valid(raw) {
		return configDocument{}, core.NewError(
			core.ErrInvalidInput,
			"config.yaml 必须是有效 UTF-8 编码。",
			fmt.Errorf("config %q must be valid UTF-8", path),
		)
	}
	var rootNode yaml.Node
	if err := yaml.Unmarshal(raw, &rootNode); err != nil {
		return configDocument{}, core.NewError(
			core.ErrInvalidInput,
			"config.yaml 语法解析失败，请检查缩进与字段格式。",
			fmt.Errorf("parse YAML %q: %w", path, err),
		)
	}
	if rootNode.Kind == 0 || len(rootNode.Content) == 0 {
		return configDocument{}, nil
	}
	if rootNode.Content[0].Kind != yaml.MappingNode {
		return configDocument{}, core.NewError(
			core.ErrInvalidInput,
			"config.yaml 顶层必须是键值映射对象。",
			fmt.Errorf("config %q root node must be a YAML mapping", path),
		)
	}

	// 在已解析的 YAML 字符串标量节点上执行 ${VAR} 展开，杜绝密钥中的冒号/换行引发 YAML 注入。
	expandYAMLNode(&rootNode, secrets)

	var doc configDocument
	if err := rootNode.Decode(&doc); err != nil {
		return configDocument{}, core.NewError(
			core.ErrInvalidInput,
			"config.yaml 字段类型不匹配，请检查配置结构。",
			fmt.Errorf("decode YAML %q: %w", path, err),
		)
	}
	return doc, nil
}

func expandYAMLNode(node *yaml.Node, secrets map[string]string) {
	if node == nil {
		return
	}
	if node.Kind == yaml.ScalarNode && node.Tag == "!!str" {
		node.Value = expandEnvVars(node.Value, secrets)
		return
	}
	for _, child := range node.Content {
		expandYAMLNode(child, secrets)
	}
}

// expandEnvVars 展开字符串中的 ${VAR}（优先取 secrets.env 以支持 /reload 生效，其次回退系统环境变量）；
// 支持 $${VAR} 转义为字面量 ${VAR}。
func expandEnvVars(input string, secrets map[string]string) string {
	if !strings.Contains(input, "${") {
		return input
	}
	var out strings.Builder
	out.Grow(len(input))
	for i := 0; i < len(input); {
		if i+2 < len(input) && input[i] == '$' && input[i+1] == '$' && input[i+2] == '{' {
			out.WriteString("${")
			i += 3
			continue
		}
		if i+1 < len(input) && input[i] == '$' && input[i+1] == '{' {
			end := strings.IndexByte(input[i+2:], '}')
			if end > 0 {
				key := input[i+2 : i+2+end]
				if validEnvKey(key) {
					if val, ok := lookupSecret(key, secrets); ok {
						out.WriteString(val)
					}
					i += 2 + end + 1
					continue
				}
			}
		}
		out.WriteByte(input[i])
		i++
	}
	return out.String()
}

func lookupSecret(key string, secrets map[string]string) (string, bool) {
	if val, ok := secrets[key]; ok {
		return val, true
	}
	return os.LookupEnv(key)
}

func validEnvKey(key string) bool {
	if len(key) == 0 {
		return false
	}
	for i := 0; i < len(key); i++ {
		c := key[i]
		isLetter := (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_'
		isDigit := c >= '0' && c <= '9'
		if i == 0 && !isLetter {
			return false
		}
		if !isLetter && !isDigit {
			return false
		}
	}
	return true
}

func unquoteEnvValue(val string) string {
	if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
		return val[1 : len(val)-1]
	}
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		inner := val[1 : len(val)-1]
		replacer := strings.NewReplacer(`\n`, "\n", `\r`, "\r", `\t`, "\t", `\"`, `"`, `\\`, `\`)
		return replacer.Replace(inner)
	}
	return val
}
