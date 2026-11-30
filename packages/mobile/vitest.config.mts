import { configDefaults, defineConfig } from "vitest/config";

export default defineConfig({
	test: {
		setupFiles: ["./vitest.setup.ts"],
		// scripts/*.test.js are standalone node assert scripts
		// (`node scripts/<name>.test.js`), not vitest suites.
		exclude: [...configDefaults.exclude, "scripts/**"],
	},
});
