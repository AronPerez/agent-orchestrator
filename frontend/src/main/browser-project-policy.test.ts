// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import { remoteBrowserSessionId } from "./browser-host/utils";
import { createProjectBrowserTemporaryLookup } from "./browser-project-policy";

function jsonResponse(body: unknown, status = 200): Response {
	return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

describe("createProjectBrowserTemporaryLookup", () => {
	it("reads the session's project config from the local daemon", async () => {
		const fetchMock = vi.fn(async (url: string) =>
			url.endsWith("/api/v1/sessions/ao-7")
				? jsonResponse({ session: { id: "ao-7", projectId: "my proj" } })
				: jsonResponse({ status: "ok", project: { id: "my proj", config: { browserTemporary: true } } }),
		);
		const lookup = createProjectBrowserTemporaryLookup({ daemonPort: () => 4321, fetch: fetchMock as unknown as typeof fetch });

		expect(await lookup("ao-7")).toBe(true);
		expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
			"http://127.0.0.1:4321/api/v1/sessions/ao-7",
			"http://127.0.0.1:4321/api/v1/projects/my%20proj",
		]);
	});

	it("is false when the project does not opt in or the daemon does not know the session", async () => {
		const optedOut = createProjectBrowserTemporaryLookup({
			daemonPort: () => 4321,
			fetch: (async (url: string) =>
				url.includes("/sessions/")
					? jsonResponse({ session: { projectId: "p" } })
					: jsonResponse({ status: "ok", project: { config: {} } })) as unknown as typeof fetch,
		});
		expect(await optedOut("s")).toBe(false);

		const missing = createProjectBrowserTemporaryLookup({
			daemonPort: () => 4321,
			fetch: (async () => jsonResponse({ error: { code: "NOT_FOUND" } }, 404)) as unknown as typeof fetch,
		});
		expect(await missing("s")).toBe(false);
	});

	it("honours the session's own choice without reading its project, on the session's own computer", async () => {
		const fetchMock = vi.fn(async (url: string, _init?: RequestInit) =>
			url.endsWith("/sessions/ao-7") ? jsonResponse({ session: { projectId: "p", browserTemporary: true } }) : jsonResponse({}, 404));
		const lookup = createProjectBrowserTemporaryLookup({
			daemonPort: () => 4321,
			hostApi: (hostId) => (hostId === "h:1" ? { url: "http://127.0.0.1:5000/token" } : { url: "studio.test:3011", headers: { authorization: "Bearer lent" } }),
			fetch: fetchMock as unknown as typeof fetch,
		});

		expect(await lookup("ao-7")).toBe(true);
		expect(await lookup(remoteBrowserSessionId("h:1", "ao-7"))).toBe(true);
		expect(await lookup(remoteBrowserSessionId("h:1", "ao-8"))).toBe(false);
		expect(await lookup(remoteBrowserSessionId("lent", "ao-7"))).toBe(true);
		expect(fetchMock.mock.calls.map(([url]) => url)).toEqual([
			"http://127.0.0.1:4321/api/v1/sessions/ao-7",
			"http://127.0.0.1:5000/token/api/v1/sessions/ao-7",
			"http://127.0.0.1:5000/token/api/v1/sessions/ao-8",
			"http://studio.test:3011/api/v1/sessions/ao-7",
		]);
		expect(fetchMock.mock.calls.map(([, init]) => init?.headers)).toEqual([undefined, undefined, undefined, { authorization: "Bearer lent" }]);
	});

	it("waits briefly for a daemon that is still starting instead of failing open", async () => {
		const ports = [undefined, undefined, 4321];
		const lookup = createProjectBrowserTemporaryLookup({
			daemonPort: () => (ports.length > 1 ? ports.shift() : ports[0]),
			readyPollMs: 1,
			readyTimeoutMs: 1_000,
			fetch: (async (url: string) =>
				url.includes("/sessions/")
					? jsonResponse({ session: { projectId: "p" } })
					: jsonResponse({ status: "ok", project: { config: { browserTemporary: true } } })) as unknown as typeof fetch,
		});
		expect(await lookup("s")).toBe(true);
	});

	it("rejects instead of answering when the daemon never becomes ready", async () => {
		const fetchMock = vi.fn();
		const lookup = createProjectBrowserTemporaryLookup({
			daemonPort: () => undefined,
			readyPollMs: 1,
			readyTimeoutMs: 20,
			log: vi.fn(),
			fetch: fetchMock as unknown as typeof fetch,
		});
		await expect(lookup("s")).rejects.toThrow();
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it("rejects for a remote session whose host is not connected", async () => {
		const fetchMock = vi.fn();
		const lookup = createProjectBrowserTemporaryLookup({
			daemonPort: () => 4321,
			hostApi: () => undefined,
			readyPollMs: 1,
			readyTimeoutMs: 10,
			log: vi.fn(),
			fetch: fetchMock as unknown as typeof fetch,
		});
		await expect(lookup(remoteBrowserSessionId("h1", "ao-7"))).rejects.toThrow();
		expect(fetchMock).not.toHaveBeenCalled();
	});

	it("rejects when the session is read but its project cannot be", async () => {
		const lookup = createProjectBrowserTemporaryLookup({
			daemonPort: () => 4321,
			retryDelayMs: 1,
			log: vi.fn(),
			fetch: (async (url: string) =>
				url.includes("/sessions/") ? jsonResponse({ session: { projectId: "p" } }) : jsonResponse({}, 503)) as unknown as typeof fetch,
		});
		await expect(lookup("s")).rejects.toThrow();
	});

	it("retries a failed lookup once, so a busy daemon does not skip the setting", async () => {
		let sessionCalls = 0;
		const lookup = createProjectBrowserTemporaryLookup({
			daemonPort: () => 4321,
			retryDelayMs: 1,
			log: vi.fn(),
			fetch: (async (url: string) => {
				if (url.includes("/sessions/")) {
					sessionCalls += 1;
					return sessionCalls === 1 ? jsonResponse({}, 503) : jsonResponse({ session: { projectId: "p" } });
				}
				return jsonResponse({ status: "ok", project: { config: { browserTemporary: true } } });
			}) as unknown as typeof fetch,
		});
		expect(await lookup("s")).toBe(true);
		expect(sessionCalls).toBe(2);
	});

	it("warns and rejects when the lookup still fails", async () => {
		const log = vi.fn();
		const fetchMock = vi.fn(async () => { throw new Error("timed out"); });
		const lookup = createProjectBrowserTemporaryLookup({ daemonPort: () => 4321, retryDelayMs: 1, log, fetch: fetchMock as unknown as typeof fetch });
		await expect(lookup("s")).rejects.toThrow("timed out");
		expect(fetchMock).toHaveBeenCalledTimes(2);
		expect(log).toHaveBeenCalledWith(expect.stringContaining("project browser setting"));
	});

	it("does not retry or warn for a session the daemon does not know", async () => {
		const log = vi.fn();
		const fetchMock = vi.fn(async () => jsonResponse({ error: { code: "NOT_FOUND" } }, 404));
		const lookup = createProjectBrowserTemporaryLookup({ daemonPort: () => 4321, retryDelayMs: 1, log, fetch: fetchMock as unknown as typeof fetch });
		expect(await lookup("s")).toBe(false);
		expect(fetchMock).toHaveBeenCalledTimes(1);
		expect(log).not.toHaveBeenCalled();
	});

	it("waits at most 2 s for the daemon by default", async () => {
		vi.useFakeTimers();
		try {
			const log = vi.fn();
			const lookup = createProjectBrowserTemporaryLookup({ daemonPort: () => undefined, log, fetch: vi.fn() as unknown as typeof fetch });
			let settled = false;
			const result = expect(lookup("s")).rejects.toThrow().then(() => { settled = true; });
			await vi.advanceTimersByTimeAsync(1_900);
			expect(settled).toBe(false);
			await vi.advanceTimersByTimeAsync(200);
			expect(settled).toBe(true);
			await result;
		} finally {
			vi.useRealTimers();
		}
	});
});
