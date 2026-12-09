package context

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"hash"

	"praxis/core"
	"praxis/internal/provider"
)

// BudgetPolicy 定义模型上下文窗口的安全余量、请求结构预留与高水位软触发阈值。
// NearLimitPercent 取值在 (0, 100] 时启用提前软触发；<= 0 或 > 100 表示关闭软触发，仅在硬超窗时触发。
type BudgetPolicy struct {
	MinMarginTokens      int
	MarginPercent        int
	RequestReserveTokens int
	NearLimitPercent     int
}

func (p BudgetPolicy) hasNearLimit() bool {
	return p.NearLimitPercent > 0 && p.NearLimitPercent <= 100
}

// margin 计算面向指定模型上下文窗口的估算安全余量。
func (p BudgetPolicy) margin(contextWindow int) int {
	return max(p.MinMarginTokens, percent(contextWindow, p.MarginPercent))
}

// availableInputBudget 计算扣除输出预留、安全余量与请求结构开销后，可供输入占用的最大 Token 数。
func (p BudgetPolicy) availableInputBudget(contextWindow, maxOutputTokens int) int {
	return contextWindow - maxOutputTokens - p.margin(contextWindow) - p.RequestReserveTokens
}

// nearLimitTokens 返回高水位软触发阈值；未启用软触发时退化为 availableBudget + 1（仅硬超窗触发）。
func (p BudgetPolicy) nearLimitTokens(availableBudget int) int {
	if !p.hasNearLimit() {
		return availableBudget + 1
	}
	return max(1, percent(availableBudget, p.NearLimitPercent))
}

// resolveInputBudget 计算扣除输出预留、安全余量与请求结构开销后的可用输入预算。
// 配置边界已保证 ContextWindow > 0 且 0 < MaxOutputTokens < ContextWindow，此处仅检查动态扣减后是否仍有余量。
func resolveInputBudget(policy BudgetPolicy, req provider.Request) (int, int, int, error) {
	contextWindow := req.Model.ContextWindow
	maxOutput := effectiveMaxOutputTokens(req)
	availableBudget := policy.availableInputBudget(contextWindow, maxOutput)
	if availableBudget <= 0 {
		return 0, 0, 0, resourceLimitError(
			contextWindow,
			errors.New("model context window has no available input budget after reserves"),
		)
	}
	return contextWindow, maxOutput, availableBudget, nil
}

// BudgetCheck 描述单轮上下文预算检查结果，供调用方判定是否需要触发压缩并透传估算值给 Compressor。
type BudgetCheck struct {
	EstimatedTokens  int
	AvailableBudget  int
	NearLimitTokens  int
	ExceedsBudget    bool
	NeedsCompression bool
}

// Budget 在单次 ReAct 循环栈帧内维护预算策略与最近成功请求的实测 input_tokens 前缀锚点。
// 仅归单次执行协程独占使用，无需内部锁，也不跨 Run 持久化。
type Budget struct {
	policy BudgetPolicy
	shape  [sha256.Size]byte
	prefix [][sha256.Size]byte
	input  int
	valid  bool
}

// NewBudget 构造单次 Run 局部使用的上下文预算检查器。
func NewBudget(policy BudgetPolicy) *Budget {
	return &Budget{
		policy: policy,
	}
}

// Check 按目标协议口径评估当前上下文的输入 Token 占用并判定是否达到高水位或超出可用预算。
// shapeKey 留空时自动由 RequestShapeKey(req) 派生；窗口无可用余量或空历史固定开销超窗时直接返回 core.ErrExecutionResourceLimit。
func (b *Budget) Check(
	value ModelContext,
	req provider.Request,
	shapeKey string,
) (BudgetCheck, error) {
	contextWindow, _, availableBudget, err := resolveInputBudget(b.policy, req)
	if err != nil {
		return BudgetCheck{}, err
	}

	if shapeKey == "" {
		shapeKey = RequestShapeKey(req)
	}
	estimated := b.estimate(value, req, shapeKey)
	nearLimit := b.policy.nearLimitTokens(availableBudget)
	exceeds := estimated > availableBudget

	if len(value.Entries) == 0 {
		if exceeds {
			return BudgetCheck{}, resourceLimitError(
				contextWindow,
				errors.New("fixed system prompt and tool definitions exceed context window"),
			)
		}
		return BudgetCheck{
			EstimatedTokens:  estimated,
			AvailableBudget:  availableBudget,
			NearLimitTokens:  nearLimit,
			ExceedsBudget:    false,
			NeedsCompression: false,
		}, nil
	}

	return BudgetCheck{
		EstimatedTokens:  estimated,
		AvailableBudget:  availableBudget,
		NearLimitTokens:  nearLimit,
		ExceedsBudget:    exceeds,
		NeedsCompression: exceeds || estimated >= nearLimit,
	}, nil
}

// Observe 使用上游成功响应实测的 input_tokens 刷新前缀锚点与逐条可见内容散列。
// actualInputTokens 非正数时清空旧锚点，防止无效实测污染后续估算。
func (b *Budget) Observe(ctx ModelContext, shapeKey string, actualInputTokens int) {
	if actualInputTokens <= 0 {
		b.Reset()
		return
	}
	hashes := make([][sha256.Size]byte, len(ctx.Entries))
	for i, entry := range ctx.Entries {
		hashes[i] = visibleEntryHash(entry)
	}
	b.shape = shapeHash(ctx.SystemPrompt, shapeKey)
	b.prefix = hashes
	b.input = actualInputTokens
	b.valid = true
}

// Reset 显式清空当前实测前缀锚点，供压缩落盘并切换上下文后调用。
func (b *Budget) Reset() {
	b.shape = [sha256.Size]byte{}
	b.prefix = nil
	b.input = 0
	b.valid = false
}

// RequestShapeKey 为除 SystemPrompt 与 Messages 外的请求静态轮廓（模型、协议、推理、工具目录与输出结构）生成稳定散列键。
// 供调用方传给 Budget.Check 与 Budget.Observe 对齐前缀锚点。
func RequestShapeKey(req provider.Request) string {
	h := sha256.New()
	writeHashString(h, req.Model.ProviderID)
	writeHashString(h, string(req.Model.APIFormat))
	writeHashString(h, req.Model.ModelID)
	writeHashString(h, req.Model.ReasoningLevel)
	writeHashString(h, req.Model.Thinking.Mode)
	writeHashInt(h, req.Model.Thinking.BudgetTokens)
	writeHashBool(h, req.Model.Thinking.SupportsDisabled)

	writeHashInt(h, len(req.Tools))
	for _, def := range req.Tools {
		writeHashString(h, def.Name)
		writeHashString(h, def.Description)
		writeHashBytes(h, def.InputSchema)
	}

	writeHashInt(h, len(req.DeferredTools))
	for _, def := range req.DeferredTools {
		writeHashString(h, def.Name)
		writeHashString(h, def.Description)
		writeHashBytes(h, def.InputSchema)
	}

	writeHashInt(h, len(req.LoadedTools))
	for _, name := range req.LoadedTools {
		writeHashString(h, name)
	}

	writeHashBool(h, req.OutputSchema != nil)
	if req.OutputSchema != nil {
		writeHashString(h, req.OutputSchema.Name)
		writeHashBytes(h, req.OutputSchema.Schema)
	}

	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return hex.EncodeToString(sum[:])
}

// estimate 优先命中实测前缀锚点并仅增量估算尾部新增条目；发生任何形状或前缀失配时立即清空锚点并回退全量协议估算。
func (b *Budget) estimate(value ModelContext, req provider.Request, shapeKey string) int {
	if !b.valid || len(value.Entries) < len(b.prefix) {
		b.Reset()
		return estimateRequestTokens(req, value)
	}
	if b.shape != shapeHash(value.SystemPrompt, shapeKey) {
		b.Reset()
		return estimateRequestTokens(req, value)
	}
	for i, expected := range b.prefix {
		if visibleEntryHash(value.Entries[i]) != expected {
			b.Reset()
			return estimateRequestTokens(req, value)
		}
	}
	if len(value.Entries) == len(b.prefix) {
		return b.input
	}
	// 前缀与静态轮廓均命中时，SystemPrompt、工具定义与旧前缀已全部包含在实测 input_tokens 中，仅增量估算新增尾部消息。
	tailReq := provider.Request{
		Model:    req.Model,
		Messages: value.Entries[len(b.prefix):],
	}
	return b.input + provider.EstimateTokens(tailReq)
}

func estimateRequestTokens(baseReq provider.Request, value ModelContext) int {
	req := baseReq
	req.SystemPrompt = value.SystemPrompt
	req.Messages = value.Entries
	return provider.EstimateTokens(req)
}

func effectiveMaxOutputTokens(req provider.Request) int {
	if req.MaxOutputTokens > 0 {
		return req.MaxOutputTokens
	}
	return req.Model.MaxOutputTokens
}

func resourceLimitError(contextWindow int, cause error) error {
	return core.NewError(
		core.ErrExecutionResourceLimit,
		map[string]any{core.ErrParamLimit: contextWindow},
		cause,
	)
}

func shapeHash(systemPrompt, shapeKey string) [sha256.Size]byte {
	h := sha256.New()
	writeHashString(h, shapeKey)
	writeHashString(h, systemPrompt)
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
}

// visibleEntryHash 仅对参与模型编码的可见条目内容计算散列，忽略时间戳、用量与展示用 thinking 块。
func visibleEntryHash(entry core.HistoryEntry) [sha256.Size]byte {
	h := sha256.New()
	writeHashString(h, string(entry.Kind))
	role, blocks := provider.DialogueOf(entry)
	writeHashString(h, string(role))
	for _, block := range blocks {
		if block.Kind == core.ContentBlockThinking {
			continue
		}
		writeHashString(h, string(block.Kind))
		switch block.Kind {
		case core.ContentBlockText:
			writeHashString(h, block.Text)
		case core.ContentBlockToolCall:
			writeHashString(h, block.CallID)
			writeHashString(h, block.Name)
			writeHashString(h, block.Input)
		case core.ContentBlockToolResult:
			writeHashString(h, block.CallID)
			writeHashString(h, block.Name)
			writeHashString(h, block.Text)
			writeHashBool(h, block.Error != nil)
			if block.Error != nil {
				writeHashString(h, block.Error.Code)
			}
			writeHashInt(h, len(block.LoadedTools))
			for _, name := range block.LoadedTools {
				writeHashString(h, name)
			}
		case core.ContentBlockReasoningState:
			writeHashBool(h, block.State != nil)
			if block.State != nil {
				writeHashString(h, block.State.ProviderID)
				writeHashString(h, string(block.State.Protocol))
				writeHashString(h, block.State.ModelID)
				writeHashBytes(h, block.State.Payload)
			}
		}
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	return sum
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

func writeHashBool(h hash.Hash, value bool) {
	if value {
		_, _ = h.Write([]byte{1})
		return
	}
	_, _ = h.Write([]byte{0})
}

// percent 按整数运算计算 value 的 ratio%，避免先乘后除导致大数值溢出。
func percent(value, ratio int) int {
	if value <= 0 || ratio <= 0 {
		return 0
	}
	return value/100*ratio + value%100*ratio/100
}
