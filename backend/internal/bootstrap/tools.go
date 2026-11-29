package bootstrap

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"praxis/internal/config"
	"praxis/internal/engine/coordinator"
	"praxis/internal/identity"
	"praxis/internal/tools"
	"runtime"
)

func buildToolRegistry(policy config.ToolRuntime, extensions []tools.Tool) (*tools.ToolRegistry, error) {
	registry := tools.NewToolRegistry()
	builtins := []tools.Tool{
		tools.NewReadFile(tools.ReadFileLimits{
			DefaultReadBytes:  policy.ReadFile.DefaultReadBytes,
			MaxReadBytes:      policy.ReadFile.MaxReadBytes,
			InlineResultBytes: policy.InlineResultBytes,
		}),
		tools.NewBash(findBash(), tools.BashLimits{
			DefaultTimeoutSeconds: policy.Bash.DefaultTimeoutSeconds,
			MaxTimeoutSeconds:     policy.Bash.MaxTimeoutSeconds,
			MaxCommandBytes:       policy.Bash.MaxCommandBytes,
			ExitWait:              policy.Bash.ExitWait,
			InlineResultBytes:     policy.InlineResultBytes,
		}),
		tools.NewApplyPatch(policy.MaxPatchBytes),
	}
	for _, candidate := range append(builtins, extensions...) {
		if err := registry.Register(candidate); err != nil {
			return nil, err
		}
	}
	return registry, nil
}

func registerSystemTools(registry *tools.ToolRegistry, core *coordinator.Coordinator) error {
	for _, definition := range []tools.ToolDefinition{tools.ListToolsDefinition(), tools.LoadToolsDefinition()} {
		if err := registry.ReserveSystem(definition); err != nil {
			return err
		}
	}
	for _, candidate := range tools.SubagentTools(subagentRuntime{Coordinator: core}) {
		if err := registry.RegisterSystem(candidate); err != nil {
			return err
		}
	}
	return nil
}

// subagentRuntime 只投影工具需要的定义摘要和报告引用，其余协作能力直接使用协调器实现。
type subagentRuntime struct {
	*coordinator.Coordinator
}

func (r subagentRuntime) ListSubagentDefinitions(env tools.Environment) ([]tools.SubagentDefinition, error) {
	definitions, err := r.Coordinator.ListSubagentDefinitions(env)
	if err != nil {
		return nil, err
	}
	summaries := make([]tools.SubagentDefinition, len(definitions))
	for i, definition := range definitions {
		summaries[i] = tools.SubagentDefinition{
			ID:          definition.ID,
			Name:        definition.Name,
			Description: definition.Description,
		}
	}
	return summaries, nil
}

func (r subagentRuntime) WaitSubagents(ctx context.Context, env tools.Environment, ids []identity.AgentID, all bool) ([]tools.SubagentReceipt, error) {
	reports, err := r.Coordinator.WaitSubagents(ctx, env, ids, all)
	if err != nil {
		return nil, err
	}
	receipts := make([]tools.SubagentReceipt, len(reports))
	for i, report := range reports {
		receipts[i] = tools.SubagentReceipt{
			ReportID: report.ReportID,
			AgentID:  report.AgentID,
			Outcome:  string(report.Outcome),
			Final:    report.Final,
		}
	}
	return receipts, nil
}

// findBash 只在装配时解析可执行路径；缺失不阻止启动，由实际调用报告。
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
