import { execFileSync } from "node:child_process";
import { version } from "./package.json";

export function desktopBuildIdentity(): string {
	return `${version}:${appBuildIdentity()}:${process.env.AO_DESKTOP_BUILD_ID ?? "web"}`;
}

/** Source identity shared by the app and scripted daemon builds. */
export function appBuildIdentity(): string {
	try {
		const revision = execFileSync("git", ["rev-parse", "HEAD"], { encoding: "utf8" }).trim();
		if (!revision) return "";
		const modified = execFileSync("git", ["status", "--porcelain", "--untracked-files=no", "--ignore-submodules=untracked"], { encoding: "utf8" }).trim() !== "";
		return modified ? `${revision}-dirty` : revision;
	} catch { return ""; }
}
