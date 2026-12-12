package bootstrap

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"

	"praxis/internal/config"
	"praxis/internal/tools"
)

// RegisterBuiltinTools 构造并冻结全局工具注册表：注册可配置业务工具并保留全部系统元工具与主子协作工具名，
// 供 config.Load 校验 tools.json 以及运行期只读共享。
func RegisterBuiltinTools(policy config.Policy) (*tools.ToolRegistry, error) {
	registry := tools.NewRegistry()

	builtins := []tools.Tool{
		tools.NewReadFile(tools.ReadFileLimits{
			DefaultReadBytes:  policy.Tools.ReadFile.DefaultReadBytes,
			MaxReadBytes:      policy.Tools.ReadFile.MaxReadBytes,
			InlineResultBytes: policy.Tools.InlineResultBytes,
		}),
		tools.NewSearchFiles(
			tools.ResolveRipgrepBinary(),
			tools.SearchFilesLimits{
				DefaultMaxResults: policy.Tools.SearchFiles.DefaultMaxResults,
				MaxResults:        policy.Tools.SearchFiles.MaxResults,
				Timeout:           policy.Tools.SearchFiles.Timeout,
				ExitWait:          policy.Tools.SearchFiles.ExitWait,
			},
		),
		tools.NewApplyPatch(policy.Tools.MaxPatchBytes),
		tools.NewBash(
			findBash(),
			tools.BashLimits{
				DefaultTimeoutSeconds: policy.Tools.Bash.DefaultTimeoutSeconds,
				MaxTimeoutSeconds:     policy.Tools.Bash.MaxTimeoutSeconds,
				MaxCommandBytes:       policy.Tools.Bash.MaxCommandBytes,
				ExitWait:              policy.Tools.Bash.ExitWait,
				InlineResultBytes:     policy.Tools.InlineResultBytes,
			},
		),
	}
	for _, candidate := range builtins {
		if err := registry.Register(candidate); err != nil {
			return nil, fmt.Errorf("register builtin tool %q: %w", candidate.Definition().Name, err)
		}
	}

	// 仅保留系统元工具与主子协作工具名供 tools.json 禁配核验；具体实例在单次 Run/ToolSet 绑定。
	reserved := []tools.ToolDefinition{
		tools.ListToolsDefinition(),
		tools.LoadToolsDefinition(),
	}
	for _, subagentTool := range tools.NewSubagentTools(nil) {
		reserved = append(reserved, subagentTool.Definition())
	}
	for _, definition := range reserved {
		if err := registry.ReserveSystem(definition); err != nil {
			return nil, fmt.Errorf("reserve system tool %q: %w", definition.Name, err)
		}
	}
	return registry, nil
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
