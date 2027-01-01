import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { peekSessionSearchReveal, resetSessionSearchReveals } from "../../lib/session-search-reveal";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import { TooltipProvider } from "../ui/tooltip";
import { createFeedService, feedEntry, feedSwarm, FEED_PATH } from "./swarm-feed-service.fixtures";
import type { Swarm } from "./swarm-record";

const { board, conversations: sessionConversations, fake, local, navigateMock } = vi.hoisted(() => ({
	board: { current: { isError: false, data: { calls: [] as unknown[], servingHostId: "h_here" } } },
	conversations: {} as Record<string, unknown>,
	fake: {} as { get: (path: string, query: { cursor?: string }, signal?: AbortSignal) => unknown; post: (...args: any[]) => unknown; conversation: object; conversationFail?: boolean },
	local: { current: [] as unknown[] },
	navigateMock: vi.fn(),
}));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigateMock }));
vi.mock("../../hooks/useDecisionInbox", () => ({ useDecisionBoard: () => board.current }));
vi.mock("../../hooks/useHostConnection", () => ({ useConnectedHosts: () => [] }));
vi.mock("../../hooks/useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ isSuccess: true, isError: false, data: local.current }),
	useRemoteHostWorkspacesQuery: () => ({ isSuccess: true, isError: false, data: [] }),
	useCachedRemoteWorkspaces: () => [],
}));
vi.mock("../../lib/host-clients", () => ({
	clientForSessionHost: () => ({
		GET: async (path: string, options: { params: { path: { sessionId: string }; query?: { cursor?: string } }; signal?: AbortSignal }) =>
			path === FEED_PATH ? fake.get(path, options.params.query!, options.signal) : fake.conversationFail ? { error: { code: "INTERNAL" } } : { data: sessionConversations[options.params.path.sessionId] ?? fake.conversation },
		POST: async (...args: any[]) => fake.post(...args),
	}),
}));

import { useConversationCommands } from "../../hooks/useConversation";
import { patchSwarmView, readSwarmView, resetSwarmViews, swarmViewKey } from "./swarm-feed";
import { SwarmPanel } from "./SwarmPanel";
import { REPLAY_STEP_MS } from "./SwarmReplay";
import { FEED_ANSWER_MS } from "./useSwarmFeed";

const service = createFeedService();
fake.get = (_path, query, signal) => service.get(query, signal);

const session = (id: string, overrides: Partial<WorkspaceSession> = {}) =>
	({ id, workspaceId: "storefront", title: id, provider: "codex", status: "working", activity: { state: "active", lastActivityAt: "2026-06-10T09:00:00Z" }, ...overrides }) as WorkspaceSession;
const load = (...ids: string[]) => {
	local.current = [{ id: "storefront", name: "Storefront", path: "/s", sessions: [session("orch", { kind: "orchestrator" }), ...ids.map((id) => session(id))] }] as WorkspaceSummary[];
};

function draw(children: ReactNode) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const tree = (node: ReactNode) => (
		<QueryClientProvider client={client}>
			<TooltipProvider>{node}</TooltipProvider>
		</QueryClientProvider>
	);
	const view = render(tree(children));
	return { ...view, client, redraw: (node: ReactNode) => view.rerender(tree(node)) };
}
const panel = (swarm: Swarm = feedSwarm(), props: Partial<Parameters<typeof SwarmPanel>[0]> = {}) =>
	draw(<SwarmPanel swarm={swarm} {...props} />);

const openTab = async (name: "Workers" | "Updates" | "Fleet") => userEvent.click(await screen.findByRole("tab", { name }));
const list = () => screen.getByRole("list", { name: "Swarm updates" });
const lines = () => within(list()).queryAllByRole("listitem");
const readAgain = (client: QueryClient) => act(() => client.invalidateQueries({ queryKey: ["swarm-feed"] }));
const clock = (minute: number) => new Intl.DateTimeFormat("en", { hour: "numeric", minute: "2-digit" }).format(new Date(feedEntry(minute).at));

beforeEach(() => {
	service.reset();
	board.current = { isError: false, data: { calls: [], servingHostId: "h_here" } };
	fake.conversation = { activities: [], turns: [] };
	fake.conversationFail = false;
	fake.post = () => ({ data: {} });
	resetSwarmViews();
	resetSessionSearchReveals();
	navigateMock.mockReset();
	load("w1", "w2");
});

const conversations = () => screen.getByRole("list", { name: "Conversations" });
const rows = () => within(conversations()).queryAllByRole("button");
const openConversation = async (name: RegExp) => userEvent.click(await screen.findByRole("button", { name }));
const back = () => screen.getByRole("button", { name: "Conversations" });
const orch = { sessionId: "orch", name: "Orchestrator" };
const filterWorker = { sessionId: "w1", name: "Size filter" };
const keyboardWorker = { sessionId: "w2", name: "Keyboard review" };

const waitingWorkerQuestion = () => {
	local.current = [{ id: "storefront", name: "Storefront", path: "/s", sessions: [session("orch", { kind: "orchestrator" }), session("w1", { status: "needs_input" }), session("w2")] }] as WorkspaceSummary[];
	fake.conversation = { turns: [{ id: "worker-turn" }], messages: [], activities: [{ id: "a1", requestId: "req-1", turnId: "worker-turn", activityKind: "user_input", status: "pending", summary: "Retry?", detail: { message: "Retry?", schema: { type: "object", required: ["question_0"], properties: { question_0: { type: "string", title: "Retry?", oneOf: [{ const: "yes", title: "Yes" }, { const: "no", title: "No" }] } } } } }] };
	service.write(feedEntry(1, { id: "question:a1", kind: "question", from: filterWorker, to: undefined, state: "pending", text: "Retry?" }));
};

const settleWorkerQuestion = (action: string, value?: string) => {
	const page = fake.conversation as { activities: { id: string; status: string; detail: Record<string, unknown> }[] };
	const activity = page.activities[0]!;
	fake.conversation = { ...page, activities: [{ ...activity, status: "resolved", detail: { ...activity.detail, action, ...(value ? { content: { question_0: value } } : {}) } }] };
};

describe("Swarm conversations", () => {
	it("answers a worker question inside its conversation through the existing resolver", async () => {
		waitingWorkerQuestion();
		let finish!: (value: { data: object }) => void;
		const post = vi.fn(() => new Promise<{ data: object }>((resolve) => { finish = resolve; }));
		fake.post = post;
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(within(list()).getByText("Sending…")).toBeVisible();
		expect(within(list()).queryByRole("button", { name: "Yes" })).not.toBeInTheDocument();
		act(() => finish({ data: {} }));
		await waitFor(() => expect(post).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/conversation/inputs/{requestId}/resolve", expect.objectContaining({ params: { path: { sessionId: "w1", requestId: "req-1" } }, body: { action: "accept", content: { question_0: "yes" } } })));
	});

	it("does not claim an answer when the question is no longer pending", async () => {
		waitingWorkerQuestion();
		fake.post = () => { settleWorkerQuestion("cancel"); return { error: { code: "CHAT_REQUEST_NOT_PENDING" } }; };
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByText("This question was withdrawn. No answer is needed.")).toBeVisible();
		expect(within(list()).queryByRole("button", { name: "Yes" })).not.toBeInTheDocument();
	});

	it("shows the recorded answer from another window, not the clicked choice", async () => {
		waitingWorkerQuestion();
		fake.post = () => { settleWorkerQuestion("accept", "no"); return { error: { code: "CHAT_REQUEST_NOT_PENDING" } }; };
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByText(/Answered · No/)).toBeVisible();
	});

	it("checks a lost reply without sending the answer twice", async () => {
		waitingWorkerQuestion();
		const post = vi.fn(() => { settleWorkerQuestion("accept", "yes"); return { error: {} }; });
		fake.post = post;
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		await userEvent.click(await within(list()).findByRole("button", { name: "Check status" }));
		expect(await within(list()).findByText(/Answered · Yes/)).toBeVisible();
		expect(post).toHaveBeenCalledTimes(1);
	});

	it("does not offer to resend an unconfirmed answer", async () => {
		waitingWorkerQuestion();
		fake.post = () => ({ error: {} });
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByRole("alert")).toHaveTextContent("We couldn’t confirm “Yes”");
		expect(within(list()).queryByRole("button", { name: "Yes" })).not.toBeInTheDocument();
		expect(within(list()).getByRole("button", { name: "Check status" })).toBeVisible();
	});

	it.each([
		["decline", "resolved", "Skipped"],
		["cancel", "failed", "This question was withdrawn. No answer is needed."],
	])("shows %s and %s for a stored question", async (action, state, outcome) => {
		waitingWorkerQuestion();
		settleWorkerQuestion(action);
		const page = fake.conversation as { activities: Record<string, unknown>[] };
		fake.conversation = { ...page, activities: [{ ...page.activities[0]!, status: state }] };
		service.write(feedEntry(1, { id: "question:a1", kind: "question", from: filterWorker, to: undefined, state, text: "Retry?" }));
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		expect(await within(list()).findByText(outcome)).toBeVisible();
		expect(within(list()).queryByText("Question · Answered")).not.toBeInTheDocument();
	});

	it.each([["decline", "resolved", "Skipped"], ["cancel", "failed", "This question was withdrawn. No answer is needed."]])("checks %s and %s after a late answer", async (action, state, outcome) => {
		waitingWorkerQuestion();
		fake.post = () => {
			settleWorkerQuestion(action);
			const page = fake.conversation as { activities: Record<string, unknown>[] };
			fake.conversation = { ...page, activities: [{ ...page.activities[0]!, status: state }] };
			return { error: { code: "CHAT_REQUEST_NOT_PENDING" } };
		};
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByText(outcome)).toBeVisible();
	});

	it("keeps an unloaded worker question reachable in its conversation", async () => {
		waitingWorkerQuestion();
		service.reset();
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		expect(await within(list()).findByRole("button", { name: "Yes" })).toBeVisible();
	});

	it.each([true, false])("shows optional question background without repeating the question: %s", async (hasContext) => {
		waitingWorkerQuestion();
		const page = fake.conversation as { activities: { detail: { schema: { properties: Record<string, Record<string, unknown>> } } }[] };
		const field = page.activities[0]!.detail.schema.properties.question_0!;
		if (hasContext) {
			field.description = "Retry?\n\nThe upload is safe to repeat.";
			field._meta = { _askUserQuestionContext: "The upload is safe to repeat." };
		}
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		const group = await within(list()).findByRole("group", { name: /Retry/ });
		if (hasContext) expect(within(group).getByText("The upload is safe to repeat.")).toBeVisible();
		else expect(group.querySelector("p")).toBeNull();
		expect(within(list()).getAllByText("Retry?")).toHaveLength(1);
	});

	it("keeps the orchestrator question reachable without a worker row", async () => {
		waitingWorkerQuestion();
		local.current = [{ id: "storefront", name: "Storefront", path: "/s", sessions: [session("orch", { kind: "orchestrator", status: "needs_input" }), session("w1"), session("w2")] }] as WorkspaceSummary[];
		const page = fake.conversation as { activities: { turnId: string }[]; turns: { id: string }[] };
		fake.conversation = { ...page, activities: [{ ...page.activities[0]!, turnId: "turn-1" }], turns: [{ id: "turn-1" }] };
		service.reset();
		panel();
		await openTab("Updates");
		await openConversation(/^Orchestrator, You/);
		expect(await within(list()).findByRole("button", { name: "Yes" })).toBeVisible();
	});

	it("does not guess when the stored-question read fails", async () => {
		waitingWorkerQuestion();
		fake.post = () => { fake.conversationFail = true; return { error: { code: "CHAT_REQUEST_NOT_PENDING" } }; };
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByRole("alert")).toHaveTextContent("We couldn’t confirm “Yes”");
		expect(within(list()).getByRole("button", { name: "Check status" })).toBeVisible();
	});

	it.each(["CHAT_REPLY_UNDELIVERED", "CHAT_REPLY_UNCONFIRMED"])("keeps %s unconfirmed even if the answer was recorded", async (code) => {
		waitingWorkerQuestion();
		const post = vi.fn(() => { settleWorkerQuestion("accept", "yes"); return { error: { code } }; });
		fake.post = post;
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		await userEvent.click(await within(list()).findByRole("button", { name: "Check status" }));
		await waitFor(() => expect(within(list()).getByRole("alert")).toHaveTextContent("We couldn’t confirm “Yes”"));
		expect(within(list()).queryByText(/Answered · Yes/)).not.toBeInTheDocument();
		expect(post).toHaveBeenCalledTimes(1);
	});

	it("allows a retry after a successful check says the lost answer is still pending", async () => {
		waitingWorkerQuestion();
		fake.post = () => ({ error: {} });
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		await userEvent.click(await within(list()).findByRole("button", { name: "Check status" }));
		expect(await within(list()).findByRole("button", { name: "Yes" })).toBeVisible();
	});

	it("leaves choices available after an explicit refusal", async () => {
		waitingWorkerQuestion();
		fake.post = () => ({ error: { code: "CHAT_DECISION_NOT_OFFERED" } });
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByRole("alert")).toHaveTextContent("The answer could not be sent.");
		expect(within(list()).getByRole("button", { name: "Yes" })).toBeVisible();
	});

	it("shows provider resolution as withdrawn", async () => {
		waitingWorkerQuestion();
		fake.post = () => {
			const page = fake.conversation as { activities: { detail: Record<string, unknown> }[] };
			fake.conversation = { ...page, activities: [{ ...page.activities[0]!, status: "resolved", detail: { ...page.activities[0]!.detail, resolvedBy: "provider" } }] };
			return { error: { code: "CHAT_REQUEST_NOT_PENDING" } };
		};
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByText("This question was withdrawn. No answer is needed.")).toBeVisible();
	});

	it("shows an answered record without inventing a choice", async () => {
		waitingWorkerQuestion();
		fake.post = () => { settleWorkerQuestion("accept"); return { error: { code: "CHAT_REQUEST_NOT_PENDING" } }; };
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByText("Question · Answered")).toBeVisible();
		expect(within(list()).queryByText(/Answered · Yes/)).not.toBeInTheDocument();
	});

	it("updates a question answered elsewhere while its conversation stays open", async () => {
		waitingWorkerQuestion();
		const { client, redraw } = panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		expect(await within(list()).findByRole("button", { name: "Yes" })).toBeVisible();
		settleWorkerQuestion("accept", "no");
		service.write(feedEntry(1, { id: "question:a1", kind: "question", from: filterWorker, to: undefined, state: "resolved", text: "Retry?" }));
		load("w1", "w2");
		redraw(<SwarmPanel swarm={feedSwarm()} />);
		await readAgain(client);
		expect(await within(list()).findByText(/Answered · No/, {}, { timeout: 7500 })).toBeVisible();
		expect(within(list()).queryByRole("button", { name: "Yes" })).not.toBeInTheDocument();
	});

	it("does not duplicate a waiting question when the feed later brings it", async () => {
		waitingWorkerQuestion();
		service.reset();
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(1));
		service.write(feedEntry(1, { id: "question:a1", kind: "question", from: filterWorker, to: undefined, state: "pending", text: "Retry?" }));
		await readAgain(client);
		expect(rows()).toHaveLength(1);
		await openConversation(/^Size filter, You/);
		expect(lines()).toHaveLength(1);
	});

	it("keeps the existing question card when the service has no feed", async () => {
		waitingWorkerQuestion();
		service.failure = { status: 501, code: "ROUTE_NOT_FOUND" };
		panel();
		expect(await screen.findByRole("button", { name: "Yes" })).toBeVisible();
		expect(screen.queryByRole("tab", { name: "Updates" })).not.toBeInTheDocument();
	});

	it("keeps an open decision link without a feed conversation and no question card", async () => {
		waitingWorkerQuestion();
		service.reset();
		board.current.data.calls = [{ id: "d1", title: "Which order?", state: "needs_you", hostId: "h_here", ownerSessionId: "w1", raisedAt: "2026-06-10T09:00:00Z" }];
		panel();
		const decision = await screen.findByRole("button", { name: "Open decision" });
		expect(decision).toHaveAccessibleDescription("Which order?");
		expect(screen.queryByRole("button", { name: "Yes" })).not.toBeInTheDocument();
		await userEvent.click(decision);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "d1" } });
	});

	it("opens a multi-choice question in the worker chat instead of sending from the panel", async () => {
		waitingWorkerQuestion();
		const page = fake.conversation as { activities: { detail: Record<string, unknown> }[] };
		fake.conversation = { ...page, activities: [{ ...page.activities[0]!, detail: { message: "Retry?", schema: { type: "object", required: ["question_0"], properties: { question_0: { type: "array", description: "Which tests?", items: { anyOf: [{ const: "unit", title: "Unit" }, { const: "browser", title: "Browser" }] } } } } } }] };
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		const entries = list();
		expect(within(entries).queryByRole("button", { name: "Unit" })).not.toBeInTheDocument();
		await userEvent.click(within(entries).getByRole("button", { name: /Retry\?/ }));
		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "storefront", sessionId: "w1" } });
	});

	it("keeps a not-pending response unconfirmed when the stored question is still pending", async () => {
		waitingWorkerQuestion();
		fake.post = () => ({ error: { code: "CHAT_REQUEST_NOT_PENDING" } });
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		expect(await within(list()).findByRole("alert")).toHaveTextContent("We couldn’t confirm “Yes”");
		expect(within(list()).queryByRole("button", { name: "Yes" })).not.toBeInTheDocument();
	});

	it("shows a withdrawal that arrives while the conversation is open", async () => {
		waitingWorkerQuestion();
		const { client } = panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		expect(await within(list()).findByRole("button", { name: "Yes" })).toBeVisible();
		settleWorkerQuestion("cancel");
		service.write(feedEntry(1, { id: "question:a1", kind: "question", from: filterWorker, to: undefined, state: "resolved", text: "Retry?" }));
		await act(() => Promise.all([client.invalidateQueries({ queryKey: ["swarm-session"] }), client.invalidateQueries({ queryKey: ["swarm-feed"] })]));
		expect(await within(list()).findByText("This question was withdrawn. No answer is needed.")).toBeVisible();
		expect(within(list()).queryByRole("button", { name: "Yes" })).not.toBeInTheDocument();
	});

	it("keeps an open unloaded question after it is answered until the real entry arrives", async () => {
		waitingWorkerQuestion();
		service.reset();
		fake.post = () => { settleWorkerQuestion("accept", "yes"); return { data: {} }; };
		const { client } = panel();
		await openTab("Updates");
		await openConversation(/^Size filter, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Yes" }));
		await waitFor(() => expect(within(list()).getByText(/Answered · Yes/)).toBeVisible());
		expect(within(list()).getByText("Retry?")).toBeVisible();
		service.write(feedEntry(1, { id: "question:a1", kind: "question", from: filterWorker, to: undefined, state: "resolved", text: "Retry?" }));
		await readAgain(client);
		expect(lines()).toHaveLength(1);
		expect(within(list()).getByText(/Answered · Yes/)).toBeVisible();
	});

	it("has one row for each pair, whichever way it was said, the newest first", async () => {
		service.write(
			feedEntry(1, { kind: "assignment", text: "Add the filter." }),
			feedEntry(2, { from: filterWorker, to: keyboardWorker, text: "Try it with Tab?" }),
			feedEntry(3, { from: keyboardWorker, to: filterWorker, text: "Tab works." }),
			feedEntry(4, { kind: "question", from: filterWorker, to: undefined, state: "resolved", text: "Which order?" }),
			feedEntry(5, { kind: "report", from: keyboardWorker, to: undefined, state: "done", text: "Checked." }),
			feedEntry(6, { kind: "report", from: filterWorker, to: orch, state: "done", text: "The filter is in." }),
		);
		panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(4));
		expect(rows().map((row) => row.getAttribute("aria-label"))).toEqual([
			`Size filter, Orchestrator, The filter is in., ${clock(6)}`,
			`Keyboard review · Reports, Checked., ${clock(5)}`,
			`Size filter, You, Which order?, ${clock(4)}`,
			`Keyboard review, Size filter, Tab works., ${clock(3)}`,
		]);
	});

	it("opens a pair's messages, oldest first, and comes back to its row with the button or Escape", async () => {
		service.write(
			feedEntry(1, { kind: "assignment", text: "Add the filter." }),
			feedEntry(2, { from: filterWorker, to: keyboardWorker, text: "Try it with Tab?" }),
			feedEntry(3, { from: keyboardWorker, to: filterWorker, text: "Tab works.", truncated: true }),
		);
		panel();
		await openTab("Updates");
		const pair = /^Keyboard review, Size filter/;
		(await screen.findByRole("button", { name: pair })).focus();
		await userEvent.keyboard("{Enter}");
		expect(back()).toHaveFocus();
		expect(screen.getByText("2 updates")).toBeInTheDocument();
		expect(lines().map((line) => line.textContent)).toEqual([`Size filterKeyboard reviewTry it with Tab?${clock(2)}Message`, `Keyboard reviewSize filterTab works.…${clock(3)}Message`]);

		await userEvent.keyboard("{Enter}");
		expect(screen.getByRole("button", { name: pair })).toHaveFocus();
		await userEvent.keyboard("{Enter}");
		screen.getByRole("region", { name: "Keyboard review, Size filter" }).focus();
		await userEvent.keyboard("{Escape}");
		expect(screen.getByRole("button", { name: pair })).toHaveFocus();
	});

	it("says what may be missing in both tabs, and opens nothing of a deleted session", async () => {
		load("w1");
		service.gaps = { deletedSessions: ["w2"], reportsMayBeMissing: false };
		service.write(feedEntry(1, { chat: { sessionId: "w2", sequence: 1 } }), feedEntry(2));
		panel();
		await openTab("Updates");
		expect(await screen.findByText("Earlier reports may be missing.")).toBeInTheDocument();
		await openConversation(/^Orchestrator, Size filter/);
		expect(within(lines()[0]!).queryByRole("button")).not.toBeInTheDocument();
		expect(within(lines()[1]!).getByRole("button")).toBeInTheDocument();

		await openTab("Fleet");
		// Nothing brings them back, so there is no Retry.
		expect(await screen.findByText("Some updates are missing.")).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
		// The deleted worker has no card.
		expect(screen.getAllByRole("treeitem").map((card) => card.getAttribute("aria-label"))).toEqual(["Orchestrator · Sent", "Size filter · Received"]);
	});

	it("names what each line of a pair is, and a kind from a newer service without a word", async () => {
		service.write(
			feedEntry(1, { kind: "assignment", text: "Add the filter." }),
			feedEntry(3, { kind: "report", from: filterWorker, to: orch, state: "done", text: "The filter is in.", truncated: true }),
			feedEntry(4, { kind: "nudge" as never, text: "A kind from a newer service." }),
		);
		panel();
		await openTab("Updates");
		await openConversation(/^Orchestrator, Size filter/);
		expect(lines().map((line) => line.textContent)).toEqual([
			`OrchestratorSize filterAdd the filter.${clock(1)}Task`,
			`Size filterOrchestratorThe filter is in.…${clock(3)}Finished`,
			`OrchestratorSize filterA kind from a newer service.${clock(4)}`,
		]);

	});

	it("needs you while a question waits, over New and older than the newest, until it is answered", async () => {
		const asked = { id: "question:q", kind: "question", from: filterWorker, to: undefined, chat: { sessionId: "w1", sequence: 2 } } as const;
		service.write(feedEntry(1));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(1));
		service.write(feedEntry(2, { ...asked, state: "pending", text: "Which order?" }), feedEntry(3, { ...asked, id: "question:r", state: "resolved", text: "Which colour?" }));
		await readAgain(client);
		await waitFor(() => expect(rows()).toHaveLength(2));
		expect(rows()[0]).toHaveAccessibleName(`Size filter, You, Needs you, Which colour?, ${clock(3)}`);
		expect(rows()[0]).toHaveTextContent("Needs you · Which colour?");

		service.write(feedEntry(2, { ...asked, state: "resolved", text: "Which order?" }));
		await readAgain(client);
		await waitFor(() => expect(rows()[0]).toHaveTextContent("New · Which colour?"));
	});

	it("marks as New what came since the last look, until its pair is opened, and nothing on the first look", async () => {
		const between = { from: filterWorker, to: keyboardWorker };
		service.write(feedEntry(1), feedEntry(2, between));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(2));
		expect(screen.queryByText("New")).not.toBeInTheDocument();

		await openTab("Workers");
		service.write(feedEntry(3, between), feedEntry(4, between));
		await readAgain(client);
		await openTab("Updates");
		await waitFor(() => expect(rows()[0]).toHaveTextContent("New · Line 4"));
		expect(rows()[1]).not.toHaveTextContent("New");

		await userEvent.click(rows()[0]!);
		expect(within(lines()[1]!).getByText("New")).toBeInTheDocument();
		expect(screen.getAllByText("New")).toHaveLength(1);
		await userEvent.click(back());
		expect(screen.queryByText("New")).not.toBeInTheDocument();
	});

	it("keeps an unread row and its New line across tabs after scrolling the list", async () => {
		service.write(feedEntry(1));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(1));
		const scroller = screen.getByTestId("swarm-conversations");
		scroller.scrollTop = 300;
		fireEvent.scroll(scroller);
		service.write(feedEntry(2));
		await readAgain(client);
		await waitFor(() => expect(rows()[0]).toHaveTextContent("New · Line 2"));
		await openTab("Workers");
		await openTab("Updates");
		expect(rows()[0]).toHaveTextContent("New · Line 2");
		await openConversation(/^Orchestrator, Size filter/);
		expect(within(lines()[1]!).getByText("New")).toBeVisible();
	});

	it("keeps the New line before the first of three unread messages across tabs", async () => {
		service.write(feedEntry(1));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(1));
		service.write(feedEntry(2), feedEntry(3), feedEntry(4));
		await readAgain(client);
		await waitFor(() => expect(rows()[0]).toHaveTextContent("New · Line 4"));
		await openTab("Workers");
		await openTab("Updates");
		expect(rows()[0]).toHaveTextContent("New · Line 4");
		await openConversation(/^Orchestrator, Size filter/);
		expect(within(lines()[1]!).getByText("New")).toBeVisible();
		expect(screen.getAllByText("New")).toHaveLength(1);
	});

	it("keeps a read conversation read after returning and changing tabs", async () => {
		service.write(feedEntry(1));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(1));
		service.write(feedEntry(2));
		await readAgain(client);
		await waitFor(() => expect(rows()[0]).toHaveTextContent("New · Line 2"));
		await openConversation(/^Orchestrator, Size filter/);
		await userEvent.click(back());
		await openTab("Workers");
		await openTab("Updates");
		expect(rows()[0]).not.toHaveTextContent("New");
	});

	it("sets the first seen line in a worker filter, keeping later other pairs new", async () => {
		service.write(feedEntry(1));
		const value = feedSwarm();
		patchSwarmView(swarmViewKey(undefined, value.id), { tab: "updates", filter: "w1" });
		const { client } = panel(value);
		await waitFor(() => expect(rows()).toHaveLength(1));
		service.write(feedEntry(2, { to: keyboardWorker }));
		await readAgain(client);
		await userEvent.click(screen.getByRole("button", { name: "All updates" }));
		await waitFor(() => expect(rows()).toHaveLength(2));
		expect(rows()[0]).toHaveTextContent("New · Line 2");
	});

	it("keeps missed updates New when a retry succeeds after the swarm finishes", async () => {
		service.write(feedEntry(1));
		const value = feedSwarm();
		const { client, redraw } = panel(value);
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(1));
		service.failure = { status: 500, code: "INTERNAL" };
		await readAgain(client);
		expect(await screen.findByRole("alert")).toBeVisible();
		redraw(<SwarmPanel swarm={{ ...value, state: "done", result: "Finished.", endedAt: "2026-06-10T09:30:00Z" }} />);
		service.write(feedEntry(2));
		service.failure = undefined;
		await userEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
		await waitFor(() => expect(rows().some((row) => row.textContent?.includes("New · Line 2"))).toBe(true));
		await openTab("Workers");
		await openTab("Updates");
		expect(rows().some((row) => row.textContent?.includes("New · Line 2"))).toBe(true);
	});

	it("counts a look at an empty list", async () => {
		const { client } = panel();
		await openTab("Updates");
		expect(await screen.findByText("No updates yet")).toBeInTheDocument();
		await openTab("Workers");
		service.write(feedEntry(1));
		await readAgain(client);
		await openTab("Updates");
		await waitFor(() => expect(rows()[0]).toHaveTextContent("New · Line 1"));
	});

	it("keeps the keyboard on its row when another pair speaks up", async () => {
		service.write(feedEntry(1, { to: keyboardWorker }), feedEntry(2));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(2));
		const row = rows()[0]!;
		row.focus();
		service.write(feedEntry(3, { to: keyboardWorker }));
		await readAgain(client);
		await waitFor(() => expect(rows()[1]).toBe(row));
		expect(row).toHaveFocus();
	});

	it("puts a line of an open pair at its end, and leaves someone who scrolled up where they are", async () => {
		service.write(feedEntry(1), feedEntry(2));
		const { client } = panel();
		await openTab("Updates");
		await openConversation(/^Orchestrator, Size filter/);
		const scroller = screen.getByTestId("swarm-updates");
		let height = 600;
		Object.defineProperties(scroller, {
			scrollHeight: { configurable: true, get: () => height },
			clientHeight: { configurable: true, get: () => 200 },
		});
		scroller.scrollTop = 100;
		fireEvent.scroll(scroller);

		height = 700;
		service.write(feedEntry(3), feedEntry(4, { to: keyboardWorker }));
		await readAgain(client);
		await waitFor(() => expect(lines()).toHaveLength(3));
		expect(scroller.scrollTop).toBe(100);
		// Only what was said in this pair.
		await userEvent.click(screen.getByRole("button", { name: "1 new update" }));
		expect(scroller.scrollTop).toBe(700);
		expect(screen.queryByRole("button", { name: "1 new update" })).not.toBeInTheDocument();
	});

	it("opens a message's place in its chat, and a report's sender or a waiting question's chat with no row", async () => {
		service.write(
			feedEntry(1, { id: "message:row-7", chat: { sessionId: "w1", sequence: 7 } }),
			feedEntry(2, { id: "report:r", kind: "report", from: keyboardWorker, chat: undefined, text: "Halfway.", to: orch }),
			feedEntry(3, { id: "question:q", kind: "question", from: { sessionId: "w3", name: "Docs pass" }, to: undefined, state: "pending", chat: { sessionId: "w3", sequence: 3 }, text: "Run the tests?" }),
		);
		load("w1", "w2", "w3");
		panel(feedSwarm({ workers: [...feedSwarm().workers, { sessionId: "w3", name: "Docs pass", agent: "codex", state: "working" }] }));
		await openTab("Updates");

		await openConversation(/^Orchestrator, Size filter/);
		await userEvent.click(within(list()).getByRole("button", { name: /Line 1/ }));
		expect(peekSessionSearchReveal("w1")).toEqual({ messageId: "row-7", text: "" });
		expect(navigateMock).toHaveBeenLastCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "storefront", sessionId: "w1" } });
		await userEvent.click(back());

		await openConversation(/^Keyboard review, Orchestrator/);
		within(list()).getByRole("button", { name: /Halfway/ }).focus();
		await userEvent.keyboard("{Enter}");
		// No row, but the chat comes forward over a file or shell left open there.
		expect(peekSessionSearchReveal("w2")).toEqual({ messageId: "", text: "" });
		await userEvent.click(back());

		await openConversation(/^Docs pass, You, Needs you/);
		await userEvent.click(within(list()).getByRole("button", { name: /Run the tests/ }));
		expect(peekSessionSearchReveal("w3")).toEqual({ messageId: "", text: "" });
	});

	it("keeps the result visible with one retry alert when the first feed read fails", async () => {
		service.failure = { status: 500, code: "INTERNAL" };
		service.write(feedEntry(1));
		panel(feedSwarm({ state: "done", result: "Both are in.", endedAt: "2026-06-10T09:30:00Z" }));
		await openTab("Updates");
		expect(await screen.findByRole("alert")).toBeVisible();
		expect(screen.getAllByRole("alert")).toHaveLength(1);
		expect(rows()).toHaveLength(1);
		await openConversation(/^Orchestrator · Reports/);
		expect(screen.getAllByRole("alert")).toHaveLength(1);
		await userEvent.click(back());
		service.failure = undefined;
		await userEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
		await waitFor(() => expect(rows()).toHaveLength(2));
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("keeps the result visible while the first feed read is loading", async () => {
		service.silent = () => true;
		panel(feedSwarm({ state: "done", result: "Both are in.", endedAt: "2026-06-10T09:30:00Z" }));
		await openTab("Updates");
		expect(screen.getByText("Loading updates")).toBeVisible();
		expect(rows()).toHaveLength(1);
		await openConversation(/^Orchestrator · Reports/);
		expect(screen.getByText("Loading updates")).toBeVisible();
		expect(readSwarmView(swarmViewKey(undefined, "sw1")).read).toBeUndefined();
		service.silent = undefined;
		act(() => service.waiting.forEach(({ answer }) => answer()));
		await waitFor(() => expect(Object.keys(readSwarmView(swarmViewKey(undefined, "sw1")).read ?? {})).toHaveLength(1));
	});

	it("shows loading and retry for a worker filter with no matching rows", async () => {
		const value = feedSwarm({ state: "done", result: "Both are in.", endedAt: "2026-06-10T09:30:00Z" });
		patchSwarmView(swarmViewKey(undefined, value.id), { filter: "w1" });
		service.silent = () => true;
		panel(value);
		await openTab("Updates");
		expect(screen.getByText("Loading updates")).toBeVisible();
		service.failure = { status: 500, code: "INTERNAL" };
		service.silent = undefined;
		act(() => service.waiting.forEach(({ answer }) => answer()));
		expect(await screen.findByRole("alert")).toBeVisible();
		expect(screen.getAllByRole("alert")).toHaveLength(1);
		service.failure = undefined;
		service.write(feedEntry(1));
		await userEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
		await waitFor(() => expect(rows()).toHaveLength(1));
	});

	it("does not mark unseen history as seen when the first read fails", async () => {
		const value = feedSwarm({ state: "done", result: "Both are in.", endedAt: "2026-06-10T09:30:00Z" });
		patchSwarmView(swarmViewKey(undefined, value.id), { seen: { at: feedEntry(0).at, id: feedEntry(0).id } });
		service.failure = { status: 500, code: "INTERNAL" };
		service.write(feedEntry(1));
		const first = panel(value);
		await openTab("Updates");
		await screen.findByRole("alert");
		first.unmount();
		service.failure = undefined;
		panel(value);
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(2));
		expect(rows().find((row) => row.textContent?.includes("Line 1"))).toHaveTextContent("New");
	});

	it("ends a finished swarm with its result, which opens it", async () => {
		const onViewResult = vi.fn();
		service.write(feedEntry(1));
		panel(feedSwarm({ state: "done", result: "Both are in.", endedAt: "2026-06-10T09:30:00Z" }), { onViewResult });
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(2));
		await userEvent.click(rows()[0]!);
		expect(lines()[0]).toHaveTextContent("Result");
		await userEvent.click(within(list()).getByRole("button", { name: /Both are in\./ }));
		expect(onViewResult).toHaveBeenCalled();
	});

	it("draws a sent message without its sender's tag, as the chat does, here and in Fleet", async () => {
		const between = { from: filterWorker, to: keyboardWorker };
		service.write(feedEntry(1, { ...between, text: "[from w9] Not the sender's tag." }), feedEntry(2, { ...between, text: "[from w1] Please number the steps" }));
		panel();
		await openTab("Updates");
		await openConversation(/^Size filter, Keyboard review, Please number the steps/);
		expect(lines()[0]).toHaveTextContent("[from w9] Not the sender's tag.");
		expect(lines()[1]).toHaveTextContent("Please number the steps");
		expect(lines()[1]).not.toHaveTextContent("[from w1]");

		await openTab("Fleet");
		expect(await screen.findByText("Please number the steps")).toBeInTheDocument();
	});

	it("says earlier reports may be missing in both tabs, and keeps a deleted session's name but opens nothing of it", async () => {
		load("w1");
		service.gaps = { deletedSessions: ["w2"], reportsMayBeMissing: false };
		service.write(feedEntry(1, { from: keyboardWorker, to: filterWorker, chat: { sessionId: "w2", sequence: 1 } }), feedEntry(2, { from: keyboardWorker, to: filterWorker }));
		panel();
		await openTab("Updates");
		expect(await screen.findByText("Earlier reports may be missing.")).toBeInTheDocument();
		await openConversation(/^Keyboard review, Size filter/);
		expect(within(lines()[0]!).queryByRole("button")).not.toBeInTheDocument();
		expect(within(lines()[1]!).getByRole("button")).toBeInTheDocument();

		await openTab("Fleet");
		expect(await screen.findByText("Some updates are missing.")).toBeInTheDocument();
		// The deleted worker has no box.
		const fleet = screen.getByRole("tabpanel", { name: "Fleet" });
		expect(within(fleet).queryByRole("treeitem", { name: /^Keyboard review/ })).not.toBeInTheDocument();
		expect(within(fleet).getByRole("treeitem", { name: /^Size filter/ })).toBeInTheDocument();
	});
});

describe("Swarm conversations of one worker", () => {
	afterEach(() => vi.useRealTimers());

	it("opens from its row in Workers, names it, and keeps it through an open pair until all are shown", async () => {
		service.write(feedEntry(1), feedEntry(2, { to: keyboardWorker }), feedEntry(3, { from: filterWorker, to: keyboardWorker }));
		panel();
		await userEvent.click(await screen.findByRole("button", { name: /Keyboard review/ }));
		expect(navigateMock).not.toHaveBeenCalled();
		expect(screen.getByRole("tab", { name: "Updates" })).toHaveAttribute("aria-selected", "true");
		expect(screen.getByRole("button", { name: "All updates" })).toHaveFocus();
		await waitFor(() => expect(rows()).toHaveLength(2));
		expect(screen.getByText("Keyboard review", { selector: "span:not(li *)" })).toBeInTheDocument();
		expect(screen.queryByRole("combobox")).not.toBeInTheDocument();

		await userEvent.click(rows()[0]!);
		await userEvent.click(back());
		expect(rows()).toHaveLength(2);
		await userEvent.click(screen.getByRole("button", { name: "All updates" }));
		expect(rows()).toHaveLength(3);
	});

	it("says so where it has no messages", async () => {
		service.write(feedEntry(1));
		panel();
		await userEvent.click(await screen.findByRole("button", { name: /Keyboard review/ }));
		expect(await screen.findByText("No matching updates")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Show all workers" }));
		expect(rows()).toHaveLength(1);
	});

	it("is gone once another swarm was shown", async () => {
		service.write(feedEntry(1), feedEntry(2, { to: keyboardWorker }));
		const { redraw } = panel();
		await userEvent.click(await screen.findByRole("button", { name: /Keyboard review/ }));
		await waitFor(() => expect(rows()).toHaveLength(1));
		redraw(<SwarmPanel swarm={feedSwarm({ id: "sw2" })} />);
		await screen.findByRole("tab", { name: "Workers", selected: true });
		redraw(<SwarmPanel swarm={feedSwarm()} />);
		await waitFor(() => expect(rows()).toHaveLength(2));
	});

	it.each(["failure", "timeout"] as const)("keeps conversations usable and retries when an older page stops by %s", async (why) => {
		vi.useFakeTimers();
		service.pageSize = 2;
		service.write(feedEntry(1), feedEntry(2), feedEntry(3));
		service.silent = (cursor) => Boolean(cursor);
		patchSwarmView(swarmViewKey(undefined, "sw1"), { tab: "updates" });
		panel();
		await act(() => vi.advanceTimersByTimeAsync(1));
		expect(rows()).toHaveLength(1);
		if (why === "failure") {
			service.failure = { status: 500, code: "INTERNAL" };
			act(() => service.waiting[0]!.answer());
			await act(() => vi.advanceTimersByTimeAsync(1));
		} else {
			await act(() => vi.advanceTimersByTimeAsync(FEED_ANSWER_MS));
		}
		expect(screen.getByRole("alert")).toHaveTextContent("Earlier updates stopped loading.");
		expect(rows()).toHaveLength(1);
		expect(screen.queryByText("Loading earlier updates")).not.toBeInTheDocument();
		service.failure = undefined;
		service.silent = undefined;
		fireEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
		await act(() => vi.advanceTimersByTimeAsync(1));
		expect(service.reads.filter(Boolean)).toEqual(["message:m2", "message:m2"]);
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		expect(rows()).toHaveLength(1);
	});

	it("opens the chat on a service without the feed", async () => {
		service.failure = { status: 404, code: "ROUTE_NOT_FOUND" };
		panel();
		await waitFor(() => expect(screen.queryByRole("tab")).not.toBeInTheDocument());
		await userEvent.click(screen.getByRole("button", { name: /Keyboard review/ }));
		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "storefront", sessionId: "w2" } });
	});
});

describe("a swarm's question once it is answered", () => {
	const ask = (state: string) => feedEntry(1, { id: "question:q", kind: "question", from: filterWorker, to: undefined, state, text: "Which order?" });
	const ended = { state: "done", endedAt: "2026-06-10T09:30:00Z" } as const;
	/** The chat beside the panel, where the worker's question can be answered too. */
	function WorkerChat() {
		const { resolveInput, resolve } = useConversationCommands("w1");
		return (
			<>
				<button type="button" onClick={() => void resolveInput("req-1", "accept", { order: "Newest" }).catch(() => {})}>answer in chat</button>
				<button type="button" onClick={() => void resolve("req-1", "allow-once")}>allow in chat</button>
			</>
		);
	}
	const drawBoth = async (overrides: Partial<Swarm>) => {
		service.write(ask("pending"));
		const view = draw(<><SwarmPanel swarm={feedSwarm(overrides)} /><WorkerChat /></>);
		await openTab("Updates");
		await waitFor(() => expect(rows()[0]).toHaveTextContent("Needs you"));
		await waitFor(() => expect(view.client.isFetching()).toBe(0));
		return view;
	};

	it.each([
		["a running swarm", "answer in chat", {}],
		["a running swarm", "allow in chat", {}],
		["an ended swarm", "answer in chat", ended],
	] as const)("no longer needs you at once, in %s with %s", async (_swarm, button, overrides) => {
		await drawBoth(overrides);
		fake.post = () => {
			service.write(ask("resolved"));
			return { data: {} };
		};
		const before = service.reads.length;
		await userEvent.click(screen.getByRole("button", { name: button }));
		// Sooner than the next turn of the clock, which an ended swarm does not have.
		await waitFor(() => expect(rows()[0]).not.toHaveTextContent("Needs you"));
		expect(service.reads).toHaveLength(before + 1);
	});

	it.each([["a running swarm", {}], ["an ended swarm", ended]] as const)("still needs you when the answer fails, in %s", async (_swarm, overrides) => {
		const { client } = await drawBoth(overrides);
		fake.post = () => ({ error: { code: "INTERNAL" } });
		const before = service.reads.length;
		await userEvent.click(screen.getByRole("button", { name: "answer in chat" }));
		await waitFor(() => expect(client.isMutating()).toBe(0));
		expect(rows()[0]).toHaveTextContent("Needs you");
		expect(service.reads).toHaveLength(before);
	});

	it("no longer needs you at once when it is answered inside its conversation", async () => {
		local.current = [{ id: "storefront", name: "Storefront", path: "/s", sessions: [session("orch", { kind: "orchestrator", status: "needs_input" }), session("w1")] }] as WorkspaceSummary[];
		fake.conversation = {
			turns: [{ id: "turn-1" }],
			messages: [],
			activities: [{ id: "a1", requestId: "req-1", turnId: "turn-1", activityKind: "user_input", status: "pending", summary: "Question", detail: { message: "Which order?", schema: { type: "object", required: ["question_0"], properties: { question_0: { type: "string", title: "Order", oneOf: [{ const: "Newest", title: "Newest" }] } } } } }],
		};
		service.write({ ...ask("pending"), id: "question:a1", from: orch });
		panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()[0]).toHaveTextContent("Needs you"));
		fake.post = () => {
			service.write({ ...ask("resolved"), id: "question:a1", from: orch });
			return { data: {} };
		};
		await openConversation(/^Orchestrator, You/);
		await userEvent.click(await within(list()).findByRole("button", { name: "Newest" }));
		await userEvent.click(back());
		await waitFor(() => expect(rows()[0]).not.toHaveTextContent("Needs you"));
	});
});

describe("Swarm conversations while reading", () => {
	const serve = fake.get;
	afterEach(() => {
		fake.get = serve;
	});

	it("says it loads, and then that there is nothing yet", async () => {
		let answer = () => {};
		const answered = new Promise<void>((resolve) => (answer = resolve));
		fake.get = (path, query) => answered.then(() => serve(path, query));
		panel();
		await openTab("Updates");
		expect(screen.getByText("Loading updates")).toBeInTheDocument();
		act(() => answer());
		expect(await screen.findByText("The first message will appear here when a worker checks in.")).toBeInTheDocument();
		expect(screen.queryByText("Loading updates")).not.toBeInTheDocument();
	});

	it("shows a failed read with a way to try again, and keeps what was read when a later one fails", async () => {
		service.failure = { status: 500, code: "INTERNAL" };
		const { client } = panel();
		await openTab("Updates");
		expect(await screen.findByRole("alert")).toHaveTextContent("Couldn’t load updates");

		service.failure = undefined;
		service.write(feedEntry(1));
		await userEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
		await waitFor(() => expect(rows()).toHaveLength(1));
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();

		service.failure = { status: 500, code: "INTERNAL" };
		await readAgain(client);
		expect(within(await screen.findByRole("alert")).getByRole("button", { name: "Retry" })).toBeInTheDocument();
		expect(rows()).toHaveLength(1);
	});

	it("shows the first page at once and adds the older ones, each read once, without claiming an end before", async () => {
		const turns: (() => void)[] = [];
		service.pageSize = 2;
		service.write(feedEntry(1, { to: keyboardWorker }), feedEntry(2), feedEntry(3), feedEntry(4), feedEntry(5));
		fake.get = (path, query) => (query.cursor ? new Promise<void>((resolve) => turns.push(resolve)).then(() => serve(path, query)) : serve(path, query));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(rows()).toHaveLength(1));
		expect(screen.getByText("Loading earlier updates")).toBeInTheDocument();
		// Not found so far, but not missing either.
		await openTab("Workers");
		await userEvent.click(screen.getByRole("button", { name: /Keyboard review/ }));
		expect(screen.getByText("Loading earlier updates")).toBeInTheDocument();
		expect(screen.queryByText("No matching updates")).not.toBeInTheDocument();

		await waitFor(() => expect(turns).toHaveLength(1));
		act(() => turns[0]!());
		await waitFor(() => expect(turns).toHaveLength(2));
		act(() => turns[1]!());
		await waitFor(() => expect(rows()).toHaveLength(1));
		expect(rows()[0]).toHaveAccessibleName(/^Orchestrator, Keyboard review/);
		expect(screen.queryByText("Loading earlier updates")).not.toBeInTheDocument();

		const before = service.reads.length;
		await readAgain(client);
		expect(service.reads.slice(before)).toEqual([undefined]);
	});

	it("reads no older page for the Workers tab alone", async () => {
		service.pageSize = 2;
		service.write(feedEntry(1), feedEntry(2), feedEntry(3));
		const { client } = panel();
		await waitFor(() => expect(service.reads).toHaveLength(1));
		await waitFor(() => expect(client.isFetching() + client.isMutating()).toBe(0));
		expect(service.reads).toEqual([undefined]);
	});
});

describe("Swarm replay", () => {
	const five = () => {
		service.pageSize = 2;
		service.write(...[1, 2, 3, 4, 5].map((minute) => feedEntry(minute)));
	};
	const step = (text: string) => screen.findByText(text);

	afterEach(() => vi.useRealTimers());

	it("counts over every page and steps with the keyboard", async () => {
		five();
		panel();
		(await screen.findByRole("tab", { name: "Workers" })).focus();
		await userEvent.keyboard("{ArrowRight}{ArrowRight}");
		expect(await step(`5 / 5 · Message · ${clock(5)}`)).toBeInTheDocument();
		expect(screen.getByRole("slider", { name: "Replay position" })).toHaveAttribute("aria-valuetext", `5 of 5, ${clock(5)}`);
		expect(screen.getByRole("button", { name: "Live" })).toHaveAttribute("aria-pressed", "true");
		expect(screen.getByRole("button", { name: "Next update" })).toBeDisabled();

		screen.getByRole("button", { name: "Previous update" }).focus();
		await userEvent.keyboard("{Enter}");
		expect(await step(`4 / 5 · Message · ${clock(4)}`)).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Live" })).toHaveAttribute("aria-pressed", "false");

		fireEvent.change(screen.getByRole("slider"), { target: { value: "1" } });
		expect(await step(`2 / 5 · Message · ${clock(2)}`)).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Live" }));
		expect(await step(`5 / 5 · Message · ${clock(5)}`)).toBeInTheDocument();
	});

	it("holds its step as new entries arrive, unless it follows the newest", async () => {
		service.write(feedEntry(1), feedEntry(2));
		const { client } = panel();
		await openTab("Fleet");
		await userEvent.click(await screen.findByRole("button", { name: "Previous update" }));
		service.write(feedEntry(3));
		await readAgain(client);
		expect(await step(`1 / 3 · Message · ${clock(1)}`)).toBeInTheDocument();

		await userEvent.click(screen.getByRole("button", { name: "Live" }));
		service.write(feedEntry(4));
		await readAgain(client);
		expect(await step(`4 / 4 · Message · ${clock(4)}`)).toBeInTheDocument();
	});

	it("plays from the start to the end and stops there", async () => {
		service.write(feedEntry(1), feedEntry(2), feedEntry(3));
		const { redraw } = panel();
		await openTab("Fleet");
		await step(`3 / 3 · Message · ${clock(3)}`);
		vi.useFakeTimers();

		fireEvent.click(screen.getByRole("button", { name: "Play replay" }));
		expect(screen.getByText(`1 / 3 · Message · ${clock(1)}`)).toBeInTheDocument();
		// A redraw part way through does not start the step over.
		act(() => void vi.advanceTimersByTime(REPLAY_STEP_MS - 100));
		redraw(<SwarmPanel swarm={feedSwarm()} />);
		act(() => void vi.advanceTimersByTime(100));
		expect(screen.getByText(`2 / 3 · Message · ${clock(2)}`)).toBeInTheDocument();
		act(() => void vi.advanceTimersByTime(REPLAY_STEP_MS));
		expect(screen.getByText(`3 / 3 · Message · ${clock(3)}`)).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Play replay" })).toBeInTheDocument();
	});

	describe("while its history loads", () => {
		const pass = async (ms = 0) => {
			await act(() => vi.advanceTimersByTimeAsync(ms));
			await act(() => vi.advanceTimersByTimeAsync(1));
		};
		/** Fleet already open on a swarm, whose older pages answer only when told to. */
		const openFleet = async (swarm?: Swarm) => {
			vi.useFakeTimers();
			patchSwarmView(swarmViewKey(undefined, "sw1"), { tab: "fleet" });
			const view = panel(swarm);
			await pass();
			return view;
		};
		const older = (cursor?: string) => cursor !== undefined;
		const answer = async () => {
			service.waiting.at(-1)!.answer();
			await pass();
		};
		const at = (current: number, total: number, minute: number) => screen.getByText(`${current} / ${total} · Message · ${clock(minute)}`);
		const retry = () => screen.getByRole("button", { name: "Retry" });

		it("says so before the first page", async () => {
			vi.useFakeTimers();
			service.silent = () => true;
			patchSwarmView(swarmViewKey(undefined, "sw1"), { tab: "fleet" });
			draw(<SwarmPanel swarm={feedSwarm()} />);
			await pass();
			expect(screen.getByText("Loading updates")).toBeInTheDocument();
		});

		it("plays what it has from the first page on, and keeps the step picked as older pages arrive", async () => {
			five();
			service.silent = older;
			await openFleet();
			expect(at(2, 2, 5)).toBeInTheDocument();
			expect(screen.getByText("Loading earlier updates · 2 loaded")).toBeInTheDocument();

			fireEvent.click(screen.getByRole("button", { name: "Previous update" }));
			expect(at(1, 2, 4)).toBeInTheDocument();
			await answer();
			expect(at(3, 4, 4)).toBeInTheDocument();
			expect(screen.getByText("Loading earlier updates · 4 loaded")).toBeInTheDocument();
			await answer();
			expect(at(4, 5, 4)).toBeInTheDocument();
			expect(screen.queryByText(/Loading earlier updates/)).not.toBeInTheDocument();
		});

		it("plays on without a jump, or the step starting over, when an older page arrives", async () => {
			service.pageSize = 3;
			service.write(...[1, 2, 3, 4, 5].map((minute) => feedEntry(minute)));
			service.silent = older;
			await openFleet();
			fireEvent.click(screen.getByRole("button", { name: "Play replay" }));
			expect(at(1, 3, 3)).toBeInTheDocument();
			await pass(REPLAY_STEP_MS - 100);
			await answer();
			expect(at(3, 5, 3)).toBeInTheDocument();
			await pass(100);
			expect(at(4, 5, 4)).toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Pause replay" })).toBeInTheDocument();
		});

		it("says when an older page gets no answer, keeps what it has, and still takes a late one", async () => {
			five();
			service.silent = older;
			await openFleet();
			await pass(FEED_ANSWER_MS);
			expect(screen.getByText("Earlier updates stopped loading.")).toBeInTheDocument();
			expect(screen.queryByText(/Loading earlier updates/)).not.toBeInTheDocument();
			fireEvent.click(screen.getByRole("button", { name: "Previous update" }));
			expect(at(1, 2, 4)).toBeInTheDocument();

			await answer();
			expect(at(3, 4, 4)).toBeInTheDocument();
			expect(screen.queryByText("Earlier updates stopped loading.")).not.toBeInTheDocument();
		});

		it("asks for a silent page again on Retry, after calling off the first", async () => {
			five();
			service.silent = older;
			await openFleet();
			fireEvent.click(screen.getByRole("button", { name: "Previous update" }));
			await pass(FEED_ANSWER_MS);
			fireEvent.click(retry());
			await pass();
			expect(service.waiting.map(({ cursor, signal }) => [cursor, signal!.aborted])).toEqual([
				["message:m4", true],
				["message:m4", false],
			]);
			expect(screen.getByText("Loading earlier updates · 2 loaded")).toBeInTheDocument();
			expect(at(1, 2, 4)).toBeInTheDocument();
			await answer();
			expect(at(3, 4, 4)).toBeInTheDocument();
		});

		it("says the same of an older page that fails", async () => {
			five();
			service.silent = older;
			await openFleet();
			service.failure = { status: 500, code: "INTERNAL" };
			await answer();
			expect(screen.getByText("Earlier updates stopped loading.")).toBeInTheDocument();
			expect(at(2, 2, 5)).toBeInTheDocument();

			service.failure = undefined;
			service.silent = undefined;
			fireEvent.click(retry());
			for (let page = 0; page < 3; page++) await pass();
			expect(at(5, 5, 5)).toBeInTheDocument();
			expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
		});

		it("says when the first page fails, and stays on Fleet through Retry", async () => {
			service.failure = { status: 500, code: "INTERNAL" };
			await openFleet();
			expect(screen.getByRole("alert")).toHaveTextContent("Couldn’t load updatesCheck your connection and try again.");

			service.failure = undefined;
			service.silent = () => true;
			service.write(feedEntry(1));
			fireEvent.click(retry());
			await pass();
			expect(screen.getByRole("tab", { name: "Fleet" })).toHaveAttribute("aria-selected", "true");
			expect(screen.getByText("Loading updates")).toBeInTheDocument();
			await answer();
			expect(at(1, 1, 1)).toBeInTheDocument();
		});

		it("ends with the workers alone when a silent service turns out to have no feed", async () => {
			service.silent = () => true;
			await openFleet();
			expect(screen.getByRole("tab", { name: "Fleet" })).toHaveAttribute("aria-selected", "true");
			expect(screen.getByText("Loading updates")).toBeInTheDocument();
			await pass(FEED_ANSWER_MS);
			expect(screen.getByRole("tab", { name: "Fleet" })).toHaveAttribute("aria-selected", "true");
			expect(screen.getByRole("alert")).toHaveTextContent("Couldn’t load updates");

			service.failure = { status: 404, code: "ROUTE_NOT_FOUND" };
			await answer();
			expect(screen.queryByRole("tab")).not.toBeInTheDocument();
			expect(screen.queryByRole("alert")).not.toBeInTheDocument();
			expect(screen.getByRole("list", { name: "Workers" })).toBeInTheDocument();
		});

		it("says when there is nothing to play, and what to expect only while more can come", async () => {
			const view = await openFleet();
			expect(screen.getByText("No updates yet")).toBeInTheDocument();
			expect(screen.getByText("The first message will appear here when a worker checks in.")).toBeInTheDocument();

			view.redraw(<SwarmPanel swarm={feedSwarm({ state: "stopped" })} />);
			await pass();
			expect(screen.getByText("No updates")).toBeInTheDocument();
			expect(screen.queryByText(/The first message will appear here/)).not.toBeInTheDocument();
		});
	});

	describe("the team", () => {
		const team = () => screen.findByRole("tree", { name: "Swarm connections" });
		const cards = async () => within(await team()).getAllByRole("treeitem").map((card) => card.getAttribute("aria-label"));
		const report = feedEntry(2, { id: "report:r", kind: "report", from: { sessionId: "w1", name: "Size filter" }, to: { sessionId: "orch", name: "Orchestrator" }, text: "The filter is in." });
		const asks = feedEntry(3, { id: "question:q", kind: "question", from: { sessionId: "w2", name: "Keyboard review" }, to: undefined, text: "Which order?" });

		afterEach(() => {
			delete sessionConversations.w2;
		});

		it("marks a step's sender and receiver in words, and draws every worker from the first step", async () => {
			service.write(feedEntry(1), report, asks);
			panel();
			await openTab("Fleet");
			// A question has no receiver.
			expect(await cards()).toEqual(["Orchestrator · 2 workers", "Size filter · Worker", "Keyboard review · Asked you"]);

			await userEvent.click(screen.getByRole("button", { name: "Previous update" }));
			expect(await cards()).toEqual(["Orchestrator · Received", "Size filter · Sent", "Keyboard review · Worker"]);

			await userEvent.click(screen.getByRole("button", { name: "Previous update" }));
			expect(await cards()).toEqual(["Orchestrator · Sent", "Size filter · Received", "Keyboard review · Worker"]);
			// Nothing stacks here.
			expect(screen.queryByRole("button", { name: "Stacks" })).not.toBeInTheDocument();
		});

		it("says who needs you now, and not on an earlier step", async () => {
			load("w1");
			(local.current[0] as WorkspaceSummary).sessions.push(session("w2", { status: "needs_input", activity: { state: "waiting_input", lastActivityAt: "2026-06-10T09:00:00Z" } }));
			sessionConversations.w2 = { turns: [{ id: "t" }], messages: [], activities: [{ id: "a", requestId: "r", turnId: "t", activityKind: "user_input", status: "pending", summary: "Which order?", detail: { message: "Which order?" } }] };
			service.write(feedEntry(1), feedEntry(2, { from: { sessionId: "w2", name: "Keyboard review" }, to: { sessionId: "w1", name: "Size filter" } }), asks);
			service.write(feedEntry(4, { to: { sessionId: "w2", name: "Keyboard review" } }));
			panel();
			await openTab("Fleet");
			await waitFor(async () => expect(await cards()).toEqual(["Orchestrator · Sent", "Size filter · Worker", "Keyboard review · Received · Needs you"]));

			await userEvent.click(screen.getByRole("button", { name: "Previous update" }));
			expect(await cards()).toEqual(["Orchestrator · 2 workers", "Size filter · Worker", "Keyboard review · Asked you"]);
			await userEvent.click(screen.getByRole("button", { name: "Previous update" }));
			expect(await cards()).toEqual(["Orchestrator · 2 workers", "Size filter · Received", "Keyboard review · Sent"]);
		});

		it("shows a picked worker's latest message until Show latest", async () => {
			service.write(feedEntry(1), report, asks);
			panel();
			await openTab("Fleet");
			const card = (name: RegExp) => screen.getByRole("treeitem", { name });
			await team();
			await userEvent.click(card(/^Size filter/));
			expect(card(/^Size filter/)).toHaveAttribute("aria-selected", "true");
			expect(screen.getByText("The filter is in.")).toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Live" })).toHaveAttribute("aria-pressed", "false");
			expect(screen.getByRole("slider")).toHaveValue("1");
			expect(navigateMock).not.toHaveBeenCalled();

			await userEvent.click(screen.getByRole("button", { name: "Show latest" }));
			expect(screen.getByText("Which order?")).toBeInTheDocument();
			expect(card(/^Size filter/)).toHaveAttribute("aria-selected", "false");
			expect(screen.queryByRole("button", { name: "Show latest" })).not.toBeInTheDocument();
			expect(screen.getByRole("tab", { name: "Fleet" })).toHaveFocus();

			// A second click puts it back too, and a step goes on from the message shown.
			await userEvent.click(card(/^Size filter/));
			await userEvent.click(card(/^Size filter/));
			expect(screen.getByText("Which order?")).toBeInTheDocument();
			await userEvent.click(card(/^Size filter/));
			await userEvent.click(screen.getByRole("button", { name: "Previous update" }));
			expect(screen.getByText("Line 1")).toBeInTheDocument();
			expect(card(/^Size filter/)).toHaveAttribute("aria-selected", "false");
		});

		it("says so of a picked worker that has said and heard nothing, and shows nobody else's message", async () => {
			service.write(feedEntry(1));
			const view = panel();
			await openTab("Fleet");
			await team();
			await userEvent.click(screen.getByRole("treeitem", { name: /^Keyboard review/ }));
			expect(screen.getByText("No updates yet")).toBeInTheDocument();
			expect(screen.queryByText("Line 1")).not.toBeInTheDocument();
			expect(await cards()).toEqual(["Orchestrator · 2 workers", "Size filter · Worker", "Keyboard review · Worker"]);

			view.redraw(<SwarmPanel swarm={feedSwarm({ state: "stopped" })} />);
			expect(screen.getByText("No updates")).toBeInTheDocument();
		});

		it("waits for the older pages before it says a picked worker has no message", async () => {
			five();
			service.silent = (cursor) => cursor !== undefined;
			panel();
			await openTab("Fleet");
			await team();
			await userEvent.click(screen.getByRole("treeitem", { name: /^Keyboard review/ }));
			expect(screen.getByText("Loading updates")).toBeInTheDocument();
			expect(screen.queryByText("No updates yet")).not.toBeInTheDocument();
		});

		it("stops playing when a worker is picked", async () => {
			service.write(feedEntry(1), report, asks);
			panel();
			await openTab("Fleet");
			await team();
			await userEvent.click(screen.getByRole("button", { name: "Play replay" }));
			expect(screen.getByRole("button", { name: "Pause replay" })).toBeInTheDocument();
			await userEvent.click(screen.getByRole("treeitem", { name: /^Size filter/ }));
			expect(screen.getByRole("button", { name: "Play replay" })).toBeInTheDocument();
		});

		it("goes back one thing at a time on Escape: the picked worker, then to Updates", async () => {
			service.write(feedEntry(1), report);
			panel();
			await openTab("Fleet");
			await team();
			await userEvent.click(screen.getByRole("treeitem", { name: /^Size filter/ }));
			await userEvent.keyboard("{Escape}");
			expect(screen.getByRole("tab", { name: "Fleet" })).toHaveAttribute("aria-selected", "true");
			expect(screen.getByRole("treeitem", { name: /^Size filter/ })).toHaveAttribute("aria-selected", "false");

			await userEvent.keyboard("{Escape}");
			expect(screen.getByRole("tab", { name: "Updates" })).toHaveAttribute("aria-selected", "true");
			expect(screen.getByRole("tab", { name: "Updates" })).toHaveFocus();
		});

		it("lists more than eight workers, naming the sender and the recipient", async () => {
			const workers = Array.from({ length: 9 }, (_, index) => ({ sessionId: `n${index}`, name: `Worker ${index}`, agent: "codex", state: "working" as const }));
			load(...workers.map((worker) => worker.sessionId));
			const first = { sessionId: "n0", name: "Worker 0" };
			service.write(feedEntry(1, { to: first, text: "Start here." }), feedEntry(2, { from: first, to: { sessionId: "n1", name: "Worker 1" }, text: "Your turn." }));
			const eight = panel(feedSwarm({ workers: workers.slice(1) }));
			await openTab("Fleet");
			expect(await cards()).toHaveLength(9);
			eight.unmount();
			resetSwarmViews();

			panel(feedSwarm({ workers }));
			await openTab("Fleet");
			const rows = within(await screen.findByRole("group", { name: "Swarm connections" }));
			expect(screen.queryByRole("tree")).not.toBeInTheDocument();
			expect(rows.getAllByRole("button").map((row) => row.textContent)).toEqual(["Orchestrator", "Worker 0Sender", "Worker 1Recipient", ...[2, 3, 4, 5, 6, 7, 8].map((index) => `Worker ${index}`)]);

			await userEvent.click(rows.getByRole("button", { name: "Orchestrator" }));
			expect(rows.getByRole("button", { name: /^Orchestrator/ })).toHaveAttribute("aria-pressed", "true");
			expect(screen.getByText("Start here.")).toBeInTheDocument();
			expect(rows.getByRole("button", { name: /^Orchestrator/ })).toHaveTextContent("Sender");
		});
	});
});

describe("Swarm panel", () => {
	it("has no tabs and no Maximize on a service without the feed", async () => {
		service.failure = { status: 404, code: "ROUTE_NOT_FOUND" };
		const { client } = panel();
		await waitFor(() => expect(service.reads).toHaveLength(1));
		await waitFor(() => expect(client.isFetching()).toBe(0));
		expect(screen.queryByRole("tab")).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Maximize" })).not.toBeInTheDocument();
		expect(screen.getByRole("list", { name: "Workers" })).toBeInTheDocument();
	});

	it.each([
		["open", "In progress"],
		["done", "Finished"],
		["failed", "Failed"],
		["stopped", "Stopped"],
	] as const)("shows only the state over the tabs of a swarm that is %s: no goal, and nothing to press", async (state, words) => {
		service.write(feedEntry(1));
		panel(feedSwarm({ state }));
		await screen.findByRole("tab", { name: "Updates" });
		const header = screen.getByRole("status").closest("header")!;
		expect(screen.getByRole("status")).toHaveTextContent(words);
		expect(within(header).queryByRole("button")).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Maximize" })).not.toBeInTheDocument();
		expect(screen.queryByText("Add a size filter to the wishlist.")).not.toBeInTheDocument();
	});

	describe("while the first read is out", () => {
		const serve = fake.get;
		let answer: () => void;
		beforeEach(() => {
			const answered = new Promise<void>((resolve) => (answer = resolve));
			fake.get = (path, query) => answered.then(() => serve(path, query));
		});
		afterEach(() => {
			fake.get = serve;
		});
		const tabs = () => screen.queryAllByRole("tab").map((tab) => tab.textContent);
		const workerRows = () => screen.getByRole("list", { name: "Workers" });

		it("shows the tabs with Workers open, and keeps them once it is answered", async () => {
			service.write(feedEntry(1));
			const { client } = panel();
			expect(tabs()).toEqual(["Workers", "Updates", "Fleet"]);
			expect(screen.getByRole("tab", { name: "Workers" })).toHaveAttribute("aria-selected", "true");
			const rows = workerRows();

			act(() => answer());
			await waitFor(() => expect(client.isFetching()).toBe(0));
			expect(tabs()).toEqual(["Workers", "Updates", "Fleet"]);
			expect(workerRows()).toBe(rows);
		});

		it.each(["Workers", "Updates", "Fleet"] as const)("fills %s, opened before the answer", async (name) => {
			service.write(feedEntry(1));
			panel();
			await openTab(name);
			expect(screen.queryByRole("alert")).not.toBeInTheDocument();

			act(() => answer());
			if (name === "Workers") expect(workerRows()).toBeInTheDocument();
			else expect(await screen.findByText("Line 1")).toBeInTheDocument();
			expect(screen.getByRole("tab", { name })).toHaveAttribute("aria-selected", "true");
		});

		it.each(["Workers", "Updates", "Fleet"] as const)("stays on %s when it fails", async (name) => {
			service.failure = { status: 500, code: "INTERNAL" };
			const { client } = panel();
			await openTab(name);

			act(() => answer());
			if (name === "Workers") {
				await waitFor(() => expect(client.isFetching()).toBe(0));
				expect(workerRows()).toBeInTheDocument();
			} else expect(within(await screen.findByRole("alert")).getByRole("button", { name: "Retry" })).toBeInTheDocument();
			expect(screen.getByRole("tab", { name })).toHaveAttribute("aria-selected", "true");
		});

		it.each(["Workers", "Updates", "Fleet"] as const)("goes from %s to the workers alone on a service without the feed", async (name) => {
			service.failure = { status: 404, code: "ROUTE_NOT_FOUND" };
			panel();
			await openTab(name);

			act(() => answer());
			await waitFor(() => expect(tabs()).toEqual([]));
			expect(within(workerRows()).getAllByRole("listitem")).toHaveLength(2);
			expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		});
	});

	it("names the worker that made the swarm fail", async () => {
		const failed = feedSwarm();
		const [first] = failed.workers;
		panel({ ...failed, state: "failed", reason: `worker ${first!.sessionId} failed: The build failed. (auth_required)` });
		expect(await screen.findByText(`${first!.name}: The build failed.`)).toBeInTheDocument();
	});

	it("reads the feed once for all its tabs", async () => {
		service.write(feedEntry(1));
		const { client } = panel();
		const readers = () => client.getQueryCache().findAll({ queryKey: ["swarm-feed"] }).map((query) => query.getObserversCount());
		await screen.findByRole("tab", { name: "Updates" });
		expect(service.reads).toHaveLength(1);
		for (const name of ["Updates", "Fleet", "Workers"] as const) {
			await openTab(name);
			expect(readers()).toEqual([1]);
		}
	});
});
