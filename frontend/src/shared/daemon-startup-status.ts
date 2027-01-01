import type { DaemonStatus } from "./daemon-status";

export const SLOW_DAEMON_START_MESSAGE =
	"AO daemon is still starting. Session recovery can take a while.";

export const STARTUP_PROGRESS_FILE = "starting.json";
export const STARTUP_PROGRESS_FRESH_MS = 15_000;

export type DaemonStartupProgress = { phase: "database_backup"; percent: number | null };

type SlowDaemonStartupInput = {
	output: string;
	executablePath: string;
	workingDirectory: string;
	handshakePath: string | null;
};

export function slowDaemonStartupStatus(input: SlowDaemonStartupInput): DaemonStatus {
	return {
		state: "starting",
		message: SLOW_DAEMON_START_MESSAGE,
		details: startupDetails(input),
		executablePath: input.executablePath,
		workingDirectory: input.workingDirectory,
	};
}

export function isSlowDaemonStartupStatus(status: DaemonStatus): boolean {
	return status.state === "starting" && status.message === SLOW_DAEMON_START_MESSAGE;
}

export function refreshSlowDaemonStartupDetails(status: DaemonStatus, output: string): DaemonStatus {
	const details = output.trim();
	if (!isSlowDaemonStartupStatus(status) || !details || details === status.details) {
		return status;
	}
	return { ...status, details };
}

// The file's pid is not checked: the daemon copying the database is often not
// the child this app spawned. Freshness alone drops a killed daemon's file.
export function parseStartupProgress(contents: string, nowMs: number): DaemonStartupProgress | null {
	let file: { phase?: unknown; percent?: unknown; updatedAt?: unknown } | null;
	try {
		file = JSON.parse(contents);
	} catch {
		return null;
	}
	if (file?.phase !== "database_backup" || typeof file.updatedAt !== "string") return null;
	const ageMs = nowMs - Date.parse(file.updatedAt);
	// Written so that an unparseable date (NaN) is rejected too.
	if (!(Math.abs(ageMs) <= STARTUP_PROGRESS_FRESH_MS)) return null;
	const { percent } = file;
	const known = typeof percent === "number" && Number.isInteger(percent) && percent >= 0 && percent <= 100;
	return { phase: file.phase, percent: known ? percent : null };
}

export function withStartupProgress(status: DaemonStatus, progress: DaemonStartupProgress | null): DaemonStatus {
	if (!isSlowDaemonStartupStatus(status)) return status;
	const phase = progress?.phase;
	const percent = progress?.percent ?? undefined;
	if (status.startupPhase === phase && status.startupPercent === percent) return status;
	const { startupPhase: _phase, startupPercent: _percent, ...rest } = status;
	return {
		...rest,
		...(phase === undefined ? {} : { startupPhase: phase }),
		...(percent === undefined ? {} : { startupPercent: percent }),
	};
}

export function startupProgressMessage(progress: DaemonStartupProgress): string {
	return progress.percent === null
		? "AO is backing up its database before updating. A large database can take a few minutes."
		: `AO is backing up its database before updating: ${progress.percent}% done.`;
}

function startupDetails(input: SlowDaemonStartupInput): string {
	const output = input.output.trim();
	if (output) return output;
	return [
		"No startup output was captured yet.",
		`Executable: ${input.executablePath}`,
		`Working directory: ${input.workingDirectory}`,
		`Expected port confirmation from: ${input.handshakePath ?? "running.json"}`,
	].join("\n");
}
