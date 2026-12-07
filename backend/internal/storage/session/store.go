// Package session 提供 SQLite 会话元数据仓储与 Agent JSONL 历史读写、冷开恢复和探针。
package session

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"praxis/core"
	"praxis/internal/platform"
	"praxis/internal/storage/jsonl"
)

const (
	sessionsDBFileName = "sessions.db"
	sessionsDirName    = "sessions"
	agentsDirName      = "agents"
)

// Store 独立持有会话 SQLite 连接与历史日志根目录，应用退出时须调用 Close。
type Store struct {
	db          *sql.DB
	dbPath      string
	sessionsDir string
	backupDir   string
}

// Initialize 在 sessions.db 缺失或为空文件时原子建库并初始化表结构与 WAL 模式；已有非空文件时原样返回。
// 调用方须先确保 dataRoot 目录已就绪。
func Initialize(ctx context.Context, dataRoot string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	root := filepath.Clean(dataRoot)
	dbPath := filepath.Join(root, sessionsDBFileName)

	info, exists, err := checkRegularDBFileIfExists(dbPath)
	if err != nil {
		return err
	}
	if exists && info.Size() > 0 {
		return nil
	}
	return createSessionDB(ctx, root, dbPath)
}

// Rebuild 清理异常 sessions.db 附属文件并原子重建全新数据库（含 WAL 与表结构）。
func Rebuild(ctx context.Context, dataRoot string) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	root := filepath.Clean(dataRoot)
	dbPath := filepath.Join(root, sessionsDBFileName)
	if _, _, err := checkRegularDBFileIfExists(dbPath); err != nil {
		return err
	}
	return createSessionDB(ctx, root, dbPath)
}

// Open 打开已存在的 .praxis/sessions.db、校验目标表字段可读取并返回会话仓储 Store；
// 不负责创建目录、新建数据库或执行建表 DDL，也不加载任何会话历史。
func Open(ctx context.Context, dataRoot string) (*Store, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	root := filepath.Clean(dataRoot)
	dbPath := filepath.Join(root, sessionsDBFileName)
	_, exists, err := checkRegularDBFileIfExists(dbPath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, core.NewError(
			core.ErrNotFound,
			nil,
			fmt.Errorf("session database %s does not exist: %w", dbPath, os.ErrNotExist),
		)
	}

	db, err := sql.Open("sqlite", sqliteRWDSN(dbPath))
	if err != nil {
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("open session database %s: %w", dbPath, err),
		)
	}
	// 单连接串行化访问，避免 SQLite 多连接间写锁竞争。
	db.SetMaxOpenConns(1)

	if err := configureAndVerifyDB(ctx, db, dbPath); err != nil {
		closeErr := db.Close()
		if closeErr != nil {
			return nil, errors.Join(err, fmt.Errorf("close failed session database %s: %w", dbPath, closeErr))
		}
		return nil, err
	}

	return &Store{
		db:          db,
		dbPath:      dbPath,
		sessionsDir: filepath.Join(root, sessionsDirName),
		backupDir:   root,
	}, nil
}

// Close 关闭底层 SQLite 连接；即使 ctx 已取消也释放连接句柄。
func (s *Store) Close(ctx context.Context) error {
	ctxErr := contextError(ctx)
	var closeErr error
	if err := s.db.Close(); err != nil {
		closeErr = core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close session database %s: %w", s.dbPath, err),
		)
	}
	return errors.Join(ctxErr, closeErr)
}

// Create 创建会话日志目录、0 字节主日志并插入 SQLite 元数据；SQLite 失败时回滚清理新建目录。
func (s *Store) Create(ctx context.Context, value core.Session) (err error) {
	if err := contextError(ctx); err != nil {
		return err
	}

	sessionDir := s.sessionDir(value.ID)
	mainPath := s.MainLogPath(value.ID)
	if err := jsonl.Create(ctx, mainPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			return sessionConflictError("already_exists", err)
		}
		return err
	}

	// 仅在本次成功新建主日志文件后才挂载失败回滚，绝不误删既有会话历史。
	defer func() {
		if err != nil {
			if removeErr := os.RemoveAll(sessionDir); removeErr != nil {
				err = errors.Join(err, fmt.Errorf("rollback session directory %s: %w", sessionDir, removeErr))
			}
		}
	}()

	_, err = s.db.ExecContext(
		ctx,
		`INSERT INTO sessions (id, project_id, title, state, approval_mode, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		value.ID,
		value.ProjectID,
		value.Title,
		string(value.State),
		value.ApprovalMode,
		value.CreatedAt.UTC().UnixNano(),
		value.UpdatedAt.UTC().UnixNano(),
	)
	if err != nil {
		if ctxErr := contextError(ctx); ctxErr != nil {
			return ctxErr
		}
		if isSQLitePrimaryCode(err, sqlite3.SQLITE_CONSTRAINT) {
			return sessionConflictError("already_exists", err)
		}
		return s.mapDBError(ctx, "insert session metadata", err)
	}
	return nil
}

// Get 仅从 SQLite 读取单条会话元数据；缺失返回 generic.not_found。
func (s *Store) Get(ctx context.Context, sessionID string) (core.Session, error) {
	if err := contextError(ctx); err != nil {
		return core.Session{}, err
	}
	row := s.db.QueryRowContext(
		ctx,
		`SELECT id, project_id, title, state, approval_mode, created_at, updated_at
		FROM sessions
		WHERE id = ?`,
		sessionID,
	)
	return s.scanSession(ctx, row)
}

// ListByProject 按最近活跃时间倒序查询指定项目下的会话元数据（仅查 SQLite）。
func (s *Store) ListByProject(ctx context.Context, projectID string, limit int) ([]core.Session, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	query := `SELECT id, project_id, title, state, approval_mode, created_at, updated_at
		FROM sessions
		WHERE project_id = ?
		ORDER BY updated_at DESC, id ASC`
	args := []any{projectID}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	return s.querySessions(ctx, query, args...)
}

// Search 按关键字在 SQLite 中检索会话标题与会话 ID，按最近活跃时间倒序返回。
func (s *Store) Search(ctx context.Context, query string, limit int) ([]core.Session, error) {
	if err := contextError(ctx); err != nil {
		return nil, err
	}
	var sqlText string
	var args []any
	if query == "" {
		sqlText = `SELECT id, project_id, title, state, approval_mode, created_at, updated_at
			FROM sessions
			ORDER BY updated_at DESC, id ASC`
	} else {
		pattern := "%" + escapeLikePattern(query) + "%"
		sqlText = `SELECT id, project_id, title, state, approval_mode, created_at, updated_at
			FROM sessions
			WHERE lower(title) LIKE lower(?) ESCAPE '\' OR lower(id) LIKE lower(?) ESCAPE '\'
			ORDER BY updated_at DESC, id ASC`
		args = append(args, pattern, pattern)
	}
	if limit > 0 {
		sqlText += ` LIMIT ?`
		args = append(args, limit)
	}
	return s.querySessions(ctx, sqlText, args...)
}

// UpdateTitle 基于 WHERE id=? AND title=? 执行原子条件改名；并发冲突返回 request.conflict。
func (s *Store) UpdateTitle(
	ctx context.Context,
	sessionID string,
	expectedTitle string,
	newTitle string,
	at time.Time,
) error {
	if err := contextError(ctx); err != nil {
		return err
	}
	result, err := s.db.ExecContext(
		ctx,
		`UPDATE sessions
		SET title = ?, updated_at = ?
		WHERE id = ? AND title = ?`,
		newTitle,
		at.UTC().UnixNano(),
		sessionID,
		expectedTitle,
	)
	if err != nil {
		return s.mapDBError(ctx, "update session title", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return s.mapDBError(ctx, "inspect updated session title rows", err)
	}
	if affected > 0 {
		return nil
	}

	var exists int
	checkErr := s.db.QueryRowContext(
		ctx,
		`SELECT 1 FROM sessions WHERE id = ?`,
		sessionID,
	).Scan(&exists)
	if errors.Is(checkErr, sql.ErrNoRows) {
		return sessionNotFoundError(checkErr)
	}
	if checkErr != nil {
		return s.mapDBError(ctx, "check session existence after title conflict", checkErr)
	}
	return sessionConflictError(
		"title_conflict",
		fmt.Errorf("session %s title changed concurrently", sessionID),
	)
}

// SetApprovalMode 持久化单会话审批模式覆盖，mode 为 nil 时清除覆盖回归继承全局默认。
func (s *Store) SetApprovalMode(
	ctx context.Context,
	sessionID string,
	mode *core.ApprovalMode,
	at time.Time,
) (core.Session, error) {
	if err := contextError(ctx); err != nil {
		return core.Session{}, err
	}
	row := s.db.QueryRowContext(
		ctx,
		`UPDATE sessions
		SET approval_mode = ?, updated_at = ?
		WHERE id = ?
		RETURNING id, project_id, title, state, approval_mode, created_at, updated_at`,
		mode,
		at.UTC().UnixNano(),
		sessionID,
	)
	return s.scanSession(ctx, row)
}

// Delete 先删除 SQLite 会话元数据使其立即不可见，再移除 sessions/<sessionID>/ 历史目录。
// 调用方须在删除前停运相关任务并关闭 SessionLog 句柄。
func (s *Store) Delete(ctx context.Context, sessionID string) error {
	if err := contextError(ctx); err != nil {
		return err
	}

	result, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID)
	if err != nil {
		return s.mapDBError(ctx, "delete session metadata", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return s.mapDBError(ctx, "inspect deleted session rows", err)
	}
	if affected == 0 {
		return sessionNotFoundError(sql.ErrNoRows)
	}

	dir := s.sessionDir(sessionID)
	if err := os.RemoveAll(dir); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("remove session directory %s: %w", dir, err),
		)
	}
	return nil
}

// MainLogPath 返回指定会话主代理 JSONL 历史文件的绝对路径。
func (s *Store) MainLogPath(sessionID string) string {
	return filepath.Join(s.agentsDir(sessionID), platform.PrimaryAgentID(sessionID)+".jsonl")
}

// IsEmptySession 按主日志文件是否为 0 字节判定空会话，不打开文件句柄也不触发恢复。
func (s *Store) IsEmptySession(sessionID string) (bool, error) {
	path := s.MainLogPath(sessionID)
	info, err := os.Lstat(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, sessionNotFoundError(err)
		}
		return false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect main session log %s: %w", path, err),
		)
	}
	if !info.Mode().IsRegular() {
		return false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("main session log %s must be a regular file", path),
		)
	}
	return info.Size() == 0, nil
}

func (s *Store) sessionDir(sessionID string) string {
	return filepath.Join(s.sessionsDir, sessionID)
}

func (s *Store) agentsDir(sessionID string) string {
	return filepath.Join(s.sessionsDir, sessionID, agentsDirName)
}

func (s *Store) querySessions(ctx context.Context, query string, args ...any) ([]core.Session, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, s.mapDBError(ctx, "query session metadata", err)
	}
	defer func() {
		_ = rows.Close()
	}()

	sessions := make([]core.Session, 0)
	for rows.Next() {
		item, err := s.scanSession(ctx, rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, item)
	}
	if err := rows.Err(); err != nil {
		return nil, s.mapDBError(ctx, "iterate session metadata", err)
	}
	return sessions, nil
}

func (s *Store) scanSession(ctx context.Context, row interface{ Scan(...any) error }) (core.Session, error) {
	var value core.Session
	var state string
	var mode sql.NullString
	var createdAt int64
	var updatedAt int64

	err := row.Scan(
		&value.ID,
		&value.ProjectID,
		&value.Title,
		&state,
		&mode,
		&createdAt,
		&updatedAt,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.Session{}, sessionNotFoundError(err)
		}
		return core.Session{}, s.mapDBError(ctx, "scan session metadata", err)
	}

	value.State = core.SessionState(state)
	value.CreatedAt = time.Unix(0, createdAt).UTC()
	value.UpdatedAt = time.Unix(0, updatedAt).UTC()
	if mode.Valid {
		parsed := core.ApprovalMode(mode.String)
		value.ApprovalMode = &parsed
	}
	if err := value.Validate(); err != nil {
		return core.Session{}, corruptedSessionDBError(
			s.dbPath,
			fmt.Errorf("corrupted session metadata row %q: %w", value.ID, err),
		)
	}
	return value, nil
}

func (s *Store) mapDBError(ctx context.Context, action string, err error) error {
	return mapDBError(ctx, s.dbPath, action, err)
}

var sqliteURIEscaper = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

// sqliteRWDSN 构造只打开已存在数据库文件的 SQLite URI（mode=rw），杜绝驱动层隐式新建文件。
func sqliteRWDSN(dbPath string) string {
	slashed := filepath.ToSlash(dbPath)
	escaped := sqliteURIEscaper.Replace(slashed)
	if strings.HasPrefix(escaped, "//") {
		return "file://" + escaped + "?mode=rw"
	}
	return "file:" + escaped + "?mode=rw"
}

func initSchema(ctx context.Context, db *sql.DB, dbPath string) error {
	_, err := db.ExecContext(ctx, `
		PRAGMA journal_mode = WAL;
		PRAGMA synchronous = FULL;
		PRAGMA busy_timeout = 5000;
		PRAGMA foreign_keys = ON;
		CREATE TABLE sessions (
			id TEXT PRIMARY KEY,
			project_id TEXT NOT NULL,
			title TEXT NOT NULL,
			state TEXT NOT NULL,
			approval_mode TEXT,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);
		CREATE INDEX idx_sessions_project_updated
			ON sessions (project_id, updated_at DESC, id ASC);
		CREATE INDEX idx_sessions_updated
			ON sessions (updated_at DESC, id ASC);
	`)
	if err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("initialize session database %s", dbPath), err)
	}
	return nil
}

// createSessionDB 按以下流程原子创建并安装全新的 sessions.db，避免中途失败留下半成品库：
//  1. 在 root 下创建临时文件并关闭句柄；
//  2. 以单连接打开临时库，执行 WAL 与 sessions 表/索引初始化后关闭连接（触发 checkpoint 合并临时 WAL）；
//  3. 清理目标路径可能残留的 -wal/-shm 附属文件，并将临时库原子重命名为 dbPath；
//  4. 任一步骤失败时由 defer 先关闭连接再清理临时库及其附属文件。
func createSessionDB(ctx context.Context, root, dbPath string) (err error) {
	tmp, err := os.CreateTemp(root, sessionsDBFileName+".*.tmp")
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create temporary session database in %s: %w", root, err),
		)
	}
	tmpPath := tmp.Name()

	var db *sql.DB
	ready := false
	defer func() {
		if ready {
			return
		}
		if db != nil {
			if closeErr := db.Close(); closeErr != nil {
				err = errors.Join(err, fmt.Errorf("close failed session database %s: %w", tmpPath, closeErr))
			}
		}
		if removeErr := removePaths(tmpPath, tmpPath+"-wal", tmpPath+"-shm"); removeErr != nil {
			err = errors.Join(err, removeErr)
		}
	}()

	if err := tmp.Close(); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close temporary session database %s: %w", tmpPath, err),
		)
	}

	db, err = sql.Open("sqlite", sqliteRWDSN(tmpPath))
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("open temporary session database %s: %w", tmpPath, err),
		)
	}
	// 单连接串行化访问，避免 SQLite 多连接间写锁竞争。
	db.SetMaxOpenConns(1)

	if err := initSchema(ctx, db, tmpPath); err != nil {
		return err
	}
	closeDB := db
	db = nil
	if err := closeDB.Close(); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close initialized session database %s: %w", tmpPath, err),
		)
	}
	if err := contextError(ctx); err != nil {
		return err
	}
	if err := removePaths(dbPath+"-wal", dbPath+"-shm"); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("clean stale session database sidecars for %s: %w", dbPath, err),
		)
	}
	if err := os.Rename(tmpPath, dbPath); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("install initialized session database %s: %w", dbPath, err),
		)
	}
	ready = true
	if err := syncDir(root); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync session database directory %s: %w", root, err),
		)
	}
	return nil
}

func checkRegularDBFileIfExists(dbPath string) (os.FileInfo, bool, error) {
	info, err := os.Lstat(dbPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect session database %s: %w", dbPath, err),
		)
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("session database %s must be a regular file", dbPath),
		)
	}
	return info, true, nil
}

func syncDir(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}

// configureAndVerifyDB 应用连接级 PRAGMA，并以最小只读查询验证目标字段可直接读取，避免改写异常库文件。
func configureAndVerifyDB(ctx context.Context, db *sql.DB, dbPath string) error {
	if _, err := db.ExecContext(ctx, `
		PRAGMA busy_timeout = 5000;
		PRAGMA synchronous = FULL;
		PRAGMA foreign_keys = ON;
	`); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("configure session database %s", dbPath), err)
	}

	rows, err := db.QueryContext(
		ctx,
		`SELECT id, project_id, title, state, approval_mode, created_at, updated_at
		FROM sessions
		LIMIT 0`,
	)
	if err != nil {
		if ctxErr := contextError(ctx); ctxErr != nil {
			return ctxErr
		}
		if isSQLitePrimaryCode(err, sqlite3.SQLITE_ERROR) {
			return corruptedSessionDBError(
				dbPath,
				fmt.Errorf("verify session database schema %s: %w", dbPath, err),
			)
		}
		return mapDBError(ctx, dbPath, fmt.Sprintf("verify session database %s", dbPath), err)
	}
	if err := rows.Close(); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("close session schema check %s", dbPath), err)
	}

	var journalMode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("inspect session database journal mode %s", dbPath), err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		if _, err := db.ExecContext(ctx, `PRAGMA journal_mode = WAL`); err != nil {
			return mapDBError(ctx, dbPath, fmt.Sprintf("enable WAL mode for session database %s", dbPath), err)
		}
	}
	return nil
}

func removePaths(paths ...string) error {
	var errs []error
	for _, path := range paths {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove session database artifact %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

var likeEscaper = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)

func escapeLikePattern(raw string) string {
	return likeEscaper.Replace(raw)
}

// isSQLitePrimaryCode 提取 SQLite 扩展错误码的低 8 位主错误码进行匹配。
// modernc.org/sqlite 默认开启扩展错误码（例如 SQLITE_CORRUPT_INDEX = 779），
// 取低 8 位可统一命中大类主码而不必穷举所有细分扩展码。
func isSQLitePrimaryCode(err error, codes ...int) bool {
	sqliteErr, ok := errors.AsType[*sqlite.Error](err)
	if !ok || sqliteErr == nil {
		return false
	}
	primary := sqliteErr.Code() & 0xff
	for _, code := range codes {
		if primary == code {
			return true
		}
	}
	return false
}

func mapDBError(ctx context.Context, dbPath, action string, err error) error {
	if ctxErr := contextError(ctx); ctxErr != nil {
		return ctxErr
	}
	if isSQLitePrimaryCode(err, sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB) {
		return corruptedSessionDBError(dbPath, fmt.Errorf("%s: %w", action, err))
	}
	return core.NewError(
		core.ErrStorageError,
		nil,
		fmt.Errorf("%s: %w", action, err),
	)
}

func corruptedSessionDBError(path string, cause error) *core.Error {
	return core.NewError(
		core.ErrStorageCorrupted,
		map[string]any{core.ErrParamPath: path},
		cause,
	)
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

func contextError(ctx context.Context) error {
	err := ctx.Err()
	if err == nil {
		return nil
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return core.NewError(core.ErrRequestTimeout, nil, err)
	}
	return core.NewError(core.ErrRequestCanceled, nil, err)
}
