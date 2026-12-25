import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { agentReadiness } from "../test/agent-readiness-fixtures";
import { lexicalEditorText, typeInLexicalEditor } from "../test/lexical";
import { useUiStore } from "../stores/ui-store";
import { resetKeptTaskPreparationsForTests } from "./TaskComposer";
import { NewChatPage } from "./NewChatPage";
import { useSwarmStore } from "./swarm/swarm-request";
import { TooltipProvider } from "./ui/tooltip";

// Enter pressed while New task is still reading something it needs: the real
// page, launch hook and message box over a fake service that holds one read.

type Gate = { promise: Promise<unknown>; open: () => void; fail: () => void };
type Read = "project" | "agents" | "settings" | "permissions" | "endpoints" | "connections";

const h = vi.hoisted(() => ({
	get: vi.fn(),
	post: vi.fn(),
	navigate: vi.fn(),
	startSwarm: vi.fn(),
	createSession: vi.fn(),
	gates: new Map<string, Gate>(),
	asked: new Set<string>(),
	projectConfig: {} as Record<string, unknown>,
	permissionModes: ["default", "auto"] as string[],
	cloudProjects: [] as Array<Record<string, unknown>>,
	// Each fake hook hands back the same object every render, as the real ones do.
	workspaces: { data: [{ id: "proj-1", name: "Project", kind: "project", sessions: [] }] },
	remoteWorkspaces: { data: [] },
	org: { org: { id: "org-1" } },
	// The one other machine this app is connected to.
	hosts: ["host-2"],
	hostConnection: { baseUrl: "https://host-2.example.test", label: "Host 2" },
}));

/** Answers `read` with `value` once it is let through. */
async function read<T>(name: Read, value: () => T): Promise<T> {
	h.asked.add(name);
	await h.gates.get(name)?.promise;
	return value();
}

vi.mock("@tanstack/react-router", async (original) => ({
	...await original<typeof import("@tanstack/react-router")>(),
	useNavigate: () => h.navigate,
	useRouter: () => ({ navigate: h.navigate, preloadRoute: async () => undefined, history: { canGoBack: () => false, back: vi.fn() } }),
}));
vi.mock("../lib/use-session-link-navigation", async (original) => ({
	...await original<typeof import("../lib/use-session-link-navigation")>(),
	useSessionLinkNavigation: () => () => true,
}));
vi.mock("./settings/MobileDevicesSection", () => ({ mobileDevicesQueryKey: ["mobile-devices"], fetchDevices: async () => [] }));
vi.mock("../lib/api-client", async (original) => ({
	...await original<typeof import("../lib/api-client")>(),
	apiClient: { GET: h.get, POST: h.post, PUT: vi.fn(async () => ({ data: {} })), DELETE: vi.fn(async () => ({ data: {} })) },
}));
vi.mock("../hooks/useWorkspaceQuery", async (original) => ({
	...await original<typeof import("../hooks/useWorkspaceQuery")>(),
	useWorkspaceQuery: () => h.workspaces,
	useRemoteWorkspaces: () => h.remoteWorkspaces,
	useCloudProjectsQuery: () => ({ data: h.cloudProjects, isPending: false }),
	useCachedProjectListed: () => false,
}));
vi.mock("../hooks/useHostConnection", async (original) => ({
	...await original<typeof import("../hooks/useHostConnection")>(),
	useConnectedHosts: () => h.hosts,
	useHostConnection: (hostId?: string) => hostId ? h.hostConnection : {},
}));
vi.mock("../lib/host-clients", async (original) => {
	const { apiClient } = await import("../lib/api-client");
	return {
		...await original<typeof import("../lib/host-clients")>(),
		clientForHost: () => apiClient,
		clientForSessionHost: () => apiClient,
	};
});
vi.mock("../hooks/useCloudOrg", () => ({ useCloudOrg: () => h.org }));
vi.mock("../hooks/useCloudCp", () => {
	const client = {
		listCustomModelConnections: () => read("endpoints", () => ({
			connections: [{
				id: "endpoint-1", name: "codex", baseUrl: "https://gateway.example/v1", protocol: "openai", authStyle: "auto", hasApiKey: true,
				listStatus: "ok", models: [], defaultModelId: "private-model",
				manualModels: [{ id: "private-model", displayName: "private-model", check: "ok" }],
				harnesses: ["codex"], capabilities: { responses: true },
				createdAt: "2026-12-01T00:00:00Z", updatedAt: "2026-12-01T00:00:00Z",
			}],
		})),
		listUserProviderConnections: () => read("connections", () => ({
			providerConnections: [{ id: "codex-connection", provider: "codex", label: "default", validationState: "valid", updatedAt: "2026-12-01T00:00:00Z", config: {} }],
		})),
		listUserAgentModels: async () => { throw new Error("404 page not found"); },
		createSession: h.createSession,
	};
	const cp = { baseUrl: "https://cloud.example.test", userId: "user-1", ready: true, client };
	return { useCloudCp: () => cp };
});
vi.mock("../hooks/useCloudOffering", () => {
	const offering = { ready: false, loaded: true, chatHarnesses: ["codex"], features: ["custom-model-sessions"], defaultProvider: "freestyle" };
	return { useCloudOffering: () => offering };
});
vi.mock("./swarm/useSwarmAvailability", () => ({
	useSwarmAvailability: () => ({ availability: "ready", terminal: false, confirm: async () => undefined }),
}));
vi.mock("./swarm/swarm-request", async (original) => ({
	...await original<typeof import("./swarm/swarm-request")>(),
	startSwarm: h.startSwarm,
}));

beforeEach(() => {
	h.gates.clear();
	h.asked.clear();
	h.cloudProjects = [];
	h.projectConfig = {};
	h.permissionModes = ["default", "auto"];
	h.navigate.mockReset();
	h.startSwarm.mockReset().mockResolvedValue({ status: "sent" });
	h.createSession.mockReset().mockResolvedValue({ session: { id: "cloud-session-1" } });
	h.get.mockReset().mockImplementation(async (path: string) => {
		if (path === "/api/v1/projects/{id}") return read("project", () => ({ data: { status: "ok", project: { id: "proj-1", config: h.projectConfig } } }));
		if (path === "/api/v1/agents/readiness") return read("agents", () => ({ data: { agents: [agentReadiness("codex", "Codex")] } }));
		if (path === "/api/v1/settings") return read("settings", () => ({ data: { defaultSessionMode: "chat", chatHarnesses: ["codex", "claude-code"] } }));
		if (path === "/api/v1/agents/chat/permission-modes") return read("permissions", () => ({ data: { agents: [{ agent: "codex", modes: h.permissionModes }], unavailable: [] } }));
		if (path.includes("/models")) return { data: { agent: "codex", selectionMode: "text", models: [], allowCustom: true, refreshRecommended: false } };
		return { data: {} };
	});
	h.post.mockReset().mockImplementation(async (path: string) => path === "/api/v1/orchestrators/delegate"
		? { data: { workerId: "worker-1" } }
		: { data: {} });
	useSwarmStore.setState({ requests: {}, busy: {}, looked: {}, sent: {}, discarded: {}, on: {}, workers: {} });
	window.localStorage.clear();
});

afterEach(() => {
	cleanup();
	vi.useRealTimers();
	useUiStore.setState({ newChatBackgroundStarts: [], globalToasts: [] });
	resetKeptTaskPreparationsForTests();
});

/** Holds one read until the test opens or fails it. */
function hold(name: Read): Gate {
	let open!: () => void;
	let fail!: () => void;
	const promise = new Promise<unknown>((resolve, reject) => {
		open = () => resolve(undefined);
		fail = () => reject(new Error(`${name} failed`));
	});
	promise.catch(() => undefined);
	const gate = { promise, open, fail };
	h.gates.set(name, gate);
	return gate;
}

const delegated = () => h.post.mock.calls
	.filter(([path]) => path === "/api/v1/orchestrators/delegate")
	.map(([, init]) => (init as { body: Record<string, unknown> }).body);

const box = () => screen.getByLabelText("Message the agent");

function renderPage(projectId = "proj-1", hostId?: string) {
	const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	render(
		<QueryClientProvider client={queryClient}>
			<TooltipProvider><NewChatPage projectId={projectId} hostId={hostId} /></TooltipProvider>
		</QueryClientProvider>,
	);
	return queryClient;
}

/** Types a brief and presses Enter once the held read has been asked for. */
async function enterWhileReading(name: Read) {
	await waitFor(() => expect(h.asked).toContain(name));
	await typeInLexicalEditor(box(), "Review the report");
	await act(async () => { fireEvent.keyDown(box(), { key: "Enter" }); });
}

const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 300)); });

const workerProject = { worker: { agent: "codex" } };

describe("Enter on New task while the page is still loading", () => {
	it.each([
		["the project", "project", workerProject],
		["the agent list", "agents", {}],
		["the settings", "settings", workerProject],
		["the permission check", "permissions", workerProject],
	] as const)("keeps the send while it reads %s, then starts the task once", async (_name, held, config) => {
		h.projectConfig = config;
		const gate = hold(held);
		renderPage();
		await enterWhileReading(held);
		// A second Enter adds nothing.
		await act(async () => { fireEvent.keyDown(box(), { key: "Enter" }); });
		await settle();
		expect(lexicalEditorText(box())).toBe("");
		expect(delegated()).toHaveLength(0);

		await act(async () => gate.open());

		await waitFor(() => expect(delegated()).toHaveLength(1));
		await settle();
		expect(delegated()).toHaveLength(1);
		expect(delegated()[0]).toMatchObject({ projectId: "proj-1", brief: "Review the report", agent: "codex" });
	});

	it("sends what the permission check found, never the approval it refuses", async () => {
		h.projectConfig = { worker: { agent: "codex", agentConfig: { permissions: "bypass-permissions" } } };
		h.permissionModes = ["default"];
		const gate = hold("permissions");
		renderPage();
		await enterWhileReading("permissions");

		await act(async () => gate.open());

		await waitFor(() => expect(delegated()).toHaveLength(1));
		expect(delegated()[0]).toMatchObject({ approvalMode: "default" });
	});

	it("gives the text back when the permission check it waited for fails", async () => {
		h.projectConfig = workerProject;
		const gate = hold("permissions");
		renderPage();
		await enterWhileReading("permissions");

		await act(async () => gate.fail());

		await waitFor(() => expect(lexicalEditorText(box())).toBe("Review the report"));
		expect(screen.getByText("Unable to start task")).toBeInTheDocument();
		expect(delegated()).toHaveLength(0);
	});

	it("gives the text back when the permission check takes over ten seconds", async () => {
		h.projectConfig = workerProject;
		hold("permissions");
		renderPage();
		await waitFor(() => expect(h.asked).toContain("permissions"));
		await typeInLexicalEditor(box(), "Review the report");
		vi.useFakeTimers();
		await act(async () => { fireEvent.keyDown(box(), { key: "Enter" }); });

		await act(async () => { await vi.advanceTimersByTimeAsync(9_900); });
		expect(lexicalEditorText(box())).toBe("");
		await act(async () => { await vi.advanceTimersByTimeAsync(200); });

		expect(lexicalEditorText(box())).toBe("Review the report");
		expect(screen.getByText("Unable to start task")).toBeInTheDocument();
		expect(delegated()).toHaveLength(0);
	});

	it.each([
		["the endpoint check", "endpoints", workerProject],
		["the agent connections", "connections", {}],
	] as const)("keeps a Cloud send while it reads %s, then starts it with what was found", async (_name, held, config) => {
		h.cloudProjects = [{ id: "cloud-1", displayName: "Cloud", repositoryUrl: "https://example.com/repo", defaultBranch: "main", config }];
		const gate = hold(held);
		renderPage("cloud-1");
		await enterWhileReading(held);
		await settle();
		expect(lexicalEditorText(box())).toBe("");
		expect(h.createSession).not.toHaveBeenCalled();

		await act(async () => gate.open());

		await waitFor(() => expect(h.createSession).toHaveBeenCalledOnce());
		expect(h.createSession.mock.calls[0]?.[1]).toMatchObject({
			prompt: "Review the report", harness: "codex", modelConnectionId: "endpoint-1", model: "private-model",
		});
	});

	it("gives the text back when the endpoint check it waited for fails", async () => {
		h.cloudProjects = [{ id: "cloud-1", displayName: "Cloud", repositoryUrl: "https://example.com/repo", defaultBranch: "main", config: workerProject }];
		const gate = hold("endpoints");
		renderPage("cloud-1");
		await enterWhileReading("endpoints");

		await act(async () => gate.fail());

		await waitFor(() => expect(lexicalEditorText(box())).toBe("Review the report"));
		expect(screen.getByText("Unable to start task")).toBeInTheDocument();
		expect(h.createSession).not.toHaveBeenCalled();
	});

	/** Lets `name` fail and the page take that in, before anything is sent. */
	async function failBeforeEnter(name: Read, gate: Gate) {
		await waitFor(() => expect(h.asked).toContain(name));
		await act(async () => gate.fail());
		await settle();
	}

	it("keeps a Cloud send when the endpoint check failed before Enter and settings are still loading", async () => {
		h.cloudProjects = [{ id: "cloud-1", displayName: "Cloud", repositoryUrl: "https://example.com/repo", defaultBranch: "main", config: workerProject }];
		const endpoints = hold("endpoints");
		const settings = hold("settings");
		renderPage("cloud-1");
		await failBeforeEnter("endpoints", endpoints);
		await enterWhileReading("settings");
		await settle();
		expect(lexicalEditorText(box())).toBe("");
		expect(h.createSession).not.toHaveBeenCalled();

		await act(async () => settings.open());

		await waitFor(() => expect(h.createSession).toHaveBeenCalledOnce());
		expect(h.createSession.mock.calls[0]?.[1]).toMatchObject({ prompt: "Review the report", harness: "codex" });
		expect(h.createSession.mock.calls[0]?.[1]).not.toHaveProperty("modelConnectionId");
	});

	// Only a project on another machine still waits for the agent list once the
	// permission check has run.
	async function enterAfterRemotePermissionCheckFailed() {
		h.projectConfig = workerProject;
		const permissions = hold("permissions");
		const agents = hold("agents");
		const queryClient = renderPage("proj-1", "host-2");
		await failBeforeEnter("permissions", permissions);
		await enterWhileReading("agents");
		await settle();
		expect(lexicalEditorText(box())).toBe("");
		expect(delegated()).toHaveLength(0);
		return { agents, queryClient };
	}

	it("keeps a send when the permission check failed before Enter and the agent list is still loading", async () => {
		const { agents } = await enterAfterRemotePermissionCheckFailed();

		await act(async () => agents.open());

		await waitFor(() => expect(delegated()).toHaveLength(1));
	});

	it("gives the text back when a check that had not failed at Enter fails during the wait", async () => {
		const { queryClient } = await enterAfterRemotePermissionCheckFailed();

		// The project's agent changes while the send waits, and that agent's check fails too.
		h.projectConfig = { worker: { agent: "claude-code" } };
		await act(async () => { await queryClient.invalidateQueries({ queryKey: ["project", "host-2", "proj-1"] }); });

		await waitFor(() => expect(lexicalEditorText(box())).toBe("Review the report"));
		expect(screen.getByText("Unable to start task")).toBeInTheDocument();
		expect(delegated()).toHaveLength(0);
	});

	it.each(["agents", "settings", "permissions"] as const)("starts a swarm, never a plain task, while %s is still loading", async (held) => {
		h.projectConfig = workerProject;
		const rows = [{ agent: "codex", task: "Check the totals" }];
		useSwarmStore.setState({ on: { "new-chat:local": true }, workers: { "new-chat:local": rows } });
		const gate = hold(held);
		renderPage();

		await enterWhileReading(held);
		await act(async () => gate.open());
		await settle();

		expect(h.startSwarm).toHaveBeenCalledOnce();
		expect(h.startSwarm.mock.calls[0]?.[0]).toMatchObject({ draftText: "Review the report", workers: rows });
		expect(delegated()).toHaveLength(0);
	});
});
