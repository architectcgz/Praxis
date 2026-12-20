// Package proactive 提供纯 Go 5 段 Cron 解析、基于 SQLite 的持久化定时调度器与默认开启的主动关怀心跳循环。
package proactive

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// cronSpec 表示已校验解析的标准 5 段 Cron 表达式（分 时 日 月 周）。
type cronSpec struct {
	minute [60]bool
	hour   [24]bool
	dom    [32]bool // 1..31
	month  [13]bool // 1..12
	dow    [7]bool  // 0..6 (Sunday=0)
	domAny bool
	dowAny bool
}

// parseCron 解析标准 5 段 Cron 表达式，支持 *、*/step、a-b、a-b/step 与逗号列表；周日接受 0 或 7。
func parseCron(expr string) (cronSpec, error) {
	fields := strings.Fields(strings.TrimSpace(expr))
	if len(fields) != 5 {
		return cronSpec{}, errors.New("cron expression must have exactly 5 fields (minute hour day month weekday)")
	}
	var spec cronSpec
	if err := parseCronField(fields[0], 0, 59, false, spec.minute[:]); err != nil {
		return cronSpec{}, fmt.Errorf("cron minute: %w", err)
	}
	if err := parseCronField(fields[1], 0, 23, false, spec.hour[:]); err != nil {
		return cronSpec{}, fmt.Errorf("cron hour: %w", err)
	}
	spec.domAny = fields[2] == "*"
	if err := parseCronField(fields[2], 1, 31, false, spec.dom[:]); err != nil {
		return cronSpec{}, fmt.Errorf("cron day-of-month: %w", err)
	}
	if err := parseCronField(fields[3], 1, 12, false, spec.month[:]); err != nil {
		return cronSpec{}, fmt.Errorf("cron month: %w", err)
	}
	spec.dowAny = fields[4] == "*"
	if err := parseCronField(fields[4], 0, 7, true, spec.dow[:]); err != nil {
		return cronSpec{}, fmt.Errorf("cron day-of-week: %w", err)
	}
	return spec, nil
}

// nextAfter 计算严格晚于 after 的下一次触发时间（在 after 所属时区下按分钟精度推进）。
func (s cronSpec) nextAfter(after time.Time) (time.Time, bool) {
	loc := after.Location()
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := t.AddDate(4, 0, 0)

	for t.Before(limit) {
		if !s.month[int(t.Month())] {
			t = time.Date(t.Year(), t.Month()+1, 1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.matchDay(t) {
			t = time.Date(t.Year(), t.Month(), t.Day()+1, 0, 0, 0, 0, loc)
			continue
		}
		if !s.hour[t.Hour()] {
			t = time.Date(t.Year(), t.Month(), t.Day(), t.Hour()+1, 0, 0, 0, loc)
			continue
		}
		if !s.minute[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}

func (s cronSpec) matchDay(t time.Time) bool {
	domMatch := s.dom[t.Day()]
	dowMatch := s.dow[int(t.Weekday())]
	if s.domAny && s.dowAny {
		return true
	}
	if s.domAny {
		return dowMatch
	}
	if s.dowAny {
		return domMatch
	}
	// 标准 Vixie Cron 语义：日与周均显式受限时取并集。
	return domMatch || dowMatch
}

func parseCronField(raw string, minVal, maxVal int, wrapSunday bool, dst []bool) error {
	parts := strings.Split(raw, ",")
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if part == "" {
			return errors.New("empty list item")
		}
		step := 1
		rangePart := part
		if lhs, rhs, hasStep := strings.Cut(part, "/"); hasStep {
			n, err := strconv.Atoi(rhs)
			if err != nil || n <= 0 {
				return fmt.Errorf("invalid step %q", rhs)
			}
			step = n
			rangePart = lhs
		}

		start, end := minVal, maxVal
		switch {
		case rangePart == "*":
			if wrapSunday {
				end = 6
			}
		case strings.Contains(rangePart, "-"):
			loStr, hiStr, _ := strings.Cut(rangePart, "-")
			lo, err1 := strconv.Atoi(loStr)
			hi, err2 := strconv.Atoi(hiStr)
			if err1 != nil || err2 != nil || lo < minVal || hi > maxVal || lo > hi {
				return fmt.Errorf("invalid range %q", rangePart)
			}
			start, end = lo, hi
		default:
			v, err := strconv.Atoi(rangePart)
			if err != nil || v < minVal || v > maxVal {
				return fmt.Errorf("value %q out of bounds [%d,%d]", rangePart, minVal, maxVal)
			}
			start, end = v, v
			if strings.Contains(part, "/") {
				end = maxVal
				if wrapSunday {
					end = 6
				}
			}
		}

		for v := start; v <= end; v += step {
			idx := v
			if wrapSunday && idx == 7 {
				idx = 0
			}
			dst[idx] = true
		}
	}
	return nil
}

// inQuietHours 判断 now 是否落在 HH:MM-HH:MM 免打扰区间内（支持跨午夜如 23:00-08:30）。
func inQuietHours(now time.Time, window string) bool {
	window = strings.TrimSpace(window)
	if window == "" {
		return false
	}
	startStr, endStr, ok := strings.Cut(window, "-")
	if !ok {
		return false
	}
	startMin, ok1 := parseClockMinutes(strings.TrimSpace(startStr))
	endMin, ok2 := parseClockMinutes(strings.TrimSpace(endStr))
	if !ok1 || !ok2 || startMin == endMin {
		return false
	}
	cur := now.Hour()*60 + now.Minute()
	if startMin < endMin {
		return cur >= startMin && cur < endMin
	}
	return cur >= startMin || cur < endMin
}

func parseClockMinutes(value string) (int, bool) {
	if len(value) != 5 || value[2] != ':' {
		return 0, false
	}
	h, err1 := strconv.Atoi(value[:2])
	m, err2 := strconv.Atoi(value[3:])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return 0, false
	}
	return h*60 + m, true
}
