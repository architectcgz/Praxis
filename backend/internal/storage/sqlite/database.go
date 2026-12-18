// Package sqlite 管理统一应用元数据库 praxis.db 的初始化、结构核验、连接生命周期及项目与会话元数据存取。
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"praxis/core"
	"praxis/internal/platform"
)

const (
	dbFileName    = "praxis.db"
	schemaVersion = 2
)

// Database 独占统一元数据库 praxis.db 的连接句柄，上层完成排空后须调用 Close 释放。
type Database struct {
	db     *sql.DB
	dbPath string
}

type rowScanner interface {
	Scan(dest ...any) error
}

// Initialize 仅在 praxis.db 缺失时在同目录创建临时库、初始化表结构、关闭并安全安装；
// 目标文件已存在（含 0 字节、损坏或版本不兼容）时绝不覆盖或修改，直接交由 Open 核验拒绝。
// 调用方须先确保 root 目录已就绪。
func Initialize(ctx context.Context, root string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	cleanRoot := filepath.Clean(root)
	dbPath := filepath.Join(cleanRoot, dbFileName)

	_, exists, err := inspectDBFileIfExists(dbPath)
	if err != nil {
		return err
	}
	if exists {
		return nil
	}
	return createAndInstallDB(ctx, cleanRoot, dbPath)
}

// Open 以 mode=rw 打开已存在的 praxis.db，只读核验版本、表与必需列后启用 WAL；
// 不创建数据库、不建表、不修复或重建异常库文件。
func Open(ctx context.Context, root string) (*Database, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	cleanRoot := filepath.Clean(root)
	dbPath := filepath.Join(cleanRoot, dbFileName)

	info, exists, err := inspectDBFileIfExists(dbPath)
	if err != nil {
		return nil, err
	}
	if !exists {
		return nil, core.NewError(
			core.ErrNotFound,
			nil,
			fmt.Errorf("database %s does not exist: %w", dbPath, os.ErrNotExist),
		)
	}
	if info.Size() == 0 {
		return nil, corruptedDBError(
			dbPath,
			fmt.Errorf("database %s is empty", dbPath),
		)
	}

	db, err := sql.Open("sqlite", sqliteRWDSN(dbPath))
	if err != nil {
		return nil, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("open database %s: %w", dbPath, err),
		)
	}
	// 单连接串行化访问以避免 SQLite 并发写升级锁竞争；同时通过 DSN 参数确保任何新建/重建连接均启用外键约束。
	db.SetMaxOpenConns(1)

	if err := verifyAndConfigureDB(ctx, db, dbPath); err != nil {
		if closeErr := db.Close(); closeErr != nil {
			return nil, fmt.Errorf("%w (close database failed: %v)", err, closeErr)
		}
		return nil, err
	}

	return &Database{
		db:     db,
		dbPath: dbPath,
	}, nil
}

// Close 关闭底层 SQLite 连接；即使 ctx 已取消也释放连接句柄，仅报告关闭本身的存储错误。
func (d *Database) Close(ctx context.Context) error {
	if d == nil || d.db == nil {
		return nil
	}
	if err := d.db.Close(); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close database %s: %w", d.dbPath, err),
		)
	}
	return nil
}

// createAndInstallDB 在 root 下创建临时库、建表并关闭后，通过不覆盖目标的硬链接安装至 dbPath。
func createAndInstallDB(ctx context.Context, root, dbPath string) (retErr error) {
	tmp, err := os.CreateTemp(root, dbFileName+".*.tmp")
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("create temporary database in %s: %w", root, err),
		)
	}
	tmpPath := tmp.Name()

	var db *sql.DB
	tmpCleaned := false
	defer func() {
		var closeErr, removeErr error
		if db != nil {
			closeErr = db.Close()
		}
		if !tmpCleaned {
			removeErr = removeTempArtifacts(tmpPath)
		}
		cleanupErr := errors.Join(closeErr, removeErr)
		if cleanupErr == nil {
			return
		}
		if retErr != nil {
			retErr = fmt.Errorf("%w (cleanup failed: %v)", retErr, cleanupErr)
			return
		}
		slog.Warn("failed to clean up temporary sqlite database", "path", tmpPath, "error", cleanupErr)
	}()

	if err := tmp.Close(); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("close temporary database file %s: %w", tmpPath, err),
		)
	}

	db, err = sql.Open("sqlite", sqliteRWDSN(tmpPath))
	if err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("open temporary database %s: %w", tmpPath, err),
		)
	}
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
			fmt.Errorf("close initialized temporary database %s: %w", tmpPath, err),
		)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	// 使用 os.Link 保证同目录原子安装且绝不覆盖已存在的 praxis.db。
	if err := os.Link(tmpPath, dbPath); err != nil {
		if errors.Is(err, os.ErrExist) {
			_, _, statErr := inspectDBFileIfExists(dbPath)
			return statErr
		}
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("install initialized database %s: %w", dbPath, err),
		)
	}

	// 安装完成后先移除临时目录项再同步父目录，使新建与清理在同一次目录刷盘中落盘。
	tmpCleaned = true
	if removeErr := removeTempArtifacts(tmpPath); removeErr != nil {
		slog.Warn("failed to clean up temporary sqlite database after install", "path", tmpPath, "error", removeErr)
	}

	if err := platform.SyncDir(root); err != nil {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sync database directory %s after install: %w", root, err),
		)
	}
	return nil
}

// initSchema 在全新临时库上以默认回滚日志模式于单事务内创建项目、会话表、索引及版本号；
// 这样临时库关闭后无需依赖 WAL checkpoint，主文件即为完整自包含库，Open 验证后再启用 WAL。
func initSchema(ctx context.Context, db *sql.DB, dbPath string) (retErr error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("begin schema initialization for %s", dbPath), err)
	}
	committed := false
	defer func() {
		if !committed {
			retErr = rollbackTx(tx, retErr)
		}
	}()

	ddl := fmt.Sprintf(`
		CREATE TABLE sessions (
			id TEXT PRIMARY KEY NOT NULL,
			title TEXT NOT NULL DEFAULT '',
			work_dir TEXT NOT NULL,
			state TEXT NOT NULL CHECK (state IN ('active', 'archived')),
			approval_mode TEXT CHECK (approval_mode IS NULL OR approval_mode IN ('ask', 'auto', 'bypass')),
			created_at INTEGER NOT NULL CHECK (created_at > 0),
			updated_at INTEGER NOT NULL CHECK (updated_at > 0)
		);
		CREATE INDEX idx_sessions_updated
			ON sessions (updated_at DESC, id ASC);

		CREATE TABLE schedules (
			id TEXT PRIMARY KEY NOT NULL,
			name TEXT NOT NULL UNIQUE,
			kind TEXT NOT NULL CHECK (kind IN ('once', 'cron')),
			cron_expr TEXT NOT NULL DEFAULT '',
			run_at INTEGER NOT NULL DEFAULT 0,
			timezone TEXT NOT NULL,
			prompt TEXT NOT NULL,
			enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
			next_run_at INTEGER NOT NULL DEFAULT 0,
			last_run_at INTEGER NOT NULL DEFAULT 0,
			last_status TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL CHECK (created_at > 0),
			updated_at INTEGER NOT NULL CHECK (updated_at > 0)
		);
		CREATE INDEX idx_schedules_due
			ON schedules (enabled, next_run_at ASC);

		CREATE TABLE daemon_state (
			key TEXT PRIMARY KEY NOT NULL,
			value TEXT NOT NULL,
			updated_at INTEGER NOT NULL CHECK (updated_at > 0)
		);

		PRAGMA user_version = %d;
	`, schemaVersion)

	if _, err := tx.ExecContext(ctx, ddl); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("initialize schema in %s", dbPath), err)
	}
	if err := tx.Commit(); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("commit schema initialization for %s", dbPath), err)
	}
	committed = true
	return nil
}

// verifyAndConfigureDB 先以纯只读查询核验外键开关、版本号、表与必需列，全部通过后才确保 WAL 模式。
func verifyAndConfigureDB(ctx context.Context, db *sql.DB, dbPath string) error {
	var foreignKeys int
	if err := db.QueryRowContext(ctx, `PRAGMA foreign_keys`).Scan(&foreignKeys); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("inspect foreign_keys pragma for %s", dbPath), err)
	}
	if foreignKeys != 1 {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("sqlite foreign_keys pragma is disabled for %s", dbPath),
		)
	}

	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("inspect schema version for %s", dbPath), err)
	}
	// 非零且不匹配当前版本优先报告不兼容，避免新版本改列后被误判为损坏。
	if version != 0 && version != schemaVersion {
		return incompatibleVersionError(
			dbPath,
			version,
			fmt.Errorf("database %s schema version %d is not supported", dbPath, version),
		)
	}

	var tableCount int
	if err := db.QueryRowContext(
		ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('sessions', 'schedules', 'daemon_state')`,
	).Scan(&tableCount); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("inspect required tables in %s", dbPath), err)
	}
	if tableCount != 3 {
		return corruptedDBError(
			dbPath,
			fmt.Errorf("database %s is missing required tables", dbPath),
		)
	}

	columnChecks := []struct {
		table string
		query string
	}{
		{
			table: "sessions",
			query: `SELECT id, title, work_dir, state, approval_mode, created_at, updated_at FROM sessions LIMIT 0`,
		},
		{
			table: "schedules",
			query: `SELECT id, name, kind, cron_expr, run_at, timezone, prompt, enabled, next_run_at, last_run_at, last_status, created_at, updated_at FROM schedules LIMIT 0`,
		},
		{
			table: "daemon_state",
			query: `SELECT key, value, updated_at FROM daemon_state LIMIT 0`,
		},
	}
	for _, check := range columnChecks {
		rows, err := db.QueryContext(ctx, check.query)
		if err != nil {
			if isSQLitePrimaryCode(err, sqlite3.SQLITE_ERROR) {
				return corruptedDBError(
					dbPath,
					fmt.Errorf("verify table %s columns in %s: %w", check.table, dbPath, err),
				)
			}
			return mapDBError(ctx, dbPath, fmt.Sprintf("verify table %s in %s", check.table, dbPath), err)
		}
		if closeErr := rows.Close(); closeErr != nil {
			action := fmt.Sprintf("close table %s verification rows for %s", check.table, dbPath)
			return mapDBError(ctx, dbPath, action, closeErr)
		}
	}

	if version != schemaVersion {
		return incompatibleVersionError(
			dbPath,
			version,
			fmt.Errorf("database %s schema version %d is not supported", dbPath, version),
		)
	}

	var journalMode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&journalMode); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("inspect journal mode for %s", dbPath), err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		return enableWAL(ctx, db, dbPath)
	}
	return nil
}

func enableWAL(ctx context.Context, db *sql.DB, dbPath string) error {
	var journalMode string
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode = WAL`).Scan(&journalMode); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("enable WAL mode for %s", dbPath), err)
	}
	if !strings.EqualFold(journalMode, "wal") {
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("enable WAL mode for %s: unexpected journal mode %q", dbPath, journalMode),
		)
	}
	return nil
}

var sqliteURIEscaper = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

// sqliteRWDSN 构造只打开已存在文件的 SQLite URI，并在 DSN 上绑定逐连接生效的连接级 PRAGMA。
// 注意不在此处写入 journal_mode=WAL，确保 Open 仅在版本与表结构核验通过后才修改库日志模式。
func sqliteRWDSN(dbPath string) string {
	slashed := filepath.ToSlash(dbPath)
	escaped := sqliteURIEscaper.Replace(slashed)
	const params = "?mode=rw&_busy_timeout=5000&_foreign_keys=on&_synchronous=FULL"
	if strings.HasPrefix(escaped, "//") {
		return "file://" + escaped + params
	}
	return "file:" + escaped + params
}

func inspectDBFileIfExists(dbPath string) (os.FileInfo, bool, error) {
	info, err := platform.LstatFile(dbPath)
	if err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return nil, false, nil
		}
		if errors.Is(err, platform.ErrSymlinkNotAllowed) || errors.Is(err, platform.ErrNotRegularFile) {
			return nil, false, corruptedDBError(dbPath, fmt.Errorf("inspect database path %s: %w", dbPath, err))
		}
		return nil, false, core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("inspect database %s: %w", dbPath, err),
		)
	}
	return info, true, nil
}

func removeTempArtifacts(tmpPath string) error {
	var errs []error
	for _, path := range []string{tmpPath, tmpPath + "-journal", tmpPath + "-wal", tmpPath + "-shm"} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, fmt.Errorf("remove %s: %w", path, err))
		}
	}
	return errors.Join(errs...)
}

func rollbackTx(tx *sql.Tx, primaryErr error) error {
	if rbErr := tx.Rollback(); rbErr != nil && !errors.Is(rbErr, sql.ErrTxDone) {
		if primaryErr != nil {
			return fmt.Errorf("%w (rollback failed: %v)", primaryErr, rbErr)
		}
		return core.NewError(
			core.ErrStorageError,
			nil,
			fmt.Errorf("rollback sqlite transaction: %w", rbErr),
		)
	}
	return primaryErr
}

func closeRows(ctx context.Context, dbPath, action string, rows *sql.Rows, retErr *error) {
	if closeErr := rows.Close(); closeErr != nil {
		if *retErr == nil {
			*retErr = mapDBError(ctx, dbPath, action, closeErr)
			return
		}
		*retErr = fmt.Errorf("%w (close rows failed: %v)", *retErr, closeErr)
	}
}

func (d *Database) mapDBError(ctx context.Context, action string, err error) error {
	return mapDBError(ctx, d.dbPath, action, err)
}

func mapDBError(ctx context.Context, dbPath, action string, err error) error {
	if ctxErr := contextCause(ctx, action, err); ctxErr != nil {
		return ctxErr
	}
	if isSQLitePrimaryCode(err, sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB) {
		return corruptedDBError(dbPath, fmt.Errorf("%s: %w", action, err))
	}
	return core.NewError(
		core.ErrStorageError,
		nil,
		fmt.Errorf("%s: %w", action, err),
	)
}

// isSQLiteCode 精确匹配 SQLite 扩展错误码（例如 SQLITE_CONSTRAINT_UNIQUE / FOREIGNKEY）。
func isSQLiteCode(err error, codes ...int) bool {
	sqliteErr, ok := errors.AsType[*sqlite.Error](err)
	if !ok || sqliteErr == nil {
		return false
	}
	return slices.Contains(codes, sqliteErr.Code())
}

// isSQLitePrimaryCode 提取 SQLite 扩展错误码的低 8 位主错误码进行大类匹配。
func isSQLitePrimaryCode(err error, codes ...int) bool {
	sqliteErr, ok := errors.AsType[*sqlite.Error](err)
	if !ok || sqliteErr == nil {
		return false
	}
	return slices.Contains(codes, sqliteErr.Code()&0xff)
}

// contextCause 在调用方 ctx 已结束或底层驱动返回标准上下文错误时原样透传取消/超时语义，
// 不提前转换为业务错误码；驱动错误未包含 ctx.Err() 时以 %v 保留驱动诊断文本而不污染主错链。
func contextCause(ctx context.Context, action string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		if errors.Is(err, ctxErr) {
			return fmt.Errorf("%s: %w", action, err)
		}
		return fmt.Errorf("%s: %w (driver: %v)", action, ctxErr, err)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return fmt.Errorf("%s: %w", action, err)
	}
	return nil
}

func corruptedDBError(path string, cause error) *core.Error {
	return core.NewError(
		core.ErrStorageCorrupted,
		map[string]any{core.ErrParamPath: path},
		cause,
	)
}

func incompatibleVersionError(path string, version int, cause error) *core.Error {
	return core.NewError(
		core.ErrStorageIncompatibleVersion,
		map[string]any{
			core.ErrParamPath:    path,
			core.ErrParamVersion: version,
		},
		cause,
	)
}
