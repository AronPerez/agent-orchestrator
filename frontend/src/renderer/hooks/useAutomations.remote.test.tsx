import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";

const { localGet, localPost, localPatch, localDelete, remoteConnect } = vi.hoisted(() => ({
	localGet: vi.fn(),
	localPost: vi.fn(),
	localPatch: vi.fn(),
	localDelete: vi.fn(),
	remoteConnect: vi.fn(),
}));
vi.mock("../lib/api-client", () => ({
	apiClient: { GET: localGet, POST: localPost, PATCH: localPatch, DELETE: localDelete },
	apiErrorMessage: (error: { message?: string }) => error?.message ?? "request failed",
	hasTrustedApiBaseUrl: () => true,
	reportingFetch: (input: Request) => fetch(input),
}));
vi.mock("../lib/bridge", () => ({ aoBridge: { remotes: { connect: remoteConnect, previewUrl: vi.fn(), disconnect: vi.fn() } } }));
vi.mock("../lib/telemetry", () => ({ captureRendererEvent: vi.fn() }));
vi.mock("./useCloudCp", () => ({ useCloudCp: () => ({ ready: false, baseUrl: "", client: {} }) }));
vi.mock("./useCloudOrg", () => ({ useCloudOrg: () => ({ org: undefined, ready: false }) }));

import { connectHost, connectedHosts, disconnectHost } from "../lib/host-clients";
import { AutomationChangedError } from "../lib/automation-host-error";
import { AUTOMATION_UPDATE_MUTATION_KEY, forgetRemoteHost } from "../lib/remote-chat-cache";
import { useUiStore } from "../stores/ui-store";
import {
	automationsQueryKey,
	remoteAutomationsQueryKey,
	useAllAutomations,
	useAutomationRunSupported,
	useAutomationRuns,
	useAutomations,
	useCreateAutomation,
	useDeleteAutomation,
	useRunAutomation,
	useUpdateAutomation,
	type Automation,
} from "./useAutomations";

const NOW = "2026-12-05T12:00:00Z";
function automation(overrides: Partial<Automation> = {}): Automation {
	return {
		id: "automation-1", projectId: "agent-orchestrator", displayName: "Daily PR review", prompt: "Review", kind: "worker", rrule: "FREQ=DAILY", timezone: "America/Chicago",
		enabled: true, nextRunAt: NOW, createdAt: NOW, updatedAt: NOW, ...overrides,
	} as Automation;
}

type Call = { host: string; method: string; path: string; body?: unknown };
type Reply = { status?: number; body: unknown };
// One remote daemon per host: a route table and a record of what it was asked.
const calls: Call[] = [];
const daemons = new Map<string, (method: string, path: string, body: unknown) => Reply | Promise<Reply>>();

function errorReply(status: number, code: string, message = code): Reply {
	return { status, body: { error: message, code, message } };
}

beforeEach(() => {
	for (const mock of [localGet, localPost, localPatch, localDelete, remoteConnect]) mock.mockReset();
	calls.length = 0;
	daemons.clear();
	useUiStore.setState({ developerMode: true, remoteHosts: true });
	remoteConnect.mockImplementation(async (url: string) => {
		const id = new URL(url).hostname;
		return { hostId: id, label: id.toUpperCase(), url, base: `http://127.0.0.1:4000/${id}` };
	});
	vi.stubGlobal("fetch", vi.fn(async (input: Request) => {
		const url = new URL(input.url);
		const host = url.pathname.split("/")[1]!;
		const path = url.pathname.replace(`/${host}`, "") + url.search;
		const text = await input.clone().text();
		const body = text ? JSON.parse(text) : undefined;
		calls.push({ host, method: input.method, path, body });
		const reply = await (daemons.get(host)?.(input.method, path.split("?")[0]!, body) ?? errorReply(502, "UPSTREAM_UNAVAILABLE"));
		return new Response(reply.status === 204 ? null : JSON.stringify(reply.body), { status: reply.status ?? 200, headers: { "content-type": "application/json" } });
	}));
});

afterEach(async () => {
	useUiStore.setState({ developerMode: false, remoteHosts: false });
	for (const hostId of connectedHosts()) await disconnectHost(hostId);
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

function newClient() {
	return new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
}
function wrapperFor(client: QueryClient) {
	return ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}
const remoteCalls = (host: string) => calls.filter((call) => call.host === host);

describe("one host's automations", () => {
	it("reads only that host and never asks this computer's daemon", async () => {
		daemons.set("box-a", () => ({ body: { automations: [automation({ projectId: "" })] } }));
		await connectHost("http://box-a:3001");
		const { result } = renderHook(() => useAutomations("box-a"), { wrapper: wrapperFor(newClient()) });
		await waitFor(() => expect(result.current.data?.map((item) => item.projectId)).toEqual(["__standalone__"]));
		expect(localGet).not.toHaveBeenCalled();
		expect(remoteCalls("box-a").map((call) => call.path)).toEqual(["/api/v1/automations?limit=100"]);
	});

	it("keeps this computer's cache and a host's apart when ids and projects collide", async () => {
		localGet.mockResolvedValue({ data: { automations: [automation({ displayName: "Local" })] } });
		daemons.set("box-a", () => ({ body: { automations: [automation({ displayName: "On box A" })] } }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		const { result } = renderHook(() => ({ local: useAutomations(), remote: useAutomations("box-a") }), { wrapper: wrapperFor(client) });
		await waitFor(() => expect(result.current.remote.data).toHaveLength(1));
		await waitFor(() => expect(result.current.local.data).toHaveLength(1));
		expect(result.current.local.data?.[0]?.displayName).toBe("Local");
		expect(result.current.remote.data?.[0]?.displayName).toBe("On box A");
		expect(client.getQueryData(automationsQueryKey)).not.toBe(client.getQueryData(remoteAutomationsQueryKey("box-a")));
	});

	it("treats the local host id as this computer", async () => {
		localGet.mockResolvedValue({ data: { automations: [automation()] } });
		const { result } = renderHook(() => useAutomations("local"), { wrapper: wrapperFor(newClient()) });
		await waitFor(() => expect(result.current.data).toHaveLength(1));
		expect(calls).toEqual([]);
	});

	it("does not read a host that is not connected", async () => {
		const { result } = renderHook(() => useAutomations("box-gone"), { wrapper: wrapperFor(newClient()) });
		await new Promise((resolve) => setTimeout(resolve, 30));
		expect(result.current.fetchStatus).toBe("idle");
		expect(calls).toEqual([]);
	});
});

describe("writes name their host", () => {
	it("creates, updates, deletes and runs on the host, with no request to this computer", async () => {
		const created = automation({ id: "automation-new", displayName: "New" });
		daemons.set("box-a", (method, path) => {
			if (method === "POST" && path === "/api/v1/automations") return { status: 201, body: { automation: created } };
			if (method === "PATCH") return { body: { automation: { ...created, enabled: false, updatedAt: "2026-12-05T13:00:00Z" } } };
			if (method === "DELETE") return { status: 204, body: null };
			if (method === "POST") return { status: 202, body: { run: { id: "run-1" } } };
			return { body: { automations: [] } };
		});
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(remoteAutomationsQueryKey("box-a"), []);
		const wrapper = wrapperFor(client);
		const hooks = renderHook(() => ({
			create: useCreateAutomation("box-a"), update: useUpdateAutomation("box-a"), remove: useDeleteAutomation("box-a"), run: useRunAutomation("box-a"),
		}), { wrapper });

		await act(async () => { await hooks.result.current.create.mutateAsync({ projectId: "__standalone__", displayName: "New", prompt: "p", kind: "worker", timezone: "UTC", harness: "codex" }); });
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))?.map((item) => item.id)).toEqual(["automation-new"]);
		await act(async () => { await hooks.result.current.update.mutateAsync({ id: "automation-new", body: { enabled: false } }); });
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))?.[0]?.enabled).toBe(false);
		await act(async () => { await hooks.result.current.run.mutateAsync("automation-new"); });
		await act(async () => { await hooks.result.current.remove.mutateAsync("automation-new"); });
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))).toEqual([]);

		expect(remoteCalls("box-a").filter((call) => call.method !== "GET").map((call) => `${call.method} ${call.path}`)).toEqual([
			"POST /api/v1/automations",
			"PATCH /api/v1/automations/automation-new",
			"POST /api/v1/automations/automation-new/run",
			"DELETE /api/v1/automations/automation-new",
		]);
		expect(remoteCalls("box-a")[0]?.body).toMatchObject({ projectId: "", harness: "codex" });
		for (const mock of [localGet, localPost, localPatch, localDelete]) expect(mock).not.toHaveBeenCalled();
	});

	it("deleting a host's automation leaves this computer's same-id automation alone", async () => {
		daemons.set("box-a", () => ({ status: 204, body: null }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(automationsQueryKey, [automation({ displayName: "Local" })]);
		client.setQueryData(remoteAutomationsQueryKey("box-a"), [automation({ displayName: "On box A" })]);
		const { result } = renderHook(() => useDeleteAutomation("box-a"), { wrapper: wrapperFor(client) });
		await act(async () => { await result.current.mutateAsync("automation-1"); });
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))).toEqual([]);
		expect(client.getQueryData<Automation[]>(automationsQueryKey)?.map((item) => item.displayName)).toEqual(["Local"]);
		expect(localDelete).not.toHaveBeenCalled();
	});

	it("rolls a failed update back on that host's list only", async () => {
		daemons.set("box-a", () => errorReply(500, "AUTOMATION_UPDATE_FAILED", "Failed to update automation"));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(automationsQueryKey, [automation({ displayName: "Local" })]);
		client.setQueryData(remoteAutomationsQueryKey("box-a"), [automation({ displayName: "Before" })]);
		const { result } = renderHook(() => useUpdateAutomation("box-a"), { wrapper: wrapperFor(client) });
		await act(async () => { await result.current.mutateAsync({ id: "automation-1", body: { displayName: "After" } }).catch(() => undefined); });
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))?.[0]?.displayName).toBe("Before");
		expect(client.getQueryData<Automation[]>(automationsQueryKey)?.[0]?.displayName).toBe("Local");
		await waitFor(() => expect(result.current.error?.message).toBe("Failed to update automation"));
	});

	it("keeps the list when an update is refused before a response is cached", async () => {
		daemons.set("box-a", () => errorReply(404, "AUTOMATION_NOT_FOUND", "Unknown automation"));
		await connectHost("http://box-a:3001");
		const client = newClient();
		const { result } = renderHook(() => useUpdateAutomation("box-a"), { wrapper: wrapperFor(client) });
		await act(async () => { await result.current.mutateAsync({ id: "automation-1", body: { enabled: true } }).catch(() => undefined); });
		expect(client.getQueryData(remoteAutomationsQueryKey("box-a"))).toBeUndefined();
	});
});

describe("a write stays with the host it was made for", () => {
	it("rolls a slow failed update back on its own host when the selection has moved to another", async () => {
		let release!: () => void;
		const gate = new Promise<void>((resolve) => { release = resolve; });
		daemons.set("box-a", async (method) => {
			if (method !== "PATCH") return { body: { automations: [] } };
			await gate;
			return errorReply(500, "AUTOMATION_UPDATE_FAILED", "Failed to update automation");
		});
		daemons.set("box-b", () => ({ body: { automations: [] } }));
		await connectHost("http://box-a:3001");
		await connectHost("http://box-b:3001");
		const client = newClient();
		client.setQueryData(remoteAutomationsQueryKey("box-a"), [automation({ displayName: "A before" })]);
		client.setQueryData(remoteAutomationsQueryKey("box-b"), [automation({ displayName: "B's own" })]);
		const { result, rerender } = renderHook(({ host }) => useUpdateAutomation(host), { initialProps: { host: "box-a" }, wrapper: wrapperFor(client) });
		let settled: Promise<unknown> = Promise.resolve();
		act(() => { settled = result.current.mutateAsync({ id: "automation-1", body: { displayName: "A after" } }).catch(() => undefined); });
		await waitFor(() => expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))?.[0]?.displayName).toBe("A after"));
		// The person selects a row on host B while A's write is still in flight.
		rerender({ host: "box-b" });
		release();
		await act(async () => { await settled; });
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))?.[0]?.displayName).toBe("A before");
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-b"))?.[0]?.displayName).toBe("B's own");
		expect(remoteCalls("box-b")).toEqual([]);
	});

	it("takes a delete's result onto its own host's list, not the one selected when it settles", async () => {
		let release!: () => void;
		const gate = new Promise<void>((resolve) => { release = resolve; });
		daemons.set("box-a", async () => { await gate; return { status: 204, body: null }; });
		await connectHost("http://box-a:3001");
		await connectHost("http://box-b:3001");
		const client = newClient();
		client.setQueryData(remoteAutomationsQueryKey("box-a"), [automation({ displayName: "On A" })]);
		client.setQueryData(remoteAutomationsQueryKey("box-b"), [automation({ displayName: "On B, same id" })]);
		const { result, rerender } = renderHook(({ host }) => useDeleteAutomation(host), { initialProps: { host: "box-a" }, wrapper: wrapperFor(client) });
		let settled: Promise<unknown> = Promise.resolve();
		act(() => { settled = result.current.mutateAsync("automation-1"); });
		rerender({ host: "box-b" });
		release();
		await act(async () => { await settled; });
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))).toEqual([]);
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-b"))?.map((item) => item.displayName)).toEqual(["On B, same id"]);
	});
});

describe("changed since the form was opened", () => {
	it("sends nothing and shows the host's copy when its updatedAt moved", async () => {
		const current = automation({ displayName: "Edited elsewhere", updatedAt: "2026-12-05T12:30:00Z" });
		daemons.set("box-a", () => ({ body: { automation: current } }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(remoteAutomationsQueryKey("box-a"), [automation()]);
		const { result } = renderHook(() => useUpdateAutomation("box-a"), { wrapper: wrapperFor(client) });
		let error: unknown;
		await act(async () => {
			error = await result.current.mutateAsync({ id: "automation-1", body: { displayName: "Mine" }, expectedUpdatedAt: NOW }).catch((caught: unknown) => caught);
		});
		expect(error).toBeInstanceOf(AutomationChangedError);
		expect((error as AutomationChangedError<Automation>).current.displayName).toBe("Edited elsewhere");
		expect(remoteCalls("box-a").map((call) => call.method)).toEqual(["GET"]);
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))?.[0]?.displayName).toBe("Edited elsewhere");
	});

	it("saves when updatedAt still matches, and saves anyway when no guard is passed", async () => {
		daemons.set("box-a", (method) => ({ body: { automation: method === "GET" ? automation() : automation({ displayName: "Mine", updatedAt: "2026-12-05T13:00:00Z" }) } }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(remoteAutomationsQueryKey("box-a"), [automation()]);
		const { result } = renderHook(() => useUpdateAutomation("box-a"), { wrapper: wrapperFor(client) });
		await act(async () => { await result.current.mutateAsync({ id: "automation-1", body: { displayName: "Mine" }, expectedUpdatedAt: NOW }); });
		expect(remoteCalls("box-a").map((call) => call.method)).toEqual(["GET", "PATCH"]);
		await act(async () => { await result.current.mutateAsync({ id: "automation-1", body: { displayName: "Mine" } }); });
		expect(remoteCalls("box-a").map((call) => call.method)).toEqual(["GET", "PATCH", "PATCH"]);
	});
});

describe("every host at once", () => {
	it("lists this computer and each connected host, and one failing host never empties another", async () => {
		localGet.mockResolvedValue({ data: { automations: [automation({ displayName: "Local" })] } });
		daemons.set("box-a", () => ({ body: { automations: [automation({ displayName: "On A" })] } }));
		daemons.set("box-b", () => errorReply(404, "ROUTE_NOT_FOUND", "GET /api/v1/automations has no handler"));
		await connectHost("http://box-a:3001");
		await connectHost("http://box-b:3001");
		const { result } = renderHook(() => useAllAutomations(), { wrapper: wrapperFor(newClient()) });
		await waitFor(() => expect(result.current.hosts.find((host) => host.hostId === "box-b")?.status).toBe("error"), { timeout: 3000 });
		const byHost = Object.fromEntries(result.current.hosts.map((host) => [host.hostId, host]));
		expect(Object.keys(byHost).sort()).toEqual(["box-a", "box-b", "local"]);
		expect(byHost.local?.automations.map((item) => item.displayName)).toEqual(["Local"]);
		expect(byHost["box-a"]).toMatchObject({ status: "ready", stale: false });
		expect(byHost["box-a"]?.automations.map((item) => item.displayName)).toEqual(["On A"]);
		expect(byHost["box-b"]).toMatchObject({ status: "error", errorKind: "unsupported", stale: true, automations: [] });
		expect(result.current.isLoading).toBe(false);
	});

	it("keeps a host's last list, marked stale, when a later read fails", async () => {
		localGet.mockResolvedValue({ data: { automations: [] } });
		let up = true;
		daemons.set("box-a", () => up ? { body: { automations: [automation({ displayName: "On A" })] } } : errorReply(503, "UPSTREAM_UNAVAILABLE"));
		await connectHost("http://box-a:3001");
		const client = newClient();
		const { result } = renderHook(() => useAllAutomations(), { wrapper: wrapperFor(client) });
		await waitFor(() => expect(result.current.hosts.find((host) => host.hostId === "box-a")?.status).toBe("ready"));
		up = false;
		await act(async () => { await client.refetchQueries({ queryKey: remoteAutomationsQueryKey("box-a") }); });
		await waitFor(() => expect(result.current.hosts.find((candidate) => candidate.hostId === "box-a")?.status).toBe("error"));
		const host = result.current.hosts.find((candidate) => candidate.hostId === "box-a")!;
		expect(host).toMatchObject({ status: "error", errorKind: "offline", stale: true });
		expect(host.automations.map((item) => item.displayName)).toEqual(["On A"]);
		expect(host.updatedAt).toBeGreaterThan(0);
	});

	it("shows a saved host that is not connected from memory without asking it", async () => {
		localGet.mockResolvedValue({ data: { automations: [] } });
		const client = newClient();
		client.setQueryData(remoteAutomationsQueryKey("box-off"), [automation({ displayName: "Remembered" })]);
		const { result } = renderHook(() => useAllAutomations({ cachedHostIds: ["box-off"] }), { wrapper: wrapperFor(client) });
		await waitFor(() => expect(result.current.hosts.find((host) => host.hostId === "local")?.status).toBe("ready"));
		const host = result.current.hosts.find((candidate) => candidate.hostId === "box-off")!;
		expect(host).toMatchObject({ status: "ready", stale: true });
		expect(host.automations.map((item) => item.displayName)).toEqual(["Remembered"]);
		expect(calls).toEqual([]);
		expect(result.current.isLoading).toBe(false);
	});
});

describe("host health and capabilities", () => {
	it("asks the app to check a host again when a gateway answers for it", async () => {
		const checks: string[] = [];
		const listener = (event: Event) => checks.push((event as CustomEvent<string>).detail);
		window.addEventListener("ao:remote-host-check", listener);
		daemons.set("box-a", () => errorReply(503, "UPSTREAM_UNAVAILABLE"));
		await connectHost("http://box-a:3001");
		const { result } = renderHook(() => useAutomations("box-a"), { wrapper: wrapperFor(newClient()) });
		await waitFor(() => expect(result.current.isError).toBe(true), { timeout: 3000 });
		window.removeEventListener("ao:remote-host-check", listener);
		expect(checks).toContain("box-a");
	});

	it("stops offering Run now on a host that has no such route, and only on that host", async () => {
		daemons.set("box-a", () => errorReply(404, "ROUTE_NOT_FOUND", "POST /api/v1/automations/automation-1/run has no handler"));
		daemons.set("box-b", () => ({ status: 202, body: { run: { id: "run-1" } } }));
		await connectHost("http://box-a:3001");
		await connectHost("http://box-b:3001");
		const client = newClient();
		const { result } = renderHook(() => ({
			run: useRunAutomation("box-a"),
			a: useAutomationRunSupported("box-a"),
			b: useAutomationRunSupported("box-b"),
			local: useAutomationRunSupported(),
		}), { wrapper: wrapperFor(client) });
		expect(result.current).toMatchObject({ a: true, b: true, local: true });
		await act(async () => { await result.current.run.mutateAsync("automation-1").catch(() => undefined); });
		await waitFor(() => expect(result.current.a).toBe(false));
		expect(result.current).toMatchObject({ b: true, local: true });
	});

	it("offers Run now again once the host's ten minutes are up, with nothing else re-rendering", () => {
		vi.useFakeTimers();
		try {
			const client = newClient();
			const { result } = renderHook(() => useAutomationRunSupported("box-a"), { wrapper: wrapperFor(client) });
			act(() => { client.setQueryData(["automation-capability", "box-a", "run"], false); vi.advanceTimersByTime(0); });
			expect(result.current).toBe(false);
			act(() => { vi.advanceTimersByTime(9 * 60_000); });
			expect(result.current).toBe(false);
			act(() => { vi.advanceTimersByTime(60_000 + 10); });
			expect(result.current).toBe(true);
		} finally {
			vi.useRealTimers();
		}
	});

	it("keeps a host's list and the Run now decision for the session, past the default cache lifetime", async () => {
		daemons.set("box-a", () => ({ body: { automations: [automation()] } }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		const { result, unmount } = renderHook(() => ({ list: useAutomations("box-a"), supported: useAutomationRunSupported("box-a") }), { wrapper: wrapperFor(client) });
		await waitFor(() => expect(result.current.list.data).toHaveLength(1));
		unmount();
		expect(client.getQueryCache().find({ queryKey: remoteAutomationsQueryKey("box-a") })?.gcTime).toBe(Number.POSITIVE_INFINITY);
		expect(client.getQueryCache().find({ queryKey: ["automation-capability", "box-a", "run"] })?.gcTime).toBe(Number.POSITIVE_INFINITY);
	});

	it("does not mistake an unknown automation for a missing route", async () => {
		daemons.set("box-a", () => errorReply(404, "AUTOMATION_NOT_FOUND", "Unknown automation"));
		await connectHost("http://box-a:3001");
		const { result } = renderHook(() => ({ run: useRunAutomation("box-a"), supported: useAutomationRunSupported("box-a") }), { wrapper: wrapperFor(newClient()) });
		await act(async () => { await result.current.run.mutateAsync("automation-gone").catch(() => undefined); });
		expect(result.current.supported).toBe(true);
	});

	it("reads a host's run history from that host", async () => {
		daemons.set("box-a", () => ({ body: { runs: [{ id: "run-1", automationId: "automation-1", status: "completed" }] } }));
		await connectHost("http://box-a:3001");
		const { result } = renderHook(() => useAutomationRuns("automation-1", "box-a"), { wrapper: wrapperFor(newClient()) });
		await waitFor(() => expect(result.current.data?.map((run) => run.id)).toEqual(["run-1"]));
		expect(remoteCalls("box-a")[0]?.path).toBe("/api/v1/automations/automation-1/runs?limit=100");
		expect(localGet).not.toHaveBeenCalled();
	});
});

describe("a failed update restores only what the host confirmed", () => {
	// Each PATCH waits until the test answers it, in whatever order it likes.
	async function twoUpdates(first: { id: string; body: object }, second: { id: string; body: object }) {
		const replies: ((reply: Reply) => void)[] = [];
		daemons.set("box-a", () => new Promise<Reply>((resolve) => { replies.push(resolve); }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(remoteAutomationsQueryKey("box-a"), [automation(), automation({ id: "automation-2" })]);
		const { result } = renderHook(() => useUpdateAutomation("box-a"), { wrapper: wrapperFor(client) });
		const settled: Promise<unknown>[] = [];
		for (const [index, update] of [first, second].entries()) {
			act(() => { settled.push(result.current.mutateAsync(update).catch(() => undefined)); });
			await waitFor(() => expect(replies).toHaveLength(index + 1));
		}
		const answer = async (index: number, reply: Reply) => {
			await act(async () => { replies[index]!(reply); await settled[index]; });
		};
		const list = () => client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))?.map(({ enabled, displayName }) => [displayName, enabled]);
		return { client, answer, list };
	}
	const unreachable = errorReply(502, "UPSTREAM_UNAVAILABLE");
	const untouched = [["Daily PR review", true], ["Daily PR review", true]];

	it("when updates to two automations fail one after the other", async () => {
		const { answer, list } = await twoUpdates({ id: "automation-1", body: { enabled: false } }, { id: "automation-2", body: { enabled: false } });
		await answer(0, unreachable);
		await answer(1, unreachable);
		expect(list()).toEqual(untouched);
	});

	it("when two updates to one automation both fail", async () => {
		const { answer, list } = await twoUpdates({ id: "automation-1", body: { enabled: false } }, { id: "automation-1", body: { displayName: "After" } });
		await answer(0, unreachable);
		await answer(1, unreachable);
		expect(list()).toEqual(untouched);
	});

	it("when the update before it was saved", async () => {
		const { answer, list } = await twoUpdates({ id: "automation-1", body: { enabled: false } }, { id: "automation-1", body: { displayName: "After" } });
		await answer(0, { body: { automation: automation({ enabled: false }) } });
		await answer(1, unreachable);
		expect(list()).toEqual([["Daily PR review", false], ["Daily PR review", true]]);
	});

	it("to the newer copy an edit found while an update waited", async () => {
		const newer = automation({ displayName: "Edited elsewhere", updatedAt: "2026-12-05T12:30:00Z" });
		const replies: ((reply: Reply) => void)[] = [];
		daemons.set("box-a", (method) => method === "GET" ? { body: { automation: newer } } : new Promise<Reply>((resolve) => { replies.push(resolve); }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(remoteAutomationsQueryKey("box-a"), [automation()]);
		const { result } = renderHook(() => useUpdateAutomation("box-a"), { wrapper: wrapperFor(client) });
		const settled: Promise<unknown>[] = [];
		const send = async (variables: Parameters<typeof result.current.mutateAsync>[0]) => {
			const sent = replies.length;
			act(() => { settled.push(result.current.mutateAsync(variables).catch(() => undefined)); });
			await waitFor(() => expect(replies).toHaveLength(sent + 1));
		};
		await send({ id: "automation-1", body: { enabled: false } });
		await act(async () => {
			await result.current.mutateAsync({ id: "automation-1", body: { displayName: "Mine" }, expectedUpdatedAt: NOW }).catch(() => undefined);
		});
		await send({ id: "automation-1", body: { displayName: "Mine" } });
		for (const [index, reply] of replies.entries()) {
			await act(async () => { reply(unreachable); await settled[index]; });
		}
		expect(client.getQueryData<Automation[]>(remoteAutomationsQueryKey("box-a"))).toEqual([newer]);
	});

	it("and brings nothing back for a host forgotten while the update waited", async () => {
		const { client, answer, list } = await twoUpdates({ id: "automation-1", body: { enabled: false } }, { id: "automation-2", body: { enabled: false } });
		await forgetRemoteHost(client, "box-a");
		await answer(0, unreachable);
		await answer(1, unreachable);
		expect(list()).toBeUndefined();
	});
});

describe("an update in flight", () => {
	it("is visible to the disk cache with the host it went to", async () => {
		let answer!: (reply: Reply) => void;
		daemons.set("box-a", () => new Promise<Reply>((resolve) => { answer = resolve; }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		const { result } = renderHook(() => useUpdateAutomation("box-a"), { wrapper: wrapperFor(client) });
		act(() => result.current.mutate({ id: "automation-1", body: { enabled: false } }));
		await waitFor(() => expect(answer).toBeDefined());
		expect(client.getMutationCache().findAll({ mutationKey: AUTOMATION_UPDATE_MUTATION_KEY, status: "pending" }).map((mutation) => (mutation.state.variables as { host?: string }).host)).toEqual(["box-a"]);
		await act(async () => answer({ body: { automation: automation({ enabled: false }) } }));
		await waitFor(() => expect(client.isMutating()).toBe(0));
	});
});
