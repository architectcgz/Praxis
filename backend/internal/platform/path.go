package platform

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// 路径规范化、文件形态检查与目录防逃逸的领域无关哨兵错误，由各调用方映射为对应边界错误码。
var (
	ErrInvalidPath       = errors.New("invalid path")
	ErrPathOutsideRoot   = errors.New("path escapes allowed root")
	ErrPathNotFound      = errors.New("path does not exist")
	ErrSymlinkNotAllowed = errors.New("symlink is not allowed")
	ErrNotDirectory      = errors.New("path is not a directory")
	ErrNotRegularFile    = errors.New("path is not a regular file")
)

// IsLinkMode 判断文件模式是否为符号链接或 Windows 目录联接（ModeIrregular）。
func IsLinkMode(mode os.FileMode) bool {
	return mode&(os.ModeSymlink|os.ModeIrregular) != 0
}

// LstatDir 通过 Lstat 核验已存在路径为普通目录，拒绝符号链接、目录联接与非目录文件。
// 路径不存在时返回包装 os.ErrNotExist 的 ErrPathNotFound，底层系统错误原样返回。
func LstatDir(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w", ErrPathNotFound, err)
		}
		return nil, err
	}
	if IsLinkMode(info.Mode()) {
		return nil, ErrSymlinkNotAllowed
	}
	if !info.IsDir() {
		return nil, ErrNotDirectory
	}
	return info, nil
}

// LstatFile 通过 Lstat 核验已存在路径为普通文件，拒绝符号链接、目录与特殊文件。
// 路径不存在时返回包装 os.ErrNotExist 的 ErrPathNotFound，底层系统错误原样返回。
func LstatFile(path string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w: %w", ErrPathNotFound, err)
		}
		return nil, err
	}
	if IsLinkMode(info.Mode()) {
		return nil, ErrSymlinkNotAllowed
	}
	if !info.Mode().IsRegular() {
		return nil, ErrNotRegularFile
	}
	return info, nil
}

// SyncDir 同步目录元数据至磁盘；Windows 不支持对目录句柄调用 fsync，按平台约定为空操作。
func SyncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// PathKey 将路径规范化为跨平台比较键，可用于路径等值比较或 map 判重（如项目目录去重、补丁目标去重）。
// Windows 下先清理路径再转小写以消除盘符与大小写差异；Unix 下仅清理路径并保留原始大小写。
func PathKey(path string) string {
	cleaned := filepath.Clean(path)
	if runtime.GOOS == "windows" {
		return strings.ToLower(cleaned)
	}
	return cleaned
}

// normalizePath 统一跨平台路径分隔符并将相对路径锚定至 baseDir（纯词法处理，不访问文件系统）。
// 流程：
//  1. 去首尾空白，拒绝空串与 \x00/\r/\n 控制字符；
//  2. 将 / 与 \ 统一转换为当前平台分隔符；
//  3. 绝对路径直接 Clean 返回；
//  4. 相对路径拒绝 Windows 盘符相对路径（C:foo）与无盘符根路径（\Windows 或误传的 POSIX 路径 /e/learn），
//     其中无盘符根路径按调用语义返回 rootlessErr，其余合法相对路径拼接至 baseDir 并 Clean。
func normalizePath(baseDir, rawPath string, rootlessErr error) (string, error) {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" || strings.ContainsAny(trimmed, "\x00\r\n") {
		return "", ErrInvalidPath
	}
	unified := filepath.FromSlash(strings.ReplaceAll(trimmed, "\\", "/"))
	if filepath.IsAbs(unified) {
		return filepath.Clean(unified), nil
	}
	if filepath.VolumeName(unified) != "" {
		return "", ErrInvalidPath
	}
	if runtime.GOOS == "windows" && unified[0] == filepath.Separator {
		return "", rootlessErr
	}
	return filepath.Join(filepath.Clean(baseDir), unified), nil
}

// NormalizePath 将原始路径规范化为清理后的绝对路径（无目录范围限制，供工具与文件定位使用）。
// 流程：委托 normalizePath 完成清洗、分隔符统一与相对路径锚定，Windows 无盘符根路径归类为 ErrInvalidPath。
func NormalizePath(baseDir, rawPath string) (string, error) {
	return normalizePath(baseDir, rawPath, ErrInvalidPath)
}

// NormalizePathInRoot 在词法归一化基础上追加根目录子树约束（供内部数据目录与跨会话隔离边界使用）。
// 流程：委托 normalizePath 锚定至 root（Windows 无盘符根路径判越界）-> 经 IsWithinRoot 校验未跳出 root。
func NormalizePathInRoot(root, rawPath string) (string, error) {
	candidate, err := normalizePath(root, rawPath, ErrPathOutsideRoot)
	if err != nil {
		return "", err
	}
	if !IsWithinRoot(filepath.Clean(root), candidate) {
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
			return "", fmt.Errorf("%w: %w", ErrPathNotFound, err)
		}
		return "", fmt.Errorf("inspect target path: %w", err)
	}
	if IsLinkMode(info.Mode()) {
		return "", ErrSymlinkNotAllowed
	}

	realTarget, err := filepath.EvalSymlinks(candidate)
	if err != nil {
		return "", fmt.Errorf("resolve target symlinks: %w", err)
	}
	realTarget = filepath.Clean(realTarget)
	if !IsWithinRoot(realRoot, realTarget) {
		return "", ErrPathOutsideRoot
	}
	if PathKey(candidate) != PathKey(realTarget) {
		return "", ErrSymlinkNotAllowed
	}
	return realTarget, nil
}

// IsWithinRoot 判断 candidate 是否位于 root 目录内（含 root 本身）。
// 通过 filepath.Rel 按路径段判断，避免 strings.HasPrefix 把 /workspace/app2 误判在 /workspace/app 内。
func IsWithinRoot(root, candidate string) bool {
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
