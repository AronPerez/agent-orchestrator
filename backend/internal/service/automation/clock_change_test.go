package automation

import (
	"context"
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

// A next run stored before skipped times moved to the clock jump sits on the
// other side of it: later in Europe and Australia, earlier in the Americas.
func TestNextRunStoredBeforeTheChangeStillRunsOnce(t *testing.T) {
	const daily = "\nRRULE:FREQ=DAILY;BYHOUR=2;BYMINUTE=30;BYSECOND=0"
	utc := func(day, hour, minute int) time.Time { return time.Date(2027, 3, day, hour, minute, 0, 0, time.UTC) }
	berlin := "DTSTART;TZID=Europe/Berlin:20270301T000000" + daily
	chicago := "DTSTART;TZID=America/Chicago:20270301T000000" + daily
	for _, test := range []struct {
		name, rule, zone string
		stored           time.Time
		lastRun          *time.Time
		ticks            []time.Time
		ran              time.Time
		next             time.Time
		ended            bool
	}{
		{
			// The jump is 01:00 UTC; the old rules said 03:30 CEST, 01:30 UTC.
			name: "stored late", rule: berlin, zone: "Europe/Berlin", stored: utc(28, 1, 30), lastRun: ptr(utc(27, 1, 30)),
			ticks: []time.Time{utc(28, 1, 30)}, ran: utc(28, 1, 0), next: utc(29, 0, 30),
		},
		{
			name: "stored late on the last day", rule: berlin + ";UNTIL=20270328T215959Z", zone: "Europe/Berlin",
			stored: utc(28, 1, 30), lastRun: ptr(utc(27, 1, 30)),
			ticks: []time.Time{utc(28, 1, 30), utc(28, 2, 0)}, ran: utc(28, 1, 0), ended: true,
		},
		{
			// The jump is 08:00 UTC; the old rules said 01:30 CST, 07:30 UTC.
			name: "stored early", rule: chicago, zone: "America/Chicago", stored: utc(14, 7, 30), lastRun: ptr(utc(13, 8, 30)),
			ticks: []time.Time{utc(14, 7, 30), utc(14, 7, 45), utc(14, 8, 0)}, ran: utc(14, 8, 0), next: utc(15, 7, 30),
		},
		{
			name: "stored early, never run", rule: chicago, zone: "America/Chicago", stored: utc(14, 7, 30),
			ticks: []time.Time{utc(14, 7, 30), utc(14, 8, 0)}, ran: utc(14, 8, 0), next: utc(15, 7, 30),
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			store, spawner, svc := guarded(test.rule)
			rec := store.automations["automation-1"]
			rec.Timezone, rec.NextRunAt, rec.LastRunAt = test.zone, test.stored, test.lastRun
			store.automations["automation-1"] = rec
			for _, at := range test.ticks {
				if err := svc.Tick(context.Background(), at.Add(5*time.Second)); err != nil {
					t.Fatalf("Tick at %s: %v", at, err)
				}
			}
			runs := newRuns(store)
			if len(spawner.calls) != 1 || len(runs) != 1 || !runs[0].ScheduledFor.Equal(test.ran) {
				t.Fatalf("starts = %d, runs = %+v; want one for %s", len(spawner.calls), runs, test.ran)
			}
			rec = store.automations["automation-1"]
			if test.ended {
				if rec.EndedAt == nil {
					t.Fatalf("schedule did not end: %+v", rec)
				}
			} else if !rec.NextRunAt.Equal(test.next) {
				t.Fatalf("next = %s, want %s", rec.NextRunAt, test.next)
			}
		})
	}
}

func ptr(t time.Time) *time.Time { return &t }
