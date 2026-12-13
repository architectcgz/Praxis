package openairesponses

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"

	"praxis/internal/provider"
)

type responseOutputValue interface{ outputIdentity() (string, string) }

// responseOutput 保存已分派的联合值与原始数据；推理续传保留原始 JSON 载荷。
type responseOutput struct {
	Value responseOutputValue
	Raw   json.RawMessage
}

type responseMessageOutput struct {
	ID      string         `json:"id"`
	Type    string         `json:"type"`
	Role    string         `json:"role"`
	Status  string         `json:"status"`
	Content []responsePart `json:"content"`
}

type responseReasoningOutput struct {
	ID               string                  `json:"id"`
	Type             string                  `json:"type"`
	Status           *string                 `json:"status"`
	Summary          []responseSummaryText   `json:"summary"`
	Content          []responseReasoningText `json:"content"`
	EncryptedContent *string                 `json:"encrypted_content"`
}

type responseFunctionCallOutput struct {
	ID        *string `json:"id"`
	Type      string  `json:"type"`
	CallID    string  `json:"call_id"`
	Name      string  `json:"name"`
	Arguments string  `json:"arguments"`
	Status    *string `json:"status"`
}

type responseToolSearchCallOutput struct {
	ID          *string         `json:"id"`
	Type        string          `json:"type"`
	CallID      string          `json:"call_id"`
	Execution   string          `json:"execution"`
	Arguments   json.RawMessage `json:"arguments"`
	Status      *string         `json:"status"`
	compactArgs string
}

func (i *responseToolSearchCallOutput) outputIdentity() (string, string) {
	if i.ID == nil {
		return "", i.Type
	}
	return *i.ID, i.Type
}

func (i *responseMessageOutput) outputIdentity() (string, string)   { return i.ID, i.Type }
func (i *responseReasoningOutput) outputIdentity() (string, string) { return i.ID, i.Type }
func (i *responseFunctionCallOutput) outputIdentity() (string, string) {
	if i.ID == nil {
		return "", i.Type
	}
	return *i.ID, i.Type
}

// UnmarshalJSON 根据 item.type 解码独立 Schema，未知功能不伪装为正常输出。
func (i *responseOutput) UnmarshalJSON(data []byte) error {
	fields, err := provider.ParseJSONObject(protocolName, data)
	if err != nil {
		return err
	}
	if err := provider.ValidateRequiredFields(protocolName, fields, "type"); err != nil {
		return err
	}
	var itemType string
	if err := json.Unmarshal(fields["type"], &itemType); err != nil {
		return err
	}
	var status *string
	switch itemType {
	case itemTypeMessage:
		if err := provider.ValidateRequiredFields(protocolName, fields, "id", "role", "status", "content"); err != nil {
			return err
		}
		var item responseMessageOutput
		if err := json.Unmarshal(data, &item); err != nil {
			return err
		}
		if item.ID == "" || item.Role != roleAssistant {
			return errors.New("responses invalid output message identity")
		}
		for _, part := range item.Content {
			kind, _ := part.Value.partText()
			if kind != partTypeOutputText && kind != partTypeRefusal {
				return errors.New("responses message contains a non-message part")
			}
		}
		status, i.Value = &item.Status, &item
	case itemTypeReasoning:
		if err := provider.ValidateRequiredFields(protocolName, fields, "id", "summary"); err != nil {
			return err
		}
		var item responseReasoningOutput
		if err := json.Unmarshal(data, &item); err != nil {
			return err
		}
		if item.ID == "" {
			return errors.New("responses invalid reasoning ID")
		}
		status, i.Value = item.Status, &item
	case itemTypeFunctionCall:
		if err := provider.ValidateRequiredFields(protocolName, fields, "call_id", "name", "arguments"); err != nil {
			return err
		}
		var item responseFunctionCallOutput
		if err := json.Unmarshal(data, &item); err != nil {
			return err
		}
		if item.CallID == "" || item.Name == "" || (item.ID != nil && *item.ID == "") {
			return errors.New("responses invalid function identity")
		}
		status, i.Value = item.Status, &item
	case itemTypeToolSearchCall:
		if err := provider.ValidateRequiredFields(protocolName, fields, "call_id", "execution"); err != nil {
			return err
		}
		var item responseToolSearchCallOutput
		if err := json.Unmarshal(data, &item); err != nil {
			return err
		}
		if item.CallID == "" || item.Execution != executionClient || (item.ID != nil && *item.ID == "") {
			return errors.New("responses invalid client tool search identity")
		}
		args := bytes.TrimSpace(item.Arguments)
		if len(args) > 0 && !bytes.Equal(args, []byte("null")) {
			compact, err := compactJSONObject(args)
			if err != nil {
				return err
			}
			item.compactArgs = compact
		}
		status, i.Value = item.Status, &item
	default:
		return fmt.Errorf("responses unsupported output item type %q", itemType)
	}
	if status != nil && *status != statusInProgress && *status != statusCompleted && *status != statusIncomplete {
		return errors.New("responses invalid output item status")
	}
	i.Raw = bytes.Clone(data)
	return nil
}

type responsePartValue interface{ partText() (string, string) }

type responsePart struct{ Value responsePartValue }

type responseOutputText struct {
	Type        string            `json:"type"`
	Text        string            `json:"text"`
	Annotations []json.RawMessage `json:"annotations"`
}

type responseRefusal struct {
	Type    string `json:"type"`
	Refusal string `json:"refusal"`
}

type responseSummaryText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

type responseReasoningText struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

func (p *responseOutputText) partText() (string, string)    { return p.Type, p.Text }
func (p *responseRefusal) partText() (string, string)       { return p.Type, p.Refusal }
func (p *responseSummaryText) partText() (string, string)   { return p.Type, p.Text }
func (p *responseReasoningText) partText() (string, string) { return p.Type, p.Text }

// UnmarshalJSON 按 part.type 分派具体文本片段类型，不混用拒绝、摘要与推理字段。
func (p *responsePart) UnmarshalJSON(data []byte) error {
	fields, err := provider.ParseJSONObject(protocolName, data)
	if err != nil {
		return err
	}
	if err := provider.ValidateRequiredFields(protocolName, fields, "type"); err != nil {
		return err
	}
	var partType string
	if err := json.Unmarshal(fields["type"], &partType); err != nil {
		return err
	}
	var target responsePartValue
	required := []string{"type", "text"}
	switch partType {
	case partTypeOutputText:
		// 文本模式仅消费正文，引用不生成独立事件。
		target = &responseOutputText{}
		required = append(required, "annotations")
	case partTypeRefusal:
		target = &responseRefusal{}
		required = []string{"type", "refusal"}
	case partTypeReasoningText:
		target = &responseReasoningText{}
	default:
		return fmt.Errorf("responses unsupported content part %q", partType)
	}
	if err := provider.ValidateRequiredFields(protocolName, fields, required...); err != nil {
		return err
	}
	if err := json.Unmarshal(data, target); err != nil {
		return err
	}
	p.Value = target
	return nil
}

// UnmarshalJSON 验证摘要片段的固定 discriminator，允许空字符串内容。
func (p *responseSummaryText) UnmarshalJSON(data []byte) error {
	type wire responseSummaryText
	if err := provider.DecodeObject(protocolName, data, (*wire)(p), "type", "text"); err != nil {
		return err
	}
	if p.Type != partTypeSummaryText {
		return errors.New("responses invalid summary part type")
	}
	return nil
}

// UnmarshalJSON 验证原始推理文本片段的固定 discriminator。
func (p *responseReasoningText) UnmarshalJSON(data []byte) error {
	type wire responseReasoningText
	if err := provider.DecodeObject(protocolName, data, (*wire)(p), "type", "text"); err != nil {
		return err
	}
	if p.Type != partTypeReasoningText {
		return errors.New("responses invalid reasoning part type")
	}
	return nil
}
