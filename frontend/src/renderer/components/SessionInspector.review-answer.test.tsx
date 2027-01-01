import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, expect, it, vi } from "vitest";
import { connectHost, disconnectHost } from "../lib/host-clients";
import { agentReadiness } from "../test/agent-readiness-fixtures";
import answers from "../test/review-start-answers.json";
import type { WorkspaceSession } from "../types/workspace";
import { SessionInspector } from "./SessionInspector";
import { TooltipProvider } from "./ui/tooltip";

const { remoteConnect } = vi.hoisted(() => ({ remoteConnect: vi.fn() }));
vi.mock("../lib/bridge", async (importOriginal) => {
	const actual = await importOriginal<typeof import("../lib/bridge")>();
	return { ...actual, aoBridge: { ...actual.aoBridge, remotes: { connect: remoteConnect, disconnect: vi.fn() } } };
});
vi.mock("../lib/telemetry", () => ({ captureRendererEvent: vi.fn() }));
vi.mock("@tanstack/react-router", async (importOriginal) => ({
	...await importOriginal<typeof import("@tanstack/react-router")>(),
	useNavigate: () => vi.fn(),
}));
vi.mock("../hooks/useCloudCp", () => ({ useCloudCp: () => ({ ready: false, baseUrl: "", client: {} }) }));
vi.mock("../hooks/useProjectOverlaps", async (importOriginal) => ({
	...await importOriginal<typeof import("../hooks/useProjectOverlaps")>(),
	useProjectOverlaps: () => ({ data: undefined, isError: false }),
}));

const prUrl = "https://github.com/acme/todo/pull/7";
const session: WorkspaceSession = {
	id: "todo-1", hostId: "box", workspaceId: "todo", workspaceName: "todo", title: "Fix todo",
	provider: "claude-code", kind: "worker", status: "review_pending", mode: "chat",
	createdAt: "2026-09-28T00:00:00Z", updatedAt: "2026-09-28T00:00:00Z", autoReviewEnabled: false,
	prs: [{ url: prUrl, number: 7, state: "open", ci: "passing", review: "none", mergeability: "mergeable", reviewComments: false, updatedAt: "2026-09-28T00:00:00Z" }],
};

afterEach(async () => {
	await disconnectHost("box");
	vi.unstubAllGlobals();
});

// The answers are the service's own: its test compares them with what a review
// request really got (backend/pkg/chatdriver/acp/review_start_answer_fork_test.go).
it.each(Object.entries(answers))("shows why a reviewer could not start: %s", async (_name, { status, ...answer }) => {
	remoteConnect.mockResolvedValue({ hostId: "box", label: "Box", url: "http://box:3001", base: "http://127.0.0.1:4000" });
	vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
		const request = input instanceof Request ? input : new Request(input);
		const { pathname } = new URL(request.url);
		if (request.method === "POST" && pathname.endsWith("/reviews/trigger")) return Response.json({ ...answer, requestId: "request-1" }, { status });
		if (pathname.endsWith("/reviews")) return Response.json({ reviewerHandleId: "", reviews: [{ prNumber: 7, prUrl, status: "needs_review", targetSha: "head", title: "PR 7" }], runs: [] });
		if (pathname.endsWith("/projects/todo")) return Response.json({ project: { config: { reviewers: [{ harness: "claude-code" }] } } });
		if (pathname.includes("/agents/readiness")) return Response.json({ agents: [agentReadiness("claude-code")] });
		if (pathname.endsWith("/workspace/files")) return Response.json({ files: [] });
		if (pathname.endsWith("/pr")) return Response.json({ prs: [] });
		if (pathname.endsWith("/interface-transition")) return Response.json({ supported: false });
		return Response.json({});
	}));
	await connectHost("http://box:3001");
	render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
		<TooltipProvider><SessionInspector hostId="box" session={session} /></TooltipProvider>
	</QueryClientProvider>);
	await userEvent.click(await screen.findByTestId("inspector-add-tab"));
	await userEvent.click(await screen.findByTestId("inspector-launcher-item-reviews"));
	await userEvent.click(await screen.findByRole("button", { name: "Review now" }));
	expect(await screen.findByText(answer.message)).toHaveAttribute("role", "alert");
});
