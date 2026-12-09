package openairesponses

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"

	"praxis/core"
	"praxis/internal/provider"
	"praxis/internal/provider/httpclient"
	"praxis/internal/provider/streaming"
	"praxis/internal/tools"
)

type decoder struct {
	warnf           func(string, ...any)
	target          core.ModelConfig
	allowTools      bool
	allowToolSearch bool
}

type responsePartKey struct {
	Kind  string
	Index int
}

type responsePartState struct {
	Text       string
	TextDone   bool
	Closed     bool
	Incomplete bool
}

type responseItemState struct {
	Item          responseOutputValue
	Parts         map[responsePartKey]*responsePartState
	Arguments     string
	ArgumentsDone bool
	Completed     bool
	Raw           json.RawMessage
}

type responseDecoderState struct {
	warnf           func(string, ...any)
	target          core.ModelConfig
	allowTools      bool
	allowToolSearch bool
	Items           map[int]*responseItemState
	IDs             map[string]int
	Identity        *responseSnapshot
	InProgress      bool
	Refused         bool
}

// decodeResponse 解码非流式 Responses JSON 响应并校验 B4 契约与工具声明边界。
func decodeResponse(
	data []byte,
	target core.ModelConfig,
	allowTools bool,
	allowToolSearch bool,
	warnf func(string, ...any),
) (provider.Response, error) {
	var snapshot responseSnapshot
	if err := json.Unmarshal(data, &snapshot); err != nil {
		return provider.Response{}, httpclient.ContractError(fmt.Errorf("decode openai responses body: %w", err))
	}
	if snapshot.Status == nil {
		return provider.Response{}, httpclient.ContractError(errors.New("responses missing status"))
	}
	status := *snapshot.Status
	usage := decodeResponseUsage(snapshot.Usage, warnf)

	switch status {
	case statusFailed:
		if snapshot.Error != nil {
			return provider.Response{}, classifyResponsesError(snapshot.Error.Code, snapshot.Error.Message)
		}
		return provider.Response{}, httpclient.ProviderError(nil, false, errors.New("responses failed"))
	case statusCompleted:
		if snapshot.Error != nil || snapshot.IncompleteDetails != nil {
			return provider.Response{}, httpclient.ContractError(
				errors.New("responses completed with error or incomplete details"),
			)
		}
	case statusIncomplete:
	default:
		return provider.Response{}, httpclient.ContractError(
			fmt.Errorf("responses unexpected synchronous status %q", status),
		)
	}

	var (
		blocks    []core.ContentBlock
		textBuf   strings.Builder
		toolCalls []provider.ToolCall
		seenCalls = make(map[string]bool)
		refused   bool
	)
	// 第一趟：校验全部输出项完整性、唯一 call_id、工具声明边界与拒答标志。
	for _, output := range snapshot.Output {
		switch item := output.Value.(type) {
		case *responseMessageOutput:
			if status == statusCompleted && item.Status != statusCompleted {
				return provider.Response{}, httpclient.ContractError(
					errors.New("responses completed with incomplete message"),
				)
			}
			for _, part := range item.Content {
				kind, text := part.Value.partText()
				if kind == partTypeRefusal && text != "" {
					refused = true
				}
			}

		case *responseReasoningOutput:
			if status == statusCompleted && item.Status != nil && *item.Status != statusCompleted {
				return provider.Response{}, httpclient.ContractError(
					errors.New("responses completed with incomplete reasoning"),
				)
			}
			if status == statusCompleted && stringValue(item.EncryptedContent) != "" &&
				len(output.Raw) > core.MaxReasoningStateBytes {
				return provider.Response{}, httpclient.ContractError(
					errors.New("responses reasoning state payload exceeds size limit"),
				)
			}

		case *responseFunctionCallOutput:
			if !allowTools {
				return provider.Response{}, httpclient.ContractError(
					errors.New("responses returned function_call when no tools were declared"),
				)
			}
			if status == statusCompleted && item.Status != nil && *item.Status != statusCompleted {
				return provider.Response{}, httpclient.ContractError(
					errors.New("responses completed with incomplete function"),
				)
			}
			if seenCalls[item.CallID] {
				return provider.Response{}, httpclient.ContractError(errors.New("responses duplicate call_id"))
			}
			seenCalls[item.CallID] = true

		case *responseToolSearchCallOutput:
			if !allowToolSearch {
				return provider.Response{}, httpclient.ContractError(
					errors.New("responses returned tool_search_call when tool search was not declared"),
				)
			}
			if status == statusCompleted && item.Status != nil && *item.Status != statusCompleted {
				return provider.Response{}, httpclient.ContractError(
					errors.New("responses completed with incomplete tool search"),
				)
			}
			if seenCalls[item.CallID] {
				return provider.Response{}, httpclient.ContractError(errors.New("responses duplicate call_id"))
			}
			if item.compactArgs == "" {
				return provider.Response{}, httpclient.ContractError(
					errors.New("responses tool search arguments must be a JSON object"),
				)
			}
			seenCalls[item.CallID] = true
		}
	}

	// 第二趟：按原始 output 顺序组装内容块；仅正常完成且未拒答时交付推理续传状态与工具调用。
	emitTerminalItems := status == statusCompleted && !refused
	for _, output := range snapshot.Output {
		switch item := output.Value.(type) {
		case *responseMessageOutput:
			for _, part := range item.Content {
				_, text := part.Value.partText()
				if text != "" {
					textBuf.WriteString(text)
					blocks = append(blocks, core.NewTextBlock(text))
				}
			}

		case *responseReasoningOutput:
			for _, summary := range item.Summary {
				if summary.Text != "" {
					blocks = append(blocks, core.NewThinkingBlock(summary.Text))
				}
			}
			for _, content := range item.Content {
				if content.Text != "" {
					blocks = append(blocks, core.NewThinkingBlock(content.Text))
				}
			}
			if emitTerminalItems && stringValue(item.EncryptedContent) != "" {
				blocks = append(blocks, core.NewReasoningStateBlock(&core.ReasoningState{
					ProviderID: target.ProviderID,
					Protocol:   core.ProviderProtocolOpenAIResponses,
					ModelID:    target.ModelID,
					Payload:    output.Raw,
				}))
			}

		case *responseFunctionCallOutput:
			if !emitTerminalItems {
				continue
			}
			toolCalls = append(toolCalls, provider.ToolCall{
				ID:        item.CallID,
				Name:      item.Name,
				Arguments: item.Arguments,
			})
			blocks = append(blocks, core.NewToolCallBlock(item.CallID, item.Name, item.Arguments))

		case *responseToolSearchCallOutput:
			if !emitTerminalItems {
				continue
			}
			toolCalls = append(toolCalls, provider.ToolCall{
				ID:        item.CallID,
				Name:      tools.ToolNameLoadTools,
				Arguments: item.compactArgs,
			})
			blocks = append(blocks, core.NewToolCallBlock(item.CallID, tools.ToolNameLoadTools, item.compactArgs))
		}
	}

	if status == statusIncomplete {
		detail := ""
		if snapshot.IncompleteDetails != nil {
			detail = stringValue(snapshot.IncompleteDetails.Reason)
		}
		reason := mapStopReason(status, detail, false, refused)
		if reason == provider.StopUnknown {
			return provider.Response{}, httpclient.ContractError(
				fmt.Errorf("responses unknown incomplete reason %q", detail),
			)
		}
		return provider.Response{
			Blocks:     blocks,
			Text:       textBuf.String(),
			StopReason: reason,
			Usage:      usage,
		}, nil
	}

	if refused {
		return provider.Response{
			Blocks:     blocks,
			Text:       textBuf.String(),
			StopReason: provider.StopRefused,
			Usage:      usage,
		}, nil
	}
	return provider.Response{
		Blocks:     blocks,
		Text:       textBuf.String(),
		ToolCalls:  toolCalls,
		StopReason: mapStopReason(statusCompleted, "", len(toolCalls) > 0, false),
		Usage:      usage,
	}, nil
}

// Decode 按官方具体事件分派，流式状态与最终快照一致后才释放推理状态与工具调用。
func (d decoder) Decode(
	ctx context.Context,
	reader *streaming.SSEReader,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	state := responseDecoderState{
		warnf:           d.warnf,
		target:          d.target,
		allowTools:      d.allowTools,
		allowToolSearch: d.allowToolSearch,
		Items:           map[int]*responseItemState{},
		IDs:             map[string]int{},
	}
	lastSequence := int64(-1)

	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		sse, err := reader.Next()
		if errors.Is(err, io.EOF) {
			return "", streaming.ErrUnexpectedEOF
		}
		if err != nil {
			return "", err
		}
		event, err := decodeResponseEvent([]byte(sse.Data))
		if err != nil {
			return "", fmt.Errorf("decode responses event: %w", err)
		}
		header := event.eventHeader()
		if sse.Type != "" && sse.Type != header.Type {
			return "", errors.New("responses event type mismatch")
		}
		if header.SequenceNumber != nil {
			if *header.SequenceNumber <= lastSequence {
				return "", errors.New("responses event sequence is not increasing")
			}
			lastSequence = *header.SequenceNumber
		}
		if e, ok := event.(*responseErrorEvent); ok {
			return "", classifyResponsesError(stringValue(e.Code), e.Message)
		}
		if _, unknown := event.(*responseEventHeader); unknown {
			continue
		}
		if e, ok := event.(*responseCreatedEvent); ok {
			if state.Identity != nil || e.Response.Status == nil ||
				*e.Response.Status != statusInProgress || len(e.Response.Output) != 0 {
				return "", errors.New("responses invalid or duplicate response.created")
			}
			state.Identity = e.Response
			continue
		}
		if state.Identity == nil {
			return "", errors.New("responses event before response.created")
		}

		switch e := event.(type) {
		case *responseInProgressEvent:
			if state.InProgress || state.checkIdentity(e.Response) != nil ||
				e.Response.Status == nil || *e.Response.Status != statusInProgress {
				return "", errors.New("responses invalid response.in_progress")
			}
			state.InProgress = true
		case *responseOutputItemAddedEvent:
			_, err = state.addItem(*e.OutputIndex, e.Item)
		case *responseOutputItemDoneEvent:
			item := state.Items[*e.OutputIndex]
			if item == nil || item.Completed {
				return "", errors.New("responses done for missing or completed item")
			}
			err = state.finishItem(*e.OutputIndex, e.Item, emit)
		case *responseContentPartAddedEvent:
			kind, text := e.Part.Value.partText()
			err = state.addPart(e.responseItemReference, responsePartKey{kind, *e.ContentIndex}, text, emit)
		case *responseContentPartDoneEvent:
			kind, text := e.Part.Value.partText()
			err = state.closePart(e.responseItemReference, responsePartKey{kind, *e.ContentIndex}, text, emit)
		case *responseReasoningSummaryPartAddedEvent:
			err = state.addPart(
				e.responseItemReference,
				responsePartKey{partTypeSummaryText, *e.SummaryIndex},
				e.Part.Text,
				emit,
			)
		case *responseReasoningSummaryPartDoneEvent:
			key := responsePartKey{partTypeSummaryText, *e.SummaryIndex}
			err = state.closePart(e.responseItemReference, key, e.Part.Text, emit)
			if err == nil && e.Status != nil {
				state.Items[*e.OutputIndex].Parts[key].Incomplete = true
			}
		case *responseOutputTextDeltaEvent:
			err = state.textPart(
				e.responseItemReference,
				responsePartKey{partTypeOutputText, *e.ContentIndex},
				e.Delta,
				false,
				emit,
			)
		case *responseOutputTextDoneEvent:
			err = state.textPart(
				e.responseItemReference,
				responsePartKey{partTypeOutputText, *e.ContentIndex},
				e.Text,
				true,
				emit,
			)
		case *responseRefusalDeltaEvent:
			err = state.textPart(
				e.responseItemReference,
				responsePartKey{partTypeRefusal, *e.ContentIndex},
				e.Delta,
				false,
				emit,
			)
		case *responseRefusalDoneEvent:
			err = state.textPart(
				e.responseItemReference,
				responsePartKey{partTypeRefusal, *e.ContentIndex},
				e.Refusal,
				true,
				emit,
			)
		case *responseReasoningSummaryTextDeltaEvent:
			err = state.textPart(
				e.responseItemReference,
				responsePartKey{partTypeSummaryText, *e.SummaryIndex},
				e.Delta,
				false,
				emit,
			)
		case *responseReasoningSummaryTextDoneEvent:
			err = state.textPart(
				e.responseItemReference,
				responsePartKey{partTypeSummaryText, *e.SummaryIndex},
				e.Text,
				true,
				emit,
			)
		case *responseReasoningTextDeltaEvent:
			err = state.textPart(
				e.responseItemReference,
				responsePartKey{partTypeReasoningText, *e.ContentIndex},
				e.Delta,
				false,
				emit,
			)
		case *responseReasoningTextDoneEvent:
			err = state.textPart(
				e.responseItemReference,
				responsePartKey{partTypeReasoningText, *e.ContentIndex},
				e.Text,
				true,
				emit,
			)
		case *responseFunctionCallArgumentsDeltaEvent:
			err = state.arguments(e.responseItemReference, e.Delta, false)
		case *responseFunctionCallArgumentsDoneEvent:
			err = state.arguments(e.responseItemReference, e.Arguments, true)
		case *responseCompletedEvent:
			return state.terminal(e.Response, statusCompleted, emit)
		case *responseFailedEvent:
			return state.terminal(e.Response, statusFailed, emit)
		case *responseIncompleteEvent:
			return state.terminal(e.Response, statusIncomplete, emit)
		}
		if err != nil {
			return "", err
		}
	}
}

func compactJSONObject(raw json.RawMessage) (string, error) {
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		return "", fmt.Errorf("responses tool search arguments must be a JSON object: %w", err)
	}
	if object == nil {
		return "", errors.New("responses tool search arguments must be a JSON object")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return "", err
	}
	return compact.String(), nil
}

func stringValue(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func (s *responseDecoderState) checkIdentity(response *responseSnapshot) error {
	if response.ID != s.Identity.ID {
		return errors.New("responses conflicting response identity")
	}
	return nil
}

func (s *responseDecoderState) addItem(index int, output responseOutput) (*responseItemState, error) {
	if index < 0 || s.Items[index] != nil {
		return nil, errors.New("responses duplicate or invalid output index")
	}
	switch output.Value.(type) {
	case *responseFunctionCallOutput:
		if !s.allowTools {
			return nil, errors.New("responses returned function_call when no tools were declared")
		}
	case *responseToolSearchCallOutput:
		if !s.allowToolSearch {
			return nil, errors.New("responses returned tool_search_call when tool search was not declared")
		}
	}
	id, _ := output.Value.outputIdentity()
	if id != "" {
		if _, exists := s.IDs[id]; exists {
			return nil, errors.New("responses duplicate item ID")
		}
	}
	state := &responseItemState{
		Item:  output.Value,
		Parts: map[responsePartKey]*responsePartState{},
	}
	if item, ok := output.Value.(*responseFunctionCallOutput); ok {
		state.Arguments = item.Arguments
	}
	s.Items[index] = state
	if id != "" {
		s.IDs[id] = index
	}
	return state, nil
}

func (s *responseDecoderState) eventItem(ref responseItemReference) (*responseItemState, int, error) {
	index := *ref.OutputIndex
	item := s.Items[index]
	if item == nil || item.Completed {
		return nil, 0, errors.New("responses event references missing or completed item")
	}
	id, _ := item.Item.outputIdentity()
	// function_call.id 可选；未知时通过已注册的 output_index 关联分片。
	if id != "" && ref.ItemID != id {
		return nil, 0, errors.New("responses conflicting item_id")
	}
	return item, index, nil
}

func (s *responseDecoderState) partItem(
	ref responseItemReference,
	key responsePartKey,
) (*responseItemState, int, error) {
	item, index, err := s.eventItem(ref)
	if err != nil {
		return nil, 0, err
	}
	_, itemType := item.Item.outputIdentity()
	isMessagePart := key.Kind == partTypeOutputText || key.Kind == partTypeRefusal
	isReasoningPart := key.Kind == partTypeSummaryText || key.Kind == partTypeReasoningText
	if (isMessagePart && itemType != itemTypeMessage) || (isReasoningPart && itemType != itemTypeReasoning) {
		return nil, 0, errors.New("responses content event targets wrong item type")
	}
	// 同一 content_index 不能先是正文再变成拒绝；summary_index 是独立索引空间。
	for previous := range item.Parts {
		sameSpace := (previous.Kind == partTypeSummaryText) == (key.Kind == partTypeSummaryText)
		if previous.Index == key.Index && previous.Kind != key.Kind && sameSpace {
			return nil, 0, errors.New("responses conflicting content part type")
		}
	}
	return item, index, nil
}

func (s *responseDecoderState) addPart(
	ref responseItemReference,
	key responsePartKey,
	text string,
	emit streaming.EmitFunc,
) error {
	item, index, err := s.partItem(ref, key)
	if err != nil {
		return err
	}
	if item.Parts[key] != nil {
		return errors.New("responses duplicate content part start")
	}
	part := &responsePartState{}
	item.Parts[key] = part
	return s.updatePart(index, key, part, text, false, emit)
}

func (s *responseDecoderState) textPart(
	ref responseItemReference,
	key responsePartKey,
	text string,
	done bool,
	emit streaming.EmitFunc,
) error {
	item, index, err := s.partItem(ref, key)
	if err != nil {
		return err
	}
	part := item.Parts[key]
	if part == nil || part.Closed || part.TextDone {
		return errors.New("responses text event before part start or after text completion")
	}
	if err := s.updatePart(index, key, part, text, done, emit); err != nil {
		return err
	}
	part.TextDone = done
	return nil
}

func (s *responseDecoderState) closePart(
	ref responseItemReference,
	key responsePartKey,
	text string,
	emit streaming.EmitFunc,
) error {
	item, index, err := s.partItem(ref, key)
	if err != nil {
		return err
	}
	part := item.Parts[key]
	if part == nil || part.Closed {
		return errors.New("responses duplicate or missing content part stop")
	}
	if err := s.updatePart(index, key, part, text, true, emit); err != nil {
		return err
	}
	part.TextDone, part.Closed = true, true
	return nil
}

func (s *responseDecoderState) updatePart(
	index int,
	key responsePartKey,
	part *responsePartState,
	text string,
	snapshot bool,
	emit streaming.EmitFunc,
) error {
	kind := provider.StreamThinkingDelta
	switch key.Kind {
	case partTypeOutputText:
		kind = provider.StreamTextDelta
	case partTypeRefusal:
		kind = provider.StreamTextDelta
		s.Refused = true
	case partTypeSummaryText, partTypeReasoningText:
	default:
		return fmt.Errorf("responses unsupported content part %q", key.Kind)
	}
	if snapshot {
		if !strings.HasPrefix(text, part.Text) || (part.TextDone && text != part.Text) {
			return errors.New("responses inconsistent content snapshot")
		}
		text = text[len(part.Text):]
	}
	if text != "" {
		if err := emit(provider.StreamEvent{
			Kind:        kind,
			Text:        text,
			OutputIndex: &index,
		}); err != nil {
			return err
		}
		part.Text += text
	}
	return nil
}

func (s *responseDecoderState) arguments(ref responseItemReference, text string, done bool) error {
	item, _, err := s.eventItem(ref)
	if err != nil {
		return err
	}
	if _, ok := item.Item.(*responseFunctionCallOutput); !ok || item.ArgumentsDone {
		return errors.New("responses invalid function argument event")
	}
	if done {
		if !strings.HasPrefix(text, item.Arguments) {
			return errors.New("responses inconsistent arguments snapshot")
		}
		item.Arguments, item.ArgumentsDone = text, true
	} else {
		item.Arguments += text
	}
	return nil
}

func (s *responseDecoderState) finishItem(index int, output responseOutput, emit streaming.EmitFunc) error {
	state := s.Items[index]
	beforeID, beforeType := state.Item.outputIdentity()
	id, itemType := output.Value.outputIdentity()
	if itemType != beforeType || (beforeID != "" && id != "" && id != beforeID) {
		return errors.New("responses conflicting item snapshot identity")
	}
	if id != "" {
		if previous, exists := s.IDs[id]; exists && previous != index {
			return errors.New("responses duplicate item ID")
		}
		s.IDs[id] = index
	}
	parts := map[responsePartKey]string{}
	var orderedKeys []responsePartKey
	switch item := output.Value.(type) {
	case *responseMessageOutput:
		if item.Role != state.Item.(*responseMessageOutput).Role {
			return errors.New("responses conflicting message role")
		}
		if item.Status == statusInProgress {
			return errors.New("responses done item still in progress")
		}
		for partIndex, part := range item.Content {
			kind, text := part.Value.partText()
			key := responsePartKey{kind, partIndex}
			parts[key] = text
			orderedKeys = append(orderedKeys, key)
		}
	case *responseReasoningOutput:
		if stringValue(item.Status) == statusInProgress {
			return errors.New("responses done reasoning still in progress")
		}
		for partIndex, part := range item.Summary {
			key := responsePartKey{part.Type, partIndex}
			parts[key] = part.Text
			orderedKeys = append(orderedKeys, key)
		}
		for partIndex, part := range item.Content {
			key := responsePartKey{part.Type, partIndex}
			parts[key] = part.Text
			orderedKeys = append(orderedKeys, key)
		}
	case *responseFunctionCallOutput:
		before := state.Item.(*responseFunctionCallOutput)
		if item.CallID != before.CallID || item.Name != before.Name || stringValue(item.Status) == statusInProgress {
			return errors.New("responses conflicting function identity or status")
		}
		if !strings.HasPrefix(item.Arguments, state.Arguments) ||
			(state.ArgumentsDone && item.Arguments != state.Arguments) {
			return errors.New("responses conflicting final arguments")
		}
		state.Arguments, state.ArgumentsDone = item.Arguments, true
	case *responseToolSearchCallOutput:
		before := state.Item.(*responseToolSearchCallOutput)
		if item.CallID != before.CallID || item.Execution != before.Execution ||
			stringValue(item.Status) == statusInProgress {
			return errors.New("responses conflicting tool search identity or status")
		}
		if item.compactArgs == "" {
			return errors.New("responses tool search arguments must be a JSON object")
		}
	}
	for key, part := range state.Parts {
		text, exists := parts[key]
		if !exists || !strings.HasPrefix(text, part.Text) || (part.TextDone && text != part.Text) {
			return errors.New("responses final item conflicts with streamed part")
		}
	}
	// 快照可以补齐尚未输出的后缀，但不重复发送已到达的增量。
	for _, key := range orderedKeys {
		text := parts[key]
		part := state.Parts[key]
		if part == nil {
			part = &responsePartState{}
			state.Parts[key] = part
		}
		if err := s.updatePart(index, key, part, text, true, emit); err != nil {
			return err
		}
		part.TextDone, part.Closed = true, true
	}
	state.Item, state.Completed, state.Raw = output.Value, true, output.Raw
	return nil
}

// validateFinalItem 只比较已消费内容；推理续传保留 output_item.done 的原始载荷。
func validateFinalItem(current, final responseOutputValue) error {
	currentID, currentType := current.outputIdentity()
	finalID, finalType := final.outputIdentity()
	if currentType != finalType || (currentID != "" && finalID != "" && currentID != finalID) {
		return errors.New("responses terminal snapshot conflicts with item identity")
	}
	switch item := current.(type) {
	case *responseMessageOutput:
		snapshot := final.(*responseMessageOutput)
		if len(item.Content) != len(snapshot.Content) {
			return errors.New("responses terminal snapshot conflicts with message content")
		}
		for index, part := range item.Content {
			kind, text := part.Value.partText()
			finalKind, finalText := snapshot.Content[index].Value.partText()
			if kind != finalKind || text != finalText {
				return errors.New("responses terminal snapshot conflicts with message content")
			}
		}
	case *responseFunctionCallOutput:
		snapshot := final.(*responseFunctionCallOutput)
		if item.CallID != snapshot.CallID || item.Name != snapshot.Name || item.Arguments != snapshot.Arguments {
			return errors.New("responses terminal snapshot conflicts with function call")
		}
	case *responseToolSearchCallOutput:
		snapshot := final.(*responseToolSearchCallOutput)
		if item.compactArgs == "" || snapshot.compactArgs == "" {
			return errors.New("responses tool search arguments must be a JSON object")
		}
		if item.CallID != snapshot.CallID || item.Execution != snapshot.Execution || item.compactArgs != snapshot.compactArgs {
			return errors.New("responses terminal snapshot conflicts with tool search call")
		}
	}
	return nil
}

func (s *responseDecoderState) terminal(
	response *responseSnapshot,
	status string,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	if err := s.checkIdentity(response); err != nil {
		return "", err
	}
	if response.Status == nil || *response.Status != status {
		return "", errors.New("responses inconsistent terminal status")
	}
	for index := range s.Items {
		if index >= len(response.Output) {
			return "", errors.New("responses terminal snapshot is missing an output item")
		}
	}
	for index, output := range response.Output {
		item := s.Items[index]
		if item == nil {
			var err error
			item, err = s.addItem(index, output)
			if err != nil {
				return "", err
			}
		}
		if item.Completed {
			if err := validateFinalItem(item.Item, output.Value); err != nil {
				return "", err
			}
		} else if err := s.finishItem(index, output, emit); err != nil {
			return "", err
		}
	}
	if err := s.emitResponseUsage(response.Usage, emit); err != nil {
		return "", err
	}
	if status == statusFailed {
		if response.Error != nil {
			return "", classifyResponsesError(response.Error.Code, response.Error.Message)
		}
		return "", httpclient.ProviderError(nil, false, errors.New("responses failed"))
	}
	if status == statusIncomplete {
		detail := ""
		if response.IncompleteDetails != nil {
			detail = stringValue(response.IncompleteDetails.Reason)
		}
		reason := mapStopReason(status, detail, false, s.Refused)
		if reason == provider.StopUnknown {
			return "", fmt.Errorf("responses unknown incomplete reason %q", detail)
		}
		return reason, nil
	}
	if response.Error != nil || response.IncompleteDetails != nil {
		return "", errors.New("responses completed with error or incomplete details")
	}
	return s.complete(response, emit)
}

func (s *responseDecoderState) complete(
	response *responseSnapshot,
	emit streaming.EmitFunc,
) (provider.StopReason, error) {
	seenCalls, toolCount := map[string]bool{}, 0
	for index := range response.Output {
		for _, part := range s.Items[index].Parts {
			if part.Incomplete {
				return "", errors.New("responses completed with incomplete summary part")
			}
		}
		switch item := s.Items[index].Item.(type) {
		case *responseMessageOutput:
			if item.Status != statusCompleted {
				return "", errors.New("responses completed with incomplete message")
			}
		case *responseFunctionCallOutput:
			if item.Status != nil && *item.Status != statusCompleted {
				return "", errors.New("responses completed with incomplete function")
			}
			if seenCalls[item.CallID] {
				return "", errors.New("responses duplicate call_id")
			}
			seenCalls[item.CallID] = true
			toolCount++
		case *responseToolSearchCallOutput:
			if item.Status != nil && *item.Status != statusCompleted {
				return "", errors.New("responses completed with incomplete tool search")
			}
			if seenCalls[item.CallID] {
				return "", errors.New("responses duplicate call_id")
			}
			if item.compactArgs == "" {
				return "", errors.New("responses tool search arguments must be a JSON object")
			}
			seenCalls[item.CallID] = true
			toolCount++
		case *responseReasoningOutput:
			if item.Status != nil && *item.Status != statusCompleted {
				return "", errors.New("responses completed with incomplete reasoning")
			}
			if stringValue(item.EncryptedContent) != "" && len(s.Items[index].Raw) > core.MaxReasoningStateBytes {
				return "", errors.New("responses reasoning state payload exceeds size limit")
			}
		}
	}
	if s.Refused {
		return provider.StopRefused, nil
	}
	// 全部校验通过后按 output 顺序发送推理状态与完整工具调用。
	for index := range response.Output {
		switch item := s.Items[index].Item.(type) {
		case *responseReasoningOutput:
			if stringValue(item.EncryptedContent) == "" {
				continue
			}
			if err := emit(provider.StreamEvent{
				Kind: provider.StreamReasoningState,
				ReasoningState: &core.ReasoningState{
					ProviderID: s.target.ProviderID,
					Protocol:   core.ProviderProtocolOpenAIResponses,
					ModelID:    s.target.ModelID,
					Payload:    s.Items[index].Raw,
				},
				OutputIndex: &index,
			}); err != nil {
				return "", err
			}
		case *responseFunctionCallOutput:
			if err := emit(provider.StreamEvent{
				Kind: provider.StreamToolCall,
				ToolCall: provider.ToolCall{
					ID:        item.CallID,
					Name:      item.Name,
					Arguments: item.Arguments,
				},
				OutputIndex: &index,
			}); err != nil {
				return "", err
			}
		case *responseToolSearchCallOutput:
			if err := emit(provider.StreamEvent{
				Kind: provider.StreamToolCall,
				ToolCall: provider.ToolCall{
					ID:        item.CallID,
					Name:      tools.ToolNameLoadTools,
					Arguments: item.compactArgs,
				},
				OutputIndex: &index,
			}); err != nil {
				return "", err
			}
		}
	}
	return mapStopReason(statusCompleted, "", toolCount > 0, false), nil
}

func (s *responseDecoderState) emitResponseUsage(raw *json.RawMessage, emit streaming.EmitFunc) error {
	usage := decodeResponseUsage(raw, s.warnf)
	if !usage.Reported() {
		return nil
	}
	return emit(provider.StreamEvent{Kind: provider.StreamUsage, Usage: usage})
}

func decodeResponseUsage(raw *json.RawMessage, warnf func(string, ...any)) core.Usage {
	var reported responseUsage
	if !streaming.DecodeUsage(raw, &reported, string(core.ProviderProtocolOpenAIResponses), warnf) {
		return core.Usage{}
	}
	usage := core.Usage{
		InputTokens:  reported.InputTokens,
		OutputTokens: reported.OutputTokens,
	}
	if reported.InputTokensDetails != nil {
		usage.CacheReadInputTokens = reported.InputTokensDetails.CachedTokens
	}
	return usage
}

// mapStopReason 只将官方终态与明确截断原因映射为统一结束语义。
func mapStopReason(status, incompleteReason string, hasToolCalls, refused bool) provider.StopReason {
	switch status {
	case statusCompleted:
		if refused {
			return provider.StopRefused
		}
		if hasToolCalls {
			return provider.StopToolCalls
		}
		return provider.StopCompleted
	case statusIncomplete:
		switch incompleteReason {
		case incompleteReasonMaxOutputTokens:
			return provider.StopTruncated
		case incompleteReasonContentFilter:
			return provider.StopFiltered
		}
	}
	return provider.StopUnknown
}
