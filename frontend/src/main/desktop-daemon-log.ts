import { spawn } from "node:child_process";
import { Socket } from "node:net";
import type { Writable } from "node:stream";

export function openDesktopDaemonLog(binary: string, logPath: string): Writable | undefined {
	try {
		const drain = spawn(binary, ["--desktop-log-drain", logPath], {
			detached: true,
			windowsHide: true,
			stdio: ["pipe", "ignore", "pipe"],
		});
		drain.on("error", (err) => console.warn("AO: could not start desktop daemon log capture", err));
		drain.stderr?.on("data", (chunk: Buffer) => console.warn(chunk.toString("utf8").trimEnd()));
		if (drain.stderr instanceof Socket) drain.stderr.unref();
		drain.unref();
		if (drain.pid !== undefined && drain.stdin) return drain.stdin;
		drain.stdin?.destroy();
	} catch (err) {
		console.warn("AO: could not start desktop daemon log capture", err);
	}
	return undefined;
}
