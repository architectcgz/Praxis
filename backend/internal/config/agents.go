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
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
}

// LoadAgents 解析 agents/<id>/AGENT.md，并核验必需存在非符号链接的 primary 与 delegate 角色定义。
func LoadAgents(ctx context.Context, root DataRoot) (core.AgentDefinitions, error) {
	if err := contextError(ctx); err != nil {
		return core.AgentDefinitions{}, err
	}
	if err := checkConfigDir(root.AgentsDir); err != nil {
		return core.AgentDefinitions{}, err
	}

	entries, err := os.ReadDir(root.AgentsDir)
	if err != nil {
		return core.AgentDefinitions{}, readConfigFailedError(root.AgentsDir, err)
	}

	definitions := make([]core.AgentDefinition, 0, len(entries))
	for _, entry := range entries {
		if err := contextError(ctx); err != nil {
			return core.AgentDefinitions{}, err
		}
		entryPath := filepath.Join(root.AgentsDir, entry.Name())
		if platform.IsLinkMode(entry.Type()) {
			return core.AgentDefinitions{}, invalidConfigError(
				entryPath,
				"",
				"symlink_not_allowed",
				0,
				fmt.Errorf("agent definition %q cannot be a symbolic link or junction", entry.Name()),
			)
		}
		if !entry.IsDir() {
			continue
		}
		id := entry.Name()
		if !validAgentDefinitionID(id) {
			return core.AgentDefinitions{}, invalidConfigError(
				entryPath,
				"id",
				"invalid_id",
				0,
				fmt.Errorf("invalid agent definition id %q", id),
			)
		}
		agentFile := filepath.Join(entryPath, agentDefinitionFile)
		data, err := readConfigFile(agentFile)
		if err != nil {
			return core.AgentDefinitions{}, err
		}
		definition, err := parseAgentDefinition(agentFile, id, data)
		if err != nil {
			return core.AgentDefinitions{}, err
		}
		definitions = append(definitions, definition)
	}

	result := core.NewAgentDefinitions(definitions)
	if _, ok := result.Get(core.AgentDefinitionPrimary); !ok {
		return core.AgentDefinitions{}, invalidConfigError(
			root.AgentsDir,
			core.AgentDefinitionPrimary,
			"missing_primary",
			0,
			errors.New("required primary agent definition is missing"),
		)
	}
	if _, ok := result.Get(core.AgentDefinitionDelegate); !ok {
		return core.AgentDefinitions{}, invalidConfigError(
			root.AgentsDir,
			core.AgentDefinitionDelegate,
			"missing_delegate",
			0,
			errors.New("required delegate agent definition is missing"),
		)
	}
	return result, nil
}

func parseAgentDefinition(path, id string, raw []byte) (core.AgentDefinition, error) {
	if !utf8.Valid(raw) {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"",
			"invalid_utf8",
			0,
			fmt.Errorf("agent definition %q must be valid UTF-8", path),
		)
	}
	// 统一换行符；YAML frontmatter 按 B2“只校验消费字段、放行未知字段”原则，有意不启用 KnownFields。
	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	remaining, ok := strings.CutPrefix(content, "---\n")
	if !ok {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"",
			"missing_frontmatter",
			0,
			fmt.Errorf("agent definition %q must start with YAML frontmatter", path),
		)
	}
	header, body, ok := strings.Cut(remaining, "\n---\n")
	if !ok {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"",
			"missing_frontmatter",
			0,
			fmt.Errorf("agent definition %q YAML frontmatter must end with a separate --- line", path),
		)
	}

	decoder := yaml.NewDecoder(strings.NewReader(header))
	var meta agentFrontmatter
	if err := decoder.Decode(&meta); err != nil && !errors.Is(err, io.EOF) {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"",
			"invalid_yaml",
			0,
			fmt.Errorf("decode YAML frontmatter in %q: %w", path, err),
		)
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"",
			"trailing_data",
			0,
			fmt.Errorf("agent definition %q frontmatter must contain a single YAML document", path),
		)
	}

	name := strings.TrimSpace(meta.Name)
	if name == "" {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"name",
			"required",
			0,
			fmt.Errorf("agent definition %q name is required", path),
		)
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"name",
			"invalid",
			0,
			fmt.Errorf("agent definition %q name cannot contain control characters", path),
		)
	}

	description := strings.TrimSpace(meta.Description)
	if strings.ContainsFunc(description, unicode.IsControl) {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"description",
			"invalid",
			0,
			fmt.Errorf("agent definition %q description cannot contain control characters", path),
		)
	}

	instructions := strings.TrimSpace(body)
	if instructions == "" {
		return core.AgentDefinition{}, invalidConfigError(
			path,
			"instructions",
			"required",
			0,
			fmt.Errorf("agent definition %q body is required", path),
		)
	}

	return core.AgentDefinition{
		ID:           id,
		Name:         name,
		Description:  description,
		Instructions: instructions,
	}, nil
}

func validAgentDefinitionID(id string) bool {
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
	return !isWindowsReservedDeviceName(id)
}

func isWindowsReservedDeviceName(id string) bool {
	switch id {
	case "con", "prn", "aux", "nul":
		return true
	}
	if len(id) == 4 && (id[:3] == "com" || id[:3] == "lpt") && id[3] >= '1' && id[3] <= '9' {
		return true
	}
	return false
}
