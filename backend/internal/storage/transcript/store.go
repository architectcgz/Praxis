// Package transcript 提供面向 jq 分析与 LLM 重放的只追加 JSONL 对话转录存储引擎。
package transcript

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"praxis/core"
	"praxis/internal/platform"
)

const tailScanChunkBytes = 4096

// Store 管理本地 JSONL 转录目录与崩溃截断尾行备份目录，本身无可变状态、可并发安全共享。
type Store struct {
	transcriptsDir string
	corruptDir     string
}

// NewStore 构造转录存储实例。
func NewStore(transcriptsDir, corruptDir string) *Store {
	return &Store{
		transcriptsDir: filepath.Clean(transcriptsDir),
		corruptDir:     filepath.Clean(corruptDir),
	}
}

// UnfinishedRun 描述崩溃或异常退出前尚未写入 run_end 结算边界的未完成运行。
type UnfinishedRun struct {
	RunID            string
	AgentID          string
	Speaker          string
	PendingToolCalls []core.ContentBlock
}

// OpenedSegment 汇总打开房间分段转录文件后单趟线性扫描得到的恢复状态。
type OpenedSegment struct {
	Path          string
	NextSeq       int64
	Meta          core.TranscriptRecord
	ActiveRecords []core.TranscriptRecord
	UnfinishedRun *UnfinishedRun
	RunCount      int
	CorruptBackup string
}

// RoomLog 持有单个活跃房间当前分段唯一打开的文件句柄，仅由所属房间单协程顺序访问。
type RoomLog struct {
	path    string
	file    *os.File
	nextSeq int64
}

// RoomSegmentPath 按房间类型与分段号计算规范 JSONL 路径。
func (s *Store) RoomSegmentPath(kind core.RoomKind, roomID string, segment int) (string, error) {
	if segment < 1 {
		return "", core.NewError(
			core.ErrInvalidInput,
			"对话分段号必须大于等于 1。",
			fmt.Errorf("invalid segment number %d", segment),
		)
	}
	fileName := fmt.Sprintf("seg-%04d.jsonl", segment)
	switch kind {
	case core.RoomC2C:
		return filepath.Join(s.transcriptsDir, "c2c", fileName), nil
	case core.RoomGroup:
		if !platform.ValidResourceName(roomID) {
			return "", core.NewError(
				core.ErrInvalidInput,
				"房间标识包含非法字符。",
				fmt.Errorf("invalid room id %q", roomID),
			)
		}
		return filepath.Join(s.transcriptsDir, "rooms", roomID, fileName), nil
	default:
		return "", core.NewError(
			core.ErrInvalidInput,
			"不支持的房间转录类型。",
			fmt.Errorf("unsupported room kind %q for room segment", kind),
		)
	}
}

// JobTracePath 按定时任务 ID、触发时间与运行 ID 计算隔离任务轨迹文件路径。
func (s *Store) JobTracePath(scheduleID, runID string, at time.Time) (string, error) {
	if !platform.ValidResourceName(scheduleID) {
		return "", core.NewError(
			core.ErrInvalidInput,
			"定时任务标识不合法。",
			fmt.Errorf("invalid schedule id %q", scheduleID),
		)
	}
	if !platform.ValidResourceName(runID) {
		return "", core.NewError(
			core.ErrInvalidInput,
			"运行标识不合法。",
			fmt.Errorf("invalid run id %q", runID),
		)
	}
	if at.IsZero() {
		at = time.Now().UTC()
	}
	fileName := fmt.Sprintf("%s_%s.jsonl", at.UTC().Format("2006-01-02T15-04-05"), runID)
	return filepath.Join(s.transcriptsDir, "jobs", scheduleID, fileName), nil
}

// OpenRoomLog 打开或新建房间分段文件：执行 O(1) 尾部换行恢复与单趟线性扫描，保持单句柄打开。
func (s *Store) OpenRoomLog(meta core.RoomMeta) (*RoomLog, OpenedSegment, error) {
	seg := meta.ActiveSegment
	if seg < 1 {
		seg = 1
	}
	path, err := s.RoomSegmentPath(meta.Kind, meta.ID, seg)
	if err != nil {
		return nil, OpenedSegment{}, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, OpenedSegment{}, core.NewError(
			core.ErrInternal,
			"创建对话记录目录失败。",
			fmt.Errorf("create transcript directory for %q: %w", path, err),
		)
	}
	if _, err := platform.LstatFile(path); err != nil && !errors.Is(err, platform.ErrPathNotFound) {
		return nil, OpenedSegment{}, core.NewError(
			core.ErrInternal,
			"对话记录文件路径异常（不支持符号链接或非常规文件）。",
			fmt.Errorf("inspect transcript file %q: %w", path, err),
		)
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, OpenedSegment{}, core.NewError(
			core.ErrInternal,
			"打开对话记录文件失败。",
			fmt.Errorf("open transcript file %q: %w", path, err),
		)
	}
	keepOpen := false
	defer func() {
		if !keepOpen {
			_ = file.Close()
		}
	}()

	info, err := file.Stat()
	if err != nil {
		return nil, OpenedSegment{}, core.NewError(
			core.ErrInternal,
			"读取对话记录文件信息失败。",
			fmt.Errorf("stat transcript file %q: %w", path, err),
		)
	}

	corruptBackup := ""
	size := info.Size()
	if size > 0 {
		corruptBackup, size, err = s.recoverPartialTail(file, meta.ID, size)
		if err != nil {
			return nil, OpenedSegment{}, err
		}
	}

	if size == 0 {
		header := core.TranscriptRecord{
			Seq:      0,
			Kind:     core.RecordMeta,
			Version:  core.TranscriptVersion,
			At:       time.Now().UTC(),
			RoomID:   meta.ID,
			RoomKind: meta.Kind,
			Segment:  seg,
			WorkDir:  meta.WorkDir,
		}
		if err := writeSingleLineSync(file, header); err != nil {
			return nil, OpenedSegment{}, core.NewError(
				core.ErrInternal,
				"写入对话记录头信息失败。",
				fmt.Errorf("write transcript meta %q: %w", path, err),
			)
		}
		log := &RoomLog{
			path:    path,
			file:    file,
			nextSeq: 1,
		}
		keepOpen = true
		return log, OpenedSegment{
			Path:          path,
			NextSeq:       1,
			Meta:          header,
			CorruptBackup: corruptBackup,
		}, nil
	}

	opened, err := scanOpenedSegment(file, path)
	if err != nil {
		return nil, OpenedSegment{}, err
	}
	opened.CorruptBackup = corruptBackup
	if _, err := file.Seek(0, io.SeekEnd); err != nil {
		return nil, OpenedSegment{}, core.NewError(
			core.ErrInternal,
			"定位对话记录文件末尾失败。",
			fmt.Errorf("seek transcript end %q: %w", path, err),
		)
	}

	log := &RoomLog{
		path:    path,
		file:    file,
		nextSeq: opened.NextSeq,
	}
	keepOpen = true
	return log, opened, nil
}

// WriteJobRecords 一次性写出并刷盘隔离定时任务轨迹文件，函数返回前通过 defer 关闭句柄（零 FD 泄漏）。
func (s *Store) WriteJobRecords(
	scheduleID string,
	scheduleName string,
	runID string,
	workDir string,
	at time.Time,
	records []core.TranscriptRecord,
) (retPath string, retErr error) {
	if at.IsZero() {
		at = time.Now().UTC()
	}
	path, err := s.JobTracePath(scheduleID, runID, at)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return "", core.NewError(
			core.ErrInternal,
			"创建定时任务轨迹目录失败。",
			fmt.Errorf("create job transcript directory: %w", err),
		)
	}
	if _, err := platform.LstatFile(path); err != nil && !errors.Is(err, platform.ErrPathNotFound) {
		return "", core.NewError(
			core.ErrInternal,
			"定时任务轨迹路径异常。",
			fmt.Errorf("inspect job transcript %q: %w", path, err),
		)
	}

	file, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", core.NewError(
			core.ErrInternal,
			"创建定时任务轨迹文件失败。",
			fmt.Errorf("open job transcript %q: %w", path, err),
		)
	}
	defer func() {
		if closeErr := file.Close(); closeErr != nil && retErr == nil {
			retErr = core.NewError(
				core.ErrInternal,
				"关闭定时任务轨迹文件失败。",
				fmt.Errorf("close job transcript %q: %w", path, closeErr),
			)
		}
	}()

	var buf bytes.Buffer
	header := core.TranscriptRecord{
		Seq:          0,
		Kind:         core.RecordMeta,
		Version:      core.TranscriptVersion,
		At:           at.UTC(),
		RoomID:       scheduleID,
		RoomKind:     core.RoomJob,
		ScheduleID:   scheduleID,
		ScheduleName: scheduleName,
		RunID:        runID,
		WorkDir:      workDir,
	}
	if err := encodeRecordLine(&buf, header); err != nil {
		return "", core.NewError(core.ErrInternal, "编码定时任务头信息失败。", err)
	}
	now := time.Now().UTC()
	for i, rec := range records {
		rec.Seq = int64(i + 1)
		if rec.At.IsZero() {
			rec.At = now
		}
		if err := encodeRecordLine(&buf, rec); err != nil {
			return "", core.NewError(core.ErrInternal, "编码定时任务记录失败。", err)
		}
	}
	if _, err := file.Write(buf.Bytes()); err != nil {
		return "", core.NewError(
			core.ErrInternal,
			"写入定时任务轨迹文件失败。",
			fmt.Errorf("write job transcript %q: %w", path, err),
		)
	}
	if err := file.Sync(); err != nil {
		return "", core.NewError(
			core.ErrInternal,
			"落盘定时任务轨迹文件失败。",
			fmt.Errorf("sync job transcript %q: %w", path, err),
		)
	}
	return path, nil
}

// ReadRecords 只读顺序解析指定 JSONL 转录文件的全部记录，供诊断与检查工具使用。
func (s *Store) ReadRecords(path string) ([]core.TranscriptRecord, error) {
	if _, err := platform.LstatFile(path); err != nil {
		if errors.Is(err, platform.ErrPathNotFound) {
			return nil, core.NewError(core.ErrNotFound, "对话记录文件不存在。", err)
		}
		return nil, core.NewError(core.ErrInternal, "无法检查对话记录文件。", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, core.NewError(core.ErrInternal, "打开对话记录文件失败。", err)
	}
	defer func() { _ = file.Close() }()

	reader := bufio.NewReader(file)
	var records []core.TranscriptRecord
	lineNum := 0
	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			lineNum++
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var rec core.TranscriptRecord
				if err := json.Unmarshal(trimmed, &rec); err != nil {
					return nil, core.NewError(
						core.ErrInternal,
						"对话记录文件格式损坏。",
						fmt.Errorf("decode %q line %d: %w", path, lineNum, err),
					)
				}
				records = append(records, rec)
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return nil, core.NewError(core.ErrInternal, "读取对话记录文件失败。", readErr)
		}
	}
	return records, nil
}

// Path 返回当前打开转录文件的绝对路径。
func (l *RoomLog) Path() string {
	return l.path
}

// NextSeq 返回下一条待写入记录将分配的单调递增序号。
func (l *RoomLog) NextSeq() int64 {
	return l.nextSeq
}

// Append 追加写入单条记录（不立即 fsync），写入失败时自动截断回滚至起始偏移。
func (l *RoomLog) Append(rec core.TranscriptRecord) (core.TranscriptRecord, error) {
	written, err := l.writeBatch([]core.TranscriptRecord{rec}, false)
	if err != nil {
		return core.TranscriptRecord{}, err
	}
	return written[0], nil
}

// AppendAndSync 追加写入单条记录并执行 fsync 落盘。
func (l *RoomLog) AppendAndSync(rec core.TranscriptRecord) (core.TranscriptRecord, error) {
	written, err := l.writeBatch([]core.TranscriptRecord{rec}, true)
	if err != nil {
		return core.TranscriptRecord{}, err
	}
	return written[0], nil
}

// AppendBatchAndSync 将多条记录编码后一次写入并 fsync，任一失败时按起始偏移原子回滚截断。
func (l *RoomLog) AppendBatchAndSync(records []core.TranscriptRecord) ([]core.TranscriptRecord, error) {
	return l.writeBatch(records, true)
}

// Close 刷盘并关闭底层文件句柄；重复调用幂等返回 nil。
func (l *RoomLog) Close() error {
	if l == nil || l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return core.NewError(
			core.ErrInternal,
			"关闭对话记录文件失败。",
			fmt.Errorf("close transcript %q: %w", l.path, err),
		)
	}
	return nil
}

func (l *RoomLog) writeBatch(records []core.TranscriptRecord, syncDisk bool) ([]core.TranscriptRecord, error) {
	if l == nil || l.file == nil {
		return nil, core.NewError(
			core.ErrInternal,
			"对话记录文件句柄已关闭。",
			errors.New("transcript log is closed"),
		)
	}
	if len(records) == 0 {
		return nil, nil
	}

	now := time.Now().UTC()
	assigned := make([]core.TranscriptRecord, len(records))
	var buf bytes.Buffer
	for i, rec := range records {
		rec.Seq = l.nextSeq + int64(i)
		if rec.At.IsZero() {
			rec.At = now
		}
		if err := encodeRecordLine(&buf, rec); err != nil {
			return nil, core.NewError(
				core.ErrInternal,
				"编码对话记录失败。",
				fmt.Errorf("encode transcript record seq=%d: %w", rec.Seq, err),
			)
		}
		assigned[i] = rec
	}

	startOffset, err := l.file.Seek(0, io.SeekEnd)
	if err != nil {
		return nil, core.NewError(
			core.ErrInternal,
			"定位对话记录写入位置失败。",
			fmt.Errorf("seek transcript %q: %w", l.path, err),
		)
	}

	if _, err := l.file.Write(buf.Bytes()); err != nil {
		_ = l.file.Truncate(startOffset)
		_, _ = l.file.Seek(startOffset, io.SeekStart)
		return nil, core.NewError(
			core.ErrInternal,
			"写入对话记录失败。",
			fmt.Errorf("write transcript %q: %w", l.path, err),
		)
	}
	if syncDisk {
		if err := l.file.Sync(); err != nil {
			return nil, core.NewError(
				core.ErrInternal,
				"刷盘对话记录失败。",
				fmt.Errorf("sync transcript %q: %w", l.path, err),
			)
		}
	}
	l.nextSeq += int64(len(assigned))
	return assigned, nil
}

func (s *Store) recoverPartialTail(file *os.File, roomID string, size int64) (string, int64, error) {
	var lastByte [1]byte
	if _, err := file.ReadAt(lastByte[:], size-1); err != nil {
		return "", size, core.NewError(
			core.ErrInternal,
			"检查对话记录文件尾部失败。",
			fmt.Errorf("read transcript last byte: %w", err),
		)
	}
	if lastByte[0] == '\n' {
		return "", size, nil
	}

	truncateOffset, err := findLastNewlineOffset(file, size)
	if err != nil {
		return "", size, core.NewError(
			core.ErrInternal,
			"扫描损坏对话记录尾部失败。",
			fmt.Errorf("scan partial transcript tail: %w", err),
		)
	}

	tailBytes := make([]byte, size-truncateOffset)
	if _, err := file.ReadAt(tailBytes, truncateOffset); err != nil {
		return "", size, core.NewError(
			core.ErrInternal,
			"读取损坏对话记录尾行失败。",
			fmt.Errorf("read partial transcript tail: %w", err),
		)
	}

	backupPath, err := s.writeCorruptTail(roomID, tailBytes)
	if err != nil {
		return "", size, err
	}

	if err := file.Truncate(truncateOffset); err != nil {
		return "", size, core.NewError(
			core.ErrInternal,
			"截断损坏对话记录尾行失败。",
			fmt.Errorf("truncate transcript partial tail: %w", err),
		)
	}
	if err := file.Sync(); err != nil {
		return "", size, core.NewError(
			core.ErrInternal,
			"同步修复后的对话记录文件失败。",
			fmt.Errorf("sync truncated transcript: %w", err),
		)
	}
	return backupPath, truncateOffset, nil
}

func (s *Store) writeCorruptTail(roomID string, tail []byte) (string, error) {
	if err := os.MkdirAll(s.corruptDir, 0o700); err != nil {
		return "", core.NewError(
			core.ErrInternal,
			"创建损坏日志备份目录失败。",
			fmt.Errorf("create corrupt logs directory %q: %w", s.corruptDir, err),
		)
	}
	safeRoom := roomID
	if !platform.ValidResourceName(safeRoom) {
		safeRoom = "room"
	}
	ts := time.Now().UTC().Format("20060102T150405.000Z")
	backupPath := filepath.Join(s.corruptDir, fmt.Sprintf("%s-%s.tail", safeRoom, ts))
	if err := os.WriteFile(backupPath, tail, 0o600); err != nil {
		return "", core.NewError(
			core.ErrInternal,
			"备份损坏对话记录尾行失败。",
			fmt.Errorf("write corrupt tail backup %q: %w", backupPath, err),
		)
	}
	return backupPath, nil
}

func findLastNewlineOffset(file *os.File, size int64) (int64, error) {
	buf := make([]byte, tailScanChunkBytes)
	pos := size
	for pos > 0 {
		chunk := min(pos, int64(len(buf)))
		pos -= chunk
		if _, err := file.ReadAt(buf[:chunk], pos); err != nil {
			return 0, err
		}
		if idx := bytes.LastIndexByte(buf[:chunk], '\n'); idx >= 0 {
			return pos + int64(idx) + 1, nil
		}
	}
	return 0, nil
}

func scanOpenedSegment(file *os.File, path string) (OpenedSegment, error) {
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return OpenedSegment{}, core.NewError(
			core.ErrInternal,
			"定位对话记录文件起始失败。",
			fmt.Errorf("seek transcript start %q: %w", path, err),
		)
	}

	reader := bufio.NewReader(file)
	var (
		nextSeq       int64
		meta          core.TranscriptRecord
		allMessages   []core.TranscriptRecord
		msgBySeq      = make(map[int64]core.TranscriptRecord)
		latestCompact *core.TranscriptRecord
		runCount      int
		activeRunID   string
		activeAgentID string
		activeSpeaker string
		pendingCalls  []core.ContentBlock
		lineNum       int
	)

	for {
		line, readErr := reader.ReadBytes('\n')
		if len(line) > 0 {
			lineNum++
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var rec core.TranscriptRecord
				if err := json.Unmarshal(trimmed, &rec); err != nil {
					return OpenedSegment{}, core.NewError(
						core.ErrInternal,
						"对话记录文件格式损坏，无法加载。",
						fmt.Errorf("decode transcript %q line %d: %w", path, lineNum, err),
					)
				}
				if rec.Seq >= nextSeq {
					nextSeq = rec.Seq + 1
				}
				switch rec.Kind {
				case core.RecordMeta:
					meta = rec
				case core.RecordCompact:
					copied := rec
					latestCompact = &copied
				case core.RecordRunEnd:
					runCount++
					if rec.RunID == "" || rec.RunID == activeRunID {
						activeRunID = ""
						activeAgentID = ""
						activeSpeaker = ""
						pendingCalls = nil
					}
				case core.RecordMessage:
					allMessages = append(allMessages, rec)
					msgBySeq[rec.Seq] = rec
					if rec.RunID != "" && rec.RunID != activeRunID {
						activeRunID = rec.RunID
						activeAgentID = rec.AgentID
						activeSpeaker = rec.Speaker
						pendingCalls = nil
					} else if rec.RunID != "" {
						if rec.AgentID != "" {
							activeAgentID = rec.AgentID
						}
						if rec.Speaker != "" {
							activeSpeaker = rec.Speaker
						}
					}
					switch rec.Role {
					case core.RoleAssistant:
						for _, blk := range rec.Blocks {
							if blk.Kind == core.BlockToolCall {
								pendingCalls = append(pendingCalls, blk)
							}
						}
					case core.RoleTool:
						pendingCalls = removeCompletedCalls(pendingCalls, rec.Blocks)
					}
				}
			}
		}
		if errors.Is(readErr, io.EOF) {
			break
		}
		if readErr != nil {
			return OpenedSegment{}, core.NewError(
				core.ErrInternal,
				"读取对话记录文件失败。",
				fmt.Errorf("read transcript %q: %w", path, readErr),
			)
		}
	}

	var unfinished *UnfinishedRun
	if activeRunID != "" || len(pendingCalls) > 0 {
		unfinished = &UnfinishedRun{
			RunID:            activeRunID,
			AgentID:          activeAgentID,
			Speaker:          activeSpeaker,
			PendingToolCalls: pendingCalls,
		}
	}

	return OpenedSegment{
		Path:          path,
		NextSeq:       nextSeq,
		Meta:          meta,
		ActiveRecords: rebuildActiveRecords(allMessages, msgBySeq, latestCompact),
		UnfinishedRun: unfinished,
		RunCount:      runCount,
	}, nil
}

func removeCompletedCalls(pending []core.ContentBlock, resultBlocks []core.ContentBlock) []core.ContentBlock {
	if len(pending) == 0 || len(resultBlocks) == 0 {
		return pending
	}
	done := make(map[string]struct{}, len(resultBlocks))
	for _, blk := range resultBlocks {
		if blk.Kind == core.BlockToolResult && blk.ToolCallID != "" {
			done[blk.ToolCallID] = struct{}{}
		}
	}
	if len(done) == 0 {
		return pending
	}
	remaining := pending[:0]
	for _, call := range pending {
		if _, ok := done[call.ToolCallID]; !ok {
			remaining = append(remaining, call)
		}
	}
	if len(remaining) == 0 {
		return nil
	}
	return remaining
}

func rebuildActiveRecords(
	allMessages []core.TranscriptRecord,
	msgBySeq map[int64]core.TranscriptRecord,
	latestCompact *core.TranscriptRecord,
) []core.TranscriptRecord {
	if latestCompact == nil {
		return allMessages
	}
	active := make([]core.TranscriptRecord, 0, 1+len(latestCompact.RetainedSeqs)+8)
	active = append(active, *latestCompact)
	seen := make(map[int64]struct{}, len(latestCompact.RetainedSeqs)+8)
	for _, seq := range latestCompact.RetainedSeqs {
		if _, dup := seen[seq]; dup {
			continue
		}
		if msg, ok := msgBySeq[seq]; ok {
			active = append(active, msg)
			seen[seq] = struct{}{}
		}
	}
	for _, msg := range allMessages {
		if msg.Seq <= latestCompact.Seq {
			continue
		}
		if _, dup := seen[msg.Seq]; dup {
			continue
		}
		active = append(active, msg)
		seen[msg.Seq] = struct{}{}
	}
	return active
}

func writeSingleLineSync(file *os.File, rec core.TranscriptRecord) error {
	var buf bytes.Buffer
	if err := encodeRecordLine(&buf, rec); err != nil {
		return err
	}
	if _, err := file.Write(buf.Bytes()); err != nil {
		return err
	}
	return file.Sync()
}

func encodeRecordLine(buf *bytes.Buffer, rec core.TranscriptRecord) error {
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	return enc.Encode(rec)
}
