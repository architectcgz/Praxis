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

// PathKey 生成跨平台路径等价键：Windows 统一盘符与大小写，Unix 保留原始大小写。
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
		if filepath.VolumeName(unified) != "" {
			return "", ErrInvalidPath
		}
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
	realRoot, candidate, err := anchorInRealRoot(root, targetPath)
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
	return verifyExistingInRoot(realRoot, candidate, info)
}

// ResolveCreatableInRoot 解析可新建目标的真实路径；目标不存在时沿父链核验最近已存在目录位于 root 子树内且无符号链接。
func ResolveCreatableInRoot(root, targetPath string) (string, error) {
	realRoot, candidate, err := anchorInRealRoot(root, targetPath)
	if err != nil {
		return "", err
	}
	info, err := os.Lstat(candidate)
	if err == nil {
		return verifyExistingInRoot(realRoot, candidate, info)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("inspect target path: %w", err)
	}

	cur := candidate
	var missing []string
	var ancestorInfo os.FileInfo
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", ErrPathOutsideRoot
		}
		missing = append(missing, filepath.Base(cur))
		cur = parent
		stat, lerr := os.Lstat(cur)
		if lerr == nil {
			ancestorInfo = stat
			break
		}
		if !errors.Is(lerr, os.ErrNotExist) {
			return "", fmt.Errorf("inspect ancestor path: %w", lerr)
		}
	}

	realAncestor, err := verifyExistingInRoot(realRoot, cur, ancestorInfo)
	if err != nil {
		return "", err
	}
	if !ancestorInfo.IsDir() {
		return "", ErrInvalidPath
	}

	parts := make([]string, 0, len(missing)+1)
	parts = append(parts, realAncestor)
	for i := len(missing) - 1; i >= 0; i-- {
		if missing[i] == "" || missing[i] == "." || missing[i] == ".." {
			return "", ErrInvalidPath
		}
		parts = append(parts, missing[i])
	}
	realTarget := filepath.Join(parts...)
	if !isWithinRoot(realRoot, realTarget) {
		return "", ErrPathOutsideRoot
	}
	return realTarget, nil
}

func anchorInRealRoot(root, targetPath string) (string, string, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", "", fmt.Errorf("resolve allowed root: %w", err)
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
		return "", "", err
	}
	return realRoot, candidate, nil
}

func verifyExistingInRoot(realRoot, candidate string, info os.FileInfo) (string, error) {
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

func isWithinRoot(root, candidate string) bool {
	if runtime.GOOS == "windows" && !strings.EqualFold(filepath.VolumeName(root), filepath.VolumeName(candidate)) {
		return false
	}
	rel, err := filepath.Rel(root, candidate)
	if err != nil || rel == ".." {
		return false
	}
	if len(rel) > 2 && rel[0] == '.' && rel[1] == '.' && rel[2] == filepath.Separator {
		return false
	}
	return !filepath.IsAbs(rel) && filepath.VolumeName(rel) == ""
}
