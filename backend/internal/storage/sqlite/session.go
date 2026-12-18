package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	sqlite3 "modernc.org/sqlite/lib"

	"praxis/core"
	"praxis/internal/platform"
)

type rawSessionRow struct {
	id           any
	title        any
	workDir      any
	state        any
	approvalMode any
	createdAt    any
	updatedAt    any
}

// CreateSession 插入新主对话段元数据，不访问历史日志文件。
func (d *Database) CreateSession(ctx context.Context, value core.Session) error {
	var approvalMode any
	if value.ApprovalMode != nil {
		approvalMode = string(*value.ApprovalMode)
	}
	_, err := d.db.ExecContext(
		ctx,
		`INSERT INTO sessions (id, title, work_dir, state, approval_mode, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		value.ID,
		value.Title,
		value.WorkDir,
		string(value.State),
		approvalMode,
		value.CreatedAt.UTC().UnixNano(),
		value.UpdatedAt.UTC().UnixNano(),
	)
	if err != nil {
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_UNIQUE) {
			return sessionConflictError("already_exists", err)
		}
		return d.mapDBError(ctx, "insert session metadata", err)
	}
	return nil
}

// GetSession 按会话 ID 读取元数据；不存在时返回 generic.not_found。
func (d *Database) GetSession(ctx context.Context, sessionID string) (core.Session, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, title, work_dir, state, approval_mode, created_at, updated_at
		FROM sessions
		WHERE id = ?`,
		sessionID,
	)
	return d.scanSession(ctx, row)
}

// GetLatestActiveSession 返回最近更新的活跃会话；不存在时返回 generic.not_found。
func (d *Database) GetLatestActiveSession(ctx context.Context) (core.Session, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, title, work_dir, state, approval_mode, created_at, updated_at
		FROM sessions
		WHERE state = 'active'
		ORDER BY updated_at DESC, id ASC
		LIMIT 1`,
	)
	return d.scanSession(ctx, row)
}

// SetWorkDir 更新会话的持久化工作目录。
func (d *Database) SetWorkDir(ctx context.Context, sessionID, workDir string, at time.Time) error {
	result, err := d.db.ExecContext(
		ctx,
		`UPDATE sessions
		SET work_dir = ?, updated_at = ?
		WHERE id = ?`,
		workDir,
		at.UTC().UnixNano(),
		sessionID,
	)
	if err != nil {
		return d.mapDBError(ctx, "update session work dir", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapDBError(ctx, "inspect updated session work dir rows", err)
	}
	if affected == 0 {
		return sessionNotFoundError(sql.ErrNoRows)
	}
	return nil
}

// SetApprovalMode 写入单会话审批覆盖，mode 为 nil 时写 NULL 恢复继承全局模式。
func (d *Database) SetApprovalMode(
	ctx context.Context,
	sessionID string,
	mode *core.ApprovalMode,
	at time.Time,
) error {
	var rawMode any
	if mode != nil {
		rawMode = string(*mode)
	}
	result, err := d.db.ExecContext(
		ctx,
		`UPDATE sessions
		SET approval_mode = ?, updated_at = ?
		WHERE id = ?`,
		rawMode,
		at.UTC().UnixNano(),
		sessionID,
	)
	if err != nil {
		return d.mapDBError(ctx, "update session approval mode", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapDBError(ctx, "inspect updated session approval mode rows", err)
	}
	if affected == 0 {
		return sessionNotFoundError(sql.ErrNoRows)
	}
	return nil
}

// ArchiveSession 将旧主对话段标记为 archived，保留历史文件供后续回看。
func (d *Database) ArchiveSession(ctx context.Context, sessionID string, at time.Time) error {
	result, err := d.db.ExecContext(
		ctx,
		`UPDATE sessions
		SET state = 'archived', updated_at = ?
		WHERE id = ?`,
		at.UTC().UnixNano(),
		sessionID,
	)
	if err != nil {
		return d.mapDBError(ctx, "archive session metadata", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapDBError(ctx, "inspect archived session rows", err)
	}
	if affected == 0 {
		return sessionNotFoundError(sql.ErrNoRows)
	}
	return nil
}

func (d *Database) scanSession(ctx context.Context, row rowScanner) (core.Session, error) {
	var raw rawSessionRow
	err := row.Scan(
		&raw.id,
		&raw.title,
		&raw.workDir,
		&raw.state,
		&raw.approvalMode,
		&raw.createdAt,
		&raw.updatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.Session{}, sessionNotFoundError(err)
		}
		return core.Session{}, d.mapDBError(ctx, "scan session metadata", err)
	}
	value, rowErr := parseSessionRow(raw)
	if rowErr != nil {
		return core.Session{}, corruptedDBError(d.dbPath, rowErr)
	}
	return value, nil
}

func parseSessionRow(raw rawSessionRow) (core.Session, error) {
	id, ok := raw.id.(string)
	if !ok {
		return core.Session{}, fmt.Errorf("corrupted session row: invalid id column type %T", raw.id)
	}
	title, ok := raw.title.(string)
	if !ok {
		return core.Session{}, fmt.Errorf("corrupted session row %q: invalid title type %T", id, raw.title)
	}
	workDir, ok := raw.workDir.(string)
	if !ok {
		return core.Session{}, fmt.Errorf("corrupted session row %q: invalid work_dir type %T", id, raw.workDir)
	}
	state, ok := raw.state.(string)
	if !ok {
		return core.Session{}, fmt.Errorf("corrupted session row %q: invalid state type %T", id, raw.state)
	}
	var approvalMode *core.ApprovalMode
	if raw.approvalMode != nil {
		rawMode, ok := raw.approvalMode.(string)
		if !ok {
			return core.Session{}, fmt.Errorf("corrupted session row %q: invalid approval_mode type %T", id, raw.approvalMode)
		}
		mode := core.ApprovalMode(rawMode)
		if !mode.Valid() {
			return core.Session{}, fmt.Errorf("corrupted session row %q: invalid approval_mode %q", id, rawMode)
		}
		approvalMode = &mode
	}
	createdAt, ok := raw.createdAt.(int64)
	if !ok {
		return core.Session{}, fmt.Errorf("corrupted session row %q: invalid created_at type %T", id, raw.createdAt)
	}
	updatedAt, ok := raw.updatedAt.(int64)
	if !ok {
		return core.Session{}, fmt.Errorf("corrupted session row %q: invalid updated_at type %T", id, raw.updatedAt)
	}
	if !platform.ValidResourceID(id) {
		return core.Session{}, fmt.Errorf("corrupted session resource id %q", id)
	}
	if !utf8.ValidString(title) || strings.ContainsAny(title, "\x00\r\n") {
		return core.Session{}, fmt.Errorf("corrupted session row %q: invalid title", id)
	}
	if !utf8.ValidString(workDir) || strings.TrimSpace(workDir) == "" || strings.ContainsAny(workDir, "\x00\r\n") {
		return core.Session{}, fmt.Errorf("corrupted session row %q: invalid work_dir", id)
	}
	sessionState := core.SessionState(state)
	if !sessionState.Valid() {
		return core.Session{}, fmt.Errorf("corrupted session row %q: invalid state %q", id, state)
	}
	if createdAt <= 0 || updatedAt <= 0 {
		return core.Session{}, fmt.Errorf("corrupted session row %q: non-positive timestamp", id)
	}
	return core.Session{
		ID:           id,
		Title:        title,
		WorkDir:      workDir,
		State:        sessionState,
		ApprovalMode: approvalMode,
		CreatedAt:    time.Unix(0, createdAt).UTC(),
		UpdatedAt:    time.Unix(0, updatedAt).UTC(),
	}, nil
}

func sessionNotFoundError(cause error) *core.Error {
	return core.NewError(
		core.ErrNotFound,
		map[string]any{core.ErrParamResource: "session"},
		cause,
	)
}

func sessionConflictError(reason string, cause error) *core.Error {
	return core.NewError(
		core.ErrConflict,
		map[string]any{
			core.ErrParamResource: "session",
			core.ErrParamReason:   reason,
		},
		cause,
	)
}
