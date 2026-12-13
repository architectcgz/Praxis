package bootstrap

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"praxis/internal/tools"
)

// registerBuiltinTools 构造并冻结全局工具注册表：注册可配置业务工具并保留全部系统元工具与主子协作工具名，
// 供 config.Load 校验 tools.json 以及运行期只读共享。
func registerBuiltinTools() *tools.ToolRegistry {
	registry := tools.NewRegistry()

	builtins := []tools.Tool{
		tools.NewReadFile(),
		tools.NewSearchFiles(tools.ResolveRipgrepBinary()),
		tools.NewApplyPatch(),
		tools.NewBash(findBash()),
	}
	for _, candidate := range builtins {
		registry.Register(candidate)
	}

	// 仅保留系统元工具与主子协作工具名供 tools.json 禁配核验；具体实例在单次 Run/ToolSet 绑定。
	registry.ReserveSystem(tools.ListToolsDefinition())
	registry.ReserveSystem(tools.LoadToolsDefinition())
	for _, descriptor := range tools.SubagentDescriptors("") {
		registry.ReserveSystem(descriptor.Definition)
	}
	return registry
}

// findBash 仅在装配期解析 bash 可执行文件路径；缺失不阻止启动，由实际调用时报告。
func findBash() string {
	if path, err := exec.LookPath("bash"); err == nil {
		// 固定绝对路径，避免执行时被脚本工作目录重新解释。
		if absolute, err := filepath.Abs(path); err == nil {
			return absolute
		}
	}
	if runtime.GOOS == "windows" {
		if programFiles := os.Getenv("ProgramFiles"); filepath.IsAbs(programFiles) {
			if path, err := exec.LookPath(filepath.Join(programFiles, "Git", "bin", "bash.exe")); err == nil {
				return path
			}
		}
	}
	return ""
}
