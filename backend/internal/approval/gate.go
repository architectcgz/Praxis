// Package approval 提供带提示送达屏障、强制超时、本地白名单与 auto 风险审核的工具审批门控。
package approval

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"strings"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/config"
	"praxis/internal/platform"
)

const (
	defaultApprovalTimeout = 5 * time.Minute
	timeoutDeniedReason    = "approval timed out"
	defaultDeniedReason    = "denied by user"
)

// Outcome 表示单次审批门控的互斥裁决结果；零值不等于放行。
type Outcome string

const (
	OutcomeApproved   Outcome = "approved"
	OutcomeAllowlist  Outcome = "allowlist"
	OutcomeDenied     Outcome = "denied"
	OutcomeRiskDenied Outcome = "risk_denied"
	OutcomeTimedOut   Outcome = "timed_out"
)

// Allowed 判断审批裁决结果是否允许继续执行工具。
func (o Outcome) Allowed() bool {
	return o == OutcomeApproved || o == OutcomeAllowlist
}

// ReviewVerdict 表示 auto 模式风险审核模型返回的结构化裁决。
type ReviewVerdict string

const (
	VerdictAllow     ReviewVerdict = "allow"
	VerdictDeny      ReviewVerdict = "deny"
	VerdictUncertain ReviewVerdict = "uncertain"
)

// Request 描述进入审批门控的单个已冻结工具调用信息。
type Request struct {
	RoomID     string
	RunID      string
	AgentID    string
	Speaker    string
	Turn       int
	CallID     string
	ToolName   string
	Summary    string
	RawPreview string
	RawArgs    json.RawMessage
}

// Decision 描述人工提交的单次审批裁决，严格按房间与调用归属匹配。
type Decision struct {
	RoomID   string
	AgentID  string
	CallID   string
	ShortID  string
	Approved bool
	Reason   string
}

// Result 记录单次审批门控的裁决结果、等待耗时及 auto 模式审核统计。
type Result struct {
	Outcome        Outcome
	Reason         string
	WaitMS         int64
	ReviewVerdict  ReviewVerdict
	ReviewReason   string
	ReviewUsage    core.Usage
	ReviewAttempts int
	TimedOut       bool
}

// RunContext 绑定单次运行所需的房间上下文、审批策略、事件回调与可选自动审核函数。
type RunContext struct {
	WorkDir             string
	UserInput           string
	Model               core.ModelSpec
	Catalog             *core.ModelCatalog
	Config              config.ApprovalConfig
	RoomModeOverride    func() *core.ApprovalMode
	Emit                func(core.StreamEvent)
	OnPending           func(*core.PendingApproval)
	Review              ReviewFunc
	AsyncPromptDelivery bool
}

type pendingKey struct {
	roomID  string
	agentID string
	callID  string
}

type pendingEntry struct {
	info      core.PendingApproval
	delivered bool
	decision  chan Decision
}

// Gate 管理全进程跨房间共享的待决审批表，强制执行提示已送达屏障与严格归属隔离。
// mu 仅保护 pending 表插入、标记、查找与摘除，持锁期间不执行外部回调或 I/O。
type Gate struct {
	mu      sync.Mutex
	pending map[pendingKey]*pendingEntry
}

// NewGate 构造新的审批门控实例。
func NewGate() *Gate {
	return &Gate{
		pending: make(map[pendingKey]*pendingEntry),
	}
}

// ForRun 为单次运行绑定审批配置与回调，返回专属 RunGate。
func (g *Gate) ForRun(run RunContext) *RunGate {
	return &RunGate{
		gate: g,
		run:  run,
	}
}

// RegisterPending 登记一条初始状态为未送达的待决审批项；在调用 MarkPromptDelivered 前拒绝任何 Resolve。
func (g *Gate) RegisterPending(
	item core.PendingApproval,
) (core.PendingApproval, <-chan Decision, func()) {
	key := pendingKey{
		roomID:  item.RoomID,
		agentID: item.AgentID,
		callID:  item.CallID,
	}
	ch := make(chan Decision, 1)

	g.mu.Lock()
	if item.ApprovalID == "" {
		item.ApprovalID = platform.NewCallID()
	}
	if item.ShortID == "" {
		item.ShortID = g.allocateShortIDLocked(item.RoomID)
	}
	if item.CreatedAt.IsZero() {
		item.CreatedAt = time.Now().UTC()
	}
	entry := &pendingEntry{
		info:      item,
		delivered: false,
		decision:  ch,
	}
	g.pending[key] = entry
	g.mu.Unlock()

	cleanup := func() {
		g.mu.Lock()
		if cur, ok := g.pending[key]; ok && cur == entry {
			delete(g.pending, key)
			close(entry.decision)
		}
		g.mu.Unlock()
	}
	return item, ch, cleanup
}

// MarkPromptDelivered 在审批提示成功发送给主人后开放该项的 Resolve 受理屏障。
func (g *Gate) MarkPromptDelivered(roomID, agentID, callID string) bool {
	key := pendingKey{
		roomID:  roomID,
		agentID: agentID,
		callID:  callID,
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	entry, ok := g.pending[key]
	if !ok {
		return false
	}
	entry.delivered = true
	return true
}

// PendingForRoom 返回指定房间内当前全部挂起待决审批项的只读副本。
func (g *Gate) PendingForRoom(roomID string) []core.PendingApproval {
	g.mu.Lock()
	defer g.mu.Unlock()
	var list []core.PendingApproval
	for key, entry := range g.pending {
		if key.roomID == roomID {
			list = append(list, entry.info)
		}
	}
	return list
}

// FirstPendingForRoom 返回指定房间内最早创建的一条挂起审批项副本；无挂起项时返回 nil。
func (g *Gate) FirstPendingForRoom(roomID string) *core.PendingApproval {
	g.mu.Lock()
	defer g.mu.Unlock()
	var best *core.PendingApproval
	for key, entry := range g.pending {
		if key.roomID != roomID {
			continue
		}
		if best == nil || entry.info.CreatedAt.Before(best.CreatedAt) {
			copied := entry.info
			best = &copied
		}
	}
	return best
}

// Resolve 仅受理已通过 MarkPromptDelivered 屏障且归属匹配的待决审批项。
// 支持按精确 (RoomID, AgentID, CallID)、(RoomID, ShortID) 或房间内唯一已送达项匹配。
func (g *Gate) Resolve(decision Decision) error {
	roomID := strings.TrimSpace(decision.RoomID)
	agentID := strings.TrimSpace(decision.AgentID)
	callID := strings.TrimSpace(decision.CallID)
	shortID := strings.ToLower(strings.TrimSpace(decision.ShortID))

	if roomID == "" {
		return core.NewError(
			core.ErrInvalidInput,
			"审批裁决缺少房间标识。",
			fmt.Errorf("approval decision requires roomId"),
		)
	}

	g.mu.Lock()
	defer g.mu.Unlock()

	if callID != "" && agentID != "" {
		key := pendingKey{
			roomID:  roomID,
			agentID: agentID,
			callID:  callID,
		}
		entry, ok := g.pending[key]
		if !ok {
			return notFoundApprovalError(roomID, agentID, callID, shortID)
		}
		if !entry.delivered {
			return undeliveredApprovalError(roomID, entry.info.ShortID)
		}
		delete(g.pending, key)
		entry.decision <- decision
		close(entry.decision)
		return nil
	}

	var matchedKey pendingKey
	var matched *pendingEntry
	undeliveredFound := false
	matchedCount := 0

	for key, entry := range g.pending {
		if key.roomID != roomID {
			continue
		}
		if agentID != "" && key.agentID != agentID {
			continue
		}
		if callID != "" && key.callID != callID {
			continue
		}
		if shortID != "" && !strings.EqualFold(entry.info.ShortID, shortID) {
			continue
		}
		if !entry.delivered {
			undeliveredFound = true
			continue
		}
		matchedKey = key
		matched = entry
		matchedCount++
	}

	if matchedCount == 0 {
		if undeliveredFound {
			return undeliveredApprovalError(roomID, shortID)
		}
		return notFoundApprovalError(roomID, agentID, callID, shortID)
	}
	if matchedCount > 1 {
		return core.NewError(
			core.ErrInvalidInput,
			"当前房间存在多个待确认操作，请附带 4 位审批码（如 /y ab12）。",
			fmt.Errorf("multiple delivered pending approvals in room %q; shortId required", roomID),
		)
	}

	delete(g.pending, matchedKey)
	matched.decision <- decision
	close(matched.decision)
	return nil
}

func (g *Gate) allocateShortIDLocked(roomID string) string {
	for range 8 {
		candidate := platform.NewShortID()
		collision := false
		for key, entry := range g.pending {
			if key.roomID == roomID && strings.EqualFold(entry.info.ShortID, candidate) {
				collision = true
				break
			}
		}
		if !collision {
			return candidate
		}
	}
	return platform.NewShortID()
}

// RunGate 绑定单次运行上下文并实现工具审批授权流程。
type RunGate struct {
	gate *Gate
	run  RunContext
}

// Authorize 按 bypass -> allowlist -> auto/ask 顺序执行工具审批裁决。
func (r *RunGate) Authorize(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	mode := r.effectiveMode()
	if mode == core.ApprovalBypass {
		return Result{
			Outcome: OutcomeApproved,
			Reason:  "approval bypass mode",
		}, nil
	}
	if MatchesAllowlist(r.run.Config.Allowlist, req) {
		return Result{
			Outcome: OutcomeAllowlist,
			Reason:  "matched local allowlist",
		}, nil
	}
	if mode == core.ApprovalAuto && r.run.Review != nil {
		return r.authorizeAuto(ctx, req)
	}
	return r.waitForHumanApproval(ctx, req, Result{})
}

func (r *RunGate) effectiveMode() core.ApprovalMode {
	if r.run.RoomModeOverride != nil {
		if override := r.run.RoomModeOverride(); override != nil && override.Valid() {
			return *override
		}
	}
	if r.run.Config.Mode.Valid() {
		return r.run.Config.Mode
	}
	return core.ApprovalAsk
}

func (r *RunGate) timeout() time.Duration {
	if r.run.Config.Timeout > 0 {
		return r.run.Config.Timeout
	}
	return defaultApprovalTimeout
}

func (r *RunGate) authorizeAuto(ctx context.Context, req Request) (Result, error) {
	review, err := r.evaluateRisk(ctx, req)
	result := Result{
		ReviewUsage:    review.usage,
		ReviewAttempts: review.attempts,
		ReviewVerdict:  review.verdict,
		ReviewReason:   review.reason,
	}
	if err != nil {
		return result, err
	}
	if !review.assessed {
		return r.waitForHumanApproval(ctx, req, result)
	}

	slog.Info(
		"auto risk review completed",
		"roomId", req.RoomID,
		"agentId", req.AgentID,
		"runId", req.RunID,
		"callId", req.CallID,
		"tool", req.ToolName,
		"verdict", review.verdict,
		"attempts", review.attempts,
	)

	switch review.verdict {
	case VerdictAllow:
		result.Outcome = OutcomeApproved
		result.Reason = review.reason
		return result, nil
	case VerdictDeny:
		result.Outcome = OutcomeRiskDenied
		result.Reason = review.reason
		return result, nil
	default:
		return r.waitForHumanApproval(ctx, req, result)
	}
}

func (r *RunGate) waitForHumanApproval(
	ctx context.Context,
	req Request,
	base Result,
) (Result, error) {
	timeout := r.timeout()
	now := time.Now().UTC()
	pending, ch, cleanup := r.gate.RegisterPending(core.PendingApproval{
		RoomID:     req.RoomID,
		RunID:      req.RunID,
		AgentID:    req.AgentID,
		CallID:     req.CallID,
		ToolName:   req.ToolName,
		Summary:    req.Summary,
		RawPreview: req.RawPreview,
		CreatedAt:  now,
		ExpiresAt:  now.Add(timeout),
	})
	defer func() {
		cleanup()
		if r.run.OnPending != nil {
			r.run.OnPending(nil)
		}
	}()

	if r.run.OnPending != nil {
		copied := pending
		r.run.OnPending(&copied)
	}

	if r.run.Emit != nil {
		copied := pending
		r.run.Emit(core.StreamEvent{
			Kind:     core.EventApprovalRequired,
			RoomID:   req.RoomID,
			RunID:    req.RunID,
			AgentID:  req.AgentID,
			Speaker:  req.Speaker,
			Turn:     req.Turn,
			CallID:   req.CallID,
			ToolName: req.ToolName,
			Text:     base.ReviewReason,
			Approval: &copied,
			At:       now,
		})
	}
	if !r.run.AsyncPromptDelivery {
		r.gate.MarkPromptDelivered(req.RoomID, req.AgentID, req.CallID)
	}

	waitStart := time.Now()
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case dec := <-ch:
		base.WaitMS = time.Since(waitStart).Milliseconds()
		if err := ctx.Err(); err != nil {
			return base, err
		}
		if dec.Approved {
			base.Outcome = OutcomeApproved
			base.Reason = "approved by user"
			return base, nil
		}
		base.Outcome = OutcomeDenied
		base.Reason = strings.TrimSpace(dec.Reason)
		if base.Reason == "" {
			base.Reason = defaultDeniedReason
		}
		return base, nil

	case <-timer.C:
		base.WaitMS = time.Since(waitStart).Milliseconds()
		base.Outcome = OutcomeTimedOut
		base.Reason = timeoutDeniedReason
		base.TimedOut = true
		return base, nil

	case <-ctx.Done():
		base.WaitMS = time.Since(waitStart).Milliseconds()
		return base, ctx.Err()
	}
}

// ScheduleAuthorizer 为无人值守定时任务与只读子查询提供非交互式审批策略，绝不阻塞在人工确认。
type ScheduleAuthorizer struct {
	policy    core.ScheduleApprovalPolicy
	allowlist []string
}

// NewScheduleAuthorizer 构造按 readonly / allowlist / bypass 执行的无阻塞审批器。
func NewScheduleAuthorizer(
	policy core.ScheduleApprovalPolicy,
	allowlist []string,
) *ScheduleAuthorizer {
	if !policy.Valid() {
		policy = core.ScheduleReadOnly
	}
	return &ScheduleAuthorizer{
		policy:    policy,
		allowlist: allowlist,
	}
}

// Authorize 按定时任务策略立即放行或拒绝工具调用。
func (a *ScheduleAuthorizer) Authorize(ctx context.Context, req Request) (Result, error) {
	if err := ctx.Err(); err != nil {
		return Result{}, err
	}
	switch a.policy {
	case core.ScheduleBypass:
		return Result{
			Outcome: OutcomeApproved,
			Reason:  "schedule bypass policy",
		}, nil
	case core.ScheduleAllowlist:
		if MatchesAllowlist(a.allowlist, req) {
			return Result{
				Outcome: OutcomeAllowlist,
				Reason:  "matched schedule allowlist",
			}, nil
		}
		return Result{
			Outcome: OutcomeDenied,
			Reason:  "denied by schedule allowlist policy",
		}, nil
	default:
		return Result{
			Outcome: OutcomeDenied,
			Reason:  "denied by schedule readonly policy",
		}, nil
	}
}

// MatchesAllowlist 在 ask/auto 之前按本地可信工具名、通配符或安全前缀规则匹配放行。
// 支持精确工具名、path.Match 通配符，以及 "shell:<prefix>" 形式的单条无串接命令前缀。
func MatchesAllowlist(rules []string, req Request) bool {
	if len(rules) == 0 || req.ToolName == "" {
		return false
	}
	shellLine := ""
	shellLoaded := false

	for _, raw := range rules {
		rule := strings.TrimSpace(raw)
		if rule == "" {
			continue
		}
		if rule == req.ToolName {
			return true
		}
		if matched, err := path.Match(rule, req.ToolName); err == nil && matched {
			return true
		}
		toolPrefix := req.ToolName + ":"
		if !strings.HasPrefix(rule, toolPrefix) {
			continue
		}
		expected := strings.TrimSpace(rule[len(toolPrefix):])
		if expected == "" {
			continue
		}
		if !shellLoaded {
			shellLine = extractActionLine(req.RawArgs, req.RawPreview)
			shellLoaded = true
		}
		if matchesSafePrefix(shellLine, expected) {
			return true
		}
	}
	return false
}

func extractActionLine(rawArgs json.RawMessage, fallback string) string {
	if len(rawArgs) > 0 {
		var payload struct {
			Action string `json:"command"`
			Script string `json:"script"`
			Input  string `json:"input"`
		}
		if json.Unmarshal(rawArgs, &payload) == nil {
			for _, candidate := range []string{payload.Action, payload.Script, payload.Input} {
				if trimmed := strings.TrimSpace(candidate); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return strings.TrimSpace(fallback)
}

// matchesSafePrefix 仅在单条文本无 Shell 串接/重定向元字符时按词边界匹配前缀，阻断前缀注入逃逸。
func matchesSafePrefix(line, prefix string) bool {
	if line == "" || prefix == "" {
		return false
	}
	if strings.ContainsAny(line, "&|;`$><\r\n") {
		return false
	}
	if line == prefix {
		return true
	}
	return strings.HasPrefix(line, prefix+" ") || strings.HasPrefix(line, prefix+"\t")
}

func notFoundApprovalError(roomID, agentID, callID, shortID string) error {
	return core.NewError(
		core.ErrNotFound,
		"当前没有匹配的待确认审批项（可能已处理或已超时）。",
		fmt.Errorf(
			"pending approval not found (room=%q agent=%q call=%q short=%q)",
			roomID,
			agentID,
			callID,
			shortID,
		),
	)
}

func undeliveredApprovalError(roomID, shortID string) error {
	return core.NewError(
		core.ErrBusy,
		"审批提示尚未送达，请待收到确认消息后再回复。",
		fmt.Errorf(
			"pending approval in room %q (short=%q) has not been delivered yet",
			roomID,
			shortID,
		),
	)
}
