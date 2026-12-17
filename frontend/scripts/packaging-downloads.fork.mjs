import { createHash } from "node:crypto";
import { spawnSync } from "node:child_process";
import { existsSync, rmSync } from "node:fs";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import path from "node:path";
import { buildCacheRoot } from "./dev-cache.mjs";
import { prepareBetterSqlite3 as prepareCachedBetterSqlite3 } from "./native-module-cache.mjs";

export const SOURCE_ONLY_NATIVE_REBUILD = Object.freeze({ buildFromSource: true, useCache: false });

export function sourceOnlyNativeCacheRoot(env = process.env) {
	return path.join(buildCacheRoot(env), "fork-source-only-v2");
}

const ELECTRON_HEADERS_SHA256 = new Map([
	["44.7.0", "bb2b300b13850a976343a506c05aad5716bda0c43511add122ecd1959383ddd0"],
]);

export async function extractPinnedElectronHeaders(archive, expected, root) {
	if (!expected || createHash("sha256").update(archive).digest("hex") !== expected) {
		throw new Error("Electron headers checksum mismatch or missing pin");
	}
	await mkdir(root, { recursive: true });
	const work = await mkdtemp(path.join(root, "verified-"));
	try {
		const archivePath = path.join(work, "headers.tar.gz");
		await writeFile(archivePath, archive);
		const tar = spawnSync("tar", ["-xzf", archivePath, "--strip-components=1", "-C", work], { stdio: "inherit" });
		if (tar.error) throw tar.error;
		if (tar.status !== 0) throw new Error(`Electron headers tar exited ${tar.status}`);
		if (!existsSync(path.join(work, "include", "node", "node.h"))) throw new Error("Electron headers are incomplete");
		await rm(archivePath);
		process.once("exit", () => rmSync(work, { recursive: true, force: true }));
		return work;
	} catch (error) {
		await rm(work, { recursive: true, force: true });
		throw error;
	}
}

export async function preparePinnedElectronHeaders(version, {
	cacheRoot = path.join(sourceOnlyNativeCacheRoot(), "electron-headers"),
	download = downloadHeaders,
} = {}) {
	const expected = ELECTRON_HEADERS_SHA256.get(version);
	if (!expected) throw new Error(`Electron ${version} has no pinned headers checksum`);
	const archiveName = `node-v${version}-headers.tar.gz`;
	const archivePath = path.join(cacheRoot, archiveName);
	let archive;
	try {
		archive = await readFile(archivePath);
	} catch (error) {
		if (error?.code !== "ENOENT") throw error;
		archive = await download(`https://artifacts.electronjs.org/headers/dist/v${version}/${archiveName}`);
	}
	const headers = await extractPinnedElectronHeaders(archive, expected, cacheRoot);
	await writeFile(archivePath, archive);
	return headers;
}

export async function prepareBetterSqlite3(options, prepareHeaders = preparePinnedElectronHeaders) {
	if (!["darwin-arm64", "darwin-x64", "linux-x64"].includes(`${options.platform}-${options.arch}`)) {
		throw new Error(`No pinned native build inputs for ${options.platform}-${options.arch}`);
	}
	if (existsSync(path.join(options.moduleDir, "prebuilds"))) throw new Error("Refusing better-sqlite3 prebuilds");
	const env = { ...process.env };
	const headers = await prepareHeaders(options.electronVersion);
	for (const name of Object.keys(process.env)) {
		if (/^npm_(?:config_nodedir|package_config_node_gyp_nodedir)$/i.test(name)) delete process.env[name];
	}
	process.env.npm_package_config_node_gyp_nodedir = headers;
	return prepareCachedBetterSqlite3({ ...options, cacheRoot: sourceOnlyNativeCacheRoot(), env });
}

async function downloadHeaders(url) {
	const response = await fetch(url, { redirect: "follow" });
	if (!response.ok) throw new Error(`Electron headers download HTTP ${response.status}`);
	return Buffer.from(await response.arrayBuffer());
}

const CLOUDFLARED_LICENSE_SHA256 = new Map([
	["2026.10.2", "58d1e17ffe5109a7ae296caafcadfdbe6a7d176f0bc4ab01e12a689b0499d8bd"],
]);

export async function prepareCloudflaredLicense(version, licensePath, download) {
	const expected = CLOUDFLARED_LICENSE_SHA256.get(version);
	if (!expected) throw new Error(`cloudflared ${version} has no pinned licence checksum`);
	const matches = (bytes) => createHash("sha256").update(bytes).digest("hex") === expected;
	try {
		if (matches(await readFile(licensePath))) return;
	} catch (error) {
		if (error?.code !== "ENOENT") throw error;
	}
	const license = await download(`https://raw.githubusercontent.com/cloudflare/cloudflared/${version}/LICENSE`);
	if (!matches(license)) throw new Error(`cloudflared ${version} licence checksum mismatch`);
	await writeFile(licensePath, license);
}
