package humanlike

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"praxis/internal/config"
	"praxis/internal/platform"
)

const (
	moodUpdateTimeout     = 15 * time.Second
	moodUpdateMinInterval = 2 * time.Minute
	moodPromptMaxExcerpt  = 600
	defaultThreadTTLHours = 24
)

var moodUpdateSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "valence": {
      "type": "number",
      "description": "Updated emotional valence between -1.0 (down/worried) and 1.0 (warm/happy)."
    },
    "playfulness": {
      "type": "number",
      "description": "Updated playfulness/teasing level between 0.0 (serious/gentle) and 1.0 (cheeky/playful)."
    },
    "moodLabel": {
      "type": "string",
      "description": "2 to 8 Chinese characters describing her current subtle mood."
    },
    "currentContext": {
      "type": "string",
      "description": "One short Chinese sentence summarizing the emotional afterglow of the recent chat."
    },
    "openThreads": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "topic": { "type": "string" },
          "note": { "type": "string" },
          "ttlHours": { "type": "integer" }
        },
        "required": ["topic", "note"],
        "additionalProperties": false
      },
      "description": "Up to 4 light follow-up things worth casually remembering later."
    }
  },
  "required": ["valence", "playfulness", "moodLabel", "currentContext", "openThreads"],
  "additionalProperties": false
}`)

// CompleteJSONFunc 使用后台轻量模型执行一次受结构化 JSON Schema 约束的短推理。
type CompleteJSONFunc func(
	ctx context.Context,
	systemPrompt string,
	userPrompt string,
	schema json.RawMessage,
) (string, error)

// Service 管理独立拟人陪伴子系统的运行期开关、半衰期情绪状态与后台异步情绪演进。
type Service struct {
	dir        string
	statePath  string
	cfgHolder  *config.Holder
	completeFn CompleteJSONFunc

	mu           sync.Mutex
	enabledOver  *bool
	state        MoodState
	lastModelUpd time.Time
	updating     atomic.Bool
}

// NewService 初始化独立 humanlike 服务并从磁盘恢复持久化情绪状态。
func NewService(dir string, cfgHolder *config.Holder, completeFn CompleteJSONFunc) *Service {
	cleanDir := filepath.Clean(dir)
	statePath := filepath.Join(cleanDir, stateFileName)
	st := loadStateFile(statePath, time.Now())
	return &Service{
		dir:        cleanDir,
		statePath:  statePath,
		cfgHolder:  cfgHolder,
		completeFn: completeFn,
		state:      st,
	}
}

// Config 返回当前生效的 HumanLikeConfig（叠加运行期 /humanlike on|off 覆盖）。
func (s *Service) Config() config.HumanLikeConfig {
	var cfg config.HumanLikeConfig
	if s.cfgHolder != nil {
		if snap := s.cfgHolder.Get(); snap != nil {
			cfg = snap.HumanLike
		}
	}
	s.mu.Lock()
	override := s.enabledOver
	s.mu.Unlock()
	if override != nil {
		cfg.Enabled = *override
	}
	return cfg
}

// Enabled 判断拟人陪伴子系统当前是否处于激活状态。
func (s *Service) Enabled() bool {
	return s.Config().Enabled
}

// SetEnabledOverride 设置或清除运行期拟人开关覆盖（传 nil 恢复跟随 config.yaml）。
func (s *Service) SetEnabledOverride(enabled *bool) {
	s.mu.Lock()
	if enabled == nil {
		s.enabledOver = nil
	} else {
		v := *enabled
		s.enabledOver = &v
	}
	s.mu.Unlock()
}

// Reload 从磁盘重载状态文件（供 /reload 热重载调用）。
func (s *Service) Reload() {
	loaded := loadStateFile(s.statePath, time.Now())
	s.mu.Lock()
	s.state = loaded
	s.mu.Unlock()
}

// PromptBlock 返回注入系统提示词 Section 2 动态区的心境块；未开启时返回空串。
func (s *Service) PromptBlock(now time.Time) string {
	cfg := s.Config()
	if !cfg.Enabled || !cfg.Mood.Enabled {
		return ""
	}
	snap := s.MoodSnapshot(now)
	return snap.formatPromptBlock()
}

// MoodSnapshot 返回按当前时间完成半衰期衰减后的只读情绪快照。
func (s *Service) MoodSnapshot(now time.Time) MoodSnapshot {
	cfg := s.Config()
	s.mu.Lock()
	st := s.state
	s.mu.Unlock()
	return st.decayAt(now, cfg.Mood)
}

// StatusText 渲染供 /humanlike 斜杠指令查看的当前拟人子系统运行摘要。
func (s *Service) StatusText(now time.Time) string {
	cfg := s.Config()
	snap := s.MoodSnapshot(now)
	var sb strings.Builder
	stateLabel := "开启"
	if !cfg.Enabled {
		stateLabel = "关闭"
	}
	fmt.Fprintf(&sb, "HumanLike 拟人子系统：%s\n", stateLabel)
	fmt.Fprintf(
		&sb,
		"- 出站模式: %s（闲聊上限 %d 气泡 / <= %d 字 / 去短句句号=%t）\n",
		cfg.Delivery.Mode,
		cfg.Delivery.MaxBubbles,
		cfg.Delivery.BurstMaxRunes,
		cfg.Delivery.StripCasualPeriod,
	)
	if cfg.Mood.Enabled {
		fmt.Fprintf(
			&sb,
			"- 当前心境: %s（愉悦 %.2f / 俏皮 %.2f / 精力 %.2f）\n",
			snap.MoodLabel,
			snap.Valence,
			snap.Playfulness,
			snap.Energy,
		)
		if snap.CurrentContext != "" {
			fmt.Fprintf(&sb, "- 情绪余温: %s\n", snap.CurrentContext)
		}
		fmt.Fprintf(&sb, "- 记挂事项: %d 条", len(snap.OpenThreads))
	}
	return strings.TrimSpace(sb.String())
}

// ObserveC2CTurn 在私聊轮次结算后节流触发一次异步后台情绪微调，绝不阻塞回复路径。
func (s *Service) ObserveC2CTurn(ctx context.Context, userText, assistantText string) {
	cfg := s.Config()
	if !cfg.Enabled || !cfg.Mood.Enabled || s.completeFn == nil {
		return
	}
	userExcerpt := strings.TrimSpace(userText)
	replyExcerpt := strings.TrimSpace(assistantText)
	if userExcerpt == "" && replyExcerpt == "" {
		return
	}

	now := time.Now()
	s.mu.Lock()
	tooSoon := !s.lastModelUpd.IsZero() && now.Sub(s.lastModelUpd) < moodUpdateMinInterval
	prev := s.state
	s.mu.Unlock()
	if tooSoon {
		return
	}
	if !s.updating.CompareAndSwap(false, true) {
		return
	}

	go func() {
		defer s.updating.Store(false)
		s.updateMoodAsync(ctx, prev, userExcerpt, replyExcerpt, cfg.Mood)
	}()
}

func (s *Service) updateMoodAsync(
	parentCtx context.Context,
	prev MoodState,
	userText string,
	assistantText string,
	moodCfg config.HumanLikeMoodConfig,
) {
	runCtx, cancel := context.WithTimeout(parentCtx, moodUpdateTimeout)
	defer cancel()

	now := time.Now()
	decayed := prev.decayAt(now, moodCfg)

	var existingThreads []string
	for _, th := range decayed.OpenThreads {
		existingThreads = append(existingThreads, fmt.Sprintf("- %s: %s", th.Topic, th.Note))
	}
	threadsBlock := "（无）"
	if len(existingThreads) > 0 {
		threadsBlock = strings.Join(existingThreads, "\n")
	}

	sysPrompt := "你是后台情绪状态更新器，只输出严格 JSON。" +
		"根据刚才这轮私聊对话，微调伴侣的实时心境（valence -1..1, playfulness 0..1），" +
		"保留仍在意的小挂念（openThreads 最多 4 条，不要无中生有，已完结的移除）。"
	userPrompt := fmt.Sprintf(
		"当前时间: %s\n当前心境: %s (valence=%.2f, playfulness=%.2f)\n现有挂念:\n%s\n\n"+
			"用户刚说: %s\n伴侣刚回: %s",
		now.Format("2006-01-02 15:04"),
		decayed.MoodLabel,
		decayed.Valence,
		decayed.Playfulness,
		threadsBlock,
		platform.TruncateRunes(userText, moodPromptMaxExcerpt),
		platform.TruncateRunes(assistantText, moodPromptMaxExcerpt),
	)

	raw, err := s.completeFn(runCtx, sysPrompt, userPrompt, moodUpdateSchema)
	if err != nil {
		if runCtx.Err() == nil {
			slog.Debug("humanlike mood update skipped", "error", err)
		}
		return
	}

	var parsed struct {
		Valence        float64 `json:"valence"`
		Playfulness    float64 `json:"playfulness"`
		MoodLabel      string  `json:"moodLabel"`
		CurrentContext string  `json:"currentContext"`
		OpenThreads    []struct {
			Topic    string `json:"topic"`
			Note     string `json:"note"`
			TTLHours int    `json:"ttlHours"`
		} `json:"openThreads"`
	}
	cleaned := extractJSONObject(raw)
	if err := json.Unmarshal([]byte(cleaned), &parsed); err != nil {
		slog.Debug("humanlike mood decode failed", "error", err)
		return
	}

	next := MoodState{
		Valence:        clampFloat(parsed.Valence, -1.0, 1.0),
		Playfulness:    clampFloat(parsed.Playfulness, 0.0, 1.0),
		MoodLabel:      platform.TruncateRunes(strings.TrimSpace(parsed.MoodLabel), 16),
		CurrentContext: platform.TruncateRunes(strings.TrimSpace(parsed.CurrentContext), 120),
		UpdatedAt:      now.UTC(),
	}
	if next.MoodLabel == "" {
		next.MoodLabel = decayed.MoodLabel
	}
	for _, item := range parsed.OpenThreads {
		topic := platform.TruncateRunes(strings.TrimSpace(item.Topic), 40)
		note := platform.TruncateRunes(strings.TrimSpace(item.Note), 100)
		if topic == "" {
			continue
		}
		ttl := item.TTLHours
		if ttl <= 0 || ttl > 72 {
			ttl = defaultThreadTTLHours
		}
		next.OpenThreads = append(next.OpenThreads, OpenThread{
			Topic:     topic,
			Note:      note,
			ExpiresAt: now.Add(time.Duration(ttl) * time.Hour).UTC(),
		})
		if len(next.OpenThreads) >= maxOpenThreads {
			break
		}
	}

	if saveErr := saveStateFile(s.statePath, next); saveErr != nil {
		slog.Warn("save humanlike state failed", "error", saveErr)
	}
	s.mu.Lock()
	s.state = next
	s.lastModelUpd = now
	s.mu.Unlock()
}

func extractJSONObject(raw string) string {
	trimmed := strings.TrimSpace(raw)
	start := strings.IndexByte(trimmed, '{')
	end := strings.LastIndexByte(trimmed, '}')
	if start >= 0 && end > start {
		return trimmed[start : end+1]
	}
	return trimmed
}
