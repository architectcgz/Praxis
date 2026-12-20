// Package tools 提供基于 toolcore 协议的精简内置文件、搜索、终端、联网、记忆与定时任务工具集合。
package tools

import (
	"encoding/json"
	"fmt"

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
	ToolNameStickerSend    = "sticker_send"
	ToolNameStickerSave    = "sticker_save"
)

// BuiltinOptions 汇总组装标准内置工具集所需的外部依赖与路径护栏。
type BuiltinOptions struct {
	PathGuard      toolcore.PathGuard
	Proxy          provider.Proxy
	MemoryScope    MemoryScopeResolver
	Schedules      ScheduleService
	Stickers       *StickerStore
	StickerDeliver StickerDeliverFunc
}

// NewBuiltins 按给定依赖一次性构造全套标准内置工具（未提供的可选能力如 Memory/Schedules 自动跳过）。
func NewBuiltins(opts BuiltinOptions) []toolcore.Tool {
	spec := detectShell()
	list := []toolcore.Tool{
		newReadFile(opts.PathGuard),
		newWriteFile(opts.PathGuard),
		newEditFile(opts.PathGuard),
		newListDir(opts.PathGuard),
		newSearchFiles(opts.PathGuard),
		newWebFetch(opts.Proxy),
	}
	if spec.path != "" {
		list = append(list, newShell(spec))
	}
	if opts.MemoryScope != nil {
		list = append(list, NewMemoryTools(opts.MemoryScope)...)
	}
	if opts.Schedules != nil {
		list = append(list, newScheduleTools(opts.Schedules)...)
	}
	if opts.Stickers != nil {
		list = append(list, opts.Stickers.Tools(opts.StickerDeliver)...)
	}
	return list
}

// MemoryScopeResolver 按房间类型、房间 ID 与智能体 ID 解析作用域隔离记忆视图。
type MemoryScopeResolver func(kind core.RoomKind, roomID, agentID string) *memory.ScopedView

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
