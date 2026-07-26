package protoutil

import (
	"errors"
	"fmt"
	"slices"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/gitploy-io/cronexpr"
)

var ErrScheduleDisabled = errors.New("never")

// ResolveSchedule resolves a schedule to the next time it should run based on last execution.
// note that this is different from backup behavior which is always relative to the current time.
func ResolveSchedule(sched *v1.Schedule, lastRan time.Time, curTime time.Time) (time.Time, error) {
	var t time.Time
	switch sched.GetClock() {
	case v1.Schedule_CLOCK_DEFAULT, v1.Schedule_CLOCK_LOCAL:
		t = curTime.Local()
	case v1.Schedule_CLOCK_UTC:
		t = curTime.UTC()
	case v1.Schedule_CLOCK_LAST_RUN_TIME:
		t = lastRan
	default:
		return time.Time{}, fmt.Errorf("unknown clock type: %v", sched.GetClock().String())
	}

	var next time.Time
	switch s := sched.GetSchedule().(type) {
	case *v1.Schedule_Disabled, nil:
		return time.Time{}, ErrScheduleDisabled
	case *v1.Schedule_MaxFrequencyDays:
		next = t.Add(time.Duration(s.MaxFrequencyDays) * 24 * time.Hour)
	case *v1.Schedule_MaxFrequencyHours:
		next = t.Add(time.Duration(s.MaxFrequencyHours) * time.Hour)
	case *v1.Schedule_Cron:
		cron, err := cronexpr.ParseInLocation(s.Cron, time.Now().Location().String())
		if err != nil {
			return time.Time{}, fmt.Errorf("parse cron %q: %w", s.Cron, err)
		}
		if cron.Next(t).IsZero() || cron.Next(t).Before(t) {
			return time.Time{}, fmt.Errorf("cron %q may be malformed, next scheduled time is in the past %v", s.Cron, t)
		}
		next = cron.Next(t)
	default:
		return time.Time{}, fmt.Errorf("unknown schedule type: %T", s)
	}

	return applyRunWindow(sched.GetWindow(), next), nil
}

// applyRunWindow advances next to the start of the next allowed run window, if next itself falls
// outside of it. A nil window (the common case) is a no-op.
func applyRunWindow(win *v1.Schedule_RunWindow, next time.Time) time.Time {
	if win == nil {
		return next
	}
	if windowContains(win, next) {
		return next
	}
	return nextWindowStart(win, next)
}

// windowContains reports whether t falls within win's time-of-day range and weekday mask. A
// window whose end_minute is less than start_minute wraps past midnight, e.g. 22:00-06:00.
func windowContains(win *v1.Schedule_RunWindow, t time.Time) bool {
	if weekdays := win.GetWeekdays(); len(weekdays) > 0 && !slices.Contains(weekdays, int32(t.Weekday())) {
		return false
	}
	start, end := int(win.GetStartMinute()), int(win.GetEndMinute())
	m := t.Hour()*60 + t.Minute()
	if start < end {
		return m >= start && m < end
	}
	return m >= start || m < end // wraps past midnight
}

// nextWindowStart returns the start of the next window opening that is not before next, scanning
// up to 8 calendar days forward. Validation guarantees the window is non-empty (start != end) and
// any configured weekday mask is non-empty of valid values, so a match always exists within 7 days.
func nextWindowStart(win *v1.Schedule_RunWindow, next time.Time) time.Time {
	start := int(win.GetStartMinute())
	weekdays := win.GetWeekdays()

	for dayOffset := 0; dayOffset < 8; dayOffset++ {
		day := next.AddDate(0, 0, dayOffset)
		dayStart := time.Date(day.Year(), day.Month(), day.Day(), start/60, start%60, 0, 0, next.Location())
		if dayStart.Before(next) {
			continue // this day's window already opened before next.
		}
		if len(weekdays) > 0 && !slices.Contains(weekdays, int32(dayStart.Weekday())) {
			continue
		}
		return dayStart
	}
	return next // unreachable given validation, but avoid ever returning a zero time.
}

func ValidateSchedule(sched *v1.Schedule) error {
	if err := validateRunWindow(sched.GetWindow()); err != nil {
		return fmt.Errorf("window: %w", err)
	}

	switch s := sched.GetSchedule().(type) {
	case *v1.Schedule_MaxFrequencyDays:
		if s.MaxFrequencyDays < 1 {
			return errors.New("invalid max frequency days")
		}
	case *v1.Schedule_MaxFrequencyHours:
		if s.MaxFrequencyHours < 1 {
			return errors.New("invalid max frequency hours")
		}
	case *v1.Schedule_Cron:
		if s.Cron == "" {
			return errors.New("empty cron expression")
		}
		cron, err := cronexpr.ParseInLocation(s.Cron, time.Now().Location().String())
		if err != nil {
			return fmt.Errorf("invalid cron %q: %w", s.Cron, err)
		}
		if next := cron.Next(time.Now()); next.IsZero() || next.Year() < 2000 {
			return fmt.Errorf("invalid cron %q: next scheduled time is invalid (check for DOW=7 usage)", s.Cron)
		}
	case nil:
		return nil
	case *v1.Schedule_Disabled:
		if !s.Disabled {
			return errors.New("disabled boolean must be set to true")
		}
	default:
		return fmt.Errorf("unknown schedule type: %T", s)
	}
	return nil
}

// ForecastSchedule returns up to max occurrences of sched within [from, until), used to preview
// when a schedule would fire without waiting for it to actually happen. It approximates real
// orchestrator behavior by feeding each computed occurrence back in as both the next curTime and
// (for CLOCK_LAST_RUN_TIME schedules) the next lastRan — in production lastRan only advances once
// a run actually completes, so this assumes each forecasted run completes instantly.
func ForecastSchedule(sched *v1.Schedule, lastRan time.Time, from time.Time, until time.Time, max int) []time.Time {
	var occurrences []time.Time
	cur := from
	last := lastRan
	for len(occurrences) < max {
		next, err := ResolveSchedule(sched, last, cur)
		if err != nil || next.IsZero() {
			break
		}
		if !next.Before(until) {
			break
		}
		if !next.After(cur) {
			break // safety valve against a non-advancing schedule; should not happen.
		}
		occurrences = append(occurrences, next)
		cur = next
		last = next
	}
	return occurrences
}

func validateRunWindow(win *v1.Schedule_RunWindow) error {
	if win == nil {
		return nil
	}
	if win.GetStartMinute() < 0 || win.GetStartMinute() >= 1440 {
		return errors.New("start_minute must be in [0, 1440)")
	}
	if win.GetEndMinute() < 0 || win.GetEndMinute() > 1440 {
		return errors.New("end_minute must be in [0, 1440]")
	}
	if win.GetStartMinute() == win.GetEndMinute() {
		return errors.New("start_minute and end_minute must differ")
	}
	for _, wd := range win.GetWeekdays() {
		if wd < 0 || wd > 6 {
			return fmt.Errorf("weekday %d out of range [0, 6]", wd)
		}
	}
	return nil
}
