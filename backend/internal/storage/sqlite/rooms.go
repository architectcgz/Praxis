package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	sqlite3 "modernc.org/sqlite/lib"

	"praxis/core"
)

// CreateRoom 持久化新建房间元数据；ID 或别名冲突时返回 ErrInvalidInput。
func (d *Database) CreateRoom(ctx context.Context, room core.RoomMeta) error {
	now := time.Now().UTC()
	createdAt := room.CreatedAt
	if createdAt.IsZero() {
		createdAt = now
	}
	updatedAt := room.UpdatedAt
	if updatedAt.IsZero() {
		updatedAt = createdAt
	}
	seg := room.ActiveSegment
	if seg < 1 {
		seg = 1
	}
	var approvalMode any
	if room.ApprovalMode != nil {
		approvalMode = string(*room.ApprovalMode)
	}
	membersJSON, err := marshalMembers(room.Members)
	if err != nil {
		return core.NewError(core.ErrInternal, "编码房间成员列表失败。", err)
	}

	_, err = d.db.ExecContext(
		ctx,
		`INSERT INTO rooms (
			id, alias, kind, work_dir, approval_mode,
			active_segment, active_model, members_json, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		room.ID,
		nullableString(room.Alias),
		string(room.Kind),
		room.WorkDir,
		approvalMode,
		seg,
		room.ActiveModel,
		membersJSON,
		createdAt.UTC().UnixNano(),
		updatedAt.UTC().UnixNano(),
	)
	if err != nil {
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_PRIMARYKEY, sqlite3.SQLITE_CONSTRAINT_UNIQUE) {
			return core.NewError(
				core.ErrInvalidInput,
				"房间 ID 或别名已存在。",
				fmt.Errorf("create room %q: %w", room.ID, err),
			)
		}
		return d.mapErr(ctx, "insert room", err)
	}
	return nil
}

// GetRoom 按房间 ID 查询房间元数据；不存在时返回 ErrNotFound。
func (d *Database) GetRoom(ctx context.Context, roomID string) (core.RoomMeta, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, alias, kind, work_dir, approval_mode,
		        active_segment, active_model, members_json, created_at, updated_at
		FROM rooms
		WHERE id = ?`,
		roomID,
	)
	return d.scanRoom(ctx, row)
}

// GetRoomByAlias 按房间别名查询房间元数据；不存在时返回 ErrNotFound。
func (d *Database) GetRoomByAlias(ctx context.Context, alias string) (core.RoomMeta, error) {
	row := d.db.QueryRowContext(
		ctx,
		`SELECT id, alias, kind, work_dir, approval_mode,
		        active_segment, active_model, members_json, created_at, updated_at
		FROM rooms
		WHERE alias = ?`,
		alias,
	)
	return d.scanRoom(ctx, row)
}

// ListRooms 按最近活跃时间倒序返回全部房间元数据。
func (d *Database) ListRooms(ctx context.Context) ([]core.RoomMeta, error) {
	rows, err := d.db.QueryContext(
		ctx,
		`SELECT id, alias, kind, work_dir, approval_mode,
		        active_segment, active_model, members_json, created_at, updated_at
		FROM rooms
		ORDER BY updated_at DESC, id ASC`,
	)
	if err != nil {
		return nil, d.mapErr(ctx, "list rooms", err)
	}
	defer func() { _ = rows.Close() }()

	var list []core.RoomMeta
	for rows.Next() {
		item, scanErr := d.scanRoom(ctx, rows)
		if scanErr != nil {
			return nil, scanErr
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, d.mapErr(ctx, "iterate rooms", err)
	}
	return list, nil
}

// UpdateRoomWorkDir 更新房间工作目录与活跃时间。
func (d *Database) UpdateRoomWorkDir(ctx context.Context, roomID, workDir string, at time.Time) error {
	return d.execRoomUpdate(
		ctx,
		`UPDATE rooms SET work_dir = ?, updated_at = ? WHERE id = ?`,
		"update room work_dir",
		workDir,
		ensureNano(at),
		roomID,
	)
}

// UpdateRoomApprovalMode 更新房间审批模式覆盖；mode 为 nil 时恢复继承全局配置。
func (d *Database) UpdateRoomApprovalMode(
	ctx context.Context,
	roomID string,
	mode *core.ApprovalMode,
	at time.Time,
) error {
	var rawMode any
	if mode != nil {
		rawMode = string(*mode)
	}
	return d.execRoomUpdate(
		ctx,
		`UPDATE rooms SET approval_mode = ?, updated_at = ? WHERE id = ?`,
		"update room approval_mode",
		rawMode,
		ensureNano(at),
		roomID,
	)
}

// UpdateRoomModel 更新房间当前生效模型覆盖；空串恢复使用智能体或全局默认模型。
func (d *Database) UpdateRoomModel(ctx context.Context, roomID, model string, at time.Time) error {
	return d.execRoomUpdate(
		ctx,
		`UPDATE rooms SET active_model = ?, updated_at = ? WHERE id = ?`,
		"update room active_model",
		model,
		ensureNano(at),
		roomID,
	)
}

// UpdateRoomMembers 更新群聊房间成员智能体 ID 列表。
func (d *Database) UpdateRoomMembers(ctx context.Context, roomID string, members []string, at time.Time) error {
	membersJSON, err := marshalMembers(members)
	if err != nil {
		return core.NewError(core.ErrInternal, "编码房间成员列表失败。", err)
	}
	return d.execRoomUpdate(
		ctx,
		`UPDATE rooms SET members_json = ?, updated_at = ? WHERE id = ?`,
		"update room members",
		membersJSON,
		ensureNano(at),
		roomID,
	)
}

// AdvanceRoomSegment 原子递增房间的活跃转录分段号（用于 /new）并返回新分段号。
func (d *Database) AdvanceRoomSegment(ctx context.Context, roomID string, at time.Time) (int, error) {
	var nextSegment int
	err := d.db.QueryRowContext(
		ctx,
		`UPDATE rooms
		SET active_segment = active_segment + 1, updated_at = ?
		WHERE id = ?
		RETURNING active_segment`,
		ensureNano(at),
		roomID,
	).Scan(&nextSegment)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, core.NewError(core.ErrNotFound, "未找到对应房间。", err)
	}
	if err != nil {
		return 0, d.mapErr(ctx, "advance room segment", err)
	}
	return nextSegment, nil
}

// TouchRoom 在对话活跃时刷新房间的 updated_at 时间戳。
func (d *Database) TouchRoom(ctx context.Context, roomID string, at time.Time) error {
	return d.execRoomUpdate(
		ctx,
		`UPDATE rooms SET updated_at = ? WHERE id = ?`,
		"touch room",
		ensureNano(at),
		roomID,
	)
}

// DeleteRoom 删除指定房间并级联清理其外部渠道绑定。
func (d *Database) DeleteRoom(ctx context.Context, roomID string) error {
	return d.execRoomUpdate(ctx, `DELETE FROM rooms WHERE id = ?`, "delete room", roomID)
}

// UpsertRoomBinding 写入或更新 (channel_type, bot_id, external_chat_id) -> room_id 的渠道绑定。
func (d *Database) UpsertRoomBinding(ctx context.Context, binding core.RoomBinding) error {
	_, err := d.db.ExecContext(
		ctx,
		`INSERT INTO room_bindings (
			channel_type, bot_id, external_chat_id, room_id, owner_member_id, bound_at
		) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(channel_type, bot_id, external_chat_id) DO UPDATE SET
			room_id = excluded.room_id,
			owner_member_id = excluded.owner_member_id,
			bound_at = excluded.bound_at`,
		binding.ChannelType,
		binding.BotID,
		binding.ExternalChatID,
		binding.RoomID,
		binding.OwnerMemberID,
		ensureNano(binding.BoundAt),
	)
	if err != nil {
		if isSQLiteCode(err, sqlite3.SQLITE_CONSTRAINT_FOREIGNKEY) {
			return core.NewError(
				core.ErrNotFound,
				"绑定的目标房间不存在。",
				fmt.Errorf("upsert room binding for room %q: %w", binding.RoomID, err),
			)
		}
		return d.mapErr(ctx, "upsert room binding", err)
	}
	return nil
}

// GetRoomBinding 按外部渠道复合键查询逻辑房间绑定；不存在时返回 ErrNotFound。
func (d *Database) GetRoomBinding(
	ctx context.Context,
	channelType string,
	botID string,
	externalChatID string,
) (core.RoomBinding, error) {
	var (
		b       core.RoomBinding
		boundNs int64
	)
	err := d.db.QueryRowContext(
		ctx,
		`SELECT channel_type, bot_id, external_chat_id, room_id, owner_member_id, bound_at
		FROM room_bindings
		WHERE channel_type = ? AND bot_id = ? AND external_chat_id = ?`,
		channelType,
		botID,
		externalChatID,
	).Scan(&b.ChannelType, &b.BotID, &b.ExternalChatID, &b.RoomID, &b.OwnerMemberID, &boundNs)
	if errors.Is(err, sql.ErrNoRows) {
		return core.RoomBinding{}, core.NewError(core.ErrNotFound, "当前会话尚未绑定任何房间。", err)
	}
	if err != nil {
		return core.RoomBinding{}, d.mapErr(ctx, "get room binding", err)
	}
	b.BoundAt = nanoToTime(boundNs)
	return b, nil
}

// ListRoomBindings 返回指定逻辑房间下的全部外部机器人绑定。
func (d *Database) ListRoomBindings(ctx context.Context, roomID string) ([]core.RoomBinding, error) {
	rows, err := d.db.QueryContext(
		ctx,
		`SELECT channel_type, bot_id, external_chat_id, room_id, owner_member_id, bound_at
		FROM room_bindings
		WHERE room_id = ?
		ORDER BY channel_type ASC, bot_id ASC, external_chat_id ASC`,
		roomID,
	)
	if err != nil {
		return nil, d.mapErr(ctx, "list room bindings", err)
	}
	defer func() { _ = rows.Close() }()

	var list []core.RoomBinding
	for rows.Next() {
		var (
			b       core.RoomBinding
			boundNs int64
		)
		if err := rows.Scan(
			&b.ChannelType,
			&b.BotID,
			&b.ExternalChatID,
			&b.RoomID,
			&b.OwnerMemberID,
			&boundNs,
		); err != nil {
			return nil, d.mapErr(ctx, "scan room binding", err)
		}
		b.BoundAt = nanoToTime(boundNs)
		list = append(list, b)
	}
	if err := rows.Err(); err != nil {
		return nil, d.mapErr(ctx, "iterate room bindings", err)
	}
	return list, nil
}

// DeleteRoomBinding 移除指定的外部渠道房间绑定。
func (d *Database) DeleteRoomBinding(
	ctx context.Context,
	channelType string,
	botID string,
	externalChatID string,
) error {
	_, err := d.db.ExecContext(
		ctx,
		`DELETE FROM room_bindings WHERE channel_type = ? AND bot_id = ? AND external_chat_id = ?`,
		channelType,
		botID,
		externalChatID,
	)
	if err != nil {
		return d.mapErr(ctx, "delete room binding", err)
	}
	return nil
}

func (d *Database) execRoomUpdate(ctx context.Context, stmt, action string, args ...any) error {
	result, err := d.db.ExecContext(ctx, stmt, args...)
	if err != nil {
		return d.mapErr(ctx, action, err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return d.mapErr(ctx, action+" rows affected", err)
	}
	if affected == 0 {
		return core.NewError(core.ErrNotFound, "未找到对应房间。", sql.ErrNoRows)
	}
	return nil
}

func (d *Database) scanRoom(ctx context.Context, row rowScanner) (core.RoomMeta, error) {
	var (
		room        core.RoomMeta
		alias       sql.NullString
		kind        string
		approval    sql.NullString
		membersJSON string
		createdNs   int64
		updatedNs   int64
	)
	err := row.Scan(
		&room.ID,
		&alias,
		&kind,
		&room.WorkDir,
		&approval,
		&room.ActiveSegment,
		&room.ActiveModel,
		&membersJSON,
		&createdNs,
		&updatedNs,
	)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return core.RoomMeta{}, core.NewError(core.ErrNotFound, "未找到对应房间。", err)
		}
		return core.RoomMeta{}, d.mapErr(ctx, "scan room", err)
	}
	room.Alias = alias.String
	room.Kind = core.RoomKind(kind)
	if approval.Valid {
		mode := core.ApprovalMode(approval.String)
		room.ApprovalMode = &mode
	}
	if err := json.Unmarshal([]byte(membersJSON), &room.Members); err != nil {
		return core.RoomMeta{}, core.NewError(
			core.ErrInternal,
			"房间成员数据格式损坏。",
			fmt.Errorf("decode members_json for room %q: %w", room.ID, err),
		)
	}
	room.CreatedAt = nanoToTime(createdNs)
	room.UpdatedAt = nanoToTime(updatedNs)
	return room, nil
}

func marshalMembers(members []string) (string, error) {
	if members == nil {
		return "[]", nil
	}
	raw, err := json.Marshal(members)
	if err != nil {
		return "", err
	}
	return string(raw), nil
}

func ensureNano(t time.Time) int64 {
	if t.IsZero() {
		return time.Now().UTC().UnixNano()
	}
	return t.UTC().UnixNano()
}
