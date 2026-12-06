package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// 路径规范化与目录防逃逸的领域无关哨兵错误，由各调用方映射为对应边界错误码。
var (
	ErrInvalidPath       = errors.New("invalid path")
	ErrPathOutsideRoot   = errors.New("path escapes allowed root")
	ErrPathNotFound      = errors.New("path does not exist")
	ErrSymlinkNotAllowed = errors.New("symlink is not allowed")
)

// PathKey 将路径规范化为跨平台比较键，可用于路径等值比较或 map 判重（如项目目录去重、补丁目标去重）。
// Windows 下先清理路径再转小写以消除盘符与大小写差异；Unix 下仅清理路径并保留原始大小写。
func PathKey(path string) string {
	cleaned := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

// NormalizePathInRoot 统一跨平台路径分隔符，将相对路径锚定至 root 并做词法防穿越校验（不访问文件系统）。
func NormalizePathInRoot(root, rawPath string) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", ErrInvalidPath
	}
	cleanRoot := filepath.Clean(root)
	unified := filepath.FromSlash(strings.ReplaceAll(trimmed, "\\", "/"))

	var candidate string
	if filepath.IsAbs(unified) {
		candidate = filepath.Clean(unified)
	} else {
		// 拒绝 Windows 盘符相对路径（如 C:foo），避免依赖当前盘符工作目录或被误拼进 root。
		if filepath.VolumeName(unified) != "" {
			return "", ErrInvalidPath
		}
		// 拒绝 Windows 无盘符根路径（如 \Windows 或 /etc/passwd），避免被 filepath.Join 静默拼入 root。
		if runtime.GOOS == "windows" && unified[0] == filepath.Separator {
			return "", ErrPathOutsideRoot
		}
		candidate = filepath.Join(cleanRoot, unified)
	}
	if !isWithinRoot(cleanRoot, candidate) {
		return "", ErrPathOutsideRoot
	}
	return candidate, nil
}

// ResolveInRoot 解析已存在目标的真实路径，拒绝符号链接并核验真实目标位于 root 子树内。
func ResolveInRoot(root, targetPath string) (string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", fmt.Errorf("resolve allowed root: %w", err)
	}
	realRoot = filepath.Clean(realRoot)

	candidate, err := NormalizePathInRoot(realRoot, targetPath)
	if err != nil && PathKey(root) != PathKey(realRoot) {
		// 兼容 root 自身经系统符号链接（如 macOS /var -> /private/var）传入绝对 targetPath 的场景。
		if lex, lexErr := NormalizePathInRoot(root, targetPath); lexErr == nil {
			if rel, relErr := filepath.Rel(filepath.Clean(root), lex); relErr == nil {
				candidate, err = filepath.Join(realRoot, rel), nil
			}
		}
	}
	if err != nil {
		return "", err
	}

	info, err := os.Lstat(candidate)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", ErrPathNotFound
		}
		return "", fmt.Errorf("inspect target path: %w", err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return "", ErrSymlinkNotAllowed
	}

	realTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve target symlinks: %w", err)
	}
	realTarget = filepath.Clean(realTarget)
	if !isWithinRoot(realRoot, realTarget) {
		return "", ErrPathOutsideRoot
	}
	if PathKey(candidate) != PathKey(realTarget) {
		return "", ErrSymlinkNotAllowed
	}
	return realTarget, nil
}

// isWithinRoot 判断 candidate 是否位于 root 目录内（含 root 本身）。
// 通过 filepath.Rel 按路径段判断，避免 strings.HasPrefix 把 /workspace/app2 误判在 /workspace/app 内。
func isWithinRoot(root, candidate string) bool {
	// Windows 先比对卷名（忽略大小写，如 E: 与 e: 视为同一卷），拦截跨盘符（E: vs C:）或 UNC（\\server\share）。
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.VolumeName(root), filepath.VolumeName(candidate)) {
		return false
	}
	rel, err := filepath.Rel(root, candidate)
	if err != nil || rel == ".." {
		return false
	}
	// 仅拦截以 ".." + 分隔符开头的越界路径（如 ../app2），放行目录内合法名称（如 ..foo）。
	if len(rel) > 2 && rel[0] == '.' && rel[1] == '.' && rel[2] == filepath.Separator {
		return false
	}
	return true
}
