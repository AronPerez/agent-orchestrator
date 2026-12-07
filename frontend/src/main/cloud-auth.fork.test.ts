// @vitest-environment node
import { mkdtemp, readFile, rm } from "node:fs/promises";
import os from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { getCloudAccessToken, getCloudSession, getCloudSessionCached, writeAuthStore } from "./cloud-auth";

vi.mock("../shared/fork-build", () => ({ FORK_BUILD: true }));
vi.mock("electron", () => ({
	app: {},
	dialog: {},
	ipcMain: { handle: vi.fn() },
	safeStorage: {
		decryptString: (value: Buffer) => value.toString("utf8"),
		encryptString: (value: string) => Buffer.from(value, "utf8"),
		getSelectedStorageBackend: () => "gnome_libsecret",
		isEncryptionAvailable: () => true,
	},
	shell: {},
}));

let dataDir = "";

beforeEach(async () => {
	dataDir = await mkdtemp(path.join(os.tmpdir(), "ao-fork-auth-"));
});
afterEach(async () => {
	await rm(dataDir, { recursive: true, force: true });
});

describe("a login saved before the fork build", () => {
	it("is left on disk and never used", async () => {
		await writeAuthStore(dataDir, {
			session: {
				authProvider: "local",
				accessToken: "saved-token",
				user: { id: "user_1", email: "ada@example.test", displayName: "Ada" },
				storedAt: "2026-12-01T00:00:00.000Z",
			},
			pkce: null,
		});
		const saved = await readFile(path.join(dataDir, "cloud-auth.bin"));

		await expect(getCloudSession(dataDir)).resolves.toBeNull();
		await expect(getCloudSessionCached(dataDir)).resolves.toBeNull();
		await expect(getCloudAccessToken(dataDir)).resolves.toBeNull();
		await expect(readFile(path.join(dataDir, "cloud-auth.bin"))).resolves.toEqual(saved);
	});
});
