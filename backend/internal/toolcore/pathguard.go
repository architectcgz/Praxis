package toolcore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"praxis/core"
	"praxis/internal/platform"
)

// PathGuard 负责文件系统工具的读写路径解析与安全访问控制：
// 默认拒绝访问整个 DataRoot（~/.praxis/）及敏感凭据路径（~/.ssh、~/.aws、~/.gnupg、**/.env*），
// 仅对只读调用放行 env.AllowedSkillDirs 与 <DataRoot>/tmp/tool-output/。
type PathGuard struct {
	sensitiveDirs []string
}

// NewPathGuard 构造路径护栏并一次性解析当前用户主目录下的敏感凭据目录。
func NewPathGuard(homeDir string) PathGuard {
	if strings.TrimSpace(homeDir) == "" {
		if resolved, err := os.UserHomeDir(); err == nil {
			homeDir = resolved
		}
	}
	return PathGuard{
		sensitiveDirs: collectSensitiveDirs(homeDir),
	}
}

// ResolveRead 解析只读访问路径，跟随符号链接并校验未落入受保护目录或敏感文件。
func (g PathGuard) ResolveRead(env Environment, rawPath string) (string, error) {
	normalized, err := normalizeToolPath(env.WorkDir, rawPath)
	if err != nil {
		return "", err
	}
	sensitive := g.effectiveSensitiveDirs()
	dataRoots := expandPathVariants(env.DataRoot)
	readCarveOuts := collectReadCarveOuts(env)

	// 先在词法层拦截受保护路径，避免通过 ErrNotFound 探测敏感文件是否存在。
	if err := checkAccess(normalized, sensitive, dataRoots, readCarveOuts, false); err != nil {
		return "", err
	}

	realPath, err := filepath.EvalSymlinks(normalized)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", core.NewError(
				core.ErrNotFound,
				"目标文件或目录不存在。",
				fmt.Errorf("resolve read path %q: %w", rawPath, err),
			)
		}
		return "", core.NewError(
			core.ErrInvalidInput,
			"无法访问目标路径，请检查路径权限或符号链接。",
			fmt.Errorf("resolve read path %q: %w", rawPath, err),
		)
	}
	realPath = filepath.Clean(realPath)

	if err := checkAccess(realPath, sensitive, dataRoots, readCarveOuts, false); err != nil {
		return "", err
	}
	return realPath, nil
}

// ResolveWrite 解析写入路径（支持尚不存在的目标叶文件或子目录），严格拒绝写入 DataRoot 与敏感路径。
func (g PathGuard) ResolveWrite(env Environment, rawPath string) (string, error) {
	normalized, err := normalizeToolPath(env.WorkDir, rawPath)
	if err != nil {
		return "", err
	}
	sensitive := g.effectiveSensitiveDirs()
	dataRoots := expandPathVariants(env.DataRoot)

	// 写入场景绝不放行任何 DataRoot 例外（技能目录与输出转存目录均为只读）。
	if err := checkAccess(normalized, sensitive, dataRoots, nil, true); err != nil {
		return "", err
	}

	realPath, err := resolveWithMissingLeaf(normalized)
	if err != nil {
		return "", core.NewError(
			core.ErrInvalidInput,
			"无法解析写入目标路径。",
			fmt.Errorf("resolve write path %q: %w", rawPath, err),
		)
	}

	if err := checkAccess(realPath, sensitive, dataRoots, nil, true); err != nil {
		return "", err
	}
	return realPath, nil
}

func (g PathGuard) effectiveSensitiveDirs() []string {
	if len(g.sensitiveDirs) > 0 {
		return g.sensitiveDirs
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil
	}
	return collectSensitiveDirs(home)
}

func normalizeToolPath(workDir, rawPath string) (string, error) {
	if strings.TrimSpace(rawPath) == "" {
		return "", core.NewError(
			core.ErrInvalidInput,
			"路径参数不能为空。",
			errors.New("path is required"),
		)
	}
	normalized, err := platform.NormalizePath(workDir, rawPath)
	if err != nil {
		return "", core.NewError(
			core.ErrInvalidInput,
			"路径格式不合法。",
			fmt.Errorf("normalize path %q: %w", rawPath, err),
		)
	}
	return normalized, nil
}

func checkAccess(
	target string,
	sensitiveDirs []string,
	dataRoots []string,
	readCarveOuts []string,
	isWrite bool,
) error {
	if hasDotEnvSegment(target) {
		return core.NewError(
			core.ErrUnauthorized,
			"安全策略禁止访问 .env 环境配置文件。",
			fmt.Errorf("path %q matches denied .env pattern", target),
		)
	}
	for _, denied := range sensitiveDirs {
		if platform.IsWithinRoot(denied, target) {
			return core.NewError(
				core.ErrUnauthorized,
				"安全策略禁止访问敏感凭据目录。",
				fmt.Errorf("path %q falls within denied directory %q", target, denied),
			)
		}
	}
	for _, root := range dataRoots {
		if !platform.IsWithinRoot(root, target) {
			continue
		}
		if !isWrite && isWithinAny(readCarveOuts, target) {
			return nil
		}
		return core.NewError(
			core.ErrUnauthorized,
			"安全策略禁止直接访问 Praxis 内部数据目录。",
			fmt.Errorf("path %q falls within protected data root %q", target, root),
		)
	}
	return nil
}

func collectSensitiveDirs(homeDir string) []string {
	cleaned := strings.TrimSpace(homeDir)
	if cleaned == "" {
		return nil
	}
	homes := expandPathVariants(cleaned)
	names := []string{".ssh", ".aws", ".gnupg"}
	dirs := make([]string, 0, len(homes)*len(names)*2)
	seen := make(map[string]struct{}, len(homes)*len(names)*2)
	for _, home := range homes {
		for _, name := range names {
			for _, variant := range expandPathVariants(filepath.Join(home, name)) {
				key := platform.PathKey(variant)
				if _, ok := seen[key]; ok {
					continue
				}
				seen[key] = struct{}{}
				dirs = append(dirs, variant)
			}
		}
	}
	return dirs
}

func collectReadCarveOuts(env Environment) []string {
	var allowed []string
	seen := make(map[string]struct{}, len(env.AllowedSkillDirs)+2)
	add := func(dir string) {
		for _, variant := range expandPathVariants(dir) {
			key := platform.PathKey(variant)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			allowed = append(allowed, variant)
		}
	}
	for _, dir := range env.AllowedSkillDirs {
		add(dir)
	}
	if strings.TrimSpace(env.DataRoot) != "" {
		add(filepath.Join(env.DataRoot, "tmp", "tool-output"))
	}
	if env.Spill != nil && strings.TrimSpace(env.Spill.Root) != "" {
		add(env.Spill.Root)
	}
	return allowed
}

func expandPathVariants(raw string) []string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil
	}
	cleaned := filepath.Clean(trimmed)
	variants := []string{cleaned}
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		realClean := filepath.Clean(resolved)
		if platform.PathKey(realClean) != platform.PathKey(cleaned) {
			variants = append(variants, realClean)
		}
	}
	return variants
}

func isWithinAny(roots []string, target string) bool {
	for _, root := range roots {
		if platform.IsWithinRoot(root, target) {
			return true
		}
	}
	return false
}

func hasDotEnvSegment(target string) bool {
	slashed := filepath.ToSlash(filepath.Clean(target))
	for seg := range strings.SplitSeq(slashed, "/") {
		lower := strings.ToLower(seg)
		if strings.HasPrefix(lower, ".env") {
			return true
		}
	}
	return false
}

// resolveWithMissingLeaf 沿祖先链向上定位首个存在节点解析符号链接，再拼回尚不存在的尾部路径段。
func resolveWithMissingLeaf(target string) (string, error) {
	cleaned := filepath.Clean(target)
	if resolved, err := filepath.EvalSymlinks(cleaned); err == nil {
		return filepath.Clean(resolved), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}

	var missing []string
	cur := cleaned
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleaned, nil
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			parts := make([]string, 0, len(missing)+1)
			parts = append(parts, filepath.Clean(resolved))
			for i := len(missing) - 1; i >= 0; i-- {
				parts = append(parts, missing[i])
			}
			return filepath.Clean(filepath.Join(parts...)), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
	}
}
