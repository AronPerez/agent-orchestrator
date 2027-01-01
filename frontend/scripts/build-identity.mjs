import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const repoRoot = fileURLToPath(new URL("../../", import.meta.url));
const sourcePathsFile = new URL("../../scripts/build-identity-paths.txt", import.meta.url);
const packageFile = "frontend/package.json";
const versionPatch = /^diff .*\nindex .*\n--- .*\n\+\+\+ .*\n@@ -\d+ \+\d+ @@.*\n-\t"version": "[^"\n]*",\n\+\t"version": "[^"\n]*",\n$/;

// scripts/daemon-build.sh repeats this for machines without Node; keep the two in step.
export function sourceIdentity() {
	const sourcePaths = readFileSync(sourcePathsFile, "utf8").split(/\r?\n/).filter(Boolean);
	if (!sourcePaths.length) throw new Error("Build identity source list is empty");
	const run = (...args) => execFileSync("git", args, { cwd: repoRoot, encoding: "utf8", stdio: ["ignore", "pipe", "ignore"], maxBuffer: 64 * 1024 * 1024, windowsHide: true });
	const git = (...args) => run(...args).trim();
	const status = (untracked, ...paths) => git("status", "--porcelain", `--untracked-files=${untracked}`, "--ignore-submodules=untracked", "--", ...paths);
	let revision;
	try {
		revision = git("rev-parse", "HEAD");
	} catch {
		return "";
	}
	if (!revision) return "";
	const changes = (...excluded) => status("no", ...excluded) || status("normal", ...sourcePaths, ...excluded);
	// Release workflows write their version into the tracked package.json before they build.
	const onlyVersionWritten = () => {
		try {
			run("diff", "--cached", "--quiet", "--", packageFile);
			return versionPatch.test(run("diff", "--no-ext-diff", "--no-textconv", "--no-color", "-U0", "HEAD", "--", packageFile));
		} catch {
			return false;
		}
	};
	if (!changes()) return revision;
	return onlyVersionWritten() && !changes(`:(exclude)${packageFile}`) ? revision : `${revision}-dirty`;
}
