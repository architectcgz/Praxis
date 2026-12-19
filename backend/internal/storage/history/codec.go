package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	maxFailureParamStringLen       = 128
	maxSafeJSONInt           int64 = (1 << 53) - 1
)

var (
	prefixKindMessage     = []byte(`{"kind":"message",`)
	prefixKindError       = []byte(`{"kind":"error",`)
	prefixKindInterrupted = []byte(`{"kind":"interrupted",`)
	prefixKindRunSummary  = []byte(`{"kind":"run_summary",`)
	prefixKindSummary     = []byte(`{"kind":"summary",`)
)

// 以下持久化线缆结构严格对齐 contract-history-jsonl：
// 1. Timing 仅保留 durationMs 与可选 firstResponseMs（不落盘冗余 startedAt/finishedAt）；
// 2. UsageTotals 零值与全量上报计数按紧凑规则省略，解码时 100% 无损还原；
// 3. run_summary 与独立 summary 仅落盘本次增量，不重复存储全历史累计前缀和。
type persistedTiming struct {
	DurationMS      *int64 `json:"durationMs"`
	FirstResponseMS int64  `json:"firstResponseMs,omitempty"`
}

type persistedUsageTotals struct {
	InputTokens              *int64  `json:"inputTokens,omitempty"`
	OutputTokens             *int64  `json:"outputTokens,omitempty"`
	CacheReadInputTokens     *int64  `json:"cacheReadInputTokens,omitempty"`
	CacheCreationInputTokens *int64  `json:"cacheCreationInputTokens,omitempty"`
	ReportedRequests         uint64  `json:"reportedRequests,omitempty"`
	InputReports             *uint64 `json:"inputReports,omitempty"`
	OutputReports            *uint64 `json:"outputReports,omitempty"`
	CacheReadReports         *uint64 `json:"cacheReadReports,omitempty"`
	CacheCreationReports     *uint64 `json:"cacheCreationReports,omitempty"`
}

type persistedRunStats struct {
	Turns         uint64                `json:"turns,omitempty"`
	ModelRequests uint64                `json:"modelRequests,omitempty"`
	ToolCalls     uint64                `json:"toolCalls,omitempty"`
	Usage         *persistedUsageTotals `json:"usage,omitempty"`
}

type persistedCompactionStats struct {
	ModelRequests uint64                `json:"modelRequests"`
	Usage         *persistedUsageTotals `json:"usage,omitempty"`
}

type persistedContentBlock struct {
	Kind        core.ContentBlockKind `json:"kind"`
	Text        string                `json:"text,omitempty"`
	State       *core.ReasoningState  `json:"state,omitempty"`
	CallID      string                `json:"callId,omitempty"`
	Name        string                `json:"name,omitempty"`
	Input       string                `json:"input,omitempty"`
	Error       *core.Failure         `json:"error,omitempty"`
	Timing      *persistedTiming      `json:"timing,omitempty"`
	LoadedTools []string              `json:"loadedTools,omitempty"`
}

// MarshalJSON 按内容块 Kind 输出严格对齐 contract-history-jsonl 的扁平 JSON 形状。
func (b persistedContentBlock) MarshalJSON() ([]byte, error) {
	switch b.Kind {
	case core.ContentBlockText, core.ContentBlockThinking:
		return json.Marshal(struct {
			Kind core.ContentBlockKind `json:"kind"`
			Text string                `json:"text"`
		}{
			Kind: b.Kind,
			Text: b.Text,
		})
	case core.ContentBlockReasoningState:
		return json.Marshal(struct {
			Kind  core.ContentBlockKind `json:"kind"`
			State *core.ReasoningState  `json:"state"`
		}{
			Kind:  b.Kind,
			State: b.State,
		})
	case core.ContentBlockToolCall:
		return json.Marshal(struct {
			Kind   core.ContentBlockKind `json:"kind"`
			CallID string                `json:"callId"`
			Name   string                `json:"name"`
			Input  string                `json:"input"`
		}{
			Kind:   b.Kind,
			CallID: b.CallID,
			Name:   b.Name,
			Input:  b.Input,
		})
	case core.ContentBlockToolResult:
		return json.Marshal(struct {
			Kind        core.ContentBlockKind `json:"kind"`
			CallID      string                `json:"callId"`
			Name        string                `json:"name"`
			Text        string                `json:"text"`
			Error       *core.Failure         `json:"error,omitempty"`
			Timing      *persistedTiming      `json:"timing,omitempty"`
			LoadedTools []string              `json:"loadedTools,omitempty"`
		}{
			Kind:        b.Kind,
			CallID:      b.CallID,
			Name:        b.Name,
			Text:        b.Text,
			Error:       b.Error,
			Timing:      b.Timing,
			LoadedTools: b.LoadedTools,
		})
	default:
		return nil, core.NewError(
			core.ErrInvalidValue,
			map[string]any{
				core.ErrParamField:  "contentBlock.kind",
				core.ErrParamReason: "invalid",
			},
			fmt.Errorf("unknown content block kind %q", b.Kind),
		)
	}
}

type messageEntry struct {
	Kind       core.HistoryKind        `json:"kind"`
	At         time.Time               `json:"at"`
	Role       core.MessageRole        `json:"role"`
	Origin     core.MessageOrigin      `json:"origin,omitempty"`
	Content    []persistedContentBlock `json:"content"`
	Model      *core.ModelChoice       `json:"model,omitempty"`
	StopReason core.StopReason         `json:"stopReason,omitempty"`
	Timing     *persistedTiming        `json:"timing,omitempty"`
	Usage      *core.Usage             `json:"usage,omitempty"`
}

type summaryEntry struct {
	Kind            core.HistoryKind          `json:"kind"`
	At              time.Time                 `json:"at"`
	Text            string                    `json:"text"`
	RetainedOffsets []int64                   `json:"retainedOffsets,omitempty"`
	LoadedTools     []string                  `json:"loadedTools,omitempty"`
	Model           *core.ModelChoice         `json:"model,omitempty"`
	Timing          *persistedTiming          `json:"timing,omitempty"`
	Usage           *core.Usage               `json:"usage,omitempty"`
	Compaction      *persistedCompactionStats `json:"compaction,omitempty"`
}

type modelRequestErrorEntry struct {
	Kind    core.HistoryKind        `json:"kind"`
	At      time.Time               `json:"at"`
	Stage   core.ModelRequestStage  `json:"stage"`
	Error   core.Failure            `json:"error"`
	Partial []persistedContentBlock `json:"partial,omitempty"`
	Timing  *persistedTiming        `json:"timing,omitempty"`
}

type modelRequestInterruptedEntry struct {
	Kind    core.HistoryKind        `json:"kind"`
	At      time.Time               `json:"at"`
	Stage   core.ModelRequestStage  `json:"stage"`
	Partial []persistedContentBlock `json:"partial,omitempty"`
	Timing  *persistedTiming        `json:"timing,omitempty"`
}

type runSummaryEntry struct {
	Kind       core.HistoryKind  `json:"kind"`
	At         time.Time         `json:"at"`
	Outcome    core.RunOutcome   `json:"outcome"`
	DurationMS int64             `json:"durationMs"`
	Error      *core.Failure     `json:"error,omitempty"`
	Run        persistedRunStats `json:"run"`
}

// encodeHeader 将 Agent 静态身份文件头编码为单行 JSON（含末尾 '\n'）。
func encodeHeader(header core.HistoryHeader) ([]byte, error) {
	return encodeJSONLine(header)
}

// decodeHeader 读取首行 agent_meta 的版本并核验角色与文件位置一致；不兼容版本返回 storage.incompatible_version。
func decodeHeader(path string, line []byte, expectedRole core.AgentRole) (core.HistoryHeader, error) {
	if !utf8.Valid(line) {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("history header is not valid UTF-8"),
		)
	}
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
		return core.HistoryHeader{}, incompatibleVersionError(path, *version)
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
	if header.Kind != core.HistoryHeaderKind {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("history header kind must be agent_meta"),
		)
	}
	if header.Version != core.HistoryVersion {
		return core.HistoryHeader{}, incompatibleVersionError(path, header.Version)
	}
	if header.At.IsZero() {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("history header timestamp is required"),
		)
	}
	if header.Role != core.AgentRolePrimary && header.Role != core.AgentRoleSubagent {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			fmt.Errorf("history header role %q is invalid", header.Role),
		)
	}
	if header.Role != expectedRole {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			fmt.Errorf("history header role %q does not match expected %q", header.Role, expectedRole),
		)
	}
	if header.Name == "" {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("history header name is required"),
		)
	}
	if header.DefinitionID == "" {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("history header definitionId is required"),
		)
	}
	if header.Role == core.AgentRolePrimary && header.ParentAgentID != "" {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			errors.New("primary history header must not set parentAgentId"),
		)
	}
	if header.ParentAgentID != "" && !platform.ValidResourceID(header.ParentAgentID) {
		return core.HistoryHeader{}, corruptedHistoryError(
			path,
			fmt.Errorf("history header parentAgentId %q is invalid", header.ParentAgentID),
		)
	}
	header.At = header.At.UTC()
	return header, nil
}

// encodeEntry 将 5 类业务历史条目之一编码为单行紧凑 JSON（含末尾 '\n'）。
func encodeEntry(entry core.HistoryEntry) ([]byte, error) {
	switch entry.Kind {
	case core.HistoryKindMessage:
		msg := entry.Message
		content := encodeContentBlocks(msg.Content)
		if content == nil {
			// 允许 assistant 空回复落盘为空数组 []，避免序列化为 null。
			content = []persistedContentBlock{}
		}
		return encodeJSONLine(messageEntry{
			Kind:       core.HistoryKindMessage,
			At:         entry.At,
			Role:       msg.Role,
			Origin:     msg.Origin,
			Content:    content,
			Model:      msg.Model,
			StopReason: msg.StopReason,
			Timing:     encodeTiming(msg.Timing),
			Usage:      msg.Usage,
		})

	case core.HistoryKindSummary:
		sum := entry.Summary
		return encodeJSONLine(summaryEntry{
			Kind:            core.HistoryKindSummary,
			At:              entry.At,
			Text:            sum.Text,
			RetainedOffsets: sum.RetainedOffsets,
			LoadedTools:     sum.LoadedTools,
			Model:           sum.Model,
			Timing:          encodeTiming(sum.Timing),
			Usage:           sum.Usage,
			Compaction:      encodeCompactionStats(sum.Compaction),
		})

	case core.HistoryKindError:
		modelErr := entry.ModelRequestError
		return encodeJSONLine(modelRequestErrorEntry{
			Kind:    core.HistoryKindError,
			At:      entry.At,
			Stage:   modelErr.Stage,
			Error:   modelErr.Error,
			Partial: encodeContentBlocks(modelErr.Partial),
			Timing:  encodeTiming(modelErr.Timing),
		})

	case core.HistoryKindInterrupted:
		interrupted := entry.ModelRequestInterrupted
		return encodeJSONLine(modelRequestInterruptedEntry{
			Kind:    core.HistoryKindInterrupted,
			At:      entry.At,
			Stage:   interrupted.Stage,
			Partial: encodeContentBlocks(interrupted.Partial),
			Timing:  encodeTiming(interrupted.Timing),
		})

	case core.HistoryKindRunSummary:
		rs := entry.RunSummary
		return encodeJSONLine(runSummaryEntry{
			Kind:       core.HistoryKindRunSummary,
			At:         entry.At,
			Outcome:    rs.Outcome,
			DurationMS: rs.DurationMS,
			Error:      rs.Error,
			Run:        encodeRunStats(rs.Run),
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

// isStatEntryLine 快速识别单行是否属于可能影响累计统计的记录类型（run_summary / summary）。
// 对标准编码产出的 message / error / interrupted 走零分配前缀跳过；其余行回退至流式 JSON 顶层 kind 定位，
// 既不被消息正文内的同名文本误导，也能捕获未知 kind 或非 JSON 损坏行。
func isStatEntryLine(path string, offset int64, line []byte) (bool, error) {
	trimmed := bytes.TrimLeft(line, " \t")
	switch {
	case bytes.HasPrefix(trimmed, prefixKindMessage),
		bytes.HasPrefix(trimmed, prefixKindError),
		bytes.HasPrefix(trimmed, prefixKindInterrupted):
		return false, nil
	case bytes.HasPrefix(trimmed, prefixKindRunSummary),
		bytes.HasPrefix(trimmed, prefixKindSummary):
		return true, nil
	}

	if !utf8.Valid(line) {
		return false, corruptedHistoryError(
			path,
			fmt.Errorf("history entry at offset %d is not valid UTF-8", offset),
		)
	}
	kind, err := readEntryKind(line)
	if err != nil {
		return false, corruptedHistoryError(
			path,
			fmt.Errorf("read history entry kind at offset %d: %w", offset, err),
		)
	}
	switch kind {
	case core.HistoryKindRunSummary, core.HistoryKindSummary:
		return true, nil
	case core.HistoryKindMessage, core.HistoryKindError, core.HistoryKindInterrupted:
		return false, nil
	default:
		return false, corruptedHistoryError(
			path,
			fmt.Errorf("unexpected history entry kind %q at offset %d", kind, offset),
		)
	}
}

// decodeEntry 对单行扁平 JSONL 业务记录执行 B3 严格解码与结构不变量校验。
// 任意损坏均返回 storage.corrupted 并保留原文件不动。
func decodeEntry(path string, offset int64, line []byte) (core.HistoryEntry, error) {
	if !utf8.Valid(line) {
		return core.HistoryEntry{}, corruptedHistoryError(
			path,
			fmt.Errorf("history entry at offset %d is not valid UTF-8", offset),
		)
	}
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
		if decoded.Kind != kind {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("mismatched message entry kind %q at offset %d", decoded.Kind, offset),
			)
		}
		msg, err := decodeMessageEntry(&decoded)
		if err != nil {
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
		if decoded.Kind != kind {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("mismatched summary entry kind %q at offset %d", decoded.Kind, offset),
			)
		}
		sum, err := decodeSummaryEntry(&decoded)
		if err != nil {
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
		if decoded.Kind != kind {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("mismatched error entry kind %q at offset %d", decoded.Kind, offset),
			)
		}
		modelErr, err := decodeModelRequestErrorEntry(&decoded)
		if err != nil {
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
		if decoded.Kind != kind {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("mismatched interrupted entry kind %q at offset %d", decoded.Kind, offset),
			)
		}
		interrupted, err := decodeModelRequestInterruptedEntry(&decoded)
		if err != nil {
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
		if decoded.Kind != kind {
			return core.HistoryEntry{}, corruptedHistoryError(
				path,
				fmt.Errorf("mismatched run_summary entry kind %q at offset %d", decoded.Kind, offset),
			)
		}
		runSummary, err := decodeRunSummaryEntry(&decoded)
		if err != nil {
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

func decodeMessageEntry(raw *messageEntry) (core.Message, error) {
	if raw.At.IsZero() {
		return core.Message{}, errors.New("history entry timestamp is required")
	}
	if !raw.Role.Valid() {
		return core.Message{}, fmt.Errorf("invalid message role %q", raw.Role)
	}
	if raw.Content == nil {
		return core.Message{}, errors.New("message content array is required")
	}
	if len(raw.Content) == 0 && raw.Role != core.MessageRoleAssistant {
		return core.Message{}, fmt.Errorf("%s message content must contain at least one block", raw.Role)
	}
	if raw.Origin != core.MessageOriginUser && raw.Origin != core.MessageOriginDirective {
		return core.Message{}, fmt.Errorf("invalid message origin %q", raw.Origin)
	}
	if raw.Origin == core.MessageOriginDirective && raw.Role != core.MessageRoleUser {
		return core.Message{}, errors.New("directive origin is only valid for user messages")
	}
	var timing *core.Timing
	if raw.Role == core.MessageRoleAssistant {
		if err := validateModelChoice(raw.Model); err != nil {
			return core.Message{}, err
		}
		if raw.StopReason != "" && !validStopReason(raw.StopReason) {
			return core.Message{}, fmt.Errorf("invalid assistant stopReason %q", raw.StopReason)
		}
		decodedTiming, err := decodeTiming(raw.Timing)
		if err != nil {
			return core.Message{}, err
		}
		timing = decodedTiming
		if err := validateUsage(raw.Usage); err != nil {
			return core.Message{}, err
		}
	} else if raw.Model != nil || raw.StopReason != "" || raw.Timing != nil || raw.Usage != nil {
		return core.Message{}, fmt.Errorf("%s message must not carry assistant metadata", raw.Role)
	}
	blocks := make([]core.ContentBlock, len(raw.Content))
	for i := range raw.Content {
		block := &raw.Content[i]
		switch raw.Role {
		case core.MessageRoleUser:
			if block.Kind != core.ContentBlockText {
				return core.Message{}, fmt.Errorf("user message cannot contain %q block", block.Kind)
			}
		case core.MessageRoleAssistant:
			if block.Kind == core.ContentBlockToolResult {
				return core.Message{}, errors.New("assistant message cannot contain tool_result block")
			}
		case core.MessageRoleTool:
			if block.Kind != core.ContentBlockToolResult {
				return core.Message{}, errors.New("tool message may only contain tool_result blocks")
			}
		}
		decodedBlock, err := decodeContentBlock(block)
		if err != nil {
			return core.Message{}, err
		}
		blocks[i] = decodedBlock
	}
	return core.Message{
		Role:       raw.Role,
		Origin:     raw.Origin,
		Content:    blocks,
		Model:      raw.Model,
		StopReason: raw.StopReason,
		Timing:     timing,
		Usage:      raw.Usage,
	}, nil
}

func decodeSummaryEntry(raw *summaryEntry) (core.Summary, error) {
	if raw.At.IsZero() {
		return core.Summary{}, errors.New("history entry timestamp is required")
	}
	if raw.Text == "" {
		return core.Summary{}, errors.New("summary text is required")
	}
	for _, off := range raw.RetainedOffsets {
		if off < 0 {
			return core.Summary{}, fmt.Errorf("negative retained offset %d", off)
		}
	}
	for _, toolName := range raw.LoadedTools {
		if toolName == "" {
			return core.Summary{}, errors.New("summary loadedTools must not contain empty tool name")
		}
	}
	if err := validateModelChoice(raw.Model); err != nil {
		return core.Summary{}, err
	}
	timing, err := decodeTiming(raw.Timing)
	if err != nil {
		return core.Summary{}, err
	}
	if err := validateUsage(raw.Usage); err != nil {
		return core.Summary{}, err
	}
	var compaction *core.CompactionStats
	if raw.Compaction != nil {
		if raw.Usage != nil {
			return core.Summary{}, errors.New("standalone summary must not carry both usage and compaction")
		}
		if len(raw.RetainedOffsets) > 0 {
			return core.Summary{}, errors.New("standalone summary must not carry retainedOffsets")
		}
		decodedCompaction, err := decodeCompactionStats(raw.Compaction)
		if err != nil {
			return core.Summary{}, err
		}
		compaction = &decodedCompaction
	}
	return core.Summary{
		Text:            raw.Text,
		RetainedOffsets: raw.RetainedOffsets,
		LoadedTools:     raw.LoadedTools,
		Model:           raw.Model,
		Timing:          timing,
		Usage:           raw.Usage,
		Compaction:      compaction,
	}, nil
}

func decodeModelRequestErrorEntry(raw *modelRequestErrorEntry) (core.ModelRequestError, error) {
	if raw.At.IsZero() {
		return core.ModelRequestError{}, errors.New("history entry timestamp is required")
	}
	if !raw.Stage.Valid() {
		return core.ModelRequestError{}, fmt.Errorf("invalid model request stage %q", raw.Stage)
	}
	if err := validateRunFailure(raw.Error); err != nil {
		return core.ModelRequestError{}, fmt.Errorf("invalid model request error: %w", err)
	}
	partial, err := decodePartialBlocks(raw.Partial)
	if err != nil {
		return core.ModelRequestError{}, err
	}
	timing, err := decodeTiming(raw.Timing)
	if err != nil {
		return core.ModelRequestError{}, err
	}
	return core.ModelRequestError{
		Stage:   raw.Stage,
		Error:   raw.Error,
		Partial: partial,
		Timing:  timing,
	}, nil
}

func decodeModelRequestInterruptedEntry(
	raw *modelRequestInterruptedEntry,
) (core.ModelRequestInterrupted, error) {
	if raw.At.IsZero() {
		return core.ModelRequestInterrupted{}, errors.New("history entry timestamp is required")
	}
	if !raw.Stage.Valid() {
		return core.ModelRequestInterrupted{}, fmt.Errorf("invalid model request stage %q", raw.Stage)
	}
	partial, err := decodePartialBlocks(raw.Partial)
	if err != nil {
		return core.ModelRequestInterrupted{}, err
	}
	timing, err := decodeTiming(raw.Timing)
	if err != nil {
		return core.ModelRequestInterrupted{}, err
	}
	return core.ModelRequestInterrupted{
		Stage:   raw.Stage,
		Partial: partial,
		Timing:  timing,
	}, nil
}

func decodeRunSummaryEntry(raw *runSummaryEntry) (core.RunSummary, error) {
	if raw.At.IsZero() {
		return core.RunSummary{}, errors.New("history entry timestamp is required")
	}
	if !raw.Outcome.Valid() {
		return core.RunSummary{}, fmt.Errorf("invalid run_summary outcome %q", raw.Outcome)
	}
	if raw.DurationMS < 0 {
		return core.RunSummary{}, fmt.Errorf("negative run_summary durationMs %d", raw.DurationMS)
	}
	if raw.Outcome == core.RunOutcomeCompleted && raw.Error != nil {
		return core.RunSummary{}, errors.New("completed run_summary must not carry error")
	}
	if raw.Error != nil {
		if err := validateRunFailure(*raw.Error); err != nil {
			return core.RunSummary{}, fmt.Errorf("invalid run_summary error: %w", err)
		}
	}
	runStats, err := decodeRunStats(raw.Run)
	if err != nil {
		return core.RunSummary{}, err
	}
	return core.RunSummary{
		Outcome:    raw.Outcome,
		DurationMS: raw.DurationMS,
		Error:      raw.Error,
		Run:        runStats,
	}, nil
}

func decodePartialBlocks(blocks []persistedContentBlock) ([]core.ContentBlock, error) {
	if len(blocks) == 0 {
		return nil, nil
	}
	decoded := make([]core.ContentBlock, len(blocks))
	for i := range blocks {
		block := &blocks[i]
		if block.Kind == core.ContentBlockToolResult {
			return nil, errors.New("partial content cannot contain tool_result block")
		}
		item, err := decodeContentBlock(block)
		if err != nil {
			return nil, err
		}
		decoded[i] = item
	}
	return decoded, nil
}

func decodeContentBlock(block *persistedContentBlock) (core.ContentBlock, error) {
	switch block.Kind {
	case core.ContentBlockText, core.ContentBlockThinking:
		if block.State != nil ||
			block.CallID != "" ||
			block.Name != "" ||
			block.Input != "" ||
			block.Error != nil ||
			block.Timing != nil ||
			len(block.LoadedTools) > 0 {
			return core.ContentBlock{}, fmt.Errorf("%s block carries unexpected fields", block.Kind)
		}
		return core.ContentBlock{
			Kind: block.Kind,
			Text: block.Text,
		}, nil

	case core.ContentBlockReasoningState:
		if block.Text != "" ||
			block.CallID != "" ||
			block.Name != "" ||
			block.Input != "" ||
			block.Error != nil ||
			block.Timing != nil ||
			len(block.LoadedTools) > 0 {
			return core.ContentBlock{}, errors.New("reasoning_state block carries unexpected fields")
		}
		if block.State == nil {
			return core.ContentBlock{}, errors.New("reasoning_state block requires state")
		}
		if err := block.State.Validate(); err != nil {
			return core.ContentBlock{}, err
		}
		return core.ContentBlock{
			Kind:  block.Kind,
			State: block.State,
		}, nil

	case core.ContentBlockToolCall:
		if block.Text != "" ||
			block.State != nil ||
			block.Error != nil ||
			block.Timing != nil ||
			len(block.LoadedTools) > 0 {
			return core.ContentBlock{}, errors.New("tool_call block carries unexpected fields")
		}
		if block.CallID == "" {
			return core.ContentBlock{}, errors.New("tool_call block requires callId")
		}
		if block.Name == "" {
			return core.ContentBlock{}, errors.New("tool_call block requires name")
		}
		return core.ContentBlock{
			Kind:   block.Kind,
			CallID: block.CallID,
			Name:   block.Name,
			Input:  block.Input,
		}, nil

	case core.ContentBlockToolResult:
		if block.State != nil || block.Input != "" {
			return core.ContentBlock{}, errors.New("tool_result block carries unexpected fields")
		}
		if block.CallID == "" {
			return core.ContentBlock{}, errors.New("tool_result block requires callId")
		}
		if block.Name == "" {
			return core.ContentBlock{}, errors.New("tool_result block requires name")
		}
		if block.Error != nil {
			if err := validateToolFailure(*block.Error); err != nil {
				return core.ContentBlock{}, fmt.Errorf("invalid tool_result error: %w", err)
			}
			if len(block.LoadedTools) > 0 {
				return core.ContentBlock{}, errors.New("failed tool_result block must not carry loadedTools")
			}
		}
		timing, err := decodeTiming(block.Timing)
		if err != nil {
			return core.ContentBlock{}, err
		}
		for _, toolName := range block.LoadedTools {
			if toolName == "" {
				return core.ContentBlock{}, errors.New("tool_result loadedTools must not contain empty tool name")
			}
		}
		return core.ContentBlock{
			Kind:        block.Kind,
			CallID:      block.CallID,
			Name:        block.Name,
			Text:        block.Text,
			Error:       block.Error,
			Timing:      timing,
			LoadedTools: block.LoadedTools,
		}, nil

	default:
		return core.ContentBlock{}, fmt.Errorf("invalid content block kind %q", block.Kind)
	}
}

// validateRunFailure 严格按错误协议组 C 校验 error.error 与 run_summary.error 的错误码及逐码参数白名单。
func validateRunFailure(failure core.Failure) error {
	switch core.ErrorCode(failure.Code) {
	case core.ErrExecutionTimeout:
		for key, value := range failure.Params {
			switch key {
			case core.ErrParamStage:
				stage, ok := value.(string)
				if !ok || !core.ModelRequestStage(stage).Valid() {
					return fmt.Errorf("invalid %s param %q", failure.Code, key)
				}
			default:
				return fmt.Errorf("unexpected %s param %q", failure.Code, key)
			}
		}
		return nil

	case core.ErrExecutionProviderError:
		for key, value := range failure.Params {
			switch key {
			case core.ErrParamHTTPStatus:
				if !validJSONIntInRange(value, 100, 599) {
					return fmt.Errorf("invalid %s param %q", failure.Code, key)
				}
			case core.ErrParamReason:
				if !validFailureParamString(value) {
					return fmt.Errorf("invalid %s param %q", failure.Code, key)
				}
			default:
				return fmt.Errorf("unexpected %s param %q", failure.Code, key)
			}
		}
		return nil

	case core.ErrExecutionResourceLimit:
		for key, value := range failure.Params {
			switch key {
			case core.ErrParamLimit:
				if !validJSONIntInRange(value, 1, maxSafeJSONInt) {
					return fmt.Errorf("invalid %s param %q", failure.Code, key)
				}
			default:
				return fmt.Errorf("unexpected %s param %q", failure.Code, key)
			}
		}
		return nil

	case core.ErrExecutionStorageError,
		core.ErrExecutionContractError,
		core.ErrExecutionInterrupted,
		core.ErrRequestCanceled,
		core.ErrExecutionCancelled,
		core.ErrExecutionFailed:
		if len(failure.Params) > 0 {
			return fmt.Errorf("%s must not carry params", failure.Code)
		}
		return nil

	default:
		return fmt.Errorf("invalid run failure code %q", failure.Code)
	}
}

// validateToolFailure 严格按错误协议组 D 校验 tool_result.error 的错误码及逐码参数白名单。
func validateToolFailure(failure core.Failure) error {
	switch core.ErrorCode(failure.Code) {
	case core.ErrInvalidToolCall:
		for key, value := range failure.Params {
			switch key {
			case core.ErrParamField, core.ErrParamReason:
				if !validFailureParamString(value) {
					return fmt.Errorf("invalid %s param %q", failure.Code, key)
				}
			default:
				return fmt.Errorf("unexpected %s param %q", failure.Code, key)
			}
		}
		return nil

	case core.ErrToolNotAvailable, core.ErrToolExecutionFailed:
		for key, value := range failure.Params {
			switch key {
			case core.ErrParamReason:
				if !validFailureParamString(value) {
					return fmt.Errorf("invalid %s param %q", failure.Code, key)
				}
			default:
				return fmt.Errorf("unexpected %s param %q", failure.Code, key)
			}
		}
		return nil

	case core.ErrToolInterrupted:
		if len(failure.Params) != 1 {
			return fmt.Errorf("%s requires only reason param", failure.Code)
		}
		rawReason, ok := failure.Params[core.ErrParamReason]
		if !ok {
			return fmt.Errorf("%s requires reason param", failure.Code)
		}
		reason, ok := rawReason.(string)
		if !ok || !validToolInterruptReason(core.ToolInterruptReason(reason)) {
			return fmt.Errorf("invalid %s param %q", failure.Code, core.ErrParamReason)
		}
		return nil

	case core.ErrToolTimeout,
		core.ErrToolOutputSaveFailed,
		core.ErrToolRiskDenied,
		core.ErrToolApprovalDenied:
		if len(failure.Params) > 0 {
			return fmt.Errorf("%s must not carry params", failure.Code)
		}
		return nil

	default:
		return fmt.Errorf("invalid tool failure code %q", failure.Code)
	}
}

func validFailureParamString(raw any) bool {
	value, ok := raw.(string)
	if !ok || value == "" || len(value) > maxFailureParamStringLen || !utf8.ValidString(value) {
		return false
	}
	if strings.TrimSpace(value) == "" {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

func validJSONIntInRange(raw any, minVal, maxVal int64) bool {
	num, ok := raw.(float64)
	if !ok || math.IsNaN(num) || math.IsInf(num, 0) || math.Trunc(num) != num {
		return false
	}
	if num < float64(minVal) || num > float64(maxVal) {
		return false
	}
	return float64(int64(num)) == num
}

func validToolInterruptReason(reason core.ToolInterruptReason) bool {
	return reason == core.ToolInterruptCanceled ||
		reason == core.ToolInterruptInterrupted ||
		reason == core.ToolInterruptUnconfirmed
}

func validStopReason(reason core.StopReason) bool {
	switch reason {
	case core.StopReasonCompleted,
		core.StopReasonToolCalls,
		core.StopReasonTruncated,
		core.StopReasonFiltered,
		core.StopReasonPaused,
		core.StopReasonRefused,
		core.StopReasonStopSequence,
		core.StopReasonUnknown:
		return true
	default:
		return false
	}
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

func encodeTiming(t *core.Timing) *persistedTiming {
	if t == nil {
		return nil
	}
	duration := t.DurationMS
	return &persistedTiming{
		DurationMS:      &duration,
		FirstResponseMS: t.FirstResponseMS,
	}
}

func decodeTiming(t *persistedTiming) (*core.Timing, error) {
	if t == nil {
		return nil, nil
	}
	if t.DurationMS == nil {
		return nil, errors.New("timing durationMs is required")
	}
	if *t.DurationMS < 0 || t.FirstResponseMS < 0 {
		return nil, errors.New("timing durations must not be negative")
	}
	return &core.Timing{
		DurationMS:      *t.DurationMS,
		FirstResponseMS: t.FirstResponseMS,
	}, nil
}

func encodeContentBlocks(blocks []core.ContentBlock) []persistedContentBlock {
	if len(blocks) == 0 {
		return nil
	}
	out := make([]persistedContentBlock, len(blocks))
	for i, block := range blocks {
		out[i] = persistedContentBlock{
			Kind:        block.Kind,
			Text:        block.Text,
			State:       block.State,
			CallID:      block.CallID,
			Name:        block.Name,
			Input:       block.Input,
			Error:       block.Error,
			Timing:      encodeTiming(block.Timing),
			LoadedTools: block.LoadedTools,
		}
	}
	return out
}

func encodeRunStats(stats core.RunStats) persistedRunStats {
	return persistedRunStats{
		Turns:         stats.Turns,
		ModelRequests: stats.ModelRequests,
		ToolCalls:     stats.ToolCalls,
		Usage:         encodeUsageTotals(stats.Usage),
	}
}

func decodeRunStats(raw persistedRunStats) (core.RunStats, error) {
	usage, err := decodeUsageTotals(raw.Usage)
	if err != nil {
		return core.RunStats{}, err
	}
	return core.RunStats{
		Turns:         raw.Turns,
		ModelRequests: raw.ModelRequests,
		ToolCalls:     raw.ToolCalls,
		Usage:         usage,
	}, nil
}

func encodeCompactionStats(stats *core.CompactionStats) *persistedCompactionStats {
	if stats == nil {
		return nil
	}
	return &persistedCompactionStats{
		ModelRequests: stats.ModelRequests,
		Usage:         encodeUsageTotals(stats.Usage),
	}
}

func decodeCompactionStats(raw *persistedCompactionStats) (core.CompactionStats, error) {
	if raw.ModelRequests == 0 {
		return core.CompactionStats{}, errors.New("standalone summary compaction requires positive modelRequests")
	}
	usage, err := decodeUsageTotals(raw.Usage)
	if err != nil {
		return core.CompactionStats{}, err
	}
	return core.CompactionStats{
		ModelRequests: raw.ModelRequests,
		Usage:         usage,
	}, nil
}

func encodeUsageTotals(u core.UsageTotals) *persistedUsageTotals {
	if u.ReportedRequests == 0 {
		return nil
	}
	out := &persistedUsageTotals{
		ReportedRequests: u.ReportedRequests,
	}
	out.InputTokens, out.InputReports = encodeUsageMetric(u.InputTokens, u.InputReports, u.ReportedRequests)
	out.OutputTokens, out.OutputReports = encodeUsageMetric(u.OutputTokens, u.OutputReports, u.ReportedRequests)
	out.CacheReadInputTokens, out.CacheReadReports = encodeUsageMetric(
		u.CacheReadInputTokens,
		u.CacheReadReports,
		u.ReportedRequests,
	)
	out.CacheCreationInputTokens, out.CacheCreationReports = encodeUsageMetric(
		u.CacheCreationInputTokens,
		u.CacheCreationReports,
		u.ReportedRequests,
	)
	return out
}

func encodeUsageMetric(tokens int64, reports, reportedRequests uint64) (*int64, *uint64) {
	if reports == 0 {
		return nil, nil
	}
	value := tokens
	if reports < reportedRequests {
		count := reports
		return &value, &count
	}
	return &value, nil
}

func decodeUsageTotals(raw *persistedUsageTotals) (core.UsageTotals, error) {
	if raw == nil {
		return core.UsageTotals{}, nil
	}
	if raw.ReportedRequests == 0 {
		return core.UsageTotals{}, errors.New("usage totals reportedRequests must be positive")
	}
	inputTokens, inputReports, hasInput, err := decodeUsageMetric(
		raw.InputTokens,
		raw.InputReports,
		raw.ReportedRequests,
		"inputTokens",
	)
	if err != nil {
		return core.UsageTotals{}, err
	}
	outputTokens, outputReports, hasOutput, err := decodeUsageMetric(
		raw.OutputTokens,
		raw.OutputReports,
		raw.ReportedRequests,
		"outputTokens",
	)
	if err != nil {
		return core.UsageTotals{}, err
	}
	cacheReadTokens, cacheReadReports, hasCacheRead, err := decodeUsageMetric(
		raw.CacheReadInputTokens,
		raw.CacheReadReports,
		raw.ReportedRequests,
		"cacheReadInputTokens",
	)
	if err != nil {
		return core.UsageTotals{}, err
	}
	cacheCreationTokens, cacheCreationReports, hasCacheCreation, err := decodeUsageMetric(
		raw.CacheCreationInputTokens,
		raw.CacheCreationReports,
		raw.ReportedRequests,
		"cacheCreationInputTokens",
	)
	if err != nil {
		return core.UsageTotals{}, err
	}
	if !hasInput && !hasOutput && !hasCacheRead && !hasCacheCreation {
		return core.UsageTotals{}, errors.New("usage totals requires at least one reported metric")
	}
	return core.UsageTotals{
		InputTokens:              inputTokens,
		OutputTokens:             outputTokens,
		CacheReadInputTokens:     cacheReadTokens,
		CacheCreationInputTokens: cacheCreationTokens,
		ReportedRequests:         raw.ReportedRequests,
		InputReports:             inputReports,
		OutputReports:            outputReports,
		CacheReadReports:         cacheReadReports,
		CacheCreationReports:     cacheCreationReports,
	}, nil
}

func decodeUsageMetric(
	tokens *int64,
	reports *uint64,
	reportedRequests uint64,
	name string,
) (int64, uint64, bool, error) {
	if tokens == nil {
		if reports != nil {
			return 0, 0, false, fmt.Errorf("usage totals %s reports without token count", name)
		}
		return 0, 0, false, nil
	}
	if *tokens < 0 {
		return 0, 0, false, fmt.Errorf("usage totals %s must not be negative", name)
	}
	if reports == nil {
		return *tokens, reportedRequests, true, nil
	}
	if *reports == 0 || *reports > reportedRequests {
		return 0, 0, false, fmt.Errorf("usage totals %s reports out of range", name)
	}
	return *tokens, *reports, true, nil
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

func incompatibleVersionError(path string, version int) *core.Error {
	return core.NewError(
		core.ErrStorageIncompatibleVersion,
		map[string]any{
			core.ErrParamPath:    path,
			core.ErrParamVersion: version,
		},
		fmt.Errorf("unsupported history header version %d", version),
	)
}
