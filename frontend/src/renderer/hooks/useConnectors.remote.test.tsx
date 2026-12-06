import { act, renderHook, waitFor } from "@testing-library/react";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ReactNode } from "react";

const { localGet, localPost, localPatch, localDelete, remoteConnect, recheck } = vi.hoisted(() => ({
	localGet: vi.fn(),
	localPost: vi.fn(),
	localPatch: vi.fn(),
	localDelete: vi.fn(),
	remoteConnect: vi.fn(),
	recheck: vi.fn(),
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
vi.mock("./useWorkspaceQuery", async (importOriginal) => ({ ...(await importOriginal<typeof import("./useWorkspaceQuery")>()), recheckRemoteHost: recheck }));

import { connectHost, connectedHosts, disconnectHost } from "../lib/host-clients";
import { useUiStore } from "../stores/ui-store";
import {
	classifyConnectorError,
	connectorsApi,
	connectorsQueryKey,
	connectorsQueryKeyForHost,
	remoteConnectorsQueryKey,
	useConnectors,
	useCreateConnector,
	useRemoveConnector,
	useSignOutConnector,
	useTestConnector,
	useUpdateConnector,
	type Connector,
} from "./useConnectors";

const NOW = "2026-12-06T12:00:00Z";
function connector(overrides: Partial<Connector> = {}): Connector {
	return {
		id: "connector-1", key: "linear", name: "Linear", transport: "http", url: "https://mcp.linear.app/mcp", args: [], envKeys: [], headerKeys: [],
		auth: "oauth", signedIn: false, enabled: true, status: "needs_signin", tools: [], createdAt: NOW, updatedAt: NOW, redacted: true, ...overrides,
	};
}

type Call = { host: string; method: string; path: string; body?: unknown };
type Reply = { status?: number; body: unknown };
// One remote daemon per host: a route table and a record of what it was asked.
const calls: Call[] = [];
const daemons = new Map<string, (method: string, path: string, body: unknown) => Reply>();

function errorReply(status: number, code: string, message = code): Reply {
	return { status, body: { error: message, code, message } };
}

beforeEach(() => {
	for (const mock of [localGet, localPost, localPatch, localDelete, remoteConnect, recheck]) mock.mockReset();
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
		const reply = daemons.get(host)?.(input.method, path.split("?")[0]!, body) ?? errorReply(502, "UPSTREAM_UNAVAILABLE");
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
const writes = (host: string) => remoteCalls(host).filter((call) => call.method !== "GET").map((call) => `${call.method} ${call.path}`);
const noLocalRequests = () => { for (const mock of [localGet, localPost, localPatch, localDelete]) expect(mock).not.toHaveBeenCalled(); };

describe("one host's connectors", () => {
	it("reads only that host and never asks this computer's daemon", async () => {
		daemons.set("box-a", () => ({ body: { connectors: [connector()] } }));
		await connectHost("http://box-a:3001");
		const { result } = renderHook(() => useConnectors("box-a"), { wrapper: wrapperFor(newClient()) });
		await waitFor(() => expect(result.current.data?.map((item) => item.key)).toEqual(["linear"]));
		expect(remoteCalls("box-a").map((call) => call.path)).toEqual(["/api/v1/connectors"]);
		noLocalRequests();
	});

	it("keeps this computer's cache and a host's apart when keys, ids and projects collide", async () => {
		localGet.mockResolvedValue({ data: { connectors: [connector({ name: "Local Linear", projectId: "agent-orchestrator" })] } });
		daemons.set("box-a", () => ({ body: { connectors: [connector({ name: "Linear on box A", projectId: "agent-orchestrator" })] } }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		const { result } = renderHook(() => ({ local: useConnectors(), remote: useConnectors("box-a") }), { wrapper: wrapperFor(client) });
		await waitFor(() => expect(result.current.remote.data).toHaveLength(1));
		await waitFor(() => expect(result.current.local.data).toHaveLength(1));
		expect(result.current.local.data?.[0]?.name).toBe("Local Linear");
		expect(result.current.remote.data?.[0]?.name).toBe("Linear on box A");
		expect(client.getQueryData(connectorsQueryKey)).not.toBe(client.getQueryData(remoteConnectorsQueryKey("box-a")));
	});

	it("treats the local host id as this computer", async () => {
		localGet.mockResolvedValue({ data: { connectors: [connector()] } });
		const { result } = renderHook(() => useConnectors("local"), { wrapper: wrapperFor(newClient()) });
		await waitFor(() => expect(result.current.data).toHaveLength(1));
		expect(connectorsQueryKeyForHost("local")).toBe(connectorsQueryKey);
		expect(calls).toEqual([]);
	});

	it("does not read a host that is not connected", async () => {
		const { result } = renderHook(() => useConnectors("box-gone"), { wrapper: wrapperFor(newClient()) });
		await new Promise((resolve) => setTimeout(resolve, 30));
		expect(result.current.fetchStatus).toBe("idle");
		expect(calls).toEqual([]);
	});

	it("reads this computer often and a host less often", async () => {
		daemons.set("box-a", () => ({ body: { connectors: [] } }));
		localGet.mockResolvedValue({ data: { connectors: [] } });
		await connectHost("http://box-a:3001");
		const client = newClient();
		const { result } = renderHook(() => ({ local: useConnectors(), remote: useConnectors("box-a") }), { wrapper: wrapperFor(client) });
		await waitFor(() => expect(result.current.remote.isSuccess && result.current.local.isSuccess).toBe(true));
		const pollEvery = (queryKey: readonly unknown[]) => (client.getQueryCache().find({ queryKey })?.options as { refetchInterval?: number } | undefined)?.refetchInterval;
		expect(pollEvery(connectorsQueryKey)).toBe(3_000);
		expect(pollEvery(remoteConnectorsQueryKey("box-a"))).toBe(10_000);
	});

	it("keeps a host's last list when a later read of it fails", async () => {
		let up = true;
		daemons.set("box-a", () => (up ? { body: { connectors: [connector()] } } : errorReply(502, "UPSTREAM_UNAVAILABLE")));
		await connectHost("http://box-a:3001");
		const client = newClient();
		// The fields are read while rendering, so a change to any of them re-renders.
		const { result } = renderHook(() => {
			const { data, isError, error } = useConnectors("box-a");
			return { data, isError, error };
		}, { wrapper: wrapperFor(client) });
		await waitFor(() => expect(result.current.data).toHaveLength(1));
		up = false;
		await act(async () => { await client.refetchQueries({ queryKey: remoteConnectorsQueryKey("box-a") }); });
		// A host's read is tried once more before it counts as failed.
		await waitFor(() => expect(result.current.isError).toBe(true), { timeout: 5_000 });
		expect(result.current.data).toHaveLength(1);
		expect(classifyConnectorError(result.current.error)).toBe("offline");
		expect(recheck).toHaveBeenCalledWith("box-a", 502);
	});
});

describe("writes name their host", () => {
	it("creates, edits, tests, signs out and removes on the host, with no request to this computer", async () => {
		const created = connector({ id: "connector-new", key: "notion", name: "Notion" });
		daemons.set("box-a", (method, path) => {
			if (method === "POST" && path === "/api/v1/connectors") return { status: 201, body: { connector: created } };
			if (method === "PATCH") return { body: { connector: { ...created, name: "Notion team" } } };
			if (method === "POST" && path.endsWith("/test")) return { body: { connector: { ...created, status: "connected", tools: ["search"] } } };
			if (method === "POST" && path.endsWith("/disconnect")) return { body: { connector: { ...created, signedIn: false, status: "needs_signin" } } };
			if (method === "DELETE") return { status: 204, body: null };
			return { body: { connectors: [] } };
		});
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(remoteConnectorsQueryKey("box-a"), []);
		const hooks = renderHook(() => ({
			create: useCreateConnector(), update: useUpdateConnector(), test: useTestConnector(),
			signOut: useSignOutConnector(), remove: useRemoveConnector(),
		}), { wrapper: wrapperFor(client) });
		const listed = () => client.getQueryData<Connector[]>(remoteConnectorsQueryKey("box-a"));

		await act(async () => { await hooks.result.current.create.mutateAsync({ hostId: "box-a", body: { name: "Notion", transport: "http", url: "https://mcp.notion.com/mcp", auth: "oauth" } }); });
		expect(listed()?.map((item) => item.id)).toEqual(["connector-new"]);
		await act(async () => { await hooks.result.current.update.mutateAsync({ hostId: "box-a", id: "connector-new", body: { name: "Notion team" } }); });
		expect(listed()?.[0]?.name).toBe("Notion team");
		await act(async () => { await hooks.result.current.test.mutateAsync({ hostId: "box-a", id: "connector-new" }); });
		expect(listed()?.[0]).toMatchObject({ status: "connected", tools: ["search"] });
		await act(async () => { await hooks.result.current.signOut.mutateAsync({ hostId: "box-a", id: "connector-new" }); });
		expect(listed()?.[0]?.status).toBe("needs_signin");
		await act(async () => { await hooks.result.current.remove.mutateAsync({ hostId: "box-a", id: "connector-new" }); });
		expect(listed()).toEqual([]);

		expect(writes("box-a")).toEqual([
			"POST /api/v1/connectors",
			"PATCH /api/v1/connectors/connector-new",
			"POST /api/v1/connectors/connector-new/test",
			"POST /api/v1/connectors/connector-new/disconnect",
			"DELETE /api/v1/connectors/connector-new",
		]);
		noLocalRequests();
	});

	it("removing a host's connector leaves this computer's connector with the same id alone", async () => {
		daemons.set("box-a", () => ({ status: 204, body: null }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(connectorsQueryKey, [connector({ name: "Local" })]);
		client.setQueryData(remoteConnectorsQueryKey("box-a"), [connector({ name: "On box A" })]);
		const { result } = renderHook(() => useRemoveConnector(), { wrapper: wrapperFor(client) });
		await act(async () => { await result.current.mutateAsync({ hostId: "box-a", id: "connector-1" }); });
		expect(client.getQueryData<Connector[]>(remoteConnectorsQueryKey("box-a"))).toEqual([]);
		expect(client.getQueryData<Connector[]>(connectorsQueryKey)?.map((item) => item.name)).toEqual(["Local"]);
		expect(localDelete).not.toHaveBeenCalled();
	});

	it("shows a switch at once and rolls a refused one back on that host's list only", async () => {
		daemons.set("box-a", () => errorReply(500, "CONNECTOR_UPDATE_FAILED", "Could not save"));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(connectorsQueryKey, [connector({ name: "Local" })]);
		client.setQueryData(remoteConnectorsQueryKey("box-a"), [connector({ name: "On box A", enabled: true })]);
		const { result } = renderHook(() => useUpdateConnector(), { wrapper: wrapperFor(client) });
		await act(async () => { await result.current.mutateAsync({ hostId: "box-a", id: "connector-1", body: { enabled: false } }).catch(() => undefined); });
		expect(client.getQueryData<Connector[]>(remoteConnectorsQueryKey("box-a"))?.[0]?.enabled).toBe(true);
		expect(client.getQueryData<Connector[]>(connectorsQueryKey)?.[0]?.enabled).toBe(true);
		await waitFor(() => expect(result.current.error?.message).toBe("Could not save"));
	});

	it("puts back only the connector whose switch failed, not what changed beside it meanwhile", async () => {
		let failA: () => void = () => undefined;
		const refused = new Promise<void>((resolve) => { failA = resolve; });
		daemons.set("box-a", () => errorReply(500, "CONNECTOR_UPDATE_FAILED", "Could not save"));
		await connectHost("http://box-a:3001");
		const baseFetch = globalThis.fetch;
		vi.stubGlobal("fetch", vi.fn(async (input: Request) => {
			if (input.method === "PATCH") await refused;
			return baseFetch(input);
		}));
		const client = newClient();
		const key = remoteConnectorsQueryKey("box-a");
		client.setQueryData(key, [connector({ id: "a", key: "a", enabled: true }), connector({ id: "b", key: "b", enabled: true }), connector({ id: "c", key: "c", enabled: true })]);
		const { result } = renderHook(() => useUpdateConnector(), { wrapper: wrapperFor(client) });
		let toggle: Promise<unknown> = Promise.resolve();
		act(() => { toggle = result.current.mutateAsync({ hostId: "box-a", id: "a", body: { enabled: false } }).catch(() => undefined); });
		await waitFor(() => expect(client.getQueryData<Connector[]>(key)?.find((item) => item.id === "a")?.enabled).toBe(false));
		// While that waits: connector b is removed and connector c is switched off, both answered.
		client.setQueryData<Connector[]>(key, (current) => current?.filter((item) => item.id !== "b").map((item) => (item.id === "c" ? { ...item, enabled: false } : item)));
		failA();
		await act(async () => { await toggle; });
		expect(client.getQueryData<Connector[]>(key)?.map((item) => `${item.id}:${item.enabled}`)).toEqual(["a:true", "c:false"]);
	});

	it("waits for the host before showing an edit that may hold secret values", async () => {
		daemons.set("box-a", () => errorReply(500, "CONNECTOR_UPDATE_FAILED"));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(remoteConnectorsQueryKey("box-a"), [connector({ name: "Before" })]);
		const { result } = renderHook(() => useUpdateConnector(), { wrapper: wrapperFor(client) });
		await act(async () => { await result.current.mutateAsync({ hostId: "box-a", id: "connector-1", body: { name: "After", headers: { "X-Api-Key": "x" } } }).catch(() => undefined); });
		expect(client.getQueryData<Connector[]>(remoteConnectorsQueryKey("box-a"))?.[0]?.name).toBe("Before");
	});

	it("answers into the host a mutation was started for, even when another host is shown by then", async () => {
		// Host A answers late. Meanwhile the page moves to host B, which holds a connector with the same id.
		let answerA: () => void = () => undefined;
		const lateA = new Promise<void>((resolve) => { answerA = resolve; });
		daemons.set("box-a", () => ({ status: 204, body: null }));
		daemons.set("box-b", () => ({ status: 204, body: null }));
		await connectHost("http://box-a:3001");
		await connectHost("http://box-b:3001");
		const baseFetch = globalThis.fetch;
		vi.stubGlobal("fetch", vi.fn(async (input: Request) => {
			if (new URL(input.url).pathname.startsWith("/box-a/")) await lateA;
			return baseFetch(input);
		}));
		const client = newClient();
		client.setQueryData(remoteConnectorsQueryKey("box-a"), [connector({ name: "On box A" })]);
		client.setQueryData(remoteConnectorsQueryKey("box-b"), [connector({ name: "On box B" })]);
		const { result, rerender } = renderHook(({ shown }: { shown: string }) => ({ shown, remove: useRemoveConnector() }), { initialProps: { shown: "box-a" }, wrapper: wrapperFor(client) });
		let removal: Promise<unknown> = Promise.resolve();
		act(() => { removal = result.current.remove.mutateAsync({ hostId: "box-a", id: "connector-1" }); });
		rerender({ shown: "box-b" });
		answerA();
		await act(async () => { await removal; });
		expect(client.getQueryData<Connector[]>(remoteConnectorsQueryKey("box-a"))).toEqual([]);
		expect(client.getQueryData<Connector[]>(remoteConnectorsQueryKey("box-b"))?.map((item) => item.name)).toEqual(["On box B"]);
		expect(remoteCalls("box-b")).toEqual([]);
	});

	it("keeps no typed secret in the app once the page lets go of the request", async () => {
		const canary = "HEADERSECRET-4f9a2c";
		daemons.set("box-a", () => ({ status: 201, body: { connector: connector({ id: "connector-new", key: "zap", headerKeys: ["X-Api-Key"], auth: "header" }) } }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		client.setQueryData(remoteConnectorsQueryKey("box-a"), []);
		const hook = renderHook(() => useCreateConnector(), { wrapper: wrapperFor(client) });
		await act(async () => { await hook.result.current.mutateAsync({ hostId: "box-a", body: { name: "zap", transport: "http", url: "https://actions.example.com/mcp", auth: "header", headers: { "X-Api-Key": canary } } }); });
		// The request did carry the value to the host...
		expect(JSON.stringify(remoteCalls("box-a")[0]?.body)).toContain(canary);
		// ...and neither the cached list nor the page's request record keeps it afterwards.
		expect(JSON.stringify(client.getQueryData(remoteConnectorsQueryKey("box-a")))).not.toContain(canary);
		// The request record (which holds what was typed) is dropped as soon as the page lets go of it.
		hook.unmount();
		await waitFor(() => expect(client.getMutationCache().getAll()).toHaveLength(0));
	});
});

describe("what a failure means", () => {
	async function failWith(reply: Reply) {
		daemons.set("box-a", () => reply);
		await connectHost("http://box-a:3001");
		return connectorsApi.test("connector-1", "box-a").catch((error: unknown) => error);
	}

	it("sorts a host without the routes, an unreachable one, a refusing one and a host-only refusal", async () => {
		expect(classifyConnectorError(await failWith(errorReply(404, "ROUTE_NOT_FOUND")))).toBe("unsupported");
		expect(classifyConnectorError(await failWith(errorReply(404, "CONNECTOR_NOT_FOUND")))).toBe("other");
		expect(classifyConnectorError(await failWith(errorReply(502, "UPSTREAM_UNAVAILABLE")))).toBe("offline");
		expect(classifyConnectorError(await failWith(errorReply(401, "UNAUTHORIZED")))).toBe("unauthorized");
		expect(classifyConnectorError(await failWith(errorReply(403, "CREDENTIAL_SCOPE_DENIED")))).toBe("unauthorized");
		expect(classifyConnectorError(await failWith(errorReply(403, "CONNECTOR_COMMAND_LOOPBACK_REQUIRED")))).toBe("onHostOnly");
		expect(classifyConnectorError(await failWith(errorReply(403, "CONNECTOR_LOOPBACK_REQUIRED")))).toBe("onHostOnly");
		expect(classifyConnectorError(await failWith(errorReply(403, "CONNECTOR_SIGNIN_ON_THIS_MACHINE")))).toBe("onHostOnly");
	});

	it("carries the daemon's code, the status and the host, and asks for a host check when a request got no answer", async () => {
		const error = (await failWith(errorReply(404, "ROUTE_NOT_FOUND"))) as Error & { code?: string; status?: number; hostId?: string };
		expect(error).toMatchObject({ code: "ROUTE_NOT_FOUND", status: 404, hostId: "box-a" });
		(globalThis.fetch as unknown as ReturnType<typeof vi.fn>).mockRejectedValueOnce(new TypeError("Failed to fetch"));
		const lost = await connectorsApi.list("box-a").catch((cause: unknown) => cause);
		expect(classifyConnectorError(lost)).toBe("offline");
		expect(recheck).toHaveBeenCalledWith("box-a");
	});

	it("names an answer that has no content instead of returning nothing", async () => {
		daemons.set("box-a", () => ({ status: 204, body: null }));
		await connectHost("http://box-a:3001");
		const error = (await connectorsApi.list("box-a").catch((cause: unknown) => cause)) as Error & { code?: string };
		expect(error.code).toBe("CONNECTOR_RESPONSE_EMPTY");
		expect(classifyConnectorError(error)).toBe("other");
	});

	it("does not ask for a host check about this computer", async () => {
		localGet.mockResolvedValue({ error: { code: "CONNECTOR_NOT_FOUND", message: "Unknown connector" }, response: { status: 404 } });
		await connectorsApi.get("ghost").catch(() => undefined);
		expect(recheck).not.toHaveBeenCalled();
	});
});

describe("a host that does not say its answers hide secrets", () => {
	const raw = connector({ transport: "stdio", url: undefined, command: "npx", args: ["--api-key=RAWSECRET"], auth: "none", redacted: undefined });

	it("is refused before anything of it reaches the cache", async () => {
		daemons.set("box-a", () => ({ body: { connectors: [raw] } }));
		await connectHost("http://box-a:3001");
		const client = newClient();
		const { result } = renderHook(() => {
			const { data, isError, error } = useConnectors("box-a");
			return { data, isError, error };
		}, { wrapper: wrapperFor(client) });
		await waitFor(() => expect(result.current.isError).toBe(true), { timeout: 5_000 });
		expect(result.current.data).toBeUndefined();
		expect(JSON.stringify(client.getQueryCache().getAll().map((query) => query.state.data))).not.toContain("RAWSECRET");
		expect(result.current.error).toMatchObject({ code: "CONNECTOR_HOST_OUTDATED" });
		expect(classifyConnectorError(result.current.error)).toBe("unsupported");
	});

	it("is refused for each other answer that carries a connector or a proposal", async () => {
		daemons.set("box-a", (_method, path) => {
			if (path.endsWith("/connect")) return { body: { authorizationUrl: "https://auth.example.com/a", callbackUrl: "http://127.0.0.1:3001/oauth/mcp/callback", connector: raw } };
			if (path.endsWith("/approve")) return { body: { proposal: {}, connector: raw } };
			if (path.endsWith("/proposals")) return { body: { proposals: [{ id: "p1", sessionId: "s1", key: "k", name: "k", transport: "stdio", args: ["--token=RAWSECRET"], envKeys: [], headerKeys: [], auth: "none", state: "pending", createdAt: NOW }] } };
			return { body: { connector: raw } };
		});
		await connectHost("http://box-a:3001");
		for (const request of [
			connectorsApi.get("connector-1", "box-a"),
			connectorsApi.test("connector-1", "box-a"),
			connectorsApi.startSignIn("connector-1", "box-a"),
			connectorsApi.finishSignIn("connector-1", "http://127.0.0.1:3001/oauth/mcp/callback?code=c&state=s", "box-a"),
			connectorsApi.sessionProposals("s1", "box-a"),
			connectorsApi.approveProposal("p1", {}, "box-a"),
		]) {
			expect(await request.catch((error: unknown) => error)).toMatchObject({ code: "CONNECTOR_HOST_OUTDATED", hostId: "box-a" });
		}
	});

	it("is no concern of this computer's own daemon, which shows its connectors as stored", async () => {
		localGet.mockResolvedValue({ data: { connectors: [{ ...raw, redacted: undefined }] } });
		expect(await connectorsApi.list()).toHaveLength(1);
		expect(await connectorsApi.list("local")).toHaveLength(1);
	});
});

describe("a host's sign-in", () => {
	it("starts, reads and finishes on that host", async () => {
		daemons.set("box-a", (method, path) => {
			if (method === "POST" && path.endsWith("/connect")) return { body: { authorizationUrl: "https://auth.example.com/authorize?state=s", callbackUrl: "http://127.0.0.1:3001/oauth/mcp/callback", connector: connector() } };
			if (method === "POST" && path.endsWith("/connect/finish")) return { body: { connector: connector({ signedIn: true, status: "connected" }) } };
			return { body: { connector: connector() } };
		});
		await connectHost("http://box-a:3001");
		expect((await connectorsApi.startSignIn("connector-1", "box-a")).authorizationUrl).toContain("auth.example.com");
		expect((await connectorsApi.get("connector-1", "box-a")).signedIn).toBe(false);
		expect((await connectorsApi.finishSignIn("connector-1", "http://127.0.0.1:3001/oauth/mcp/callback?code=c&state=s", "box-a")).signedIn).toBe(true);
		expect(remoteCalls("box-a").map((call) => `${call.method} ${call.path}`)).toEqual([
			"POST /api/v1/connectors/connector-1/connect",
			"GET /api/v1/connectors/connector-1",
			"POST /api/v1/connectors/connector-1/connect/finish",
		]);
		noLocalRequests();
	});
});
