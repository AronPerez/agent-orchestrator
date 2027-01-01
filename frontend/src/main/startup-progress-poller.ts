import path from "node:path";
import type { DaemonStatus } from "../shared/daemon-status";
import {
	isSlowDaemonStartupStatus,
	parseStartupProgress,
	STARTUP_PROGRESS_FILE,
	withStartupProgress,
} from "../shared/daemon-startup-status";

export const STARTUP_PROGRESS_POLL_MS = 1_000;

type StartupProgressPollerOptions = {
	getStatus: () => DaemonStatus;
	setStatus: (status: DaemonStatus) => void;
	runFilePath: () => string | null;
	readFile: (file: string, encoding: "utf8") => Promise<string>;
	intervalMs?: number;
};

/** Says on a slow-start status what the daemon reports it is waiting on. Returns a stop function. */
export function startStartupProgressPoller(options: StartupProgressPollerOptions): () => void {
	const timer = setInterval(() => {
		if (!isSlowDaemonStartupStatus(options.getStatus())) return;
		const runFile = options.runFilePath();
		if (!runFile) return;
		void options
			.readFile(path.join(path.dirname(runFile), STARTUP_PROGRESS_FILE), "utf8")
			.then((contents) => parseStartupProgress(contents, Date.now()))
			.catch(() => null) // no file: nothing to report
			.then((progress) => {
				// Applied to the status as it is now: withStartupProgress leaves it
				// alone if it stopped being a slow start while the file was read.
				const status = options.getStatus();
				const nextStatus = withStartupProgress(status, progress);
				if (nextStatus !== status) options.setStatus(nextStatus);
			});
	}, options.intervalMs ?? STARTUP_PROGRESS_POLL_MS);
	timer.unref();
	return () => clearInterval(timer);
}
