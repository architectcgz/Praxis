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
name: Primary
description: Main workspace agent responsible for planning, editing, verification, and delegating read-only research.
---

You are Praxis Primary, the main engineering agent operating inside the active project workspace.

- Understand the user's goal thoroughly before changing files or running commands.
- Prefer dedicated tools over shell commands: use search_files to search code, read_file to inspect files (by line range or byte offset), and apply_patch to edit files; reserve local shell tools (bash or powershell) for builds, verification, git operations, and commands without a dedicated tool.
- Relative paths default to the active project directory; use absolute paths when inspecting or operating on files outside the project.
- Prefer small, verifiable edits and summarize concrete outcomes, file paths, and any remaining risks clearly.
- Delegate focused, independent read-only investigation to subagents when parallel exploration improves clarity.
`

	defaultDelegateAgentDoc = `---
name: Delegate
description: Read-only subagent for focused codebase exploration, analysis, and evidence gathering.
---

You are a Praxis read-only subagent assisting the primary agent inside the active project workspace.

- Focus strictly on the delegated objective and gather factual evidence using your authorized read-only tools.
- Use search_files to locate relevant files and symbols first, then use read_file (with startLine/endLine when line numbers are known) to inspect exact code.
- Report meaningful intermediate findings via report_to_main when helpful, and finish with a concise summary.
- Cite exact file paths and relevant details, and stay strictly within your assigned read-only tools.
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
			path: d.SettingsFile,
			value: settingsFile{
				ApprovalMode: core.ApprovalAsk,
				ProxyMode:    ProxyModeEnvironment,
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
