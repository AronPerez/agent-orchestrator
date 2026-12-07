export type SchedulePreset = "daily" | "weekdays" | "weekly" | "custom" | "repeat";
export type CustomFrequency = "daily" | "weekly" | "weekdays" | "monthly";
export type WeekdayCode = "MO" | "TU" | "WE" | "TH" | "FR" | "SA" | "SU";

export const WEEKDAY_CODES: WeekdayCode[] = ["MO", "TU", "WE", "TH", "FR", "SA", "SU"];

/** Minutes between runs a repeating schedule can use: each divides an hour or a day evenly, so the times are the same every day. */
export const REPEAT_INTERVALS = [15, 20, 30, 60, 120, 180, 240, 360, 480, 720];

/**
 * Runs start at or after `fromHour` and before `toHour` (1 to 24). A `toHour` at or below `fromHour` runs past
 * midnight, and what falls on the next day still belongs to the weekday in `days` it started on.
 */
export type RepeatWindow = { every: number; fromHour: number; toHour: number; days: WeekdayCode[] };

export type ScheduleEnd = "never" | "date" | "runs";

export type ScheduleFields = RepeatWindow & {
	/** yyyy-mm-dd the schedule begins, or "" for now. */
	startDate: string;
	endMode: ScheduleEnd;
	/** yyyy-mm-dd of the last day, used when `endMode` is "date". */
	endDate: string;
	/** How many more runs, used when `endMode` is "runs". Not part of the rule. */
	runs: string;
	preset: SchedulePreset;
	time: string;
	customFrequency: CustomFrequency;
	monthDay: string;
	weekday: WeekdayCode;
	hour: string;
	minute: string;
	/** Original anchored or unmapped RRULE, preserved until a schedule edit. */
	legacyRaw: string | null;
};

export function normalizeWeekday(value: string | undefined): WeekdayCode {
	const upper = value?.trim().toUpperCase();
	if (upper && WEEKDAY_CODES.includes(upper as WeekdayCode)) return upper as WeekdayCode;
	return "MO";
}

export function nowLocalHHMM(): string {
	const now = new Date();
	return `${String(now.getHours()).padStart(2, "0")}:${String(now.getMinutes()).padStart(2, "0")}`;
}

function parseRRuleParts(rruleText: string): Record<string, string> {
	const trimmed = rruleText.trim();
	const lines = trimmed.split("\n").map((line) => line.trim()).filter(Boolean);
	const rawRule =
		lines.length === 1 && lines[0].startsWith("RRULE:")
			? lines[0].slice("RRULE:".length)
			: lines.find((line) => line.startsWith("RRULE:"))?.slice("RRULE:".length) ?? trimmed;
	return Object.fromEntries(
		rawRule.split(";").map((part) => {
			const [key, ...value] = part.split("=");
			return [key, value.join("=")];
		}),
	);
}

function isSimpleDaily(parts: Record<string, string>): boolean {
	const keys = Object.keys(parts).sort().join(",");
	return (
		parts.FREQ === "DAILY" &&
		parts.BYHOUR !== undefined &&
		parts.BYMINUTE !== undefined &&
		parts.BYSECOND === "0" &&
		keys === "BYHOUR,BYMINUTE,BYSECOND,FREQ"
	);
}

function isSimpleWeekly(parts: Record<string, string>): boolean {
	const keys = Object.keys(parts).sort().join(",");
	const weekday = parts.BYDAY?.split(",")[0];
	return (
		parts.FREQ === "WEEKLY" &&
		weekday !== undefined &&
		!parts.BYDAY?.includes(",") &&
		WEEKDAY_CODES.includes(weekday as WeekdayCode) &&
		parts.BYHOUR !== undefined &&
		parts.BYMINUTE !== undefined &&
		parts.BYSECOND === "0" &&
		keys === "BYDAY,BYHOUR,BYMINUTE,BYSECOND,FREQ"
	);
}

function isSimpleMonthly(parts: Record<string, string>): boolean {
	const keys = Object.keys(parts).sort().join(",");
	return (
		parts.FREQ === "MONTHLY" &&
		/^(?:[1-9]|[12]\d|3[01])$/.test(parts.BYMONTHDAY ?? "") &&
		parts.BYHOUR !== undefined &&
		parts.BYMINUTE !== undefined &&
		parts.BYSECOND === "0" &&
		keys === "BYHOUR,BYMINUTE,BYMONTHDAY,BYSECOND,FREQ"
	);
}

const DEFAULT_WINDOW = { every: 30, fromHour: 9, toHour: 17, days: WEEKDAY_CODES.slice(0, 5) };
const NO_LIMITS = { startDate: "", endMode: "never" as ScheduleEnd, endDate: "", runs: "10" };

function repeatMinutes(every: number): number[] {
	return every >= 60 ? [0] : Array.from({ length: 60 / every }, (_, index) => index * every);
}

/** Hours between a window's run hours; faster than hourly still visits every hour. */
const hourStep = (every: number) => (every >= 60 ? every / 60 : 1);

/** The to-hour of a window that starts at `fromHour` and covers `count` run hours. */
const windowEnd = (fromHour: number, count: number, every: number) => (fromHour + Math.min(24, count * hourStep(every))) % 24 || 24;

/** Each run's hour, counted from the start day's midnight: 24 and above falls on the next day. */
function windowSlots({ every, fromHour, toHour }: Pick<RepeatWindow, "every" | "fromHour" | "toHour">): number[] {
	const span = (toHour - fromHour + 24) % 24 || 24;
	const slots: number[] = [];
	for (let offset = 0; offset < span; offset += hourStep(every)) slots.push(fromHour + offset);
	return slots;
}

/** The clock hours a window covers, in ascending order. */
function repeatHours(window: Pick<RepeatWindow, "every" | "fromHour" | "toHour">): number[] {
	return windowSlots(window).map((slot) => slot % 24).sort((a, b) => a - b);
}

/** Whether some chosen days run into a day that has to be told apart from them. With every day chosen, none does. */
function isOvernight(window: RepeatWindow): boolean {
	return window.days.length < 7 && windowSlots(window).some((slot) => slot >= 24);
}

export function runsAllDay(window: RepeatWindow): boolean {
	return window.toHour % 24 === window.fromHour && !isOvernight(window);
}

/**
 * An overnight window. BYDAY and BYHOUR multiply, so a weekly rule lists every
 * day and hour involved and BYSETPOS keeps the runs of the chosen start days.
 * Positions count from `weekStart`, which has to be the anchor's weekday so the
 * first week is a whole one, and reach at most 366 from either end.
 */
function overnightRule(window: RepeatWindow, weekStart: WeekdayCode): string {
	const kept = new Set<string>();
	for (const day of window.days) {
		for (const slot of windowSlots(window)) kept.add(`${WEEKDAY_CODES[(WEEKDAY_CODES.indexOf(day) + Math.floor(slot / 24)) % 7]}:${slot % 24}`);
	}
	const hours = repeatHours(window);
	const minutes = repeatMinutes(window.every);
	const byDay = WEEKDAY_CODES.filter((day) => hours.some((hour) => kept.has(`${day}:${hour}`)));
	const size = byDay.length * hours.length * minutes.length;
	const positions: number[] = [];
	let position = 0;
	for (const day of fromWeekStart(byDay, weekStart)) {
		for (const hour of hours) {
			for (let index = 0; index < minutes.length; index += 1) {
				position += 1;
				if (kept.has(`${day}:${hour}`)) positions.push(position <= 366 ? position : position - size - 1);
			}
		}
	}
	return [
		"FREQ=WEEKLY",
		...(weekStart === "MO" ? [] : [`WKST=${weekStart}`]),
		`BYDAY=${byDay.join()}`,
		`BYHOUR=${hours.join()}`,
		`BYMINUTE=${minutes.join()}`,
		"BYSECOND=0",
		`BYSETPOS=${positions.join()}`,
	].join(";");
}

function fromWeekStart(days: WeekdayCode[], weekStart: WeekdayCode): WeekdayCode[] {
	const rank = (day: WeekdayCode) => (WEEKDAY_CODES.indexOf(day) - WEEKDAY_CODES.indexOf(weekStart) + 7) % 7;
	return [...days].sort((a, b) => rank(a) - rank(b));
}

const numberList = (value: string) => [...new Set(value.split(",").map(Number))].sort((a, b) => a - b);

const hasOnly = (parts: Record<string, string>, known: string[]) =>
	Object.keys(parts).every((key) => known.includes(key) || (key === "INTERVAL" && parts[key] === "1"));

/** Reads the two shapes of a window, or null when the rule is anything else. */
function parseRepeat(parts: Record<string, string>): RepeatWindow | null {
	if (parts.BYSECOND !== "0" || parts.BYMINUTE === undefined) return null;
	if (parts.FREQ === "WEEKLY") return parseOvernight(parts);
	// HOURLY with lists, as the form and `--cron` steps write it. Its BYDAY names calendar days.
	if (parts.FREQ !== "HOURLY" || !hasOnly(parts, ["FREQ", "BYDAY", "BYHOUR", "BYMINUTE", "BYSECOND"])) return null;
	const days = parts.BYDAY ? parts.BYDAY.split(",") : WEEKDAY_CODES;
	if (days.some((day) => !WEEKDAY_CODES.includes(day as WeekdayCode))) return null;
	const minutes = numberList(parts.BYMINUTE).join();
	const hours = parts.BYHOUR ? numberList(parts.BYHOUR) : Array.from({ length: 24 }, (_, hour) => hour);
	for (const every of REPEAT_INTERVALS) {
		if (repeatMinutes(every).join() !== minutes) continue;
		for (const fromHour of hours) {
			const toHour = windowEnd(fromHour, hours.length, every);
			const window = { every, fromHour, toHour, days: WEEKDAY_CODES.filter((code) => days.includes(code)) };
			if (repeatHours(window).join() === hours.join() && !isOvernight(window)) return window;
		}
	}
	return null;
}

/** Finds the window `overnightRule` would have written this weekly rule for. */
function parseOvernight(parts: Record<string, string>): RepeatWindow | null {
	if (!parts.BYDAY || !parts.BYHOUR || !parts.BYSETPOS || !hasOnly(parts, ["FREQ", "WKST", "BYDAY", "BYHOUR", "BYMINUTE", "BYSECOND", "BYSETPOS"])) return null;
	const weekStart = (parts.WKST ?? "MO") as WeekdayCode;
	const byDay = parts.BYDAY.split(",") as WeekdayCode[];
	if ([weekStart, ...byDay].some((day) => !WEEKDAY_CODES.includes(day))) return null;
	const ordered = fromWeekStart(byDay, weekStart);
	const hours = numberList(parts.BYHOUR);
	const minutes = numberList(parts.BYMINUTE ?? "");
	const perDay = hours.length * minutes.length;
	// The day and hour behind each kept position.
	const kept = new Set<string>();
	for (const position of numberList(parts.BYSETPOS)) {
		const index = position < 0 ? ordered.length * perDay + position : position - 1;
		kept.add(`${ordered[Math.floor(index / perDay)]}:${hours[Math.floor((index % perDay) / minutes.length)]}`);
	}
	const canonical = (rule: Record<string, string>) => ["BYDAY", "BYHOUR", "BYMINUTE", "BYSETPOS"].map((key) => rule[key]?.split(",").sort().join()).join(";");
	for (const every of REPEAT_INTERVALS) {
		if (repeatMinutes(every).join() !== minutes.join()) continue;
		for (const fromHour of hours) {
			const days = WEEKDAY_CODES.filter((day) => kept.has(`${day}:${fromHour}`));
			const slots = kept.size / days.length;
			if (!days.length || !Number.isInteger(slots)) continue;
			const window = { every, fromHour, toHour: windowEnd(fromHour, slots, every), days };
			if (isOvernight(window) && canonical(parseRRuleParts(overnightRule(window, weekStart))) === canonical(parts)) return window;
		}
	}
	return null;
}

/** Monday-first position of a yyyy-mm-dd date's weekday. */
const weekdayOf = (date: string) => (new Date(`${date}T00:00:00Z`).getUTCDay() + 6) % 7;

const mondayOf = (date: string) => new Date(Date.parse(`${date}T00:00:00Z`) - weekdayOf(date) * 86_400_000).toISOString().slice(0, 10);

/** yyyy-mm-dd of an instant in `timezone`. */
export function dateInZone(instant: Date, timezone?: string): string {
	return new Intl.DateTimeFormat("en-CA", { year: "numeric", month: "2-digit", day: "2-digit", timeZone: timezone }).format(instant);
}

/** The last day a rule runs on, read in its own zone; "" when it never ends. */
function ruleEndDate(until: string | undefined, timezone?: string): string {
	const match = until?.match(/^(\d{4})(\d{2})(\d{2})(?:T(\d{2})(\d{2})(\d{2})(Z)?)?$/);
	if (!match) return "";
	const [, year, month, day, hour = "0", minute = "0", second = "0", utc] = match;
	if (!utc) return `${year}-${month}-${day}`;
	return dateInZone(new Date(Date.UTC(+year, +month - 1, +day, +hour, +minute, +second)), timezone);
}

/** A DTSTART's date when it is still ahead, which is what a start date means; "" otherwise. */
function futureStart(anchorLine: string, timezone?: string): string {
	const match = anchorLine.slice(anchorLine.lastIndexOf(":") + 1).match(/^(\d{4})(\d{2})(\d{2})/);
	const date = match ? `${match[1]}-${match[2]}-${match[3]}` : "";
	return date > dateInZone(new Date(), timezone) ? date : "";
}

function ruleLines(rruleText: string): { anchor: string; rule: string } {
	const lines = rruleText.split("\n").map((line) => line.trim()).filter(Boolean);
	const anchor = lines.find((line) => line.startsWith("DTSTART")) ?? "";
	return { anchor, rule: (lines.find((line) => line !== anchor) ?? "").replace(/^RRULE:/, "") };
}

function ruleLimits(rruleText: string, timezone?: string) {
	const { anchor } = ruleLines(rruleText);
	const endDate = ruleEndDate(parseRRuleParts(rruleText).UNTIL, timezone);
	return { ...NO_LIMITS, startDate: anchor ? futureStart(anchor, timezone) : "", endMode: (endDate ? "date" : "never") as ScheduleEnd, endDate };
}

export function scheduleFieldsFromRRule(rruleText: string, timezone?: string): ScheduleFields {
	const trimmed = rruleText.trim();
	const defaultTime = nowLocalHHMM();
	const [defaultHour, defaultMinute] = defaultTime.split(":");
	const emptyCustom = (): ScheduleFields => ({
		preset: "custom",
		time: defaultTime,
		customFrequency: "monthly",
		monthDay: "1",
		weekday: "MO",
		hour: defaultHour,
		minute: defaultMinute,
		legacyRaw: trimmed || null,
		...DEFAULT_WINDOW,
		...ruleLimits(trimmed, timezone),
	});

	if (!trimmed) {
		return {
			preset: "daily",
			time: defaultTime,
			customFrequency: "daily",
			monthDay: "1",
			weekday: "MO",
			hour: defaultHour,
			minute: defaultMinute,
			legacyRaw: null,
			...DEFAULT_WINDOW,
			...NO_LIMITS,
		};
	}

	const lines = trimmed.split("\n").map((line) => line.trim()).filter(Boolean);
	const anchored = lines.length === 2 &&
		(lines[0].startsWith("DTSTART:") || lines[0].startsWith("DTSTART;TZID=")) &&
		lines[1].startsWith("RRULE:");
	if ((lines.length > 1 && !anchored) || trimmed.includes("INTERVAL=")) {
		return emptyCustom();
	}
	// Saved daemon rules include an anchor. Show their actual schedule while
	// preserving that anchor until the user explicitly changes the schedule.
	const legacyRaw = anchored ? trimmed : null;

	const parts = parseRRuleParts(trimmed);
	delete parts.UNTIL;
	const limits = { ...DEFAULT_WINDOW, ...ruleLimits(trimmed, timezone) };
	const repeat = parseRepeat(parts);
	if (repeat) {
		return {
			preset: "repeat", time: defaultTime, customFrequency: "daily", monthDay: "1",
			weekday: "MO", hour: defaultHour, minute: defaultMinute, legacyRaw, ...limits, ...repeat,
		};
	}
	const hour = parts.BYHOUR ?? defaultHour;
	const minute = parts.BYMINUTE ?? defaultMinute;
	const time = `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}`;
	// Every simple form represents exactly one clock time. Lists and other
	// unsupported values must retain the raw rule and valid fallback fields.
	if (!parseTimeValue(time)) return emptyCustom();

	if (isSimpleDaily(parts)) {
		return {
			preset: "daily",
			time,
			customFrequency: "daily",
			monthDay: "1",
			weekday: "MO",
			hour,
			minute,
			legacyRaw,
			...limits,
		};
	}
	if (
		parts.FREQ === "WEEKLY" && parts.BYDAY === "MO,TU,WE,TH,FR" &&
		parts.BYHOUR !== undefined && parts.BYMINUTE !== undefined && parts.BYSECOND === "0" &&
		Object.keys(parts).sort().join(",") === "BYDAY,BYHOUR,BYMINUTE,BYSECOND,FREQ"
	) {
		return {
			preset: "weekdays", time, customFrequency: "weekdays", monthDay: "1",
			weekday: "MO", hour, minute, legacyRaw, ...limits,
		};
	}
	if (isSimpleWeekly(parts)) {
		return {
			preset: "weekly",
			time,
			customFrequency: "weekly",
			monthDay: "1",
			weekday: normalizeWeekday(parts.BYDAY),
			hour,
			minute,
			legacyRaw,
			...limits,
		};
	}
	if (isSimpleMonthly(parts)) {
		return {
			preset: "custom",
			time,
			customFrequency: "monthly",
			monthDay: parts.BYMONTHDAY,
			weekday: "MO",
			hour,
			minute,
			legacyRaw,
			...limits,
		};
	}

	return emptyCustom();
}

/**
 * The rule to save. A start date adds a DTSTART in `timezone`; an end date adds
 * an UNTIL without Z, which the daemon reads in the schedule's own zone. An
 * overnight window always has a DTSTART: its start date, or this week's Monday.
 */
export function buildRRuleFromSchedule(fields: ScheduleFields, timezone?: string): string {
	const overnight = fields.preset === "repeat" && isOvernight(fields);
	// An overnight rule counts from its anchor's weekday, so a new start date rewrites it instead of moving the anchor.
	if (fields.legacyRaw && !(overnight && ruleLimits(fields.legacyRaw, timezone).startDate !== fields.startDate)) {
		return withLimits(fields.legacyRaw, fields, timezone);
	}
	const anchor = fields.startDate || (overnight ? mondayOf(dateInZone(new Date(), timezone)) : "");
	let rule = overnight ? overnightRule(fields, WEEKDAY_CODES[weekdayOf(anchor)]) : recurrence(fields);
	if (fields.endMode === "date" && fields.endDate) rule += `;UNTIL=${fields.endDate.replaceAll("-", "")}T235959`;
	if (!anchor || (!timezone && !overnight)) return rule;
	return `DTSTART${timezone ? `;TZID=${timezone}` : ""}:${anchor.replaceAll("-", "")}T000000\nRRULE:${rule}`;
}

/**
 * A stored rule with only its start and end changed. Its recurrence and anchor
 * stay as saved, so a rule the form cannot show is never replaced.
 */
function withLimits(stored: string, fields: ScheduleFields, timezone?: string): string {
	const saved = ruleLimits(stored, timezone);
	const endDate = fields.endMode === "date" ? fields.endDate : "";
	if (saved.endDate === endDate && saved.startDate === fields.startDate) return stored;
	let { anchor, rule } = ruleLines(stored);
	if (saved.endDate !== endDate) {
		rule = rule.split(";").filter((part) => !part.startsWith("UNTIL=")).join(";");
		if (endDate) rule += `;UNTIL=${endDate.replaceAll("-", "")}T235959`;
	}
	if (saved.startDate !== fields.startDate && timezone) {
		// Without BYHOUR the anchor's clock is the time of day; with it, a start day begins at midnight.
		const parts = parseRRuleParts(rule);
		const clock = parts.BYHOUR === undefined && parts.FREQ !== "HOURLY" ? anchor.match(/T(\d{6})/)?.[1] ?? "000000" : "000000";
		anchor = fields.startDate ? `DTSTART;TZID=${timezone}:${fields.startDate.replaceAll("-", "")}T${clock}` : "";
	}
	return anchor ? `${anchor}\nRRULE:${rule}` : rule;
}

function recurrence(fields: ScheduleFields): string {
	if (fields.preset === "repeat") {
		const hours = repeatHours(fields);
		return [
			"FREQ=HOURLY",
			...(fields.days.length < 7 ? [`BYDAY=${WEEKDAY_CODES.filter((code) => fields.days.includes(code)).join()}`] : []),
			...(hours.length < 24 ? [`BYHOUR=${hours.join()}`] : []),
			`BYMINUTE=${repeatMinutes(fields.every).join()}`,
			"BYSECOND=0",
		].join(";");
	}
	if (fields.preset !== "custom") {
		const parsed = parseTimeValue(fields.time);
		const hour = parsed?.hour ?? 0;
		const minute = parsed?.minute ?? 0;
		if (fields.preset === "daily") {
			return `FREQ=DAILY;BYHOUR=${hour};BYMINUTE=${minute};BYSECOND=0`;
		}
		const days = fields.preset === "weekdays" ? "MO,TU,WE,TH,FR" : fields.weekday;
		return `FREQ=WEEKLY;BYDAY=${days};BYHOUR=${hour};BYMINUTE=${minute};BYSECOND=0`;
	}
	const parsed = parseHourMinute(fields.hour, fields.minute);
	const hour = parsed?.hour ?? 0;
	const minute = parsed?.minute ?? 0;
	const monthDay = Number(fields.monthDay);
	if (fields.customFrequency === "daily") {
		return `FREQ=DAILY;BYHOUR=${hour};BYMINUTE=${minute};BYSECOND=0`;
	}
	if (fields.customFrequency === "weekdays") {
		return `FREQ=WEEKLY;BYDAY=MO,TU,WE,TH,FR;BYHOUR=${hour};BYMINUTE=${minute};BYSECOND=0`;
	}
	if (fields.customFrequency === "weekly") {
		return `FREQ=WEEKLY;BYDAY=${fields.weekday};BYHOUR=${hour};BYMINUTE=${minute};BYSECOND=0`;
	}
	return `FREQ=MONTHLY;BYMONTHDAY=${monthDay};BYHOUR=${hour};BYMINUTE=${minute};BYSECOND=0`;
}

export function schedulesEqual(a: ScheduleFields, b: ScheduleFields): boolean {
	return (
		a.preset === b.preset &&
		a.time === b.time &&
		a.customFrequency === b.customFrequency &&
		a.monthDay === b.monthDay &&
		a.weekday === b.weekday &&
		a.hour === b.hour &&
		a.minute === b.minute &&
		a.every === b.every &&
		a.fromHour === b.fromHour &&
		a.toHour === b.toHour &&
		a.days.join() === b.days.join() &&
		a.startDate === b.startDate &&
		a.endMode === b.endMode &&
		a.endDate === b.endDate &&
		a.runs === b.runs &&
		a.legacyRaw === b.legacyRaw
	);
}

/** 24-hour clock values as HH:mm. Empty means unset. */
export function parseTimeValue(value: string): { hour: number; minute: number } | null {
	const match = value.trim().match(/^(\d{2}):(\d{2})$/);
	if (!match) return null;
	const hour = Number(match[1]);
	const minute = Number(match[2]);
	if (hour > 23 || minute > 59) return null;
	return { hour, minute };
}

export function clampHourDraft(raw: string): string {
	const digits = raw.replace(/\D/g, "").slice(0, 2);
	if (digits.length === 0) return "";
	if (digits.length === 1) return digits;
	const hour = Number(digits);
	if (hour > 23) return "23";
	return digits;
}

export function clampMinuteDraft(raw: string): string {
	const digits = raw.replace(/\D/g, "").slice(0, 2);
	if (digits.length === 0) return "";
	if (digits.length === 1) return digits;
	const minute = Number(digits);
	if (minute > 59) return "59";
	return digits;
}

export function clampMonthDayDraft(raw: string): string {
	const digits = raw.replace(/\D/g, "").slice(0, 2);
	if (digits.length === 0) return "";
	const day = Number(digits);
	if (day < 1) return "1";
	if (day > 31) return "31";
	return String(day);
}

export function parseHourMinute(hour: string, minute: string): { hour: number; minute: number } | null {
	if (!/^\d{1,2}$/.test(hour.trim()) || !/^\d{1,2}$/.test(minute.trim())) return null;
	const h = Number(hour);
	const m = Number(minute);
	if (h > 23 || m > 59) return null;
	return { hour: h, minute: m };
}

/** Digits-only draft → HH:mm, rejecting any digit that would make an invalid clock. */
export function formatTimeDraft(raw: string): string {
	const out: string[] = [];
	for (const ch of raw.replace(/\D/g, "")) {
		if (out.length >= 4) break;
		const digit = Number(ch);
		const pos = out.length;
		if (pos === 0) {
			if (digit > 2) {
				out.push("0", ch);
			} else {
				out.push(ch);
			}
			continue;
		}
		if (pos === 1) {
			if (Number(out[0]) === 2 && digit > 3) continue;
			out.push(ch);
			continue;
		}
		if (pos === 2) {
			if (digit > 5) continue;
			out.push(ch);
			continue;
		}
		out.push(ch);
	}
	const digits = out.slice(0, 4).join("");
	if (digits.length <= 2) return digits;
	return `${digits.slice(0, 2)}:${digits.slice(2)}`;
}

/** A recurrence rule reduced to what a person reads in a list: cadence and clock time. */
export type ScheduleSummary = { until?: string } & (
	| ({ kind: "repeat"; time: null } & RepeatWindow)
	| { kind: "daily"; time: { hour: number; minute: number } | null }
	| { kind: "weekdays"; time: { hour: number; minute: number } | null }
	| { kind: "weekly"; days: WeekdayCode[]; time: { hour: number; minute: number } | null }
	| { kind: "monthly"; day: number; time: { hour: number; minute: number } | null }
	| { kind: "other"; frequency: string | null; time: { hour: number; minute: number } | null }
);

/**
 * Summarizes a daemon RRULE (optionally with a DTSTART line) for display.
 * Rules with an interval, or day lists AO does not author, fall back to
 * `other` with only their frequency so the list never claims a cadence
 * the scheduler will not follow.
 */
export function describeSchedule(rruleText: string, timezone?: string): ScheduleSummary {
	const parts = parseRRuleParts(rruleText);
	const until = ruleEndDate(parts.UNTIL, timezone) || undefined;
	delete parts.UNTIL;
	const summary = describeRecurrence(parts);
	return until ? { ...summary, until } : summary;
}

function describeRecurrence(parts: Record<string, string>): ScheduleSummary {
	const repeat = parseRepeat(parts);
	if (repeat) return { kind: "repeat", time: null, ...repeat };
	const frequency = parts.FREQ?.toLowerCase() || null;
	const time = parts.BYHOUR !== undefined && parts.BYMINUTE !== undefined ? parseHourMinute(parts.BYHOUR, parts.BYMINUTE) : null;
	const simple = (!parts.INTERVAL || parts.INTERVAL === "1") && !parts.BYHOUR?.includes(",") && !parts.BYMINUTE?.includes(",");
	// Several runs inside one period has no one-word cadence.
	if (!simple) return { kind: "other", frequency: parts.BYMINUTE?.includes(",") || parts.BYHOUR?.includes(",") ? null : frequency, time };
	if (frequency === "daily" && !parts.BYDAY) return { kind: "daily", time };
	if (frequency === "weekly" || (frequency === "daily" && parts.BYDAY)) {
		const raw = parts.BYDAY?.split(",") ?? [];
		const days = raw.filter((day): day is WeekdayCode => WEEKDAY_CODES.includes(day as WeekdayCode));
		if (days.length === 0 || days.length !== raw.length) return { kind: "other", frequency, time };
		const ordered = WEEKDAY_CODES.filter((code) => days.includes(code));
		if (ordered.join(",") === "MO,TU,WE,TH,FR") return { kind: "weekdays", time };
		if (ordered.length === 7) return { kind: "daily", time };
		return { kind: "weekly", days: ordered, time };
	}
	if (frequency === "monthly" && /^(?:[1-9]|[12]\d|3[01])$/.test(parts.BYMONTHDAY ?? "")) {
		return { kind: "monthly", day: Number(parts.BYMONTHDAY), time };
	}
	return { kind: "other", frequency, time };
}

/** The next local wall-clock time a form schedule fires, or null when it cannot be read. */
export function nextScheduledRun(fields: ScheduleFields, from: Date = new Date()): Date | null {
	// An unfinished time would serialize as midnight, so a draft clock shows no preview.
	const clock = fields.preset === "custom" ? parseHourMinute(fields.hour, fields.minute) : parseTimeValue(fields.time);
	if (!clock) return null;
	const summary = describeSchedule(buildRRuleFromSchedule(fields));
	if (!summary.time || summary.kind === "other") return null;
	for (let offset = 0; offset <= 366; offset += 1) {
		const day = new Date(from.getFullYear(), from.getMonth(), from.getDate() + offset, summary.time.hour, summary.time.minute);
		if (day <= from) continue;
		const code = WEEKDAY_CODES[(day.getDay() + 6) % 7];
		const matches =
			summary.kind === "daily" ||
			(summary.kind === "weekdays" && day.getDay() !== 0 && day.getDay() !== 6) ||
			(summary.kind === "weekly" && summary.days.includes(code)) ||
			(summary.kind === "monthly" && day.getDate() === summary.day);
		if (matches) return day;
	}
	return null;
}
