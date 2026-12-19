package provider

import (
	"fmt"
	"regexp"

	"praxis/core"
)

var portableToolCallID = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,40}$`)

// NormalizeToolCallIDs 为单次模型请求建立确定性的 tool_call_id 规范化映射，不修改原始历史条目。
// 满足 1..40 字节 ASCII 字母/数字/下划线/连字符的 ID 原样保留，同时兼容 OpenAI Chat（40 字符上限）、OpenAI Responses 与 Anthropic；
// 不满足的 ID 映射为避开全部已有 ID 的无碰撞值。
func NormalizeToolCallIDs(messages []core.HistoryEntry) map[string]string {
	ids := make(map[string]string)
	used := make(map[string]bool)
	for _, entry := range messages {
		_, blocks := DialogueOf(entry)
		for _, block := range blocks {
			if callID, ok := blockToolCallID(block); ok {
				ids[callID] = callID
				used[callID] = true
			}
		}
	}
	sequence := 1
	for _, entry := range messages {
		_, blocks := DialogueOf(entry)
		for _, block := range blocks {
			callID, ok := blockToolCallID(block)
			if !ok {
				continue
			}
			if ids[callID] != callID || portableToolCallID.MatchString(callID) {
				continue
			}
			for {
				encoded := fmt.Sprintf("call_%d", sequence)
				sequence++
				if used[encoded] {
					continue
				}
				ids[callID] = encoded
				used[encoded] = true
				break
			}
		}
	}
	return ids
}

func blockToolCallID(block core.ContentBlock) (string, bool) {
	switch block.Kind {
	case core.ContentBlockToolCall, core.ContentBlockToolResult:
		return block.CallID, true
	default:
		return "", false
	}
}
