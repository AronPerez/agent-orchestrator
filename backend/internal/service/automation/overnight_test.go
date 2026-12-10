package automation

import (
	"encoding/json"
	"os"
	"slices"
	"testing"
	"time"
)

// editorWindow is one case of testdata/overnight_windows.json. The desktop's
// automation-schedule.overnight.test.ts proves the editor writes RRule for these
// fields; here the daemon proves what that rule does.
type editorWindow struct {
	Name       string   `json:"name"`
	Every      int      `json:"every"`
	FromHour   int      `json:"fromHour"`
	ToHour     int      `json:"toHour"`
	Days       []string `json:"days"`
	StartDate  string   `json:"startDate"`
	RunsPerDay int      `json:"runsPerDay"`
	RRule      string   `json:"rrule"`
}

func editorWindows(t *testing.T) []editorWindow {
	t.Helper()
	raw, err := os.ReadFile("testdata/overnight_windows.json")
	if err != nil {
		t.Fatal(err)
	}
	var windows []editorWindow
	if err := json.Unmarshal(raw, &windows); err != nil {
		t.Fatal(err)
	}
	return windows
}

// weekOfRuns is what a window means: it starts on each chosen weekday, and what
// falls after midnight still belongs to that start day.
func weekOfRuns(window editorWindow) []string {
	span := (window.ToHour - window.FromHour + 24) % 24
	if span == 0 {
		span = 24
	}
	weekdays := map[string]time.Weekday{"MO": time.Monday, "TU": time.Tuesday, "WE": time.Wednesday, "TH": time.Thursday, "FR": time.Friday, "SA": time.Saturday, "SU": time.Sunday}
	var runs []string
	for _, day := range window.Days {
		for minute := window.FromHour * 60; minute < (window.FromHour+span)*60; minute += window.Every {
			weekday := (weekdays[day] + time.Weekday(minute/(24*60))) % 7
			runs = append(runs, weekday.String()+" "+time.Date(2000, 1, 1, 0, minute%(24*60), 0, 0, time.UTC).Format("15:04"))
		}
	}
	slices.Sort(runs)
	return runs
}

// runsBetween walks the rule as the scheduler does, one next run at a time.
func runsBetween(t *testing.T, rule string, after, before time.Time) []time.Time {
	t.Helper()
	var runs []time.Time
	for at := after; ; {
		next, err := NextOccurrence(rule, "America/Chicago", at)
		if err != nil {
			t.Fatalf("NextOccurrence: %v", err)
		}
		if !next.Before(before) {
			return runs
		}
		runs = append(runs, next.In(after.Location()))
		at = next
	}
}

// Letting the weekday list pick calendar days again, so a Friday night also runs
// early on Friday, must make this test fail.
func TestEditorWindowsRunOnTheDayTheyStart(t *testing.T) {
	loc := chicago(t)
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, loc)
	for _, window := range editorWindows(t) {
		t.Run(window.Name, func(t *testing.T) {
			// Saving it keeps the rule the editor wrote, anchor and all.
			preview, err := PreviewSchedule(ScheduleInput{RRule: window.RRule, Timezone: "America/Chicago"}, now, nil)
			if err != nil {
				t.Fatalf("PreviewSchedule: %v", err)
			}
			if preview.RunsPerDay != window.RunsPerDay {
				t.Errorf("runsPerDay = %d, want %d", preview.RunsPerDay, window.RunsPerDay)
			}
			stored := preview.Schedule.RRuleText

			// A whole week, Monday to Monday, away from any clock change.
			monday := time.Date(2027, 1, 18, 0, 0, 0, 0, loc)
			var got []string
			for _, run := range runsBetween(t, stored, monday.Add(-time.Second), monday.AddDate(0, 0, 7)) {
				got = append(got, run.Format("Monday 15:04"))
			}
			slices.Sort(got)
			if want := weekOfRuns(window); !slices.Equal(got, want) {
				t.Fatalf("a week of runs = %v, want %v", got, want)
			}

			// The preview lists the same runs the scheduler will claim.
			at := now
			for i, run := range preview.NextRuns {
				next, err := NextOccurrence(stored, "America/Chicago", at)
				if err != nil || !next.Equal(run) {
					t.Fatalf("preview run %d = %s, scheduler says %s, %v", i, run, next, err)
				}
				at = next
			}
		})
	}
}

// A start date is a calendar date: the first run is on or after it.
func TestEditorWindowStartDate(t *testing.T) {
	loc := chicago(t)
	for _, window := range editorWindows(t) {
		if window.StartDate == "" {
			continue
		}
		preview, err := PreviewSchedule(ScheduleInput{RRule: window.RRule, Timezone: "America/Chicago"}, time.Date(2026, 12, 9, 12, 0, 0, 0, loc), nil)
		if err != nil {
			t.Fatalf("PreviewSchedule: %v", err)
		}
		var got []string
		for _, run := range preview.NextRuns {
			got = append(got, run.In(loc).Format("2006-01-02 15:04"))
		}
		// Saturday 9 January is the tail of Friday night, then Friday the 15th.
		want := []string{"2027-01-09 00:00", "2027-01-09 01:00", "2027-01-15 22:00", "2027-01-15 23:00", "2027-01-16 00:00"}
		if !slices.Equal(got, want) {
			t.Fatalf("first runs = %v, want %v", got, want)
		}
	}
}

// Spring folds the missing hour into the jump and autumn runs the repeated hour
// once, with the Saturday night still ending on Sunday.
func TestEditorWindowOverAClockChange(t *testing.T) {
	loc := chicago(t)
	var rule string
	for _, window := range editorWindows(t) {
		if window.Name == "saturday night over a clock change" {
			rule = window.RRule
		}
	}
	for _, night := range []struct {
		name     string
		saturday time.Time
		want     []string
	}{
		{"spring", time.Date(2027, 3, 13, 12, 0, 0, 0, loc), []string{"Sat 22:00 CST", "Sat 23:00 CST", "Sun 00:00 CST", "Sun 01:00 CST", "Sun 03:00 CDT"}},
		{"autumn", time.Date(2027, 11, 6, 12, 0, 0, 0, loc), []string{"Sat 22:00 CDT", "Sat 23:00 CDT", "Sun 00:00 CDT", "Sun 01:00 CDT", "Sun 02:00 CST", "Sun 03:00 CST"}},
	} {
		t.Run(night.name, func(t *testing.T) {
			var got []string
			for _, run := range runsBetween(t, rule, night.saturday, night.saturday.AddDate(0, 0, 2)) {
				got = append(got, run.Format("Mon 15:04 MST"))
			}
			if !slices.Equal(got, night.want) {
				t.Fatalf("runs = %v, want %v", got, night.want)
			}
		})
	}
}

// Counting a single day again, which an interval can step over, must make this
// test fail.
func TestPreviewRunsPerDayIsTheBusiestDay(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 7, 0, 0, chicago(t))
	for rule, want := range map[string]int{
		"FREQ=HOURLY;INTERVAL=2":                                                     12,
		"FREQ=HOURLY;INTERVAL=2;BYDAY=FR":                                            12,
		"FREQ=MINUTELY;INTERVAL=30":                                                  48,
		"FREQ=MINUTELY;INTERVAL=90":                                                  16,
		"FREQ=HOURLY;INTERVAL=5":                                                     5, // 4 or 5, by the day.
		"FREQ=HOURLY;INTERVAL=48":                                                    1,
		"FREQ=DAILY;INTERVAL=2":                                                      1,
		"FREQ=DAILY;INTERVAL=3;BYHOUR=9,17;BYMINUTE=0":                               2,
		"FREQ=WEEKLY;INTERVAL=2;BYDAY=MO;BYHOUR=9;BYMINUTE=0":                        1,
		"FREQ=MONTHLY;INTERVAL=2;BYMONTHDAY=7;BYHOUR=9":                              1,
		"FREQ=YEARLY;INTERVAL=3;BYMONTH=1;BYMONTHDAY=1":                              1,
		"FREQ=HOURLY;BYDAY=MO;BYHOUR=9,10;BYMINUTE=0,30":                             4,
		"FREQ=HOURLY;INTERVAL=2;UNTIL=20261207T235959":                               12,
		"DTSTART;TZID=America/Chicago:20260101T233000\nRRULE:FREQ=HOURLY;INTERVAL=2": 12,
	} {
		preview, err := PreviewSchedule(ScheduleInput{RRule: rule, Timezone: "America/Chicago"}, now, nil)
		if err != nil {
			t.Errorf("PreviewSchedule(%q): %v", rule, err)
			continue
		}
		if preview.RunsPerDay != want {
			t.Errorf("runsPerDay(%q) = %d, want %d", rule, preview.RunsPerDay, want)
		}
	}
}
