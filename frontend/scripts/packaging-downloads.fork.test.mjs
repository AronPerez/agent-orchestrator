// @vitest-environment node
import { existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import {
	prepareCloudflaredLicense,
	SOURCE_ONLY_NATIVE_REBUILD,
	sourceOnlyNativeCacheRoot,
} from "./packaging-downloads.fork.mjs";

const { ModuleRebuilder } = await import(new URL("./module-rebuilder.js", import.meta.resolve("@electron/rebuild")));

let root;
let licensePath;

beforeEach(() => {
	root = mkdtempSync(path.join(tmpdir(), "packaging-downloads-"));
	licensePath = path.join(root, "LICENSE-cloudflared");
});

afterEach(() => {
	vi.restoreAllMocks();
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

describe("source-only native modules", () => {
	it("skips every prebuilt provider and propagates compiler failures", async () => {
		const rebuilder = new ModuleRebuilder(SOURCE_ONLY_NATIVE_REBUILD, root);
		for (const method of ["findPrebuildifyModule", "findPrebuildInstallModule", "findNodePreGypInstallModule"]) {
			vi.spyOn(rebuilder, method).mockRejectedValue(new Error("unexpected prebuilt provider"));
		}
		vi.spyOn(rebuilder, "rebuildNodeGypModule").mockResolvedValue(true);
		await expect(rebuilder.rebuild()).resolves.toBe(true);
		vi.spyOn(rebuilder, "rebuildNodeGypModule").mockRejectedValue(new Error("compiler failed"));
		await expect(rebuilder.rebuild()).rejects.toThrow("compiler failed");
		expect(SOURCE_ONLY_NATIVE_REBUILD.useCache).toBe(false);
	});

	it("keeps source builds outside the legacy native cache, including an overridden root", () => {
		const cacheRoot = sourceOnlyNativeCacheRoot({ AO_BUILD_CACHE_DIR: root });
		expect(cacheRoot).toBe(path.join(root, "fork-source-only-v1"));
		expect(sourceOnlyNativeCacheRoot()).toMatch(/[/\\]fork-source-only-v1$/);
	});
});
