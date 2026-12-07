import { describe, expect, it } from "vitest";
import { buildRRuleFromSchedule, describeSchedule, scheduleFieldsFromRRule, schedulesEqual, type ScheduleFields } from "./automation-schedule";

const repeat = (patch: Partial<ScheduleFields>): ScheduleFields => ({ ...scheduleFieldsFromRRule(""), preset: "repeat", ...patch });
const days = ["MO", "TU", "WE", "TH", "FR"] as const;

describe("repeating schedules", () => {
	it("writes the window as hour and minute lists, ending before the to-hour", () => {
		expect(buildRRuleFromSchedule(repeat({ every: 30, fromHour: 9, toHour: 17, days: [...days] }))).toBe(
			"FREQ=HOURLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9,10,11,12,13,14,15,16;BYMINUTE=0,30;BYSECOND=0",
		);
		expect(buildRRuleFromSchedule(repeat({ every: 120, fromHour: 22, toHour: 2, days: ["SA", "SU", "MO", "TU", "WE", "TH", "FR"] }))).toBe(
			"FREQ=HOURLY;BYHOUR=0,22;BYMINUTE=0;BYSECOND=0",
		);
	});

	it("adds the end as a local time and the start as a zoned anchor", () => {
		const fields = repeat({ startDate: "2027-01-04", endMode: "date", endDate: "2027-01-15" });
		expect(buildRRuleFromSchedule(fields, "America/Chicago")).toBe(
			"DTSTART;TZID=America/Chicago:20270104T000000\nRRULE:FREQ=HOURLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9,10,11,12,13,14,15,16;BYMINUTE=0,30;BYSECOND=0;UNTIL=20270115T235959",
		);
	});

	it.each([
		[{ every: 15, fromHour: 0, toHour: 24, days: ["MO", "TU", "WE", "TH", "FR", "SA", "SU"] }],
		[{ every: 30, fromHour: 9, toHour: 17, days: [...days] }],
		[{ every: 120, fromHour: 9, toHour: 17, days: [...days] }],
		[{ every: 60, fromHour: 22, toHour: 2, days: ["SA"] }],
	] as const)("reads back what it wrote: %j", (window) => {
		const fields = repeat(window as unknown as ScheduleFields);
		const parsed = scheduleFieldsFromRRule(buildRRuleFromSchedule(fields));
		expect(parsed).toMatchObject({ preset: "repeat", ...window });
	});

	it("reads the daemon's stored rule, with the last day in the schedule's zone", () => {
		const stored = "DTSTART;TZID=America/Chicago:20261207T023400\nRRULE:FREQ=HOURLY;UNTIL=20261219T055959Z;BYDAY=MO,TU,WE,TH,FR;BYHOUR=9,10;BYMINUTE=0,30;BYSECOND=0";
		const fields = scheduleFieldsFromRRule(stored, "America/Chicago");
		expect(fields).toMatchObject({ preset: "repeat", fromHour: 9, toHour: 11, endMode: "date", endDate: "2026-12-18", legacyRaw: stored });
		// Unchanged, the stored rule is saved as it was.
		expect(buildRRuleFromSchedule(fields, "America/Chicago")).toBe(stored);
		expect(schedulesEqual(fields, { ...fields })).toBe(true);
		expect(describeSchedule(stored, "America/Chicago")).toMatchObject({ kind: "repeat", every: 30, until: "2026-12-18" });
	});

	it("never replaces a rule the form cannot show when only its limits change", () => {
		// Every second month on the 15th: the form's fallback fields say the 1st of each month.
		const stored = "DTSTART;TZID=UTC:20260115T143000\nRRULE:FREQ=MONTHLY;INTERVAL=2;BYMONTHDAY=15";
		const fields = scheduleFieldsFromRRule(stored, "UTC");
		expect(buildRRuleFromSchedule({ ...fields, endMode: "runs", runs: "3" }, "UTC")).toBe(stored);
		expect(buildRRuleFromSchedule({ ...fields, endMode: "date", endDate: "2027-06-30" }, "UTC")).toBe(`${stored};UNTIL=20270630T235959`);
		// The anchor's clock sets this rule's time of day, so a new start date keeps it.
		expect(buildRRuleFromSchedule({ ...fields, startDate: "2099-03-15" }, "UTC")).toBe(
			"DTSTART;TZID=UTC:20990315T143000\nRRULE:FREQ=MONTHLY;INTERVAL=2;BYMONTHDAY=15",
		);
	});

	it("shows and keeps the end of a rule the form cannot show", () => {
		const stored = "DTSTART;TZID=UTC:20260115T143000\nRRULE:FREQ=MONTHLY;INTERVAL=2;UNTIL=20270630T235959Z;BYMONTHDAY=15";
		const fields = scheduleFieldsFromRRule(stored, "UTC");
		expect(fields).toMatchObject({ endMode: "date", endDate: "2027-06-30" });
		expect(buildRRuleFromSchedule(fields, "UTC")).toBe(stored);
		expect(buildRRuleFromSchedule({ ...fields, endMode: "never" }, "UTC")).toBe(
			"DTSTART;TZID=UTC:20260115T143000\nRRULE:FREQ=MONTHLY;INTERVAL=2;BYMONTHDAY=15",
		);
	});

	it("never calls several runs a day daily", () => {
		expect(describeSchedule("FREQ=DAILY;BYHOUR=9,17;BYMINUTE=0;BYSECOND=0").kind).toBe("other");
		expect(describeSchedule("FREQ=HOURLY;BYMINUTE=5,20,35,50;BYSECOND=0")).toMatchObject({ kind: "other", frequency: null });
	});
});
