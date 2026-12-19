package engine

import (
	"context"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"praxis/core"
)

const passReplyToken = "[PASS]"

// FloorController 管理多智能体群聊房间的话权调度、内部 @ 接力、[PASS] 静默退出与人类插话抢占。
// mu 仅保护 preemptCh 的重建与幂等关闭，不持锁执行任何等待或回调。
type FloorController struct {
	mu        sync.Mutex
	preemptCh chan struct{}
	preempted bool
}

// NewFloorController 构造群聊话权控制器。
func NewFloorController() *FloorController {
	return &FloorController{
		preemptCh: make(chan struct{}),
	}
}

// BeginTurn 为新一轮人类消息重置抢占信号并返回本轮专用的只读抢占通道。
func (f *FloorController) BeginTurn() <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.preemptCh = make(chan struct{})
	f.preempted = false
	return f.preemptCh
}

// Preempt 立即抢占当前群聊轮次中尚未开始的排队智能体接力及回复节奏等待（幂等安全）。
func (f *FloorController) Preempt() {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !f.preempted && f.preemptCh != nil {
		f.preempted = true
		close(f.preemptCh)
	}
}

// SelectInitialSpeakers 为群聊中的人类消息确定首轮发言智能体队列及调度原因：
// 1. 优先遵循渠道已解析的 MentionedAgents 顺序；
// 2. 其次扫描文本中的 @id/@名称/@别名；
// 3. 未指定时回退至房间的默认主责智能体（优先 primary，否则首位成员）。
func (f *FloorController) SelectInitialSpeakers(
	mentioned []string,
	text string,
	members []core.AgentDefinition,
) ([]string, string) {
	if len(members) == 0 {
		return nil, ""
	}

	if len(mentioned) > 0 {
		matched := resolveMentionedIDs(mentioned, members)
		if len(matched) > 0 {
			return matched, "human_mention"
		}
	}

	if fromText := extractMentions(text, "", members); len(fromText) > 0 {
		return fromText, "text_mention"
	}

	for _, m := range members {
		if m.ID == core.AgentPrimaryID {
			return []string{m.ID}, "default_lead"
		}
	}
	return []string{members[0].ID}, "default_lead"
}

// ExtractHandoffs 从某智能体的回复文本中解析内部 @id/@名称/@别名接力目标。
// 自动去重保序并过滤当前发言智能体自身，防止连续自接力死循环。
func (f *FloorController) ExtractHandoffs(
	replyText string,
	currentAgentID string,
	members []core.AgentDefinition,
) []string {
	return extractMentions(replyText, currentAgentID, members)
}

// WaitPace 在群聊相邻智能体发言之间执行可取消、可被人类新消息即时抢占的节奏间隔。
// 返回 true 表示自然等待完成可继续接力；返回 false 表示被取消或被人类插话抢占。
func (f *FloorController) WaitPace(
	ctx context.Context,
	pace time.Duration,
	preempted <-chan struct{},
) bool {
	if ctx.Err() != nil {
		return false
	}
	if isClosed(preempted) {
		return false
	}
	if pace <= 0 {
		return true
	}

	timer := time.NewTimer(pace)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return false
	case <-preempted:
		return false
	case <-timer.C:
		return ctx.Err() == nil && !isClosed(preempted)
	}
}

// IsPassReply 判断智能体在群聊接力中是否选择 [PASS] 静默退场不发言。
func IsPassReply(text string) bool {
	trimmed := strings.TrimSpace(text)
	return trimmed == "" || strings.EqualFold(trimmed, passReplyToken)
}

func isClosed(ch <-chan struct{}) bool {
	if ch == nil {
		return false
	}
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

func resolveMentionedIDs(mentioned []string, members []core.AgentDefinition) []string {
	index := buildMemberTokenIndex(members)
	var out []string
	seen := make(map[string]struct{}, len(mentioned))
	for _, raw := range mentioned {
		norm := strings.ToLower(strings.TrimSpace(raw))
		norm = strings.TrimPrefix(norm, "@")
		if norm == "" {
			continue
		}
		id, ok := index[norm]
		if !ok {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}

func extractMentions(
	text string,
	excludeAgentID string,
	members []core.AgentDefinition,
) []string {
	if text == "" || len(members) == 0 {
		return nil
	}
	index := buildMemberTokenIndex(members)
	var (
		out  []string
		seen = make(map[string]struct{}, len(members))
	)

	for i := 0; i < len(text); {
		if text[i] != '@' {
			_, size := utf8.DecodeRuneInString(text[i:])
			i += size
			continue
		}
		// 跳过邮箱地址中紧贴字母或数字的 @（例如 user@example.com）。
		if i > 0 {
			prev, _ := utf8.DecodeLastRuneInString(text[:i])
			if isMentionWordRune(prev) {
				i++
				continue
			}
		}

		rest := text[i+1:]
		token := readMentionToken(rest)
		if token != "" {
			if id, ok := index[strings.ToLower(token)]; ok && id != excludeAgentID {
				if _, dup := seen[id]; !dup {
					seen[id] = struct{}{}
					out = append(out, id)
				}
			}
			i += 1 + len(token)
			continue
		}
		i++
	}
	return out
}

func buildMemberTokenIndex(members []core.AgentDefinition) map[string]string {
	index := make(map[string]string, len(members)*3)
	register := func(key, id string) {
		norm := strings.ToLower(strings.TrimSpace(key))
		if norm == "" {
			return
		}
		if _, exists := index[norm]; !exists {
			index[norm] = id
		}
	}
	for _, m := range members {
		register(m.ID, m.ID)
		register(m.Name, m.ID)
		for _, alias := range m.Aliases {
			register(alias, m.ID)
		}
	}
	return index
}

func readMentionToken(rest string) string {
	end := 0
	for i, r := range rest {
		if !isMentionWordRune(r) {
			break
		}
		end = i + utf8.RuneLen(r)
	}
	return rest[:end]
}

func isMentionWordRune(r rune) bool {
	if r == '_' || r == '-' {
		return true
	}
	return unicode.IsLetter(r) || unicode.IsDigit(r)
}
