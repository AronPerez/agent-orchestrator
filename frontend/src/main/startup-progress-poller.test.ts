// @vitest-environment node
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DaemonStatus } from "../shared/daemon-status";
import { slowDaemonStartupStatus, STARTUP_PROGRESS_FRESH_MS } from "../shared/daemon-startup-status";
import { STARTUP_PROGRESS_POLL_MS, startStartupProgressPoller } from "./startup-progress-poller";

const runFile = path.join("/Users/example/.ao", "running.json");
const slow = slowDaemonStartupStatus({
	output: "",
	executablePath: "/Applications/AO.app/ao",
	workingDirectory: "/Users/example/.ao",
	handshakePath: runFile,
});
const backingUp: DaemonStatus = { ...slow, startupPhase: "database_backup", startupPercent: 40 };

const progressFile = () =>
	JSON.stringify({ pid: 123, phase: "database_backup", percent: 40, updatedAt: new Date().toISOString() });
const missing = () => Promise.reject({ code: "ENOENT" });

describe("startStartupProgressPoller", () => {
	let status: DaemonStatus;
	let runFilePath: string | null;
	let stop: () => void;
	const readFile = vi.fn<(file: string, encoding: "utf8") => Promise<string>>();
	const setStatus = vi.fn((next: DaemonStatus) => {
		status = next;
	});
	const poll = () => vi.advanceTimersByTimeAsync(STARTUP_PROGRESS_POLL_MS);

	beforeEach(() => {
		vi.useFakeTimers({ now: Date.parse("2026-12-31T19:40:37Z") });
		vi.clearAllMocks();
		readFile.mockImplementation(async () => progressFile());
		status = slow;
		runFilePath = runFile;
		stop = startStartupProgressPoller({
			getStatus: () => status,
			setStatus,
			runFilePath: () => runFilePath,
			readFile,
		});
	});

	afterEach(() => {
		stop();
		vi.useRealTimers();
	});

	it("adds fresh progress to a slow start from the file beside the run file", async () => {
		await vi.advanceTimersByTimeAsync(STARTUP_PROGRESS_POLL_MS - 1);
		expect(readFile).not.toHaveBeenCalled();
		await vi.advanceTimersByTimeAsync(1);
		expect(readFile).toHaveBeenCalledExactlyOnceWith(path.join(path.dirname(runFile), "starting.json"), "utf8");
		expect(setStatus).toHaveBeenCalledExactlyOnceWith(backingUp);
	});

	it("does not read the file unless the daemon is slow to start", async () => {
		for (const other of [{ state: "starting" }, { state: "ready", port: 1 }, { state: "stopped" }] as DaemonStatus[]) {
			status = other;
			await poll();
		}
		expect(readFile).not.toHaveBeenCalled();
		expect(setStatus).not.toHaveBeenCalled();
	});

	it("does nothing without a run file path", async () => {
		runFilePath = null;
		await poll();
		expect(readFile).not.toHaveBeenCalled();
		expect(setStatus).not.toHaveBeenCalled();
	});

	it("removes the progress when the file is gone", async () => {
		await poll();
		expect(status).toEqual(backingUp);
		readFile.mockImplementation(missing);
		await poll();
		expect(status).toStrictEqual(slow);
	});

	it("removes the progress when the file is stale", async () => {
		const file = progressFile();
		readFile.mockImplementation(async () => file);
		await poll();
		expect(status).toEqual(backingUp);
		await vi.advanceTimersByTimeAsync(STARTUP_PROGRESS_FRESH_MS);
		expect(status).toStrictEqual(slow);
	});

	it("does not set the status when nothing changed", async () => {
		await poll();
		await poll();
		expect(readFile).toHaveBeenCalledTimes(2);
		expect(setStatus).toHaveBeenCalledTimes(1);

		status = slow;
		setStatus.mockClear();
		readFile.mockImplementation(missing);
		await poll();
		expect(readFile).toHaveBeenCalledTimes(3);
		expect(setStatus).not.toHaveBeenCalled();
	});

	it("drops a read that ends after the daemon became ready", async () => {
		let finishRead = (_contents: string) => {};
		readFile.mockImplementation(() => new Promise((resolve) => (finishRead = resolve)));
		await poll();
		expect(readFile).toHaveBeenCalledTimes(1);
		const ready: DaemonStatus = { state: "ready", port: 1 };
		status = ready;
		finishRead(progressFile());
		await vi.advanceTimersByTimeAsync(0);
		expect(setStatus).not.toHaveBeenCalled();
		expect(status).toBe(ready);
	});

	it("stops", async () => {
		stop();
		await poll();
		expect(readFile).not.toHaveBeenCalled();
	});
});
