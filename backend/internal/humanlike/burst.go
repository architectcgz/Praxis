// Package humanlike 提供独立、可开关的拟人陪伴子系统，涵盖双模出站分条节奏与半衰期情绪状态机。
package humanlike

import (
	"math/rand/v2"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"praxis/internal/config"
)

const (
	casualPeriodMaxRunes = 45
	minSentenceSplitLen  = 10
)

// BurstBubble 表示拟人多气泡连发计划中的单条短消息及其发送前打字停顿。
type BurstBubble struct {
	Text  string
	Delay time.Duration
}

// ShouldStreamImmediate 判断当前输出是否应立刻切回单气泡原生流式（如代码块、列表、长文或工作工具轮次）。
func ShouldStreamImmediate(
	text string,
	cfg config.HumanLikeDeliveryConfig,
	hasWorkTool bool,
) bool {
	switch cfg.Mode {
	case config.HumanLikeDeliveryStream:
		return true
	case config.HumanLikeDeliveryBurst:
		return false
	}
	if hasWorkTool {
		return true
	}
	if cfg.BurstMaxRunes > 0 && utf8.RuneCountInString(text) > cfg.BurstMaxRunes {
		return true
	}
	return looksStructuredOrTechnical(text)
}

// PlanBurst 将自然闲聊回复按口语边界拆分为 1..maxBubbles 条短气泡，并附加拟人打字停顿与短句去句号处理。
func PlanBurst(
	reply string,
	maxBubbles int,
	cfg config.HumanLikeDeliveryConfig,
) []BurstBubble {
	trimmed := strings.TrimSpace(reply)
	if trimmed == "" {
		return nil
	}
	if maxBubbles <= 0 {
		maxBubbles = cfg.MaxBubbles
	}
	if maxBubbles <= 0 {
		maxBubbles = 1
	}
	if maxBubbles == 1 || looksStructuredOrTechnical(trimmed) {
		text := trimmed
		if cfg.StripCasualPeriod && !looksStructuredOrTechnical(text) {
			text = stripCasualPeriod(text)
		}
		return []BurstBubble{{Text: text}}
	}

	parts := splitParagraphLines(trimmed)
	if len(parts) == 1 && maxBubbles > 1 {
		parts = splitCasualSentences(parts[0], maxBubbles)
	}
	parts = coalesceParts(parts, maxBubbles)

	bubbles := make([]BurstBubble, 0, len(parts))
	for i, part := range parts {
		text := strings.TrimSpace(part)
		if text == "" {
			continue
		}
		if cfg.StripCasualPeriod {
			text = stripCasualPeriod(text)
		}
		var delay time.Duration
		if i > 0 {
			delay = typingDelay(utf8.RuneCountInString(text), cfg)
		}
		bubbles = append(bubbles, BurstBubble{
			Text:  text,
			Delay: delay,
		})
	}
	return bubbles
}

// StickerPause 返回在文字气泡收尾后追加表情包前的自然短停顿。
func StickerPause() time.Duration {
	return time.Duration(350+rand.IntN(350)) * time.Millisecond
}

func looksStructuredOrTechnical(text string) bool {
	if strings.Contains(text, "```") {
		return true
	}
	for _, rawLine := range strings.Split(text, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "# ") ||
			strings.HasPrefix(line, "## ") ||
			strings.HasPrefix(line, "### ") ||
			strings.HasPrefix(line, "- ") ||
			strings.HasPrefix(line, "* ") ||
			strings.HasPrefix(line, "| ") ||
			startsWithNumberedList(line) {
			return true
		}
	}
	return false
}

func startsWithNumberedList(line string) bool {
	i := 0
	for i < len(line) && line[i] >= '0' && line[i] <= '9' {
		i++
	}
	if i == 0 || i > 3 || i+1 >= len(line) {
		return false
	}
	return (line[i] == '.' || line[i] == ')') && line[i+1] == ' '
}

func splitParagraphLines(text string) []string {
	var out []string
	for _, rawLine := range strings.Split(text, "\n") {
		if trimmed := strings.TrimSpace(rawLine); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func splitCasualSentences(line string, maxBubbles int) []string {
	if utf8.RuneCountInString(line) < minSentenceSplitLen*2 {
		return []string{line}
	}
	runes := []rune(line)
	var segments []string
	start := 0
	for i := 0; i < len(runes); i++ {
		if !isSentenceBreak(runes, i) {
			continue
		}
		end := i + 1
		for end < len(runes) && isTrailingClosingPunct(runes[end]) {
			end++
		}
		seg := strings.TrimSpace(string(runes[start:end]))
		if utf8.RuneCountInString(seg) >= minSentenceSplitLen {
			segments = append(segments, seg)
			start = end
			i = end - 1
		}
	}
	if start < len(runes) {
		tail := strings.TrimSpace(string(runes[start:]))
		if tail != "" {
			if len(segments) > 0 && utf8.RuneCountInString(tail) < 6 {
				segments[len(segments)-1] = segments[len(segments)-1] + tail
			} else {
				segments = append(segments, tail)
			}
		}
	}
	if len(segments) <= 1 {
		return []string{line}
	}
	return coalesceParts(segments, maxBubbles)
}

func isSentenceBreak(runes []rune, idx int) bool {
	r := runes[idx]
	switch r {
	case '。', '！', '？', '!', '?':
		return idx+1 < len(runes)
	case '…':
		return idx+1 < len(runes) && runes[idx+1] != '…'
	default:
		return false
	}
}

func isTrailingClosingPunct(r rune) bool {
	switch r {
	case '”', '」', '』', ')', '）', '～', '~':
		return true
	default:
		return false
	}
}

func coalesceParts(parts []string, maxBubbles int) []string {
	if len(parts) <= maxBubbles {
		return parts
	}
	out := make([]string, 0, maxBubbles)
	out = append(out, parts[:maxBubbles-1]...)
	out = append(out, strings.Join(parts[maxBubbles-1:], "\n"))
	return out
}

func stripCasualPeriod(text string) string {
	if utf8.RuneCountInString(text) > casualPeriodMaxRunes {
		return text
	}
	if strings.Contains(text, "http://") || strings.Contains(text, "https://") {
		return text
	}
	if !strings.HasSuffix(text, "。") || strings.HasSuffix(text, "。。") {
		return text
	}
	trimmed := strings.TrimSuffix(text, "。")
	if strings.TrimSpace(trimmed) == "" {
		return text
	}
	last, _ := utf8.DecodeLastRuneInString(trimmed)
	if unicode.IsDigit(last) {
		return text
	}
	return trimmed
}

func typingDelay(runeCount int, cfg config.HumanLikeDeliveryConfig) time.Duration {
	baseMS := cfg.MinDelayMS + runeCount*cfg.PerRuneDelayMS
	if cfg.MaxDelayMS > 0 && baseMS > cfg.MaxDelayMS {
		baseMS = cfg.MaxDelayMS
	}
	if baseMS <= 0 {
		return 0
	}
	spread := max(baseMS/5, 1)
	jitter := rand.IntN(spread*2+1) - spread
	ms := max(baseMS+jitter, cfg.MinDelayMS)
	if cfg.MaxDelayMS > 0 && ms > cfg.MaxDelayMS {
		ms = cfg.MaxDelayMS
	}
	return time.Duration(ms) * time.Millisecond
}
