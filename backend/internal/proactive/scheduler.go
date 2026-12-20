package proactive

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/config"
	"praxis/internal/platform"
)

const (
	// stateKeyLastUserChatAt 记录主人最近一次发消息的 RFC3339 时间戳。
	stateKeyLastUserChatAt = "last_user_chat_at"
	// stateKeyLastHeartbeatAt 记录最近一次实际推送主动关怀消息的 RFC3339 时间戳。
	stateKeyLastHeartbeatAt = "last_heartbeat_at"

	stateKeyHeartbeatDay   = "heartbeat_count_day"
	stateKeyHeartbeatCount = "heartbeat_count_value"

	maxScheduleNameLen      = 80
	maxSchedulePromptLen    = 4000
	idleSleepDuration       = 5 * time.Minute
	maxConcurrentJobs       = 4
	defaultHeartbeatMinutes = 60
)

// CreateInput 描述创建一次性提醒或 5 段 Cron 周期任务的入参。
type CreateInput struct {
	Name           string
	Kind           core.ScheduleKind
	CronExpr       string
	RunAt          string // RFC3339 或 "YYYY-MM-DD HH:MM"
	Delay          string // 相对时长如 "30m" / "2h"
	Timezone       string
	Prompt         string
	AgentID        string
	TargetRoomID   string
	ApprovalPolicy core.ScheduleApprovalPolicy
}

// HeartbeatInfo 汇总通过空闲、冷却、免打扰与日上限校验后准备投递至 c2c-main 的心跳上下文。
type HeartbeatInfo struct {
	Now            time.Time
	LastUserChatAt time.Time
	MinIdle        time.Duration
	Upcoming       []core.Schedule
}

// Store 是调度器消费的最小持久化接口（由 *sqlite.Database 直接实现）。
type Store interface {
	CreateSchedule(ctx context.Context, s core.Schedule) error
	GetSchedule(ctx context.Context, idOrName string) (core.Schedule, error)
	ListSchedules(ctx context.Context) ([]core.Schedule, error)
	NextDueSchedule(ctx context.Context) (core.Schedule, error)
	UpdateScheduleEnabled(ctx context.Context, id string, enabled bool, nextRunAt time.Time) error
	AdvanceSchedule(
		ctx context.Context,
		id string,
		enabled bool,
		nextRunAt time.Time,
		lastRunAt time.Time,
		status string,
	) error
	MarkScheduleStatus(ctx context.Context, id, status string) error
	DeleteSchedule(ctx context.Context, idOrName string) (core.Schedule, error)
	GetState(ctx context.Context, key string) (string, bool, error)
	SetState(ctx context.Context, key, value string) error
	SetStates(ctx context.Context, pairs map[string]string) error
}

// Dependencies 定义定时调度与主动关怀心跳所需的只读依赖与分发回调。
type Dependencies struct {
	Store        Store
	Config       *config.Holder
	RunScheduled func(ctx context.Context, job core.Schedule) error
	RunHeartbeat func(ctx context.Context, info HeartbeatInfo) (sent bool, err error)
}

// Scheduler 统一驱动持久化定时任务调度与默认开启的主动关怀心跳循环。
type Scheduler struct {
	deps   Dependencies
	wakeCh chan struct{}
}

// NewScheduler 构造主动触达与定时任务调度器。
func NewScheduler(deps Dependencies) *Scheduler {
	return &Scheduler{
		deps:   deps,
		wakeCh: make(chan struct{}, 1),
	}
}

// Run 并行运行定时调度循环与主动关怀心跳循环，直到 ctx 取消并排空在途任务后返回。
func (s *Scheduler) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	wg.Go(func() { s.runScheduleLoop(ctx) })
	wg.Go(func() { s.runHeartbeatLoop(ctx) })
	wg.Wait()
	return nil
}

// Create 校验并持久化新定时任务，同时立即唤醒调度循环重算最近触发点。
func (s *Scheduler) Create(ctx context.Context, input CreateInput) (core.Schedule, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > maxScheduleNameLen {
		return core.Schedule{}, core.NewError(
			core.ErrInvalidInput,
			"定时任务名称长度须在 1~80 字符之间。",
			errors.New("schedule name must be 1..80 characters"),
		)
	}
	prompt := strings.TrimSpace(input.Prompt)
	if prompt == "" || len(prompt) > maxSchedulePromptLen {
		return core.Schedule{}, core.NewError(
			core.ErrInvalidInput,
			"定时任务内容不能为空且不能超过长度上限。",
			errors.New("schedule prompt must be non-empty and within limit"),
		)
	}

	cfg := s.proactiveConfig()
	tzName, loc, err := resolveScheduleTimezone(input.Timezone, cfg.Timezone, cfg.Location)
	if err != nil {
		return core.Schedule{}, err
	}

	now := time.Now()
	kind := core.ScheduleKind(strings.ToLower(strings.TrimSpace(string(input.Kind))))
	var (
		cronExpr  string
		runAt     time.Time
		nextRunAt time.Time
	)

	switch kind {
	case core.ScheduleOnce:
		target, err := resolveOnceTime(now, loc, input.RunAt, input.Delay)
		if err != nil {
			return core.Schedule{}, core.NewError(
				core.ErrInvalidInput,
				"一次性提醒的目标时间格式无效或早于当前时间。",
				err,
			)
		}
		runAt = target.UTC()
		nextRunAt = runAt

	case core.ScheduleCron:
		cronExpr = strings.TrimSpace(input.CronExpr)
		spec, err := parseCron(cronExpr)
		if err != nil {
			return core.Schedule{}, core.NewError(
				core.ErrInvalidInput,
				"Cron 表达式格式非法，须为标准 5 段表达式。",
				err,
			)
		}
		next, ok := spec.nextAfter(now.In(loc))
		if !ok {
			return core.Schedule{}, core.NewError(
				core.ErrInvalidInput,
				"该 Cron 表达式在可调度范围内无未来触发时间。",
				errors.New("cron expression has no future trigger time"),
			)
		}
		nextRunAt = next.UTC()

	default:
		return core.Schedule{}, core.NewError(
			core.ErrInvalidInput,
			"定时任务类型仅支持 once 或 cron。",
			fmt.Errorf("invalid schedule kind %q", input.Kind),
		)
	}

	agentID := strings.TrimSpace(input.AgentID)
	if agentID == "" {
		agentID = core.AgentPrimaryID
	}
	targetRoomID := strings.TrimSpace(input.TargetRoomID)
	if targetRoomID == "" {
		targetRoomID = core.DefaultC2CRoomID
	}
	policy := input.ApprovalPolicy
	if policy == "" {
		policy = cfg.DefaultSchedulePolicy
	}
	if !policy.Valid() {
		return core.Schedule{}, core.NewError(
			core.ErrInvalidInput,
			"定时任务审批策略仅支持 readonly、allowlist 或 bypass。",
			fmt.Errorf("invalid schedule approval policy %q", policy),
		)
	}

	utcNow := now.UTC()
	sched := core.Schedule{
		ID:             platform.NewScheduleID(),
		Name:           name,
		Kind:           kind,
		CronExpr:       cronExpr,
		RunAt:          runAt,
		Timezone:       tzName,
		Prompt:         prompt,
		AgentID:        agentID,
		TargetRoomID:   targetRoomID,
		ApprovalPolicy: policy,
		Enabled:        true,
		NextRunAt:      nextRunAt,
		CreatedAt:      utcNow,
		UpdatedAt:      utcNow,
	}
	if err := s.deps.Store.CreateSchedule(ctx, sched); err != nil {
		return core.Schedule{}, err
	}
	s.wake()
	return sched, nil
}

// List 返回所有持久化定时任务。
func (s *Scheduler) List(ctx context.Context) ([]core.Schedule, error) {
	return s.deps.Store.ListSchedules(ctx)
}

// Delete 按 ID 或名称永久删除定时任务并唤醒调度循环。
func (s *Scheduler) Delete(ctx context.Context, idOrName string) (core.Schedule, error) {
	target := strings.TrimSpace(idOrName)
	if target == "" {
		return core.Schedule{}, core.NewError(
			core.ErrInvalidInput,
			"请提供要删除的定时任务 ID 或名称。",
			errors.New("schedule id or name is required"),
		)
	}
	deleted, err := s.deps.Store.DeleteSchedule(ctx, target)
	if err != nil {
		return core.Schedule{}, err
	}
	s.wake()
	return deleted, nil
}

// Toggle 切换定时任务的启用或暂停状态，重新启用时按当前时间重算下次触发时间。
func (s *Scheduler) Toggle(
	ctx context.Context,
	idOrName string,
	enabled bool,
) (core.Schedule, error) {
	target := strings.TrimSpace(idOrName)
	if target == "" {
		return core.Schedule{}, core.NewError(
			core.ErrInvalidInput,
			"请提供要切换状态的定时任务 ID 或名称。",
			errors.New("schedule id or name is required"),
		)
	}
	item, err := s.deps.Store.GetSchedule(ctx, target)
	if err != nil {
		return core.Schedule{}, err
	}

	var nextRun time.Time
	if enabled {
		now := time.Now()
		switch item.Kind {
		case core.ScheduleOnce:
			if !item.RunAt.After(now) {
				return core.Schedule{}, core.NewError(
					core.ErrInvalidInput,
					"该一次性提醒的目标时间已过，无法重新启用，请创建新提醒。",
					errors.New("cannot re-enable expired once schedule"),
				)
			}
			nextRun = item.RunAt.UTC()
		case core.ScheduleCron:
			spec, parseErr := parseCron(item.CronExpr)
			if parseErr != nil {
				return core.Schedule{}, core.NewError(
					core.ErrInvalidInput,
					"该定时任务的 Cron 表达式无效，无法重新启用。",
					parseErr,
				)
			}
			loc := s.loadLocation(item.Timezone)
			next, ok := spec.nextAfter(now.In(loc))
			if !ok {
				return core.Schedule{}, core.NewError(
					core.ErrInvalidInput,
					"该 Cron 表达式无未来触发时间。",
					errors.New("cron expression has no future trigger time"),
				)
			}
			nextRun = next.UTC()
		}
	}

	if err := s.deps.Store.UpdateScheduleEnabled(ctx, item.ID, enabled, nextRun); err != nil {
		return core.Schedule{}, err
	}
	item.Enabled = enabled
	item.NextRunAt = nextRun
	item.UpdatedAt = time.Now().UTC()
	s.wake()
	return item, nil
}

// RecordUserChat 记录主人最近一次主动对话时间戳至 daemon_state，供心跳空闲门槛判断。
func (s *Scheduler) RecordUserChat(ctx context.Context, at time.Time) error {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	return s.deps.Store.SetState(ctx, stateKeyLastUserChatAt, at.UTC().Format(time.RFC3339))
}

func (s *Scheduler) wake() {
	select {
	case s.wakeCh <- struct{}{}:
	default:
	}
}

func (s *Scheduler) runScheduleLoop(ctx context.Context) {
	sem := make(chan struct{}, maxConcurrentJobs)
	var jobWG sync.WaitGroup
	defer jobWG.Wait()

	for {
		if ctx.Err() != nil {
			return
		}
		next, err := s.deps.Store.NextDueSchedule(ctx)
		if err != nil {
			if !errors.Is(err, core.ErrNotFound) && ctx.Err() == nil {
				slog.Warn("check next due schedule failed", "error", err)
			}
			if !s.sleepOrWake(ctx, idleSleepDuration) {
				return
			}
			continue
		}

		wait := time.Until(next.NextRunAt)
		if wait > 0 {
			if wait > idleSleepDuration {
				wait = idleSleepDuration
			}
			if !s.sleepOrWake(ctx, wait) {
				return
			}
			continue
		}

		s.fireSchedule(ctx, next, sem, &jobWG)
	}
}

func (s *Scheduler) fireSchedule(
	ctx context.Context,
	item core.Schedule,
	sem chan struct{},
	jobWG *sync.WaitGroup,
) {
	now := time.Now().UTC()
	cfg := s.proactiveConfig()

	// 长时间离线后跳过已超过 missedOnceTTL 的陈旧一次性提醒，避免补发过时旧闹钟。
	if item.Kind == core.ScheduleOnce && cfg.MissedOnceTTL > 0 && now.Sub(item.NextRunAt) > cfg.MissedOnceTTL {
		if err := s.deps.Store.AdvanceSchedule(
			ctx,
			item.ID,
			false,
			time.Time{},
			now,
			"missed_expired",
		); err != nil && ctx.Err() == nil {
			slog.Warn("expire missed once schedule failed", "id", item.ID, "name", item.Name, "error", err)
		} else {
			slog.Info(
				"skipped stale missed once schedule",
				"id", item.ID,
				"name", item.Name,
				"overdue", now.Sub(item.NextRunAt).String(),
			)
		}
		return
	}

	nextEnabled := false
	var nextRun time.Time
	if item.Kind == core.ScheduleCron {
		loc := s.loadLocation(item.Timezone)
		if spec, err := parseCron(item.CronExpr); err == nil {
			if next, ok := spec.nextAfter(now.In(loc)); ok {
				nextEnabled = true
				nextRun = next.UTC()
			}
		} else {
			slog.Warn("disabling schedule with invalid cron", "id", item.ID, "name", item.Name, "error", err)
		}
	}

	// 先在 SQLite 原子推进触发游标再异步执行，防止崩溃或长耗时任务导致重复触发。
	if err := s.deps.Store.AdvanceSchedule(
		ctx,
		item.ID,
		nextEnabled,
		nextRun,
		now,
		"running",
	); err != nil {
		if ctx.Err() == nil {
			slog.Warn("advance schedule failed", "id", item.ID, "name", item.Name, "error", err)
		}
		return
	}

	if s.deps.RunScheduled == nil {
		return
	}

	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return
	}

	job := item
	job.Enabled = nextEnabled
	job.NextRunAt = nextRun
	job.LastRunAt = now

	jobWG.Go(func() {
		defer func() { <-sem }()
		status := "ok"
		if err := s.deps.RunScheduled(ctx, job); err != nil {
			if ctx.Err() != nil {
				status = "interrupted"
			} else {
				status = "failed"
				slog.Warn("scheduled job execution failed", "id", job.ID, "name", job.Name, "error", err)
			}
		}
		if err := s.deps.Store.MarkScheduleStatus(context.Background(), job.ID, status); err != nil {
			slog.Warn("mark schedule status failed", "id", job.ID, "error", err)
		}
	})
}

func (s *Scheduler) runHeartbeatLoop(ctx context.Context) {
	for {
		interval := s.heartbeatInterval()
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			s.tryHeartbeat(ctx)
		}
	}
}

func (s *Scheduler) heartbeatInterval() time.Duration {
	minutes := s.proactiveConfig().Heartbeat.IntervalMinutes
	if minutes <= 0 {
		minutes = defaultHeartbeatMinutes
	}
	return time.Duration(minutes) * time.Minute
}

func (s *Scheduler) tryHeartbeat(ctx context.Context) {
	cfg := s.proactiveConfig()
	hb := cfg.Heartbeat
	if !hb.Enabled || s.deps.RunHeartbeat == nil {
		return
	}

	loc := cfg.Location
	if loc == nil {
		loc = time.Local
	}
	now := time.Now().In(loc)
	if inQuietHours(now, hb.QuietHours) {
		return
	}

	// 门槛 1：距离主人上次主动聊天必须达到 minIdleMinutes。
	lastChat, ok := s.readTimestampState(ctx, stateKeyLastUserChatAt)
	if !ok {
		return
	}
	minIdle := time.Duration(hb.MinIdleMinutes) * time.Minute
	if now.Sub(lastChat) < minIdle {
		return
	}

	// 门槛 2：距离上次成功主动关怀必须达到 cooldownMinutes，防止连续骚扰。
	cooldown := time.Duration(hb.CooldownMinutes) * time.Minute
	if lastHB, hasHB := s.readTimestampState(ctx, stateKeyLastHeartbeatAt); hasHB {
		if now.Sub(lastHB) < cooldown {
			return
		}
	}

	// 门槛 3：当日主动关怀推送次数未达 maxPerDay 上限。
	today := now.Format("2006-01-02")
	count := s.dailyHeartbeatCount(ctx, today)
	if hb.MaxPerDay > 0 && count >= hb.MaxPerDay {
		return
	}

	upcoming, _ := s.deps.Store.ListSchedules(ctx)
	sent, err := s.deps.RunHeartbeat(ctx, HeartbeatInfo{
		Now:            now,
		LastUserChatAt: lastChat,
		MinIdle:        minIdle,
		Upcoming:       upcoming,
	})
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("proactive heartbeat dispatch failed", "error", err)
		}
		return
	}
	if !sent {
		return
	}

	// 仅在真正发出关怀消息后，于单事务内原子更新 last_heartbeat_at 与当日计数。
	if err := s.deps.Store.SetStates(context.Background(), map[string]string{
		stateKeyLastHeartbeatAt: now.UTC().Format(time.RFC3339),
		stateKeyHeartbeatDay:    today,
		stateKeyHeartbeatCount:  strconv.Itoa(count + 1),
	}); err != nil {
		slog.Warn("persist heartbeat daemon_state failed", "error", err)
	}
}

func (s *Scheduler) readTimestampState(ctx context.Context, key string) (time.Time, bool) {
	raw, ok, err := s.deps.Store.GetState(ctx, key)
	if err != nil || !ok || raw == "" {
		return time.Time{}, false
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return time.Time{}, false
	}
	return parsed, true
}

func (s *Scheduler) dailyHeartbeatCount(ctx context.Context, today string) int {
	day, ok, err := s.deps.Store.GetState(ctx, stateKeyHeartbeatDay)
	if err != nil || !ok || day != today {
		return 0
	}
	raw, ok, err := s.deps.Store.GetState(ctx, stateKeyHeartbeatCount)
	if err != nil || !ok {
		return 0
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (s *Scheduler) sleepOrWake(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-s.wakeCh:
		return true
	case <-timer.C:
		return true
	}
}

func (s *Scheduler) proactiveConfig() config.ProactiveConfig {
	if s.deps.Config != nil {
		if snap := s.deps.Config.Get(); snap != nil {
			return snap.Proactive
		}
	}
	return config.ProactiveConfig{
		Timezone:              "Local",
		Location:              time.Local,
		MissedOnceTTL:         30 * time.Minute,
		DefaultSchedulePolicy: core.ScheduleReadOnly,
		Heartbeat: config.HeartbeatConfig{
			Enabled:         true,
			IntervalMinutes: defaultHeartbeatMinutes,
			MinIdleMinutes:  180,
			CooldownMinutes: 180,
			QuietHours:      "23:00-08:30",
			MaxPerDay:       3,
		},
	}
}

func (s *Scheduler) loadLocation(tz string) *time.Location {
	if tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	if loc := s.proactiveConfig().Location; loc != nil {
		return loc
	}
	return time.Local
}

// resolveScheduleTimezone 解析定时任务时区；未显式指定时回落为配置默认时区，再回落为本地时区。
func resolveScheduleTimezone(
	rawTZ string,
	defaultTZ string,
	defaultLoc *time.Location,
) (string, *time.Location, error) {
	tzName := strings.TrimSpace(rawTZ)
	if tzName == "" {
		tzName = defaultTZ
		if tzName == "" {
			tzName = "Local"
		}
		loc := defaultLoc
		if loc == nil {
			loc = time.Local
		}
		return tzName, loc, nil
	}
	loc, err := time.LoadLocation(tzName)
	if err != nil {
		return "", nil, core.NewError(
			core.ErrInvalidInput,
			fmt.Sprintf("无效的时区名称 %q。", tzName),
			fmt.Errorf("invalid timezone %q: %w", tzName, err),
		)
	}
	return tzName, loc, nil
}

func resolveOnceTime(
	now time.Time,
	loc *time.Location,
	rawRunAt string,
	rawDelay string,
) (time.Time, error) {
	rawRunAt = strings.TrimSpace(rawRunAt)
	rawDelay = strings.TrimSpace(rawDelay)
	if rawDelay != "" {
		d, err := time.ParseDuration(rawDelay)
		if err != nil || d < 10*time.Second {
			return time.Time{}, errors.New("delay must be a valid duration >= 10s (e.g. '30m', '2h')")
		}
		return now.Add(d), nil
	}
	if rawRunAt == "" {
		return time.Time{}, errors.New("once schedule requires either runAt or delay")
	}
	if t, err := time.Parse(time.RFC3339, rawRunAt); err == nil {
		if !t.After(now) {
			return time.Time{}, errors.New("runAt must be in the future")
		}
		return t, nil
	}
	for _, layout := range []string{"2006-01-02 15:04:05", "2006-01-02 15:04"} {
		if t, err := time.ParseInLocation(layout, rawRunAt, loc); err == nil {
			if !t.After(now) {
				return time.Time{}, errors.New("runAt must be in the future")
			}
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("unsupported runAt format %q; use RFC3339 or 'YYYY-MM-DD HH:MM'", rawRunAt)
}
