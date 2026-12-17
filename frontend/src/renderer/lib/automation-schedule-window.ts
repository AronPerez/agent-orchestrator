import { REPEAT_INTERVALS, WEEKDAY_CODES, parseRRuleParts, type RepeatWindow, type WeekdayCode } from "./automation-schedule";

export function repeatMinutes(every: number): number[] {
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
export function repeatHours(window: Pick<RepeatWindow, "every" | "fromHour" | "toHour">): number[] {
	return windowSlots(window).map((slot) => slot % 24).sort((a, b) => a - b);
}

/** Whether some chosen days run into a day that has to be told apart from them. With every day chosen, none does. */
export function isOvernight(window: RepeatWindow): boolean {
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
export function overnightRule(window: RepeatWindow, weekStart: WeekdayCode): string {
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
export function parseRepeat(parts: Record<string, string>): RepeatWindow | null {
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
