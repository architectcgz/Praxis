package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"praxis/core"
)

// 以下 5 种条目结构直接嵌入 core 领域载荷，使 JSONL 磁盘格式零平行 DTO 且严格对齐契约。
type messageEntry struct {
	Kind core.HistoryKind `json:"kind"`
	At   time.Time        `json:"at"`
	core.Message
}

type summaryEntry struct {
	Kind core.HistoryKind `json:"kind"`
	At   time.Time        `json:"at"`
	core.Summary
}

type modelRequestErrorEntry struct {
	Kind core.HistoryKind `json:"kind"`
	At   time.Time        `json:"at"`
	core.ModelRequestError
}

type modelRequestInterruptedEntry struct {
	Kind core.HistoryKind `json:"kind"`
	At   time.Time        `json:"at"`
	core.ModelRequestInterrupted
}

type runSummaryEntry struct {
	Kind core.HistoryKind `json:"kind"`
	At   time.Time        `json:"at"`
	core.RunSummary
}

// encodeHeader 将 Agent 静态身份文件头编码为单行 JSON（含末尾 '\n'）。
func encodeHeader(header core.HistoryHeader) ([]byte, error) {
	return encodeJSONLine(header)
}

// decodeHeader 读取首行 agent_meta 的版本并核验角色与文件位置一致；不兼容版本返回 storage.incompatible_version。
func decodeHeader(path string, line []byte, expectedRole core.AgentRole) (core.HistoryHeader, error) {
	kind, version, err := readHeaderMeta(line)
	if err != nil {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			fmt.Errorf("read history header meta: %w", err),
		)
	}
	if kind != core.HistoryHeaderKind {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("first line kind must be agent_meta"),
		)
	}
	if version == nil {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("history header version is required"),
		)
	}

	switch *version {
	case core.HistoryVersion:
		return decodeHeaderV1(path, line, expectedRole)
	default:
		if !json.Valid(line) {
			return core.HistoryHeader{}, corruptedHistoryError(
				path,
				errors.New("history header is not valid single-value JSON"),
			)
		}
		return core.HistoryHeader{}, core.NewError(
			core.ErrStorageIncompatibleVersion,
			map[string]any{
				core.ErrParamPath:    path,
				core.ErrParamVersion: *version,
			},
			fmt.Errorf("unsupported history header version %d", *version),
		)
	}
}

func decodeHeaderV1(path string, line []byte, expectedRole core.AgentRole) (core.HistoryHeader, error) {
	var header core.HistoryHeader
	if err := decodeJSON(line, &header); err != nil {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			fmt.Errorf("decode history header: %w", err),
		)
	}
	if err := header.Validate(); err != nil {
		return core.HistoryHeader{}, corruptedHistoryError(path, err)
	}
	if header.Role != expectedRole {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			fmt.Errorf("history header role %q does not match expected %q", header.Role, expectedRole),
		)
	}
	if header.Role == core.AgentRolePrimary && header.ParentAgentID != "" {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("primary history header must not set parentAgentId"),
		)
	}
	header.At = header.At.UTC()
	return header, nil
}

// encodeEntry 将 5 类业务历史条目之一编码为单行 JSON（含末尾 '\n'）。
func encodeEntry(entry core.HistoryEntry) ([]byte, error) {
	switch entry.Kind {
	case core.HistoryKindMessage:
		return encodeJSONLine(messageEntry{
			Kind:    core.HistoryKindMessage,
			At:      entry.At,
			Message: *entry.Message,
		})

	case core.HistoryKindSummary:
		return encodeJSONLine(summaryEntry{
			Kind:    core.HistoryKindSummary,
			At:      entry.At,
			Summary: *entry.Summary,
		})

	case core.HistoryKindError:
		return encodeJSONLine(modelRequestErrorEntry{
			Kind:              core.HistoryKindError,
			At:                entry.At,
			ModelRequestError: *entry.ModelRequestError,
		})

	case core.HistoryKindInterrupted:
		return encodeJSONLine(modelRequestInterruptedEntry{
			Kind:                    core.HistoryKindInterrupted,
			At:                      entry.At,
			ModelRequestInterrupted: *entry.ModelRequestInterrupted,
		})

	case core.HistoryKindRunSummary:
		return encodeJSONLine(runSummaryEntry{
			Kind:       core.HistoryKindRunSummary,
			At:         entry.At,
			RunSummary: *entry.RunSummary,
		})

	default:
		return nil, core.NewError(
			core.ErrInvalidValue,
			map[string]any{
				core.ErrParamField:  "entry.kind",
				core.ErrParamReason: "invalid",
			},
			fmt.Errorf("unknown history entry kind %q", entry.Kind),
		)
	}
}

// decodeEntry 对单行扁平 JSONL 业务记录执行 B3 严格解码与结构不变量校验。
// 任意损坏均返回 storage.corrupted 并保留原文件不动。
func decodeEntry(path string, offset int64, line []byte) (core.HistoryEntry, error) {
	kind, err := readEntryKind(line)
	if err != nil {
		return core.HistoryEntry{}, corruptedHistoryError(
			path,
			fmt.Errorf("read history entry kind at offset %d: %w", offset, err),
		)
	}

	switch kind {
	case core.HistoryKindMessage:
		var decoded messageEntry
		if err := decodeJSON(line, &decoded); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("decode message entry at offset %d: %w", offset, err),
			)
		}
		msg := decoded.Message
		if err := validateDecodedMessage(decoded.At, &msg); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("invalid message entry at offset %d: %w", offset, err),
			)
		}
		return core.HistoryEntry{
			Offset:  offset,
			Kind:    kind,
			At:      decoded.At.UTC(),
			Message: &msg,
		}, nil

	case core.HistoryKindSummary:
		var decoded summaryEntry
		if err := decodeJSON(line, &decoded); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("decode summary entry at offset %d: %w", offset, err),
			)
		}
		sum := decoded.Summary
		if err := validateDecodedSummary(decoded.At, &sum); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("invalid summary entry at offset %d: %w", offset, err),
			)
		}
		return core.HistoryEntry{
			Offset:  offset,
			Kind:    kind,
			At:      decoded.At.UTC(),
			Summary: &sum,
		}, nil

	case core.HistoryKindError:
		var decoded modelRequestErrorEntry
		if err := decodeJSON(line, &decoded); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("decode error entry at offset %d: %w", offset, err),
			)
		}
		modelErr := decoded.ModelRequestError
		if err := validateDecodedModelRequestError(decoded.At, &modelErr); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("invalid error entry at offset %d: %w", offset, err),
			)
		}
		return core.HistoryEntry{
			Offset:            offset,
			Kind:              kind,
			At:                decoded.At.UTC(),
			ModelRequestError: &modelErr,
		}, nil

	case core.HistoryKindInterrupted:
		var decoded modelRequestInterruptedEntry
		if err := decodeJSON(line, &decoded); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("decode interrupted entry at offset %d: %w", offset, err),
			)
		}
		interrupted := decoded.ModelRequestInterrupted
		if err := validateDecodedModelRequestInterrupted(decoded.At, &interrupted); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("invalid interrupted entry at offset %d: %w", offset, err),
			)
		}
		return core.HistoryEntry{
			Offset:                  offset,
			Kind:                    kind,
			At:                      decoded.At.UTC(),
			ModelRequestInterrupted: &interrupted,
		}, nil

	case core.HistoryKindRunSummary:
		var decoded runSummaryEntry
		if err := decodeJSON(line, &decoded); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("decode run_summary entry at offset %d: %w", offset, err),
			)
		}
		runSummary := decoded.RunSummary
		if err := validateDecodedRunSummary(decoded.At, &runSummary); err != nil {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("invalid run_summary entry at offset %d: %w", offset, err),
			)
		}
		return core.HistoryEntry{
			Offset:     offset,
			Kind:       kind,
			At:         decoded.At.UTC(),
			RunSummary: &runSummary,
		}, nil

	default:
		return core.HistoryEntry{}, corruptedHistoryError(
			path,
			fmt.Errorf("unexpected history entry kind %q at offset %d", kind, offset),
		)
	}
}

func validateDecodedMessage(at time.Time, msg *core.Message) error {
	if at.IsZero() {
		return errors.New("history entry timestamp is required")
	}
	if !msg.Role.Valid() {
		return fmt.Errorf("invalid message role %q", msg.Role)
	}
	if len(msg.Content) == 0 {
		return errors.New("message content must contain at least one block")
	}
	if msg.Origin != core.MessageOriginUser && msg.Origin != core.MessageOriginDirective {
		return fmt.Errorf("invalid message origin %q", msg.Origin)
	}
	if msg.Origin == core.MessageOriginDirective && msg.Role != core.MessageRoleUser {
		return errors.New("directive origin is only valid for user messages")
	}
	if msg.Role == core.MessageRoleAssistant {
		if err := validateModelChoice(msg.Model); err != nil {
			return err
		}
		if err := validateTiming(msg.Timing); err != nil {
			return err
		}
		if err := validateUsage(msg.Usage); err != nil {
			return err
		}
	} else if msg.Model != nil || msg.StopReason != "" || msg.Timing != nil || msg.Usage != nil {
		return fmt.Errorf("%s message must not carry assistant metadata", msg.Role)
	}
	for i := range msg.Content {
		block := &msg.Content[i]
		if err := block.Validate(); err != nil {
			return err
		}
		if block.Kind == core.ContentBlockToolResult {
			if err := validateTiming(block.Timing); err != nil {
				return err
			}
		}
		switch msg.Role {
		case core.MessageRoleUser:
			if block.Kind != core.ContentBlockText {
				return fmt.Errorf("user message cannot contain %q block", block.Kind)
			}
		case core.MessageRoleAssistant:
			if block.Kind == core.ContentBlockToolResult {
				return errors.New("assistant message cannot contain tool_result block")
			}
		case core.MessageRoleTool:
			if block.Kind != core.ContentBlockToolResult {
				return errors.New("tool message may only contain tool_result blocks")
			}
		}
	}
	return nil
}

func validateDecodedSummary(at time.Time, sum *core.Summary) error {
	if at.IsZero() {
		return errors.New("history entry timestamp is required")
	}
	if err := sum.Validate(); err != nil {
		return err
	}
	for _, off := range sum.RetainedOffsets {
		if off < 0 {
			return fmt.Errorf("negative retained offset %d", off)
		}
	}
	if err := validateModelChoice(sum.Model); err != nil {
		return err
	}
	if err := validateTiming(sum.Timing); err != nil {
		return err
	}
	if err := validateUsage(sum.Usage); err != nil {
		return err
	}
	if sum.Total != nil {
		if err := validateUsageTotals(sum.Total.Usage); err != nil {
			return err
		}
	}
	return nil
}

func validateDecodedModelRequestError(at time.Time, modelErr *core.ModelRequestError) error {
	if at.IsZero() {
		return errors.New("history entry timestamp is required")
	}
	if err := modelErr.Validate(); err != nil {
		return err
	}
	if !validModelRequestStage(modelErr.Stage) {
		return fmt.Errorf("invalid model request stage %q", modelErr.Stage)
	}
	if err := validateTiming(modelErr.Timing); err != nil {
		return err
	}
	return nil
}

func validateDecodedModelRequestInterrupted(
	at time.Time,
	interrupted *core.ModelRequestInterrupted,
) error {
	if at.IsZero() {
		return errors.New("history entry timestamp is required")
	}
	if err := interrupted.Validate(); err != nil {
		return err
	}
	if !validModelRequestStage(interrupted.Stage) {
		return fmt.Errorf("invalid model request stage %q", interrupted.Stage)
	}
	if err := validateTiming(interrupted.Timing); err != nil {
		return err
	}
	return nil
}

func validateDecodedRunSummary(at time.Time, runSummary *core.RunSummary) error {
	if at.IsZero() {
		return errors.New("history entry timestamp is required")
	}
	if err := runSummary.Validate(); err != nil {
		return err
	}
	if runSummary.DurationMS < 0 {
		return fmt.Errorf("negative run_summary durationMs %d", runSummary.DurationMS)
	}
	if err := validateUsageTotals(runSummary.Run.Usage); err != nil {
		return err
	}
	if err := validateUsageTotals(runSummary.Total.Usage); err != nil {
		return err
	}
	return nil
}

func validateModelChoice(choice *core.ModelChoice) error {
	if choice == nil {
		return nil
	}
	if choice.ProviderID == "" || choice.ModelID == "" {
		return errors.New("model choice requires providerId and modelId")
	}
	return nil
}

func validateTiming(timing *core.Timing) error {
	if timing == nil {
		return nil
	}
	if timing.StartedAt.IsZero() {
		return errors.New("timing startedAt is required")
	}
	if timing.DurationMS < 0 || timing.FirstResponseMS < 0 {
		return errors.New("timing durations must not be negative")
	}
	timing.StartedAt = timing.StartedAt.UTC()
	if !timing.FinishedAt.IsZero() {
		timing.FinishedAt = timing.FinishedAt.UTC()
	}
	return nil
}

func validateUsage(usage *core.Usage) error {
	if usage == nil {
		return nil
	}
	if (usage.InputTokens != nil && *usage.InputTokens < 0) ||
		(usage.OutputTokens != nil && *usage.OutputTokens < 0) ||
		(usage.CacheReadInputTokens != nil && *usage.CacheReadInputTokens < 0) ||
		(usage.CacheCreationInputTokens != nil && *usage.CacheCreationInputTokens < 0) {
		return errors.New("usage token counts must not be negative")
	}
	return nil
}

func validateUsageTotals(totals core.UsageTotals) error {
	if totals.InputTokens < 0 ||
		totals.OutputTokens < 0 ||
		totals.CacheReadInputTokens < 0 ||
		totals.CacheCreationInputTokens < 0 {
		return errors.New("usage totals must not be negative")
	}
	return nil
}

func validModelRequestStage(stage core.ModelRequestStage) bool {
	switch stage {
	case core.ModelStageIteration, core.ModelStageSummary, core.ModelStageRiskReview:
		return true
	default:
		return false
	}
}

func encodeJSONLine(value any) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(value); err != nil {
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("encode history line: %w", err),
		)
	}
	return buf.Bytes(), nil
}

// decodeJSON 严格解码单行 JSON：拒绝未知字段并拒绝尾随非空白数据。
func decodeJSON(data []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return errors.New("unexpected trailing JSON data")
	}
	return nil
}

// readHeaderMeta 流式读取首行顶层 kind 与 version 后立即停止，避免完整解析整行。
func readHeaderMeta(data []byte) (string, *int, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := expectJSONObjectStart(decoder); err != nil {
		return "", nil, err
	}

	var kind *string
	var version *int
	for decoder.More() {
		key, err := readJSONKey(decoder)
		if err != nil {
			return "", nil, err
		}
		switch key {
		case "kind":
			var value *string
			if err := decoder.Decode(&value); err != nil {
				return "", nil, err
			}
			kind = value
		case "version":
			var value *int
			if err := decoder.Decode(&value); err != nil {
				return "", nil, err
			}
			version = value
		default:
			if err := skipJSONValue(decoder); err != nil {
				return "", nil, err
			}
		}
		if kind != nil && version != nil {
			return *kind, version, nil
		}
	}
	if kind == nil {
		return "", version, nil
	}
	return *kind, version, nil
}

// readEntryKind 流式定位单行 JSON 对象的顶层 kind 字段后立即返回，避免两遍解析整行正文。
func readEntryKind(data []byte) (core.HistoryKind, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := expectJSONObjectStart(decoder); err != nil {
		return "", err
	}
	for decoder.More() {
		key, err := readJSONKey(decoder)
		if err != nil {
			return "", err
		}
		if key == "kind" {
			var value *string
			if err := decoder.Decode(&value); err != nil {
				return "", err
			}
			if value == nil {
				return "", errors.New("history entry kind must be a string")
			}
			return core.HistoryKind(*value), nil
		}
		if err := skipJSONValue(decoder); err != nil {
			return "", err
		}
	}
	return "", errors.New("history entry kind is required")
}

func expectJSONObjectStart(decoder *json.Decoder) error {
	tok, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		return errors.New("history line must be a JSON object")
	}
	return nil
}

func readJSONKey(decoder *json.Decoder) (string, error) {
	tok, err := decoder.Token()
	if err != nil {
		return "", err
	}
	key, ok := tok.(string)
	if !ok {
		return "", errors.New("expected JSON object key")
	}
	return key, nil
}

func skipJSONValue(decoder *json.Decoder) error {
	tok, err := decoder.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok || (delim != '{' && delim != '[') {
		return nil
	}
	depth := 1
	for depth > 0 {
		tok, err := decoder.Token()
		if err != nil {
			return err
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				depth++
			case '}', ']':
				depth--
			}
		}
	}
	return nil
}

func corruptedHistoryError(path string, cause error) *core.Error {
	return core.NewError(
		core.ErrStorageCorrupted,
		map[string]any{core.ErrParamPath: path},
		cause,
	)
}
