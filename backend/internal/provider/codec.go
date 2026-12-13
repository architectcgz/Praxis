package provider

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// ParseJSONObject 将外部 JSON 载荷解码为顶层字段映射，拒绝 null 与非对象载荷。
func ParseJSONObject(protocol string, data []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	if fields == nil {
		return nil, fmt.Errorf("%s schema requires an object", protocol)
	}
	return fields, nil
}

// ValidateRequiredFields 校验对象中指定必填字段均存在且不为 JSON null。
func ValidateRequiredFields(
	protocol string,
	fields map[string]json.RawMessage,
	required ...string,
) error {
	for _, name := range required {
		if raw := fields[name]; len(raw) == 0 || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s missing or null field %q", protocol, name)
		}
	}
	return nil
}

// DecodeObject 校验必填且非空字段后再反序列化目标结构体，保留未知附加字段的扩展空间。
func DecodeObject(
	protocol string,
	data []byte,
	target any,
	required ...string,
) error {
	fields, err := ParseJSONObject(protocol, data)
	if err != nil {
		return err
	}
	if err := ValidateRequiredFields(protocol, fields, required...); err != nil {
		return err
	}
	return json.Unmarshal(data, target)
}
