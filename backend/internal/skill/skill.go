// Package skill 管理基于开放 SKILL.md 规范的技能发现、安全校验、每智能体绑定过滤与按需加载工具。
package skill

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/toolcore"
)

const (
	// ToolNameLoadSkill 是按需读取绑定技能正文的只读内置工具名。
	ToolNameLoadSkill = "load_skill"

	skillFileName      = "SKILL.md"
	maxDescriptionLen  = 256
	maxSkillBodyBytes  = 64 * 1024
	maxSkillFileBytes  = maxSkillBodyBytes + 8*1024
	maxListedAssetFile = 200
)

var validSkillNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

// Scope 标识技能定义来源层级，同名冲突时按 workspace > agent > global 覆盖。
type Scope string

const (
	ScopeGlobal    Scope = "global"
	ScopeAgent     Scope = "agent"
	ScopeWorkspace Scope = "workspace"
)

// Skill 描述已校验的单个技能元数据与目录位置，正文仅在 load_skill 执行时从磁盘热读。
type Skill struct {
	Name         string   `json:"name"`
	Description  string   `json:"description"`
	RequiresMCP  []string `json:"requiresMcp,omitempty"`
	AllowedTools []string `json:"allowedTools,omitempty"`
	Scope        Scope    `json:"scope"`
	Dir          string   `json:"dir"`
	FilePath     string   `json:"filePath"`
}

// Store 按配置的数据目录与受信任工作区白名单发现并筛选智能体可见技能。
type Store struct {
	dataRoot          string
	trustedWorkspaces map[string]struct{}
}

// NewStore 构造技能发现存储；仅显式列入 trustedWorkspaces 的工作目录才允许加载工作区级技能。
func NewStore(dataRoot string, trustedWorkspaces []string) *Store {
	trusted := make(map[string]struct{}, len(trustedWorkspaces)*2)
	for _, raw := range trustedWorkspaces {
		cleaned := filepath.Clean(strings.TrimSpace(raw))
		if cleaned == "" || cleaned == "." {
			continue
		}
		trusted[platform.PathKey(cleaned)] = struct{}{}
		if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
			trusted[platform.PathKey(filepath.Clean(resolved))] = struct{}{}
		}
	}
	return &Store{
		dataRoot:          filepath.Clean(dataRoot),
		trustedWorkspaces: trusted,
	}
}

// Discover 按 global -> agent -> workspace（仅受信任工作区）顺序扫描技能目录，同名按更高优先级覆盖。
func (s *Store) Discover(agentID, workDir string) []Skill {
	if s == nil || s.dataRoot == "" {
		return nil
	}
	merged := make(map[string]Skill)

	scanInto := func(root string, scope Scope) {
		for _, item := range scanSkillRoot(root, scope) {
			merged[item.Name] = item
		}
	}

	scanInto(filepath.Join(s.dataRoot, "skills"), ScopeGlobal)
	if platform.ValidResourceName(agentID) {
		scanInto(filepath.Join(s.dataRoot, "agents", agentID, "skills"), ScopeAgent)
	}
	if s.isTrustedWorkspace(workDir) {
		scanInto(filepath.Join(filepath.Clean(workDir), ".praxis", "skills"), ScopeWorkspace)
	}

	out := make([]Skill, 0, len(merged))
	for _, item := range merged {
		out = append(out, item)
	}
	slices.SortFunc(out, func(a, b Skill) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return out
}

// CatalogForAgent 发现并按智能体技能绑定策略与当前已连接 MCP 服务筛选可用技能，按名称升序返回。
func (s *Store) CatalogForAgent(
	agentDef core.AgentDefinition,
	workDir string,
	connectedMCPs []string,
) []Skill {
	discovered := s.Discover(agentDef.ID, workDir)
	return FilterForAgent(discovered, agentDef, connectedMCPs)
}

// FilterForAgent 按智能体 SkillFilter 与 requires_mcp 依赖过滤技能切片，结果按名称升序冻结。
func FilterForAgent(
	skills []Skill,
	agentDef core.AgentDefinition,
	connectedMCPs []string,
) []Skill {
	if len(skills) == 0 || agentDef.Skills.Mode == core.SkillModeNone {
		return nil
	}
	includeSet := toNameSet(agentDef.Skills.Include)
	excludeSet := toNameSet(agentDef.Skills.Exclude)
	connectedSet := toNameSet(connectedMCPs)
	boundMCPSet, allowAllMCP := buildBoundMCPSet(agentDef.MCPServers)

	selected := make([]Skill, 0, len(skills))
	for _, item := range skills {
		if _, excluded := excludeSet[item.Name]; excluded {
			continue
		}
		if agentDef.Skills.Mode == core.SkillModeAllowlist {
			if _, ok := includeSet[item.Name]; !ok {
				continue
			}
		}
		if !satisfiesRequiredMCP(item.RequiresMCP, boundMCPSet, allowAllMCP, connectedSet) {
			continue
		}
		selected = append(selected, item)
	}
	slices.SortFunc(selected, func(a, b Skill) int {
		return cmp.Compare(a.Name, b.Name)
	})
	return selected
}

// PromptCatalog 生成确定性静态 Markdown 技能索引列表，用于系统提示词稳定前缀（维持 Prompt Cache 命中）。
func PromptCatalog(skills []Skill) string {
	if len(skills) == 0 {
		return ""
	}
	sorted := slices.Clone(skills)
	slices.SortFunc(sorted, func(a, b Skill) int {
		return cmp.Compare(a.Name, b.Name)
	})
	var b strings.Builder
	for i, item := range sorted {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "- %s: %s", item.Name, item.Description)
	}
	return b.String()
}

// SkillDirs 提取已绑定技能的目录列表，用于填充 toolcore.Environment.AllowedSkillDirs 只读白名单。
func SkillDirs(skills []Skill) []string {
	if len(skills) == 0 {
		return nil
	}
	dirs := make([]string, 0, len(skills))
	seen := make(map[string]struct{}, len(skills))
	for _, item := range skills {
		if item.Dir == "" {
			continue
		}
		key := platform.PathKey(item.Dir)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		dirs = append(dirs, item.Dir)
	}
	slices.Sort(dirs)
	return dirs
}

func (s *Store) isTrustedWorkspace(workDir string) bool {
	if len(s.trustedWorkspaces) == 0 {
		return false
	}
	cleaned := filepath.Clean(strings.TrimSpace(workDir))
	if cleaned == "" || cleaned == "." {
		return false
	}
	if _, ok := s.trustedWorkspaces[platform.PathKey(cleaned)]; ok {
		return true
	}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		if _, ok := s.trustedWorkspaces[platform.PathKey(filepath.Clean(resolved))]; ok {
			return true
		}
	}
	return false
}

func scanSkillRoot(root string, scope Scope) []Skill {
	if _, err := platform.LstatDir(root); err != nil {
		if !errors.Is(err, platform.ErrPathNotFound) {
			slog.Warn("skipping invalid skill root", "dir", root, "scope", string(scope), "error", err)
		}
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		slog.Warn("failed to read skill root", "dir", root, "scope", string(scope), "error", err)
		return nil
	}
	out := make([]Skill, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		dirPath := filepath.Join(root, name)
		if platform.IsLinkMode(entry.Type()) {
			slog.Warn("rejecting symlink skill directory", "dir", dirPath, "scope", string(scope))
			continue
		}
		if !entry.IsDir() {
			continue
		}
		item, _, err := loadSkillFromDir(dirPath, name, scope)
		if err != nil {
			slog.Warn("skipping invalid skill", "dir", dirPath, "scope", string(scope), "error", err)
			continue
		}
		out = append(out, item)
	}
	return out
}

type skillFrontmatter struct {
	Name         string   `yaml:"name"`
	Description  string   `yaml:"description"`
	RequiresMCP  []string `yaml:"requires_mcp"`
	AllowedTools []string `yaml:"allowed_tools"`
}

func loadSkillFromDir(dirPath, expectedName string, scope Scope) (Skill, string, error) {
	if !ValidSkillName(expectedName) {
		return Skill{}, "", fmt.Errorf("invalid skill directory name %q", expectedName)
	}
	if _, err := platform.LstatDir(dirPath); err != nil {
		return Skill{}, "", fmt.Errorf("inspect skill directory %q: %w", dirPath, err)
	}
	filePath := filepath.Join(dirPath, skillFileName)
	raw, err := readBoundedRegularFile(filePath, maxSkillFileBytes)
	if err != nil {
		return Skill{}, "", err
	}
	fm, body, err := parseSkillMarkdown(raw, expectedName)
	if err != nil {
		return Skill{}, "", fmt.Errorf("parse %q: %w", filePath, err)
	}
	return Skill{
		Name:         fm.Name,
		Description:  fm.Description,
		RequiresMCP:  fm.RequiresMCP,
		AllowedTools: fm.AllowedTools,
		Scope:        scope,
		Dir:          filepath.Clean(dirPath),
		FilePath:     filePath,
	}, body, nil
}

// ValidSkillName 按 ^[a-z0-9][a-z0-9-]{0,63}$ 校验技能名并拦截 Windows 保留设备名。
func ValidSkillName(name string) bool {
	return validSkillNamePattern.MatchString(name) && !platform.IsWindowsReservedName(name)
}

func parseSkillMarkdown(raw []byte, expectedName string) (skillFrontmatter, string, error) {
	if !utf8.Valid(raw) {
		return skillFrontmatter{}, "", errors.New("SKILL.md must be valid UTF-8")
	}
	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	rest, ok := strings.CutPrefix(content, "---\n")
	if !ok {
		return skillFrontmatter{}, "", errors.New("SKILL.md missing YAML frontmatter header")
	}
	header, body, ok := cutFrontmatterEnd(rest)
	if !ok {
		return skillFrontmatter{}, "", errors.New("SKILL.md missing YAML frontmatter closing delimiter")
	}

	var fm skillFrontmatter
	if err := yaml.Unmarshal([]byte(header), &fm); err != nil {
		return skillFrontmatter{}, "", fmt.Errorf("decode frontmatter YAML: %w", err)
	}

	fm.Name = strings.TrimSpace(fm.Name)
	if !ValidSkillName(fm.Name) || fm.Name != expectedName {
		return skillFrontmatter{}, "", fmt.Errorf(
			"skill frontmatter name %q must match directory %q",
			fm.Name,
			expectedName,
		)
	}
	fm.Description = strings.TrimSpace(fm.Description)
	if fm.Description == "" ||
		utf8.RuneCountInString(fm.Description) > maxDescriptionLen ||
		strings.ContainsFunc(fm.Description, unicode.IsControl) {
		return skillFrontmatter{}, "", fmt.Errorf(
			"skill description must be non-empty, <= %d chars, without control chars",
			maxDescriptionLen,
		)
	}
	fm.RequiresMCP = cleanIdentifiers(fm.RequiresMCP)
	fm.AllowedTools = cleanIdentifiers(fm.AllowedTools)

	body = strings.TrimSpace(body)
	if len(body) > maxSkillBodyBytes {
		return skillFrontmatter{}, "", fmt.Errorf("skill body exceeds %d bytes limit", maxSkillBodyBytes)
	}
	return fm, body, nil
}

func cutFrontmatterEnd(rest string) (header, body string, ok bool) {
	if h, b, found := strings.Cut(rest, "\n---\n"); found {
		return h, b, true
	}
	if h, found := strings.CutSuffix(rest, "\n---"); found {
		return h, "", true
	}
	return "", "", false
}

func readBoundedRegularFile(path string, maxBytes int64) ([]byte, error) {
	if _, err := platform.LstatFile(path); err != nil {
		return nil, fmt.Errorf("inspect %q: %w", path, err)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open %q: %w", path, err)
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read %q: %w", path, err)
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %q exceeds %d bytes", path, maxBytes)
	}
	return data, nil
}

func cleanIdentifiers(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	out := make([]string, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || strings.ContainsFunc(trimmed, unicode.IsControl) {
			continue
		}
		if _, dup := seen[trimmed]; dup {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func toNameSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	set := make(map[string]struct{}, len(items))
	for _, item := range items {
		if trimmed := strings.TrimSpace(item); trimmed != "" {
			set[trimmed] = struct{}{}
		}
	}
	return set
}

func buildBoundMCPSet(servers []string) (map[string]struct{}, bool) {
	set := make(map[string]struct{}, len(servers))
	for _, raw := range servers {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		if trimmed == "*" {
			return nil, true
		}
		trimmed = strings.TrimPrefix(trimmed, "mcp:")
		set[trimmed] = struct{}{}
	}
	return set, false
}

func satisfiesRequiredMCP(
	required []string,
	bound map[string]struct{},
	allowAll bool,
	connected map[string]struct{},
) bool {
	for _, name := range required {
		if !allowAll {
			if _, ok := bound[name]; !ok {
				return false
			}
		}
		if _, ok := connected[name]; !ok {
			return false
		}
	}
	return true
}

var loadSkillSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "name": {
      "type": "string",
      "description": "Exact skill name from the available skills catalog."
    }
  },
  "required": ["name"],
  "additionalProperties": false
}`)

type loadSkillArgs struct {
	Name string `json:"name"`
}

type loadSkillOutput struct {
	Name         string   `json:"name"`
	SkillDir     string   `json:"skillDir"`
	Instructions string   `json:"instructions"`
	AllowedTools []string `json:"allowedTools,omitempty"`
	Files        []string `json:"files,omitempty"`
}

// NewLoadSkillTool 构造只读免审批的 load_skill 工具，仅允许加载当前智能体已绑定的技能并实时热读磁盘。
func NewLoadSkillTool(boundSkills []Skill) toolcore.Tool {
	byName := make(map[string]Skill, len(boundSkills))
	for _, item := range boundSkills {
		byName[item.Name] = item
	}
	return toolcore.Function[loadSkillArgs]{
		Name: ToolNameLoadSkill,
		Description: "Load the full Markdown instructions and bundled file listing " +
			"(scripts/, references/, assets/) for a skill declared in the system skills catalog.",
		InputSchema:  loadSkillSchema,
		ReadOnly:     true,
		SkipApproval: true,
		ValidateArgs: func(_ context.Context, _ toolcore.Environment, args loadSkillArgs) (loadSkillArgs, error) {
			name := strings.TrimSpace(args.Name)
			if name == "" {
				return args, core.NewError(
					core.ErrInvalidInput,
					"请提供要加载的技能名称。",
					errors.New("load_skill requires name"),
				)
			}
			if _, ok := byName[name]; !ok {
				return args, core.NewError(
					core.ErrNotFound,
					fmt.Sprintf("技能 %q 不存在或未绑定到当前智能体。", name),
					fmt.Errorf("skill %q is not bound to active agent", name),
				)
			}
			args.Name = name
			return args, nil
		},
		Execute: func(_ context.Context, _ toolcore.Environment, args loadSkillArgs) (toolcore.ToolResult, error) {
			meta := byName[args.Name]
			fresh, body, err := loadSkillFromDir(meta.Dir, meta.Name, meta.Scope)
			if err != nil {
				return toolcore.ToolResult{}, core.NewError(
					core.ErrInternal,
					fmt.Sprintf("读取技能 %q 失败。", meta.Name),
					fmt.Errorf("reload skill %q: %w", meta.Name, err),
				)
			}
			payload := loadSkillOutput{
				Name:         fresh.Name,
				SkillDir:     fresh.Dir,
				Instructions: body,
				AllowedTools: fresh.AllowedTools,
				Files:        listSkillAssets(fresh.Dir),
			}
			encoded, err := json.Marshal(payload)
			if err != nil {
				return toolcore.ToolResult{}, core.NewError(
					core.ErrInternal,
					"序列化技能内容失败。",
					fmt.Errorf("marshal skill output: %w", err),
				)
			}
			return toolcore.ToolResult{
				Text: string(encoded),
				Data: payload,
			}, nil
		},
	}
}

func listSkillAssets(skillDir string) []string {
	var files []string
	for _, sub := range []string{"scripts", "references", "assets"} {
		subDir := filepath.Join(skillDir, sub)
		if _, err := platform.LstatDir(subDir); err != nil {
			continue
		}
		_ = filepath.WalkDir(subDir, func(p string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if len(files) >= maxListedAssetFile {
				return fs.SkipAll
			}
			if platform.IsLinkMode(d.Type()) {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			if !d.Type().IsRegular() {
				return nil
			}
			rel, err := filepath.Rel(skillDir, p)
			if err != nil {
				return nil
			}
			files = append(files, filepath.ToSlash(rel))
			return nil
		})
	}
	slices.Sort(files)
	return files
}
