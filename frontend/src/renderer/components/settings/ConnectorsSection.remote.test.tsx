import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Connector } from "../../hooks/useConnectors";
import { apiClient } from "../../lib/api-client";
import { connectHost, connectedHosts, disconnectHost } from "../../lib/host-clients";
import { useUiStore } from "../../stores/ui-store";
import { TooltipProvider } from "../ui/tooltip";
import { ConnectorsSection } from "./ConnectorsSection";

const { remoteConnect } = vi.hoisted(() => ({ remoteConnect: vi.fn() }));
vi.mock("../../lib/bridge", () => ({
	aoBridge: { remotes: { connect: remoteConnect, previewUrl: vi.fn(), disconnect: vi.fn() }, app: { openExternal: vi.fn() } },
}));
vi.mock("../../lib/api-client", () => ({
	apiClient: { GET: vi.fn(), POST: vi.fn(), PATCH: vi.fn(), DELETE: vi.fn() },
	apiErrorMessage: (error: { message?: string }) => error?.message ?? "request failed",
	hasTrustedApiBaseUrl: () => true,
	reportingFetch: (input: Request) => fetch(input),
}));
vi.mock("../../lib/telemetry", () => ({ captureRendererEvent: vi.fn() }));
vi.mock("../../hooks/useWorkspaceQuery", async (importOriginal) => ({
	...(await importOriginal<typeof import("../../hooks/useWorkspaceQuery")>()),
	useWorkspaceQuery: () => ({ data: [{ id: "p1", name: "api" }, { id: "remote", name: "remote", hostId: "box-a" }] }),
	recheckRemoteHost: vi.fn(),
}));

const stamp = new Date(0).toISOString();
const base: Connector = {
	id: "c1", key: "linear", name: "Linear", transport: "http", url: "https://mcp.linear.app/mcp", args: [], envKeys: [], headerKeys: [],
	auth: "oauth", signedIn: true, enabled: true, status: "connected", tools: ["list_issues"], createdAt: stamp, updatedAt: stamp,
};
// What a host that hides secrets from other machines answers with.
const fromHost = (connectors: Connector[]) => connectors.map((connector) => ({ ...connector, redacted: true }));
const onBox: Connector[] = [
	{ ...base, name: "Linear on box A" },
	{ ...base, id: "c2", key: "sentry", name: "Sentry", url: "https://mcp.sentry.dev/mcp", signedIn: false, status: "needs_signin", tools: [] },
	{ ...base, id: "c3", key: "paper", name: "paper", transport: "stdio", url: undefined, command: "npx", args: ["***", "***"], argsHidden: true, auth: "none", signedIn: false, enabled: true, status: "connected", tools: [] },
	{ ...base, id: "c4", key: "idle", name: "idle", transport: "stdio", url: undefined, command: "npx", args: [], auth: "none", signedIn: false, enabled: false, status: "unchecked", tools: [] },
];
const onLocal: Connector[] = [{ ...base, id: "l1", name: "Linear on this computer" }];

type Call = { host: string; method: string; path: string; body?: unknown };
const calls: Call[] = [];
const daemons = new Map<string, (method: string, path: string, body: unknown) => { status?: number; body: unknown }>();

beforeEach(() => {
	useUiStore.setState({ developerMode: true, remoteHosts: true });
	calls.length = 0;
	daemons.clear();
	remoteConnect.mockReset();
	remoteConnect.mockImplementation(async (url: string) => {
		const id = new URL(url).hostname;
		return { hostId: id, label: id.toUpperCase(), url, base: `http://127.0.0.1:4000/${id}` };
	});
	vi.stubGlobal("fetch", vi.fn(async (input: Request) => {
		const url = new URL(input.url);
		const host = url.pathname.split("/")[1]!;
		const path = url.pathname.replace(`/${host}`, "");
		const text = await input.clone().text();
		const body = text ? JSON.parse(text) : undefined;
		calls.push({ host, method: input.method, path, body });
		const reply = daemons.get(host)?.(input.method, path, body) ?? { status: 502, body: { code: "UPSTREAM_UNAVAILABLE", message: "unreachable" } };
		return new Response(reply.status === 204 ? null : JSON.stringify(reply.body), { status: reply.status ?? 200, headers: { "content-type": "application/json" } });
	}));
});

afterEach(async () => {
	useUiStore.setState({ developerMode: false, remoteHosts: false });
	for (const hostId of connectedHosts()) await disconnectHost(hostId);
	vi.unstubAllGlobals();
	vi.restoreAllMocks();
});

function renderSection(hostId?: string) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	return render(
		<QueryClientProvider client={client}>
			<TooltipProvider>
				<ConnectorsSection {...(hostId ? { hostId } : {})} />
			</TooltipProvider>
		</QueryClientProvider>,
	);
}
const row = (key: string) => document.querySelector(`[data-connector="${key}"]`) as HTMLElement;
const writes = (host: string) => calls.filter((call) => call.host === host && call.method !== "GET").map((call) => `${call.method} ${call.path}`);

describe("a host's connectors", () => {
	it("lists that host's connectors, names the host, and offers no way to add one", async () => {
		const local = vi.spyOn(apiClient, "GET").mockResolvedValue({ data: { connectors: onLocal } } as never);
		daemons.set("box-a", () => ({ body: { connectors: fromHost(onBox) } }));
		await connectHost("http://box-a:3001");
		renderSection("box-a");
		expect(await screen.findByText("Linear on box A")).toBeInTheDocument();
		expect(screen.queryByText("Linear on this computer")).not.toBeInTheDocument();
		expect(local).not.toHaveBeenCalled();
		expect(screen.getByRole("button", { name: "Host" })).toHaveTextContent("BOX-A");
		expect(screen.getByText(/every new session on BOX-A gets/)).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Add connector" })).not.toBeInTheDocument();
		expect(document.querySelector("[data-connector-preset]")).toBeNull();
		// Sign-in and editing of a host's connector are not offered here.
		expect(screen.queryByRole("button", { name: "Sign in" })).not.toBeInTheDocument();
		await userEvent.setup().click(within(row("linear")).getByRole("button", { name: "Actions for Linear on box A" }));
		expect(await screen.findByRole("menuitem", { name: "Test connection" })).toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: "Edit" })).not.toBeInTheDocument();
	});

	it("shows a command connector as the host's own: its words hidden, only its off switch offered", async () => {
		daemons.set("box-a", () => ({ body: { connectors: fromHost(onBox) } }));
		await connectHost("http://box-a:3001");
		renderSection("box-a");
		await screen.findByText("paper");
		expect(row("paper")).toHaveTextContent("npx *** ***");
		expect(row("paper")).toHaveTextContent("Runs a command on BOX-A. Manage it there.");
		expect(within(row("paper")).queryByRole("button", { name: /Actions for/ })).not.toBeInTheDocument();
		expect(within(row("paper")).getByRole("switch")).toBeEnabled();
		// A command that is off cannot be turned on from another machine: the host refuses it.
		expect(within(row("idle")).getByRole("switch")).toBeDisabled();
	});

	it("turns a connector off on that host only", async () => {
		const local = vi.spyOn(apiClient, "PATCH").mockResolvedValue({ data: { connector: base } } as never);
		daemons.set("box-a", (method) => (method === "PATCH" ? { body: { connector: { ...fromHost(onBox)[0], enabled: false } } } : { body: { connectors: fromHost(onBox) } }));
		await connectHost("http://box-a:3001");
		renderSection("box-a");
		await userEvent.setup().click(await screen.findByRole("switch", { name: "Give Linear on box A to new sessions" }));
		await waitFor(() => expect(writes("box-a")).toEqual(["PATCH /api/v1/connectors/c1"]));
		expect(calls.find((call) => call.method === "PATCH")?.body).toEqual({ enabled: false });
		expect(local).not.toHaveBeenCalled();
	});

	it("asks before it removes a connector from a host, naming the host, and removes it there", async () => {
		const local = vi.spyOn(apiClient, "DELETE").mockResolvedValue({} as never);
		daemons.set("box-a", (method) => (method === "DELETE" ? { status: 204, body: null } : { body: { connectors: fromHost(onBox) } }));
		await connectHost("http://box-a:3001");
		renderSection("box-a");
		const user = userEvent.setup();
		await screen.findByText("Linear on box A");
		await user.click(within(row("linear")).getByRole("button", { name: "Actions for Linear on box A" }));
		await user.click(await screen.findByRole("menuitem", { name: "Remove" }));
		expect(await screen.findByText("Remove Linear on box A from BOX-A?")).toBeInTheDocument();
		expect(writes("box-a")).toEqual([]);
		await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Remove" }));
		await waitFor(() => expect(writes("box-a")).toEqual(["DELETE /api/v1/connectors/c1"]));
		expect(local).not.toHaveBeenCalled();
	});

	it("asks before it signs a host's connector out, naming the host", async () => {
		daemons.set("box-a", (method, path) => (method === "POST" && path.endsWith("/disconnect") ? { body: { connector: { ...fromHost(onBox)[0], signedIn: false, status: "needs_signin" } } } : { body: { connectors: fromHost(onBox) } }));
		await connectHost("http://box-a:3001");
		renderSection("box-a");
		const user = userEvent.setup();
		await screen.findByText("Linear on box A");
		await user.click(within(row("linear")).getByRole("button", { name: "Actions for Linear on box A" }));
		await user.click(await screen.findByRole("menuitem", { name: "Sign out" }));
		expect(await screen.findByText("Sign out of Linear on box A on BOX-A?")).toBeInTheDocument();
		expect(writes("box-a")).toEqual([]);
		await user.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Sign out" }));
		await waitFor(() => expect(writes("box-a")).toEqual(["POST /api/v1/connectors/c1/disconnect"]));
	});

	it("says a host that refuses a change cannot be reached, in the host's name", async () => {
		daemons.set("box-a", (method) => (method === "PATCH" ? { status: 502, body: { code: "UPSTREAM_UNAVAILABLE", message: "unreachable" } } : { body: { connectors: fromHost(onBox) } }));
		await connectHost("http://box-a:3001");
		renderSection("box-a");
		await userEvent.setup().click(await screen.findByRole("switch", { name: "Give Linear on box A to new sessions" }));
		expect(await screen.findByRole("alert")).toHaveTextContent("Can't reach BOX-A. Try again when it is back.");
	});
});

describe("a host that cannot be read", () => {
	it("says a host with an older Orchestrator has no connectors, and lists nothing", async () => {
		daemons.set("box-a", () => ({ status: 404, body: { code: "ROUTE_NOT_FOUND", message: "no route" } }));
		await connectHost("http://box-a:3001");
		renderSection("box-a");
		// A host's read is tried once more before it counts as failed.
		expect(await screen.findByRole("status", {}, { timeout: 5_000 })).toHaveTextContent("BOX-A runs an older Orchestrator without connectors.");
		expect(screen.queryByText("No connectors yet.")).not.toBeInTheDocument();
		expect(screen.queryByRole("list")).not.toBeInTheDocument();
	});

	it("refuses to show a host whose daemon would show its connectors' secrets", async () => {
		const raw: Connector = { ...base, id: "r1", key: "paper", name: "paper", transport: "stdio", url: undefined, command: "npx", args: ["--api-key=RAWSECRET"], auth: "none" };
		daemons.set("box-a", () => ({ body: { connectors: [raw] } }));
		await connectHost("http://box-a:3001");
		renderSection("box-a");
		// A host's read is tried once more before it counts as failed.
		expect(await screen.findByRole("status", {}, { timeout: 5_000 })).toHaveTextContent("BOX-A runs an older Orchestrator that would show its connectors' secrets here.");
		expect(document.body.textContent).not.toContain("RAWSECRET");
		expect(screen.queryByText("paper")).not.toBeInTheDocument();
		expect(screen.queryByText("No connectors yet.")).not.toBeInTheDocument();
	});

	it("keeps the last list of a host that went away, and changes nothing in it", async () => {
		let up = true;
		daemons.set("box-a", () => (up ? { body: { connectors: fromHost(onBox) } } : { status: 502, body: { code: "UPSTREAM_UNAVAILABLE", message: "unreachable" } }));
		await connectHost("http://box-a:3001");
		const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
		const view = render(<QueryClientProvider client={client}><TooltipProvider><ConnectorsSection hostId="box-a" /></TooltipProvider></QueryClientProvider>);
		await screen.findByText("Linear on box A");
		up = false;
		await client.refetchQueries({ queryKey: ["remote-connectors", "box-a"] });
		await waitFor(() => expect(screen.getByRole("switch", { name: "Give Linear on box A to new sessions" })).toBeDisabled(), { timeout: 5_000 });
		expect(screen.getByText("Linear on box A")).toBeInTheDocument();
		expect(within(row("linear")).getByRole("button", { name: "Actions for Linear on box A" })).toBeDisabled();
		view.unmount();
	});

	it("shows an offline host as one that is not connected, with nothing to read", async () => {
		renderSection("box-gone");
		expect(await screen.findByRole("button", { name: "Host" })).toHaveTextContent("box-gone");
		expect(screen.queryByText("No connectors yet.")).not.toBeInTheDocument();
		expect(calls).toEqual([]);
	});
});

describe("choosing a host", () => {
	it("moves between this computer and a connected host without mixing their connectors", async () => {
		const local = vi.spyOn(apiClient, "GET").mockResolvedValue({ data: { connectors: onLocal } } as never);
		daemons.set("box-a", () => ({ body: { connectors: fromHost(onBox) } }));
		await connectHost("http://box-a:3001");
		renderSection();
		const user = userEvent.setup();
		expect(await screen.findByText("Linear on this computer")).toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Host" }));
		await user.click(await screen.findByRole("menuitem", { name: "BOX-A" }));
		expect(await screen.findByText("Linear on box A")).toBeInTheDocument();
		expect(screen.queryByText("Linear on this computer")).not.toBeInTheDocument();
		await user.click(screen.getByRole("button", { name: "Host" }));
		await user.click(await screen.findByRole("menuitem", { name: "This computer" }));
		expect(await screen.findByText("Linear on this computer")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Add connector" })).toBeInTheDocument();
		expect(local).toHaveBeenCalled();
	});

	it("offers no host choice when no host is connected", async () => {
		vi.spyOn(apiClient, "GET").mockResolvedValue({ data: { connectors: onLocal } } as never);
		renderSection();
		await screen.findByText("Linear on this computer");
		expect(screen.queryByRole("button", { name: "Host" })).not.toBeInTheDocument();
	});
});
