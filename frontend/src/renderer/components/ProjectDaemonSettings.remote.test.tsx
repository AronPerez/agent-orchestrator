import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { beforeEach, expect, it, vi } from "vitest";
import { ProjectScriptsSettings } from "./ProjectScriptsSettings";
import { ProjectEnvironmentSettings } from "./ProjectEnvironmentSettings";
import { terminateSessionMutationKey } from "../hooks/useTerminateSession";
import { TooltipProvider } from "./ui/tooltip";

const mocks = vi.hoisted(() => ({
	connected: [] as string[], listeners: new Set<() => void>(),
	get: vi.fn(), put: vi.fn(), post: vi.fn(), patch: vi.fn(), delete: vi.fn(),
	localGet: vi.fn(), localPut: vi.fn(), localPost: vi.fn(), localPatch: vi.fn(), localDelete: vi.fn(),
}));
vi.mock("../lib/host-clients", () => ({
	connectedHosts: () => mocks.connected,
	subscribeConnectedHosts: (listener: () => void) => {
		mocks.listeners.add(listener);
		return () => mocks.listeners.delete(listener);
	},
	clientForHost: (hostId: string) => {
		if (!mocks.connected.includes(hostId)) throw new Error(`Host ${hostId} is not connected`);
		return Object.fromEntries((["get", "put", "post", "patch", "delete"] as const).map((method) => [
			method.toUpperCase(), (path: string, options: unknown) => mocks[method](hostId, path, options),
		]));
	},
}));
vi.mock("../lib/api-client", () => ({
	apiClient: { GET: mocks.localGet, PUT: mocks.localPut, POST: mocks.localPost, PATCH: mocks.localPatch, DELETE: mocks.localDelete },
	apiErrorMessage: (error: { message?: string }) => error.message ?? "Request failed",
}));
vi.mock("../stores/ui-store", () => ({
	useUiStore: (select: (state: unknown) => unknown) => select({ remoteHosts: true, showGlobalToast: vi.fn() }),
}));

const sections = { Scripts: ProjectScriptsSettings, Environment: ProjectEnvironmentSettings };
type Section = keyof typeof sections;
const project = (host: string) => ({ id: "shared", name: host, kind: "single_repo", config: {
	postCreate: [`echo ${host}`], preRemove: ["echo cleanup"], env: { [`TOKEN_${host.replaceAll("-", "_")}`]: "[REDACTED]" }, autoReview: true,
} });
function connect(...hosts: string[]) {
	act(() => { mocks.connected = hosts; for (const listener of mocks.listeners) listener(); });
}
function setup(section: Section, hostId = "box-a") {
	const Component = sections[section];
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	client.setQueryData(["project", "shared"], project("local"));
	const view = (host: string) => <QueryClientProvider client={client}><TooltipProvider><Component projectId="shared" hostId={host} /></TooltipProvider></QueryClientProvider>;
	const result = render(view(hostId));
	return { client, ...result, rerenderHost: (host: string) => result.rerender(view(host)) };
}
beforeEach(() => {
	vi.clearAllMocks();
	mocks.connected = [];
	mocks.listeners.clear();
	mocks.get.mockImplementation(async (host: string, path: string) => path === "/api/v1/projects"
		? { data: { projects: [], environmentValuesWriteOnly: true } }
		: { data: { status: "ok", project: project(host) } });
	mocks.put.mockResolvedValue({ data: {} });
	mocks.post.mockResolvedValue({ data: { cleaned: ["session-1"], alreadyGone: [], skipped: [] } });
	mocks.patch.mockResolvedValue({ data: {} });
	mocks.delete.mockResolvedValue({});
});

it.each(Object.keys(sections) as Section[])("%s scopes reads and cached drafts to their host, never the local same-ID project", async (section) => {
	connect("box-a", "box-b");
	const { client, rerenderHost } = setup(section);
	const assertHost = async (host: string) => {
		if (section === "Scripts") expect(await screen.findByLabelText("Step 1")).toHaveValue(`echo ${host}`);
		else if (section === "Environment") {
			expect(await screen.findByLabelText("Name 1")).toHaveValue(`TOKEN_${host.replaceAll("-", "_")}`);
			expect(screen.getByLabelText("Value 1")).toHaveValue("");
		}
	};
	await assertHost("box-a");
	rerenderHost("box-b");
	await assertHost("box-b");
	rerenderHost("box-a");
	await assertHost("box-a");
	expect(client.getQueryData(["project", "box-a", "shared"])).toBeDefined();
	expect(client.getQueryData(["project", "box-b", "shared"])).toBeDefined();
	expect(client.getQueryData(["project", "shared"])).toEqual(project("local"));
	expect(mocks.localGet).not.toHaveBeenCalled();
});

it("blocks the editor when switching from a supported host to an older host", async () => {
	connect("box-a", "box-b");
	mocks.get.mockImplementation(async (host: string, path: string) => path === "/api/v1/projects"
		? { data: { projects: [], ...(host === "box-a" ? { environmentValuesWriteOnly: true } : {}) } }
		: { data: { status: "ok", project: project(host) } });
	const { client, rerenderHost } = setup("Environment");
	await screen.findByLabelText("Value 1");
	client.setQueryData(["project", "box-b", "shared"], { ...project("box-b"), config: { env: { SYNTHETIC: "violet-orchard-7341" } } });
	rerenderHost("box-b");
	expect(await screen.findByRole("alert")).toHaveTextContent("Update Orchestrator on this computer before editing its environment variables.");
	expect(screen.queryByLabelText("Value 1")).not.toBeInTheDocument();
	expect(screen.queryByText(/violet|orchard|7341/)).not.toBeInTheDocument();
	expect(mocks.get.mock.calls.some(([host, path]) => host === "box-b" && path === "/api/v1/projects/{id}")).toBe(false);
	expect(mocks.put).not.toHaveBeenCalled();
});

it.each(["Scripts", "Environment"] as const)("%s refreshes and saves config on the owning host and invalidates only that host", async (section) => {
	connect("box-a");
	const { client } = setup(section);
	const invalidate = vi.spyOn(client, "invalidateQueries");
	const input = await screen.findByLabelText(section === "Scripts" ? "Step 1" : "Value 1");
	fireEvent.change(input, { target: { value: "updated" } });
	const latest = { ...project("box-a"), name: "Renamed", config: { ...project("box-a").config, defaultBranch: "release" } };
	mocks.get.mockImplementation(async (_host: string, path: string) => path === "/api/v1/projects"
		? { data: { projects: [], environmentValuesWriteOnly: true } }
		: { data: { status: "ok", project: latest } });
	fireEvent.submit(document.getElementById("project-settings-form")!);
	await waitFor(() => expect(mocks.put).toHaveBeenCalledWith("box-a", "/api/v1/projects/{id}", {
		params: { path: { id: "shared" } }, body: { displayName: "Renamed", config: {
			...latest.config, ...(section === "Scripts" ? { postCreate: ["updated"] } : { env: { TOKEN_box_a: "updated" } }),
		} },
	}));
	await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ["remote-workspaces", "box-a"] }));
	expect(invalidate).toHaveBeenCalledWith({ queryKey: ["project", "box-a", "shared"] });
	expect(client.getQueryState(["project", "shared"])?.isInvalidated).toBe(false);
	expect(mocks.localGet).not.toHaveBeenCalled();
	expect(mocks.localPut).not.toHaveBeenCalled();
});

it("retries remote cleanup without clearing a same-ID local session's error", async () => {
	connect("box-a");
	const { client } = setup("Scripts");
	for (const hostId of [undefined, "box-a", "box-b"]) {
		const mutation = client.getMutationCache().build(client, {
			mutationKey: terminateSessionMutationKey, mutationFn: async () => { throw new Error("cleanup failed"); },
		});
		await expect(mutation.execute({ id: "session-1", hostId })).rejects.toThrow("cleanup failed");
	}
	await userEvent.click(await screen.findByRole("tab", { name: "Cleanup" }));
	await userEvent.click(screen.getByRole("button", { name: "Retry cleanup" }));
	await waitFor(() => expect(mocks.post).toHaveBeenCalledWith("box-a", "/api/v1/sessions/cleanup", { params: { query: { project: "shared" } } }));
	await screen.findByText("Cleaned 1; skipped 0.");
	expect(client.getMutationCache().findAll({ mutationKey: terminateSessionMutationKey }).map((m) => (m.state.variables as { hostId?: string }).hostId)).toEqual([undefined, "box-b"]);
	expect(mocks.localPost).not.toHaveBeenCalled();
});

it.each(Object.keys(sections) as Section[])("%s is offline without requests or a crash", (section) => {
	setup(section);
	expect(screen.getByRole("alert")).toHaveTextContent("Can't reach this host");
	for (const method of [mocks.get, mocks.put, mocks.post, mocks.localGet]) expect(method).not.toHaveBeenCalled();
});

it.each(Object.keys(sections) as Section[])("%s preserves drafts through disconnection without saving offline", async (section) => {
	connect("box-a");
	setup(section);
	const label = section === "Scripts" ? "Step 1" : "Value 1";
	fireEvent.change(await screen.findByLabelText(label), { target: { value: "unsaved draft" } });
	connect();
	expect(screen.getByRole("alert")).toHaveTextContent("Can't reach this host");
	await act(async () => { await new Promise((resolve) => setTimeout(resolve, 800)); });
	expect(mocks.put).not.toHaveBeenCalled();
	expect(mocks.post).not.toHaveBeenCalled();
	connect("box-a");
	expect(await screen.findByLabelText(label)).toHaveValue("unsaved draft");
	if (section === "Environment") await waitFor(() => expect(mocks.put).toHaveBeenCalledOnce());
});

it.each(["Scripts", "Environment"] as const)("%s keeps a draft when a reconnect refresh fails", async (section) => {
	connect("box-a");
	const { client } = setup(section);
	const label = section === "Scripts" ? "Step 1" : "Value 1";
	fireEvent.change(await screen.findByLabelText(label), { target: { value: "keep this draft" } });
	connect();
	mocks.get.mockImplementation(async (_host: string, path: string) => path === "/api/v1/projects"
		? { data: { projects: [], environmentValuesWriteOnly: true } }
		: { error: { message: "Remote unavailable" } });
	connect("box-a");
	expect(await screen.findByRole("alert")).toHaveTextContent("Remote unavailable");
	expect(screen.getByLabelText(label)).toHaveValue("keep this draft");
	expect(screen.getByLabelText(label)).toBeDisabled();
	expect(mocks.put).not.toHaveBeenCalled();
	mocks.get.mockImplementation(async (_host: string, path: string) => path === "/api/v1/projects"
		? { data: { projects: [], environmentValuesWriteOnly: true } }
		: { data: { status: "ok", project: project("box-a") } });
	await act(async () => { await client.invalidateQueries({ queryKey: ["project", "box-a", "shared"] }); });
	await waitFor(() => expect(screen.getByLabelText(label)).toBeEnabled());
	expect(screen.getByLabelText(label)).toHaveValue("keep this draft");
});
