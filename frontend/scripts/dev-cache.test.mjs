// @vitest-environment node
import assert from "node:assert/strict";
import { spawn } from "node:child_process";
import { once } from "node:events";
import { cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, renameSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { afterEach, describe, test } from "vitest";
import {
	assertIgnoredOutputs,
	cacheKey,
	cloneStrategies,
	cloneTree,
	entriesToPrune,
	entryDir,
	hashFiles,
	importClosure,
	lookupEntry,
	nodeModulesDrift,
	overrideDir,
	planDeps,
	planStep,
	pruneEntries,
	relativeImports,
	stableStringify,
	stampIsCurrent,
	quarantineEntry,
	storeEntry,
	withEntryLock,
	summarizeDrift,
} from "./dev-cache.mjs";
import { normalizeGoEnv } from "./dev-prepare.mjs";
import { dependencyFields, depsKeyParts, npmSelection, parseArgs, seedStore } from "./dev-warm.mjs";

const temps = [];
function tempDir() {
	const dir = mkdtempSync(path.join(tmpdir(), "ao-dev-cache-test-"));
	temps.push(dir);
	return dir;
}
afterEach(() => {
	while (temps.length > 0) rmSync(temps.pop(), { recursive: true, force: true });
});

describe("keying", () => {
	test("stableStringify ignores key order and undefined fields", () => {
		assert.equal(stableStringify({ b: 1, a: { d: [1, { y: 2, x: 1 }], c: undefined } }), stableStringify({ a: { d: [1, { x: 1, y: 2 }] }, b: 1 }));
	});

	test("hashFiles depends on contents and paths, not listing order", () => {
		const files = { "a.go": "package a", "b/c.go": "package c" };
		const read = (file) => {
			const rel = path.relative("/root", file).split(path.sep).join("/");
			if (!(rel in files)) throw Object.assign(new Error("missing"), { code: "ENOENT" });
			return Buffer.from(files[rel]);
		};
		const base = hashFiles("/root", ["a.go", "b/c.go"], read);
		assert.equal(hashFiles("/root", ["b/c.go", "a.go", "a.go"], read), base);
		files["a.go"] = "package a // edited";
		assert.notEqual(hashFiles("/root", ["a.go", "b/c.go"], read), base);
		files["a.go"] = "package a";
		// Deleting an input changes the key instead of silently dropping it.
		assert.notEqual(hashFiles("/root", ["a.go", "b/c.go", "gone.go"], read), base);
	});

	test("cacheKey is deterministic and sensitive to every part", () => {
		const parts = { step: "daemon", platform: "darwin", arch: "arm64", files: "abc", extra: { go: { version: "go1.27.4" } } };
		assert.equal(cacheKey(parts), cacheKey({ ...parts }));
		assert.equal(cacheKey(parts).length, 32);
		assert.notEqual(cacheKey(parts), cacheKey({ ...parts, arch: "x64" }));
		assert.notEqual(cacheKey(parts), cacheKey({ ...parts, extra: { go: { version: "go1.27.5" } } }));
	});

	test("cache directory overrides expand ~ and become absolute", () => {
		assert.equal(overrideDir("~/.ao/x", "/home/me"), path.resolve("/home/me/.ao/x"));
		assert.equal(overrideDir("/abs/cache", "/home/me"), path.resolve("/abs/cache"));
		assert.equal(path.isAbsolute(overrideDir("relative/cache", "/home/me")), true);
		assert.equal(overrideDir("", "/home/me"), null);
	});

	test("normalizeGoEnv makes the go.work path checkout-independent", () => {
		const a = normalizeGoEnv({ GOOS: "darwin", GOWORK: "/w/one/go.work", CGO_ENABLED: "1" }, "/w/one");
		const b = normalizeGoEnv({ GOOS: "darwin", GOWORK: "/w/two/go.work", CGO_ENABLED: "1" }, "/w/two");
		assert.deepEqual(a, b);
		assert.equal(a.GOWORK, "go.work");
		assert.equal(normalizeGoEnv({ GOWORK: "off" }, "/w").GOWORK, "off");
	});
});

describe("import closure", () => {
	test("relativeImports finds static, side-effect, re-export and dynamic imports only", () => {
		const source = [
			'import { a } from "./a";',
			'import "./side.css?inline";',
			'export { b } from "../shared/b.js";',
			'const c = await import("./c");',
			'import React from "react";',
		].join("\n");
		assert.deepEqual(relativeImports(source), ["./a", "./side.css", "../shared/b.js", "./c"]);
		assert.deepEqual(relativeImports('import{s}from"../shared/s.js";export*from"./all";'), ["../shared/s.js", "./all"]);
	});

	test("follows relative imports across folders and reports what it cannot resolve", () => {
		const sources = {
			"src/ext/background.ts": 'import { m } from "../main/matcher";\nimport { s } from "../shared/sanitize.js";\nimport { x } from "./missing";',
			"src/main/matcher.ts": 'import { u } from "./util/index";',
			"src/main/util/index.ts": "export const u = 1;",
			"src/shared/sanitize.ts": "export const s = 1;",
		};
		const closure = importClosure("/repo", ["src/ext/background.ts"], {
			isFile: (file) => path.relative("/repo", file).split(path.sep).join("/") in sources,
			read: (file) => sources[path.relative("/repo", file).split(path.sep).join("/")],
		});
		assert.deepEqual(closure.files, ["src/ext/background.ts", "src/main/matcher.ts", "src/main/util/index.ts", "src/shared/sanitize.ts"]);
		assert.deepEqual(closure.unresolved, ["src/ext/background.ts -> ./missing"]);
	});

	test("never resolves above the root", () => {
		const closure = importClosure("/repo", ["a.ts"], { isFile: () => true, read: () => 'import "../outside";' });
		assert.deepEqual(closure.unresolved, ["a.ts -> ../outside"]);
	});
});

describe("cloning", () => {
	test("every platform ends with a plain copy", () => {
		assert.deepEqual(cloneStrategies("darwin"), ["clonefile", "cp-clone", "copy"]);
		assert.deepEqual(cloneStrategies("linux"), ["cp-reflink", "copy"]);
		assert.deepEqual(cloneStrategies("win32"), ["copy"]);
	});

	test("falls back strategy by strategy and cleans partial output", () => {
		const root = tempDir();
		const src = path.join(root, "src");
		mkdirSync(src);
		writeFileSync(path.join(src, "f"), "x");
		const dst = path.join(root, "out", "dst");
		const attempts = [];
		const run = (command, args) => {
			if (command === "xcode-select") return { status: 0 };
			attempts.push(command === "cp" ? `cp ${args[0]}` : "clonefile");
			mkdirSync(dst, { recursive: true }); // partial output a failed attempt leaves behind
			return { status: 1, stderr: "not supported" };
		};
		const method = cloneTree(src, dst, { platform: "darwin", run, copy: cpSync });
		assert.equal(method, "copy");
		assert.deepEqual(attempts, ["clonefile", "cp -c"]);
		assert.equal(readFileSync(path.join(dst, "f"), "utf8"), "x");
	});

	test("refuses to overwrite an existing destination", () => {
		const root = tempDir();
		mkdirSync(path.join(root, "dst"));
		assert.throws(() => cloneTree(root, path.join(root, "dst"), { platform: "win32" }), /refusing to clone over/);
	});
});

describe("cache entries", () => {
	test("store then lookup round-trips, omitting per-checkout caches", () => {
		const root = tempDir();
		const src = path.join(root, "node_modules");
		mkdirSync(path.join(src, ".vite", "deps"), { recursive: true });
		mkdirSync(path.join(src, "react"), { recursive: true });
		writeFileSync(path.join(src, "react", "index.js"), "react");
		writeFileSync(path.join(root, "package-lock.json"), "{}");
		const cache = path.join(root, "cache");
		const copy = (from, to) => cpSync(from, to, { recursive: true });
		assert.equal(lookupEntry(cache, "node_modules", "k1"), null);
		storeEntry(cache, "node_modules", "k1", src, {}, { clone: copy, omit: [".vite"], files: { "package-lock.json": path.join(root, "package-lock.json") } });
		const output = lookupEntry(cache, "node_modules", "k1");
		assert.equal(readFileSync(path.join(output, "react", "index.js"), "utf8"), "react");
		assert.equal(existsSync(path.join(output, ".vite")), false);
		assert.equal(readFileSync(path.join(entryDir(cache, "node_modules", "k1"), "package-lock.json"), "utf8"), "{}");
		// A second store of the same key keeps the first entry untouched.
		writeFileSync(path.join(src, "react", "index.js"), "changed");
		storeEntry(cache, "node_modules", "k1", src, {}, { clone: copy });
		assert.equal(readFileSync(path.join(output, "react", "index.js"), "utf8"), "react");
	});

	test("moves an incomplete leftover aside instead of deleting it, then publishes", () => {
		const root = tempDir();
		const src = path.join(root, "src");
		mkdirSync(src);
		writeFileSync(path.join(src, "f"), "mine");
		const cache = path.join(root, "cache");
		const final = entryDir(cache, "daemon", "k");
		mkdirSync(path.join(final, "output"), { recursive: true });
		writeFileSync(path.join(final, "output", "f"), "half-written");
		const copy = (from, to) => cpSync(from, to, { recursive: true });
		assert.equal(storeEntry(cache, "daemon", "k", src, {}, { clone: copy }), final);
		assert.equal(readFileSync(path.join(final, "output", "f"), "utf8"), "mine");
		const aside = readdirSync(path.dirname(entryDir(cache, "daemon", "k"))).filter((name) => name.startsWith(".tmp-stale-k-"));
		assert.equal(aside.length, 1);
		assert.equal(readFileSync(path.join(path.dirname(entryDir(cache, "daemon", "k")), aside[0], "output", "f"), "utf8"), "half-written");
	});

	test("excludes a second process and releases the lock after a crash", async () => {
		const cache = path.join(tempDir(), "cache");
		const moduleUrl = new URL("./dev-cache.mjs", import.meta.url).href;
		const script = `
			import { withEntryLock } from ${JSON.stringify(moduleUrl)};
			withEntryLock(${JSON.stringify(cache)}, "daemon", "k", () => {
				process.stdout.write("held\\n");
				Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 30000);
			});
		`;
		const child = spawn(process.execPath, ["--input-type=module", "-e", script], { stdio: ["ignore", "pipe", "pipe"] });
		try {
			const [ready] = await once(child.stdout, "data");
			assert.equal(String(ready), "held\n");
			assert.throws(() => withEntryLock(cache, "daemon", "k", () => {}, { waitMs: 50 }), /locked|busy/i);
		} finally {
			child.kill("SIGKILL");
			await once(child, "exit");
		}
		assert.equal(withEntryLock(cache, "daemon", "k", () => "recovered"), "recovered");
	});

	test("fails closed when the lock database cannot be opened", () => {
		const cache = tempDir();
		mkdirSync(path.join(cache, ".ao-cache-v2", ".lock.sqlite"), { recursive: true });
		let called = false;
		assert.throws(() => withEntryLock(cache, "daemon", "k", () => { called = true; }));
		assert.equal(called, false);
	});

	test("leaves legacy entries and locks untouched", () => {
		const root = tempDir();
		const old = path.join(root, "daemon", "k");
		mkdirSync(path.join(old, "output"), { recursive: true });
		writeFileSync(path.join(old, "meta.json"), "old");
		writeFileSync(path.join(old, "output", "f"), "old");
		const src = path.join(root, "src");
		mkdirSync(src);
		writeFileSync(path.join(src, "f"), "new");
		assert.equal(lookupEntry(root, "daemon", "k"), null);
		storeEntry(root, "daemon", "k", src, {}, { clone: (a, b) => cpSync(a, b, { recursive: true }) });
		pruneEntries(root, "daemon", 0);
		assert.equal(readFileSync(path.join(old, "output", "f"), "utf8"), "old");
	});

	test("legacy takeover cannot expose a new lock or touch the new cache", () => {
		const root = tempDir();
		const old = path.join(root, "daemon", ".tmp-lock-k");
		mkdirSync(old, { recursive: true });
		writeFileSync(path.join(old, "owner"), "legacy");
		withEntryLock(root, "daemon", "k", () => {
			renameSync(old, `${old}-stale`);
			assert.throws(() => withEntryLock(root, "daemon", "k", () => {}, { waitMs: 50 }), /locked|busy/i);
		});
		assert.equal(readFileSync(path.join(`${old}-stale`, "owner"), "utf8"), "legacy");
		assert.equal(existsSync(old), false);
		assert.equal(withEntryLock(root, "daemon", "k", () => "available"), "available");
	});

	test("never allows concurrent builders into the protected section", async () => {
		const root = tempDir();
		const cache = path.join(root, "cache");
		const inside = path.join(root, "inside");
		const violations = path.join(root, "violations");
		const barrier = path.join(root, "go");
		const moduleUrl = new URL("./dev-cache.mjs", import.meta.url).href;
		const script = `
			import { appendFileSync, existsSync, rmSync, writeFileSync } from "node:fs";
			const { withEntryLock } = await import(${JSON.stringify(moduleUrl)});
			while (!existsSync(${JSON.stringify(barrier)})) await new Promise((r) => setTimeout(r, 1));
			withEntryLock(${JSON.stringify(cache)}, "daemon", "k", () => {
				let mine = false;
				try { writeFileSync(${JSON.stringify(inside)}, "", { flag: "wx" }); mine = true; }
				catch (error) { if (error.code !== "EEXIST") throw error; appendFileSync(${JSON.stringify(violations)}, "overlap\\n"); }
				Atomics.wait(new Int32Array(new SharedArrayBuffer(4)), 0, 0, 30);
				if (mine) rmSync(${JSON.stringify(inside)});
			});
		`;
		const children = Array.from({ length: 5 }, () => spawn(process.execPath, ["--input-type=module", "-e", script], { stdio: ["ignore", "ignore", "pipe"] }));
		const exits = children.map((child) => new Promise((resolve) => {
			let stderr = "";
			child.stderr.on("data", (chunk) => (stderr += chunk));
			child.on("exit", (code) => resolve({ code, stderr }));
		}));
		writeFileSync(barrier, "");
		for (const result of await Promise.all(exits)) assert.deepEqual(result, { code: 0, stderr: "" });
		assert.equal(existsSync(violations), false);
	}, 30_000);

	test("quarantines an entry only while it is still bad", () => {
		const root = tempDir();
		const cache = path.join(root, "cache");
		const final = entryDir(cache, "daemon", "k");
		mkdirSync(path.join(final, "output"), { recursive: true });
		writeFileSync(path.join(final, "meta.json"), "{}");
		assert.equal(quarantineEntry(cache, "daemon", "k", () => false), false);
		assert.equal(existsSync(final), true);
		assert.equal(quarantineEntry(cache, "daemon", "k", () => true), true);
		assert.equal(existsSync(final), false);
		assert.equal(readdirSync(path.dirname(entryDir(cache, "daemon", "k"))).filter((name) => name.startsWith(".tmp-stale-k-")).length, 1);
	});

	test("never replaces an entry another checkout completed during the store", () => {
		const root = tempDir();
		const src = path.join(root, "src");
		mkdirSync(src);
		writeFileSync(path.join(src, "f"), "mine");
		const cache = path.join(root, "cache");
		const final = entryDir(cache, "daemon", "k");
		const racingClone = (from, to) => {
			cpSync(from, to, { recursive: true });
			// The other checkout's rename lands while this clone runs.
			mkdirSync(path.join(final, "output"), { recursive: true });
			writeFileSync(path.join(final, "output", "f"), "theirs");
			writeFileSync(path.join(final, "meta.json"), "{}");
		};
		assert.equal(storeEntry(cache, "daemon", "k", src, {}, { clone: racingClone }), final);
		assert.equal(readFileSync(path.join(final, "output", "f"), "utf8"), "theirs");
		assert.deepEqual(readdirSync(path.dirname(entryDir(cache, "daemon", "k"))), ["k"]);
	});

	test("prunes all but the newest entries and only stale temporaries", () => {
		const now = 10 * 60 * 60 * 1000;
		const entries = [
			{ name: "old", mtimeMs: 1 },
			{ name: "new", mtimeMs: 5 },
			{ name: "mid", mtimeMs: 3 },
			{ name: ".tmp-crashed", mtimeMs: 0 },
			{ name: ".tmp-active", mtimeMs: now - 1000 },
		];
		assert.deepEqual(entriesToPrune(entries, 2, now), ["old", ".tmp-crashed"]);
	});
});

describe("decisions", () => {
	test("stamps must match key and sentinel fingerprint", () => {
		const fingerprint = [["ao", 10, 1000]];
		assert.equal(stampIsCurrent({ key: "k", fingerprint }, "k", [["ao", 10, 1000]]), true);
		assert.equal(stampIsCurrent({ key: "k", fingerprint }, "other", fingerprint), false);
		assert.equal(stampIsCurrent({ key: "k", fingerprint }, "k", [["ao", 11, 1000]]), false);
		assert.equal(stampIsCurrent({ key: "k", fingerprint }, "k", null), false);
		assert.equal(stampIsCurrent(undefined, "k", fingerprint), false);
	});

	test("planStep never trusts an unkeyed step", () => {
		assert.equal(planStep({ key: null, stampCurrent: true, cachedOutput: "/c" }), "build");
		assert.equal(planStep({ key: "k", stampCurrent: true, cachedOutput: null }), "skip");
		assert.equal(planStep({ key: "k", stampCurrent: false, cachedOutput: "/c" }), "restore");
		assert.equal(planStep({ key: "k", stampCurrent: false, cachedOutput: null }), "build");
	});

	test("planDeps clones only an identical lockfile and leaves foreign installs alone", () => {
		const base = { hasNodeModules: false, installedKey: null, key: "k", storeHit: true, lockfilesIdentical: true, cloneSupported: true };
		assert.equal(planDeps(base).action, "clone");
		assert.equal(planDeps({ ...base, lockfilesIdentical: false }).action, "install");
		assert.equal(planDeps({ ...base, storeHit: false }).action, "install");
		assert.equal(planDeps({ ...base, cloneSupported: false }).action, "install");
		assert.equal(planDeps({ ...base, hasNodeModules: true, installedKey: "k" }).action, "keep");
		assert.equal(planDeps({ ...base, hasNodeModules: true, installedKey: null }).action, "foreign");
		assert.equal(planDeps({ ...base, hasNodeModules: true, installedKey: "stale" }).action, "clone");
		assert.equal(planDeps({ ...base, hasNodeModules: true, installedKey: null, drift: true }).action, "clone");
		// A stamped install that drifted is replaced too.
		assert.equal(planDeps({ ...base, hasNodeModules: true, installedKey: "k", drift: true }).action, "clone");
	});

	test("nodeModulesDrift reports missing and mismatched packages, not optional ones", () => {
		const f = path.join(path.sep, "f");
		const files = {
			[path.join(f, "package-lock.json")]: {
				packages: {
					"": { name: "app" },
					"node_modules/a": { version: "1.0.0" },
					"node_modules/b": { version: "2.0.0" },
					"node_modules/c": { version: "1.0.0" },
					"node_modules/fsevents": { version: "2.3.3", optional: true },
					"node_modules/a/node_modules/bundled": { version: "1.0.0", inBundle: true },
					"node_modules/a/node_modules/d": { version: "3.0.0" },
				},
			},
			[path.join(f, "node_modules", ".package-lock.json")]: {
				packages: {
					"node_modules/a": { version: "1.0.0" },
					"node_modules/b": { version: "1.9.0" },
					"node_modules/a/node_modules/d": { version: "3.0.0" },
				},
			},
		};
		const read = (file) => files[file] ?? null;
		const exists = () => true;
		assert.deepEqual(nodeModulesDrift(f, { read, hasDir: () => true, exists }), ["b 1.9.0 (lockfile 2.0.0)", "c missing"]);
		assert.deepEqual(nodeModulesDrift(f, { read, hasDir: () => false, exists }), ["node_modules is missing"]);
		// A required package deleted by hand while npm's record still lists it.
		const gone = path.join(f, "node_modules", "a", "node_modules", "d");
		assert.deepEqual(nodeModulesDrift(f, { read, hasDir: () => true, exists: (dir) => dir !== gone }), ["b 1.9.0 (lockfile 2.0.0)", "c missing", "d missing"]);
		// Without npm's hidden lockfile there is nothing to compare, so no drift.
		assert.deepEqual(nodeModulesDrift(f, { read: (file) => (file.includes(".package-lock") ? null : read(file)), hasDir: () => true, exists }), []);
	});

	test("summarizeDrift caps the list", () => {
		assert.equal(summarizeDrift(["a", "b"]), "a, b");
		assert.equal(summarizeDrift(["a", "b", "c", "d", "e"]), "a, b, c, and 2 more");
	});

	test("assertIgnoredOutputs rejects unignored or tracked targets", () => {
		const fakeGit = ({ ignored, tracked }) => (command, args) => {
			if (args.includes("check-ignore")) return { status: ignored ? 0 : 1 };
			return { status: 0, stdout: tracked ? "frontend/daemon/ao\0" : "" };
		};
		assert.doesNotThrow(() => assertIgnoredOutputs("/repo", ["frontend/daemon"], fakeGit({ ignored: true, tracked: false })));
		assert.throws(() => assertIgnoredOutputs("/repo", ["frontend/daemon"], fakeGit({ ignored: false, tracked: false })), /not ignored/);
		assert.throws(() => assertIgnoredOutputs("/repo", ["frontend/daemon"], fakeGit({ ignored: true, tracked: true })), /tracked files/);
	});
});

describe("dev-warm", () => {
	test("parses its flags and rejects unknown ones", () => {
		assert.deepEqual(parseArgs(["--worktree", "/w", "--dry-run", "--reuse-daemon", "/a/ao"]), {
			worktree: "/w",
			dryRun: true,
			skipPrepare: false,
			replace: false,
			reuseDaemon: "/a/ao",
		});
		assert.throws(() => parseArgs(["--worktree"]), /needs a path/);
		assert.throws(() => parseArgs(["--fast"]), /unknown argument/);
	});

	test("never stores an install that lacks a locked package", () => {
		const root = tempDir();
		const store = path.join(root, "store");
		const frontend = path.join(root, "frontend");
		const nodeModules = path.join(frontend, "node_modules");
		const react = { "node_modules/react": { version: "19.0.0" } };
		const all = JSON.stringify({ packages: { ...react, "node_modules/vite": { version: "7.0.0", dev: true } } });
		mkdirSync(path.join(nodeModules, "react"), { recursive: true });
		writeFileSync(path.join(frontend, "package-lock.json"), all);
		// `npm ci` with omit=dev in .npmrc leaves this behind and exits 0.
		writeFileSync(path.join(nodeModules, ".package-lock.json"), JSON.stringify({ packages: react }));
		seedStore(store, "k", frontend, nodeModules);
		assert.equal(lookupEntry(store, "node_modules", "k"), null);

		mkdirSync(path.join(nodeModules, "vite"));
		writeFileSync(path.join(nodeModules, ".package-lock.json"), all);
		seedStore(store, "k", frontend, nodeModules);
		assert.notEqual(lookupEntry(store, "node_modules", "k"), null);
	});

	test("the install key follows the lockfile and dependencies, not scripts", () => {
		const packageJSON = { scripts: { dev: "a" }, dependencies: { react: "^19" }, devDependencies: { vite: "^7" } };
		const parts = { lockfile: Buffer.from("lock"), packageJSON, linkedPackageJSONs: {}, node: "v24.1.0", npm: "11.0.0", platform: "darwin", arch: "arm64" };
		const key = cacheKey(depsKeyParts(parts));
		assert.deepEqual(dependencyFields(packageJSON), { dependencies: { react: "^19" }, devDependencies: { vite: "^7" } });
		assert.equal(cacheKey(depsKeyParts({ ...parts, packageJSON: { ...packageJSON, scripts: { dev: "b" } } })), key);
		assert.notEqual(cacheKey(depsKeyParts({ ...parts, lockfile: Buffer.from("lock2") })), key);
		assert.notEqual(cacheKey(depsKeyParts({ ...parts, node: "v24.2.0" })), key);
		assert.notEqual(cacheKey(depsKeyParts({ ...parts, selection: npmSelection({ npm_config_omit: "dev" }) })), key);
		assert.deepEqual(npmSelection({ PATH: "/bin" }), {});
		assert.notEqual(cacheKey(depsKeyParts({ ...parts, linkedPackageJSONs: { "../packages/ui": { dependencies: { a: "1" } } } })), key);
	});
});
