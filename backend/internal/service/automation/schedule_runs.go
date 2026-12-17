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
