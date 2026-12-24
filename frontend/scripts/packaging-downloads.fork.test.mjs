// @vitest-environment node
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { prepareCloudflaredLicense } from "./packaging-downloads.fork.mjs";

let root;
let licensePath;

beforeEach(() => {
	root = mkdtempSync(path.join(tmpdir(), "packaging-downloads-"));
	licensePath = path.join(root, "LICENSE-cloudflared");
});

afterEach(() => {
	vi.restoreAllMocks();
	vi.unstubAllEnvs();
	rmSync(root, { recursive: true, force: true });
});

describe("pinned cloudflared licence", () => {
	it("rejects unpinned versions before reading or downloading", async () => {
		const download = () => { throw new Error("unexpected download"); };
		await expect(prepareCloudflaredLicense("next", licensePath, download)).rejects.toThrow("no pinned licence checksum");
		expect(existsSync(licensePath)).toBe(false);
	});

	it("does not write a mismatched download", async () => {
		const download = async (url) => {
			expect(url).toBe("https://raw.githubusercontent.com/cloudflare/cloudflared/2026.10.2/LICENSE");
			return Buffer.from("unexpected licence");
		};
		await expect(prepareCloudflaredLicense("2026.10.2", licensePath, download)).rejects.toThrow("licence checksum mismatch");
		expect(existsSync(licensePath)).toBe(false);
	});

	it("checks an existing nonempty licence instead of trusting it", async () => {
		writeFileSync(licensePath, "stale licence");
		const download = async () => Buffer.from("unexpected licence");
		await expect(prepareCloudflaredLicense("2026.10.2", licensePath, download)).rejects.toThrow("licence checksum mismatch");
		expect(readFileSync(licensePath, "utf8")).toBe("stale licence");
	});
});
