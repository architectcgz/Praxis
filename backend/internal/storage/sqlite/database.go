// Package sqlite 管理统一元数据库 praxis.db 的连接、顺序迁移以及房间、渠道绑定、定时任务与常驻状态存取。
package sqlite

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	sqlite "modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"

	"praxis/core"
	"praxis/internal/platform"
)

// Database 独占 praxis.db 的单连接 WAL 句柄，调用方停机排空后须调用 Close 释放。
type Database struct {
	db     *sql.DB
	dbPath string
}

type rowScanner interface {
	Scan(dest ...any) error
}

type schemaMigration struct {
	version int
	ddl     string
}

var migrations = []schemaMigration{
	{
		version: 1,
		ddl: `
			CREATE TABLE rooms (
				id TEXT PRIMARY KEY NOT NULL,
				alias TEXT UNIQUE,
				kind TEXT NOT NULL CHECK (kind IN ('c2c', 'group', 'job')),
				work_dir TEXT NOT NULL,
				approval_mode TEXT CHECK (approval_mode IS NULL OR approval_mode IN ('ask', 'auto', 'bypass')),
				active_segment INTEGER NOT NULL DEFAULT 1 CHECK (active_segment >= 1),
				active_model TEXT NOT NULL DEFAULT '',
				members_json TEXT NOT NULL DEFAULT '[]',
				created_at INTEGER NOT NULL CHECK (created_at > 0),
				updated_at INTEGER NOT NULL CHECK (updated_at > 0)
			);
			CREATE INDEX idx_rooms_updated ON rooms (updated_at DESC, id ASC);

			CREATE TABLE room_bindings (
				channel_type TEXT NOT NULL,
				bot_id TEXT NOT NULL,
				external_chat_id TEXT NOT NULL,
				room_id TEXT NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
				owner_member_id TEXT NOT NULL DEFAULT '',
				bound_at INTEGER NOT NULL CHECK (bound_at > 0),
				PRIMARY KEY (channel_type, bot_id, external_chat_id)
			);
			CREATE INDEX idx_room_bindings_room ON room_bindings (room_id);

			CREATE TABLE schedules (
				id TEXT PRIMARY KEY NOT NULL,
				name TEXT NOT NULL,
				kind TEXT NOT NULL CHECK (kind IN ('once', 'cron')),
				cron_expr TEXT NOT NULL DEFAULT '',
				run_at INTEGER NOT NULL DEFAULT 0,
				timezone TEXT NOT NULL,
				prompt TEXT NOT NULL,
				agent_id TEXT NOT NULL DEFAULT 'primary',
				target_room_id TEXT NOT NULL DEFAULT 'c2c-main',
				approval_policy TEXT NOT NULL DEFAULT 'readonly'
					CHECK (approval_policy IN ('readonly', 'allowlist', 'bypass')),
				enabled INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
				next_run_at INTEGER NOT NULL DEFAULT 0,
				last_run_at INTEGER NOT NULL DEFAULT 0,
				last_status TEXT NOT NULL DEFAULT '',
				created_at INTEGER NOT NULL CHECK (created_at > 0),
				updated_at INTEGER NOT NULL CHECK (updated_at > 0)
			);
			CREATE UNIQUE INDEX idx_schedules_active_name ON schedules (name) WHERE enabled = 1;
			CREATE INDEX idx_schedules_due ON schedules (enabled, next_run_at ASC);

			CREATE TABLE daemon_state (
				key TEXT PRIMARY KEY NOT NULL,
				value TEXT NOT NULL,
				updated_at INTEGER NOT NULL CHECK (updated_at > 0)
			);
		`,
	},
	{
		version: 2,
		ddl: `
			ALTER TABLE rooms DROP COLUMN members_json;

			CREATE TABLE room_bindings_v2 (
				channel_type TEXT NOT NULL,
				external_chat_id TEXT NOT NULL,
				room_id TEXT NOT NULL REFERENCES rooms(id) ON DELETE CASCADE,
				owner_member_id TEXT NOT NULL DEFAULT '',
				bound_at INTEGER NOT NULL CHECK (bound_at > 0),
				PRIMARY KEY (channel_type, external_chat_id)
			);
			INSERT INTO room_bindings_v2 (
				channel_type, external_chat_id, room_id, owner_member_id, bound_at
			)
			SELECT channel_type, external_chat_id, room_id, owner_member_id, bound_at
			FROM (
				SELECT
					channel_type,
					external_chat_id,
					room_id,
					owner_member_id,
					bound_at,
					ROW_NUMBER() OVER (
						PARTITION BY channel_type, external_chat_id
						ORDER BY bound_at DESC, bot_id ASC
					) AS rn
				FROM room_bindings
			)
			WHERE rn = 1;
			DROP TABLE room_bindings;
			ALTER TABLE room_bindings_v2 RENAME TO room_bindings;
			CREATE INDEX idx_room_bindings_room ON room_bindings (room_id);
		`,
	},
}

// Open 打开或新建指定路径的 SQLite 数据库，启用 WAL/外键/忙等待超时并按序执行内嵌结构迁移。
func Open(ctx context.Context, dbPath string) (*Database, error) {
	if err := ctx.Err(); err != nil {
		return nil, core.WrapError(core.ErrorKindOf(err), "", err)
	}
	cleanPath := filepath.Clean(dbPath)
	if err := os.MkdirAll(filepath.Dir(cleanPath), 0o700); err != nil {
		return nil, core.NewError(
			core.ErrInternal,
			"创建数据库目录失败。",
			fmt.Errorf("create database directory for %q: %w", cleanPath, err),
		)
	}
	if _, err := platform.LstatFile(cleanPath); err != nil && !errors.Is(err, platform.ErrPathNotFound) {
		return nil, core.NewError(
			core.ErrInternal,
			"数据库文件路径异常（不支持符号链接或非常规文件）。",
			fmt.Errorf("inspect database path %q: %w", cleanPath, err),
		)
	}

	db, err := sql.Open("sqlite", sqliteDSN(cleanPath))
	if err != nil {
		return nil, core.NewError(
			core.ErrInternal,
			"打开数据库失败。",
			fmt.Errorf("open database %q: %w", cleanPath, err),
		)
	}
	// 单连接串行化访问以避免 SQLite 写锁升级竞争。
	db.SetMaxOpenConns(1)

	if err := configureAndMigrate(ctx, db, cleanPath); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Database{
		db:     db,
		dbPath: cleanPath,
	}, nil
}

// Close 关闭底层 SQLite 连接；重复调用幂等返回 nil。
func (d *Database) Close() error {
	if d == nil || d.db == nil {
		return nil
	}
	if err := d.db.Close(); err != nil {
		return core.NewError(
			core.ErrInternal,
			"关闭数据库失败。",
			fmt.Errorf("close database %q: %w", d.dbPath, err),
		)
	}
	return nil
}

// GetState 读取 daemon_state 中的键值；键不存在时返回 ("", false, nil)。
func (d *Database) GetState(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := d.db.QueryRowContext(ctx, `SELECT value FROM daemon_state WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, d.mapErr(ctx, fmt.Sprintf("read daemon_state %q", key), err)
	}
	return value, true, nil
}

// SetState 原子写入单个 daemon_state 键值。
func (d *Database) SetState(ctx context.Context, key, value string) error {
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
		return d.mapErr(ctx, fmt.Sprintf("write daemon_state %q", key), err)
	}
	return nil
}

// SetStates 在单事务内原子写入多组 daemon_state 键值（如心跳日计数与最近时间）。
func (d *Database) SetStates(ctx context.Context, pairs map[string]string) error {
	if len(pairs) == 0 {
		return nil
	}
	tx, err := d.db.BeginTx(ctx, nil)
	if err != nil {
		return d.mapErr(ctx, "begin daemon_state batch write", err)
	}
	now := time.Now().UTC().UnixNano()
	for k, v := range pairs {
		_, execErr := tx.ExecContext(
			ctx,
			`INSERT INTO daemon_state (key, value, updated_at)
			VALUES (?, ?, ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
			k,
			v,
			now,
		)
		if execErr != nil {
			_ = tx.Rollback()
			return d.mapErr(ctx, fmt.Sprintf("write daemon_state %q", k), execErr)
		}
	}
	if err := tx.Commit(); err != nil {
		return d.mapErr(ctx, "commit daemon_state batch write", err)
	}
	return nil
}

func configureAndMigrate(ctx context.Context, db *sql.DB, dbPath string) error {
	pragmas := []string{
		`PRAGMA foreign_keys = ON`,
		`PRAGMA busy_timeout = 5000`,
		`PRAGMA journal_mode = WAL`,
	}
	for _, stmt := range pragmas {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			return mapDBError(ctx, dbPath, fmt.Sprintf("apply %s", stmt), err)
		}
	}

	if _, err := db.ExecContext(
		ctx,
		`CREATE TABLE IF NOT EXISTS schema_migrations (
			version INTEGER PRIMARY KEY NOT NULL,
			applied_at TEXT NOT NULL
		)`,
	); err != nil {
		return mapDBError(ctx, dbPath, "ensure schema_migrations table", err)
	}

	applied, maxApplied, err := loadAppliedMigrations(ctx, db, dbPath)
	if err != nil {
		return err
	}
	latestKnown := migrations[len(migrations)-1].version
	if maxApplied > latestKnown {
		return core.NewError(
			core.ErrInternal,
			"当前数据库版本高于程序支持范围，请升级 Praxis 后再试。",
			fmt.Errorf("database %q schema version %d exceeds supported %d", dbPath, maxApplied, latestKnown),
		)
	}

	for _, m := range migrations {
		if _, ok := applied[m.version]; ok {
			continue
		}
		if err := applyMigration(ctx, db, dbPath, m); err != nil {
			return err
		}
	}
	return nil
}

func loadAppliedMigrations(ctx context.Context, db *sql.DB, dbPath string) (map[int]struct{}, int, error) {
	rows, err := db.QueryContext(ctx, `SELECT version FROM schema_migrations`)
	if err != nil {
		return nil, 0, mapDBError(ctx, dbPath, "read applied schema migrations", err)
	}
	defer func() { _ = rows.Close() }()

	applied := make(map[int]struct{})
	maxVersion := 0
	for rows.Next() {
		var version int
		if err := rows.Scan(&version); err != nil {
			return nil, 0, mapDBError(ctx, dbPath, "scan schema migration version", err)
		}
		applied[version] = struct{}{}
		if version > maxVersion {
			maxVersion = version
		}
	}
	if err := rows.Err(); err != nil {
		return nil, 0, mapDBError(ctx, dbPath, "iterate schema migrations", err)
	}
	return applied, maxVersion, nil
}

func applyMigration(ctx context.Context, db *sql.DB, dbPath string, m schemaMigration) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("begin migration v%d", m.version), err)
	}
	if _, err := tx.ExecContext(ctx, m.ddl); err != nil {
		_ = tx.Rollback()
		return mapDBError(ctx, dbPath, fmt.Sprintf("execute migration v%d", m.version), err)
	}
	if _, err := tx.ExecContext(
		ctx,
		`INSERT INTO schema_migrations (version, applied_at) VALUES (?, ?)`,
		m.version,
		time.Now().UTC().Format(time.RFC3339),
	); err != nil {
		_ = tx.Rollback()
		return mapDBError(ctx, dbPath, fmt.Sprintf("record migration v%d", m.version), err)
	}
	if err := tx.Commit(); err != nil {
		return mapDBError(ctx, dbPath, fmt.Sprintf("commit migration v%d", m.version), err)
	}
	return nil
}

var sqliteURIEscaper = strings.NewReplacer("%", "%25", "?", "%3F", "#", "%23")

func sqliteDSN(dbPath string) string {
	slashed := filepath.ToSlash(dbPath)
	escaped := sqliteURIEscaper.Replace(slashed)
	const params = "?mode=rwc&_busy_timeout=5000&_foreign_keys=on&_synchronous=FULL"
	if strings.HasPrefix(escaped, "//") {
		return "file://" + escaped + params
	}
	return "file:" + escaped + params
}

func (d *Database) mapErr(ctx context.Context, action string, err error) error {
	return mapDBError(ctx, d.dbPath, action, err)
}

func mapDBError(ctx context.Context, dbPath, action string, err error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return core.WrapError(core.ErrorKindOf(ctxErr), "", fmt.Errorf("%s: %w", action, ctxErr))
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return core.WrapError(core.ErrorKindOf(err), "", fmt.Errorf("%s: %w", action, err))
	}
	if isSQLitePrimaryCode(err, sqlite3.SQLITE_CORRUPT, sqlite3.SQLITE_NOTADB) {
		return core.NewError(
			core.ErrInternal,
			"本地数据库文件已损坏，无法继续读写。",
			fmt.Errorf("%s (%s): %w", action, dbPath, err),
		)
	}
	return core.NewError(
		core.ErrInternal,
		"本地数据库操作失败。",
		fmt.Errorf("%s (%s): %w", action, dbPath, err),
	)
}

func isSQLiteCode(err error, codes ...int) bool {
	sqliteErr, ok := errors.AsType[*sqlite.Error](err)
	if !ok || sqliteErr == nil {
		return false
	}
	return slices.Contains(codes, sqliteErr.Code())
}

func isSQLitePrimaryCode(err error, codes ...int) bool {
	sqliteErr, ok := errors.AsType[*sqlite.Error](err)
	if !ok || sqliteErr == nil {
		return false
	}
	return slices.Contains(codes, sqliteErr.Code()&0xff)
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

func nullableString(s string) any {
	if s == "" {
		return nil
	}
	return s
}
