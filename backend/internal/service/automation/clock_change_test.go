package automation

import (
	"slices"
	"testing"
	"time"
)

// A time the spring clock change skips runs when the clocks jump: not an hour
// early, not an hour late, and not lost (ao://decisions/dec_ec31756b).
func TestRunsSkippedBySpringForwardHappenWhenTheClocksJump(t *testing.T) {
	const half = ";BYMINUTE=0,30;BYSECOND=0"
	for _, test := range []struct {
		name, rule, zone, from, to string
		want                       []string
	}{
		{
			name: "daily 02:30 in Chicago", zone: "America/Chicago",
			rule: "FREQ=DAILY;BYHOUR=2;BYMINUTE=30;BYSECOND=0", from: "2027-03-13 00:00", to: "2027-03-16 00:00",
			want: []string{"13 02:30 CST", "14 03:00 CDT", "15 02:30 CDT"},
		},
		{
			name: "every 30 minutes from midnight to 05:00", zone: "America/Chicago",
			rule: "FREQ=HOURLY;BYHOUR=0,1,2,3,4" + half, from: "2027-03-13 23:00", to: "2027-03-14 06:00",
			want: []string{"14 00:00 CST", "14 00:30 CST", "14 01:00 CST", "14 01:30 CST", "14 03:00 CDT", "14 03:30 CDT", "14 04:00 CDT", "14 04:30 CDT"},
		},
		{
			name: "every 30 minutes from 02:00 to 05:00", zone: "America/Chicago",
			rule: "FREQ=HOURLY;BYHOUR=2,3,4" + half, from: "2027-03-14 00:00", to: "2027-03-14 06:00",
			want: []string{"14 03:00 CDT", "14 03:30 CDT", "14 04:00 CDT", "14 04:30 CDT"},
		},
		{
			name: "a window that ends at 03:00 runs once", zone: "America/Chicago",
			rule: "FREQ=HOURLY;BYHOUR=2" + half, from: "2027-03-14 00:00", to: "2027-03-15 00:00",
			want: []string{"14 03:00 CDT"},
		},
		{
			name: "Berlin", zone: "Europe/Berlin",
			rule: "FREQ=DAILY;BYHOUR=2;BYMINUTE=30;BYSECOND=0", from: "2027-03-27 00:00", to: "2027-03-30 00:00",
			want: []string{"27 02:30 CET", "28 03:00 CEST", "29 02:30 CEST"},
		},
		{
			name: "Sydney", zone: "Australia/Sydney",
			rule: "FREQ=DAILY;BYHOUR=2;BYMINUTE=30;BYSECOND=0", from: "2027-10-03 00:00", to: "2027-10-04 00:00",
			want: []string{"03 03:00 AEDT"},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			loc, err := time.LoadLocation(test.zone)
			if err != nil {
				t.Fatalf("LoadLocation: %v", err)
			}
			at := func(value string) time.Time {
				parsed, err := time.ParseInLocation("2006-01-02 15:04", value, loc)
				if err != nil {
					t.Fatalf("parse %q: %v", value, err)
				}
				return parsed
			}
			schedule, err := CanonicalizeSchedule(ScheduleInput{RRule: test.rule, Timezone: test.zone}, at(test.from))
			if err != nil {
				t.Fatalf("CanonicalizeSchedule: %v", err)
			}
			var got []string
			for next := schedule.NextRunAt; next.Before(at(test.to)); {
				got = append(got, next.In(loc).Format("02 15:04 MST"))
				if next, err = NextOccurrence(schedule.RRuleText, test.zone, next); err != nil {
					t.Fatalf("NextOccurrence: %v", err)
				}
			}
			if !slices.Equal(got, test.want) {
				t.Fatalf("runs = %v, want %v", got, test.want)
			}
		})
	}
}

// The scheduler asks for the newest due time, which must not be due before the
// clocks have jumped.
func TestSkippedRunIsNotDueBeforeTheClocksJump(t *testing.T) {
	const rule = "DTSTART;TZID=America/Chicago:20270301T000000\nRRULE:FREQ=DAILY;BYHOUR=2;BYMINUTE=30;BYSECOND=0"
	jump := time.Date(2027, 3, 14, 8, 0, 0, 0, time.UTC) // 03:00 CDT
	for _, test := range []struct {
		now, want time.Time
	}{
		{jump.Add(-time.Second), time.Date(2027, 3, 13, 8, 30, 0, 0, time.UTC)},
		{jump, jump},
		{jump.Add(12 * time.Hour), jump},
	} {
		got, err := latestOccurrence(rule, "America/Chicago", test.now)
		if err != nil || !got.Equal(test.want) {
			t.Errorf("latestOccurrence at %s = %s, %v; want %s", test.now, got, err, test.want)
		}
	}
}

// An end date still stops the search at the same instant.
func TestEndDateOnTheClockChangeDay(t *testing.T) {
	// UNTIL is 02:45 CST by the old offset, before the 03:00 CDT jump.
	const rule = "DTSTART;TZID=America/Chicago:20270313T000000\nRRULE:FREQ=DAILY;BYHOUR=2;BYMINUTE=30;BYSECOND=0;UNTIL=20270314T075900Z"
	got, err := NextOccurrence(rule, "America/Chicago", time.Date(2027, 3, 13, 12, 0, 0, 0, time.UTC))
	if err == nil {
		t.Fatalf("next = %s, want no run after the end", got)
	}
}
