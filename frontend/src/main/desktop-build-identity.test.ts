// @vitest-environment node
import { spawnSync } from "node:child_process";
import { chmodSync, cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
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
	git(root, "-c", "user.name=Test", "-c", "user.email=test@example.com", "commit", "-qm", "made-up");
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

function stamps(root: string, cwd = join(root, "frontend")) {
	return {
		app: appStamp(root, cwd),
		desktopDaemon: daemonStamp(root, cwd, process.execPath, "frontend/scripts/build-daemon.mjs"),
		localDaemon: daemonStamp(root, cwd, "bash", "scripts/daemon-build.sh"),
	};
}

const everywhere = (stamp: string) => ({ app: stamp, desktopDaemon: stamp, localDaemon: stamp });

// The fake Go executable uses a POSIX shebang.
describe.skipIf(process.platform === "win32")("source identity of a checkout", { timeout: 60_000 }, () => {
	it.each([
		"backend/internal/example/new.go",
		"backend/cmd/new tool/main.go",
		"frontend/src/renderer/new view.tsx",
		"frontend/vite.new.ts",
		"packages/shared/new/new.ts",
	])("counts the new source file %s in the app and both daemon builds", (file) => {
		const { root, head } = throwawayCheckout();
		put(root, file);
		expect(stamps(root)).toEqual(everywhere(`${head}-dirty`));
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
