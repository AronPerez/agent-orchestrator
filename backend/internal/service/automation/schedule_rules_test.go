package automation

import (
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const weekdayWindow = "FREQ=HOURLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9,10,11,12,13,14,15,16;BYMINUTE=0,30;BYSECOND=0"

func chicago(t *testing.T) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation("America/Chicago")
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

// Refusing UNTIL again, or reading a bare end time as UTC instead of the
// schedule's own zone, must make this test fail.
func TestCanonicalizeScheduleAcceptsAnEndDateInTheScheduleZone(t *testing.T) {
	loc := chicago(t)
	now := time.Date(2026, 12, 7, 10, 10, 0, 0, loc)
	schedule, err := CanonicalizeSchedule(ScheduleInput{RRule: weekdayWindow + ";UNTIL=20261218T235959", Timezone: "America/Chicago"}, now)
	if err != nil {
		t.Fatalf("CanonicalizeSchedule: %v", err)
	}
	if !strings.Contains(schedule.RRuleText, "UNTIL=20261219T055959Z") {
		t.Fatalf("rrule = %q, want the end of 18 December in Chicago", schedule.RRuleText)
	}
	last := time.Date(2026, 12, 18, 16, 30, 0, 0, loc)
	next, err := NextOccurrence(schedule.RRuleText, schedule.Timezone, last.Add(-time.Minute))
	if err != nil || !next.Equal(last) {
		t.Fatalf("last run = %s, %v; want %s", next, err, last)
	}
	if _, err := NextOccurrence(schedule.RRuleText, schedule.Timezone, last); !errors.Is(err, errNoFutureOccurrence) {
		t.Fatalf("after the last run err = %v, want errNoFutureOccurrence", err)
	}
	for rule, want := range map[string]string{
		weekdayWindow + ";UNTIL=20261201T000000": "no future occurrence",
		weekdayWindow + ";COUNT=3":               "COUNT is not supported",
	} {
		if _, err := CanonicalizeSchedule(ScheduleInput{RRule: rule, Timezone: "America/Chicago"}, now); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("CanonicalizeSchedule(%q) err = %v, want %q", rule, err, want)
		}
	}
}

// Dropping the 15-minute floor, or measuring it only between neighbouring runs
// of the same hour, must make this test fail.
func TestCanonicalizeScheduleRefusesRunsCloserThanFifteenMinutes(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 10, 0, 0, time.UTC)
	for _, input := range []ScheduleInput{
		{RRule: "FREQ=MINUTELY;INTERVAL=14"},
		{RRule: "FREQ=HOURLY;BYMINUTE=0,50"},
		{RRule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=0,5"},
		{RRule: "FREQ=DAILY;BYHOUR=23,0;BYMINUTE=0,50"}, // 23:50 then 00:00.
		{Cron: "*/10 * * * *"},
		{Cron: "* * * * *"},
		// Two runs five minutes apart on alternate-week Tuesdays only: measuring
		// from any other anchor date finds no runs at all.
		{RRule: "DTSTART:20261208T090000Z\nRRULE:FREQ=DAILY;INTERVAL=7;BYDAY=TU;BYHOUR=9;BYMINUTE=0,5"},
	} {
		input.Timezone = "UTC"
		if _, err := CanonicalizeSchedule(input, now); err == nil || !strings.Contains(err.Error(), "every 15 minutes") {
			t.Errorf("CanonicalizeSchedule(%+v) err = %v, want the 15-minute floor", input, err)
		}
	}
	for _, input := range []ScheduleInput{
		{RRule: "FREQ=MINUTELY;INTERVAL=15"},
		{Cron: "*/15 * * * *"},
		{Cron: "*/20 9 * * 1-5"},
	} {
		input.Timezone = "UTC"
		if _, err := CanonicalizeSchedule(input, now); err != nil {
			t.Errorf("CanonicalizeSchedule(%+v): %v", input, err)
		}
	}
	// A rule saved before the floor keeps working when only its zone changes.
	if _, err := CanonicalizeSchedule(ScheduleInput{
		RRule: "DTSTART:20261201T090000Z\nRRULE:FREQ=MINUTELY", Timezone: "America/Chicago", AnchorTimezone: "UTC",
	}, now); err != nil {
		t.Fatalf("timezone move of a saved fast rule: %v", err)
	}
	// The spring-forward gap must not make a 30-minute rule look too fast.
	loc := chicago(t)
	if _, err := CanonicalizeSchedule(ScheduleInput{RRule: "FREQ=HOURLY;BYMINUTE=0,30;BYSECOND=0", Timezone: "America/Chicago"},
		time.Date(2027, 3, 14, 1, 40, 0, 0, loc)); err != nil {
		t.Fatalf("30-minute rule before spring forward: %v", err)
	}
}

// Treating a daily or slower rule as frequent would give it the skip rules,
// which must leave existing daily schedules unchanged.
func TestRunInterval(t *testing.T) {
	for _, tc := range []struct {
		rule     string
		interval time.Duration
	}{
		{rule: "FREQ=DAILY;BYHOUR=9;BYMINUTE=15;BYSECOND=0"},
		{rule: "FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9;BYMINUTE=0;BYSECOND=0"},
		{rule: "FREQ=MONTHLY;BYMONTHDAY=31;BYHOUR=9;BYMINUTE=0;BYSECOND=0"},
		{rule: "DTSTART:20261201T090000Z\nRRULE:FREQ=MINUTELY;INTERVAL=1440"},
		{rule: weekdayWindow, interval: 30 * time.Minute},
		{rule: "FREQ=DAILY;BYHOUR=9,17;BYMINUTE=0;BYSECOND=0", interval: 8 * time.Hour},
		{rule: "DTSTART:20261201T090000Z\nRRULE:FREQ=HOURLY", interval: time.Hour},
	} {
		interval, frequent := runInterval(tc.rule, "America/Chicago")
		if frequent != (tc.interval > 0) || (frequent && interval != tc.interval) {
			t.Errorf("runInterval(%q) = %s, %t; want %s", tc.rule, interval, frequent, tc.interval)
		}
	}
}

// The preview must list the same instants the scheduler will use.
func TestPreviewSchedule(t *testing.T) {
	loc := chicago(t)
	now := time.Date(2026, 12, 7, 10, 10, 0, 0, loc)
	at := func(day, hour, minute int) time.Time { return time.Date(2026, 12, day, hour, minute, 0, 0, loc) }
	input := ScheduleInput{RRule: weekdayWindow + ";UNTIL=20261218T235959", Timezone: "America/Chicago"}
	preview, err := PreviewSchedule(input, now, nil)
	if err != nil {
		t.Fatalf("PreviewSchedule: %v", err)
	}
	assertRuns(t, "window", preview.NextRuns, at(7, 10, 30), at(7, 11, 0), at(7, 11, 30), at(7, 12, 0), at(7, 12, 30))
	if preview.RunsPerDay != 16 || preview.EndsAt == nil || !preview.EndsAt.Equal(time.Date(2026, 12, 19, 5, 59, 59, 0, time.UTC)) {
		t.Fatalf("runsPerDay = %d, endsAt = %v", preview.RunsPerDay, preview.EndsAt)
	}
	two := int64(2)
	limited, err := PreviewSchedule(input, now, &two)
	if err != nil || len(limited.NextRuns) != 2 {
		t.Fatalf("with two runs left: %v, %v", limited.NextRuns, err)
	}
	daily, err := PreviewSchedule(ScheduleInput{Cron: "15 9 * * *", Timezone: "America/Chicago"}, now, nil)
	if err != nil || daily.RunsPerDay != 1 || daily.EndsAt != nil {
		t.Fatalf("daily preview = %+v, %v", daily, err)
	}
}

// Computing runs from a fixed offset, or rolling "day 31" into the next month,
// must make this test fail. The UTC instants are hand-derived.
func TestNextRunsAcrossZonesDaylightSavingAndMonthEnds(t *testing.T) {
	utc := func(year int, month time.Month, day, hour, minute int) time.Time {
		return time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
	}
	runs := func(rule, zone string, now time.Time, count int) []time.Time {
		return scheduleRuns(t, ScheduleInput{RRule: rule, Timezone: zone}, now, count)
	}
	// 09:00 Friday in Chicago, then 09:00 Monday either side of the November change.
	assertRuns(t, "fall back", runs("FREQ=WEEKLY;BYDAY=FR,MO;BYHOUR=9;BYMINUTE=0;BYSECOND=0", "America/Chicago", utc(2026, 10, 30, 0, 0), 2),
		utc(2026, 10, 30, 14, 0), utc(2026, 11, 2, 15, 0))
	assertRuns(t, "half-hour zone", runs("FREQ=HOURLY;BYHOUR=9,10;BYMINUTE=0;BYSECOND=0", "Asia/Kolkata", utc(2026, 12, 7, 0, 0), 3),
		utc(2026, 12, 7, 3, 30), utc(2026, 12, 7, 4, 30), utc(2026, 12, 8, 3, 30))
	assertRuns(t, "day 31 skips short months", runs("FREQ=MONTHLY;BYMONTHDAY=31;BYHOUR=9;BYMINUTE=0;BYSECOND=0", "UTC", utc(2027, 1, 1, 0, 0), 3),
		utc(2027, 1, 31, 9, 0), utc(2027, 3, 31, 9, 0), utc(2027, 5, 31, 9, 0))
	assertRuns(t, "window over new year", runs("FREQ=HOURLY;BYHOUR=23,0;BYMINUTE=0;BYSECOND=0", "UTC", utc(2026, 12, 31, 22, 0), 2),
		utc(2026, 12, 31, 23, 0), utc(2027, 1, 1, 0, 0))
}

// A zone-only edit must keep the end on the same local date and time.
func TestRebaseKeepsTheEndDateInTheNewZone(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	moved, err := CanonicalizeSchedule(ScheduleInput{
		RRule:    "DTSTART;TZID=America/Chicago:20261207T000000\nRRULE:" + weekdayWindow + ";UNTIL=20261219T055959Z",
		Timezone: "America/New_York", AnchorTimezone: "America/Chicago",
	}, now)
	if err != nil {
		t.Fatalf("CanonicalizeSchedule: %v", err)
	}
	if !strings.Contains(moved.RRuleText, "UNTIL=20261219T045959Z") {
		t.Fatalf("rrule = %q, want the end of 18 December in New York", moved.RRuleText)
	}
}

func TestRulesTheLibraryCannotExpandAreRefused(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 10, 0, 0, time.UTC)
	for rule, want := range map[string]string{
		"FREQ=YEARLY;BYEASTER=400":                    "BYEASTER",
		"FREQ=DAILY;BYEASTER=0,-81":                   "BYEASTER",
		"FREQ=MONTHLY;BYDAY=8MO":                      "BYDAY",
		"FREQ=MONTHLY;BYDAY=-6FR":                     "BYDAY",
		"FREQ=YEARLY;BYMONTH=12;BYDAY=20MO":           "BYDAY",
		"FREQ=MONTHLY;INTERVAL=9223372036854775807":   "INTERVAL",
		"DTSTART:00000101T090000Z\nRRULE:FREQ=WEEKLY": "DTSTART",
	} {
		if _, err := CanonicalizeSchedule(ScheduleInput{RRule: rule, Timezone: "UTC"}, now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("CanonicalizeSchedule(%q) err = %v, want one naming %s", rule, err, want)
		}
		if _, err := NextOccurrence(rule, "UTC", now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("NextOccurrence(%q) err = %v, want one naming %s", rule, err, want)
		}
		if _, err := latestOccurrence(rule, "UTC", now); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("latestOccurrence(%q) err = %v, want one naming %s", rule, err, want)
		}
		if _, ok := runInterval(rule, "UTC"); ok {
			t.Errorf("runInterval(%q) reported a gap", rule)
		}
	}
	for _, rule := range []string{
		"FREQ=YEARLY;BYEASTER=-80",
		"FREQ=YEARLY;BYEASTER=257",
		"FREQ=MONTHLY;BYDAY=-5FR",
		"FREQ=YEARLY;BYDAY=20MO", // The 20th Monday of the year.
	} {
		if _, err := CanonicalizeSchedule(ScheduleInput{RRule: rule, Timezone: "UTC"}, now); err != nil {
			t.Errorf("CanonicalizeSchedule(%q): %v", rule, err)
		}
	}
}
