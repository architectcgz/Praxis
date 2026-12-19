// Package platform 提供全后端共用的标识生成、跨平台目录防逃逸、单实例锁、计时与诊断日志原语。
package platform

import (
	"fmt"

	"github.com/google/uuid"
)

const maxResourceNameLen = 128

func newPrefixedID(prefix string) string {
	return prefix + "_" + uuid.Must(uuid.NewV7()).String()
}

// NewRoomID 生成带 room_ 前缀的时间有序 UUIDv7 房间标识。
func NewRoomID() string {
	return newPrefixedID("room")
}

// NewScheduleID 生成带 sched_ 前缀的时间有序 UUIDv7 定时任务标识。
func NewScheduleID() string {
	return newPrefixedID("sched")
}

// NewRunID 生成带 run_ 前缀的时间有序 UUIDv7 运行标识。
func NewRunID() string {
	return newPrefixedID("run")
}

// NewCallID 生成带 call_ 前缀的时间有序 UUIDv7 工具调用标识。
func NewCallID() string {
	return newPrefixedID("call")
}

// NewShortID 生成 4 位十六进制短标识，用于审批确认码等人工输入场景。
func NewShortID() string {
	raw := uuid.Must(uuid.NewV7())
	return fmt.Sprintf("%02x%02x", raw[14], raw[15])
}

// ValidResourceName 按字符白名单校验可安全拼入路径段的资源名，阻断路径穿越与 Windows 保留设备名。
func ValidResourceName(name string) bool {
	if len(name) == 0 || len(name) > maxResourceNameLen {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !((c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '_' || c == '-') {
			return false
		}
	}
	return !IsWindowsReservedName(name)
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
