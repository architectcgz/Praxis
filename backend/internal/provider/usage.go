package provider

import (
	"encoding/json"
	"log/slog"

	"praxis/core"
)

// DecodeUsage 独立解码可选统计字段；缺失或格式无效时仅记录脱敏诊断日志并返回 false，不影响正文解码。
func DecodeUsage(data *json.RawMessage, target any, protocol core.ProviderProtocol) bool {
	if data == nil {
		return false
	}
	if err := json.Unmarshal(*data, target); err != nil {
		slog.Warn("ignoring invalid model usage", "protocol", string(protocol), "reason", "invalid_schema")
		return false
	}
	return true
}

// ValidateUsage 校验解码后的可选用量计数不包含负数；发现负数时记录脱敏日志并返回 false，防止写入存储边界触发损坏错。
func ValidateUsage(usage core.Usage, protocol core.ProviderProtocol) bool {
	for _, count := range []*int64{
		usage.InputTokens,
		usage.OutputTokens,
		usage.CacheReadInputTokens,
		usage.CacheCreationInputTokens,
	} {
		if count != nil && *count < 0 {
			slog.Warn("ignoring invalid model usage", "protocol", string(protocol), "reason", "negative_count")
			return false
		}
	}
	return true
}
