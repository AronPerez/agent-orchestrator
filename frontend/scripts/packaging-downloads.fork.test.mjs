// @vitest-environment node
import { spawnSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readFileSync, readdirSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import NodeGypRunner from "node-gyp";
import {
	prepareCloudflaredLicense,
	preparePinnedElectronHeaders,
	extractPinnedElectronHeaders,
	prepareBetterSqlite3,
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
		expect(cacheRoot).toBe(path.join(root, "fork-source-only-v2"));
		expect(sourceOnlyNativeCacheRoot()).toMatch(/[/\\]fork-source-only-v2$/);
	});

	it("refuses installed prebuilds before preparing any build inputs", async () => {
		mkdirSync(path.join(root, "prebuilds"));
		await expect(prepareBetterSqlite3({
			moduleDir: root, platform: "darwin", arch: "arm64", electronVersion: "44.7.0",
		})).rejects.toThrow("Refusing better-sqlite3 prebuilds");
	});

	it("makes node-gyp use the verified headers instead of existing header settings", async () => {
		vi.stubEnv("npm_config_nodedir", "/unverified");
		vi.stubEnv("NPM_PACKAGE_CONFIG_NODE_GYP_NODEDIR", "/unverified");
		vi.stubEnv("npm_package_config_node_gyp_nodedir", undefined);
		const headers = path.join(root, "verified-headers");
		const result = await prepareBetterSqlite3({
			moduleDir: root, platform: "darwin", arch: "arm64", electronVersion: "44.7.0",
			rebuild: async () => {
				const gyp = NodeGypRunner();
				gyp.parseArgv(["node", "node-gyp", "configure", "--target=44.7.0"]);
				expect(gyp.opts.nodedir).toBe(headers);
			},
		}, async () => headers);
		expect(result).toBe("rebuilt");
	});
});

describe("pinned Electron headers", () => {
	it("refuses a version without a pin before downloading", async () => {
		const download = () => { throw new Error("unexpected download"); };
		await expect(preparePinnedElectronHeaders("next", { cacheRoot: root, download })).rejects.toThrow("no pinned headers checksum");
		expect(readdirSync(root)).toEqual([]);
	});

	it("rejects mismatched download bytes before writing or extracting", async () => {
		const download = async (url) => {
			expect(url).toBe("https://artifacts.electronjs.org/headers/dist/v44.7.0/node-v44.7.0-headers.tar.gz");
			return Buffer.from("unverified headers");
		};
		await expect(preparePinnedElectronHeaders("44.7.0", { cacheRoot: root, download })).rejects.toThrow("headers checksum mismatch");
		expect(readdirSync(root)).toEqual([]);
	});

	it("rejects cached bytes with a wrong hash without falling back to a download", async () => {
		writeFileSync(path.join(root, "node-v44.7.0-headers.tar.gz"), "unverified cache");
		const download = () => { throw new Error("unexpected download"); };
		await expect(preparePinnedElectronHeaders("44.7.0", { cacheRoot: root, download })).rejects.toThrow("headers checksum mismatch");
		expect(readdirSync(root)).toEqual(["node-v44.7.0-headers.tar.gz"]);
	});

	it("extracts only a fixture matching its fixed checksum", async () => {
		const fixtureRoot = path.join(root, "node-fixture");
		mkdirSync(path.join(fixtureRoot, "include", "node"), { recursive: true });
		writeFileSync(path.join(fixtureRoot, "include", "node", "node.h"), "verified fixture");
		const archivePath = path.join(root, "fixture.tar.gz");
		const tar = spawnSync("tar", ["-czf", archivePath, "-C", root, "node-fixture"]);
		expect(tar.status).toBe(0);
		const archive = readFileSync(archivePath);
		const fixturePin = createHash("sha256").update(archive).digest("hex");
		const extracted = await extractPinnedElectronHeaders(archive, fixturePin, root);
		expect(readFileSync(path.join(extracted, "include", "node", "node.h"), "utf8")).toBe("verified fixture");
		await expect(extractPinnedElectronHeaders(archive, "", root)).rejects.toThrow("missing pin");
	});
});
