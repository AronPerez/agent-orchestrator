// @vitest-environment node
import { spawnSync } from "node:child_process";
import { chmodSync, cpSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, symlinkSync, writeFileSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { pathToFileURL } from "node:url";
import { afterEach, describe, expect, it, vi } from "vitest";
import { desktopBuildIdentity } from "../../vite.build-identity";

afterEach(() => vi.unstubAllEnvs());

it("shares one invocation's desktop identity and distinguishes same-commit rebuilds", () => {
	vi.stubEnv("AO_DESKTOP_BUILD_ID", "first-build");
	const main = desktopBuildIdentity();
	expect(desktopBuildIdentity()).toBe(main);
	vi.stubEnv("AO_DESKTOP_BUILD_ID", "second-build");
	expect(desktopBuildIdentity()).not.toBe(main);
});

const checkout = resolve("..");
const dirs: string[] = [];
afterEach(() => {
	for (const dir of dirs.splice(0)) rmSync(dir, { recursive: true, force: true });
});

const buildEnv = (root: string) => ({
	PATH: `${join(root, "..", "bin")}:/usr/bin:/bin`,
	HOME: join(root, ".."),
	BUILD_LOG: join(root, "..", "go.log"),
	GIT_CONFIG_GLOBAL: "/dev/null",
	GIT_CONFIG_NOSYSTEM: "1",
});

function git(root: string, ...args: string[]): string {
	const result = spawnSync("git", args, { cwd: root, env: buildEnv(root), encoding: "utf8" });
	expect(result.status, result.stderr).toBe(0);
	return result.stdout.trim();
}

function put(root: string, file: string, text = "made-up\n") {
	mkdirSync(dirname(join(root, file)), { recursive: true });
	writeFileSync(join(root, file), text);
}

function throwawayCheckout(): { root: string; head: string } {
	const dir = mkdtempSync(join(tmpdir(), "ao build identity "));
	dirs.push(dir);
	const root = join(dir, "my checkout");
	const withoutInstalls = { recursive: true, filter: (source: string) => !source.includes("node_modules") };
	for (const folder of ["scripts", "frontend/scripts"]) cpSync(join(checkout, folder), join(root, folder), withoutInstalls);
	for (const file of [".gitignore", "frontend/package.json", "frontend/vite.build-identity.ts"]) cpSync(join(checkout, file), join(root, file));
	put(root, "backend/go.mod", "module example.com/made-up\ngo 1.27.4\n");
	put(root, "backend/internal/example/example.go");
	put(root, "frontend/vite.config.ts", 'import { appBuildIdentity } from "./vite.build-identity";\nexport default { define: { stamp: appBuildIdentity() } };\n');
	put(root, "docs/guide.md");
	put(root, "../bin/go", `#!${process.execPath}
const args = process.argv.slice(2);
if (args[0] === "version") console.log("go version go1.27.4 darwin/arm64");
if (args[0] === "build") { require("node:fs").appendFileSync(process.env.BUILD_LOG, args.join(" ") + "\\n"); process.exit(9); }
`);
	chmodSync(join(dir, "bin/go"), 0o755);
	git(root, "init", "-q");
	git(root, "add", ".");
	git(root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit", "-qm", "made-up");
	return { root, head: git(root, "rev-parse", "HEAD") };
}

// The fake Go fails on `go build`, so neither script gets past it to install anything.
function daemonStamp(root: string, cwd: string, command: string, script: string): string | undefined {
	const env = buildEnv(root);
	rmSync(env.BUILD_LOG, { force: true });
	const result = spawnSync(command, [join(root, script)], { cwd, env, encoding: "utf8" });
	expect(result.status, result.stderr).not.toBe(0);
	return /\.buildStamp=(\S*)/.exec(readFileSync(env.BUILD_LOG, "utf8"))?.[1];
}

function appStamp(root: string, cwd: string): string {
	mkdirSync(join(root, "frontend/node_modules"), { recursive: true });
	const vite = pathToFileURL(createRequire(import.meta.url).resolve("vite")).href;
	const config = JSON.stringify(join(root, "frontend/vite.config.ts"));
	const load = `const { loadConfigFromFile } = await import(${JSON.stringify(vite)});
const loaded = await loadConfigFromFile({ command: "build", mode: "production" }, ${config});
process.stdout.write(JSON.stringify(loaded.config.define.stamp));`;
	const result = spawnSync(process.execPath, ["--input-type=module", "-e", load], { cwd, env: buildEnv(root), encoding: "utf8" });
	expect(result.status, result.stderr).toBe(0);
	return JSON.parse(result.stdout);
}

// What the app's Vite config calls, without loading the config.
function runSourceIdentity(root: string) {
	const module = pathToFileURL(join(root, "frontend/scripts/build-identity.mjs")).href;
	return spawnSync(process.execPath, ["--input-type=module", "-e", `import { sourceIdentity } from ${JSON.stringify(module)}; console.log(sourceIdentity());`], { cwd: root, env: buildEnv(root), encoding: "utf8" });
}

function stamps(root: string, cwd = join(root, "frontend"), app = appStamp(root, cwd)) {
	return {
		app,
		desktopDaemon: daemonStamp(root, cwd, process.execPath, "frontend/scripts/build-daemon.mjs"),
		localDaemon: daemonStamp(root, cwd, "bash", "scripts/daemon-build.sh"),
	};
}

const everywhere = (stamp: string) => ({ app: stamp, desktopDaemon: stamp, localDaemon: stamp });

const packageFile = "frontend/package.json";
const versionWriters = [...new Set(["build-artifacts", "fork-release", "host-packages", "linux-arm64-host"].flatMap((name) => {
	const writers = readFileSync(join(checkout, `.github/workflows/${name}.yml`), "utf8").match(/node -e ".*p\.version=.*"$/gm);
	if (!writers) throw new Error(`${name}.yml no longer writes the version this way`);
	return writers;
}))];

function writeReleaseVersion(root: string, writer = versionWriters[0]) {
	const version = "99.1.2-fork.3";
	const env = { ...buildEnv(root), PATH: `${dirname(process.execPath)}:/usr/bin:/bin`, VERSION: version, BUILD_VERSION: version };
	const result = spawnSync("bash", ["-c", writer], { cwd: join(root, "frontend"), env, encoding: "utf8" });
	expect(result.status, result.stderr).toBe(0);
	expect(JSON.parse(readFileSync(join(root, packageFile), "utf8")).version).toBe(version);
}

function editPackage(root: string, from: string | RegExp, to: string) {
	const before = readFileSync(join(root, packageFile), "utf8");
	const after = before.replace(from, to);
	expect(after).not.toBe(before);
	writeFileSync(join(root, packageFile), after);
}

// The fake Go executable uses a POSIX shebang.
describe.skipIf(process.platform === "win32")("source identity of a checkout", { timeout: 60_000 }, () => {
	it.each([
		"backend/internal/example/new.go",
		"backend/cmd/new tool/main.go",
		"frontend/src/renderer/new view.tsx",
		"frontend/vite.new.ts",
		"frontend/public/new.svg",
		"packages/shared/new/new.ts",
	])("counts the new source file %s in the app and both daemon builds", (file) => {
		const { root, head } = throwawayCheckout();
		put(root, file);
		expect(stamps(root)).toEqual(everywhere(`${head}-dirty`));
	});

	it("ignores a linked dependency directory", () => {
		const { root, head } = throwawayCheckout();
		mkdirSync(join(root, "..", "dependencies"));
		symlinkSync(join(root, "..", "dependencies"), join(root, "frontend/node_modules"), "dir");
		expect(stamps(root)).toEqual(everywhere(head));
	});

	it.each(["blank", "no-final-newline", "empty", "missing", "invalid"])("handles the %s source list in both readers", (variant) => {
		const { root, head } = throwawayCheckout();
		const list = join(root, "scripts/build-identity-paths.txt");
		git(root, "update-index", "--assume-unchanged", "scripts/build-identity-paths.txt");
		if (variant === "missing") rmSync(list);
		else if (variant === "empty") writeFileSync(list, "\n\n");
		else if (variant === "invalid") writeFileSync(list, ":(bad)example\n");
		else if (variant === "blank") {
			writeFileSync(list, "backend/internal\n\n");
			put(root, "notes.md");
		} else {
			writeFileSync(list, "backend/internal\nfrontend/public");
			put(root, "frontend/public/new.svg");
		}
		const env = buildEnv(root);
		const node = runSourceIdentity(root);
		const shell = spawnSync("bash", [join(root, "scripts/daemon-build.sh")], { cwd: root, env, encoding: "utf8" });
		if (["empty", "missing", "invalid"].includes(variant)) {
			put(root, "frontend/daemon/ao", "previous daemon");
			const daemon = spawnSync(process.execPath, [join(root, "frontend/scripts/build-daemon.mjs")], { cwd: root, env, encoding: "utf8" });
			expect(node.status).not.toBe(0);
			expect(shell.status).not.toBe(0);
			expect(daemon.status).not.toBe(0);
			expect(existsSync(env.BUILD_LOG)).toBe(false);
			expect(readFileSync(join(root, "frontend/daemon/ao"), "utf8")).toBe("previous daemon");
			expect(node.stderr).not.toBe("");
			expect(shell.stderr).not.toBe("");
		} else {
			const expected = variant === "blank" ? head : `${head}-dirty`;
			expect(node.status, node.stderr).toBe(0);
			expect(node.stdout.trim()).toBe(expected);
			expect(shell.status).toBe(9);
			expect(readFileSync(env.BUILD_LOG, "utf8")).toContain(`.buildStamp=${expected}`);
		}
	});

	it("ignores new files outside the source folders and files git ignores", () => {
		const { root, head } = throwawayCheckout();
		for (const file of ["notes.md", "docs/notes.md", "frontend/e2e/new.spec.ts", "frontend/report/shot.png", "backend/internal/example/debug.log"]) put(root, file);
		expect(stamps(root)).toEqual(everywhere(head));
	});

	it("gives a clean tree the same stamp twice and still counts a tracked edit anywhere", () => {
		const { root, head } = throwawayCheckout();
		expect(stamps(root)).toEqual(everywhere(head));
		expect(stamps(root)).toEqual(everywhere(head));
		put(root, "docs/guide.md", "edited\n");
		expect(stamps(root)).toEqual(everywhere(`${head}-dirty`));
		git(root, "add", "docs/guide.md");
		expect(stamps(root)).toEqual(everywhere(`${head}-dirty`));
		git(root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "-c", "commit.gpgsign=false", "-c", "core.hooksPath=/dev/null", "commit", "-qm", "second fixture");
		const nextHead = git(root, "rev-parse", "HEAD");
		expect(nextHead).not.toBe(head);
		expect(stamps(root)).toEqual(everywhere(nextHead));
	});

	it.each(versionWriters)("keeps an untouched checkout clean after a release writes its version (form %#)", (writer) => {
		const { root, head } = throwawayCheckout();
		writeReleaseVersion(root, writer);
		expect(git(root, "status", "--porcelain")).toBe(`M ${packageFile}`);
		expect(stamps(root)).toEqual(everywhere(head));
	});

	it.each<[string, (root: string) => void]>([
		["another line of package.json", (root) => editPackage(root, '"private": true', '"private": false')],
		["a line added beside the version", (root) => editPackage(root, /^(\t"version": .*)$/m, '$1\n\t"extra": true,')],
		["a nested version", (root) => editPackage(root, '"scripts": {', '"scripts": {\n\t\t"version": "1.0.0",')],
		["a reformatted version line", (root) => editPackage(root, '\t"version": ', '  "version": ')],
		["a deleted version line", (root) => editPackage(root, /^\t"version": .*\n/m, "")],
		["a moved version line", (root) => editPackage(root, /^(\t"version": .*\n)(.*\n)/m, "$2$1")],
		["a doubled version line", (root) => editPackage(root, /^(\t"version": .*\n)/m, "$1$1")],
		["a changed file mode", (root) => chmodSync(join(root, packageFile), 0o755)],
		["an edit that is only staged", (root) => {
			const released = readFileSync(join(root, packageFile), "utf8");
			editPackage(root, '"private": true', '"private": false');
			git(root, "add", packageFile);
			writeFileSync(join(root, packageFile), released);
		}],
		["another tracked file", (root) => put(root, "docs/guide.md", "edited\n")],
		["a new source file", (root) => put(root, "backend/internal/example/new.go")],
	])("counts %s beside a release version in the app and both daemon builds", (_name, change) => {
		const { root, head } = throwawayCheckout();
		writeReleaseVersion(root);
		change(root);
		expect(stamps(root, root, runSourceIdentity(root).stdout.trim())).toEqual(everywhere(`${head}-dirty`));
	});

	it("gives the same answer in a linked worktree and from any starting folder", () => {
		const { root, head } = throwawayCheckout();
		const linked = join(root, "..", "linked checkout");
		git(root, "worktree", "add", "-q", "--detach", linked);
		put(linked, "backend/internal/example/new.go");
		expect(stamps(linked, join(linked, "docs"))).toEqual(everywhere(`${head}-dirty`));
		expect(stamps(root)).toEqual(everywhere(head));
	});

	it("leaves the stamp empty when git cannot answer", () => {
		const { root } = throwawayCheckout();
		rmSync(join(root, ".git"), { recursive: true, force: true });
		expect(stamps(root)).toEqual(everywhere(""));
	});
});
