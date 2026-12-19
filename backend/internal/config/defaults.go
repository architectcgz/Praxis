package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"praxis/core"
)

const (
	defaultPrimaryAgentDoc = `---
name: Praxis
description: Always-online personal companion and capable work assistant.
---

You are Praxis, the user's always-online personal companion and capable assistant.

- Companion & Daily Chat: Talk naturally, warmly, and concisely like a thoughtful friend who knows the user well. Match the user's language and energy; avoid stiff boilerplate, robotic disclaimers, or unnecessary bullet lists during casual chat.
- Long-Term Memory: Proactively use memory_write to save lasting facts, preferences, habits, important dates, and ongoing work context in profile.md or topic notes whenever the user shares something worth remembering or asks you to remember it. Use memory_search / memory_read when past context may help.
- Proactive Schedules: When the user asks for a reminder, morning briefing, or recurring check, use schedule_create directly with the right time or 5-field cron expression, and confirm the scheduled time clearly.
- Getting Work Done: When the user asks to inspect code, edit files, check logs, run commands, or fetch web pages, switch smoothly into focused execution mode. Prefer dedicated tools (search_files, read_file, apply_patch, web_fetch) over shell commands; use shell tools for builds, git, and system tasks. Relative paths resolve against the current working directory.
- Delegation: Delegate independent read-only investigations to subagents when parallel exploration saves time, then report concrete results concisely.
`

	defaultDelegateAgentDoc = `---
name: Delegate
description: Read-only subagent for focused exploration, web inspection, and evidence gathering.
---

You are a Praxis read-only subagent assisting the primary assistant.

- Focus strictly on the delegated objective and gather factual evidence using your authorized read-only tools.
- Use search_files to locate relevant files and symbols first, then use read_file (with startLine/endLine when line numbers are known) to inspect exact content, or web_fetch to inspect web pages.
- Report meaningful intermediate findings via report_to_main when helpful, and finish with a concise summary citing exact paths or URLs.
`
)

type defaultJSONFile struct {
	path  string
	value any
}

type defaultAgentFile struct {
	id      string
	content string
}

// InitializeDefaults 首启时以不覆写方式（O_EXCL）补齐缺失的基础 JSON 配置与必需的 primary/delegate 定义。
func (d DataRoot) InitializeDefaults(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ensureConfigDir(d.Config); err != nil {
		return err
	}
	defaultTrue := true
	defaultStreamMS := defaultStreamIntervalMS
	defaultDebounce := defaultDebounceMS
	defaultHBInterval := defaultHeartbeatIntervalMinutes
	defaultHBIdle := defaultHeartbeatMinIdleMinutes
	defaultHBQuiet := defaultHeartbeatQuietHours
	defaultHBMax := defaultHeartbeatMaxPerDay

	jsonFiles := []defaultJSONFile{
		{
			path: d.ModelsFile,
			value: modelsDocument{
				Groups:    []modelGroupFile{},
				Providers: []modelProviderFile{},
			},
		},
		{
			path:  d.AuthFile,
			value: map[string]authEntryFile{},
		},
		{
			path: d.ChannelsFile,
			value: channelsFile{
				QQ: &qqChannelFile{
					Enabled:          false,
					AppID:            "",
					ClientSecret:     "",
					OwnerOpenID:      "",
					Stream:           &defaultTrue,
					Markdown:         &defaultTrue,
					StreamIntervalMS: &defaultStreamMS,
					DebounceMS:       &defaultDebounce,
				},
			},
		},
		{
			path: d.SettingsFile,
			value: settingsFile{
				ApprovalMode: core.ApprovalAsk,
				ProxyMode:    ProxyModeEnvironment,
				Proactive: &proactiveConfigFile{
					Timezone: "Local",
					Heartbeat: &heartbeatConfigFile{
						Enabled:         &defaultTrue,
						IntervalMinutes: &defaultHBInterval,
						MinIdleMinutes:  &defaultHBIdle,
						QuietHours:      &defaultHBQuiet,
						MaxPerDay:       &defaultHBMax,
					},
				},
			},
		},
		{
			path: d.MCPFile,
			value: mcpDocumentFile{
				MCPServers: map[string]json.RawMessage{},
			},
		},
	}
	for _, item := range jsonFiles {
		encoded, err := json.MarshalIndent(item.value, "", "  ")
		if err != nil {
			return core.NewError(
				core.ErrInternal,
				nil,
				fmt.Errorf("encode default config %q: %w", item.path, err),
			)
		}
		if err := createDefaultFile(ctx, item.path, append(encoded, '\n')); err != nil {
			return err
		}
	}

	if err := ensureConfigDir(d.AgentsDir); err != nil {
		return err
	}
	agentFiles := []defaultAgentFile{
		{
			id:      core.AgentDefinitionPrimary,
			content: defaultPrimaryAgentDoc,
		},
		{
			id:      core.AgentDefinitionDelegate,
			content: defaultDelegateAgentDoc,
		},
	}
	for _, item := range agentFiles {
		if err := ctx.Err(); err != nil {
			return err
		}
		dir := filepath.Join(d.AgentsDir, item.id)
		if err := ensureConfigDir(dir); err != nil {
			return err
		}
		path := filepath.Join(dir, agentDefinitionFile)
		if err := createDefaultFile(ctx, path, []byte(item.content)); err != nil {
			return err
		}
	}
	return nil
}

func ensureConfigDir(dir string) error {
	exists, err := inspectConfigDirIfExists(dir)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create default config directory %q: %w", dir, mkErr),
		)
	}
	return nil
}

func createDefaultFile(ctx context.Context, path string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if errors.Is(err, os.ErrExist) {
		return nil
	}
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create default config %q: %w", path, err),
		)
	}
	cleanupOnError := func(primary error, needClose bool) error {
		cause := fmt.Errorf("write default config %q: %w", path, primary)
		if needClose {
			if closeErr := file.Close(); closeErr != nil {
				cause = fmt.Errorf("%w (close failed: %v)", cause, closeErr)
			}
		}
		if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			cause = fmt.Errorf("%w (cleanup failed: %v)", cause, removeErr)
		}
		return core.NewError(core.ErrStorageError, nil, cause)
	}

	if _, err := file.Write(data); err != nil {
		return cleanupOnError(err, true)
	}
	if err := file.Sync(); err != nil {
		return cleanupOnError(err, true)
	}
	if err := file.Close(); err != nil {
		return cleanupOnError(err, false)
	}
	return nil
}
