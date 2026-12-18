// Package platform 提供全后端共用的标识生成、跨平台目录防逃逸与结构化诊断日志原语。
package platform

import "github.com/google/uuid"

const maxResourceIDLen = 128

func newPrefixedID(prefix string) string {
	return prefix + "_" + uuid.Must(uuid.NewV7()).String()
}

// NewScheduleID 生成带 sched_ 前缀的时间有序 UUIDv7 定时任务标识。
func NewScheduleID() string {
	return newPrefixedID("sched")
}

// NewSessionID 生成带 sess_ 前缀的时间有序 UUIDv7 会话标识。
func NewSessionID() string {
	return newPrefixedID("sess")
}

// NewSubagentID 生成带 sub_ 前缀的时间有序 UUIDv7 子代理标识。
func NewSubagentID() string {
	return newPrefixedID("sub")
}

// NewRunID 生成带 run_ 前缀的时间有序 UUIDv7 执行标识。
func NewRunID() string {
	return newPrefixedID("run")
}

// NewTurnID 生成带 turn_ 前缀的时间有序 UUIDv7 轮次标识。
func NewTurnID() string {
	return newPrefixedID("turn")
}

// NewRequestID 生成带 req_ 前缀的时间有序 UUIDv7 模型请求标识。
func NewRequestID() string {
	return newPrefixedID("req")
}

// PrimaryAgentID 由合法 sessionID 确定性派生主代理 ID，避免在 SQLite 中重复持久化。
func PrimaryAgentID(sessionID string) string {
	return "primary_" + sessionID
}

// ValidResourceID 按字符白名单校验可拼入磁盘路径的资源 ID，阻断路径穿越与 Windows 保留设备名。
func ValidResourceID(id string) bool {
	if len(id) == 0 || len(id) > maxResourceIDLen {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-') {
			return false
		}
	}
	return !IsWindowsReservedName(id)
}

// IsWindowsReservedName 按大小写不敏感规则判断名称是否为 Windows 保留设备名（CON/PRN/AUX/NUL/COM1..9/LPT1..9）。
func IsWindowsReservedName(name string) bool {
	if len(name) != 3 && len(name) != 4 {
		return false
	}
	var lower [4]byte
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		lower[i] = c
	}
	normalized := string(lower[:len(name)])
	if len(name) == 3 {
		switch normalized {
		case "con", "prn", "aux", "nul":
			return true
		}
		return false
	}
	prefix := normalized[:3]
	return (prefix == "com" || prefix == "lpt") && lower[3] >= '1' && lower[3] <= '9'
}
