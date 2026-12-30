import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { close, constants, openSync } from "node:fs";
import { Socket } from "node:net";
import path from "node:path";
import type { Writable } from "node:stream";
import { setTimeout as delay } from "node:timers/promises";

type DesktopDaemonLog = { output: Writable | number; close: () => void };

export function desktopDaemonLogPath(homeDir: string): string {
	return path.join(homeDir, ".ao", "daemon.log");
}

export async function openDesktopDaemonLog(binary: string, logPath: string): Promise<DesktopDaemonLog | undefined> {
	try {
		const pipe = process.platform === "win32" ? `\\\\.\\pipe\\ao-desktop-log-${randomUUID()}` : undefined;
		const drain = spawn(binary, ["--desktop-log-drain", logPath, ...(pipe ? [pipe] : [])], {
			detached: true,
			windowsHide: true,
			stdio: [pipe ? "ignore" : "pipe", "ignore", "pipe"],
		});
		drain.on("error", (err) => console.warn("AO: could not start desktop daemon log capture", err));
		drain.stderr?.on("data", (chunk: Buffer) => console.warn(chunk.toString("utf8").trimEnd()));
		if (drain.stderr instanceof Socket) drain.stderr.unref();
		drain.unref();
		if (pipe && drain.pid !== undefined) {
			let openError: unknown;
			const deadline = Date.now() + 3_000;
			while (drain.exitCode === null && drain.signalCode === null && Date.now() < deadline) {
				try {
					// The Go runtime needs a synchronous Windows handle for fatal stderr.
					const fd = openSync(pipe, constants.O_WRONLY);
					return { output: fd, close: () => close(fd, () => undefined) };
				} catch (err) {
					openError = err;
					await delay(25);
				}
			}
			drain.kill();
			console.warn("AO: could not connect the desktop daemon log pipe", openError);
		}
		if (drain.pid !== undefined && drain.stdin) {
			const input = drain.stdin;
			return { output: input, close: () => input.destroy() };
		}
		drain.stdin?.destroy();
	} catch (err) {
		console.warn("AO: could not start desktop daemon log capture", err);
	}
	return undefined;
}
