import { defineConfig } from "vite";
import { sentrySourceMaps } from "./vite.sentry";
import { appBuildIdentity, desktopBuildIdentity } from "./vite.build-identity";

const sentry = sentrySourceMaps();

// Keep node:sqlite external so Electron loads its built-in SQLite module at runtime.
export default defineConfig({
	// Set only by the release build (build-artifacts.yml). Without it a packaged
	// copy never initializes Sentry (src/shared/sentry-config.ts).
	define: {
		__AO_BUILD_IDENTITY__: JSON.stringify(appBuildIdentity()),
		__AO_DESKTOP_BUILD_ID__: JSON.stringify(desktopBuildIdentity()),
		"process.env.AO_PUBLISHED_BUILD": JSON.stringify(process.env.AO_PUBLISHED_BUILD === "1" ? "1" : ""),
	},
	plugins: sentry.plugins,
	build: {
		sourcemap: sentry.sourcemap,
		rollupOptions: {
external: ["node:sqlite", "original-fs"],
		},
	},
});
