import { execSync } from "node:child_process";
import { defineConfig } from "vite";
import { sentrySourceMaps } from "./vite.sentry";

const sentry = sentrySourceMaps();

// The app's VCS build stamp (__AO_BUILD_IDENTITY__). Must match the daemon's
// daemonmeta.BuildIdentity() format (full git revision, "-dirty" when the tree is
// modified) so the app recognizes a same-build daemon running from another path.
// Empty when git is unavailable → the app falls back to the path identity check.
function appBuildIdentity(): string {
	try {
		const revision = execSync("git rev-parse HEAD", { encoding: "utf8" }).trim();
		if (!revision) return "";
		let modified = false;
		try {
			modified = execSync("git status --porcelain", { encoding: "utf8" }).trim() !== "";
		} catch {
			// dirtiness unknown; treat as clean
		}
		return modified ? `${revision}-dirty` : revision;
	} catch {
		return "";
	}
}

// better-sqlite3 is a native module rebuilt for Electron by Forge. Keep it out
// of Vite's bundle so the packaged app loads the rebuilt binary from
// node_modules (the auto-unpack plugin moves that binary outside app.asar).
export default defineConfig({
	// Set only by the release build (build-artifacts.yml). Without it a packaged
	// copy never initializes Sentry (src/shared/sentry-config.ts).
	define: {
		"process.env.AO_PUBLISHED_BUILD": JSON.stringify(process.env.AO_PUBLISHED_BUILD === "1" ? "1" : ""),
		__AO_BUILD_IDENTITY__: JSON.stringify(appBuildIdentity()),
	},
	plugins: sentry.plugins,
	build: {
		sourcemap: sentry.sourcemap,
		rollupOptions: {
			external: ["better-sqlite3"],
		},
	},
});
