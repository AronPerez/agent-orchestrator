// @vitest-environment node
import { once } from "node:events";
import { readFileSync } from "node:fs";
import { createServer, request as httpRequest } from "node:http";
import type { AddressInfo } from "node:net";
import { createServer as createViteServer } from "vite";
import { devApiProxy } from "./vite.dev-api";
import { onTestFinished, afterEach, describe, expect, it, vi } from "vitest";
import { ARTIFACT_SNAPSHOT_SCHEME } from "./src/shared/artifact-snapshot";
import { LOCAL_FILE_SCHEME } from "./src/shared/local-file";
import { contentSecurityPolicy, inlineScriptHashes } from "./vite.renderer.config";

describe("packaged renderer CSP", () => {
	it.each(["build", "serve"] as const)("allows media from the app, loopback preview and control-plane origins in %s", (mode) => {
		expect(contentSecurityPolicy(mode).split("; ").filter((directive) => directive.startsWith("media-src")))
			.toEqual([`media-src 'self' blob: http://127.0.0.1:* http://*.localhost:* ${LOCAL_FILE_SCHEME}: https://staging-api.aoagents.dev https://api.aoagents.dev https://*.orchestratorusercontent-staging.com https://*.orchestratorusercontent.com https://github.com https://github-production-user-asset-6210df.s3.amazonaws.com`]);
	});

	// A just-sent attachment's tile draws from the composer's object URL. Without
	// blob: the packaged app blocked it and the tile showed only its alt text.
	it.each(["img-src", "media-src", "connect-src"])("lets just-sent attachments load from object URLs in %s", (name) => {
		const directive = contentSecurityPolicy("build")
			.split("; ")
			.find((candidate) => candidate.startsWith(`${name} `));
		expect(directive?.split(" ")).toContain("blob:");
	});

	it("keeps images to the app, data:, blob:, loopback, https and the cached-preview and local-file schemes", () => {
		expect(contentSecurityPolicy("build").split("; ").filter((directive) => directive.startsWith("img-src")))
			.toEqual([`img-src 'self' data: blob: http://127.0.0.1:* http://*.localhost:* https: ao-artifact-preview: ${LOCAL_FILE_SCHEME}:`]);
	});

	it.each(["img-src", "media-src", "connect-src"])("allows token-gated local outside-workspace media in %s", (name) => {
		for (const mode of ["build", "serve"] as const) {
			const directive = contentSecurityPolicy(mode).split("; ").find((candidate) => candidate.startsWith(`${name} `));
			expect(directive?.split(" ")).toContain(`${LOCAL_FILE_SCHEME}:`);
		}
	});

	it("lets gallery cards load cached artifact previews, in the build and in serve mode", () => {
		// The dev app has no CSP at all, so only this test notices the scheme being dropped.
		for (const mode of ["build", "serve"] as const) {
			const imgSrc = contentSecurityPolicy(mode).split("; ").find((directive) => directive.startsWith("img-src "));
			expect(imgSrc?.split(" ")).toContain(`${ARTIFACT_SNAPSHOT_SCHEME}:`);
		}
	});

	it("frames agent renders from the loopback daemon and cloud artifacts from the control planes", () => {
		const frameSrc = contentSecurityPolicy("build")
			.split("; ")
			.filter((directive) => directive.startsWith("frame-src"));
		expect(frameSrc).toEqual([
			"frame-src 'self' http://127.0.0.1:* http://*.localhost:* https://staging-api.aoagents.dev https://api.aoagents.dev https://*.orchestratorusercontent-staging.com https://*.orchestratorusercontent.com",
		]);
	});

	it("keeps the control-plane websocket origins", () => {
		const connectSrc = contentSecurityPolicy("build")
			.split("; ")
			.find((directive) => directive.startsWith("connect-src"));
		expect(connectSrc).toContain("wss://staging-api.aoagents.dev");
		expect(connectSrc).toContain("wss://api.aoagents.dev");
	});

	it("lets chat image copy and save fetch data: images", () => {
		const connectSrc = contentSecurityPolicy("build")
			.split("; ")
			.find((directive) => directive.startsWith("connect-src"));
		expect(connectSrc?.split(" ")).toContain("data:");
	});

	it("hashes only inline scripts and adds them to script-src without unsafe-inline", () => {
		const html = '<script type="module" src="/assets/main.js"></script><script>window.__boot=1;</script>';
		const hashes = inlineScriptHashes(html);
		expect(hashes).toHaveLength(1);
		expect(hashes[0]).toMatch(/^'sha256-[A-Za-z0-9+/=]+'$/);

		const scriptSrc = contentSecurityPolicy("build", hashes)
			.split("; ")
			.find((directive) => directive.startsWith("script-src "));
		expect(scriptSrc).toBe(`script-src 'self' 'wasm-unsafe-eval' ${hashes[0]}`);
		expect(scriptSrc).not.toContain("'unsafe-inline'");
	});

	it("hashes the inline startup theme script in index.html", () => {
		const html = readFileSync(new URL("./index.html", import.meta.url), "utf8");
		const hashes = inlineScriptHashes(html);
		expect(hashes).toHaveLength(1);
		expect(hashes[0]).toMatch(/^'sha256-[A-Za-z0-9+/=]+'$/);
	});
});

describe("dev:web API proxy", () => {
	it("identifies originless same-origin reads without laundering hostile origins", async () => {
		const daemon = createServer((request, response) => {
			response.setHeader("X-Proxied-Origin", request.headers.origin ?? "missing");
			response.end();
		});
		onTestFinished(() => new Promise<void>((resolve) => daemon.close(() => resolve())));
		daemon.listen(0, "127.0.0.1");
		await once(daemon, "listening");
		const proxy = devApiProxy({ AO_DEV_API_TARGET: "http://127.0.0.1:1" }).proxy["/api"];
		if (!proxy || typeof proxy === "string") throw new Error("API proxy options missing");
		const vite = await createViteServer({
			configFile: false,
			logLevel: "silent",
			appType: "custom",
			optimizeDeps: { noDiscovery: true, include: [] },
			server: {
				host: "127.0.0.1", port: 0, hmr: false,
				// Reach the proxy with a hostile host; it must not gain a trusted Origin.
				allowedHosts: ["evil.example"],
				proxy: { "/api": { ...proxy, target: `http://127.0.0.1:${(daemon.address() as AddressInfo).port}` } },
			},
		});
		onTestFinished(() => vite.close());
		await vite.listen();
		const origin = vite.resolvedUrls?.local[0]?.replace(/\/$/, "");
		if (!origin) throw new Error("Vite did not bind a local URL");
		for (const test of [
			{ name: "same-origin GET", method: "GET", site: "same-origin", want: origin },
			{ name: "same-origin HEAD", method: "HEAD", site: "same-origin", want: origin },
			{ name: "originless POST", method: "POST", site: "same-origin", want: "missing" },
			{ name: "cross-site image", site: "cross-site", want: "missing" },
			{ name: "same-site request", site: "same-site", want: "missing" },
			{ name: "navigation", site: "none", want: "missing" },
			{ name: "native client", want: "missing" },
			{ name: "explicit hostile origin", site: "same-origin", origin: "http://evil.example", want: "http://evil.example" },
			{ name: "opaque origin", site: "same-origin", origin: "null", want: "null" },
			{ name: "explicit empty origin", site: "same-origin", origin: "", want: "" },
			{ name: "rebinding host", site: "same-origin", host: "evil.example", want: "http://evil.example" },
		]) {
			const headers: Record<string, string> = {};
			if (test.site) headers["Sec-Fetch-Site"] = test.site;
			if (test.origin !== undefined) headers.Origin = test.origin;
			if (test.host) headers.Host = test.host;
			const forwardedOrigin = await new Promise<string | string[] | undefined>((resolve, reject) => {
				const request = httpRequest(`${origin}/api/v1/sessions`, { method: test.method ?? "GET", headers }, (response) => {
					response.resume();
					response.on("end", () => resolve(response.headers["x-proxied-origin"]));
				});
				request.on("error", reject);
				request.end();
			});
			expect(forwardedOrigin, test.name).toBe(test.want);
		}
	});
});

// dev:web and the e2e suite once proxied to the installed app's daemon on
// 127.0.0.1:3001 by default and read the user's real data (#9600).
describe("dev server daemon proxy", () => {
	afterEach(() => {
		vi.unstubAllEnvs();
		vi.resetModules();
	});

	type ServerConfig = { server?: { proxy?: Record<string, { target?: string; ws?: boolean }> }; plugins?: unknown[] };
	// The static import above already evaluated the config; re-read it with this test's env.
	const loadConfig = async () => {
		vi.resetModules();
		return (await import("./vite.renderer.config")).default as ServerConfig;
	};
	const pluginNames = (config: ServerConfig) =>
		(config.plugins ?? []).flat(Infinity).map((plugin) => (plugin as { name?: string } | null)?.name);

	it("proxies nowhere without AO_DEV_API_TARGET", async () => {
		vi.stubEnv("AO_DEV_API_TARGET", undefined as unknown as string);
		const config = await loadConfig();
		expect(config.server?.proxy).toEqual({});
		expect(JSON.stringify(config.server)).not.toContain("3001");
		expect(pluginNames(config)).toContain("ao-dev-api-without-target");
	});

	it("proxies /api and /mux to AO_DEV_API_TARGET", async () => {
		vi.stubEnv("AO_DEV_API_TARGET", "http://127.0.0.1:3999");
		const config = await loadConfig();
		expect(config.server?.proxy?.["/api"]?.target).toBe("http://127.0.0.1:3999");
		expect(config.server?.proxy?.["/mux"]).toMatchObject({ target: "http://127.0.0.1:3999", ws: true });
		expect(pluginNames(config)).not.toContain("ao-dev-api-without-target");
	});
});
