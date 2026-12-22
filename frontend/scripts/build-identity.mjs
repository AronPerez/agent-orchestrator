import { execFileSync } from "node:child_process";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const repoRoot = fileURLToPath(new URL("../../", import.meta.url));
const sourcePathsFile = new URL("../../scripts/build-identity-paths.txt", import.meta.url);

// scripts/daemon-build.sh repeats this for machines without Node; keep the two in step.
export function sourceIdentity() {
	const sourcePaths = readFileSync(sourcePathsFile, "utf8").split(/\r?\n/).filter(Boolean);
	if (!sourcePaths.length) throw new Error("Build identity source list is empty");
	const git = (...args) => execFileSync("git", args, { cwd: repoRoot, encoding: "utf8", stdio: ["ignore", "pipe", "ignore"], maxBuffer: 64 * 1024 * 1024, windowsHide: true }).trim();
	const status = (untracked, ...paths) => git("status", "--porcelain", `--untracked-files=${untracked}`, "--ignore-submodules=untracked", "--", ...paths);
	let revision;
	try {
		revision = git("rev-parse", "HEAD");
	} catch {
		return "";
	}
	if (!revision) return "";
	return status("no") || status("normal", ...sourcePaths) ? `${revision}-dirty` : revision;
}
