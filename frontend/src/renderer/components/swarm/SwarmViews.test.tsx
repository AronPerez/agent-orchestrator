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

const { conversations, fake, local, navigateMock } = vi.hoisted(() => ({
	conversations: {} as Record<string, unknown>,
	fake: {} as { get: (path: string, query: { cursor?: string }, signal?: AbortSignal) => unknown },
	local: { current: [] as unknown[] },
	navigateMock: vi.fn(),
}));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigateMock }));
vi.mock("../../hooks/useDecisionInbox", () => ({ useDecisionBoard: () => ({ isError: false, data: { calls: [], servingHostId: "h_here" } }) }));
vi.mock("../../hooks/useHostConnection", () => ({ useConnectedHosts: () => [] }));
vi.mock("../../hooks/useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ isSuccess: true, isError: false, data: local.current }),
	useRemoteHostWorkspacesQuery: () => ({ isSuccess: true, isError: false, data: [] }),
	useCachedRemoteWorkspaces: () => [],
}));
vi.mock("../../lib/host-clients", () => ({
	clientForSessionHost: () => ({
		GET: async (path: string, options: { params: { path: { sessionId: string }; query?: { cursor?: string } }; signal?: AbortSignal }) =>
			path === FEED_PATH ? fake.get(path, options.params.query!, options.signal) : { data: conversations[options.params.path.sessionId] ?? { activities: [], turns: [] } },
		POST: async () => ({ data: {} }),
	}),
}));

import { patchSwarmView, resetSwarmViews, swarmViewKey } from "./swarm-feed";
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
	resetSwarmViews();
	resetSessionSearchReveals();
	navigateMock.mockReset();
	load("w1", "w2");
});

describe("Swarm updates", () => {
	it("lists who said what to whom, oldest first", async () => {
		service.write(
			feedEntry(1, { id: "message:a", kind: "assignment", text: "Add the filter." }),
			feedEntry(2, { id: "question:q", kind: "question", from: { sessionId: "w1", name: "Size filter" }, to: undefined, state: "pending", text: "Which order?" }),
			feedEntry(3, { id: "report:r", kind: "report", from: { sessionId: "w1", name: "Size filter" }, to: { sessionId: "orch", name: "Orchestrator" }, state: "done", text: "The filter is in.", truncated: true }),
			feedEntry(4, { id: "message:n", kind: "nudge" as never, text: "A kind from a newer service." }),
		);
		panel();
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(4));
		const [task, question, report, unknown] = lines();
		expect(task).toHaveTextContent(`OrchestratorSize filterAdd the filter.${clock(1)}Task`);
		// A question has no receiver.
		expect(question!.textContent).toBe(`Size filterWhich order?${clock(2)}Question`);
		expect(report).toHaveTextContent(`The filter is in.…${clock(3)}Finished`);
		expect(unknown!.textContent).toBe(`OrchestratorSize filterA kind from a newer service.${clock(4)}`);
	});

	it("draws a sent message without its sender's tag, as the chat does, here and in Fleet", async () => {
		const between = { from: { sessionId: "w1", name: "Size filter" }, to: { sessionId: "w2", name: "Keyboard review" } };
		service.write(feedEntry(1, { ...between, text: "[from w9] Not the sender's tag." }), feedEntry(2, { ...between, text: "[from w1] Please number the steps" }));
		panel();
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(2));
		expect(lines()[0]).toHaveTextContent("[from w9] Not the sender's tag.");
		expect(lines()[1]).toHaveTextContent("Please number the steps");
		expect(lines()[1]).not.toHaveTextContent("[from w1]");

		await openTab("Fleet");
		expect(await screen.findByText("Please number the steps")).toBeInTheDocument();
	});

	it("ends a finished swarm with its result, which opens it", async () => {
		const onViewResult = vi.fn();
		service.write(feedEntry(1));
		panel(feedSwarm({ state: "done", result: "Both are in.", endedAt: "2026-06-10T09:30:00Z" }), { onViewResult });
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(2));
		expect(lines()[1]).toHaveTextContent("Result");
		await userEvent.click(within(lines()[1]!).getByRole("button", { name: /Both are in\./ }));
		expect(onViewResult).toHaveBeenCalled();
	});

	it("opens an entry's chat at its message, and a report's sender or a waiting question's chat with no row", async () => {
		service.write(
			feedEntry(1, { id: "message:row-7", chat: { sessionId: "w1", sequence: 7 } }),
			feedEntry(2, { id: "report:r", kind: "report", from: { sessionId: "w2", name: "Keyboard review" }, chat: undefined, text: "Halfway." }),
			feedEntry(3, { id: "question:q", kind: "question", from: { sessionId: "w3", name: "Docs pass" }, to: undefined, state: "pending", chat: { sessionId: "w3", sequence: 3 }, text: "Run the tests?" }),
		);
		panel();
		await openTab("Updates");

		await userEvent.click(await screen.findByRole("button", { name: /Line 1/ }));
		expect(peekSessionSearchReveal("w1")).toEqual({ messageId: "row-7", text: "" });
		expect(navigateMock).toHaveBeenLastCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "storefront", sessionId: "w1" } });

		screen.getByRole("button", { name: /Halfway/ }).focus();
		await userEvent.keyboard("{Enter}");
		// No row, but the chat comes forward over a file or shell left open there.
		expect(peekSessionSearchReveal("w2")).toEqual({ messageId: "", text: "" });
		expect(navigateMock).toHaveBeenLastCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "storefront", sessionId: "w2" } });

		await userEvent.click(screen.getByRole("button", { name: /Run the tests/ }));
		expect(peekSessionSearchReveal("w3")).toEqual({ messageId: "", text: "" });
	});

	it("says what may be missing in both tabs, and opens nothing of a deleted session", async () => {
		load("w1");
		service.gaps = { deletedSessions: ["w2"], reportsMayBeMissing: false };
		service.write(feedEntry(1, { chat: { sessionId: "w2", sequence: 1 } }), feedEntry(2));
		panel();
		await openTab("Updates");
		expect(await screen.findByText("Earlier reports may be missing.")).toBeInTheDocument();
		expect(within(lines()[0]!).queryByRole("button")).not.toBeInTheDocument();
		expect(within(lines()[1]!).getByRole("button")).toBeInTheDocument();

		await openTab("Fleet");
		// Nothing brings them back, so there is no Retry.
		expect(await screen.findByText("Some updates are missing.")).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
		// The deleted worker has no card.
		expect(screen.getAllByRole("treeitem").map((card) => card.getAttribute("aria-label"))).toEqual(["Orchestrator · Sent", "Size filter · Received"]);
	});

	it("narrows the list to one worker", async () => {
		service.write(feedEntry(1), feedEntry(2, { to: { sessionId: "w2", name: "Keyboard review" }, chat: { sessionId: "w2", sequence: 2 } }));
		panel();
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(2));

		await userEvent.click(screen.getByRole("combobox", { name: "Filter updates by worker" }));
		await userEvent.click(screen.getByRole("option", { name: "Keyboard review" }));
		expect(lines()).toHaveLength(1);
		expect(lines()[0]).toHaveTextContent("Line 2");

		await userEvent.click(screen.getByRole("combobox", { name: "Filter updates by worker" }));
		await userEvent.click(screen.getByRole("option", { name: "All workers" }));
		expect(lines()).toHaveLength(2);
	});

	it("loads the earlier entries on asking", async () => {
		service.pageSize = 2;
		service.write(feedEntry(1), feedEntry(2), feedEntry(3));
		panel();
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(2));

		await userEvent.click(screen.getByRole("button", { name: "Load earlier" }));
		await waitFor(() => expect(lines()).toHaveLength(3));
		expect(lines()[0]).toHaveTextContent("Line 1");
		expect(screen.queryByRole("button", { name: "Load earlier" })).not.toBeInTheDocument();
	});

	it("marks what arrived since the list was last looked at, and nothing on the first look", async () => {
		service.write(feedEntry(1));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(1));
		expect(screen.queryByText("New")).not.toBeInTheDocument();

		await openTab("Workers");
		service.write(feedEntry(2), feedEntry(3));
		await readAgain(client);
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(3));
		expect(within(lines()[1]!).getByText("New")).toBeInTheDocument();
		expect(screen.getAllByText("New")).toHaveLength(1);
	});

	it("counts a look at an empty list", async () => {
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(client.isFetching()).toBe(0));
		expect(lines()).toHaveLength(0);

		await openTab("Workers");
		service.write(feedEntry(1));
		await readAgain(client);
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(1));
		expect(within(lines()[0]!).getByText("New")).toBeInTheDocument();
	});

	it("leaves someone who scrolled up where they are, and offers the way down", async () => {
		service.write(feedEntry(1), feedEntry(2));
		const { client } = panel();
		await openTab("Updates");
		await waitFor(() => expect(lines()).toHaveLength(2));
		const scroller = screen.getByTestId("swarm-updates");
		let height = 600;
		Object.defineProperties(scroller, {
			scrollHeight: { configurable: true, get: () => height },
			clientHeight: { configurable: true, get: () => 200 },
		});
		scroller.scrollTop = 100;
		fireEvent.scroll(scroller);

		height = 700;
		service.write(feedEntry(3));
		await readAgain(client);
		await waitFor(() => expect(lines()).toHaveLength(3));
		expect(scroller.scrollTop).toBe(100);

		await userEvent.click(screen.getByRole("button", { name: "1 new update" }));
		expect(scroller.scrollTop).toBe(700);
		expect(screen.queryByRole("button", { name: "1 new update" })).not.toBeInTheDocument();
	});

	it("shows a failed read with a way to try again", async () => {
		service.failure = { status: 500, code: "INTERNAL" };
		panel();
		await openTab("Updates");
		expect(await screen.findByRole("alert")).toHaveTextContent("Something went wrong. Try again.");

		service.failure = undefined;
		service.write(feedEntry(1));
		await userEvent.click(within(screen.getByRole("alert")).getByRole("button", { name: "Retry" }));
		await waitFor(() => expect(lines()).toHaveLength(1));
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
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
		expect(await step(`5 / 5`)).toBeInTheDocument();
		expect(screen.getByRole("slider", { name: "Replay position" })).toHaveAttribute("aria-valuetext", `5 of 5, ${clock(5)}`);
		expect(screen.getByRole("button", { name: "Live" })).toHaveAttribute("aria-pressed", "true");
		expect(screen.getByRole("button", { name: "Next update" })).toBeDisabled();

		screen.getByRole("button", { name: "Previous update" }).focus();
		await userEvent.keyboard("{Enter}");
		expect(await step(`4 / 5`)).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Live" })).toHaveAttribute("aria-pressed", "false");

		fireEvent.change(screen.getByRole("slider"), { target: { value: "1" } });
		expect(await step(`2 / 5`)).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Live" }));
		expect(await step(`5 / 5`)).toBeInTheDocument();
	});

	it("holds its step as new entries arrive, unless it follows the newest", async () => {
		service.write(feedEntry(1), feedEntry(2));
		const { client } = panel();
		await openTab("Fleet");
		await userEvent.click(await screen.findByRole("button", { name: "Previous update" }));
		service.write(feedEntry(3));
		await readAgain(client);
		expect(await step(`1 / 3`)).toBeInTheDocument();

		await userEvent.click(screen.getByRole("button", { name: "Live" }));
		service.write(feedEntry(4));
		await readAgain(client);
		expect(await step(`4 / 4`)).toBeInTheDocument();
	});

	it("plays from the start to the end and stops there", async () => {
		service.write(feedEntry(1), feedEntry(2), feedEntry(3));
		const { redraw } = panel();
		await openTab("Fleet");
		await step(`3 / 3`);
		vi.useFakeTimers();

		fireEvent.click(screen.getByRole("button", { name: "Play replay" }));
		expect(screen.getByText(`1 / 3`)).toBeInTheDocument();
		// A redraw part way through does not start the step over.
		act(() => void vi.advanceTimersByTime(REPLAY_STEP_MS - 100));
		redraw(<SwarmPanel swarm={feedSwarm()} />);
		act(() => void vi.advanceTimersByTime(100));
		expect(screen.getByText(`2 / 3`)).toBeInTheDocument();
		act(() => void vi.advanceTimersByTime(REPLAY_STEP_MS));
		expect(screen.getByText(`3 / 3`)).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Play replay" })).toBeInTheDocument();
	});


	it("changes replay speed while playing and moves ten steps with Shift", async () => {
		service.write(...Array.from({ length: 15 }, (_, index) => feedEntry(index + 1)));
		panel();
		await openTab("Fleet");
		await step(`15 / 15`);
		fireEvent.keyDown(screen.getByRole("slider"), { key: "ArrowLeft", shiftKey: true });
		expect(screen.getByText(`5 / 15`)).toBeInTheDocument();
		vi.useFakeTimers();
		fireEvent.click(screen.getByRole("button", { name: "Play replay" }));
		act(() => void vi.advanceTimersByTime(100));
		fireEvent.click(screen.getByRole("button", { name: "Playback speed 1×" }));
		act(() => void vi.advanceTimersByTime(REPLAY_STEP_MS / 2 - 1));
		expect(screen.getByText(`5 / 15`)).toBeInTheDocument();
		act(() => void vi.advanceTimersByTime(1));
		expect(screen.getByText(`6 / 15`)).toBeInTheDocument();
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
		const at = (current: number, total: number, _minute: number) => screen.getByText(`${current} / ${total}`);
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
			delete conversations.w2;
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
			conversations.w2 = { turns: [{ id: "t" }], messages: [], activities: [{ id: "a", requestId: "r", turnId: "t", activityKind: "user_input", status: "pending", summary: "Which order?", detail: { message: "Which order?" } }] };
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
