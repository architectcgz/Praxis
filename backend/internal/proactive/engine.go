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
	"praxis/internal/storage/sqlite"
)

const (
	// StateKeyLastUserChatAt 记录主人最近一次发消息的 RFC3339 时间戳，用于主动关怀静默间隔判断。
	StateKeyLastUserChatAt = "last_user_chat_at"
	stateKeyHeartbeatDay   = "heartbeat_count_day"
	stateKeyHeartbeatCount = "heartbeat_count_value"
	maxScheduleNameLen     = 80
	maxSchedulePromptLen   = 4000
	idleSleepDuration      = 5 * time.Minute
)

// Schedule 描述对外可见的定时提醒或周期任务。
type Schedule struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	CronExpr   string    `json:"cronExpr,omitempty"`
	RunAt      time.Time `json:"runAt,omitzero"`
	Timezone   string    `json:"timezone"`
	Prompt     string    `json:"prompt"`
	Enabled    bool      `json:"enabled"`
	NextRunAt  time.Time `json:"nextRunAt,omitzero"`
	LastRunAt  time.Time `json:"lastRunAt,omitzero"`
	LastStatus string    `json:"lastStatus,omitempty"`
}

// CreateInput 描述创建一次性提醒或周期任务的入参。
type CreateInput struct {
	Name     string
	Kind     string // "once" or "cron"
	CronExpr string
	RunAt    string // RFC3339 timestamp for kind=once
	Delay    string // Go duration like "30m" / "2h" for kind=once
	Timezone string
	Prompt   string
}

// Store 是主动触达引擎消费的最小 SQLite 读写接口。
type Store interface {
	CreateSchedule(ctx context.Context, rec sqlite.ScheduleRecord) error
	ListSchedules(ctx context.Context) ([]sqlite.ScheduleRecord, error)
	NextDueSchedule(ctx context.Context) (sqlite.ScheduleRecord, error)
	AdvanceSchedule(ctx context.Context, id string, enabled bool, nextRunAt, lastRunAt time.Time, status string) error
	MarkScheduleStatus(ctx context.Context, id, status string) error
	DeleteSchedule(ctx context.Context, idOrName string) (sqlite.ScheduleRecord, error)
	GetDaemonState(ctx context.Context, key string) (string, bool, error)
	SetDaemonState(ctx context.Context, key, value string) error
}

// Dependencies 定义主动触达引擎的只读依赖与执行回调。
type Dependencies struct {
	Store        Store
	Config       config.ProactiveConfig
	RunScheduled func(ctx context.Context, job Schedule) error
	RunHeartbeat func(ctx context.Context) (sent bool, err error)
}

// Engine 统一管理定时提醒/周期调度循环与适度主动关怀心跳循环。
type Engine struct {
	deps   Dependencies
	wakeCh chan struct{}
}

// NewEngine 构造主动触达引擎。
func NewEngine(deps Dependencies) *Engine {
	return &Engine{
		deps:   deps,
		wakeCh: make(chan struct{}, 1),
	}
}

// Run 并行运行定时任务调度与主动关怀心跳循环，直至 ctx 取消后全部收尾退出。
func (e *Engine) Run(ctx context.Context) error {
	var wg sync.WaitGroup
	wg.Go(func() { e.runScheduler(ctx) })
	if e.deps.Config.Heartbeat.Enabled && e.deps.RunHeartbeat != nil {
		wg.Go(func() { e.runHeartbeat(ctx) })
	}
	wg.Wait()
	return nil
}

// Create 校验并持久化新定时任务，同时立即唤醒调度器重算下次触发时间。
func (e *Engine) Create(ctx context.Context, input CreateInput) (Schedule, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" || len(name) > maxScheduleNameLen {
		return Schedule{}, core.NewError(
			core.ErrInvalidValue,
			map[string]any{core.ErrParamField: "name", core.ErrParamReason: "invalid"},
			errors.New("schedule name must be 1..80 characters"),
		)
	}
	prompt := strings.TrimSpace(input.Prompt)
	if prompt == "" || len(prompt) > maxSchedulePromptLen {
		return Schedule{}, core.NewError(
			core.ErrInvalidValue,
			map[string]any{core.ErrParamField: "prompt", core.ErrParamReason: "invalid"},
			errors.New("schedule prompt must be non-empty and within limit"),
		)
	}

	tzName := strings.TrimSpace(input.Timezone)
	loc := e.deps.Config.Location
	if loc == nil {
		loc = time.Local
	}
	if tzName == "" {
		tzName = e.deps.Config.Timezone
		if tzName == "" {
			tzName = "Local"
		}
	} else {
		loaded, err := time.LoadLocation(tzName)
		if err != nil {
			return Schedule{}, core.NewError(
				core.ErrInvalidValue,
				map[string]any{core.ErrParamField: "timezone", core.ErrParamReason: "invalid"},
				fmt.Errorf("invalid timezone %q: %w", tzName, err),
			)
		}
		loc = loaded
	}

	now := time.Now()
	kind := strings.ToLower(strings.TrimSpace(input.Kind))
	var (
		cronExpr  string
		runAt     time.Time
		nextRunAt time.Time
	)

	switch kind {
	case "once":
		target, err := resolveOnceTime(now, loc, input.RunAt, input.Delay)
		if err != nil {
			return Schedule{}, core.NewError(
				core.ErrInvalidValue,
				map[string]any{core.ErrParamField: "runAt", core.ErrParamReason: "invalid"},
				err,
			)
		}
		runAt = target.UTC()
		nextRunAt = runAt
	case "cron":
		cronExpr = strings.TrimSpace(input.CronExpr)
		spec, err := ParseCron(cronExpr)
		if err != nil {
			return Schedule{}, core.NewError(
				core.ErrInvalidValue,
				map[string]any{core.ErrParamField: "cronExpr", core.ErrParamReason: "invalid"},
				err,
			)
		}
		next, ok := spec.Next(now.In(loc))
		if !ok {
			return Schedule{}, core.NewError(
				core.ErrInvalidValue,
				map[string]any{core.ErrParamField: "cronExpr", core.ErrParamReason: "invalid"},
				errors.New("cron expression has no future trigger time"),
			)
		}
		nextRunAt = next.UTC()
	default:
		return Schedule{}, core.NewError(
			core.ErrInvalidValue,
			map[string]any{core.ErrParamField: "kind", core.ErrParamReason: "invalid"},
			errors.New("schedule kind must be 'once' or 'cron'"),
		)
	}

	rec := sqlite.ScheduleRecord{
		ID:        platform.NewScheduleID(),
		Name:      name,
		Kind:      kind,
		CronExpr:  cronExpr,
		RunAt:     runAt,
		Timezone:  tzName,
		Prompt:    prompt,
		Enabled:   true,
		NextRunAt: nextRunAt,
		CreatedAt: now.UTC(),
		UpdatedAt: now.UTC(),
	}
	if err := e.deps.Store.CreateSchedule(ctx, rec); err != nil {
		return Schedule{}, err
	}
	e.wake()
	return toSchedule(rec), nil
}

// List 返回所有持久化定时任务。
func (e *Engine) List(ctx context.Context) ([]Schedule, error) {
	records, err := e.deps.Store.ListSchedules(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]Schedule, len(records))
	for i, rec := range records {
		result[i] = toSchedule(rec)
	}
	return result, nil
}

// Delete 按 ID 或名称删除定时任务并唤醒调度器。
func (e *Engine) Delete(ctx context.Context, idOrName string) (Schedule, error) {
	target := strings.TrimSpace(idOrName)
	if target == "" {
		return Schedule{}, core.NewError(
			core.ErrInvalidValue,
			map[string]any{core.ErrParamField: "idOrName", core.ErrParamReason: "required"},
			errors.New("schedule id or name is required"),
		)
	}
	rec, err := e.deps.Store.DeleteSchedule(ctx, target)
	if err != nil {
		return Schedule{}, err
	}
	e.wake()
	return toSchedule(rec), nil
}

func (e *Engine) wake() {
	select {
	case e.wakeCh <- struct{}{}:
	default:
	}
}

func (e *Engine) runScheduler(ctx context.Context) {
	for {
		if ctx.Err() != nil {
			return
		}
		next, err := e.deps.Store.NextDueSchedule(ctx)
		if err != nil {
			if !errors.Is(err, core.ErrNotFound) && ctx.Err() == nil {
				slog.Warn("query next due schedule failed", "error", err)
			}
			if !e.sleepOrWake(ctx, idleSleepDuration) {
				return
			}
			continue
		}

		wait := time.Until(next.NextRunAt)
		if wait > 0 {
			if wait > idleSleepDuration {
				wait = idleSleepDuration
			}
			if !e.sleepOrWake(ctx, wait) {
				return
			}
			continue
		}

		e.fireSchedule(ctx, next)
	}
}

func (e *Engine) fireSchedule(ctx context.Context, rec sqlite.ScheduleRecord) {
	now := time.Now().UTC()
	nextEnabled := false
	var nextRun time.Time

	if rec.Kind == "cron" {
		loc := e.loadLocation(rec.Timezone)
		if spec, err := ParseCron(rec.CronExpr); err == nil {
			if next, ok := spec.Next(now.In(loc)); ok {
				nextEnabled = true
				nextRun = next.UTC()
			}
		} else {
			slog.Warn("disabling schedule with invalid cron expression", "id", rec.ID, "name", rec.Name, "error", err)
		}
	}

	// 先在 SQLite 原子推进触发点再执行，杜绝重启或异常引起重复刷屏。
	if err := e.deps.Store.AdvanceSchedule(ctx, rec.ID, nextEnabled, nextRun, now, "running"); err != nil {
		if ctx.Err() == nil {
			slog.Warn("advance schedule failed", "id", rec.ID, "name", rec.Name, "error", err)
		}
		return
	}

	if e.deps.RunScheduled == nil {
		return
	}
	job := toSchedule(rec)
	job.Enabled = nextEnabled
	job.NextRunAt = nextRun
	job.LastRunAt = now

	status := "ok"
	if err := e.deps.RunScheduled(ctx, job); err != nil {
		if ctx.Err() != nil {
			return
		}
		status = "failed"
		slog.Warn("scheduled task execution failed", "id", rec.ID, "name", rec.Name, "error", err)
	}
	if markErr := e.deps.Store.MarkScheduleStatus(context.Background(), rec.ID, status); markErr != nil {
		slog.Warn("update schedule final status failed", "id", rec.ID, "error", markErr)
	}
}

func (e *Engine) runHeartbeat(ctx context.Context) {
	interval := time.Duration(e.deps.Config.Heartbeat.IntervalMinutes) * time.Minute
	if interval <= 0 {
		interval = time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			e.tryHeartbeat(ctx)
		}
	}
}

func (e *Engine) tryHeartbeat(ctx context.Context) {
	hb := e.deps.Config.Heartbeat
	loc := e.deps.Config.Location
	if loc == nil {
		loc = time.Local
	}
	now := time.Now().In(loc)
	if InQuietHours(now, hb.QuietHours) {
		return
	}

	// 核验距离主人上次主动对话的静默间隔。
	lastStr, ok, err := e.deps.Store.GetDaemonState(ctx, StateKeyLastUserChatAt)
	if err != nil || !ok || lastStr == "" {
		return
	}
	lastChat, err := time.Parse(time.RFC3339, lastStr)
	if err != nil {
		return
	}
	if time.Since(lastChat) < time.Duration(hb.MinIdleMinutes)*time.Minute {
		return
	}

	today := now.Format("2006-01-02")
	count := e.dailyHeartbeatCount(ctx, today)
	if count >= hb.MaxPerDay {
		return
	}

	sent, err := e.deps.RunHeartbeat(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("proactive heartbeat failed", "error", err)
		}
		return
	}
	if sent {
		_ = e.deps.Store.SetDaemonState(context.Background(), stateKeyHeartbeatDay, today)
		_ = e.deps.Store.SetDaemonState(context.Background(), stateKeyHeartbeatCount, strconv.Itoa(count+1))
	}
}

func (e *Engine) dailyHeartbeatCount(ctx context.Context, today string) int {
	day, ok, err := e.deps.Store.GetDaemonState(ctx, stateKeyHeartbeatDay)
	if err != nil || !ok || day != today {
		return 0
	}
	rawCount, ok, err := e.deps.Store.GetDaemonState(ctx, stateKeyHeartbeatCount)
	if err != nil || !ok {
		return 0
	}
	n, err := strconv.Atoi(rawCount)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func (e *Engine) sleepOrWake(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-e.wakeCh:
		return true
	case <-timer.C:
		return true
	}
}

func (e *Engine) loadLocation(tz string) *time.Location {
	if tz != "" {
		if loc, err := time.LoadLocation(tz); err == nil {
			return loc
		}
	}
	if e.deps.Config.Location != nil {
		return e.deps.Config.Location
	}
	return time.Local
}

func resolveOnceTime(now time.Time, loc *time.Location, rawRunAt, rawDelay string) (time.Time, error) {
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
		return time.Time{}, errors.New("once schedule requires either runAt (RFC3339 or YYYY-MM-DD HH:MM) or delay")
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

func toSchedule(rec sqlite.ScheduleRecord) Schedule {
	return Schedule{
		ID:         rec.ID,
		Name:       rec.Name,
		Kind:       rec.Kind,
		CronExpr:   rec.CronExpr,
		RunAt:      rec.RunAt,
		Timezone:   rec.Timezone,
		Prompt:     rec.Prompt,
		Enabled:    rec.Enabled,
		NextRunAt:  rec.NextRunAt,
		LastRunAt:  rec.LastRunAt,
		LastStatus: rec.LastStatus,
	}
}
