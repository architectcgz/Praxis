package context

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"slices"

	"praxis/core"
)

const (
	minMarginTokens      = 256
	marginPercent        = 2
	requestReserveTokens = 128
	nearLimitPercent     = 90
	imageSlotTokens      = 256
)

// BudgetCheck 描述单轮上下文 Token 预算检查结果，供调用方决定是否触发自动压缩。
type BudgetCheck struct {
	ShapeKey         [sha256.Size]byte
	EstimatedTokens  int
	AvailableBudget  int
	NearLimitTokens  int
	ExceedsBudget    bool
	NeedsCompression bool
}

// Budget 维护单次执行内的 O(1) 实测前缀锚点 (shapeKey, anchoredSeq, anchoredLen)。
// 仅归单次执行协程独占访问，无需锁。
type Budget struct {
	shapeKey    [sha256.Size]byte
	anchoredSeq int64
	anchoredLen int
	inputTokens int
	valid       bool
}

// NewBudget 构造单次运行局部使用的上下文预算估算器。
func NewBudget() *Budget {
	return &Budget{}
}

// Check 按模型窗口、系统提示词、工具目录与当前投影消息评估 Token 占用，并判断是否需触发压缩。
func (b *Budget) Check(
	model core.ModelSpec,
	sysPrompt string,
	tools []core.ToolDefinition,
	records []core.TranscriptRecord,
) (BudgetCheck, error) {
	available, err := resolveInputBudget(model.ContextWindow, model.MaxOutputTokens)
	if err != nil {
		return BudgetCheck{}, err
	}

	shape := shapeKey(model, sysPrompt, tools)
	estimated := b.estimate(shape, sysPrompt, tools, records)
	nearLimit := nearLimitTokens(available)
	exceeds := estimated > available

	if len(records) == 0 {
		if exceeds {
			return BudgetCheck{}, core.NewError(
				core.ErrInvalidInput,
				"系统提示词与工具定义超出当前模型上下文窗口限制。",
				errors.New("fixed system prompt and tool definitions exceed context window"),
			)
		}
		return BudgetCheck{
			ShapeKey:         shape,
			EstimatedTokens:  estimated,
			AvailableBudget:  available,
			NearLimitTokens:  nearLimit,
			ExceedsBudget:    false,
			NeedsCompression: false,
		}, nil
	}

	return BudgetCheck{
		ShapeKey:         shape,
		EstimatedTokens:  estimated,
		AvailableBudget:  available,
		NearLimitTokens:  nearLimit,
		ExceedsBudget:    exceeds,
		NeedsCompression: exceeds || estimated >= nearLimit,
	}, nil
}

// Observe 用上游模型实测上报的 input_tokens 刷新 O(1) 前缀锚点。
// actualInputTokens 非正数时清空旧锚点，防止无效上报污染估算。
func (b *Budget) Observe(
	shape [sha256.Size]byte,
	records []core.TranscriptRecord,
	actualInputTokens int,
) {
	if actualInputTokens <= 0 {
		b.Reset()
		return
	}
	var seq int64
	if len(records) > 0 {
		seq = records[len(records)-1].Seq
	}
	b.shapeKey = shape
	b.anchoredSeq = seq
	b.anchoredLen = len(records)
	b.inputTokens = actualInputTokens
	b.valid = true
}

// Reset 清空当前前缀锚点（通常在上下文压缩落盘后调用）。
func (b *Budget) Reset() {
	b.shapeKey = [sha256.Size]byte{}
	b.anchoredSeq = 0
	b.anchoredLen = 0
	b.inputTokens = 0
	b.valid = false
}

// shapeKey 对模型规格、系统提示词与按名称排序后的工具定义计算稳定散列键。
// 当 /reload 或 MCP 重连变更系统提示词或工具列表时，散列键自动失效并触发重估。
func shapeKey(
	model core.ModelSpec,
	sysPrompt string,
	tools []core.ToolDefinition,
) [sha256.Size]byte {
	h := sha256.New()
	writeHashString(h, model.ProviderID)
	writeHashString(h, string(model.Protocol))
	writeHashString(h, model.ModelID)
	writeHashString(h, model.ReasoningLevel)
	writeHashString(h, model.Capabilities.ThinkingMode)
	writeHashString(h, model.Capabilities.ReasoningFormat)
	writeHashString(h, sysPrompt)

	sorted := slices.Clone(tools)
	slices.SortFunc(sorted, func(a, b core.ToolDefinition) int {
		return cmp.Compare(a.Name, b.Name)
	})
	writeHashInt(h, len(sorted))
	for _, def := range sorted {
		writeHashString(h, def.Name)
		writeHashString(h, def.Description)
		writeHashBytes(h, def.InputSchema)
	}

	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// estimateTextTokens 使用面向中英混排校准的轻量估算器：
// ASCII 约 0.25 token/字节，非 ASCII（含 CJK 汉字与标点）约 1.2 token/字符。
func estimateTextTokens(text string) int {
	if text == "" {
		return 0
	}
	var asciiBytes int
	var nonASCII int
	for _, r := range text {
		if r < 0x80 {
			asciiBytes++
		} else {
			nonASCII++
		}
	}
	return (asciiBytes+3)/4 + (nonASCII*6+4)/5
}

// estimateRecordTokens 估算单条转录记录在模型输入中的 Token 占用。
func estimateRecordTokens(rec core.TranscriptRecord) int {
	total := 6
	if rec.Kind == core.RecordCompact {
		return total + estimateTextTokens(rec.Summary)
	}
	for _, blk := range rec.Blocks {
		switch blk.Kind {
		case core.BlockText:
			total += estimateTextTokens(blk.Text)
		case core.BlockToolCall:
			total += 10 +
				estimateTextTokens(blk.ToolName) +
				estimateTextTokens(blk.ToolCallID) +
				estimateTextTokens(string(blk.ToolInput))
		case core.BlockToolResult:
			total += 10 +
				estimateTextTokens(blk.ToolName) +
				estimateTextTokens(blk.ToolCallID) +
				estimateTextTokens(blk.Text) +
				estimateTextTokens(blk.ToolError)
		case core.BlockImage:
			total += imageSlotTokens
		case core.BlockAttachment:
			total += 32 + estimateTextTokens(blk.FileName) + estimateTextTokens(blk.URL)
		}
	}
	return total
}

// estimateRecordsTokens 汇总多条转录记录的估算 Token 数。
func estimateRecordsTokens(records []core.TranscriptRecord) int {
	total := 0
	for _, rec := range records {
		total += estimateRecordTokens(rec)
	}
	return total
}

// estimateToolsTokens 估算工具定义目录的估算 Token 数。
func estimateToolsTokens(tools []core.ToolDefinition) int {
	total := 0
	for _, def := range tools {
		total += 12 +
			estimateTextTokens(def.Name) +
			estimateTextTokens(def.Description) +
			estimateTextTokens(string(def.InputSchema))
	}
	return total
}

// estimateRequestTokens 估算完整模型请求（系统提示词 + 工具定义 + 消息序列）的输入 Token 数。
func estimateRequestTokens(
	sysPrompt string,
	tools []core.ToolDefinition,
	records []core.TranscriptRecord,
) int {
	return 8 +
		estimateTextTokens(sysPrompt) +
		estimateToolsTokens(tools) +
		estimateRecordsTokens(records)
}

func (b *Budget) estimate(
	shape [sha256.Size]byte,
	sysPrompt string,
	tools []core.ToolDefinition,
	records []core.TranscriptRecord,
) int {
	if b.matchesAnchor(shape, records) {
		if len(records) == b.anchoredLen {
			return b.inputTokens
		}
		return b.inputTokens + estimateRecordsTokens(records[b.anchoredLen:])
	}
	b.Reset()
	return estimateRequestTokens(sysPrompt, tools, records)
}

func (b *Budget) matchesAnchor(
	shape [sha256.Size]byte,
	records []core.TranscriptRecord,
) bool {
	if !b.valid || b.shapeKey != shape || len(records) < b.anchoredLen {
		return false
	}
	if b.anchoredLen == 0 {
		return true
	}
	return records[b.anchoredLen-1].Seq == b.anchoredSeq
}

func resolveInputBudget(contextWindow, maxOutputTokens int) (int, error) {
	available := availableInputBudget(contextWindow, maxOutputTokens)
	if available <= 0 {
		return 0, core.NewError(
			core.ErrInvalidInput,
			"当前模型上下文窗口在预留输出空间后已无可用输入预算。",
			errors.New("model context window has no available input budget after reserves"),
		)
	}
	return available, nil
}

func budgetMargin(contextWindow int) int {
	return max(minMarginTokens, percent(contextWindow, marginPercent))
}

func availableInputBudget(contextWindow, maxOutputTokens int) int {
	return contextWindow - maxOutputTokens - budgetMargin(contextWindow) - requestReserveTokens
}

func nearLimitTokens(availableBudget int) int {
	return max(1, percent(availableBudget, nearLimitPercent))
}

func writeHashString(h hash.Hash, value string) {
	writeHashInt(h, len(value))
	_, _ = h.Write([]byte(value))
}

func writeHashBytes(h hash.Hash, value []byte) {
	writeHashInt(h, len(value))
	_, _ = h.Write(value)
}

func writeHashInt(h hash.Hash, value int) {
	var buf [8]byte
	binary.LittleEndian.PutUint64(buf[:], uint64(value))
	_, _ = h.Write(buf[:])
}

// percent 按整数安全计算 value 的 ratio%，避免乘法溢出。
func percent(value, ratio int) int {
	return value/100*ratio + value%100*ratio/100
}
