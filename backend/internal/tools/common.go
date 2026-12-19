// Package tools 提供基于 toolcore 协议的精简内置文件、搜索、终端、联网、记忆与定时任务工具集合。
package tools

import (
	"encoding/json"
	"fmt"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/memory"
	"praxis/internal/provider"
	"praxis/internal/toolcore"
)

// 内置工作工具统一名称常量，用于工具定义与智能体 allow/deny 规则对齐。
const (
	ToolNameReadFile       = "read_file"
	ToolNameWriteFile      = "write_file"
	ToolNameEditFile       = "edit_file"
	ToolNameListDir        = "list_dir"
	ToolNameSearchFiles    = "search_files"
	ToolNameShell          = "shell"
	ToolNameWebFetch       = "web_fetch"
	ToolNameMemoryRead     = "memory_read"
	ToolNameMemoryWrite    = "memory_write"
	ToolNameMemorySearch   = "memory_search"
	ToolNameMemoryDelete   = "memory_delete"
	ToolNameScheduleCreate = "schedule_create"
	ToolNameScheduleList   = "schedule_list"
	ToolNameScheduleDelete = "schedule_delete"
)

// BuiltinOptions 汇总组装标准内置工具集所需的外部依赖与路径护栏。
type BuiltinOptions struct {
	PathGuard   toolcore.PathGuard
	Shell       ShellSpec
	Proxy       provider.Proxy
	MemoryScope MemoryScopeResolver
	Schedules   ScheduleService
}

// NewBuiltins 按给定依赖一次性构造全套标准内置工具（未提供的可选能力如 Memory/Schedules 自动跳过）。
func NewBuiltins(opts BuiltinOptions) []toolcore.Tool {
	shellSpec := opts.Shell
	if shellSpec.Path == "" {
		shellSpec = DetectShell()
	}
	list := []toolcore.Tool{
		NewReadFile(opts.PathGuard),
		NewWriteFile(opts.PathGuard),
		NewEditFile(opts.PathGuard),
		NewListDir(opts.PathGuard),
		NewSearchFiles(opts.PathGuard),
		NewWebFetch(opts.Proxy),
	}
	if shellSpec.Path != "" {
		list = append(list, NewShell(shellSpec))
	}
	if opts.MemoryScope != nil {
		list = append(list, NewMemoryTools(opts.MemoryScope)...)
	}
	if opts.Schedules != nil {
		list = append(list, NewScheduleTools(opts.Schedules)...)
	}
	return list
}

// MemoryScopeResolver 按工具执行上下文解析当前房间与智能体对应的作用域隔离记忆视图。
type MemoryScopeResolver func(env toolcore.Environment) *memory.ScopedView

func jsonResult(payload any) (toolcore.ToolResult, error) {
	encoded, err := json.Marshal(payload)
	if err != nil {
		return toolcore.ToolResult{}, core.NewError(
			core.ErrInternal,
			"序列化工具输出失败。",
			fmt.Errorf("marshal tool result: %w", err),
		)
	}
	return toolcore.ToolResult{
		Text: string(encoded),
		Data: payload,
	}, nil
}

func truncateUTF8(text string, maxBytes int) string {
	if len(text) <= maxBytes {
		return text
	}
	cut := max(maxBytes-3, 0)
	for cut > 0 && !utf8.RuneStart(text[cut]) {
		cut--
	}
	return text[:cut] + "..."
}
