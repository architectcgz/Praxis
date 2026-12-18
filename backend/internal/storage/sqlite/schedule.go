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

// ScheduleRecord 表示持久化在 SQLite 中的单条定时提醒或周期任务记录。
type ScheduleRecord struct {
	ID         string
	Name       string
	Kind       string
	CronExpr   string
	RunAt      time.Time
	Timezone   string
	Prompt     string
	Enabled    bool
	NextRunAt  time.Time
	LastRunAt  time.Time
	LastStatus string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// CreateSchedule 插入一条新的定时任务记录；名称冲突时返回 request.conflict。
func (d *Database) CreateSchedule(ctx context.Context, rec ScheduleRecord) error {
	enabled := 0
	if rec.Enabled {
		enabled = 1
	}
	_, err := d.db.ExecContext(
		ctx,
		`INSERT INTO schedules (
			id, name, kind, cron_expr, run_at, timezone, prompt,
			enabled, next_run_at, last_run_at, last_status, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.ID,
		rec.Name,
		rec.Kind,
		rec.CronExpr,
		timeToNano(rec.RunAt),
		rec.Timezone,
		rec.Prompt,
		enabled,
		timeToNano(rec.NextRunAt),
		timeToNano(rec.LastRunAt),
		rec.LastStatus,
		rec.CreatedAt.UTC().UnixNano(),
		rec.UpdatedAt.UTC().UnixNano(),
	)
	if err != nil {
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_UNIQUE) {
			return core.NewError(
				core.ErrConflict,
				map[string]any{
					core.ErrParamResource: "schedule",
					core.ErrParamReason:   "already_exists",
				},
				err,
			)
		}
		return d.mapDBError(ctx, "insert schedule", err)
	}
	return nil
}

// ListSchedules 按启用优先、下次触发时间升序返回全部定时任务。
func (d *Database) ListSchedules(ctx context.Context) (list []ScheduleRecord, retErr error) {
	rows, err := d.db.QueryContext(
		ctx,
		`SELECT id, name, kind, cron_expr, run_at, timezone, prompt,
		        enabled, next_run_at, last_run_at, last_status, created_at, updated_at
		FROM schedules
		ORDER BY enabled DESC, next_run_at ASC, id ASC`,
	)
	if err != nil {
		return nil, d.mapDBError(ctx, "list schedules", err)
	}
	defer closeRows(ctx, d.dbPath, "close schedule rows", rows, &retErr)

	for rows.Next() {
		item, err := d.scanSchedule(ctx, rows)
		if err != nil {
			return nil, err
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, d.mapDBError(ctx, "iterate schedules", err)
	}
	return list, nil
}

// NextDueSchedule 返回最早待触发的启用定时任务；无启用任务时返回 generic.not_found。
func (d *Database) NextDueSchedule(ctx context.Context) (ScheduleRecord, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, name, kind, cron_expr, run_at, timezone, prompt,
		        enabled, next_run_at, last_run_at, last_status, created_at, updated_at
		FROM schedules
		WHERE enabled = 1 AND next_run_at > 0
		ORDER BY next_run_at ASC, id ASC
		LIMIT 1`,
	)
	return d.scanSchedule(ctx, row)
}

// AdvanceSchedule 在触发执行前原子推进下一次触发时间或停用一次性任务。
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
		return d.mapDBError(ctx, "advance schedule", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapDBError(ctx, "inspect advanced schedule rows", err)
	}
	if affected == 0 {
		return scheduleNotFoundError(sql.ErrNoRows)
	}
	return nil
}

// MarkScheduleStatus 更新定时任务最近一次执行结果状态。
func (d *Database) MarkScheduleStatus(ctx context.Context, id, status string) error {
	_, err := d.db.ExecContext(
		ctx,
		`UPDATE schedules
		SET last_status = ?, updated_at = ?
		WHERE id = ?`,
		status,
		time.Now().UTC().UnixNano(),
		id,
	)
	if err != nil {
		return d.mapDBError(ctx, "mark schedule status", err)
	}
	return nil
}

// DeleteSchedule 按 ID 或唯一名称删除定时任务，返回被删记录。
func (d *Database) DeleteSchedule(ctx context.Context, idOrName string) (ScheduleRecord, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, name, kind, cron_expr, run_at, timezone, prompt,
		        enabled, next_run_at, last_run_at, last_status, created_at, updated_at
		FROM schedules
		WHERE id = ? OR name = ?
		LIMIT 1`,
		idOrName,
		idOrName,
	)
	rec, err := d.scanSchedule(ctx, row)
	if err != nil {
		return ScheduleRecord{}, err
	}
	if _, err := d.db.ExecContext(ctx, `DELETE FROM schedules WHERE id = ?`, rec.ID); err != nil {
		return ScheduleRecord{}, d.mapDBError(ctx, "delete schedule", err)
	}
	return rec, nil
}

// GetDaemonState 读取常驻状态键值；缺失时返回 ("", false, nil)。
func (d *Database) GetDaemonState(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := d.db.QueryRowContext(ctx, `SELECT value FROM daemon_state WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, d.mapDBError(ctx, fmt.Sprintf("read daemon state %q", key), err)
	}
	return value, true, nil
}

// SetDaemonState 原子写入常驻状态键值。
func (d *Database) SetDaemonState(ctx context.Context, key, value string) error {
	_, err := d.db.ExecContext(
		ctx,
		`INSERT INTO daemon_state (key, value, updated_at)
		VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		key,
		value,
		time.Now().UTC().UnixNano(),
	)
	if err != nil {
		return d.mapDBError(ctx, fmt.Sprintf("write daemon state %q", key), err)
	}
	return nil
}

func (d *Database) scanSchedule(ctx context.Context, row rowScanner) (ScheduleRecord, error) {
	var (
		rec         ScheduleRecord
		runAtNano   int64
		enabledInt  int
		nextRunNano int64
		lastRunNano int64
		createdNano int64
		updatedNano int64
	)
	err := row.Scan(
		&rec.ID,
		&rec.Name,
		&rec.Kind,
		&rec.CronExpr,
		&runAtNano,
		&rec.Timezone,
		&rec.Prompt,
		&enabledInt,
		&nextRunNano,
		&lastRunNano,
		&rec.LastStatus,
		&createdNano,
		&updatedNano,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ScheduleRecord{}, scheduleNotFoundError(err)
		}
		return ScheduleRecord{}, d.mapDBError(ctx, "scan schedule", err)
	}
	rec.Enabled = enabledInt != 0
	rec.RunAt = nanoToTime(runAtNano)
	rec.NextRunAt = nanoToTime(nextRunNano)
	rec.LastRunAt = nanoToTime(lastRunNano)
	rec.CreatedAt = nanoToTime(createdNano)
	rec.UpdatedAt = nanoToTime(updatedNano)
	return rec, nil
}

func timeToNano(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UTC().UnixNano()
}

func nanoToTime(ns int64) time.Time {
	if ns <= 0 {
		return time.Time{}
	}
	return time.Unix(0, ns).UTC()
}

func scheduleNotFoundError(cause error) *core.Error {
	return core.NewError(
		core.ErrNotFound,
		map[string]any{core.ErrParamResource: "schedule"},
		cause,
	)
}
