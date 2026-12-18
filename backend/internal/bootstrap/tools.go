package bootstrap

import (
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"praxis/internal/tools"
)

// registerBuiltinTools 构造并冻结全局内置业务工具注册表：涵盖文件/搜索/补丁/联网/记忆/定时工具，
// 并按宿主机可用环境自动探测并注册命令工具，缺失任一解释器仅记日志而不阻断启动。
func registerBuiltinTools(
	httpClient *http.Client,
	memStore tools.MemoryStore,
	schedMgr tools.ScheduleManager,
) *tools.ToolRegistry {
	registry := tools.NewRegistry()

	registry.Register(tools.NewReadFile())
	registry.Register(tools.NewSearchFiles(tools.ResolveRipgrepBinary()))
	registry.Register(tools.NewApplyPatch())
	registry.Register(tools.NewWebFetch(httpClient))

	if memStore != nil {
		for _, t := range tools.NewMemoryTools(memStore) {
			registry.Register(t)
		}
	}
	if schedMgr != nil {
		for _, t := range tools.NewScheduleTools(schedMgr) {
			registry.Register(t)
		}
	}

	bashPath := findBash()
	if bashPath != "" {
		registry.Register(tools.NewBash(bashPath))
	} else {
		slog.Info("bash executable not detected; skipping bash tool registration")
	}

	if runtime.GOOS == "windows" {
		if psSpec, ok := findPowerShell(); ok {
			// 宿主机已存在可用 bash 时将 powershell 作为延迟加载工具，无 bash 时自动升级为初始直出。
			registry.Register(tools.NewPowerShell(psSpec, bashPath == ""))
		} else {
			slog.Info("powershell executable not detected; skipping powershell tool registration")
		}
	}

	return registry
}

// findBash 在启动装配期自动探测可用的 bash 可执行文件绝对路径。
// Linux 侧查找 PATH 与标准路径；Windows 侧跳过 WSL 桩文件，依次从 PATH、git.exe 安装目录及常见默认目录探测。
func findBash() string {
	if runtime.GOOS != "windows" {
		if path, err := exec.LookPath("bash"); err == nil {
			if resolved := regularExecutablePath(path); resolved != "" {
				return resolved
			}
		}
		for _, candidate := range []string{"/bin/bash", "/usr/bin/bash"} {
			if resolved := regularExecutablePath(candidate); resolved != "" {
				return resolved
			}
		}
		return ""
	}

	// 1. 逐项扫描 PATH，显式跳过 WSL 桩文件（System32/SysWOW64/WindowsApps）。
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		if resolved := validWindowsBashPath(filepath.Join(dir, "bash.exe")); resolved != "" {
			return resolved
		}
	}

	// 2. 由 PATH 中的 git.exe 反推其安装根目录下的 bin\bash.exe 与 usr\bin\bash.exe（覆盖自定义安装目录与便携版）。
	if gitPath, err := exec.LookPath("git"); err == nil {
		if resolved := findBashFromGitPath(gitPath); resolved != "" {
			return resolved
		}
	}

	// 3. 常见 Windows Git 默认安装目录兜底。
	for _, root := range windowsDefaultGitRoots() {
		for _, rel := range []string{
			filepath.Join("bin", "bash.exe"),
			filepath.Join("usr", "bin", "bash.exe"),
		} {
			if resolved := validWindowsBashPath(filepath.Join(root, rel)); resolved != "" {
				return resolved
			}
		}
	}
	return ""
}

// findPowerShell 仅在 Windows 上探测可用的 PowerShell 解释器：优先 PowerShell 7+（pwsh），回退 Windows PowerShell 5.1。
func findPowerShell() (tools.PowerShellSpec, bool) {
	if runtime.GOOS != "windows" {
		return tools.PowerShellSpec{}, false
	}
	if path, err := exec.LookPath("pwsh"); err == nil {
		if resolved := regularExecutablePath(path); resolved != "" {
			return tools.PowerShellSpec{
				Path:    resolved,
				Edition: tools.PowerShellCore,
			}, true
		}
	}
	if systemRoot := os.Getenv("SystemRoot"); filepath.IsAbs(systemRoot) {
		builtin := filepath.Join(systemRoot, "System32", "WindowsPowerShell", "v1.0", "powershell.exe")
		if resolved := regularExecutablePath(builtin); resolved != "" {
			return tools.PowerShellSpec{
				Path:    resolved,
				Edition: tools.PowerShellDesktop,
			}, true
		}
	}
	if path, err := exec.LookPath("powershell.exe"); err == nil {
		if resolved := regularExecutablePath(path); resolved != "" {
			return tools.PowerShellSpec{
				Path:    resolved,
				Edition: tools.PowerShellDesktop,
			}, true
		}
	}
	return tools.PowerShellSpec{}, false
}

func findBashFromGitPath(gitPath string) string {
	paths := []string{gitPath}
	if evaluated, err := filepath.EvalSymlinks(gitPath); err == nil && evaluated != "" && evaluated != gitPath {
		paths = append(paths, evaluated)
	}
	for _, current := range paths {
		abs, err := filepath.Abs(current)
		if err != nil {
			continue
		}
		dir := filepath.Dir(abs)
		// 依次检查 git.exe 同目录及其向上两级根目录（兼容 cmd/git.exe、bin/git.exe、mingw64/bin/git.exe）。
		for range 3 {
			for _, candidate := range []string{
				filepath.Join(dir, "bash.exe"),
				filepath.Join(dir, "bin", "bash.exe"),
				filepath.Join(dir, "usr", "bin", "bash.exe"),
			} {
				if resolved := validWindowsBashPath(candidate); resolved != "" {
					return resolved
				}
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return ""
}

func windowsDefaultGitRoots() []string {
	var roots []string
	for _, envName := range []string{"ProgramFiles", "ProgramFiles(x86)"} {
		if dir := os.Getenv(envName); filepath.IsAbs(dir) {
			roots = append(roots, filepath.Join(dir, "Git"))
		}
	}
	if localAppData := os.Getenv("LocalAppData"); filepath.IsAbs(localAppData) {
		roots = append(roots, filepath.Join(localAppData, "Programs", "Git"))
	}
	return roots
}

func validWindowsBashPath(candidate string) string {
	resolved := regularExecutablePath(candidate)
	if resolved == "" || isWindowsWSLBashStub(resolved) {
		return ""
	}
	return resolved
}

// isWindowsWSLBashStub 识别 Windows 内置 WSL 入口桩文件，避免将 WSL bash 误判为本机 Git Bash。
func isWindowsWSLBashStub(absPath string) bool {
	cleaned := filepath.Clean(absPath)
	if systemRoot := os.Getenv("SystemRoot"); filepath.IsAbs(systemRoot) {
		for _, subDir := range []string{"System32", "SysWOW64", "Sysnative"} {
			stub := filepath.Clean(filepath.Join(systemRoot, subDir, "bash.exe"))
			if strings.EqualFold(cleaned, stub) {
				return true
			}
		}
	}
	if localAppData := os.Getenv("LocalAppData"); filepath.IsAbs(localAppData) {
		stub := filepath.Clean(filepath.Join(localAppData, "Microsoft", "WindowsApps", "bash.exe"))
		if strings.EqualFold(cleaned, stub) {
			return true
		}
	}
	return false
}

func regularExecutablePath(candidate string) string {
	abs, err := filepath.Abs(candidate)
	if err != nil {
		return ""
	}
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return abs
}
