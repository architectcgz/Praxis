package openairesponses

import (
	"encoding/json"
	"errors"
)

type responseEvent interface{ eventHeader() responseEventHeader }

type responseEventHeader struct {
	Type           string `json:"type"`
	SequenceNumber *int64 `json:"sequence_number"`
}

func (h responseEventHeader) eventHeader() responseEventHeader { return h }

type responseItemReference struct {
	ItemID      string `json:"item_id"`
	OutputIndex *int   `json:"output_index"`
}

type responseContentReference struct {
	responseItemReference
	ContentIndex *int `json:"content_index"`
}

type responseSummaryReference struct {
	responseItemReference
	SummaryIndex *int `json:"summary_index"`
}

func (r responseItemReference) validateReference() error {
	if r.OutputIndex == nil || *r.OutputIndex < 0 || r.ItemID == "" {
		return errors.New("responses invalid item reference")
	}
	return nil
}

func (r responseContentReference) validateReference() error {
	if err := r.responseItemReference.validateReference(); err != nil {
		return err
	}
	if r.ContentIndex == nil || *r.ContentIndex < 0 {
		return errors.New("responses invalid content_index")
	}
	return nil
}

func (r responseSummaryReference) validateReference() error {
	if err := r.responseItemReference.validateReference(); err != nil {
		return err
	}
	if r.SummaryIndex == nil || *r.SummaryIndex < 0 {
		return errors.New("responses invalid summary_index")
	}
	return nil
}

type responseCreatedEvent struct {
	responseEventHeader
	Response *responseSnapshot `json:"response"`
}

type responseInProgressEvent struct {
	responseEventHeader
	Response *responseSnapshot `json:"response"`
}

type responseCompletedEvent struct {
	responseEventHeader
	Response *responseSnapshot `json:"response"`
}

type responseFailedEvent struct {
	responseEventHeader
	Response *responseSnapshot `json:"response"`
}

type responseIncompleteEvent struct {
	responseEventHeader
	Response *responseSnapshot `json:"response"`
}

type responseOutputItemAddedEvent struct {
	responseEventHeader
	OutputIndex *int           `json:"output_index"`
	Item        responseOutput `json:"item"`
}

type responseOutputItemDoneEvent struct {
	responseEventHeader
	OutputIndex *int           `json:"output_index"`
	Item        responseOutput `json:"item"`
}

type responseContentPartAddedEvent struct {
	responseEventHeader
	responseContentReference
	Part responsePart `json:"part"`
}

type responseContentPartDoneEvent struct {
	responseEventHeader
	responseContentReference
	Part responsePart `json:"part"`
}

type responseOutputTextDeltaEvent struct {
	responseEventHeader
	responseContentReference
	Delta       string  `json:"delta"`
	Obfuscation *string `json:"obfuscation"`
}

type responseOutputTextDoneEvent struct {
	responseEventHeader
	responseContentReference
	Text string `json:"text"`
}

type responseRefusalDeltaEvent struct {
	responseEventHeader
	responseContentReference
	Delta string `json:"delta"`
}

type responseRefusalDoneEvent struct {
	responseEventHeader
	responseContentReference
	Refusal string `json:"refusal"`
}

type responseReasoningSummaryPartAddedEvent struct {
	responseEventHeader
	responseSummaryReference
	Part responseSummaryText `json:"part"`
}

type responseReasoningSummaryPartDoneEvent struct {
	responseEventHeader
	responseSummaryReference
	Part   responseSummaryText `json:"part"`
	Status *string             `json:"status"`
}

type responseReasoningSummaryTextDeltaEvent struct {
	responseEventHeader
	responseSummaryReference
	Delta       string  `json:"delta"`
	Obfuscation *string `json:"obfuscation"`
}

type responseReasoningSummaryTextDoneEvent struct {
	responseEventHeader
	responseSummaryReference
	Text string `json:"text"`
}

type responseReasoningTextDeltaEvent struct {
	responseEventHeader
	responseContentReference
	Delta       string  `json:"delta"`
	Obfuscation *string `json:"obfuscation"`
}

type responseReasoningTextDoneEvent struct {
	responseEventHeader
	responseContentReference
	Text string `json:"text"`
}

type responseFunctionCallArgumentsDeltaEvent struct {
	responseEventHeader
	responseItemReference
	Delta       string  `json:"delta"`
	Obfuscation *string `json:"obfuscation"`
}

type responseFunctionCallArgumentsDoneEvent struct {
	responseEventHeader
	responseItemReference
	Arguments string `json:"arguments"`
}

type responseErrorEvent struct {
	responseEventHeader
	Code    *string `json:"code"`
	Message string  `json:"message"`
	Param   *string `json:"param"`
}

// decodeResponseEvent 先分派顶层事件类型，再验证该类型的必填字段与索引范围。
func decodeResponseEvent(data []byte) (responseEvent, error) {
	fields, err := parseJSONObject(data)
	if err != nil {
		return nil, err
	}
	if err := validateRequiredFields(fields, "type", "sequence_number"); err != nil {
		return nil, err
	}
	var header responseEventHeader
	if err := json.Unmarshal(fields["type"], &header.Type); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(fields["sequence_number"], &header.SequenceNumber); err != nil {
		return nil, err
	}
	if header.Type == "" {
		return nil, errors.New("responses invalid event type")
	}
	if header.SequenceNumber == nil || *header.SequenceNumber < 0 {
		return nil, errors.New("responses negative sequence_number")
	}
	var event responseEvent
	var required []string
	switch header.Type {
	case eventResponseCreated:
		event = &responseCreatedEvent{}
		required = []string{"response"}
	case eventResponseInProgress:
		event = &responseInProgressEvent{}
		required = []string{"response"}
	case eventResponseCompleted:
		event = &responseCompletedEvent{}
		required = []string{"response"}
	case eventResponseFailed:
		event = &responseFailedEvent{}
		required = []string{"response"}
	case eventResponseIncomplete:
		event = &responseIncompleteEvent{}
		required = []string{"response"}
	case eventOutputItemAdded:
		event = &responseOutputItemAddedEvent{}
		required = []string{"output_index", "item"}
	case eventOutputItemDone:
		event = &responseOutputItemDoneEvent{}
		required = []string{"output_index", "item"}
	case eventContentPartAdded:
		event = &responseContentPartAddedEvent{}
		required = []string{
			"item_id",
			"output_index",
			"content_index",
			"part",
		}
	case eventContentPartDone:
		event = &responseContentPartDoneEvent{}
		required = []string{
			"item_id",
			"output_index",
			"content_index",
			"part",
		}
	case eventOutputTextDelta:
		event = &responseOutputTextDeltaEvent{}
		required = []string{
			"item_id",
			"output_index",
			"content_index",
			"delta",
		}
	case eventOutputTextDone:
		event = &responseOutputTextDoneEvent{}
		required = []string{
			"item_id",
			"output_index",
			"content_index",
			"text",
		}
	case eventRefusalDelta:
		event = &responseRefusalDeltaEvent{}
		required = []string{
			"item_id",
			"output_index",
			"content_index",
			"delta",
		}
	case eventRefusalDone:
		event = &responseRefusalDoneEvent{}
		required = []string{
			"item_id",
			"output_index",
			"content_index",
			"refusal",
		}
	case eventReasoningSummaryPartAdded:
		event = &responseReasoningSummaryPartAddedEvent{}
		required = []string{
			"item_id",
			"output_index",
			"summary_index",
			"part",
		}
	case eventReasoningSummaryPartDone:
		event = &responseReasoningSummaryPartDoneEvent{}
		required = []string{
			"item_id",
			"output_index",
			"summary_index",
			"part",
		}
	case eventReasoningSummaryTextDelta:
		event = &responseReasoningSummaryTextDeltaEvent{}
		required = []string{
			"item_id",
			"output_index",
			"summary_index",
			"delta",
		}
	case eventReasoningSummaryTextDone:
		event = &responseReasoningSummaryTextDoneEvent{}
		required = []string{
			"item_id",
			"output_index",
			"summary_index",
			"text",
		}
	case eventReasoningTextDelta:
		event = &responseReasoningTextDeltaEvent{}
		required = []string{
			"item_id",
			"output_index",
			"content_index",
			"delta",
		}
	case eventReasoningTextDone:
		event = &responseReasoningTextDoneEvent{}
		required = []string{
			"item_id",
			"output_index",
			"content_index",
			"text",
		}
	case eventFunctionCallArgumentsDelta:
		event = &responseFunctionCallArgumentsDeltaEvent{}
		required = []string{"item_id", "output_index", "delta"}
	case eventFunctionCallArgumentsDone:
		event = &responseFunctionCallArgumentsDoneEvent{}
		required = []string{"item_id", "output_index", "arguments"}
	case eventStreamError:
		event = &responseErrorEvent{}
		required = []string{"message"}
	case eventResponseQueued, eventOutputTextAnnotationAdded:
		// 排队通知与文本引用元数据不改变正文或终态。
		return &header, nil
	default:
		return &header, nil
	}
	if err := validateRequiredFields(fields, required...); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(data, event); err != nil {
		return nil, err
	}
	if reference, ok := event.(interface{ validateReference() error }); ok {
		if err := reference.validateReference(); err != nil {
			return nil, err
		}
	}
	var outputIndex *int
	switch e := event.(type) {
	case *responseOutputItemAddedEvent:
		outputIndex = e.OutputIndex
	case *responseOutputItemDoneEvent:
		outputIndex = e.OutputIndex
	}
	if outputIndex != nil && *outputIndex < 0 {
		return nil, errors.New("responses negative output_index")
	}
	if e, ok := event.(*responseReasoningSummaryPartDoneEvent); ok && e.Status != nil && *e.Status != statusIncomplete {
		return nil, errors.New("responses invalid summary completion status")
	}
	return event, nil
}
