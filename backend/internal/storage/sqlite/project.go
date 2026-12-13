package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"

	sqlite3 "modernc.org/sqlite/lib"

	"praxis/core"
	"praxis/internal/platform"
)

// ProjectUpdate 描述项目元数据的局部更新内容；nil 字段保持原值，已绑定目录不可变更。
type ProjectUpdate struct {
	Name      *string
	State     *core.ProjectState
	UpdatedAt time.Time
}

// rawProjectRow 以原始列值承接扫描结果，避免单行字段类型损坏在 rows.Scan 阶段直接打断整页读取。
type rawProjectRow struct {
	id        any
	name      any
	path      any
	pathKey   any
	state     any
	createdAt any
	updatedAt any
}

// CreateProject 写入项目元数据并以平台 PathKey 唯一键约束目录重复注册。
func (d *Database) CreateProject(ctx context.Context, value core.Project) error {
	_, err := d.db.ExecContext(
		ctx,
		`INSERT INTO projects (id, name, path, path_key, state, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		value.ID,
		value.Name,
		value.Path,
		platform.PathKey(value.Path),
		string(value.State),
		value.CreatedAt.UTC().UnixNano(),
		value.UpdatedAt.UTC().UnixNano(),
	)
	if err != nil {
		if ctxErr := classifyContextError(ctx, err); ctxErr != nil {
			return ctxErr
		}
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_UNIQUE) {
			return projectConflictError("path_conflict", err)
		}
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY) {
			return projectConflictError("already_exists", err)
		}
		return d.mapDBError(ctx, "insert project metadata", err)
	}
	return nil
}

// ListProjects 按 updated_at DESC, id ASC 读取单页项目目录，并隔离可单独识别的异常项目行。
// 整库不可用、查询错误、取消超时或无法定位游标的行错误显式返回，绝不伪造空页。
func (d *Database) ListProjects(
	ctx context.Context,
	page core.PageRequest,
) (result core.ProjectList, retErr error) {
	query := `SELECT id, name, path, path_key, state, created_at, updated_at
		FROM projects`
	args := make([]any, 0, 4)
	if page.After != nil {
		afterNano := page.After.UpdatedAt.UTC().UnixNano()
		query += ` WHERE updated_at < ? OR (updated_at = ? AND id > ?)`
		args = append(args, afterNano, afterNano, page.After.ID)
	}
	query += ` ORDER BY updated_at DESC, id ASC LIMIT ?`
	args = append(args, page.Limit+1)

	rows, err := d.db.QueryContext(ctx, query, args...)
	if err != nil {
		return core.ProjectList{}, d.mapDBError(ctx, "list project metadata", err)
	}
	defer closeRows(ctx, d.dbPath, "close project metadata rows", rows, &retErr)

	result = core.ProjectList{
		Projects: make([]core.Project, 0, page.Limit),
		Invalid:  make([]core.InvalidProject, 0),
	}

	scanned := 0
	hasMore := false
	var lastCursor core.PageCursor

	for rows.Next() {
		if scanned == page.Limit {
			hasMore = true
			break
		}
		raw, err := scanRawProject(rows)
		if err != nil {
			return core.ProjectList{}, d.mapDBError(ctx, "scan project metadata", err)
		}
		scanned++

		value, rowErr := parseProjectRow(raw)
		if rowErr != nil {
			cursor, ok := projectRowCursor(raw)
			if !ok {
				return core.ProjectList{}, corruptedDBError(d.dbPath, rowErr)
			}
			result.Invalid = append(result.Invalid, core.InvalidProject{
				ID:    cursor.ID,
				Path:  d.invalidProjectPath(raw.path),
				Error: corruptedDBError(d.dbPath, rowErr).Failure(),
			})
			lastCursor = cursor
			continue
		}

		result.Projects = append(result.Projects, value)
		lastCursor = core.PageCursor{
			UpdatedAt: value.UpdatedAt,
			ID:        value.ID,
		}
	}
	if err := rows.Err(); err != nil {
		return core.ProjectList{}, d.mapDBError(ctx, "iterate project metadata", err)
	}
	if hasMore {
		result.Next = new(lastCursor)
	}
	return result, nil
}

// GetProject 按主键读取单个项目元数据；不存在返回 generic.not_found，行损坏返回 storage.corrupted。
func (d *Database) GetProject(ctx context.Context, projectID string) (core.Project, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, name, path, path_key, state, created_at, updated_at
		FROM projects
		WHERE id = ?`,
		projectID,
	)
	return d.scanProject(ctx, row)
}

// UpdateProject 仅更新项目的名称、状态与更新时间，绝不修改已绑定目录。
// 事务内校验更新后的完整行，避免在既有行损坏时落盘半改写数据。
func (d *Database) UpdateProject(
	ctx context.Context,
	projectID string,
	req ProjectUpdate,
) (updated core.Project, retErr error) {
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return core.Project{}, d.mapDBError(ctx, "begin update project transaction", err)
	}
	committed := false
	defer func() {
		if !committed {
			retErr = rollbackTx(tx, retErr)
		}
	}()

	var nameArg any
	if req.Name != nil {
		nameArg = *req.Name
	}
	var stateArg any
	if req.State != nil {
		stateArg = string(*req.State)
	}

	row := tx.QueryRowContext(
		ctx,
		`UPDATE projects
		SET name = COALESCE(?, name),
			state = COALESCE(?, state),
			updated_at = ?
		WHERE id = ?
		RETURNING id, name, path, path_key, state, created_at, updated_at`,
		nameArg,
		stateArg,
		req.UpdatedAt.UTC().UnixNano(),
		projectID,
	)
	updated, err = d.scanProject(ctx, row)
	if err != nil {
		return core.Project{}, err
	}
	if err := tx.Commit(); err != nil {
		return core.Project{}, d.mapDBError(ctx, "commit update project transaction", err)
	}
	committed = true
	return updated, nil
}

// DeleteProject 仅在项目不存在任何关联会话时删除项目元数据（依赖逐连接外键默认立即约束）。
func (d *Database) DeleteProject(ctx context.Context, projectID string) error {
	result, err := d.db.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, projectID)
	if err != nil {
		if ctxErr := classifyContextError(ctx, err); ctxErr != nil {
			return ctxErr
		}
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY) {
			return projectConflictError("has_sessions", err)
		}
		return d.mapDBError(ctx, "delete project metadata", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapDBError(ctx, "inspect deleted project rows", err)
	}
	if affected == 0 {
		return projectNotFoundError(sql.ErrNoRows)
	}
	return nil
}

func (d *Database) scanProject(ctx context.Context, row rowScanner) (core.Project, error) {
	raw, err := scanRawProject(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.Project{}, projectNotFoundError(err)
		}
		return core.Project{}, d.mapDBError(ctx, "scan project metadata", err)
	}
	value, rowErr := parseProjectRow(raw)
	if rowErr != nil {
		return core.Project{}, corruptedDBError(d.dbPath, rowErr)
	}
	return value, nil
}

func scanRawProject(row rowScanner) (rawProjectRow, error) {
	var raw rawProjectRow
	err := row.Scan(
		&raw.id,
		&raw.name,
		&raw.path,
		&raw.pathKey,
		&raw.state,
		&raw.createdAt,
		&raw.updatedAt,
	)
	return raw, err
}

func parseProjectRow(raw rawProjectRow) (core.Project, error) {
	id, ok := raw.id.(string)
	if !ok {
		return core.Project{}, fmt.Errorf("corrupted project metadata row: invalid id column type %T", raw.id)
	}
	name, ok := raw.name.(string)
	if !ok {
		return core.Project{}, fmt.Errorf(
			"corrupted project metadata row %q: invalid name column type %T",
			id,
			raw.name,
		)
	}
	path, ok := raw.path.(string)
	if !ok {
		return core.Project{}, fmt.Errorf(
			"corrupted project metadata row %q: invalid path column type %T",
			id,
			raw.path,
		)
	}
	pathKey, ok := raw.pathKey.(string)
	if !ok {
		return core.Project{}, fmt.Errorf(
			"corrupted project metadata row %q: invalid path_key column type %T",
			id,
			raw.pathKey,
		)
	}
	state, ok := raw.state.(string)
	if !ok {
		return core.Project{}, fmt.Errorf(
			"corrupted project metadata row %q: invalid state column type %T",
			id,
			raw.state,
		)
	}
	createdAt, ok := raw.createdAt.(int64)
	if !ok {
		return core.Project{}, fmt.Errorf(
			"corrupted project metadata row %q: invalid created_at column type %T",
			id,
			raw.createdAt,
		)
	}
	updatedAt, ok := raw.updatedAt.(int64)
	if !ok {
		return core.Project{}, fmt.Errorf(
			"corrupted project metadata row %q: invalid updated_at column type %T",
			id,
			raw.updatedAt,
		)
	}
	if !platform.ValidResourceID(id) {
		return core.Project{}, fmt.Errorf("corrupted project metadata resource id %q", id)
	}
	if strings.TrimSpace(name) == "" ||
		!utf8.ValidString(name) ||
		strings.ContainsAny(name, "\x00\r\n") {
		return core.Project{}, fmt.Errorf("corrupted project metadata row %q: invalid name", id)
	}
	if path == "" ||
		!utf8.ValidString(path) ||
		strings.ContainsRune(path, '\x00') ||
		!filepath.IsAbs(path) ||
		filepath.Clean(path) != path {
		return core.Project{}, fmt.Errorf("corrupted project metadata row %q: invalid path", id)
	}
	if pathKey != platform.PathKey(path) {
		return core.Project{}, fmt.Errorf("corrupted project metadata row %q: path_key mismatch", id)
	}
	projectState := core.ProjectState(state)
	if !projectState.Valid() {
		return core.Project{}, fmt.Errorf("corrupted project metadata row %q: invalid state %q", id, state)
	}
	if createdAt <= 0 || updatedAt <= 0 {
		return core.Project{}, fmt.Errorf("corrupted project metadata row %q: non-positive timestamp", id)
	}

	return core.Project{
		ID:        id,
		Name:      name,
		Path:      path,
		State:     projectState,
		CreatedAt: time.Unix(0, createdAt).UTC(),
		UpdatedAt: time.Unix(0, updatedAt).UTC(),
	}, nil
}

// 异常行也必须能生成下一次目录调用可接受的游标，否则不能承诺可以续页。
func projectRowCursor(raw rawProjectRow) (core.PageCursor, bool) {
	id, ok := raw.id.(string)
	if !ok || !platform.ValidResourceID(id) {
		return core.PageCursor{}, false
	}
	updatedAt, ok := raw.updatedAt.(int64)
	if !ok {
		return core.PageCursor{}, false
	}
	return core.PageCursor{
		UpdatedAt: time.Unix(0, updatedAt).UTC(),
		ID:        id,
	}, true
}

func (d *Database) invalidProjectPath(rawPath any) string {
	if path, ok := rawPath.(string); ok && path != "" && utf8.ValidString(path) {
		return path
	}
	return d.dbPath
}

func projectNotFoundError(cause error) *core.Error {
	return core.NewError(
		core.ErrNotFound,
		map[string]any{core.ErrParamResource: "project"},
		cause,
	)
}

func projectConflictError(reason string, cause error) *core.Error {
	return core.NewError(
		core.ErrConflict,
		map[string]any{
			core.ErrParamResource: "project",
			core.ErrParamReason:   reason,
		},
		cause,
	)
}
