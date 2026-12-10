import { chmod, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DesktopTelemetryController } from "./desktop-telemetry-controller";
import { applyTelemetryForkDefault, applyTelemetryForkDefaultOrHoldOff } from "./telemetry-fork-default";
import { TelemetryIdentityController } from "./telemetry-identity";
import { TELEMETRY_POLICY_FILE, TelemetryPolicyAuthority } from "./telemetry-policy-file";

let root: string;
let dataDir: string;

beforeEach(async () => {
	root = await mkdtemp(path.join(os.tmpdir(), "ao-fork-telemetry-"));
	dataDir = path.join(root, "data");
});
afterEach(async () => {
	await rm(root, { recursive: true, force: true });
});

const analytics = () => new TelemetryIdentityController(dataDir, () => null);
const errorEvents = () => new TelemetryPolicyAuthority({ dataDir, packagedDefault: true }).load();

describe("applyTelemetryForkDefault", () => {
	it("reads as opted out on a new install", async () => {
		await applyTelemetryForkDefault(dataDir);

		expect(analytics().isOptedOut()).toBe(true);
		// acknowledged: the app accepts the record as written, not as a fallback.
		expect(await errorEvents()).toMatchObject({ eventsEnabled: false, acknowledged: true });
	});

	it("turns off the policy an earlier build enabled without being asked", async () => {
		// What a packaged build wrote on its first run.
		await new TelemetryPolicyAuthority({ dataDir, packagedDefault: true }).load();

		await applyTelemetryForkDefault(dataDir);

		expect(await errorEvents()).toMatchObject({ eventsEnabled: false, acknowledged: true });
	});

	it("keeps a choice made after the default was applied", async () => {
		await applyTelemetryForkDefault(dataDir);
		await analytics().setOptedOut(false);
		await new TelemetryPolicyAuthority({ dataDir, packagedDefault: false }).setEventsEnabled(true);

		await applyTelemetryForkDefault(dataDir);

		expect(analytics().isOptedOut()).toBe(false);
		expect(await errorEvents()).toMatchObject({ eventsEnabled: true });
	});

	it("writes the record the daemon's reader requires", async () => {
		await applyTelemetryForkDefault(dataDir);

		const record = JSON.parse(await readFile(path.join(dataDir, TELEMETRY_POLICY_FILE), "utf8")) as object;
		expect(Object.keys(record).sort()).toEqual(["consent_generation", "events_enabled", "schema_version", "updated_at"]);
	});

	it("fails when the data dir cannot be written, so it is tried again", async () => {
		await writeFile(dataDir, "");

		await expect(applyTelemetryForkDefault(dataDir)).rejects.toThrow();
	});

	// A full disk or a read-only data dir on an upgrade: the policy an earlier
	// build enabled by itself is still there and still readable.
	it.skipIf(process.platform === "win32")("keeps both senders off when the default cannot be recorded, and records it next launch", async () => {
		await new TelemetryPolicyAuthority({ dataDir, packagedDefault: true }).load();
		await chmod(dataDir, 0o500);
		const identity = analytics();
		const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);

		const applied = await applyTelemetryForkDefaultOrHoldOff(dataDir, identity);

		expect(applied).toBe(false);
		expect(warn).toHaveBeenCalled();
		expect(identity.isOptedOut()).toBe(true);
		// Turning it on cannot be recorded either, so the switch stays off.
		expect(await identity.setOptedOut(false)).toBe(true);
		expect(identity.isOptedOut()).toBe(true);

		const transportFactory = vi.fn(async () => null);
		const controller = new DesktopTelemetryController({
			authority: new TelemetryPolicyAuthority({ dataDir, packagedDefault: false }),
			transportFactory,
			environmentAllowsEvents: applied,
			heldOff: !applied,
			productionEnabled: true,
		});
		const view = await controller.initialize();

		expect(transportFactory).not.toHaveBeenCalled();
		expect(view).toMatchObject({ eventsEnabled: false, environmentVeto: true });
		expect((await controller.setEventsEnabled(true, view.consentGeneration)).eventsEnabled).toBe(false);

		await chmod(dataDir, 0o700);
		expect(await applyTelemetryForkDefaultOrHoldOff(dataDir, analytics())).toBe(true);
		expect(await errorEvents()).toMatchObject({ eventsEnabled: false, acknowledged: true });
		warn.mockRestore();
	});
});
