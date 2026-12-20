package qq

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"praxis/core"
	"praxis/internal/channel"
	"praxis/internal/config"
)

const legacyGroupTargetPrefix = "group:"

var _ channel.Channel = (*BotPool)(nil)

// passiveAnchor 记录单个机器人在指定逻辑群聊房间内持有的最新被动回复锚点与配额消耗。
type passiveAnchor struct {
	roomID      string
	botID       string
	groupOpenID string
	msgID       string
	receivedAt  time.Time
	usedSeq     int
	maxSeq      int
}

// remainingSlots 返回锚点在当前时刻的剩余可用被动回复次数。
func (a passiveAnchor) remainingSlots(now time.Time) int {
	if a.msgID == "" || a.groupOpenID == "" || a.maxSeq <= 0 {
		return 0
	}
	if now.Sub(a.receivedAt) >= passiveAnchorTTL || a.usedSeq >= a.maxSeq {
		return 0
	}
	return a.maxSeq - a.usedSeq
}

type roomBotKey struct {
	roomID string
	botID  string
}

func roomBotKeyOf(roomID, botID string) roomBotKey {
	return roomBotKey{
		roomID: roomID,
		botID:  botID,
	}
}

// roomAnchorPool 统一维护各群聊房间内每个机器人的 group_openid 绑定与新鲜被动回复锚点。
type roomAnchorPool struct {
	mu       sync.Mutex
	bindings map[roomBotKey]string
	anchors  map[roomBotKey]passiveAnchor
}

// newRoomAnchorPool 构造空的群聊被动锚点池。
func newRoomAnchorPool() *roomAnchorPool {
	return &roomAnchorPool{
		bindings: make(map[roomBotKey]string),
		anchors:  make(map[roomBotKey]passiveAnchor),
	}
}

// bind 记录逻辑房间与指定机器人对应的 AppID 隔离 group_openid 映射，供主动回退与路由查找使用。
func (p *roomAnchorPool) bind(roomID, botID, groupOpenID string) {
	if roomID == "" || botID == "" || groupOpenID == "" {
		return
	}
	p.mu.Lock()
	p.bindings[roomBotKeyOf(roomID, botID)] = groupOpenID
	p.mu.Unlock()
}

// groupOpenID 返回指定机器人在房间内已知的 group_openid。
func (p *roomAnchorPool) groupOpenID(roomID, botID string) (string, bool) {
	key := roomBotKeyOf(roomID, botID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if id, ok := p.bindings[key]; ok && id != "" {
		return id, true
	}
	if anchor, ok := p.anchors[key]; ok && anchor.groupOpenID != "" {
		return anchor.groupOpenID, true
	}
	return "", false
}

// harvest 采集入站群聊 @ 消息（含 @bot /y 审批回复）带来的最新被动回复锚点并刷新 5 次配额。
func (p *roomAnchorPool) harvest(roomID, botID, groupOpenID, msgID string, receivedAt time.Time) {
	if roomID == "" || botID == "" || groupOpenID == "" || msgID == "" {
		return
	}
	now := time.Now()
	if receivedAt.IsZero() || receivedAt.After(now) {
		receivedAt = now
	}
	key := roomBotKeyOf(roomID, botID)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.bindings[key] = groupOpenID
	if existing, ok := p.anchors[key]; ok && existing.msgID == msgID {
		return
	}
	p.anchors[key] = passiveAnchor{
		roomID:      roomID,
		botID:       botID,
		groupOpenID: groupOpenID,
		msgID:       msgID,
		receivedAt:  receivedAt,
		usedSeq:     0,
		maxSeq:      maxPassiveReplies,
	}
}

// syncSeq 将同机器人同 msgID 的已消耗序号同步至不低于 usedSeq，避免直发接口与锚点池计数漂移。
func (p *roomAnchorPool) syncSeq(botID, msgID string, usedSeq int) {
	if botID == "" || msgID == "" || usedSeq <= 0 {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for key, anchor := range p.anchors {
		if key.botID == botID && anchor.msgID == msgID && usedSeq > anchor.usedSeq {
			anchor.usedSeq = usedSeq
			p.anchors[key] = anchor
		}
	}
}

// exhaust 在平台反馈锚点已提前失效时将其配额置满，避免后续分片重复命中失效锚点。
func (p *roomAnchorPool) exhaust(roomID, botID, msgID string) {
	key := roomBotKeyOf(roomID, botID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if anchor, ok := p.anchors[key]; ok && anchor.msgID == msgID {
		anchor.usedSeq = anchor.maxSeq
		p.anchors[key] = anchor
	}
}

// reserveForBot 原子校验并为指定机器人在房间内预留下一个被动回复序号（1..5）。
func (p *roomAnchorPool) reserveForBot(roomID, botID string) (passiveAnchor, bool) {
	key := roomBotKeyOf(roomID, botID)
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()

	anchor, ok := p.anchors[key]
	if !ok || anchor.remainingSlots(now) <= 0 {
		return passiveAnchor{}, false
	}
	anchor.usedSeq++
	p.anchors[key] = anchor
	return anchor, true
}

// reserveAny 在同房间内优先挑选剩余配额最多且最新的可用被动锚点（可排除指定 botID），并原子预留序号。
func (p *roomAnchorPool) reserveAny(roomID, excludeBotID string) (passiveAnchor, bool) {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()

	var (
		bestKey   roomBotKey
		best      passiveAnchor
		bestSlots int
		found     bool
	)
	for key, anchor := range p.anchors {
		if key.roomID != roomID || (excludeBotID != "" && key.botID == excludeBotID) {
			continue
		}
		slots := anchor.remainingSlots(now)
		if slots <= 0 {
			continue
		}
		if !found ||
			slots > bestSlots ||
			(slots == bestSlots && anchor.receivedAt.After(best.receivedAt)) ||
			(slots == bestSlots && anchor.receivedAt.Equal(best.receivedAt) && anchor.botID < best.botID) {
			bestKey = key
			best = anchor
			bestSlots = slots
			found = true
		}
	}
	if !found {
		return passiveAnchor{}, false
	}
	best.usedSeq++
	p.anchors[bestKey] = best
	return best, true
}

// remainingSlots 返回房间内所有机器人当前剩余的有效被动回复槽位总和。
func (p *roomAnchorPool) remainingSlots(roomID string) int {
	now := time.Now()
	p.mu.Lock()
	defer p.mu.Unlock()
	total := 0
	for key, anchor := range p.anchors {
		if key.roomID == roomID {
			total += anchor.remainingSlots(now)
		}
	}
	return total
}

// BotPool 并发管理同属主下的 1..5 个 QQ 官方机器人长连接、单聊通道与群聊锚点路由。
type BotPool struct {
	cfg          config.QQConfig
	order        []string
	clients      map[string]*client
	agentToBot   map[string]string
	primaryBotID string
	anchors      *roomAnchorPool
}

// NewBotPool 基于已校验的 QQConfig 构造多机器人连接池，并初始化共享的群聊锚点池。
func NewBotPool(cfg config.QQConfig, httpClient *http.Client) *BotPool {
	enabled := cfg.EnabledBots()
	pool := &BotPool{
		cfg:        cfg,
		order:      make([]string, 0, len(enabled)),
		clients:    make(map[string]*client, len(enabled)),
		agentToBot: make(map[string]string, len(enabled)),
		anchors:    newRoomAnchorPool(),
	}
	for _, botCfg := range enabled {
		c := newClient(botCfg, httpClient)
		pool.order = append(pool.order, botCfg.ID)
		pool.clients[botCfg.ID] = c
		if botCfg.AgentID != "" {
			if _, exists := pool.agentToBot[botCfg.AgentID]; !exists {
				pool.agentToBot[botCfg.AgentID] = botCfg.ID
			}
		}
		if pool.primaryBotID == "" && (botCfg.ID == core.AgentPrimaryID || botCfg.AgentID == core.AgentPrimaryID) {
			pool.primaryBotID = botCfg.ID
		}
	}
	if pool.primaryBotID == "" && len(pool.order) > 0 {
		pool.primaryBotID = pool.order[0]
	}
	return pool
}

// Name 返回通道名称。
func (p *BotPool) Name() string { return "qq" }

// PrimaryBotID 返回主机器人 ID（优先取 primary 机器人，否则取首个已启用机器人）。
func (p *BotPool) PrimaryBotID() string { return p.primaryBotID }

// EnabledCount 返回池中已启用的 QQ 机器人数量。
func (p *BotPool) EnabledCount() int { return len(p.order) }

// RemainingAnchorSlots 返回房间内所有机器人当前剩余的有效被动回复槽位总和。
func (p *BotPool) RemainingAnchorSlots(roomID string) int {
	return p.anchors.remainingSlots(roomID)
}

// GroupDedupWindow 返回群聊跨机器人多 @ 合并去重时间窗。
func (p *BotPool) GroupDedupWindow() time.Duration {
	return time.Duration(p.cfg.GroupDedupWindowMS) * time.Millisecond
}

// AllowProactiveFallback 返回配置中默认的群聊主动回退开关。
func (p *BotPool) AllowProactiveFallback() bool { return p.cfg.AllowProactiveFallback }

// BindRoom 注册逻辑房间与指定机器人的 group_openid 绑定关系。
func (p *BotPool) BindRoom(roomID, botID, groupOpenID string) {
	p.anchors.bind(roomID, botID, groupOpenID)
}

// HarvestAnchor 刷新指定机器人在房间内的新鲜被动回复锚点，同时同步该机器人客户端的本地锚点时间戳。
func (p *BotPool) HarvestAnchor(roomID, botID, groupOpenID, msgID string, receivedAt time.Time) {
	p.anchors.harvest(roomID, botID, groupOpenID, msgID, receivedAt)
	if c, ok := p.clients[botID]; ok {
		c.recordInboundMsg(msgID, receivedAt)
	}
}

// Run 并发拉起所有已启用机器人的 WebSocket 长连接并在共享生命周期 ctx 取消时优雅退出。
func (p *BotPool) Run(ctx context.Context, onMessage func(channel.InboundMessage)) error {
	if len(p.order) == 0 {
		<-ctx.Done()
		return nil
	}
	var wg sync.WaitGroup
	for _, botID := range p.order {
		c := p.clients[botID]
		wg.Add(1)
		go func(c *client) {
			defer wg.Done()
			_ = c.run(ctx, onMessage)
		}(c)
	}
	wg.Wait()
	return nil
}

// Send 实现 channel.Channel，按出站目标路由到指定机器人的单聊或群聊发送接口。
func (p *BotPool) Send(ctx context.Context, target channel.OutboundTarget, text string) error {
	c, err := p.resolveClient(target.BotID)
	if err != nil {
		return err
	}
	if target.IsGroup {
		groupOpenID := resolveGroupOpenID(target.GroupID, target.TargetID)
		err := c.sendGroup(ctx, groupOpenID, text, target.ReplyAnchor, p.cfg.AllowProactiveFallback)
		if target.ReplyAnchor != "" {
			p.anchors.syncSeq(c.botID(), target.ReplyAnchor, c.usedPassiveSeq(target.ReplyAnchor))
		}
		return err
	}
	return c.sendC2C(ctx, target.TargetID, text, target.ReplyAnchor)
}

// BeginStream 实现 channel.Channel；仅对单聊目标开启 C2C 原生流式输出，群聊返回 nil。
func (p *BotPool) BeginStream(_ context.Context, target channel.OutboundTarget) (channel.StreamWriter, error) {
	if target.IsGroup {
		return nil, nil
	}
	c, err := p.resolveClient(target.BotID)
	if err != nil {
		return nil, err
	}
	return c.beginC2CStream(target.TargetID, target.ReplyAnchor), nil
}

// SendAsAgent 按三层零丢消息策略以指定智能体身份向群聊房间发言：
//  1. 原生被动回复（优先）：智能体绑定机器人存在新鲜锚点时直接用该机器人头像发送，零主动配额消耗；
//  2. 可选主动回退：仅当 allowProactiveFallback 为 true 时尝试用绑定机器人主动推送；
//  3. 代发兜底（默认零丢消息）：借用同房间内其他机器人的新鲜被动锚点，加前缀【<agentName>】\n 发送。
func (p *BotPool) SendAsAgent(
	ctx context.Context,
	roomID string,
	agentID string,
	agentName string,
	text string,
	allowProactiveFallback bool,
) error {
	text = strings.TrimSpace(text)
	if text == "" {
		return nil
	}
	if len(p.order) == 0 {
		return errors.New("no enabled qq bot available")
	}
	displayName := strings.TrimSpace(agentName)
	if displayName == "" {
		displayName = agentID
	}

	boundClient := p.clientForAgent(agentID)
	if boundClient == nil {
		// 单机器人多人格或该智能体未绑定独立机器人时，直接借用房间活跃锚点加前缀代发。
		return p.sendRelayed(ctx, roomID, "", agentID, displayName, text, allowProactiveFallback)
	}

	chunks := channel.SplitChunks(text, MaxMessageRunes)
	for i, chunk := range chunks {
		// 1. 原生被动回复（真实头像，零主动配额）。
		if anchor, ok := p.anchors.reserveForBot(roomID, boundClient.botID()); ok {
			err := p.sendPassiveOnAnchor(ctx, boundClient, anchor, chunk)
			if err == nil {
				continue
			}
			if ctx.Err() != nil {
				return err
			}
			slog.Warn(
				"qq native passive send failed; falling through to fallback",
				"roomId", roomID,
				"botId", boundClient.botID(),
				"agentId", agentID,
				"error", err,
			)
			p.anchors.exhaust(roomID, boundClient.botID(), anchor.msgID)
		}

		// 2. 可选主动回退（仅显式允许且存在已知 group_openid 时尝试）。
		if allowProactiveFallback {
			if groupOpenID, ok := p.anchors.groupOpenID(roomID, boundClient.botID()); ok {
				err := boundClient.sendGroupProactiveChunk(ctx, groupOpenID, chunk)
				if err == nil {
					continue
				}
				if ctx.Err() != nil {
					return err
				}
				slog.Warn(
					"qq proactive fallback failed; falling through to relay",
					"roomId", roomID,
					"botId", boundClient.botID(),
					"agentId", agentID,
					"error", err,
				)
			}
		}

		// 3. 代发兜底：将当前及剩余分片统一转交房间内其他机器人的活跃被动锚点，避免丢消息。
		remaining := strings.Join(chunks[i:], "\n\n")
		return p.sendRelayed(ctx, roomID, boundClient.botID(), agentID, displayName, remaining, allowProactiveFallback)
	}
	return nil
}

func (p *BotPool) sendRelayed(
	ctx context.Context,
	roomID string,
	excludeBotID string,
	agentID string,
	displayName string,
	text string,
	allowProactiveFallback bool,
) error {
	prefixed := fmt.Sprintf("【%s】\n%s", displayName, text)
	chunks := channel.SplitChunks(prefixed, MaxMessageRunes)
	maxAttempts := max(len(p.order), 1)

	for _, chunk := range chunks {
		delivered := false
		for attempt := 0; attempt < maxAttempts; attempt++ {
			anchor, ok := p.anchors.reserveAny(roomID, excludeBotID)
			if !ok {
				break
			}
			relayClient, exists := p.clients[anchor.botID]
			if !exists {
				p.anchors.exhaust(roomID, anchor.botID, anchor.msgID)
				continue
			}
			err := p.sendPassiveOnAnchor(ctx, relayClient, anchor, chunk)
			if err == nil {
				delivered = true
				break
			}
			if ctx.Err() != nil {
				return err
			}
			slog.Warn(
				"qq relay passive send failed; exhausting anchor and retrying",
				"roomId", roomID,
				"relayBotId", relayClient.botID(),
				"agentId", agentID,
				"error", err,
			)
			p.anchors.exhaust(roomID, anchor.botID, anchor.msgID)
		}
		if delivered {
			continue
		}

		if allowProactiveFallback {
			if c, groupOpenID, ok := p.pickProactiveRelayTarget(roomID, excludeBotID); ok {
				if err := c.sendGroupProactiveChunk(ctx, groupOpenID, chunk); err != nil {
					return err
				}
				continue
			}
		}
		return fmt.Errorf("qq send as agent %q in room %q: %w", agentID, roomID, errPassiveAnchorUnavailable)
	}
	return nil
}

func (p *BotPool) sendPassiveOnAnchor(
	ctx context.Context,
	c *client,
	anchor passiveAnchor,
	chunk string,
) error {
	c.advancePassiveSeq(anchor.msgID, anchor.usedSeq)
	reserveRetrySeq := func() (int, bool) {
		nextAnchor, ok := p.anchors.reserveForBot(anchor.roomID, anchor.botID)
		if !ok || nextAnchor.msgID != anchor.msgID {
			return 0, false
		}
		c.advancePassiveSeq(anchor.msgID, nextAnchor.usedSeq)
		return nextAnchor.usedSeq, true
	}
	return c.sendGroupPassiveChunk(
		ctx,
		anchor.groupOpenID,
		chunk,
		anchor.msgID,
		anchor.usedSeq,
		reserveRetrySeq,
	)
}

func (p *BotPool) pickProactiveRelayTarget(roomID, excludeBotID string) (*client, string, bool) {
	if p.primaryBotID != "" && p.primaryBotID != excludeBotID {
		if groupOpenID, ok := p.anchors.groupOpenID(roomID, p.primaryBotID); ok {
			return p.clients[p.primaryBotID], groupOpenID, true
		}
	}
	for _, botID := range p.order {
		if botID == excludeBotID {
			continue
		}
		if groupOpenID, ok := p.anchors.groupOpenID(roomID, botID); ok {
			return p.clients[botID], groupOpenID, true
		}
	}
	if excludeBotID != "" {
		if groupOpenID, ok := p.anchors.groupOpenID(roomID, excludeBotID); ok {
			if c, exists := p.clients[excludeBotID]; exists {
				return c, groupOpenID, true
			}
		}
	}
	return nil, "", false
}

func (p *BotPool) clientForAgent(agentID string) *client {
	botID, ok := p.agentToBot[agentID]
	if !ok {
		return nil
	}
	return p.clients[botID]
}

func (p *BotPool) resolveClient(botID string) (*client, error) {
	if botID == "" {
		botID = p.primaryBotID
	}
	if botID == "" {
		return nil, errors.New("no enabled qq bot available")
	}
	c, ok := p.clients[botID]
	if !ok {
		return nil, fmt.Errorf("qq bot %q is not enabled", botID)
	}
	return c, nil
}

func resolveGroupOpenID(groupID, targetID string) string {
	if id := strings.TrimSpace(groupID); id != "" {
		return id
	}
	trimmed := strings.TrimSpace(targetID)
	return strings.TrimPrefix(trimmed, legacyGroupTargetPrefix)
}
