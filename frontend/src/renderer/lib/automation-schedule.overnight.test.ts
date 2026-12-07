import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
// The daemon's overnight_test.go proves what these rules do.
import windows from "../../../../backend/internal/service/automation/testdata/overnight_windows.json";
import {
	REPEAT_INTERVALS,
	WEEKDAY_CODES,
	buildRRuleFromSchedule,
	describeSchedule,
	runsAllDay,
	scheduleFieldsFromRRule,
	type ScheduleFields,
	type WeekdayCode,
} from "./automation-schedule";

const zone = "America/Chicago";
const repeat = (patch: Partial<ScheduleFields>): ScheduleFields => ({ ...scheduleFieldsFromRRule(""), preset: "repeat", ...patch });

describe("windows past midnight", () => {
	// Wednesday 9 December 2026: the anchor is that week's Monday.
	beforeEach(() => vi.useFakeTimers({ now: new Date("2026-12-09T18:00:00Z"), toFake: ["Date"] }));
	afterEach(() => vi.useRealTimers());

	it.each(windows)("$name: writes the shared rule and reads it back", ({ every, fromHour, toHour, days, startDate, rrule }) => {
		const fields = repeat({ every, fromHour, toHour, days: days as WeekdayCode[], startDate });
		expect(buildRRuleFromSchedule(fields, zone)).toBe(rrule);

		const read = scheduleFieldsFromRRule(rrule, zone);
		expect(read).toMatchObject({ preset: "repeat", every, fromHour, days, startDate });
		expect(buildRRuleFromSchedule({ ...read, legacyRaw: null }, zone)).toBe(rrule);
		expect(describeSchedule(rrule, zone)).toMatchObject({ kind: "repeat", every, fromHour, days });
	});

	it("reads back every window it can write", () => {
		const daySets: WeekdayCode[][] = [["FR"], ["SU"], WEEKDAY_CODES.slice(0, 6)];
		for (const every of REPEAT_INTERVALS) {
			for (let fromHour = 0; fromHour < 24; fromHour += 1) {
				for (let toHour = 1; toHour <= 24; toHour += 1) {
					for (const days of daySets) {
						const rule = buildRRuleFromSchedule(repeat({ every, fromHour, toHour, days }), zone);
						const read = scheduleFieldsFromRRule(rule, zone);
						const label = `${every} ${fromHour}-${toHour} ${days}`;
						expect(read.preset, label).toBe("repeat");
						expect(buildRRuleFromSchedule({ ...read, legacyRaw: null }, zone), label).toBe(rule);
						const positions = rule.match(/BYSETPOS=([-\d,]+)/)?.[1].split(",").map(Number) ?? [];
						expect(positions.every((position) => Math.abs(position) >= 1 && Math.abs(position) <= 366), label).toBe(true);
					}
				}
			}
		}
	});

	it("reads the order the daemon stores the rule in", () => {
		const stored = "DTSTART;TZID=America/Chicago:20261207T000000\nRRULE:FREQ=WEEKLY;BYSETPOS=3,4,5,6;BYDAY=FR,SA;BYHOUR=0,1,22,23;BYMINUTE=0;BYSECOND=0";
		const fields = scheduleFieldsFromRRule(stored, zone);
		expect(fields).toMatchObject({ preset: "repeat", every: 60, fromHour: 22, toHour: 2, days: ["FR"], legacyRaw: stored });
		expect(buildRRuleFromSchedule(fields, zone)).toBe(stored);
		expect(buildRRuleFromSchedule({ ...fields, endMode: "date", endDate: "2027-01-15" }, zone)).toBe(`${stored};UNTIL=20270115T235959`);
	});

	it("writes the rule again when its start date changes, so the anchor stays aligned", () => {
		const window = { every: 60, fromHour: 22, toHour: 2, days: ["FR"] as WeekdayCode[] };
		const fromSaturday = windows.find(({ startDate }) => startDate)!.rrule;
		const stored = windows[0].rrule;
		const edited = { ...scheduleFieldsFromRRule(stored, zone), startDate: "2027-01-09" };
		expect(buildRRuleFromSchedule(edited, zone)).toBe(fromSaturday);
		expect(buildRRuleFromSchedule({ ...scheduleFieldsFromRRule(fromSaturday, zone), startDate: "" }, zone)).toBe(stored);
		expect(buildRRuleFromSchedule(repeat(window), zone)).toBe(stored);
	});

	it("does not call a rule that lists calendar days a window", () => {
		// Friday 00:00 and 01:00, then Friday 22:00 and 23:00: what `--cron` means.
		const stored = "FREQ=HOURLY;BYDAY=FR;BYHOUR=0,1,22,23;BYMINUTE=0;BYSECOND=0";
		expect(scheduleFieldsFromRRule(stored, zone)).toMatchObject({ preset: "custom", legacyRaw: stored });
		expect(describeSchedule(stored, zone).kind).toBe("other");
	});

	it("says all day only when a window stays inside its day", () => {
		expect(runsAllDay({ every: 60, fromHour: 0, toHour: 24, days: ["FR"] })).toBe(true);
		expect(runsAllDay({ every: 60, fromHour: 9, toHour: 9, days: WEEKDAY_CODES })).toBe(true);
		expect(runsAllDay({ every: 60, fromHour: 9, toHour: 9, days: ["FR"] })).toBe(false);
		expect(runsAllDay({ every: 60, fromHour: 22, toHour: 24, days: ["FR"] })).toBe(false);
	});
});
