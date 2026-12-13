package anthropicmessages

import (
	"encoding/json"
	"errors"
	"fmt"

	"praxis/internal/provider"
)

type contentBlock interface{ blockType() string }

type blockHeader struct {
	Type string `json:"type"`
}

func (b blockHeader) blockType() string { return b.Type }

type textBlock struct {
	blockHeader
	Text string `json:"text"`
	// 文本模式保留引用元数据，但只输出正文，不生成独立引用事件。
	Citations []json.RawMessage `json:"citations"`
}

type toolUseBlock struct {
	blockHeader
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type thinkingBlock struct {
	blockHeader
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

type redactedThinkingBlock struct {
	blockHeader
	Data string `json:"data"`
}

type contentBlockUnion struct {
	Value contentBlock
	Raw   map[string]json.RawMessage
}

// UnmarshalJSON 按 content_block.type 建立具体类型，签名与加密数据不混入展示正文。
func (b *contentBlockUnion) UnmarshalJSON(data []byte) error {
	fields, err := provider.ParseJSONObject(protocolName, data)
	if err != nil {
		return err
	}
	if err := provider.ValidateRequiredFields(protocolName, fields, "type"); err != nil {
		return err
	}
	var blockType string
	if err := json.Unmarshal(fields["type"], &blockType); err != nil {
		return err
	}
	var block contentBlock
	var required []string
	switch blockType {
	case blockTypeText:
		block = &textBlock{}
		required = []string{"text"}
	case blockTypeToolUse:
		block = &toolUseBlock{}
		required = []string{"id", "name", "input"}
	case blockTypeThinking:
		block = &thinkingBlock{}
		required = []string{"thinking", "signature"}
	case blockTypeRedactedThinking:
		block = &redactedThinkingBlock{}
		required = []string{"data"}
	default:
		return fmt.Errorf("anthropic unsupported content block %q", blockType)
	}
	if err := provider.ValidateRequiredFields(protocolName, fields, required...); err != nil {
		return err
	}
	if err := json.Unmarshal(data, block); err != nil {
		return err
	}
	switch value := block.(type) {
	case *toolUseBlock:
		var input map[string]json.RawMessage
		if value.ID == "" || value.Name == "" || json.Unmarshal(value.Input, &input) != nil || input == nil {
			return errors.New("anthropic invalid tool_use schema")
		}
	case *redactedThinkingBlock:
		if value.Data == "" {
			return errors.New("anthropic redacted_thinking missing data")
		}
	}
	b.Raw = fields
	b.Value = block
	return nil
}

type contentDelta interface{ deltaType() string }

type deltaHeader struct {
	Type string `json:"type"`
}

func (d deltaHeader) deltaType() string { return d.Type }

type textDelta struct {
	deltaHeader
	Text string `json:"text"`
}

type thinkingDelta struct {
	deltaHeader
	Thinking string `json:"thinking"`
}

type signatureDelta struct {
	deltaHeader
	Signature string `json:"signature"`
}

type inputJSONDelta struct {
	deltaHeader
	PartialJSON string `json:"partial_json"`
}

// citationsDelta 仅用于校验块归属，不把引用元数据转换成正文。
type citationsDelta struct {
	deltaHeader
	Citation json.RawMessage `json:"citation"`
}

type contentDeltaUnion struct{ Value contentDelta }

// UnmarshalJSON 分派第二层 delta.type，未知增量可能损坏已注册块，必须拒绝。
func (d *contentDeltaUnion) UnmarshalJSON(data []byte) error {
	fields, err := provider.ParseJSONObject(protocolName, data)
	if err != nil {
		return err
	}
	if err := provider.ValidateRequiredFields(protocolName, fields, "type"); err != nil {
		return err
	}
	var deltaType string
	if err := json.Unmarshal(fields["type"], &deltaType); err != nil {
		return err
	}
	var delta contentDelta
	var field string
	switch deltaType {
	case deltaTypeText:
		delta, field = &textDelta{}, "text"
	case deltaTypeThinking:
		delta, field = &thinkingDelta{}, "thinking"
	case deltaTypeSignature:
		delta, field = &signatureDelta{}, "signature"
	case deltaTypeInputJSON:
		delta, field = &inputJSONDelta{}, "partial_json"
	case deltaTypeCitations:
		delta, field = &citationsDelta{}, "citation"
	default:
		return fmt.Errorf("anthropic unsupported content delta %q", deltaType)
	}
	if err := provider.ValidateRequiredFields(protocolName, fields, field); err != nil {
		return err
	}
	if err := json.Unmarshal(data, delta); err != nil {
		return err
	}
	d.Value = delta
	return nil
}
