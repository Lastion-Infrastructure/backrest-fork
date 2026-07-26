package protoutil_test

import (
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
	"github.com/garethgeorge/backrest/internal/protoutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestResolveSchedule(t *testing.T) {
	// Use Local time to match ResolveSchedule's ParseInLocation(time.Now().Location())
	// ensuring cron expression and reference time are in same zone.
	now := time.Date(2023, 10, 1, 10, 0, 0, 0, time.Local) // Sunday, Oct 1st 2023 10:00 Local

	tests := []struct {
		name        string
		schedule    *v1.Schedule
		lastRan     time.Time
		curTime     time.Time
		expected    time.Time
		expectError bool
	}{
		{
			name: "MaxFrequencyDays - 1 day",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_MaxFrequencyDays{
					MaxFrequencyDays: 1,
				},
			},
			lastRan:  now.Add(-24 * time.Hour),
			curTime:  now,
			expected: now.Add(24 * time.Hour),
		},
		{
			name: "Cron - Every minute",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_Cron{
					Cron: "* * * * *",
				},
			},
			lastRan:  now,
			curTime:  now,
			expected: now.Add(1 * time.Minute),
		},
		{
			name: "Cron - Sunday (0) - Should work",
			schedule: &v1.Schedule{
				Clock: v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_Cron{
					Cron: "0 10 * * 0", // 10:00 AM on Sunday
				},
			},
			lastRan: now.Add(-1 * time.Hour),
			curTime: now,
			// now is Sunday 10:00:00.
			// If we are exactly at scheduled time, Next() usually returns next slot?
			// Let's assume next slot is next week.
			expected: now.Add(7 * 24 * time.Hour),
		},
		{
			// now is Sunday 10:00; +1h = 11:00, inside [09:00, 12:00) -> no-op.
			name: "RunWindow - already inside window is a no-op",
			schedule: &v1.Schedule{
				Clock:    v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 9 * 60, EndMinute: 12 * 60},
			},
			lastRan:  now,
			curTime:  now,
			expected: now.Add(1 * time.Hour),
		},
		{
			// curTime is Sunday 05:00; +1h = 06:00, before the 09:00-17:00 window -> deferred to
			// 09:00 the same day.
			name: "RunWindow - defers to later window opening same day",
			schedule: &v1.Schedule{
				Clock:    v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 9 * 60, EndMinute: 17 * 60},
			},
			lastRan:  time.Date(2023, 10, 1, 5, 0, 0, 0, time.Local),
			curTime:  time.Date(2023, 10, 1, 5, 0, 0, 0, time.Local),
			expected: time.Date(2023, 10, 1, 9, 0, 0, 0, time.Local),
		},
		{
			// curTime is Sunday 17:30; +1h = 18:30, after the 09:00-17:00 window closed for the
			// day -> deferred to 09:00 the next day (Monday).
			name: "RunWindow - defers to next day once window has closed",
			schedule: &v1.Schedule{
				Clock:    v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 9 * 60, EndMinute: 17 * 60},
			},
			lastRan:  time.Date(2023, 10, 1, 17, 30, 0, 0, time.Local),
			curTime:  time.Date(2023, 10, 1, 17, 30, 0, 0, time.Local),
			expected: time.Date(2023, 10, 2, 9, 0, 0, 0, time.Local),
		},
		{
			// A 22:00-06:00 window wraps past midnight; 23:00 already falls inside it -> no-op.
			name: "RunWindow - wraps past midnight, inside window",
			schedule: &v1.Schedule{
				Clock:    v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 22 * 60, EndMinute: 6 * 60},
			},
			lastRan:  time.Date(2023, 10, 1, 22, 0, 0, 0, time.Local),
			curTime:  time.Date(2023, 10, 1, 22, 0, 0, 0, time.Local),
			expected: time.Date(2023, 10, 1, 23, 0, 0, 0, time.Local),
		},
		{
			// Same wrapping window, but curTime+1h=10:00 falls outside [22:00, 06:00) -> deferred
			// forward to 22:00 the same day.
			name: "RunWindow - wraps past midnight, outside window",
			schedule: &v1.Schedule{
				Clock:    v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 22 * 60, EndMinute: 6 * 60},
			},
			lastRan:  time.Date(2023, 10, 1, 9, 0, 0, 0, time.Local),
			curTime:  time.Date(2023, 10, 1, 9, 0, 0, 0, time.Local),
			expected: time.Date(2023, 10, 1, 22, 0, 0, 0, time.Local),
		},
		{
			// now is Sunday; a Mon-Fri window means the computed Sunday 11:00 occurrence must
			// defer to Monday 09:00.
			name: "RunWindow - weekday filter skips disallowed day",
			schedule: &v1.Schedule{
				Clock:    v1.Schedule_CLOCK_LOCAL,
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window: &v1.Schedule_RunWindow{
					StartMinute: 9 * 60,
					EndMinute:   17 * 60,
					Weekdays:    []int32{1, 2, 3, 4, 5}, // Mon-Fri
				},
			},
			lastRan:  now,
			curTime:  now,
			expected: time.Date(2023, 10, 2, 9, 0, 0, 0, time.Local), // Monday
		},
		{
			// CLOCK_LAST_RUN_TIME interaction: t is derived from lastRan (08:30), so
			// next = 08:30+1h = 09:30, which already falls inside [09:00, 17:00) -> no-op. This
			// is independent of curTime, which is a different day entirely.
			name: "RunWindow - interacts with CLOCK_LAST_RUN_TIME",
			schedule: &v1.Schedule{
				Clock:    v1.Schedule_CLOCK_LAST_RUN_TIME,
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 9 * 60, EndMinute: 17 * 60},
			},
			lastRan:  time.Date(2023, 10, 1, 8, 30, 0, 0, time.Local),
			curTime:  time.Date(2023, 10, 5, 3, 0, 0, 0, time.Local),
			expected: time.Date(2023, 10, 1, 9, 30, 0, 0, time.Local),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := protoutil.ResolveSchedule(tt.schedule, tt.lastRan, tt.curTime)
			if tt.expectError {
				assert.Error(t, err)
			} else {
				require.NoError(t, err)
				assert.WithinDuration(t, tt.expected, got, 1*time.Second)
			}
		})
	}
}

func TestValidateSchedule(t *testing.T) {
	tests := []struct {
		name          string
		schedule      *v1.Schedule
		expectError   bool
		errorContains string
	}{
		{
			name: "Valid Cron (0)",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "0 10 * * 0"},
			},
			expectError: false,
		},
		{
			name: "Invalid Cron (7) - Validation Error",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_Cron{Cron: "0 10 * * 7"},
			},
			expectError:   true,
			errorContains: "check for DOW=7 usage",
		},
		{
			name: "Valid Frequency",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyDays{MaxFrequencyDays: 1},
			},
			expectError: false,
		},
		{
			name: "Valid run window",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 300, EndMinute: 540, Weekdays: []int32{1, 2, 3}},
			},
			expectError: false,
		},
		{
			name: "Run window start_minute out of range",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 1440, EndMinute: 60},
			},
			expectError:   true,
			errorContains: "start_minute",
		},
		{
			name: "Run window end_minute out of range",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 0, EndMinute: 1441},
			},
			expectError:   true,
			errorContains: "end_minute",
		},
		{
			name: "Run window start equals end",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 300, EndMinute: 300},
			},
			expectError:   true,
			errorContains: "must differ",
		},
		{
			name: "Run window weekday out of range",
			schedule: &v1.Schedule{
				Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 1},
				Window:   &v1.Schedule_RunWindow{StartMinute: 0, EndMinute: 60, Weekdays: []int32{7}},
			},
			expectError:   true,
			errorContains: "weekday",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := protoutil.ValidateSchedule(tt.schedule)
			if tt.expectError {
				assert.Error(t, err)
				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

func transactionalTimeEqual(t1, t2 time.Time) bool {
	return t1.Equal(t2)
}

func TestForecastSchedule(t *testing.T) {
	now := time.Date(2023, 10, 1, 10, 0, 0, 0, time.Local) // Sunday

	t.Run("cron - hourly occurrences over 6 hours", func(t *testing.T) {
		sched := &v1.Schedule{
			Clock:    v1.Schedule_CLOCK_LOCAL,
			Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"}, // top of every hour
		}
		// until is exclusive: [now, now+6h) covers 11:00..15:00, five occurrences (16:00 excluded).
		occurrences := protoutil.ForecastSchedule(sched, now, now, now.Add(6*time.Hour), 50)
		require.Len(t, occurrences, 5)
		for i, occ := range occurrences {
			want := time.Date(2023, 10, 1, 11+i, 0, 0, 0, time.Local)
			assert.WithinDuration(t, want, occ, time.Second)
		}
	})

	t.Run("respects max", func(t *testing.T) {
		sched := &v1.Schedule{
			Clock:    v1.Schedule_CLOCK_LOCAL,
			Schedule: &v1.Schedule_Cron{Cron: "0 * * * *"},
		}
		occurrences := protoutil.ForecastSchedule(sched, now, now, now.Add(24*time.Hour), 3)
		assert.Len(t, occurrences, 3)
	})

	t.Run("disabled schedule yields no occurrences", func(t *testing.T) {
		sched := &v1.Schedule{Schedule: &v1.Schedule_Disabled{Disabled: true}}
		occurrences := protoutil.ForecastSchedule(sched, now, now, now.Add(24*time.Hour), 50)
		assert.Empty(t, occurrences)
	})

	t.Run("interval schedule respects run window across multiple days", func(t *testing.T) {
		sched := &v1.Schedule{
			Clock:    v1.Schedule_CLOCK_LOCAL,
			Schedule: &v1.Schedule_MaxFrequencyHours{MaxFrequencyHours: 6},
			Window:   &v1.Schedule_RunWindow{StartMinute: 5 * 60, EndMinute: 9 * 60},
		}
		occurrences := protoutil.ForecastSchedule(sched, now, now, now.Add(72*time.Hour), 50)
		require.NotEmpty(t, occurrences)
		for _, occ := range occurrences {
			m := occ.Hour()*60 + occ.Minute()
			assert.GreaterOrEqual(t, m, 5*60)
			assert.Less(t, m, 9*60)
		}
	})
}
