package humanlike

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"time"

	"praxis/internal/config"
)

const (
	stateFileName       = "state.json"
	baselineValence     = 0.25
	baselinePlayfulness = 0.45
	maxOpenThreads      = 4
)

// OpenThread 记录跨轮或跨天尚未完结的轻量挂念，供后续自然回扣与主动关怀使用。
type OpenThread struct {
	Topic     string    `json:"topic"`
	Note      string    `json:"note"`
	ExpiresAt time.Time `json:"expiresAt"`
}

// MoodState 表示落盘在 <DataRoot>/humanlike/state.json 的快变量情绪与挂念状态。
type MoodState struct {
	Valence        float64      `json:"valence"`
	Playfulness    float64      `json:"playfulness"`
	MoodLabel      string       `json:"moodLabel"`
	CurrentContext string       `json:"currentContext"`
	OpenThreads    []OpenThread `json:"openThreads,omitempty"`
	UpdatedAt      time.Time    `json:"updatedAt"`
}

// MoodSnapshot 表示按当前时刻做完半衰期衰减与昼夜精力计算后的只读情绪视图。
type MoodSnapshot struct {
	Valence        float64
	Playfulness    float64
	Energy         float64
	TimeVibe       string
	MoodLabel      string
	CurrentContext string
	OpenThreads    []OpenThread
	UpdatedAt      time.Time
}

func defaultMoodState(now time.Time) MoodState {
	return MoodState{
		Valence:     baselineValence,
		Playfulness: baselinePlayfulness,
		MoodLabel:   "轻松自在",
		UpdatedAt:   now.UTC(),
	}
}

func (s MoodState) decayAt(now time.Time, cfg config.HumanLikeMoodConfig) MoodSnapshot {
	energy, timeVibe := circadianEnergy(now)
	dtHours := 0.0
	if !s.UpdatedAt.IsZero() && now.After(s.UpdatedAt) {
		dtHours = now.Sub(s.UpdatedAt).Hours()
	}

	valHalf := cfg.ValenceHalfLifeHours
	if valHalf <= 0 {
		valHalf = 4.0
	}
	playHalf := cfg.PlayfulnessHalfLifeHours
	if playHalf <= 0 {
		playHalf = 6.0
	}

	val := decayHalfLife(s.Valence, baselineValence, dtHours, valHalf)
	play := decayHalfLife(s.Playfulness, baselinePlayfulness, dtHours, playHalf)

	label := strings.TrimSpace(s.MoodLabel)
	ctxNote := strings.TrimSpace(s.CurrentContext)
	if dtHours > valHalf*2 {
		label = baselineMoodLabel(now)
		ctxNote = ""
	}
	if label == "" {
		label = baselineMoodLabel(now)
	}

	activeThreads := make([]OpenThread, 0, len(s.OpenThreads))
	for _, th := range s.OpenThreads {
		if strings.TrimSpace(th.Topic) == "" {
			continue
		}
		if !th.ExpiresAt.IsZero() && !now.Before(th.ExpiresAt) {
			continue
		}
		activeThreads = append(activeThreads, th)
	}

	return MoodSnapshot{
		Valence:        clampFloat(val, -1.0, 1.0),
		Playfulness:    clampFloat(play, 0.0, 1.0),
		Energy:         energy,
		TimeVibe:       timeVibe,
		MoodLabel:      label,
		CurrentContext: ctxNote,
		OpenThreads:    activeThreads,
		UpdatedAt:      s.UpdatedAt,
	}
}

func (m MoodSnapshot) formatPromptBlock() string {
	var sb strings.Builder
	fmt.Fprintf(
		&sb,
		"- 当前心境: %s（愉悦度 %.2f，俏皮度 %.2f，精力 %.2f — %s）\n",
		m.MoodLabel,
		m.Valence,
		m.Playfulness,
		m.Energy,
		m.TimeVibe,
	)
	if m.CurrentContext != "" {
		fmt.Fprintf(&sb, "- 刚才聊到的余温: %s\n", m.CurrentContext)
	}
	if len(m.OpenThreads) > 0 {
		sb.WriteString("- 顺手记挂的小事（合适时可自然提起，不要硬套）:\n")
		for _, th := range m.OpenThreads {
			if th.Note != "" {
				fmt.Fprintf(&sb, "  - %s：%s\n", th.Topic, th.Note)
			} else {
				fmt.Fprintf(&sb, "  - %s\n", th.Topic)
			}
		}
	}
	return strings.TrimSpace(sb.String())
}

func decayHalfLife(current, baseline, dtHours, halfLifeHours float64) float64 {
	if dtHours <= 0 || halfLifeHours <= 0 {
		return current
	}
	factor := math.Pow(0.5, dtHours/halfLifeHours)
	return baseline + (current-baseline)*factor
}

func circadianEnergy(localNow time.Time) (float64, string) {
	h := localNow.Hour()
	switch {
	case h >= 0 && h < 6:
		return 0.30, "深夜困倦安静，语调放慢放轻"
	case h >= 6 && h < 9:
		return 0.58, "清晨刚醒，轻柔带点懒洋洋"
	case h >= 9 && h < 12:
		return 0.85, "上午清醒利落"
	case h >= 12 && h < 14:
		return 0.72, "午间松弛，顺嘴惦记吃没吃饭"
	case h >= 14 && h < 18:
		return 0.80, "午后从容在线"
	case h >= 18 && h < 22:
		return 0.70, "傍晚放松，带点下班后的烟火气"
	default:
		return 0.48, "夜深慢慢收尾，语气轻软下来"
	}
}

func baselineMoodLabel(localNow time.Time) string {
	h := localNow.Hour()
	switch {
	case h >= 0 && h < 6:
		return "犯困但还陪着醒着"
	case h >= 6 && h < 9:
		return "刚醒来有点懒"
	case h >= 22:
		return "夜深放松下来"
	default:
		return "轻松自在"
	}
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}

func loadStateFile(path string, now time.Time) MoodState {
	raw, err := os.ReadFile(path)
	if err != nil {
		return defaultMoodState(now)
	}
	var st MoodState
	if json.Unmarshal(raw, &st) != nil {
		return defaultMoodState(now)
	}
	st.Valence = clampFloat(st.Valence, -1.0, 1.0)
	st.Playfulness = clampFloat(st.Playfulness, 0.0, 1.0)
	if strings.TrimSpace(st.MoodLabel) == "" {
		st.MoodLabel = "轻松自在"
	}
	return st
}

func saveStateFile(path string, st MoodState) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(encoded); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}
