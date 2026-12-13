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

// rawSessionRow 以原始列值承接扫描结果，防止 SQLite 列类型损坏在 Scan 阶段被静默转换或误归类为 I/O 错误。
type rawSessionRow struct {
	id           any
	projectID    any
	title        any
	state        any
	approvalMode any
	createdAt    any
	updatedAt    any
}

// CreateSession 在单个事务内插入会话元数据并刷新所属项目活跃时间，不访问历史日志文件。
func (d *Database) CreateSession(ctx context.Context, value core.Session) (retErr error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return d.mapDBError(ctx, "begin create session transaction", err)
	}
	committed := false
	defer func() {
		if !committed {
			retErr = rollbackTx(tx, retErr)
		}
	}()

	var approvalMode any
	if value.ApprovalMode != nil {
		approvalMode = string(*value.ApprovalMode)
	}
	createdNano := value.CreatedAt.UTC().UnixNano()
	updatedNano := value.UpdatedAt.UTC().UnixNano()

	_, err = tx.ExecContext(
		ctx,
		`INSERT INTO sessions (id, project_id, title, state, approval_mode, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		value.ID,
		value.ProjectID,
		value.Title,
		string(value.State),
		approvalMode,
		createdNano,
		updatedNano,
	)
	if err != nil {
		if ctxErr := classifyContextError(ctx, err); ctxErr != nil {
			return ctxErr
		}
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_UNIQUE) {
			return sessionConflictError("already_exists", err)
		}
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY) {
			return projectNotFoundError(err)
		}
		return d.mapDBError(ctx, "insert session metadata", err)
	}

	// 推进所属项目活跃时间且不倒退。
	res, err := tx.ExecContext(
		ctx,
		`UPDATE projects
		SET updated_at = CASE WHEN updated_at < ? THEN ? ELSE updated_at END
		WHERE id = ?`,
		updatedNano,
		updatedNano,
		value.ProjectID,
	)
	if err != nil {
		return d.mapDBError(ctx, "touch project updated_at for session creation", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return d.mapDBError(ctx, "inspect updated project rows for session creation", err)
	}
	if affected == 0 {
		return projectNotFoundError(sql.ErrNoRows)
	}

	if err := tx.Commit(); err != nil {
		return d.mapDBError(ctx, "commit create session transaction", err)
	}
	committed = true
	return nil
}

// GetSession 按项目与会话双坐标核验归属并读取元数据；归属不匹配或缺失均返回 generic.not_found。
func (d *Database) GetSession(ctx context.Context, projectID, sessionID string) (core.Session, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, project_id, title, state, approval_mode, created_at, updated_at
		FROM sessions
		WHERE id = ? AND project_id = ?`,
		sessionID,
		projectID,
	)
	return d.scanSession(ctx, row)
}

// ListSessions 按 updated_at DESC, id ASC 分页读取指定项目下的会话元数据，不读取历史日志。
func (d *Database) ListSessions(
	ctx context.Context,
	projectID string,
	page core.PageRequest,
) (core.SessionList, error) {
	query := `SELECT id, project_id, title, state, approval_mode, created_at, updated_at
		FROM sessions
		WHERE project_id = ?`
	args := make([]any, 0, 5)
	args = append(args, projectID)
	if page.After != nil {
		afterNano := page.After.UpdatedAt.UTC().UnixNano()
		query += ` AND (updated_at < ? OR (updated_at = ? AND id > ?))`
		args = append(args, afterNano, afterNano, page.After.ID)
	}
	query += ` ORDER BY updated_at DESC, id ASC LIMIT ?`
	args = append(args, page.Limit+1)

	return d.querySessionPage(ctx, page.Limit, query, args...)
}

// SessionsForRemoval 以不会随标题写入变化的主键推进；复用元数据解码，校验通过才允许访问历史目录。
func (d *Database) SessionsForRemoval(
	ctx context.Context, projectID, afterID string, limit int,
) (core.SessionList, error) {
	const query = `SELECT id, project_id, title, state, approval_mode, created_at, updated_at
		FROM sessions WHERE project_id = ? AND id > ? ORDER BY id LIMIT ?`
	return d.querySessionPage(ctx, limit, query, projectID, afterID, limit+1)
}

// SearchSessions 跨项目按标题或会话 ID 检索并分页返回含项目坐标的会话元数据。
func (d *Database) SearchSessions(
	ctx context.Context,
	query string,
	page core.PageRequest,
) (core.SessionList, error) {
	conditions := make([]string, 0, 2)
	args := make([]any, 0, 6)
	if query != "" {
		pattern := "%" + escapeLikePattern(query) + "%"
		conditions = append(
			conditions,
			`(lower(title) LIKE lower(?) ESCAPE '\' OR lower(id) LIKE lower(?) ESCAPE '\')`,
		)
		args = append(args, pattern, pattern)
	}
	if page.After != nil {
		afterNano := page.After.UpdatedAt.UTC().UnixNano()
		conditions = append(conditions, `(updated_at < ? OR (updated_at = ? AND id > ?))`)
		args = append(args, afterNano, afterNano, page.After.ID)
	}

	var sb strings.Builder
	sb.WriteString(`SELECT id, project_id, title, state, approval_mode, created_at, updated_at FROM sessions`)
	if len(conditions) > 0 {
		sb.WriteString(` WHERE `)
		sb.WriteString(strings.Join(conditions, ` AND `))
	}
	sb.WriteString(` ORDER BY updated_at DESC, id ASC LIMIT ?`)
	args = append(args, page.Limit+1)

	return d.querySessionPage(ctx, page.Limit, sb.String(), args...)
}

// UpdateTitle 基于 WHERE id=? AND title=? AND project_id=? 执行原子双坐标条件改名；
// 未命中时仅在同一项目内查询存在性，以区分 generic.not_found（归属不匹配或不存在）与 request.conflict（标题过期）。
func (d *Database) UpdateTitle(
	ctx context.Context,
	projectID string,
	sessionID string,
	expectedTitle string,
	title string,
	at time.Time,
) error {
	result, err := d.db.ExecContext(
		ctx,
		`UPDATE sessions
		SET title = ?, updated_at = ?
		WHERE id = ? AND title = ? AND project_id = ?`,
		title,
		at.UTC().UnixNano(),
		sessionID,
		expectedTitle,
		projectID,
	)
	if err != nil {
		return d.mapDBError(ctx, "update session title", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapDBError(ctx, "inspect updated session title rows", err)
	}
	if affected > 0 {
		return nil
	}

	var exists int
	checkErr := d.db.QueryRowContext(
		ctx,
		`SELECT 1 FROM sessions WHERE id = ? AND project_id = ?`,
		sessionID,
		projectID,
	).Scan(&exists)
	if errors.Is(checkErr, sql.ErrNoRows) {
		return sessionNotFoundError(checkErr)
	}
	if checkErr != nil {
		return d.mapDBError(ctx, "check session existence after title conflict", checkErr)
	}
	return sessionConflictError(
		"title_conflict",
		fmt.Errorf("session %s in project %s title changed concurrently", sessionID, projectID),
	)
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

// DeleteSession 按项目与会话双坐标删除会话元数据记录，不操作历史文件目录。
func (d *Database) DeleteSession(ctx context.Context, projectID, sessionID string) error {
	result, err := d.db.ExecContext(
		ctx,
		`DELETE FROM sessions WHERE id = ? AND project_id = ?`,
		sessionID,
		projectID,
	)
	if err != nil {
		return d.mapDBError(ctx, "delete session metadata", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapDBError(ctx, "inspect deleted session rows", err)
	}
	if affected == 0 {
		return sessionNotFoundError(sql.ErrNoRows)
	}
	return nil
}

// DeleteUntitledSession 退出清理时附加空标题条件删除会话记录；未命中（已删除、归属变化或已有标题）直接跳过。
func (d *Database) DeleteUntitledSession(ctx context.Context, projectID, sessionID string) error {
	if _, err := d.db.ExecContext(
		ctx,
		`DELETE FROM sessions WHERE id = ? AND project_id = ? AND title = ''`,
		sessionID,
		projectID,
	); err != nil {
		return d.mapDBError(ctx, "delete untitled session metadata", err)
	}
	return nil
}

func (d *Database) querySessionPage(
	ctx context.Context,
	limit int,
	query string,
	args ...any,
) (list core.SessionList, retErr error) {
	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return core.SessionList{}, d.mapDBError(ctx, "query session metadata", err)
	}
	defer closeRows(ctx, d.dbPath, "close session metadata rows", rows, &retErr)

	sessions := make([]core.Session, 0, limit)
	hasMore := false
	for rows.Next() {
		if len(sessions) == limit {
			hasMore = true
			break
		}
		item, err := d.scanSession(ctx, rows)
		if err != nil {
			return core.SessionList{}, err
		}
		sessions = append(sessions, item)
	}
	if err := rows.Err(); err != nil {
		return core.SessionList{}, d.mapDBError(ctx, "iterate session metadata", err)
	}

	var next *core.PageCursor
	if hasMore {
		last := sessions[len(sessions)-1]
		next = new(core.PageCursor{
			UpdatedAt: last.UpdatedAt,
			ID:        last.ID,
		})
	}
	return core.SessionList{
		Sessions: sessions,
		Next:     next,
	}, nil
}

func (d *Database) scanSession(ctx context.Context, row rowScanner) (core.Session, error) {
	raw, err := scanRawSession(row)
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

func scanRawSession(row rowScanner) (rawSessionRow, error) {
	var raw rawSessionRow
	err := row.Scan(
		&raw.id,
		&raw.projectID,
		&raw.title,
		&raw.state,
		&raw.approvalMode,
		&raw.createdAt,
		&raw.updatedAt,
	)
	return raw, err
}

func parseSessionRow(raw rawSessionRow) (core.Session, error) {
	id, ok := raw.id.(string)
	if !ok {
		return core.Session{}, fmt.Errorf("corrupted session metadata row: invalid id column type %T", raw.id)
	}
	projectID, ok := raw.projectID.(string)
	if !ok {
		return core.Session{}, fmt.Errorf(
			"corrupted session metadata row %q: invalid project_id column type %T",
			id,
			raw.projectID,
		)
	}
	title, ok := raw.title.(string)
	if !ok {
		return core.Session{}, fmt.Errorf(
			"corrupted session metadata row %q: invalid title column type %T",
			id,
			raw.title,
		)
	}
	state, ok := raw.state.(string)
	if !ok {
		return core.Session{}, fmt.Errorf(
			"corrupted session metadata row %q: invalid state column type %T",
			id,
			raw.state,
		)
	}
	var approvalMode *core.ApprovalMode
	if raw.approvalMode != nil {
		rawMode, ok := raw.approvalMode.(string)
		if !ok {
			return core.Session{}, fmt.Errorf(
				"corrupted session metadata row %q: invalid approval_mode column type %T",
				id,
				raw.approvalMode,
			)
		}
		mode := core.ApprovalMode(rawMode)
		if !mode.Valid() {
			return core.Session{}, fmt.Errorf(
				"corrupted session metadata row %q: invalid approval_mode %q",
				id,
				rawMode,
			)
		}
		approvalMode = &mode
	}
	createdAt, ok := raw.createdAt.(int64)
	if !ok {
		return core.Session{}, fmt.Errorf(
			"corrupted session metadata row %q: invalid created_at column type %T",
			id,
			raw.createdAt,
		)
	}
	updatedAt, ok := raw.updatedAt.(int64)
	if !ok {
		return core.Session{}, fmt.Errorf(
			"corrupted session metadata row %q: invalid updated_at column type %T",
			id,
			raw.updatedAt,
		)
	}

	if !platform.ValidResourceID(id) {
		return core.Session{}, fmt.Errorf("corrupted session metadata resource id %q", id)
	}
	if !platform.ValidResourceID(projectID) {
		return core.Session{}, fmt.Errorf(
			"corrupted session metadata row %q: invalid project id %q",
			id,
			projectID,
		)
	}
	if !utf8.ValidString(title) || strings.ContainsAny(title, "\x00\r\n") {
		return core.Session{}, fmt.Errorf("corrupted session metadata row %q: invalid title", id)
	}
	sessionState := core.SessionState(state)
	if !sessionState.Valid() {
		return core.Session{}, fmt.Errorf("corrupted session metadata row %q: invalid state %q", id, state)
	}
	if createdAt <= 0 || updatedAt <= 0 {
		return core.Session{}, fmt.Errorf("corrupted session metadata row %q: non-positive timestamp", id)
	}

	return core.Session{
		ID:           id,
		ProjectID:    projectID,
		Title:        title,
		State:        sessionState,
		ApprovalMode: approvalMode,
		CreatedAt:    time.Unix(0, createdAt).UTC(),
		UpdatedAt:    time.Unix(0, updatedAt).UTC(),
	}, nil
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeLikePattern(raw string) string {
	return likeEscaper.Replace(raw)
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
