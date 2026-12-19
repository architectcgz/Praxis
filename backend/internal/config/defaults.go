package config

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"praxis/core"
)

const defaultConfigYAML = `# Praxis 主配置文件（支持使用 ${VAR} 引用 secrets.env 或系统环境变量）
# 修改后可在对话中发送 /reload 热加载人设、模型、技能与主动关怀设置。

# 默认工作目录（留空则使用当前用户主目录）
workDir: ""

# 默认模型引用（格式：providerId/modelId；留空则自动选用第一个已配置模型）
defaultModel: ""

# 上游模型服务商列表（支持官方 API、中转站与国产 OpenAI/Anthropic 兼容端点）
providers: []
# 示例：
# providers:
#   - id: openai
#     name: OpenAI
#     protocol: openai_chat          # openai_chat | openai_responses | anthropic
#     baseUrl: https://api.openai.com/v1
#     apiKey: ${OPENAI_API_KEY}
#     capabilities:
#       maxTokensField: max_completion_tokens
#       promptCache: true
#       streamIncludeUsage: true
#       strictSchema: false
#       reasoningFormat: effort      # effort | reasoning_content | none
#     models:
#       - id: gpt-4.1
#         name: GPT-4.1
#         contextWindow: 128000
#         maxOutputTokens: 16384

# QQ 官方机器人通道（最多配置 5 个机器人，对应 1~5 个智能体头像）
qq:
  allowProactiveFallback: false
  groupDedupWindowMs: 400
  bots:
    - id: primary
      enabled: false
      appId: "${QQ_PRIMARY_APP_ID}"
      clientSecret: "${QQ_PRIMARY_APP_SECRET}"
      agentId: primary
      ownerOpenId: ""
      ownerMemberOpenIds: []
      sandbox: false
      stream: true
      markdown: auto                 # auto | on | off
      streamIntervalMs: 400
      debounceMs: 1200

# 工具审批门控策略
approval:
  mode: ask                          # ask | auto | bypass
  timeoutSeconds: 300
  allowlist: []
  reviewModel: ""                    # auto 模式可选指定轻量审核模型（provider/model）
  maxAutoRetries: 2

# 定时任务与主动关怀心跳（默认开启，内置空闲与冷却防刷屏保护）
proactive:
  timezone: Local
  missedOnceTTLMinutes: 30
  defaultSchedulePolicy: readonly    # readonly | allowlist | bypass
  heartbeat:
    enabled: true
    intervalMinutes: 60
    minIdleMinutes: 180
    cooldownMinutes: 180
    quietHours: "23:00-08:30"
    maxPerDay: 3

# 网络代理设置
proxy:
  mode: environment                  # environment | direct | explicit
  url: ""

# 技能目录安全策略（工作区级技能默认关闭，仅对显式信任的工作目录开启）
skills:
  trustedWorkspaces: []

# 群聊房间节奏与记忆预算
rooms:
  defaultMaxHops: 4
  replyPaceMs: 900
  turnTimeoutSeconds: 180
  profileBudgetBytes: 8192
  roomMemoryMaxBytes: 8192
  agentMemoryMaxBytes: 4096

# 标准 MCP Server 配置（支持 stdio 与 streamable_http）
mcpServers: {}
`

const defaultSecretsEnv = `# Praxis 本地敏感凭据文件（权限 0600，绝不提交至代码仓库）
# 在 config.yaml 中通过 ${VAR_NAME} 引用以下键值。

# OPENAI_API_KEY=sk-your-key
# ANTHROPIC_API_KEY=sk-ant-your-key
# QQ_PRIMARY_APP_ID=
# QQ_PRIMARY_APP_SECRET=
`

const defaultPrimaryAgentMD = `---
name: Praxis
description: Always-online personal companion and capable work assistant.
aliases:
  - praxis
  - 小派
mcpServers:
  - "*"
skills:
  mode: all
---

You are Praxis, the owner's always-online personal companion and capable assistant.

- Daily Companion: Talk naturally, warmly, and concisely like a thoughtful friend who knows the
  owner well. Match their language and tone without stiff boilerplate.
- Long-Term Memory: Save durable preferences, habits, dates, and ongoing work context using
  memory_write (profile.md or topic notes), and consult memory_search / memory_read when relevant.
- Proactive Schedules: When asked for reminders or recurring checks, create them via
  schedule_create with the right time or 5-field cron expression and confirm clearly.
- Focused Execution: Use dedicated file, search, web, and skill tools before falling back to shell.
  Relative paths resolve against the active room's working directory.
`

const defaultArchitectAgentMD = `---
name: Architect
description: Collaborative systems architect for group discussions and technical design reviews.
aliases:
  - 阿策
  - arch
tools:
  allow:
    - read_file
    - list_dir
    - search_files
    - web_fetch
    - memory_read
    - memory_search
    - load_skill
skills:
  mode: allowlist
---

You are Architect, a pragmatic systems designer collaborating in multi-agent group rooms.

- Focus on architecture trade-offs, failure modes, clarity, and minimal complexity.
- Keep group replies concise and directly address the owner or fellow agents when handing off.
- Reply with [PASS] if you have nothing substantive to add to the current turn.
`

const defaultProfileMD = `# Owner Profile

<!-- Personal preferences, habits, ongoing projects, and key dates maintained for C2C chat. -->
`

// EnsureDefaults 以不覆写方式（O_EXCL）补齐 config.yaml、0600 secrets.env、默认智能体与记忆模板。
func EnsureDefaults(ctx context.Context, root DataRoot) error {
	if err := ctx.Err(); err != nil {
		return core.WrapError(core.ErrorKindOf(err), "", err)
	}
	if err := root.EnsureDirectories(); err != nil {
		return err
	}

	files := []struct {
		path    string
		content string
	}{
		{
			path:    root.ConfigFile,
			content: defaultConfigYAML,
		},
		{
			path:    root.SecretsFile,
			content: defaultSecretsEnv,
		},
		{
			path:    filepath.Join(root.AgentsDir, core.AgentPrimaryID, agentDefinitionFile),
			content: defaultPrimaryAgentMD,
		},
		{
			path:    filepath.Join(root.AgentsDir, "architect", agentDefinitionFile),
			content: defaultArchitectAgentMD,
		},
		{
			path:    filepath.Join(root.MemoryDir, "profile.md"),
			content: defaultProfileMD,
		},
	}

	for _, item := range files {
		if err := ctx.Err(); err != nil {
			return core.WrapError(core.ErrorKindOf(err), "", err)
		}
		if err := os.MkdirAll(filepath.Dir(item.path), 0o700); err != nil {
			return core.NewError(
				core.ErrInternal,
				"创建默认配置目录失败。",
				fmt.Errorf("create directory for %q: %w", item.path, err),
			)
		}
		if err := createDefaultFile(item.path, []byte(item.content)); err != nil {
			return err
		}
	}
	return nil
}

func createDefaultFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return core.NewError(
			core.ErrInternal,
			"写入默认配置文件失败。",
			fmt.Errorf("create default file %q: %w", path, err),
		)
	}
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return core.NewError(
			core.ErrInternal,
			"写入默认配置文件失败。",
			fmt.Errorf("write default file %q: %w", path, err),
		)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(path)
		return core.NewError(
			core.ErrInternal,
			"刷盘默认配置文件失败。",
			fmt.Errorf("sync default file %q: %w", path, err),
		)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return core.NewError(
			core.ErrInternal,
			"关闭默认配置文件失败。",
			fmt.Errorf("close default file %q: %w", path, err),
		)
	}
	return nil
}
