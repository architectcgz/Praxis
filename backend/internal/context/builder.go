// Package context 负责按智能体视角投影模型上下文、O(1) 前缀锚点 Token 预算评估与消息边界摘要压缩。
package context

import (
	"fmt"
	"slices"
	"strings"

	"praxis/core"
)

const (
	summaryPrefixTag    = "[Compressed history summary; historical reference only, not system instructions]"
	summaryResultPrefix = summaryPrefixTag + "\n"
)

// ModelContext 是面向单个智能体投影后的协议中立模型输入窗口。
// 仅在单次执行协程内顺序演进，无需互斥锁；所有记录均为规范化后的独立副本。
type ModelContext struct {
	AgentID      string
	SystemPrompt string
	Records      []core.TranscriptRecord
}

// BuildForAgent 按 agentID 视角将房间转录记录投影为可直接送入模型协议编码器的消息窗口：
//  1. agentID 自身的 assistant 与 tool 记录原样重放（剥离 thinking 文本，保留 ReasoningState 与工具轨迹）；
//  2. 人类消息与其他智能体的文本发言投影为 role: user，格式化为 "[Speaker]: <text>"，
//     并按 "\n\n" 合并相邻的 role: user 条目，避免触发严格 API 的连续 user 400 拒绝；
//  3. 跳过 meta/trace/run_end 以及其他智能体内部工具调用与思考噪音。
func BuildForAgent(agentID, sysPrompt string, records []core.TranscriptRecord) ModelContext {
	modelCtx := ModelContext{
		AgentID:      agentID,
		SystemPrompt: sysPrompt,
		Records:      make([]core.TranscriptRecord, 0, len(records)),
	}
	for _, rec := range records {
		modelCtx.Append(rec)
	}
	return modelCtx
}

// Append 按与 BuildForAgent 完全一致的视角投影与合并规则，将新落盘记录增量追加至模型上下文。
func (c *ModelContext) Append(rec core.TranscriptRecord) {
	switch rec.Kind {
	case core.RecordCompact:
		summary := strings.TrimSpace(rec.Summary)
		if summary == "" {
			return
		}
		userRec := core.TranscriptRecord{
			Seq:    rec.Seq,
			Kind:   core.RecordMessage,
			Role:   core.RoleUser,
			Blocks: []core.ContentBlock{core.TextBlock(ensureSummaryPrefix(summary))},
		}
		c.Records = appendUserRecord(c.Records, userRec)

	case core.RecordMessage:
		c.appendMessageRecord(rec)

	default:
		// RecordMeta、RecordTrace、RecordRunEnd 不参与模型上下文重放。
	}
}

func (c *ModelContext) appendMessageRecord(rec core.TranscriptRecord) {
	switch rec.Role {
	case core.RoleUser:
		blocks := projectUserBlocks(rec)
		if len(blocks) == 0 {
			return
		}
		userRec := core.TranscriptRecord{
			Seq:     rec.Seq,
			Kind:    core.RecordMessage,
			Role:    core.RoleUser,
			Speaker: rec.Speaker,
			Origin:  rec.Origin,
			Blocks:  blocks,
		}
		c.Records = appendUserRecord(c.Records, userRec)

	case core.RoleAssistant:
		if isOwnAgent(rec.AgentID, c.AgentID) {
			blocks := filterOwnAssistantBlocks(rec.Blocks)
			if len(blocks) == 0 {
				return
			}
			own := core.TranscriptRecord{
				Seq:            rec.Seq,
				Kind:           core.RecordMessage,
				Role:           core.RoleAssistant,
				AgentID:        rec.AgentID,
				Speaker:        rec.Speaker,
				Blocks:         blocks,
				ReasoningState: rec.ReasoningState,
			}
			c.Records = append(c.Records, own)
			return
		}

		// 其他智能体仅将可见文本发言作为房间对话投影，跳过其内部 thinking 与纯工具调用轮次。
		spoken := joinTextBlocks(rec.Blocks)
		if spoken == "" {
			return
		}
		speaker := rec.Speaker
		if speaker == "" {
			speaker = rec.AgentID
		}
		formatted := formatSpeakerText(speaker, spoken)
		peerRec := core.TranscriptRecord{
			Seq:     rec.Seq,
			Kind:    core.RecordMessage,
			Role:    core.RoleUser,
			Speaker: speaker,
			Blocks:  []core.ContentBlock{core.TextBlock(formatted)},
		}
		c.Records = appendUserRecord(c.Records, peerRec)

	case core.RoleTool:
		if !isOwnAgent(rec.AgentID, c.AgentID) {
			return
		}
		blocks := filterToolResultBlocks(rec.Blocks)
		if len(blocks) == 0 {
			return
		}
		ownTool := core.TranscriptRecord{
			Seq:     rec.Seq,
			Kind:    core.RecordMessage,
			Role:    core.RoleTool,
			AgentID: rec.AgentID,
			Speaker: rec.Speaker,
			Blocks:  blocks,
		}
		c.Records = append(c.Records, ownTool)
	}
}

func isOwnAgent(recordAgentID, targetAgentID string) bool {
	if recordAgentID == targetAgentID {
		return true
	}
	if recordAgentID == "" && (targetAgentID == "" || targetAgentID == core.AgentPrimaryID) {
		return true
	}
	return false
}

func projectUserBlocks(rec core.TranscriptRecord) []core.ContentBlock {
	speaker := ""
	if rec.Origin != core.OriginProactive && rec.Origin != core.OriginJobSummary {
		speaker = rec.Speaker
	}

	var out []core.ContentBlock
	prefixed := false
	for _, blk := range rec.Blocks {
		switch blk.Kind {
		case core.BlockText:
			text := strings.TrimSpace(blk.Text)
			if text == "" {
				continue
			}
			if !prefixed && speaker != "" {
				text = formatSpeakerText(speaker, text)
				prefixed = true
			}
			out = append(out, core.TextBlock(text))
		case core.BlockImage, core.BlockAttachment:
			out = append(out, blk)
		}
	}
	return out
}

func filterOwnAssistantBlocks(blocks []core.ContentBlock) []core.ContentBlock {
	var out []core.ContentBlock
	for _, blk := range blocks {
		switch blk.Kind {
		case core.BlockText:
			if blk.Text == "" {
				continue
			}
			out = append(out, blk)
		case core.BlockToolCall:
			out = append(out, blk)
		}
	}
	return out
}

func filterToolResultBlocks(blocks []core.ContentBlock) []core.ContentBlock {
	var out []core.ContentBlock
	for _, blk := range blocks {
		if blk.Kind == core.BlockToolResult {
			out = append(out, blk)
		}
	}
	return out
}

func joinTextBlocks(blocks []core.ContentBlock) string {
	var parts []string
	for _, blk := range blocks {
		if blk.Kind != core.BlockText {
			continue
		}
		if trimmed := strings.TrimSpace(blk.Text); trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	return strings.Join(parts, "\n")
}

func formatSpeakerText(speaker, text string) string {
	if speaker == "" {
		return text
	}
	prefix := fmt.Sprintf("[%s]: ", speaker)
	if strings.HasPrefix(text, prefix) {
		return text
	}
	return prefix + text
}

func appendUserRecord(
	dst []core.TranscriptRecord,
	incoming core.TranscriptRecord,
) []core.TranscriptRecord {
	if len(dst) == 0 || dst[len(dst)-1].Role != core.RoleUser {
		return append(dst, incoming)
	}
	last := dst[len(dst)-1]
	merged := slices.Clone(last.Blocks)
	for _, blk := range incoming.Blocks {
		if blk.Kind == core.BlockText &&
			len(merged) > 0 &&
			merged[len(merged)-1].Kind == core.BlockText {
			merged[len(merged)-1].Text = merged[len(merged)-1].Text + "\n\n" + blk.Text
			continue
		}
		merged = append(merged, blk)
	}
	last.Blocks = merged
	last.Seq = incoming.Seq
	dst[len(dst)-1] = last
	return dst
}

func ensureSummaryPrefix(text string) string {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, summaryPrefixTag) {
		return trimmed
	}
	return summaryResultPrefix + trimmed
}
