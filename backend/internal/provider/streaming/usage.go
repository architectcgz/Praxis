package streaming

import "encoding/json"

// DecodeUsage 独立解码可选统计字段；缺失或格式无效时仅记录脱敏诊断日志并返回 false，不影响正文流。
func DecodeUsage(data *json.RawMessage, target any, protocol string, warnf func(string, ...any)) bool {
	if data == nil {
		return false
	}
	if err := json.Unmarshal(*data, target); err != nil {
		if warnf != nil {
			warnf("ignoring invalid model usage protocol=%s reason=invalid_schema", protocol)
		}
		return false
	}
	return true
}
