package schedule

import (
	"sort"
	"time"

	"schedule/internal/openapi"
)

const (
	defaultRangeWindow  = 7 * 24 * time.Hour
	maxRangeOccurrences = 10000
)

func (s *ScheduleService) GetSchedulesInRange(from, to *time.Time) ([]openapi.ScheduleOccurrence, error) {
	now := time.Now().UTC()

	rangeFrom := now
	if from != nil {
		rangeFrom = from.UTC()
	}
	rangeTo := now.Add(defaultRangeWindow)
	if to != nil {
		rangeTo = to.UTC()
	}
	if !rangeTo.After(rangeFrom) {
		return nil, badRequest("to 必须晚于 from")
	}

	list, err := s.store.GetSchedules()
	if err != nil {
		return nil, err
	}

	result := make([]openapi.ScheduleOccurrence, 0)
	for i := range list {
		item := &list[i]
		switch item.Type {
		case typeOneTime:
			if occ, ok := matchOneTimeInRange(item, rangeFrom, rangeTo); ok {
				result = append(result, occ)
			}
		case typeTimeRange:
			if occ, ok := matchTimeRangeInRange(item, rangeFrom, rangeTo); ok {
				result = append(result, occ)
			}
		case typeRecurring:
			expanded, err := expandRecurringInRange(item, rangeFrom, rangeTo, maxRangeOccurrences-len(result))
			if err != nil {
				return nil, err
			}
			result = append(result, expanded...)
		}
		if len(result) > maxRangeOccurrences {
			return nil, badRequest("查询时间范围内展开的日程实例过多，请缩小查询范围")
		}
	}

	sortScheduleOccurrences(result)
	return result, nil
}

func matchOneTimeInRange(item *openapi.Schedule, from, to time.Time) (openapi.ScheduleOccurrence, bool) {
	if item.HappenTime == nil {
		return openapi.ScheduleOccurrence{}, false
	}
	t := item.HappenTime.UTC()
	if t.Before(from) || !t.Before(to) {
		return openapi.ScheduleOccurrence{}, false
	}
	return openapi.ScheduleOccurrence{
		ScheduleId:  item.Id,
		Title:       item.Title,
		Description: item.Description,
		Type:        item.Type,
		Priority:    item.Priority,
		Done:        item.Done,
		OccurAt:     t,
	}, true
}

func matchTimeRangeInRange(item *openapi.Schedule, from, to time.Time) (openapi.ScheduleOccurrence, bool) {
	switch {
	case item.StartAt != nil && item.EndAt != nil:
		start := item.StartAt.UTC()
		end := item.EndAt.UTC()
		if end.Before(start) {
			return openapi.ScheduleOccurrence{}, false
		}
		if start.Equal(end) {
			if start.Before(from) || !start.Before(to) {
				return openapi.ScheduleOccurrence{}, false
			}
		} else {
			if !start.Before(to) || !end.After(from) {
				return openapi.ScheduleOccurrence{}, false
			}
		}
		return openapi.ScheduleOccurrence{
			ScheduleId:  item.Id,
			Title:       item.Title,
			Description: item.Description,
			Type:        item.Type,
			Priority:    item.Priority,
			Done:        item.Done,
			OccurAt:     start,
			StartAt:     &start,
			EndAt:       &end,
		}, true

	case item.StartAt != nil:
		start := item.StartAt.UTC()
		if !start.Before(to) {
			return openapi.ScheduleOccurrence{}, false
		}
		return openapi.ScheduleOccurrence{
			ScheduleId:  item.Id,
			Title:       item.Title,
			Description: item.Description,
			Type:        item.Type,
			Priority:    item.Priority,
			Done:        item.Done,
			OccurAt:     start,
			StartAt:     &start,
		}, true

	case item.EndAt != nil:
		end := item.EndAt.UTC()
		if !end.After(from) {
			return openapi.ScheduleOccurrence{}, false
		}
		return openapi.ScheduleOccurrence{
			ScheduleId:  item.Id,
			Title:       item.Title,
			Description: item.Description,
			Type:        item.Type,
			Priority:    item.Priority,
			Done:        item.Done,
			OccurAt:     end,
			EndAt:       &end,
		}, true

	default:
		return openapi.ScheduleOccurrence{}, false
	}
}

func expandRecurringInRange(item *openapi.Schedule, from, to time.Time, remainingCap int) ([]openapi.ScheduleOccurrence, error) {
	rec := item.Recurrence
	if rec == nil || rec.StartAt.IsZero() {
		return nil, nil
	}
	if !isSupportedFrequency(rec.Frequency) {
		return nil, nil
	}
	if rec.Count != nil && *rec.Count < 1 {
		return nil, nil
	}
	if !rec.StartAt.Before(to) {
		return nil, nil
	}
	if rec.Until != nil && rec.Until.Before(from) {
		return nil, nil
	}

	interval := int(rec.Interval)
	if interval < 1 {
		interval = 1
	}
	loc := loadRecurrenceLocation(rec.Timezone)
	startInLoc := rec.StartAt.In(loc)

	step := estimateStartStep(rec, startInLoc, interval, loc, from)
	if rec.Count != nil && step >= int(*rec.Count) {
		step = int(*rec.Count) - 1
	}
	for step > 0 {
		candidate := rawOccurrenceAtStep(rec.StartAt, startInLoc, rec.Frequency, interval, loc, step)
		if candidate.Before(from) {
			break
		}
		step--
	}

	completed := make(map[int32]struct{}, len(rec.CompletedIndices))
	for _, idx := range rec.CompletedIndices {
		completed[idx] = struct{}{}
	}

	var occurrences []openapi.ScheduleOccurrence
	for {
		if rec.Count != nil && step >= int(*rec.Count) {
			break
		}
		candidate := rawOccurrenceAtStep(rec.StartAt, startInLoc, rec.Frequency, interval, loc, step)
		if rec.Until != nil && candidate.After(*rec.Until) {
			break
		}
		if !candidate.Before(to) {
			break
		}
		if !candidate.Before(from) {
			if len(occurrences) >= remainingCap {
				return nil, badRequest("查询时间范围内展开的日程实例过多，请缩小查询范围")
			}
			occIdx := int32(step + 1)
			_, isDone := completed[occIdx]
			occurrences = append(occurrences, openapi.ScheduleOccurrence{
				ScheduleId:      item.Id,
				Title:           item.Title,
				Description:     item.Description,
				Type:            item.Type,
				Priority:        item.Priority,
				Done:            isDone,
				OccurAt:         candidate.UTC(),
				OccurrenceIndex: &occIdx,
			})
		}
		step++
	}

	return occurrences, nil
}

func isSupportedFrequency(freq string) bool {
	switch freq {
	case "daily", "weekly", "monthly", "yearly":
		return true
	default:
		return false
	}
}

func loadRecurrenceLocation(tz string) *time.Location {
	if tz == "" {
		return time.UTC
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return time.UTC
	}
	return loc
}

func estimateStartStep(rec *openapi.Recurrence, startInLoc time.Time, interval int, loc *time.Location, from time.Time) int {
	if !rec.StartAt.Before(from) {
		return 0
	}

	var est int
	switch rec.Frequency {
	case "daily":
		diffDays := int((from.Unix() - rec.StartAt.Unix()) / 86400)
		est = diffDays/interval - 2
	case "weekly":
		diffDays := int((from.Unix() - rec.StartAt.Unix()) / 86400)
		est = diffDays/(interval*7) - 2
	case "monthly":
		fy, fm, _ := from.In(loc).Date()
		sy, sm, _ := startInLoc.Date()
		diffMonths := (fy-sy)*12 + int(fm-sm)
		est = diffMonths/interval - 2
	case "yearly":
		fy, _, _ := from.In(loc).Date()
		sy, _, _ := startInLoc.Date()
		diffYears := fy - sy
		est = diffYears/interval - 2
	default:
		return 0
	}

	if est < 0 {
		return 0
	}
	return est
}

// 计算第 step 次（0-based）发生的原始时间点，严格对齐前端挂钟锚定与月末截断逻辑。
func rawOccurrenceAtStep(startAt, startInLoc time.Time, frequency string, interval int, loc *time.Location, step int) time.Time {
	if step == 0 {
		return startAt
	}

	units := step * interval
	sy, sm, sd := startInLoc.Date()
	hour, min, sec := startInLoc.Clock()
	nsec := startInLoc.Nanosecond()

	switch frequency {
	case "daily":
		return time.Date(sy, sm, sd+units, hour, min, sec, nsec, loc)
	case "weekly":
		return time.Date(sy, sm, sd+units*7, hour, min, sec, nsec, loc)
	case "monthly":
		return shiftWallByMonths(sy, sm, sd, hour, min, sec, nsec, units, loc)
	case "yearly":
		return shiftWallByMonths(sy, sm, sd, hour, min, sec, nsec, units*12, loc)
	default:
		return startAt
	}
}

func shiftWallByMonths(year int, month time.Month, day, hour, min, sec, nsec, monthDelta int, loc *time.Location) time.Time {
	totalMonths := int(month-1) + monthDelta
	targetYear := year + totalMonths/12
	targetMonth := time.Month(totalMonths%12 + 1)
	maxDay := daysInMonth(targetYear, targetMonth)
	clampedDay := day
	if clampedDay > maxDay {
		clampedDay = maxDay
	}
	return time.Date(targetYear, targetMonth, clampedDay, hour, min, sec, nsec, loc)
}

func daysInMonth(year int, month time.Month) int {
	return time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC).Day()
}

// 按发生时间升序排列；时间相同时按优先级降序、日程 ID 升序、发生序号升序排列。
func sortScheduleOccurrences(list []openapi.ScheduleOccurrence) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := &list[i], &list[j]
		if !a.OccurAt.Equal(b.OccurAt) {
			return a.OccurAt.Before(b.OccurAt)
		}
		if a.Priority != b.Priority {
			return a.Priority > b.Priority
		}
		if a.ScheduleId != b.ScheduleId {
			return a.ScheduleId < b.ScheduleId
		}
		var aIdx, bIdx int32
		if a.OccurrenceIndex != nil {
			aIdx = *a.OccurrenceIndex
		}
		if b.OccurrenceIndex != nil {
			bIdx = *b.OccurrenceIndex
		}
		return aIdx < bIdx
	})
}
