// Package automation owns durable recurring-automation behavior.
package automation

import (
	"iter"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"

	rrule "github.com/teambition/rrule-go"
)

// MinInterval is the closest two runs of a new or changed schedule may be:
// every run is a whole agent session.
const MinInterval = 15 * time.Minute

// errNoFutureOccurrence marks a schedule that has run out.
var errNoFutureOccurrence = errors.New("schedule has no future occurrence")

// ScheduleInput is the user-facing schedule choice. Exactly one source is set.
// AnchorTimezone is set only when RRule is a persisted rule being moved to a
// new Timezone, and names the zone its DTSTART anchor was stored in. Such a
// rule is not held to MinInterval, so one saved before the floor keeps working.
type ScheduleInput struct {
	RRule          string
	Cron           string
	Timezone       string
	AnchorTimezone string
}

// Schedule is the canonical durable rule and its first future occurrence.
type Schedule struct {
	RRuleText string
	Timezone  string
	NextRunAt time.Time
}

// CanonicalizeSchedule validates one schedule input and persists its DTSTART
// anchor with the RRULE so interval semantics survive daemon restarts.
func CanonicalizeSchedule(input ScheduleInput, now time.Time) (Schedule, error) {
	rruleText := strings.TrimSpace(input.RRule)
	cronText := strings.TrimSpace(input.Cron)
	if (rruleText == "") == (cronText == "") {
		return Schedule{}, errors.Errorf("exactly one of rrule or cron is required")
	}
	zone := strings.TrimSpace(input.Timezone)
	if zone == "" {
		return Schedule{}, errors.Errorf("timezone is required")
	}
	if zone != "UTC" && !strings.Contains(zone, "/") {
		return Schedule{}, errors.Errorf("timezone %q must be an IANA location", zone)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return Schedule{}, errors.Errorf("load timezone %q: %w", zone, err)
	}
	if cronText != "" {
		rruleText, err = cronToRRule(cronText)
		if err != nil {
			return Schedule{}, err
		}
	}
	if anchorZone := strings.TrimSpace(input.AnchorTimezone); anchorZone != "" && anchorZone != zone {
		rruleText, err = rebaseRRule(rruleText, anchorZone, loc, now)
		if err != nil {
			return Schedule{}, err
		}
	}
	if embedded := embeddedTimezone(rruleText); embedded != "" && embedded != zone {
		return Schedule{}, errors.Errorf("rrule timezone %q conflicts with schedule timezone %q", embedded, zone)
	}

	option, err := rrule.StrToROptionInLocation(rruleText, loc)
	if err != nil {
		return Schedule{}, errors.Errorf("parse rrule: %w", err)
	}
	if option.Freq == rrule.SECONDLY {
		return Schedule{}, errors.Errorf("schedule frequency cannot be faster than one minute")
	}
	if option.Count > 0 {
		return Schedule{}, errors.Errorf("COUNT is not supported; use runsLeft to stop after a number of runs")
	}
	if option.Dtstart.IsZero() {
		option.Dtstart = now.In(loc).Truncate(time.Minute).Add(time.Minute)
	}
	if len(option.Bysecond) > 1 {
		return Schedule{}, errors.Errorf("schedule frequency cannot be faster than one minute")
	}
	rule, err := buildRuns(*option)
	if err != nil {
		return Schedule{}, errors.Errorf("build rrule: %w", err)
	}
	next := rule.after(now)
	if next.IsZero() {
		return Schedule{}, errNoFutureOccurrence
	}
	if input.AnchorTimezone == "" {
		if gap, repeats := shortestGap(*option); repeats && gap < MinInterval {
			return Schedule{}, errors.Errorf("schedule cannot run more than once every 15 minutes")
		}
	}
	return Schedule{RRuleText: option.String(), Timezone: zone, NextRunAt: next.UTC()}, nil
}

// clockPattern is a rule read on its own wall clock: in UTC, so a
// daylight-saving change cannot move a run, and with no end. The anchor keeps its
// date as well as its clock, because which days and weeks an INTERVAL lands on
// depends on it.
func clockPattern(option rrule.ROption) rrule.ROption {
	if start := option.Dtstart; !start.IsZero() {
		option.Dtstart = time.Date(start.Year(), start.Month(), start.Day(), start.Hour(), start.Minute(), start.Second(), 0, time.UTC)
	}
	option.Until = time.Time{}
	return option
}

// shortestGap is the smallest wall-clock distance between two runs of a rule,
// and false for a rule that runs at most once. 200 runs cover two whole days of
// the fastest rule the floor allows.
func shortestGap(option rrule.ROption) (time.Duration, bool) {
	rule, err := buildRule(clockPattern(option))
	if err != nil {
		return 0, false
	}
	next := rule.Iterator()
	previous, more := next()
	var shortest time.Duration
	for i := 0; i < 200 && more; i++ {
		var at time.Time
		if at, more = next(); more {
			if gap := at.Sub(previous); shortest == 0 || gap < shortest {
				shortest = gap
			}
			previous = at
		}
	}
	return shortest, shortest > 0
}

// runsPerDay is the most runs a rule puts on one calendar day: days differ when a
// window runs past midnight, or an interval does not divide a day. 2000 runs
// cover at least 20 days of the fastest rule the floor allows.
func runsPerDay(option rrule.ROption) int {
	rule, err := buildRule(clockPattern(option))
	if err != nil {
		return 0
	}
	next := rule.Iterator()
	var day time.Time
	most, count := 0, 0
	for i := 0; i < 2000; i++ {
		at, more := next()
		if !more {
			break
		}
		if date := at.Truncate(24 * time.Hour); !date.Equal(day) {
			day, count = date, 0
		}
		count++
		most = max(most, count)
	}
	return most
}

// runInterval returns the shortest gap of a stored rule that runs more than once
// a day. Daily and slower rules report false and are never skipped.
func runInterval(rruleText, timezone string) (time.Duration, bool) {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return 0, false
	}
	option, err := rrule.StrToROptionInLocation(rruleText, loc)
	if err != nil {
		return 0, false
	}
	gap, repeats := shortestGap(*option)
	return gap, repeats && gap < 24*time.Hour
}

// Preview is what a schedule would do if it were saved now.
type Preview struct {
	Schedule   Schedule
	NextRuns   []time.Time
	RunsPerDay int
	EndsAt     *time.Time
}

// previewRuns is how many upcoming runs a preview lists.
const previewRuns = 5

// PreviewSchedule validates a schedule as saving it would, and lists its next
// runs. A positive runsLeft also bounds the list.
func PreviewSchedule(input ScheduleInput, now time.Time, runsLeft *int64) (Preview, error) {
	schedule, err := CanonicalizeSchedule(input, now)
	if err != nil {
		return Preview{}, err
	}
	loc, err := time.LoadLocation(schedule.Timezone)
	if err != nil {
		return Preview{}, errors.Errorf("load timezone %q: %w", schedule.Timezone, err)
	}
	option, err := rrule.StrToROptionInLocation(schedule.RRuleText, loc)
	if err != nil {
		return Preview{}, errors.Errorf("parse rrule: %w", err)
	}
	rule, err := buildRuns(*option)
	if err != nil {
		return Preview{}, errors.Errorf("build rrule: %w", err)
	}
	preview := Preview{Schedule: schedule}
	count := previewRuns
	if runsLeft != nil && *runsLeft > 0 && *runsLeft < int64(count) {
		count = int(*runsLeft)
	}
	for at := schedule.NextRunAt; !at.IsZero() && len(preview.NextRuns) < count; at = rule.after(at) {
		preview.NextRuns = append(preview.NextRuns, at.UTC())
	}
	if !option.Until.IsZero() {
		until := option.Until.UTC()
		preview.EndsAt = &until
	}
	preview.RunsPerDay = runsPerDay(*option)
	return preview, nil
}

// runs is when a rule fires. The library expands the plain wall clock (in UTC)
// and each time is placed in the zone here: left to itself it puts a time the
// spring clock change skips an hour early in some zones and an hour late in
// others.
type runs struct {
	pattern *rrule.RRule
	loc     *time.Location
	until   time.Time
}

func buildRuns(option rrule.ROption) (runs, error) {
	// DTSTART carries the zone the wall clock belongs to.
	loc, until := option.Dtstart.Location(), option.Until
	pattern := clockPattern(option)
	if !until.IsZero() {
		// A day's margin bounds the search; the instant itself is checked in all.
		local := until.In(loc)
		pattern.Until = time.Date(local.Year(), local.Month(), local.Day()+1, local.Hour(), local.Minute(), local.Second(), 0, time.UTC)
	}
	rule, err := buildRule(pattern)
	return runs{pattern: rule, loc: loc, until: until}, err
}

// all yields every run in order, from the start of the rule.
func (r runs) all() iter.Seq[time.Time] {
	return func(yield func(time.Time) bool) {
		next := r.pattern.Iterator()
		var last time.Time
		for wall, more := next(); more; wall, more = next() {
			at := atWallClock(wall, r.loc)
			if !r.until.IsZero() && at.After(r.until) {
				return
			}
			// Skipped times fold into the one the clocks jump to.
			if !at.After(last) {
				continue
			}
			last = at
			if !yield(at) {
				return
			}
		}
	}
}

// after is the first run strictly after t, or zero.
func (r runs) after(t time.Time) time.Time {
	for at := range r.all() {
		if at.After(t) {
			return at
		}
	}
	return time.Time{}
}

// latestBy is the newest run at or before t, or zero.
func (r runs) latestBy(t time.Time) time.Time {
	var latest time.Time
	for at := range r.all() {
		if at.After(t) {
			break
		}
		latest = at
	}
	return latest
}

// atWallClock is when loc's clocks show wall (a wall-clock time held in UTC). A
// time the spring change skips happens when the clocks jump, so a run is never
// early or lost.
func atWallClock(wall time.Time, loc *time.Location) time.Time {
	at := time.Date(wall.Year(), wall.Month(), wall.Day(), wall.Hour(), wall.Minute(), wall.Second(), 0, loc)
	shown := time.Date(at.Year(), at.Month(), at.Day(), at.Hour(), at.Minute(), at.Second(), 0, time.UTC)
	if shown.Equal(wall) {
		return at
	}
	// For a skipped time, time.Date answers from either side of the gap,
	// depending on the zone; the zone's boundary there is the jump.
	start, end := at.ZoneBounds()
	if shown.Before(wall) {
		return end
	}
	return start
}

// A far larger INTERVAL overflows the library's month arithmetic.
const maxInterval = 1_000_000

// buildRule is the only way to a rule that will be searched for occurrences. It
// refuses the rules the library cannot finish searching, or panics on.
func buildRule(option rrule.ROption) (*rrule.RRule, error) {
	if err := checkLibraryLimits(option); err != nil {
		return nil, err
	}
	rule, err := rrule.NewRRule(option)
	if err != nil {
		return nil, err
	}
	if neverOccurs(rule.Options) {
		return nil, errors.Errorf("schedule has no future occurrence: its interval never reaches the requested time or position")
	}
	return rule, nil
}

// rrule-go does not check these itself and indexes out of range on them.
func checkLibraryLimits(option rrule.ROption) error {
	for _, offset := range option.Byeaster {
		if offset < -80 || offset > 257 {
			return errors.Errorf("BYEASTER must be between -80 and 257 days from Easter")
		}
	}
	if option.Freq == rrule.MONTHLY || (option.Freq == rrule.YEARLY && len(option.Bymonth) > 0) {
		for _, day := range option.Byweekday {
			if day.N() < -5 || day.N() > 5 {
				return errors.Errorf("BYDAY position within a month must be between -5 and 5")
			}
		}
	}
	if option.Interval > maxInterval {
		return errors.Errorf("INTERVAL must be at most %d", maxInterval)
	}
	if !option.Dtstart.IsZero() && option.Dtstart.Year() < 1 {
		return errors.Errorf("DTSTART year must be 1 or later")
	}
	return nil
}

// neverOccurs reports an hourly or minutely rule that can never fire. The
// library steps by INTERVAL until a time passes BYHOUR and BYMINUTE with no
// iteration limit, so a filter the steps never land on loops forever. A
// BYSETPOS beyond the times in one step selects nothing, which for a minutely
// rule means billions of steps before the library gives up.
func neverOccurs(option rrule.ROption) bool {
	// An omitted BYMINUTE or BYSECOND is one value, taken from DTSTART.
	var stepsPerDay, anchor, timesPerStep int
	switch option.Freq {
	case rrule.HOURLY:
		stepsPerDay, anchor, timesPerStep = 24, option.Dtstart.Hour(), max(len(option.Byminute), 1)*max(len(option.Bysecond), 1)
	case rrule.MINUTELY:
		stepsPerDay, anchor, timesPerStep = 24*60, option.Dtstart.Hour()*60+option.Dtstart.Minute(), max(len(option.Bysecond), 1)
	default:
		return false
	}
	if len(option.Bysetpos) > 0 && !slices.ContainsFunc(option.Bysetpos, func(pos int) bool { return max(pos, -pos) <= timesPerStep }) {
		return true
	}
	// Stepping from the anchor visits exactly the times of day that differ from
	// it by a multiple of gcd(INTERVAL, steps per day).
	stride, rest := stepsPerDay, option.Interval
	for rest != 0 {
		stride, rest = rest, stride%rest
	}
	for step := anchor % stride; step < stepsPerDay; step += stride {
		hour, minuteAllowed := step, true
		if option.Freq == rrule.MINUTELY {
			hour = step / 60
			minuteAllowed = len(option.Byminute) == 0 || slices.Contains(option.Byminute, step%60)
		}
		if minuteAllowed && (len(option.Byhour) == 0 || slices.Contains(option.Byhour, hour)) {
			return false
		}
	}
	return true
}

// rebaseRRule moves a persisted rule's DTSTART anchor into a new timezone.
// Hourly and minutely rules keep the anchor's instant so the cadence continues
// unbroken. Slower rules keep the anchor's local wall-clock time; when that
// pushes an already-started daily or weekly anchor past now, it steps back by
// whole intervals so the first occurrences in the new zone are not skipped.
func rebaseRRule(rruleText, anchorZone string, loc *time.Location, now time.Time) (string, error) {
	anchorLoc, err := time.LoadLocation(anchorZone)
	if err != nil {
		return "", errors.Errorf("load timezone %q: %w", anchorZone, err)
	}
	option, err := rrule.StrToROptionInLocation(rruleText, anchorLoc)
	if err != nil {
		return "", errors.Errorf("parse rrule: %w", err)
	}
	if until := option.Until; !until.IsZero() {
		local := until.In(anchorLoc)
		option.Until = time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), local.Minute(), local.Second(), 0, loc)
	}
	anchor := option.Dtstart
	if anchor.IsZero() {
		return option.String(), nil
	}
	if option.Freq == rrule.HOURLY || option.Freq == rrule.MINUTELY {
		option.Dtstart = anchor.In(loc)
		return option.String(), nil
	}
	started := !anchor.After(now)
	anchor = time.Date(anchor.Year(), anchor.Month(), anchor.Day(), anchor.Hour(), anchor.Minute(), anchor.Second(), 0, loc)
	if started && (option.Freq == rrule.DAILY || option.Freq == rrule.WEEKLY) {
		days := max(option.Interval, 1)
		if option.Freq == rrule.WEEKLY {
			days *= 7
		}
		for anchor.After(now) {
			anchor = anchor.AddDate(0, 0, -days)
		}
	}
	option.Dtstart = anchor
	return option.String(), nil
}

func embeddedTimezone(value string) string {
	const marker = "DTSTART;TZID="
	start := strings.Index(value, marker)
	if start < 0 {
		return ""
	}
	start += len(marker)
	end := strings.IndexByte(value[start:], ':')
	if end < 0 {
		return ""
	}
	return value[start : start+end]
}

// NextOccurrence calculates the first logical occurrence strictly after the
// supplied instant using the persisted anchor and named timezone.
func NextOccurrence(rruleText, timezone string, after time.Time) (time.Time, error) {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return time.Time{}, errors.Errorf("load timezone %q: %w", timezone, err)
	}
	option, err := rrule.StrToROptionInLocation(rruleText, loc)
	if err != nil {
		return time.Time{}, errors.Errorf("parse rrule: %w", err)
	}
	rule, err := buildRuns(*option)
	if err != nil {
		return time.Time{}, errors.Errorf("build rrule: %w", err)
	}
	next := rule.after(after)
	if next.IsZero() {
		return time.Time{}, errNoFutureOccurrence
	}
	return next.UTC(), nil
}

// cronToRRule intentionally accepts the unambiguous minute/hour + optional
// weekday subset used by the desktop presets. Minute and hour may be a number,
// a comma list of numbers, * or a */N step; steps keep cron's clock alignment
// (*/15 is minutes 0, 15, 30 and 45), so they become BYMINUTE/BYHOUR lists
// rather than an INTERVAL that would drift with the start time. Other valid
// cron constructs are rejected instead of being translated with different
// semantics.
func cronToRRule(value string) (string, error) {
	fields := strings.Fields(value)
	if len(fields) != 5 {
		return "", errors.Errorf("cron must contain exactly five fields")
	}
	minutes, err := cronTimeField(fields[0], 59, "minute")
	if err != nil {
		return "", err
	}
	hours, err := cronTimeField(fields[1], 23, "hour")
	if err != nil {
		return "", err
	}
	if fields[2] != "*" || fields[3] != "*" {
		return "", errors.Errorf("cron day-of-month and month must be *")
	}
	// A schedule that fires once a day stays DAILY/WEEKLY, as before. One that
	// fires several times a day iterates hourly with BYHOUR/BYMINUTE picking the
	// wall-clock times, so the desktop never summarizes it as a daily rule.
	freq := "FREQ=DAILY"
	if len(minutes) > 1 || len(hours) > 1 {
		freq = "FREQ=HOURLY"
	}
	parts := []string{freq}
	if fields[4] != "*" {
		days, err := cronWeekdays(fields[4])
		if err != nil {
			return "", err
		}
		if freq == "FREQ=DAILY" {
			parts[0] = "FREQ=WEEKLY"
		}
		parts = append(parts, "BYDAY="+strings.Join(days, ","))
	}
	if len(hours) < 24 {
		parts = append(parts, "BYHOUR="+joinInts(hours))
	}
	parts = append(parts,
		"BYMINUTE="+joinInts(minutes),
		"BYSECOND=0",
	)
	return strings.Join(parts, ";"), nil
}

// cronTimeField expands a minute or hour field into its ascending values. It
// accepts a number, a comma list of numbers, * and */N; ranges, offset steps
// such as 5/15 and mixed lists are rejected.
func cronTimeField(value string, maxValue int, label string) ([]int, error) {
	if value == "*" {
		return cronStepValues(1, maxValue), nil
	}
	if step, ok := strings.CutPrefix(value, "*/"); ok {
		n, err := strconv.Atoi(step)
		if err != nil || n < 1 || n > maxValue {
			return nil, errors.Errorf("cron %s step */N must use N from 1 to %d", label, maxValue)
		}
		return cronStepValues(n, maxValue), nil
	}
	if strings.ContainsAny(value, "/-*") {
		return nil, errors.Errorf("cron %s supports only a number, a comma list of numbers, * or */N", label)
	}
	seen := map[int]bool{}
	for _, token := range strings.Split(value, ",") {
		n, err := boundedInt(token, maxValue, label)
		if err != nil {
			return nil, err
		}
		seen[n] = true
	}
	values := make([]int, 0, len(seen))
	for n := 0; n <= maxValue; n++ {
		if seen[n] {
			values = append(values, n)
		}
	}
	return values, nil
}

func cronStepValues(step, maxValue int) []int {
	values := make([]int, 0, maxValue/step+1)
	for n := 0; n <= maxValue; n += step {
		values = append(values, n)
	}
	return values
}

func joinInts(values []int) string {
	text := make([]string, len(values))
	for i, n := range values {
		text[i] = strconv.Itoa(n)
	}
	return strings.Join(text, ",")
}

func boundedInt(value string, maxValue int, label string) (int, error) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 0 || n > maxValue {
		return 0, errors.Errorf("cron %s must be an integer from 0 to %d", label, maxValue)
	}
	return n, nil
}

func cronWeekdays(value string) ([]string, error) {
	if strings.Contains(value, "/") {
		return nil, errors.Errorf("cron weekday does not support steps")
	}
	seen := map[int]bool{}
	for _, token := range strings.Split(value, ",") {
		bounds := strings.Split(token, "-")
		if len(bounds) > 2 {
			return nil, errors.Errorf("unsupported cron weekday %q", token)
		}
		start, err := boundedInt(bounds[0], 7, "weekday")
		if err != nil {
			return nil, err
		}
		end := start
		if len(bounds) == 2 {
			end, err = boundedInt(bounds[1], 7, "weekday")
			if err != nil {
				return nil, err
			}
			if end < start {
				return nil, errors.Errorf("cron weekday range %q must be ascending", token)
			}
		}
		for day := start; day <= end; day++ {
			seen[day%7] = true
		}
	}
	names := []string{"SU", "MO", "TU", "WE", "TH", "FR", "SA"}
	days := make([]string, 0, len(seen))
	// RFC output is stable Monday through Sunday.
	for _, day := range []int{1, 2, 3, 4, 5, 6, 0} {
		if seen[day] {
			days = append(days, names[day])
		}
	}
	if len(days) == 0 {
		return nil, errors.Errorf("cron weekday set is empty")
	}
	return days, nil
}

// latestOccurrence returns the newest due occurrence, including an exact tick.
func latestOccurrence(rruleText, timezone string, at time.Time) (time.Time, error) {
	loc, err := time.LoadLocation(timezone)
	if err != nil {
		return time.Time{}, err
	}
	option, err := rrule.StrToROptionInLocation(rruleText, loc)
	if err != nil {
		return time.Time{}, err
	}
	rule, err := buildRuns(*option)
	if err != nil {
		return time.Time{}, err
	}
	latest := rule.latestBy(at)
	if latest.IsZero() {
		return time.Time{}, errors.Errorf("schedule has no due occurrence")
	}
	return latest.UTC(), nil
}
