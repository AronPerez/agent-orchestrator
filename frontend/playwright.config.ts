import { defineConfig } from "@playwright/test";

// Overridable because 5173 is not ours alone: another worktree's
// `electron-forge start` also listens there, and with reuseExistingServer the
// suite silently runs against ITS renderer — which is built for Electron and
// fails in confusing, unrelated ways. Set AO_E2E_PORT to run alongside one.
const port = Number(process.env.AO_E2E_PORT ?? 5173);

export default defineConfig({
	testDir: "e2e",
	retries: process.env.CI ? 1 : 0,
	// Slow hosted runners need more than 5 seconds for a chat page's first paint.
	// Keep local waits at 5 seconds so real misses fail fast.
	expect: { timeout: process.env.CI ? 15_000 : 5_000 },
	reporter: process.env.CI ? [["list"], ["github"]] : "list",
	use: {
		baseURL: `http://127.0.0.1:${port}`,
	},
	webServer: {
		// dev:web serves the renderer alone (VITE_NO_ELECTRON=1) — no Electron child to
		// launch, which is all the browser-based e2e suite needs. In CI, AO_SMOKE_BUILT=1
		// builds once and serves the static bundle over vite preview instead of transforming
		// thousands of ESM modules per page load.
		command: process.env.AO_PERF_PRODUCTION === "1"
			? "node scripts/performance-web.mjs"
			: process.env.AO_SMOKE_BUILT === "1"
				? "node scripts/smoke-web.mjs"
				: `npm run dev:web -- --port ${port} --host 127.0.0.1`,
		port,
		timeout: process.env.AO_SMOKE_BUILT === "1" ? 120_000 : 60_000,
		reuseExistingServer: !process.env.CI,
		// The specs cover upstream's UI, Cloud included (src/shared/fork-build.ts).
		env: { VITE_AO_FORK_BUILD: "0" },
	},
});
