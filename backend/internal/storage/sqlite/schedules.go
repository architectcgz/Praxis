package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	sqlite3 "modernc.org/sqlite/lib"

	"praxis/core"
)

// CreateSchedule 插入新的定时提醒或周期任务；启用任务名称冲突时返回 ErrInvalidInput。
func (d *Database) CreateSchedule(ctx context.Context, s core.Schedule) error {
	now := time.Now().UTC()
	createdAt := s.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := s.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = createdAt
	}
	agentID := s.AgentID
	if agentID == "" {
		agentID = core.AgentPrimaryID
	}
	targetRoomID := s.TargetRoomID
	if targetRoomID == "" {
		targetRoomID = core.DefaultC2CRoomID
	}
	policy := s.ApprovalPolicy
	if policy == "" {
		policy = core.ScheduleReadOnly
	}
	enabled := 0
	if s.Enabled {
		enabled = 1
	}

	_, err := d.db.ExecContext(
		ctx,
		`INSERT INTO schedules (
			id, name, kind, cron_expr, run_at, timezone, prompt,
			agent_id, target_room_id, approval_policy,
			enabled, next_run_at, last_run_at, last_status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		s.ID,
		s.Name,
		string(s.Kind),
		s.CronExpr,
		timeToNano(s.RunAt),
		s.Timezone,
		s.Prompt,
		agentID,
		targetRoomID,
		string(policy),
		enabled,
		timeToNano(s.NextRunAt),
		timeToNano(s.LastRunAt),
		s.LastStatus,
		createdAt.UTC().UnixNano(),
		updatedAt.UTC().UnixNano(),
	)
	if err != nil {
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_UNIQUE) {
			return core.NewError(
				core.ErrInvalidInput,
				fmt.Sprintf("已存在名为 %q 的启用定时任务。", s.Name),
				fmt.Errorf("insert schedule %q: %w", s.Name, err),
			)
		}
		return d.mapErr(ctx, "insert schedule", err)
	}
	return nil
}

// GetSchedule 按 ID 或名称查询定时任务（同名时优先返回启用项）。
func (d *Database) GetSchedule(ctx context.Context, idOrName string) (core.Schedule, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, name, kind, cron_expr, run_at, timezone, prompt,
		        agent_id, target_room_id, approval_policy,
		        enabled, next_run_at, last_run_at, last_status, created_at, updated_at
		FROM schedules
		WHERE id = ? OR name = ?
		ORDER BY CASE WHEN id = ? THEN 0 ELSE 1 END, enabled DESC, updated_at DESC
		LIMIT 1`,
		idOrName,
		idOrName,
		idOrName,
	)
	return d.scanSchedule(ctx, row)
}

// ListSchedules 按启用优先、下次触发时间升序返回全部定时任务。
func (d *Database) ListSchedules(ctx context.Context) ([]core.Schedule, error) {
	rows, err := d.db.QueryContext(
		ctx,
		`SELECT id, name, kind, cron_expr, run_at, timezone, prompt,
		        agent_id, target_room_id, approval_policy,
		        enabled, next_run_at, last_run_at, last_status, created_at, updated_at
		FROM schedules
		ORDER BY enabled DESC, next_run_at ASC, id ASC`,
	)
	if err != nil {
		return nil, d.mapErr(ctx, "list schedules", err)
	}
	defer func() { _ = rows.Close() }()

	var list []core.Schedule
	for rows.Next() {
		item, scanErr := d.scanSchedule(ctx, rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, d.mapErr(ctx, "iterate schedules", err)
	}
	return list, nil
}

// NextDueSchedule 返回最早待触发的启用定时任务；无启用任务时返回 ErrNotFound。
func (d *Database) NextDueSchedule(ctx context.Context) (core.Schedule, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, name, kind, cron_expr, run_at, timezone, prompt,
		        agent_id, target_room_id, approval_policy,
		        enabled, next_run_at, last_run_at, last_status, created_at, updated_at
		FROM schedules
		WHERE enabled = 1 AND next_run_at > 0
		ORDER BY next_run_at ASC, id ASC
		LIMIT 1`,
	)
	return d.scanSchedule(ctx, row)
}

// UpdateScheduleEnabled 切换定时任务的启用/暂停状态并同步下一次触发时间。
func (d *Database) UpdateScheduleEnabled(
	ctx context.Context,
	id string,
	enabled bool,
	nextRunAt time.Time,
) error {
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	result, err := d.db.ExecContext(
		ctx,
		`UPDATE schedules
		SET enabled = ?, next_run_at = ?, updated_at = ?
		WHERE id = ?`,
		enabledInt,
		timeToNano(nextRunAt),
		time.Now().UTC().UnixNano(),
		id,
	)
	if err != nil {
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_UNIQUE) {
			return core.NewError(
				core.ErrInvalidInput,
				"已有同名启用定时任务，无法重新启用该任务。",
				fmt.Errorf("enable schedule %q: %w", id, err),
			)
		}
		return d.mapErr(ctx, "update schedule enabled", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapErr(ctx, "inspect updated schedule rows", err)
	}
	if affected == 0 {
		return core.NewError(core.ErrNotFound, "未找到对应定时任务。", sql.ErrNoRows)
	}
	return nil
}

// AdvanceSchedule 在触发执行前原子推进下次触发时间或停用一次性任务。
func (d *Database) AdvanceSchedule(
	ctx context.Context,
	id string,
	enabled bool,
	nextRunAt time.Time,
	lastRunAt time.Time,
	status string,
) error {
	enabledInt := 0
	if enabled {
		enabledInt = 1
	}
	result, err := d.db.ExecContext(
		ctx,
		`UPDATE schedules
		SET enabled = ?, next_run_at = ?, last_run_at = ?, last_status = ?, updated_at = ?
		WHERE id = ?`,
		enabledInt,
		timeToNano(nextRunAt),
		timeToNano(lastRunAt),
		status,
		time.Now().UTC().UnixNano(),
		id,
	)
	if err != nil {
		return d.mapErr(ctx, "advance schedule", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapErr(ctx, "inspect advanced schedule rows", err)
	}
	if affected == 0 {
		return core.NewError(core.ErrNotFound, "未找到对应定时任务。", sql.ErrNoRows)
	}
	return nil
}

// MarkScheduleStatus 更新定时任务最近一次执行的终态描述。
func (d *Database) MarkScheduleStatus(ctx context.Context, id, status string) error {
	_, err := d.db.ExecContext(
		ctx,
		`UPDATE schedules SET last_status = ?, updated_at = ? WHERE id = ?`,
		status,
		time.Now().UTC().UnixNano(),
		id,
	)
	if err != nil {
		return d.mapErr(ctx, "mark schedule status", err)
	}
	return nil
}

// DeleteSchedule 按 ID 或名称删除定时任务并返回被删记录。
func (d *Database) DeleteSchedule(ctx context.Context, idOrName string) (core.Schedule, error) {
	item, err := d.GetSchedule(ctx, idOrName)
	if err != nil {
		return core.Schedule{}, err
	}
	if _, err := d.db.ExecContext(ctx, `DELETE FROM schedules WHERE id = ?`, item.ID); err != nil {
		return core.Schedule{}, d.mapErr(ctx, "delete schedule", err)
	}
	return item, nil
}

func (d *Database) scanSchedule(ctx context.Context, row rowScanner) (core.Schedule, error) {
	var (
		s          core.Schedule
		kind       string
		policy     string
		runAtNs    int64
		enabledInt int
		nextRunNs  int64
		lastRunNs  int64
		createdNs  int64
		updatedNs  int64
	)
	err := row.Scan(
		&s.ID,
		&s.Name,
		&kind,
		&s.CronExpr,
		&runAtNs,
		&s.Timezone,
		&s.Prompt,
		&s.AgentID,
		&s.TargetRoomID,
		&policy,
		&enabledInt,
		&nextRunNs,
		&lastRunNs,
		&s.LastStatus,
		&createdNs,
		&updatedNs,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.Schedule{}, core.NewError(core.ErrNotFound, "未找到对应定时任务。", err)
		}
		return core.Schedule{}, d.mapErr(ctx, "scan schedule", err)
	}
	s.Kind = core.ScheduleKind(kind)
	s.ApprovalPolicy = core.ScheduleApprovalPolicy(policy)
	s.Enabled = enabledInt != 0
	s.RunAt = nanoToTime(runAtNs)
	s.NextRunAt = nanoToTime(nextRunNs)
	s.LastRunAt = nanoToTime(lastRunNs)
	s.CreatedAt = nanoToTime(createdNs)
	s.UpdatedAt = nanoToTime(updatedNs)
	return s, nil
}
