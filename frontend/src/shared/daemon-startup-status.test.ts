// @vitest-environment node
import { describe, expect, it } from "vitest";
import {
	isSlowDaemonStartupStatus,
	parseStartupProgress,
	refreshSlowDaemonStartupDetails,
	slowDaemonStartupStatus,
	STARTUP_PROGRESS_FRESH_MS,
	withStartupProgress,
} from "./daemon-startup-status";

describe("slowDaemonStartupStatus", () => {
	it("keeps a live child in starting state and refreshes captured output", () => {
		const status = slowDaemonStartupStatus({
			output: "initial recovery output",
			executablePath: "/Applications/AO.app/ao",
			workingDirectory: "/Users/example/.ao",
			handshakePath: "/Users/example/.ao/running.json",
		});

		expect(status).toMatchObject({
			state: "starting",
			message: "AO daemon is still starting. Session recovery can take a while.",
			details: "initial recovery output",
			executablePath: "/Applications/AO.app/ao",
			workingDirectory: "/Users/example/.ao",
		});
		expect(status.code).toBeUndefined();

		expect(refreshSlowDaemonStartupDetails(status, "latest recovery output")).toMatchObject({
			state: "starting",
			details: "latest recovery output",
		});
	});

	it("does not rewrite an ordinary starting status", () => {
		const status = { state: "starting" as const };
		expect(refreshSlowDaemonStartupDetails(status, "output")).toBe(status);
	});
});

describe("parseStartupProgress", () => {
	const now = Date.parse("2026-12-31T19:40:37Z");
	const file = (fields: object = {}) =>
		JSON.stringify({ pid: 123, phase: "database_backup", percent: 40, updatedAt: "2026-12-31T19:40:37Z", ...fields });

	it("reads a fresh backup file", () => {
		expect(parseStartupProgress(file(), now)).toEqual({ phase: "database_backup", percent: 40 });
	});

	it("reads a fresh lock wait file", () => {
		const waiting = file({ phase: "lock_wait", percent: undefined });
		expect(parseStartupProgress(waiting, now)).toEqual({ phase: "lock_wait", percent: null });
		expect(parseStartupProgress(waiting, now + 15_001)).toBeNull();
	});

	it("reports no percent when it is absent or out of range", () => {
		const unknown = { phase: "database_backup", percent: null };
		expect(parseStartupProgress(file({ percent: undefined }), now)).toEqual(unknown);
		expect(parseStartupProgress(file({ percent: 140 }), now)).toEqual(unknown);
	});

	it("ignores a file older than the freshness window", () => {
		expect(STARTUP_PROGRESS_FRESH_MS).toBe(15_000);
		expect(parseStartupProgress(file(), now + 15_000)).not.toBeNull();
		expect(parseStartupProgress(file(), now + 15_001)).toBeNull();
	});

	it("ignores a file dated further ahead than the freshness window", () => {
		expect(parseStartupProgress(file(), now - 15_000)).not.toBeNull();
		expect(parseStartupProgress(file(), now - 15_001)).toBeNull();
	});

	it("ignores malformed files and other phases", () => {
		expect(parseStartupProgress("{", now)).toBeNull();
		expect(parseStartupProgress("null", now)).toBeNull();
		expect(parseStartupProgress(file({ phase: "other" }), now)).toBeNull();
		expect(parseStartupProgress(file({ updatedAt: undefined }), now)).toBeNull();
		expect(parseStartupProgress(file({ updatedAt: "soon" }), now)).toBeNull();
	});
});

describe("withStartupProgress", () => {
	const slow = slowDaemonStartupStatus({
		output: "",
		executablePath: "/Applications/AO.app/ao",
		workingDirectory: "/Users/example/.ao",
		handshakePath: "/Users/example/.ao/running.json",
	});
	const progress = { phase: "database_backup" as const, percent: 40 };

	it("adds and removes progress on a slow-start status", () => {
		const withProgress = withStartupProgress(slow, progress);
		expect(withProgress).toEqual({ ...slow, startupPhase: "database_backup", startupPercent: 40 });
		expect(withStartupProgress(withProgress, null)).toStrictEqual(slow);
		expect(withStartupProgress(withProgress, { ...progress, percent: null })).toStrictEqual({
			...slow,
			startupPhase: "database_backup",
		});
	});

	it("stays a slow start through every phase", () => {
		const waiting = withStartupProgress(slow, { phase: "lock_wait", percent: null });
		expect(waiting).toStrictEqual({ ...slow, startupPhase: "lock_wait" });
		const backingUp = withStartupProgress(waiting, progress);
		for (const status of [slow, waiting, backingUp, withStartupProgress(backingUp, null)]) {
			expect(isSlowDaemonStartupStatus(status)).toBe(true);
		}
	});

	it("keeps every status value a primitive", () => {
		// sameDaemonStatus compares statuses shallowly.
		for (const value of Object.values(withStartupProgress(slow, progress))) expect(typeof value).not.toBe("object");
	});

	it("returns the same object when nothing changes", () => {
		const withProgress = withStartupProgress(slow, progress);
		expect(withStartupProgress(withProgress, { ...progress })).toBe(withProgress);
		expect(withStartupProgress(slow, null)).toBe(slow);
		const starting = { state: "starting" as const };
		expect(withStartupProgress(starting, progress)).toBe(starting);
	});
});
