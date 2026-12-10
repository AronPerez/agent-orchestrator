import { randomUUID } from "node:crypto";
import { existsSync } from "node:fs";
import { mkdir, rename, writeFile } from "node:fs/promises";
import path from "node:path";
import { TELEMETRY_OPT_OUT_FILE } from "./telemetry-identity";
import { TELEMETRY_POLICY_FILE } from "./telemetry-policy-file";

/** The daemon writes the same file (backend/internal/adapters/telemetry/forkdefault.go). */
const TELEMETRY_FORK_DEFAULT_FILE = "telemetry_fork_default";

/**
 * The fork's consent default: telemetry is off until the user turns it on.
 * Upstream reads "no choice yet" as opted in, and packaged builds used to write
 * an enabled error-events policy by themselves, so both switches are set to off
 * once per data dir. A choice made after that is left alone.
 */
export async function applyTelemetryForkDefault(dataDir: string): Promise<void> {
	if (existsSync(path.join(dataDir, TELEMETRY_FORK_DEFAULT_FILE))) return;
	await mkdir(dataDir, { recursive: true, mode: 0o700 });
	const write = async (name: string, content: string) => {
		const file = path.join(dataDir, name);
		const temporary = `${file}.${randomUUID()}.tmp`;
		await writeFile(temporary, content, { mode: 0o600 });
		await rename(temporary, file);
	};
	await write(TELEMETRY_OPT_OUT_FILE, "1\n");
	await write(TELEMETRY_POLICY_FILE, `${JSON.stringify({ schema_version: 1, events_enabled: false, consent_generation: randomUUID(), updated_at: new Date().toISOString() })}\n`);
	// The marker goes last, so an interrupted run is repeated.
	await write(TELEMETRY_FORK_DEFAULT_FILE, "1\n");
}

/**
 * Applies the default before anything can send. When it cannot be recorded (a
 * full disk, a read-only data dir), the files may still say what an earlier build
 * enabled by itself, so both switches stay off for this launch, as in the
 * daemon, and false is returned. The next launch tries again.
 */
export async function applyTelemetryForkDefaultOrHoldOff(dataDir: string, analytics: { holdOptedOut(): void }): Promise<boolean> {
	try {
		await applyTelemetryForkDefault(dataDir);
		return true;
	} catch (error) {
		console.warn("telemetry stays off: could not record the opted-out default:", error);
		analytics.holdOptedOut();
		return false;
	}
}
