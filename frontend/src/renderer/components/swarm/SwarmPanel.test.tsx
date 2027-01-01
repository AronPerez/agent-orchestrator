import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { DecisionCall } from "../../lib/decision-inbox";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import type { Swarm, SwarmWorker } from "./swarm-record";
import { resetSwarmViews } from "./swarm-feed";

const { board, legacyFeed, local, lookBack, navigateMock, pages, posts, reports } = vi.hoisted(() => ({
	legacyFeed: { current: false },
	board: { current: {} as { isError: boolean; data?: { calls: unknown[]; servingHostId: string } } },
	local: { current: [] as unknown[] },
	/** The goal chat's older pages, by the sequence each is asked before, and what was asked. */
	lookBack: { pages: {} as Record<number, unknown>, asked: [] as number[] },
	navigateMock: vi.fn(),
	pages: { current: {} as Record<string, unknown> },
	posts: [] as { path: string; params: unknown; body: unknown }[],
	reports: { current: { recordsDeliveredTurn: true, reports: [] } as { recordsDeliveredTurn: boolean; reports: { sessionId: string; createdAt: string }[] } | undefined },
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
		GET: async (path: string, options: { params: { path: { sessionId: string }; query: { sessionId: string[]; beforeSequence?: number } } }) => {
			if (path === "/api/v1/swarms/{swarmId}/feed" && legacyFeed.current) return { error: { code: "ROUTE_NOT_FOUND" }, response: { status: 501 } };
			if (path === "/api/v1/reports") {
				const asked = options.params.query.sessionId;
				return reports.current ? { data: { ...reports.current, reports: reports.current.reports.filter((report) => asked.includes(report.sessionId)) } } : { error: {} };
			}
			const before = options.params.query?.beforeSequence;
			if (before) {
				lookBack.asked.push(before);
				return lookBack.pages[before] ? { data: lookBack.pages[before] } : { error: {} };
			}
			return {
				data:
					path === "/api/v1/swarms/{swarmId}/feed"
						? { entries: [], gaps: { deletedSessions: [], reportsMayBeMissing: false } }
						: (pages.current[options.params.path.sessionId] ?? { activities: [], turns: [] }),
			};
		},
		POST: async (path: string, options: { params: unknown; body: unknown }) => {
			posts.push({ path, params: options.params, body: options.body });
			return { data: {} };
		},
	}),
}));

import { cardQuestions } from "../chat/BotQuestionCard";
import { SwarmPanel } from "./SwarmPanel";

const STALL = 'ACP session/prompt: {"code":-32603,"message":"provider stopped responding: no ACP output for 15m0s; failing the stalled prompt","data":{"ao.persistentEventId":"acp-host:7d41c9e2:12"}}';

const worker = (overrides: Partial<SwarmWorker> = {}): SwarmWorker => ({ sessionId: "w1", name: "Keyboard review", agent: "claude-code", state: "working", ...overrides });

const swarm = (overrides: Partial<Swarm> = {}): Swarm => ({
	id: "sw1",
	projectId: "storefront",
	clientMessageId: "ao-task-1",
	recipientSessionId: "orch",
	sentToSessionId: "orch",
	startedInSessionId: "chat",
	goal: "Add a size filter to the wishlist.",
	turnId: "turn-1",
	requestedAt: "2026-12-24T20:00:00Z",
	state: "open",
	workers: [worker()],
	...overrides,
});

const session = (id: string, overrides: Partial<WorkspaceSession> = {}) =>
	({ id, workspaceId: "storefront", title: id, provider: "codex", status: "working", activity: { state: "active", lastActivityAt: "2026-12-24T20:00:00Z" }, ...overrides }) as WorkspaceSession;
const load = (...sessions: WorkspaceSession[]) => {
	local.current = [{ id: "storefront", name: "Storefront", path: "/s", sessions: [session("orch", { kind: "orchestrator" }), ...sessions] }] as WorkspaceSummary[];
};
const call = (id: string, ownerSessionId: string, title: string) =>
	({ id, title, state: "needs_you", hostId: "h_here", ownerSessionId, raisedAt: "2026-12-24T16:00:00Z" }) as DecisionCall;
const loadCalls = (...calls: DecisionCall[]) => {
	board.current = { isError: false, data: { calls, servingHostId: "h_here" } };
};
const question = (turnId: string, options = ["No", "Yes, start it"]) => ({
	turns: [{ id: turnId }],
	messages: [] as { turnId: string; origin: string; authoredByUser?: boolean; senderSessionId?: string }[],
	activities: [
		{
			id: "a1",
			requestId: "req-1",
			turnId,
			activityKind: "user_input",
			status: "pending",
			summary: "Question",
			detail: {
				message: "Filter tests didn't start. Start it again?",
				schema: {
					type: "object",
					required: ["question_0"],
					properties: { question_0: { type: "string", title: "Retry", oneOf: options.map((value) => ({ const: value, title: value })) } },
				},
			},
		},
	],
});

const draw = (value: Swarm, onViewResult = vi.fn()) => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = render(
		<QueryClientProvider client={client}>
			<SwarmPanel swarm={value} onViewResult={onViewResult} />
		</QueryClientProvider>,
	);
	return { ...view, onViewResult, client };
};

beforeEach(() => {
	legacyFeed.current = false;
	resetSwarmViews();
	navigateMock.mockReset();
	posts.length = 0;
	pages.current = {};
	lookBack.pages = {};
	lookBack.asked = [];
	reports.current = { recordsDeliveredTurn: true, reports: [] };
	load(session("w1", { latestMessage: "Tab reaches the picker. I’m checking Escape next." }));
	loadCalls();
});

describe("SwarmPanel", () => {
	it("shows the state and each worker, without the goal", () => {
		draw(swarm({ goal: "Add a size filter to the wishlist." }));
		expect(screen.queryByText(/Add a size filter/)).not.toBeInTheDocument();
		expect(screen.getByRole("status")).toHaveTextContent("In progress");
		const row = screen.getByRole("button", { name: /Keyboard review/ });
		expect(row).toHaveTextContent("Claude Code");
		expect(row).toHaveTextContent("Working");
		expect(row).toHaveTextContent("Tab reaches the picker.");
	});

	it("opens a worker's updates from its row with the keyboard", async () => {
		draw(swarm());
		await screen.findByRole("tab", { name: "Workers" });
		// The tabs come first, then the row.
		await userEvent.tab();
		expect(screen.getByRole("tab", { name: "Workers" })).toHaveFocus();
		await userEvent.tab();
		await userEvent.tab();
		expect(screen.getByRole("button", { name: /Keyboard review/ })).toHaveFocus();
		await userEvent.keyboard("{Enter}");
		expect(screen.getByRole("tab", { name: "Updates" })).toHaveAttribute("aria-selected", "true");
		expect(screen.getByRole("button", { name: "All updates" })).toHaveFocus();
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("waits for workers before the first one", () => {
		draw(swarm({ workers: [] }));
		expect(screen.getByText("Waiting for workers")).toBeInTheDocument();
	});

	it("draws no agent's mark for a worker the record names no agent for", () => {
		draw(swarm({ workers: [worker({ agent: undefined })] }));

		const row = screen.getByRole("button", { name: /Keyboard review/ });
		expect(row.querySelector("img")).toBeNull();
		expect(row).not.toHaveTextContent("Claude Code");
	});

	it("shows a partial start, a reused and a deleted worker", () => {
		load(session("w1"), session("old"));
		draw(
			swarm({
				workers: [
					worker({ sessionId: undefined, name: "Filter tests", state: "failed", reasonCode: "never_started", reason: "Codex is not signed in." }),
					worker({ sessionId: "old", name: "Size filter", reused: true, state: undefined }),
					worker({ sessionId: "gone", name: "Copy check", reasonCode: "session_deleted", state: "stopped" }),
				],
			}),
		);
		expect(screen.getByText("Didn’t start")).toBeInTheDocument();
		expect(screen.getByText("Codex is not signed in.")).toBeInTheDocument();
		expect(screen.getByText("May include other work")).toBeInTheDocument();
		expect(screen.getByText("Copy check · Session deleted")).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: /Filter tests|Copy check/ })).not.toBeInTheDocument();
	});

	it("says until when the workers are paused", async () => {
		const resetsAt = new Date(Date.now() + 3_600_000).toISOString();
		load(session("w1", { status: "idle", activity: { state: "idle", lastActivityAt: "2026-12-24T20:00:00Z" }, lastTurnFailure: { usageLimited: true, turnId: "t9" } }));
		pages.current = { w1: { activities: [], turns: [{ id: "t9", usageLimit: { autoResume: true, resetsAt } }] } };
		draw(swarm());
		const time = new Intl.DateTimeFormat("en", { hour: "numeric", minute: "2-digit" }).format(new Date(resetsAt));
		expect(await screen.findByText(`Paused until ${time}.`)).toBeInTheDocument();
		expect(screen.getByText("Paused")).toBeInTheDocument();
	});

	it("asks the person the goal session's question from this swarm's turn and sends the answer without a feed", async () => {
		legacyFeed.current = true;
		load(session("w1"), session("orch", { kind: "orchestrator", status: "needs_input", title: "Project orchestrator" }));
		pages.current = { orch: question("turn-1") };
		draw(swarm());
		expect(await screen.findByText("Filter tests didn't start. Start it again?")).toBeInTheDocument();
		expect(screen.getByText("Needs you")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Yes, start it" }));
		await waitFor(() =>
			expect(posts).toEqual([
				{
					path: "/api/v1/sessions/{sessionId}/conversation/inputs/{requestId}/resolve",
					params: { path: { sessionId: "orch", requestId: "req-1" } },
					body: { action: "accept", content: { question_0: "Yes, start it" } },
				},
			]),
		);
		await userEvent.click(screen.getByRole("button", { name: "Project orchestrator" }));
		expect(navigateMock).toHaveBeenLastCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "storefront", sessionId: "orch" } });
	});

	it("answers the goal session question in its conversation when the feed exists", async () => {
		load(session("w1"), session("orch", { kind: "orchestrator", status: "needs_input", title: "Project orchestrator" }));
		pages.current = { orch: question("turn-1") };
		draw(swarm());
		await userEvent.click(await screen.findByRole("tab", { name: "Updates" }));
		await userEvent.click(await screen.findByRole("button", { name: /^Orchestrator, You/ }));
		await userEvent.click(await within(screen.getByRole("list", { name: "Swarm updates" })).findByRole("button", { name: "Yes, start it" }));
		await waitFor(() => expect(posts).toContainEqual({ path: "/api/v1/sessions/{sessionId}/conversation/inputs/{requestId}/resolve", params: { path: { sessionId: "orch", requestId: "req-1" } }, body: { action: "accept", content: { question_0: "Yes, start it" } } }));
	});

	it("opens an orchestrator permission in chat from its feed conversation", async () => {
		load(session("orch", { kind: "orchestrator", status: "needs_input", title: "Project orchestrator" }));
		pages.current = { orch: { turns: [{ id: "turn-1" }], messages: [], activities: [{ id: "p1", requestId: "req-9", turnId: "turn-1", activityKind: "approval", status: "pending", summary: "npm run seed", detail: { command: "npm run seed", subjectKind: "command" } }] } };
		draw(swarm({ workers: [] }));
		await userEvent.click(await screen.findByRole("tab", { name: "Updates" }));
		await userEvent.click(await screen.findByRole("button", { name: /^Orchestrator, You/ }));
		const list = screen.getByRole("list", { name: "Swarm updates" });
		await userEvent.click(within(list).getByRole("button", { name: /npm run seed/ }));
		expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "storefront", sessionId: "orch" } });
		expect(posts).toHaveLength(0);
	});

	it("leaves the goal session's question about something else alone", async () => {
		load(session("w1"), session("orch", { kind: "orchestrator", status: "needs_input" }));
		pages.current = { orch: question("turn-other") };
		const { client } = draw(swarm());
		await waitFor(() => expect(client.isFetching()).toBe(0));
		expect(screen.queryByText("Filter tests didn't start. Start it again?")).not.toBeInTheDocument();
		expect(screen.getByText("In progress")).toBeInTheDocument();
	});

	describe("while the goal's agent handles a worker's report", () => {
		const report = (sessionId: string, deliveredTurnId: string, deliveryState = "acknowledged") => ({ sessionId, deliveredTurnId, deliveryState, createdAt: "2026-12-24T20:10:00Z" });
		const open = async (overrides: Partial<Swarm> = {}) => {
			legacyFeed.current = true;
			load(session("w1"), session("old"), session("w9"), session("orch", { kind: "orchestrator", status: "needs_input" }));
			const { client } = draw(swarm({ workers: [worker(), worker({ sessionId: "old", name: "Old", reused: true, state: undefined })], ...overrides }));
			await waitFor(() => expect(client.isFetching()).toBe(0));
			return async (page: unknown, state: "Needs you" | "In progress" | "Finished") => {
				pages.current = { orch: page };
				await client.invalidateQueries();
				await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent(state));
				expect(screen.queryAllByText("Filter tests didn't start. Start it again?")).toHaveLength(state === "Needs you" ? 1 : 0);
				legacyFeed.current = false;
				await client.invalidateQueries({ queryKey: ["swarm-feed"] });
				await userEvent.click(await screen.findByRole("tab", { name: "Updates" }));
				if (state === "Needs you") {
					await userEvent.click(await screen.findByRole("button", { name: /^Orchestrator, You/ }));
					expect(await within(screen.getByRole("list", { name: "Swarm updates" })).findByRole("button", { name: "Yes, start it" })).toBeVisible();
					await userEvent.click(screen.getByRole("button", { name: "Conversations" }));
				} else {
					expect(screen.queryByRole("button", { name: /^Orchestrator, You/ })).not.toBeInTheDocument();
				}
				legacyFeed.current = true;
				await client.invalidateQueries({ queryKey: ["swarm-feed"] });
			};
		};

		it("needs you for its question until the answer, and for no other", async () => {
			reports.current!.reports = [
				report("w1", "turn-report"),
				report("w1", "turn-chat"),
				report("w1", "turn-1"),
				report("w1", "turn-queued"),
				report("w1", "turn-claimed", "claimed"),
				report("old", "turn-old"),
				report("w9", "turn-goal-2"),
			];
			const shows = await open();
			const asked = question("turn-report");
			const answered = { ...asked, activities: [{ ...asked.activities[0], status: "completed" }] };
			const sentTogether = [{ turnId: "turn-queued", deliveredWithTurnId: "turn-other" }];
			// The service delivers it as automation.
			const note = { turnId: "turn-other", origin: "automation", authoredByUser: true };
			const others = {
				answered,
				"ordinary chat": question("turn-other"),
				"a person's message that a report went along with": { ...question("turn-chat"), turns: [{ id: "turn-chat", hasHumanPrompt: true }] },
				"a retry of that message, which is on an older page": { ...question("turn-again"), turns: [{ id: "turn-again", retryOfTurnId: "turn-chat", hasHumanPrompt: true }] },
				"a running turn a queued report was sent into": { ...question("turn-other"), batchedDeliveries: [{ turnId: "turn-queued", deliveredWithTurnId: "turn-other", steerActivityId: "steer-1" }] },
				"a person's message sent with a queued report": { ...question("turn-other"), turns: [{ id: "turn-other", hasHumanPrompt: true }], batchedDeliveries: sentTogether },
				"a queued report and a person's message sent with another one": {
					...question("turn-other"),
					messages: [{ turnId: "turn-typed", origin: "human" }],
					batchedDeliveries: [...sentTogether, { turnId: "turn-typed", deliveredWithTurnId: "turn-other" }],
				},
				"a report sent with a person's message queued behind it": {
					...asked,
					messages: [{ turnId: "turn-typed", origin: "human" }],
					batchedDeliveries: [{ turnId: "turn-typed", deliveredWithTurnId: "turn-report" }],
				},
				"a person's Browser note sent with a queued report": { ...question("turn-other"), messages: [note], batchedDeliveries: sentTogether },
				"a retry of that note": {
					...question("turn-again"),
					turns: [{ id: "turn-other" }, { id: "turn-again", retryOfTurnId: "turn-other" }],
					messages: [note, { ...note, turnId: "turn-again" }],
					batchedDeliveries: sentTogether,
				},
				"a report sent with a person's Browser note queued behind it": {
					...asked,
					messages: [{ ...note, turnId: "turn-typed" }],
					batchedDeliveries: [{ turnId: "turn-typed", deliveredWithTurnId: "turn-report" }],
				},
				"a report not delivered yet": question("turn-claimed"),
				"a reused worker's report, maybe about its other work": question("turn-old"),
				"another goal's worker's report": question("turn-goal-2"),
			};
			for (const [why, page] of Object.entries(others)) {
				await shows(asked, "Needs you");
				await shows(page, "In progress").catch((cause) => expect.fail(`${why}: ${cause}`));
			}
			for (const page of [
				{ ...question("turn-retry"), turns: [{ id: "turn-report" }, { id: "turn-retry", retryOfTurnId: "turn-report" }] },
				// A report that waited in the queue went along with the message ahead of it.
				{ ...question("turn-other"), messages: [{ turnId: "turn-other", origin: "automation" }], batchedDeliveries: sentTogether },
				{ ...question("turn-again"), turns: [{ id: "turn-other" }, { id: "turn-again", retryOfTurnId: "turn-other" }], batchedDeliveries: sentTogether },
				// What another session sent is no person's message.
				{ ...question("turn-other"), messages: [{ turnId: "turn-other", origin: "human", senderSessionId: "s1" }], batchedDeliveries: sentTogether },
			]) {
				await shows(page, "Needs you");
				await shows(answered, "In progress");
			}
			// The goal is a person's message too.
			await shows({ ...question("turn-1"), turns: [{ id: "turn-1", hasHumanPrompt: true }] }, "Needs you");
			await shows(answered, "In progress");
			await shows({ ...question("turn-1-again"), turns: [{ id: "turn-1-again", retryOfTurnId: "turn-1", hasHumanPrompt: true }] }, "Needs you");
		});

		describe("in a turn whose first message is on an older page", () => {
			// The report waited in the queue and went out in turn-first, which failed.
			const own = { turnId: "turn-again", role: "user", origin: "automation" };
			const retry = { ...question("turn-again"), turns: [{ id: "turn-again", retryOfTurnId: "turn-first" }], messages: [own], hasMoreBefore: true, oldestSequence: 900 };
			const lead = { turnId: "turn-first", role: "user", origin: "automation" };
			const firstTry = { activities: [], turns: [{ id: "turn-first" }], messages: [lead], batchedDeliveries: [{ turnId: "turn-queued", deliveredWithTurnId: "turn-first" }], hasMoreBefore: true, oldestSequence: 500 };
			const between = (oldestSequence: number) => ({ activities: [], turns: [], messages: [], hasMoreBefore: true, oldestSequence });
			const polled = async (client: QueryClient) => {
				await client.refetchQueries({ queryKey: ["swarm-session"] });
				await client.refetchQueries({ queryKey: ["swarm-session"] });
				await waitFor(() => expect(client.isFetching()).toBe(0));
			};
			const drawn = async (page: unknown = retry, delivered = [report("w1", "turn-queued"), report("w1", "turn-report")]) => {
				legacyFeed.current = true;
				load(session("w1"), session("orch", { kind: "orchestrator", status: "needs_input" }));
				reports.current!.reports = delivered;
				pages.current = { orch: page };
				const { client } = draw(swarm());
				await waitFor(() => expect(client.isFetching()).toBe(0));
				return client;
			};

			const checkWithFeed = async (client: QueryClient) => {
				legacyFeed.current = false;
				await client.invalidateQueries({ queryKey: ["swarm-feed"] });
				await userEvent.click(await screen.findByRole("tab", { name: "Updates" }));
				await userEvent.click(await screen.findByRole("button", { name: /^Orchestrator, You/ }));
				expect(await within(screen.getByRole("list", { name: "Swarm updates" })).findByRole("button", { name: "Yes, start it" })).toBeVisible();
				await userEvent.click(screen.getByRole("button", { name: "Conversations" }));
				legacyFeed.current = true;
				await client.invalidateQueries({ queryKey: ["swarm-feed"] });
			};

			it("needs you, and reads back to the first try only once", async () => {
				lookBack.pages = { 900: between(700), 700: firstTry };
				const client = await drawn();
				await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Needs you"));
				expect(screen.getByText("Filter tests didn't start. Start it again?")).toBeInTheDocument();
				await checkWithFeed(client);
				await polled(client);
				// A second view of the swarm, as the message box beside the panel, shares what was found.
				render(
					<QueryClientProvider client={client}>
						<SwarmPanel swarm={swarm()} onViewResult={vi.fn()} />
					</QueryClientProvider>,
				);
				await polled(client);
				expect(screen.getAllByRole("status").map((status) => status.textContent)).toEqual(["Needs you", "Needs you"]);
				expect(lookBack.asked).toEqual([900, 700]);
			});

			it.each([
				{ id: "turn-first", withReport: false },
				{ id: "turn-again", withReport: false },
				{ id: "turn-first", withReport: true },
				{ id: "turn-again", withReport: true },
			])("finds the goal in an older personal batch for $id (report $withReport)", async ({ id, withReport }) => {
				const first = { id: "turn-first", hasHumanPrompt: true };
				const typed = { ...lead, origin: "human" };
				const again = id === "turn-again";
				const latest = {
					...question(id),
					turns: [again ? { id, retryOfTurnId: first.id, hasHumanPrompt: true } : first],
					messages: again ? [{ ...typed, turnId: id }] : [{ turnId: id, role: "assistant" }],
					hasMoreBefore: true,
					oldestSequence: 900,
				};
				lookBack.pages = {
					900: { ...between(700), turns: [first], messages: [{ ...lead, role: "assistant" }] },
					700: {
						...firstTry,
						turns: [first],
						messages: [typed, { ...typed, turnId: "turn-1" }, ...(withReport ? [{ ...lead, turnId: "turn-queued" }] : [])],
						batchedDeliveries: [{ turnId: "turn-1", deliveredWithTurnId: first.id }, ...(withReport ? firstTry.batchedDeliveries : [])],
					},
				};
				const client = await drawn(latest, withReport ? [report("w1", "turn-queued")] : []);
				await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Needs you"));
				expect(screen.getByRole("button", { name: "Yes, start it" })).toBeVisible();
				await checkWithFeed(client);
				expect(lookBack.asked).toEqual([900, 700]);
				await polled(client);
				expect(lookBack.asked).toEqual([900, 700]);
			});

			it("stops at the first prompt and leaves a personal retry with an unrelated report in chat", async () => {
				lookBack.pages = { 900: firstTry };
				const client = await drawn({ ...retry, turns: [{ id: "turn-again", retryOfTurnId: "turn-first", hasHumanPrompt: true }] });
				expect(lookBack.asked).toEqual([900]);
				await polled(client);
				expect(lookBack.asked).toEqual([900]);
				expect(screen.getByRole("status")).toHaveTextContent("In progress");
				expect(screen.queryByRole("button", { name: "Yes, start it" })).not.toBeInTheDocument();
			});

			it("skips older history for an automated retry without reports", async () => {
				await polled(await drawn(retry, []));
				expect(lookBack.asked).toEqual([]);
			});

			it("stays in progress when a person's message was in the first try", async () => {
				const typed = { turnId: "turn-typed", role: "user", origin: "human" };
				lookBack.pages = { 900: { ...firstTry, messages: [lead, typed], batchedDeliveries: [...firstTry.batchedDeliveries, { turnId: "turn-typed", deliveredWithTurnId: "turn-first" }] } };
				await drawn();
				await waitFor(() => expect(lookBack.asked).toEqual([900]));
				expect(screen.getByRole("status")).toHaveTextContent("In progress");
			});

			it("needs you when the report's own message is on a newer page than the first try's", async () => {
				lookBack.pages = { 900: { ...between(700), batchedDeliveries: firstTry.batchedDeliveries }, 700: { ...firstTry, batchedDeliveries: undefined } };
				await drawn();
				await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Needs you"));
				expect(lookBack.asked).toEqual([900, 700]);
			});

			it("needs you when the turn itself ran that long, without a retry", async () => {
				lookBack.pages = { 900: firstTry };
				const client = await drawn({ ...question("turn-first"), messages: [{ ...lead, role: "assistant" }], hasMoreBefore: true, oldestSequence: 900 });
				await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Needs you"));
				await polled(client);
				expect(lookBack.asked).toEqual([900]);
			});

			it.each([
				["ten pages", Object.fromEntries(Array.from({ length: 11 }, (_, page) => [900 - page * 50, between(850 - page * 50)])), 10],
				["the chat's first page", { 900: between(700), 700: { ...between(1), hasMoreBefore: false } }, 2],
				["a page that is handed out again", { 900: between(900) }, 1],
			])("gives up after %s, and does not start again", async (_what, older, reads) => {
				lookBack.pages = older;
				const client = await drawn();
				await waitFor(() => expect(lookBack.asked).toHaveLength(reads));
				await polled(client);
				expect(lookBack.asked).toHaveLength(reads);
				expect(screen.getByRole("status")).toHaveTextContent("In progress");
			});

			it("tries again after a read that failed", async () => {
				vi.useFakeTimers({ shouldAdvanceTime: true });
				try {
					await drawn();
					await waitFor(() => expect(lookBack.asked).toEqual([900]));
					lookBack.pages = { 900: firstTry };
					await vi.advanceTimersByTimeAsync(5_000);
					await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("Needs you"));
					expect(lookBack.asked).toEqual([900, 900]);
				} finally {
					vi.useRealTimers();
				}
			});

			it("reads nothing older when the page settles it", async () => {
				const settled = {
					"the first try took the report itself": { ...retry, turns: [{ id: "turn-again", retryOfTurnId: "turn-report" }] },
					"the retry is of the goal itself": { ...retry, turns: [{ id: "turn-again", retryOfTurnId: "turn-1", hasHumanPrompt: true }] },
					"the first try is on the page": { ...retry, turns: [...retry.turns, { id: "turn-first" }], messages: [own, lead] },
					"the page is the whole chat": { ...retry, hasMoreBefore: false },
				};
				lookBack.pages = { 900: firstTry };
				const client = await drawn({ ...retry, activities: [] });
				for (const page of Object.values(settled)) {
					pages.current = { orch: page };
					await polled(client);
				}
				expect(lookBack.asked).toEqual([]);
			});
		});

		it("needs you for a report from a worker's own worker, once that worker is gone", async () => {
			reports.current!.reports = [report("w2", "turn-report")];
			const shows = await open({ workers: [worker(), worker({ sessionId: "w2", name: "Filter tests", startedBySessionId: "w1" })] });
			await shows(question("turn-report"), "Needs you");
			await shows(question("turn-other"), "In progress");
		});

		it("leaves a finished swarm finished when its worker reports later work", async () => {
			reports.current!.reports = [
				{ ...report("w1", "turn-before"), createdAt: "2026-12-24T20:30:00.900Z" },
				{ ...report("w1", "turn-later"), createdAt: "2026-12-24T20:30:01Z" },
			];
			const shows = await open({ state: "done", endedAt: "2026-12-24T20:30:00.100Z", workers: [worker({ state: "finished" })] });
			await shows(question("turn-before"), "Needs you");
			await shows(question("turn-later"), "Finished");
		});

		it.each([
			["does not record which turn took a report", { recordsDeliveredTurn: false, reports: [report("w1", "")] }],
			["cannot give the reports", undefined],
		])("asks only the goal's own question when the service %s", async (_why, answer) => {
			reports.current = answer;
			const shows = await open();
			await shows(question("turn-1"), "Needs you");
			await shows(question("turn-report"), "In progress");
		});
	});

	it("needs you for a started worker's decision call, not the orchestrator's or a reused worker's", () => {
		load(session("w1"), session("old"));
		loadCalls(call("d1", "orch", "Orchestrator's own call?"), call("d2", "old", "Reused worker's call?"));
		const value = swarm({ workers: [worker(), worker({ sessionId: "old", name: "Old", reused: true, state: undefined })] });
		const { rerender, client } = draw(value);
		expect(screen.getByText("In progress")).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Open decision" })).not.toBeInTheDocument();

		loadCalls(call("d3", "w1", "Which order for the sizes?"));
		const redraw = () =>
			rerender(
				<QueryClientProvider client={client}>
					<SwarmPanel swarm={value} />
				</QueryClientProvider>,
			);
		redraw();
		// The status line carries the sidebar's mark for it.
		expect(screen.getByRole("status")).toHaveTextContent("Needs you");
		expect(screen.getByRole("status").querySelector('[data-session-marker="input"]')).not.toBeNull();
		expect(screen.getByRole("button", { name: "Open decision" })).toHaveAccessibleDescription("Which order for the sizes?");

		loadCalls();
		redraw();
		expect(screen.queryByRole("button", { name: "Open decision" })).not.toBeInTheDocument();
		expect(screen.getByText("In progress")).toBeInTheDocument();
	});

	it("says Needs you in the row too of a finished worker with an open call", () => {
		load(session("w1"));
		loadCalls(call("d1", "w1", "Which order for the sizes?"));
		draw(swarm({ state: "done", workers: [worker({ state: "finished" })] }));
		expect(screen.getByRole("status")).toHaveTextContent("Needs you");
		const row = screen.getByRole("button", { name: /Keyboard review/ });
		expect(row).toHaveTextContent("Needs you");
		// The words are amber: a question to the person never takes the red.
		expect(screen.getByRole("status")).toHaveClass("text-status-in-review-text");
		expect(within(row).getByText("Needs you")).toHaveClass("text-status-in-review-text");
	});

	it("shows the orchestrator's permission prompt without a feed, to be answered in its chat", async () => {
		legacyFeed.current = true;
		const asks = { kind: "orchestrator" as const, status: "needs_input" as const, activity: { state: "blocked" as const, lastActivityAt: "2026-12-24T20:00:00Z" } };
		load(session("orch", asks));
		const approval = (status: string) => ({
			turns: [{ id: "turn-1" }],
			messages: [],
			activities: [{ id: "p1", requestId: "req-9", turnId: "turn-1", activityKind: "approval", status, summary: "npm run seed", detail: { command: "npm run seed", subjectKind: "command" } }],
		});
		pages.current = { orch: approval("pending") };
		expect(cardQuestions(approval("pending").activities[0] as never)).toBeUndefined();
		// Also before the first worker exists.
		const { client } = draw(swarm({ workers: [] }));

		const box = await screen.findByRole("group", { name: "Do you want to run this command?" });
		expect(box).toHaveTextContent("npm run seed");
		expect(screen.getByRole("status")).toHaveTextContent("Needs you");
		// The link to its chat is the only control: nothing is allowed from here.
		expect(within(box).getAllByRole("button")).toHaveLength(1);
		await userEvent.click(within(box).getByRole("button", { name: "Project orchestrator" }));
		expect(navigateMock).toHaveBeenCalled();

		pages.current = { orch: approval("completed") };
		await client.invalidateQueries();
		await waitFor(() => expect(screen.getByRole("status")).toHaveTextContent("In progress"));
		expect(screen.queryByRole("group", { name: "Do you want to run this command?" })).not.toBeInTheDocument();
	});

	it("offers the result once finished", async () => {
		const { onViewResult } = draw(swarm({ state: "done", workers: [worker({ state: "finished" })] }));
		expect(screen.getByText("Finished")).toHaveClass("text-success");
		expect(within(screen.getByRole("button", { name: /Keyboard review/ })).getByText("Done")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "View result in chat" }));
		expect(onViewResult).toHaveBeenCalled();
	});

	it("says why it failed", () => {
		draw(swarm({ state: "failed", reasonCode: "goal_session_deleted", workers: [] }));
		expect(screen.getByText("Failed")).toBeInTheDocument();
		expect(screen.getByText("Session deleted")).toBeInTheDocument();
		expect(screen.queryByText("Waiting for workers")).not.toBeInTheDocument();
	});

	it("names the worker that stopped responding, and says it again on its row without the name", () => {
		draw(swarm({ state: "failed", reason: `worker w1 failed: ${STALL}`, workers: [worker({ state: "failed", reason: STALL })] }));
		expect(screen.getByText("Keyboard review: stopped responding. Nothing came from it for 15 minutes.")).toBeInTheDocument();
		expect(within(screen.getByRole("button", { name: /Keyboard review/ })).getByText("Stopped responding: nothing from it for 15 minutes.")).toBeInTheDocument();
		expect(screen.getByTestId("swarm-panel")).not.toHaveTextContent("ACP");
	});

	it("says why a worker never started before the row's two lines end", () => {
		const reason = "Launch did not complete; not retried, because the worker may already have received its prompt. Re-add the task if it still needs doing. Cause: The project credential was rejected";
		draw(swarm({ workers: [worker({ sessionId: undefined, state: "failed", reasonCode: "never_started", reason })] }));
		expect(screen.getByText("The project credential was rejected. Not retried: it may already have its task.")).toBeInTheDocument();
	});

	it("says only that it failed when no plain message covers the error", () => {
		const reason = 'ACP session/prompt: {"code":-32603,"message":"Internal error"}';
		draw(swarm({ state: "failed", reason: `worker w1 failed: ${reason}`, workers: [worker({ state: "failed", reason })] }));
		expect(screen.getByRole("status")).toHaveTextContent(/^Failed$/);
		expect(screen.getByRole("button", { name: /Keyboard review/ })).toHaveTextContent(/^Keyboard reviewClaude CodeFailed$/);
		expect(screen.getByTestId("swarm-panel")).not.toHaveTextContent(/ACP|w1/);
	});

	it("says why a start was refused, also in lower case", () => {
		draw(swarm({ workers: [worker({ sessionId: undefined, state: "failed", reasonCode: "never_started", reason: 'agent "codex" is not signed in' })] }));
		expect(screen.getByText('agent "codex" is not signed in')).toBeInTheDocument();
	});

	it("keeps a worker's own words when they read like a stored failure", () => {
		load(session("w1", { latestMessage: STALL }));
		draw(swarm());
		expect(screen.getByRole("button", { name: /Keyboard review/ })).toHaveTextContent(STALL);
	});

	it("shows a stopped swarm's reported reason", () => {
		draw(swarm({ state: "stopped", reason: "Stopped from the chat.", workers: [] }));
		expect(screen.getByText("Stopped")).toBeInTheDocument();
		expect(screen.getByText("Stopped from the chat.")).toBeInTheDocument();
	});
});
