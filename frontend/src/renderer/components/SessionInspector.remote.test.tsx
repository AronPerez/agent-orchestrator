import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { connectHost, disconnectHost } from "../lib/host-clients";
import { sessionReviewsQueryKey } from "../lib/session-reviews";
import { useUiStore } from "../stores/ui-store";
import { agentReadiness } from "../test/agent-readiness-fixtures";
import type { WorkspaceSession } from "../types/workspace";
import { BotPanel } from "./bots/BotPanel";
import { TestBotOps } from "./bots/bot-ops.test-utils";
import { SessionInspector } from "./SessionInspector";
import { TooltipProvider } from "./ui/tooltip";

const { localGet, localPost, localPatch, localPut, navigateMock, remoteConnect } = vi.hoisted(() => ({
	localGet: vi.fn(), localPost: vi.fn(), localPatch: vi.fn(), localPut: vi.fn(), navigateMock: vi.fn(), remoteConnect: vi.fn(),
}));
vi.mock("../lib/api-client", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/api-client")>(),
	apiClient: { GET: localGet, POST: localPost, PATCH: localPatch, PUT: localPut },
	hasTrustedApiBaseUrl: () => true,
}));
vi.mock("../lib/bridge", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../lib/bridge")>();
	return { ...actual, aoBridge: { ...actual.aoBridge, remotes: { connect: remoteConnect, disconnect: vi.fn() } } };
});
vi.mock("../lib/telemetry", () => ({ captureRendererEvent: vi.fn() }));
vi.mock("@tanstack/react-router", async (importOriginal) => ({
	...await importOriginal<typeof import("@tanstack/react-router")>(),
	useNavigate: () => navigateMock,
}));
vi.mock("../hooks/useCloudCp", () => ({ useCloudCp: () => ({ ready: false, baseUrl: "", client: {} }) }));
vi.mock("../hooks/useProjectOverlaps", async (importOriginal) => ({
	...await importOriginal<typeof import("../hooks/useProjectOverlaps")>(),
	useProjectOverlaps: () => ({ data: undefined, isError: false }),
}));

function session(hostId: string): WorkspaceSession {
	return {
		id: "same-session", hostId, workspaceId: "same-project", workspaceName: "todo", title: "Fix todo",
		provider: "opencode", kind: "worker", status: "review_pending", mode: "chat",
		createdAt: "2026-09-28T00:00:00Z", updatedAt: "2026-09-28T00:00:00Z", autoReviewEnabled: false,
		autoInjectCI: true, autoInjectReview: true,
		prs: [{ url: "https://github.com/acme/todo/pull/7", number: 7, state: "open", ci: "passing", review: "none", mergeability: "mergeable", reviewComments: false, updatedAt: "2026-09-28T00:00:00Z" }],
	};
}

const initialRemoteHosts = useUiStore.getState().remoteHosts;

afterEach(async () => {
	await disconnectHost("box-a");
	await disconnectHost("box-b");
	useUiStore.setState({ remoteHosts: initialRemoteHosts });
	vi.unstubAllGlobals();
});

it("sends inspector policy and review mutations to the selected host with equal raw IDs", async () => {
	localGet.mockReset(); localPost.mockReset(); localPatch.mockReset(); localPut.mockReset();
	remoteConnect.mockImplementation(async (url: string) => url.includes("box-b")
		? { hostId: "box-b", label: "Box B", url, base: "http://127.0.0.1:4001" }
		: { hostId: "box-a", label: "Box A", url, base: "http://127.0.0.1:4000" });
	const mutations: string[] = [];
	vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
		const request = input instanceof Request ? input : new Request(input);
		const url = new URL(request.url);
		if (request.method !== "GET") mutations.push(`${request.method} ${url.origin}${url.pathname}`);
		if (url.pathname.endsWith("/reviews")) return Response.json({ reviewerHandleId: "", reviews: [{ prNumber: 7, prUrl: "https://github.com/acme/todo/pull/7", status: "needs_review", targetSha: "head", title: "PR 7" }], runs: [] });
		if (url.pathname.endsWith("/projects/same-project")) return Response.json({ project: { config: { reviewers: [{ harness: "opencode" }] } } });
		if (url.pathname.endsWith("/agents/readiness") || url.pathname.endsWith("/agents/readiness/ensure")) return Response.json({ agents: [agentReadiness("opencode")] });
		if (url.pathname.endsWith("/workspace/files")) return Response.json({ files: [] });
		if (url.pathname.endsWith("/pr")) return Response.json({ prs: [] });
		if (url.pathname.endsWith("/interface-transition")) return Response.json({ supported: false });
		return Response.json({});
	}));
	await connectHost("http://box-a:3001");
	await connectHost("http://box-b:3001");
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	client.setQueryData(sessionReviewsQueryKey("same-session"), "local-sentinel");
	const renderInspector = (hostId: string) => render(<QueryClientProvider client={client}>
		<TooltipProvider><SessionInspector hostId={hostId} session={session(hostId)} /></TooltipProvider>
	</QueryClientProvider>);

	const a = renderInspector("box-a");
	await userEvent.click(screen.getByRole("switch", { name: "Automatically fix CI failures" }));
	await waitFor(() => expect(mutations).toContain("PATCH http://127.0.0.1:4000/api/v1/sessions/same-session/auto-inject-ci"));
	a.unmount();
	const b = renderInspector("box-b");
	await userEvent.click(await screen.findByTestId("inspector-add-tab"));
	await userEvent.click(await screen.findByTestId("inspector-launcher-item-reviews"));
	await userEvent.click(await screen.findByRole("button", { name: "Review now" }));
	await waitFor(() => expect(mutations).toContain("POST http://127.0.0.1:4001/api/v1/sessions/same-session/reviews/trigger"));
	expect(mutations).not.toContain("PATCH http://127.0.0.1:4001/api/v1/sessions/same-session/auto-inject-ci");
	expect(client.getQueryData(sessionReviewsQueryKey("same-session"))).toBe("local-sentinel");
	expect(client.getQueryData(sessionReviewsQueryKey("same-session", "box-b"))).toBeDefined();
	expect(localGet.mock.calls.filter(([path]) => !["/api/v1/decisions/board", "/api/v1/projects", "/api/v1/sessions"].includes(path))).toEqual([]);
	expect(localPost).not.toHaveBeenCalled();
	expect(localPatch).not.toHaveBeenCalled();
	expect(localPut).not.toHaveBeenCalled();
	b.unmount();
	const exited = { ...session("box-a"), status: "exited" as const, activity: { state: "exited" as const, lastActivityAt: "2026-09-28T00:00:00Z" } };
	const resumeView = render(<QueryClientProvider client={client}>
		<TooltipProvider><SessionInspector hostId="box-a" session={exited} /></TooltipProvider>
	</QueryClientProvider>);
	await userEvent.click(await screen.findByRole("button", { name: "Resume agent" }));
	await waitFor(() => expect(mutations).toContain("POST http://127.0.0.1:4000/api/v1/sessions/same-session/resume-agent"));
	resumeView.unmount();
});

it.each([
	["box-a", "session page"],
	["box-b", "session page"],
	["box-b", "orchestrator panel"],
])("opens the matching question on %s from its %s with only the decision board read locally", async (hostId, surface) => {
	localGet.mockReset(); localPost.mockReset(); localPatch.mockReset(); localPut.mockReset(); navigateMock.mockReset();
	useUiStore.setState({ remoteHosts: true });
	const calls = ["h_here", "box-a", "box-b"].map((host) => ({
		id: `dec_${host}`, title: `Recipe export on ${host}?`, state: "needs_you", hostId: host,
		ownerSessionId: "same-session", raisedAt: "2026-12-20T16:00:00Z", retired: false,
	}));
	const projects = [{ id: "same-project", name: "Recipes", path: "/recipes" }];
	const sessions = [{ id: "same-session", projectId: "same-project", harness: "opencode", kind: "worker", status: "review_pending", mode: "chat", prs: [] }];
	localGet.mockImplementation(async (path: string) => ({ data: path === "/api/v1/decisions/board"
		? { calls, servingHostId: "h_here", needsYouCount: calls.length, doneSince: "2026-12-14T00:00:00Z" }
		: { projects, sessions } }));
	remoteConnect.mockImplementation(async (url: string) => url.includes("box-b")
		? { hostId: "box-b", label: "Box B", url, base: "http://127.0.0.1:4001" }
		: { hostId: "box-a", label: "Box A", url, base: "http://127.0.0.1:4000" });
	const remoteReads: string[] = [];
	vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
		const request = input instanceof Request ? input : new Request(input);
		const url = new URL(request.url);
		if (request.method === "GET") remoteReads.push(request.url);
		if (url.pathname === "/api/v1/projects") return Response.json({ projects });
		if (url.pathname === "/api/v1/sessions") return Response.json({ sessions });
		if (url.pathname.endsWith("/projects/same-project")) return Response.json({ project: { config: {} } });
		if (url.pathname.endsWith("/workspace/files")) return Response.json({ files: [] });
		if (url.pathname.endsWith("/interface-transition")) return Response.json({ supported: false });
		return Response.json({});
	}));
	await connectHost("http://box-a:3001");
	await connectHost("http://box-b:3001");
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	const current = { ...session(hostId), prs: [] };
	const bot = { id: "recipes", name: "Recipes", color: "blue", repos: [] };
	const view = render(<QueryClientProvider client={client}>
		<TooltipProvider>{surface === "orchestrator panel"
			? <TestBotOps bot={bot}><BotPanel bot={bot} home={current} hostId={hostId} /></TestBotOps>
			: <SessionInspector hostId={hostId} session={current} />}</TooltipProvider>
	</QueryClientProvider>);

	expect(await screen.findByText(`Recipe export on ${hostId}?`)).toBeInTheDocument();
	expect(screen.getAllByText(/^Recipe export on /)).toHaveLength(1);
	await userEvent.click(screen.getByRole("button", { name: "Open decision" }));
	expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: `dec_${hostId}` } });
	const remoteBase = hostId === "box-a" ? "http://127.0.0.1:4000" : "http://127.0.0.1:4001";
	expect(remoteReads).toContain(`${remoteBase}/api/v1/projects`);
	expect(remoteReads).toContain(`${remoteBase}/api/v1/sessions`);
	const localReads = localGet.mock.calls.map(([path]) => path);
	expect(localReads).toContain("/api/v1/decisions/board");
	expect(localReads.filter((path) => path !== "/api/v1/decisions/board")).toEqual([]);
	expect(localPost).not.toHaveBeenCalled();
	expect(localPatch).not.toHaveBeenCalled();
	expect(localPut).not.toHaveBeenCalled();
	view.unmount();
	client.clear();
});
