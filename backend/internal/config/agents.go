package config

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	agentDefinitionFile = "AGENT.md"
	maxAgentIDLen       = 64
)

type agentFrontmatter struct {
	Name           string           `yaml:"name"`
	Description    string           `yaml:"description"`
	Aliases        []string         `yaml:"aliases"`
	Model          string           `yaml:"model"`
	ReasoningLevel string           `yaml:"reasoningLevel"`
	Tools          core.ToolFilter  `yaml:"tools"`
	MCPServers     []string         `yaml:"mcpServers"`
	Skills         core.SkillFilter `yaml:"skills"`
}

// loadAgents 扫描 agents/<id>/AGENT.md 并核验必需存在 primary 智能体定义。
func loadAgents(ctx context.Context, agentsDir string) (core.AgentDefinitions, error) {
	if err := ctx.Err(); err != nil {
		return core.AgentDefinitions{}, core.WrapError(core.ErrorKindOf(err), "", err)
	}
	if _, err := platform.LstatDir(agentsDir); err != nil {
		return core.AgentDefinitions{}, core.NewError(
			core.ErrInvalidInput,
			"智能体配置目录缺失或不可访问。",
			fmt.Errorf("inspect agents directory %q: %w", agentsDir, err),
		)
	}

	entries, err := os.ReadDir(agentsDir)
	if err != nil {
		return core.AgentDefinitions{}, core.NewError(
			core.ErrInternal,
			"读取智能体配置目录失败。",
			fmt.Errorf("read agents directory %q: %w", agentsDir, err),
		)
	}

	definitions := make([]core.AgentDefinition, 0, len(entries))
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return core.AgentDefinitions{}, core.WrapError(core.ErrorKindOf(err), "", err)
		}
		entryPath := filepath.Join(agentsDir, entry.Name())
		if platform.IsLinkMode(entry.Type()) {
			return core.AgentDefinitions{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("智能体目录 %q 不允许为符号链接。", entry.Name()),
				fmt.Errorf("agent directory %q cannot be a symlink", entryPath),
			)
		}
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		if !validAgentID(id) {
			return core.AgentDefinitions{}, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("智能体标识 %q 格式非法。", id),
				fmt.Errorf("invalid agent id %q", id),
			)
		}
		agentPath := filepath.Join(entryPath, agentDefinitionFile)
		raw, err := readRegularFile(agentPath)
		if err != nil {
			return core.AgentDefinitions{}, err
		}
		def, err := parseAgentMarkdown(id, agentPath, raw)
		if err != nil {
			return core.AgentDefinitions{}, err
		}
		definitions = append(definitions, def)
	}

	result := core.NewAgentDefinitions(definitions)
	if _, ok := result.Get(core.AgentPrimaryID); !ok {
		return core.AgentDefinitions{}, core.NewError(
			core.ErrInvalidInput,
			"缺少必需的 primary 主智能体定义（agents/primary/AGENT.md）。",
			errors.New("required primary agent definition is missing"),
		)
	}
	return result, nil
}

func parseAgentMarkdown(id, path string, raw []byte) (core.AgentDefinition, error) {
	if !utf8.Valid(raw) {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体文件 %s 不是有效的 UTF-8 文本。", path),
			fmt.Errorf("agent %q must be valid UTF-8", path),
		)
	}
	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	rest, ok := strings.CutPrefix(content, "---\n")
	if !ok {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 缺少 YAML frontmatter 头部。", id),
			fmt.Errorf("agent %q missing YAML frontmatter start", path),
		)
	}
	header, body, ok := strings.Cut(rest, "\n---\n")
	if !ok {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 的 YAML frontmatter 缺少结束分隔线。", id),
			fmt.Errorf("agent %q missing YAML frontmatter end", path),
		)
	}

	decoder := yaml.NewDecoder(strings.NewReader(header))
	var fm agentFrontmatter
	if err := decoder.Decode(&fm); err != nil && !errors.Is(err, io.EOF) {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 的 frontmatter YAML 语法错误。", id),
			fmt.Errorf("decode agent %q frontmatter: %w", path, err),
		)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 的 frontmatter 只能包含单个 YAML 文档。", id),
			fmt.Errorf("agent %q frontmatter has trailing YAML document", path),
		)
	}

	name := strings.TrimSpace(fm.Name)
	if name == "" || strings.ContainsFunc(name, unicode.IsControl) {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 缺少有效名称。", id),
			fmt.Errorf("agent %q name is required and must not contain control chars", id),
		)
	}
	description := strings.TrimSpace(fm.Description)
	if strings.ContainsFunc(description, unicode.IsControl) {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 的 description 包含非法控制字符。", id),
			fmt.Errorf("agent %q description contains control chars", id),
		)
	}
	instructions := strings.TrimSpace(body)
	if instructions == "" {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 的人设正文不能为空。", id),
			fmt.Errorf("agent %q body instructions are required", id),
		)
	}

	aliases, err := cleanStringList(fm.Aliases, fmt.Sprintf("agent %q aliases", id))
	if err != nil {
		return core.AgentDefinition{}, err
	}
	allowTools, err := cleanStringList(fm.Tools.Allow, fmt.Sprintf("agent %q tools.allow", id))
	if err != nil {
		return core.AgentDefinition{}, err
	}
	denyTools, err := cleanStringList(fm.Tools.Deny, fmt.Sprintf("agent %q tools.deny", id))
	if err != nil {
		return core.AgentDefinition{}, err
	}
	mcpServers, err := cleanStringList(fm.MCPServers, fmt.Sprintf("agent %q mcpServers", id))
	if err != nil {
		return core.AgentDefinition{}, err
	}
	includeSkills, err := cleanStringList(fm.Skills.Include, fmt.Sprintf("agent %q skills.include", id))
	if err != nil {
		return core.AgentDefinition{}, err
	}
	excludeSkills, err := cleanStringList(fm.Skills.Exclude, fmt.Sprintf("agent %q skills.exclude", id))
	if err != nil {
		return core.AgentDefinition{}, err
	}

	skillMode := core.SkillMode(strings.TrimSpace(string(fm.Skills.Mode)))
	if skillMode == "" {
		if id == core.AgentPrimaryID {
			skillMode = core.SkillModeAll
		} else {
			skillMode = core.SkillModeAllowlist
		}
	} else if !skillMode.Valid() {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 的 skills.mode 仅支持 all、allowlist 或 none。", id),
			fmt.Errorf("agent %q has invalid skills.mode %q", id, skillMode),
		)
	}

	modelRef := strings.TrimSpace(fm.Model)
	reasoningLevel := strings.TrimSpace(fm.ReasoningLevel)
	if strings.ContainsFunc(modelRef, unicode.IsControl) || strings.ContainsFunc(reasoningLevel, unicode.IsControl) {
		return core.AgentDefinition{}, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("智能体 %q 的模型配置包含非法字符。", id),
			fmt.Errorf("agent %q model or reasoningLevel contains control chars", id),
		)
	}

	return core.AgentDefinition{
		ID:             id,
		Name:           name,
		Description:    description,
		Aliases:        aliases,
		Instructions:   instructions,
		Model:          modelRef,
		ReasoningLevel: reasoningLevel,
		Tools: core.ToolFilter{
			Allow: allowTools,
			Deny:  denyTools,
		},
		MCPServers: mcpServers,
		Skills: core.SkillFilter{
			Mode:    skillMode,
			Include: includeSkills,
			Exclude: excludeSkills,
		},
	}, nil
}

func validAgentID(id string) bool {
	if len(id) == 0 || len(id) > maxAgentIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '_' && c != '-' {
			return false
		}
	}
	return !platform.IsWindowsReservedName(id)
}

func cleanStringList(raw []string, field string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make([]string, 0, len(raw))
	seen := make(map[string]struct{}, len(raw))
	for _, item := range raw {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" {
			continue
		}
		if strings.ContainsFunc(trimmed, unicode.IsControl) {
			return nil, core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("配置项 %s 包含非法控制字符。", field),
				fmt.Errorf("%s contains control characters", field),
			)
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil, nil
	}
	return out, nil
}
