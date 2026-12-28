import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { resetSwarmDaemon, swarmClient, type SwarmDaemon } from "../../test/swarm-daemon";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import type { Swarm, SwarmWorker } from "../swarm/swarm-record";

const app = vi.hoisted(() => ({
	navigate: vi.fn(),
	back: vi.fn(),
	daemons: {} as Record<string, unknown>,
	connected: [] as string[],
	saved: [] as { hostId: string; label: string }[],
	local: [] as unknown[],
	/** The saved computers' projects. */
	remote: [] as unknown[],
	calls: [] as unknown[],
	artifacts: [] as unknown[],
	prs: [] as unknown[],
	/** Pull requests whose files the service cannot list. */
	unreadableDiffs: [] as number[],
}));

vi.mock("@tanstack/react-router", () => ({
	useNavigate: () => app.navigate,
	// The entry in view is the one navigate pushed last.
	useRouter: () => ({ history: { canGoBack: () => true, back: app.back, location: { state: app.navigate.mock.lastCall?.[0].state ?? {} } } }),
}));
vi.mock("../../hooks/useDecisionInbox", () => ({ useDecisionBoard: () => ({ isError: false, data: { calls: app.calls, servingHostId: "h_here" } }) }));
vi.mock("../../hooks/useHostConnection", () => ({ useConnectedHosts: () => app.connected }));
vi.mock("../../hooks/useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ data: app.local }),
	useRemoteWorkspaces: () => ({ data: app.remote }),
	useRemoteHostWorkspacesQuery: () => ({ isSuccess: true, isError: false, data: [] }),
	useCachedRemoteWorkspaces: () => [],
}));
vi.mock("../../lib/shell-context", () => ({ useShellMaybe: () => ({ remoteHosts: app.saved }) }));
vi.mock("../../lib/host-clients", () => ({
	clientForSessionHost: (hostId?: string) => {
		const daemon = swarmClient(app.daemons[hostId ?? "local"] as SwarmDaemon);
		return {
			...daemon,
			GET: async (path: string, options: { params: { path?: { prNumber?: number } } }) => {
				if (path !== "/api/v1/sessions/{sessionId}/pr/{prNumber}/files") return daemon.GET(path, options as never);
				return app.unreadableDiffs.includes(options.params.path!.prNumber!) ? { error: { code: "PR_NOT_FOUND" } } : { data: { files: [] } };
			},
		};
	},
}));
vi.mock("../../hooks/useAllArtifacts", () => ({ useAllArtifacts: () => ({ groups: [{ rows: app.artifacts }], pending: false }) }));
vi.mock("../../hooks/useSessionScmSummary", () => ({ useSessionScmSummary: () => ({ isLoading: false, data: { prs: app.prs } }) }));
vi.mock("../PageTopbar", () => ({ PageTopbar: () => null }));
vi.mock("../PRFiles", () => ({ PRFiles: () => <div>the changed files</div> }));
vi.mock("../ArtifactPreviewModal", () => ({ ArtifactPreviewModal: ({ artifact }: { artifact: { path: string } | null }) => (artifact ? <div role="dialog">{artifact.path}</div> : null) }));
vi.mock("../chat/ChatMarkdown", () => ({ ChatMarkdown: ({ text }: { text: string }) => <p>{text}</p> }));
vi.mock("../ProductExternalLink", () => ({ ProductExternalLink: ({ children, ...props }: { children: ReactNode }) => <a {...props}>{children}</a> }));

import { useUiStore } from "../../stores/ui-store";
import { useGoalAgainStore } from "./useGoalAgain";
import { useSwarmStore } from "../swarm/swarm-request";
import { HomeSwarms } from "./HomeSwarms";
import { resetSwarmList, showSwarmMatches, useSwarmListStore } from "./swarm-list-store";
import { SwarmRecordView } from "./SwarmRecordView";
import { openSwarmRecord } from "./SwarmRows";
import { SwarmsView } from "./SwarmsView";
import { useSwarmPaletteItems } from "./useSwarmPaletteItems";

const NOW = new Date(2026, 11, 24, 15, 0);
const at = (minutesAgo: number) => new Date(NOW.getTime() - minutesAgo * 60_000).toISOString();

const STALL = 'ACP session/prompt: {"code":-32603,"message":"provider stopped responding: no ACP output for 15m0s; failing the stalled prompt","data":{"ao.persistentEventId":"acp-host:7d41c9e2:12"}}';
const UNREADABLE = 'ACP session/prompt: {"code":-32603,"message":"Internal error"}';

const worker = (overrides: Partial<SwarmWorker> = {}): SwarmWorker => ({ sessionId: "w1", name: "Keyboard review", agent: "claude-code", state: "finished", ...overrides });
const swarm = (overrides: Partial<Swarm> = {}): Swarm => ({
	id: "sw1",
	projectId: "storefront",
	clientMessageId: "ao-task-1",
	recipientSessionId: "orch",
	sentToSessionId: "orch",
	startedInSessionId: "chat",
	startedInName: "Wishlist work",
	goal: "Add a size filter to the wishlist.",
	turnId: "turn-1",
	requestedAt: at(60),
	endedAt: at(45),
	state: "done",
	workers: [worker()],
	...overrides,
});
const running = (overrides: Partial<Swarm> = {}) => swarm({ state: "open", endedAt: undefined, workers: [worker({ state: "working" })], ...overrides });

const session = (id: string, overrides: Partial<WorkspaceSession> = {}) =>
	({ id, workspaceId: "storefront", title: id, provider: "codex", status: "working", activity: { state: "active", lastActivityAt: at(1) }, ...overrides }) as WorkspaceSession;
const load = (...sessions: WorkspaceSession[]) => {
	app.local = [{ id: "storefront", name: "Storefront", path: "/s", sessions }] as WorkspaceSummary[];
};

const computer = (id: string, swarms: Swarm[] = []): SwarmDaemon => {
	const daemon = {} as SwarmDaemon;
	resetSwarmDaemon(daemon);
	daemon.swarms = swarms;
	app.daemons[id] = daemon;
	return daemon;
};

let client: QueryClient;
const draw = (node: ReactNode) => {
	const view = render(<QueryClientProvider client={client}>{node}</QueryClientProvider>);
	return { ...view, redraw: (next: ReactNode) => view.rerender(<QueryClientProvider client={client}>{next}</QueryClientProvider>) };
};
const group = (name: string) => screen.getByRole("region", { name });
const rows = (name: string) => within(group(name)).getAllByRole("button").filter((button) => button.dataset.swarm);
const row = (goal: string) => screen.getByText(goal).closest("button")!;

beforeEach(() => {
	app.remote = [];
	useGoalAgainStore.setState({ asked: undefined });
	vi.useFakeTimers({ shouldAdvanceTime: true, now: NOW });
	client = new QueryClient();
	resetSwarmList();
	app.navigate.mockReset();
	app.back.mockReset();
	Object.assign(app, { daemons: {}, connected: [], saved: [], calls: [], artifacts: [], prs: [], unreadableDiffs: [] });
	load(session("orch", { kind: "orchestrator" }), session("w1"));
});
afterEach(() => vi.useRealTimers());

describe("See all swarms", () => {
	it("groups what waits, what runs and what ended", async () => {
		computer("local", [
			running({ id: "a", goal: "Waiting goal", workers: [worker({ sessionId: "w1", state: "working" })] }),
			running({ id: "b", goal: "Running goal", workers: [worker({ sessionId: "w2", state: "working" })] }),
			swarm({ id: "c", goal: "Ended goal" }),
		]);
		app.calls = [{ id: "call-1", title: "Keep the old filter?", state: "needs_you", hostId: "h_here", ownerSessionId: "w1", raisedAt: at(5) }];
		draw(<SwarmsView />);

		await screen.findByText("Ended goal");
		expect(rows("Waiting for you")).toHaveLength(1);
		expect(row("Waiting goal")).toHaveTextContent("Storefront · 2:00 PM · Keep the old filter?");
		expect(row("Waiting goal")).toHaveTextContent("Needs you");
		expect(rows("In progress")).toHaveLength(1);
		expect(row("Running goal")).toHaveTextContent("Working");
		expect(rows("Past swarms")).toHaveLength(1);
		expect(row("Ended goal")).toHaveTextContent("Finished");
	});

	it("shows twelve past swarms, then every one of 240 on Show all", async () => {
		computer("local", Array.from({ length: 240 }, (_, index) => swarm({ id: `s${index}`, goal: `Goal ${index}`, requestedAt: at(100 + index) })));
		draw(<SwarmsView />);

		const more = await screen.findByRole("button", { name: "Show all 240 past swarms" });
		expect(rows("Past swarms")).toHaveLength(12);
		await userEvent.click(more);
		await waitFor(() => expect(rows("Past swarms")).toHaveLength(240));
		expect(screen.queryByRole("button", { name: /Show all/ })).not.toBeInTheDocument();
	});

	it("says on a failed swarm's row which worker failed and why", async () => {
		computer("local", [swarm({ goal: "Failed goal", state: "failed", reason: `worker w1 failed: ${STALL}`, workers: [worker({ state: "failed", reason: STALL })] })]);
		draw(<SwarmsView />);
		await screen.findByText("Failed goal");
		expect(row("Failed goal")).toHaveTextContent("Storefront · 2:00 PM · Keyboard review: stopped responding. Nothing came from it for 15 minutes.");
	});

	it("names the workers on a failed swarm's row when no plain message covers the error", async () => {
		computer("local", [swarm({ goal: "Failed goal", state: "failed", reason: `worker w1 failed: ${UNREADABLE}`, workers: [worker({ state: "failed", reason: UNREADABLE })] })]);
		draw(<SwarmsView />);
		await screen.findByText("Failed goal");
		expect(row("Failed goal")).toHaveTextContent(/Storefront · 2:00 PM · Keyboard reviewFailed$/);
	});

	it("narrows by state and by the find box, and clears both when nothing matches", async () => {
		computer("local", [swarm({ id: "a", goal: "Finished filter" }), swarm({ id: "b", goal: "Stopped banner", state: "stopped" }), running({ id: "c", goal: "Running search" })]);
		draw(<SwarmsView />);
		await screen.findByText("Finished filter");

		await userEvent.click(screen.getByRole("button", { name: "Stopped" }));
		await waitFor(() => expect(screen.queryByText("Finished filter")).not.toBeInTheDocument());
		expect(screen.getByText("Stopped banner")).toBeInTheDocument();
		expect(screen.queryByText("Running search")).not.toBeInTheDocument();

		await userEvent.click(screen.getByRole("button", { name: "Active" }));
		await screen.findByText("Running search");
		expect(screen.queryByText("Stopped banner")).not.toBeInTheDocument();

		await userEvent.type(screen.getByRole("searchbox", { name: "Find a swarm" }), "nothing like this");
		await screen.findByText("No matches");
		await userEvent.click(screen.getByRole("button", { name: "Clear filters" }));
		await screen.findByText("Finished filter");
		expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
		expect(screen.getByRole("searchbox", { name: "Find a swarm" })).toHaveFocus();
	});

	it.each(["gone", "no-count"] as const)("says none are recorded where the service is too old (%s)", async (recordRoute) => {
		computer("local", [swarm()]).recordRoute = recordRoute;
		draw(<SwarmsView />);
		expect(await screen.findByText("No swarms recorded yet")).toBeInTheDocument();
	});

	it("merges a second computer and leaves out one whose service is too old", async () => {
		computer("local", [swarm({ id: "a", goal: "Here goal" })]);
		computer("h_near", [swarm({ id: "b", goal: "Near goal" })]);
		computer("h_old", [swarm({ id: "c", goal: "Old goal" })]).recordRoute = "gone";
		app.saved = [{ hostId: "h_near", label: "Near" }, { hostId: "h_old", label: "Old" }];
		app.connected = ["h_near", "h_old"];
		const view = draw(<SwarmsView />);

		await screen.findByText("Near goal");
		expect(screen.getByText("Here goal")).toBeInTheDocument();
		expect(screen.queryByText("Old goal")).not.toBeInTheDocument();

		await userEvent.click(row("Near goal"));
		expect(app.navigate).toHaveBeenCalledWith({ to: "/swarms/$swarmId", params: { swarmId: "b" }, search: { host: "h_near" }, state: expect.anything() });
		view.unmount();
	});

	it("keeps an offline computer's rows as last seen", async () => {
		computer("local", []);
		computer("h_near", [running({ id: "b", goal: "Near goal" })]);
		app.saved = [{ hostId: "h_near", label: "Near" }];
		app.connected = ["h_near"];
		const view = draw(<SwarmsView />);
		await screen.findByText("Near goal");
		expect(row("Near goal")).toHaveTextContent("Working");

		app.connected = [];
		view.redraw(<SwarmsView />);
		await waitFor(() => expect(row("Near goal")).toHaveTextContent("Last seen working"));
	});

	it("filters, searches and shows all of what an offline computer last sent", async () => {
		computer("local", []);
		computer("h_near", [
			running({ id: "run", goal: "Near running" }),
			swarm({ id: "stop", goal: "Near stopped", state: "stopped", workers: [worker({ files: ["holiday-audit.csv"] })] }),
			...Array.from({ length: 14 }, (_, index) => swarm({ id: `d${index}`, goal: `Near done ${index}`, requestedAt: at(100 + index) })),
		]);
		app.saved = [{ hostId: "h_near", label: "Near" }];
		app.connected = ["h_near"];
		const view = draw(<SwarmsView />);
		await screen.findByText("Near stopped");
		app.connected = [];
		view.redraw(<SwarmsView />);

		await userEvent.click(screen.getByRole("button", { name: "Finished" }));
		await userEvent.click(await screen.findByRole("button", { name: "Show all 14 past swarms" }));
		expect(rows("Past swarms")).toHaveLength(14);
		expect(screen.queryByText("Near stopped")).not.toBeInTheDocument();

		await userEvent.click(screen.getByRole("button", { name: "Stopped" }));
		expect(rows("Past swarms")).toHaveLength(1);
		await userEvent.click(screen.getByRole("button", { name: "Active" }));
		expect(rows("In progress")).toHaveLength(1);

		await userEvent.click(screen.getByRole("button", { name: "All" }));
		// A file's name finds it, as the service's own search does.
		await userEvent.type(screen.getByRole("searchbox", { name: "Find a swarm" }), "HOLIDAY");
		await waitFor(() => expect(screen.queryByText("Near running")).not.toBeInTheDocument());
		expect(rows("Past swarms")).toHaveLength(1);
		expect(row("Near stopped")).toBeInTheDocument();
	});

	it("moves between rows with the arrows and returns to the row it opened", async () => {
		computer("local", [swarm({ id: "a", goal: "First goal", requestedAt: at(10) }), swarm({ id: "b", goal: "Second goal", requestedAt: at(20) })]);
		const view = draw(<SwarmsView />);
		await screen.findByText("Second goal");

		row("First goal").focus();
		await userEvent.keyboard("{ArrowDown}");
		expect(row("Second goal")).toHaveFocus();
		await userEvent.keyboard("{Home}");
		expect(row("First goal")).toHaveFocus();
		await userEvent.keyboard("{End}{Enter}");
		expect(app.navigate).toHaveBeenCalledWith({ to: "/swarms/$swarmId", params: { swarmId: "b" }, search: {}, state: expect.anything() });

		view.unmount();
		draw(<SwarmsView />);
		await waitFor(() => expect(row("Second goal")).toHaveFocus());
		await userEvent.keyboard("{Escape}");
		expect(app.back).toHaveBeenCalledTimes(1);
	});
});

describe("all matches for Search's words", () => {
	const box = () => screen.getByRole("searchbox", { name: "Find a swarm" });
	const search = (query: string) =>
		renderHook(() => useSwarmPaletteItems({ enabled: true, query }), { wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider> }).result;
	const sizes = (count: number, make: (overrides: Partial<Swarm>) => Swarm, name: string) =>
		Array.from({ length: count }, (_, index) => make({ id: `${name}${index}`, goal: `Size ${name} ${index}`, requestedAt: at(100 + index) }));
	const picked = (words: string) => act(() => showSwarmMatches(words));

	it("counts what waits, what runs and what ended, on every computer", async () => {
		computer("local", [running({ id: "asks", goal: "Size question" }), ...sizes(2, running, "run"), ...sizes(3, swarm, "past"), swarm({ id: "x", goal: "Colour" })]);
		app.calls = [{ id: "call-1", title: "Which size?", state: "needs_you", hostId: "h_here", ownerSessionId: "w1", raisedAt: at(5) }];
		const here = search("size");
		await waitFor(() => expect(here.current.rows).toHaveLength(6));
		expect(here.current.rows.map((row) => row.id)).not.toContain("global-swarms");

		app.connected = ["far"];
		computer("far", sizes(1, swarm, "far"));
		const both = search("size");
		await waitFor(() => expect(both.current.rows).toHaveLength(7));
		expect(both.current.rows.at(-1)).toMatchObject({ id: "global-swarms", title: "Search all swarms" });
	});

	it("shows them all, whatever filter, words, place or row an earlier visit left", async () => {
		computer("local", [...sizes(8, swarm, "past"), swarm({ id: "x", goal: "Colour", state: "stopped" })]);
		useSwarmListStore.setState({ filter: "stopped", search: "colour", allPast: true, scrollTop: 300, openedKey: "past3", openedFrom: "list", returning: true });
		picked("size");
		expect(useSwarmListStore.getState()).toMatchObject({ openedKey: undefined, openedFrom: "list", returning: false, scrollTop: 0, allPast: false });
		draw(<SwarmsView />);

		await waitFor(() => expect(rows("Past swarms")).toHaveLength(8));
		expect(screen.queryByText("Colour")).not.toBeInTheDocument();
		expect(box()).toHaveValue("size");
		expect(screen.getByRole("button", { name: "All" })).toHaveAttribute("aria-pressed", "true");
		await waitFor(() => expect(box()).toHaveFocus());
	});

	it("shows them on the page already open, from its top, once Search has closed", async () => {
		computer("local", [...sizes(8, swarm, "past"), swarm({ id: "x", goal: "Colour" })]);
		useSwarmListStore.setState({ search: "colour" });
		const { container } = draw(<SwarmsView />);
		await screen.findByText("Colour");
		const scroller = container.querySelector(".overflow-y-auto")!;
		scroller.scrollTop = 300;

		act(() => useUiStore.setState({ isCommandPaletteOpen: true }));
		picked("size");
		await waitFor(() => expect(rows("Past swarms")).toHaveLength(8));
		// Search still has the keyboard.
		expect(box()).not.toHaveFocus();
		act(() => useUiStore.setState({ isCommandPaletteOpen: false }));

		await waitFor(() => expect(box()).toHaveFocus());
		expect(box()).toHaveValue("size");
		expect(scroller.scrollTop).toBe(0);
	});

	it("takes the keyboard only when Search sent it", async () => {
		computer("local", sizes(2, swarm, "past"));
		picked("size");
		const first = draw(<SwarmsView />);
		await waitFor(() => expect(box()).toHaveFocus());
		first.unmount();

		draw(<SwarmsView />);
		await screen.findByText("Size past 0");
		await act(() => vi.advanceTimersByTimeAsync(50));
		expect(box()).not.toHaveFocus();
	});
});

describe("a swarm's page", () => {
	const page = async (value: Swarm, hostId?: string) => {
		computer(hostId ?? "local", [value]);
		const view = draw(<SwarmRecordView hostId={hostId} swarmId={value.id} />);
		await screen.findByRole("heading", { level: 2, name: value.goal });
		return view;
	};

	it("shows the goal, who asked, when, the reply and each worker's tokens", async () => {
		await page(
			swarm({
				result: "Both sizes filter now.",
				workers: [
					worker({ usage: { inputTokens: 20_000, outputTokens: 1_500, exact: true } }),
					worker({ sessionId: "w2", name: "Small screens", state: "failed", reasonCode: "never_started", reason: "Agent unavailable" }),
				],
			}),
		);

		expect(screen.getByText("Storefront")).toBeInTheDocument();
		expect(screen.getByText("You asked in Wishlist work")).toBeInTheDocument();
		expect(screen.getByText("Today · 2:00 PM – 2:15 PM")).toBeInTheDocument();
		expect(screen.getByText("Both sizes filter now.")).toBeInTheDocument();
		const workers = group("Workers");
		// The refused worker never ran, so the total is still the whole.
		expect(workers).toHaveTextContent("21,500 tokens");
		expect(workers).not.toHaveTextContent("Partial");
		expect(workers).toHaveTextContent("Didn’t start");
		expect(screen.getByRole("button", { name: "Swarms" })).toHaveFocus();

		const usage = within(workers).getByRole("button", { name: /Keyboard review/ });
		await userEvent.click(usage);
		expect(workers).toHaveTextContent("Input 20,000 tokens");
		expect(workers).toHaveTextContent("Output 1,500 tokens");
		await userEvent.keyboard("{Escape}");
		expect(workers).not.toHaveTextContent("Input 20,000 tokens");
		expect(usage).toHaveFocus();
		await userEvent.keyboard("{Escape}");
		expect(app.navigate).toHaveBeenCalledWith({ to: "/swarms" });
	});

	it("says why it failed, and on a worker that never started why it did not", async () => {
		const reason = "Launch did not complete; not retried, because the worker may already have received its prompt. Re-add the task if it still needs doing. Cause: The project credential was rejected";
		await page(
			swarm({
				state: "failed",
				reason: `backlog task task-9 failed: ${reason}`,
				workers: [worker(), worker({ sessionId: undefined, backlogTaskId: "task-9", name: "Small screens", state: "failed", reasonCode: "never_started", reason })],
			}),
		);
		expect(screen.getByText("Small screens: didn't start. The project credential was rejected.")).toBeInTheDocument();
		expect(group("Workers")).toHaveTextContent("Claude Code · The project credential was rejected. Not retried: it may already have its task.");
	});

	it("says only that it failed, and that a worker did not start, when no plain message covers the errors", async () => {
		await page(
			swarm({
				state: "failed",
				reason: `worker w1 failed: ${UNREADABLE}`,
				workers: [worker({ state: "failed", reason: UNREADABLE }), worker({ sessionId: undefined, name: "Small screens", agent: "codex", state: "failed", reasonCode: "never_started", reason: "spawn worker: exit status 128" })],
			}),
		);
		expect(screen.getByText("Failed")).toBeInTheDocument();
		expect(group("Workers")).toHaveTextContent(/Small screensCodexDidn’t start$/);
		expect(document.body).not.toHaveTextContent(/ACP|exit status/);
	});

	it("names the session that asked", async () => {
		await page(swarm({ askedByName: "Release planning", startedInSessionId: undefined }));
		expect(screen.getByText("Release planning").closest("p")).toHaveTextContent("Storefront·Asked by Release planning");
	});

	it("says a goal came from New task, and only that the reader asked where the chat is not known", async () => {
		await page(swarm({ startedFrom: "new_task", startedInSessionId: undefined, startedInName: undefined }));
		expect(screen.getByText("You asked in New task")).toBeInTheDocument();
		computer("local", [swarm({ id: "sw2", goal: "Older goal", startedInName: undefined })]);
		draw(<SwarmRecordView swarmId="sw2" />);
		expect(await screen.findByText("You asked")).toBeInTheDocument();
	});

	it("opens a file's words in place and says which file is gone", async () => {
		app.artifacts = [{ sessionId: "w1", path: "notes.md", kind: "markdown", rawUrl: "http://files.test/notes.md", updatedAt: at(40) }];
		const fetched = vi.spyOn(globalThis, "fetch").mockResolvedValue(new Response("Both sizes work."));
		await page(swarm({ workers: [worker({ files: ["notes.md", "lost.md"] })] }));
		const files = group("Files");

		expect(within(files).getByText("File unavailable")).toBeInTheDocument();
		const open = within(files).getByRole("button", { name: "Open" });
		await userEvent.click(open);
		expect(await within(files).findByText("Both sizes work.")).toBeInTheDocument();
		expect(open).toHaveTextContent("Close");
		await userEvent.keyboard("{Escape}");
		expect(within(files).queryByText("Both sizes work.")).not.toBeInTheDocument();
		expect(open).toHaveFocus();
		fetched.mockRestore();
	});

	it("reads a diff in the page, and links to GitHub where it cannot", async () => {
		const pull = (number: number) => ({ number, title: `Change ${number}`, url: `https://github.com/acme/shop/pull/${number}` });
		app.prs = [1, 2].map((number) => ({ ...pull(number), headSha: "abc", sourceBranch: "work" }));
		app.unreadableDiffs = [2];
		await page(swarm({ workers: [worker({ pullRequests: [pull(1), pull(2)] }), worker({ sessionId: "deleted", name: "Gone", reasonCode: "session_deleted", pullRequests: [pull(3)] })] }));
		const pulls = group("Pull requests");

		await userEvent.click(await within(pulls).findByRole("button", { name: "View diff" }));
		expect(within(pulls).getByText("the changed files")).toBeInTheDocument();
		await waitFor(() => expect(within(pulls).getAllByRole("link", { name: "Open on GitHub" }).map((link) => link.getAttribute("href"))).toEqual([pull(2).url, pull(3).url]));
	});

	it("offers the same goal's running swarm, in its chat's side panel", async () => {
		load(session("orch", { kind: "orchestrator", mode: "chat" }), session("w1"));
		const ended = swarm({ state: "stopped" });
		computer("local", [ended, running({ id: "again", goal: "Add a size  filter to the wishlist.", requestedAt: at(5) }), running({ id: "other", goal: "Something else." })]);
		draw(<SwarmRecordView swarmId={ended.id} />);

		expect(await screen.findByRole("button", { name: "View active swarm" })).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Use goal again" })).not.toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "View active swarm" }));
		expect(useSwarmStore.getState().chosen.orch).toBe("again");
		expect(app.navigate).toHaveBeenCalledTimes(1);
		// A chat not opened before sets itself up as it loads: the panel asked for stays in front.
		useUiStore.getState().initializeInspectorSession("orch", false, true);
		expect(useUiStore.getState().inspectorSessions.orch?.view).toBe("swarm");
	});

	it("opens the running swarm's own page where its session has no chat view", async () => {
		load(session("orch", { kind: "orchestrator", mode: "tui" }), session("w1"));
		const ended = swarm({ state: "stopped" });
		computer("local", [ended, running({ id: "again", requestedAt: at(5) })]);
		draw(<SwarmRecordView swarmId={ended.id} />);

		await userEvent.click(await screen.findByRole("button", { name: "View active swarm" }));
		expect(app.navigate).toHaveBeenCalledWith({ to: "/swarms/$swarmId", params: { swarmId: "again" }, search: {} });
	});

	it("offers the running swarm, not a new run, while its own worker still works", async () => {
		load(session("orch", { kind: "orchestrator", mode: "chat" }), session("w1"));
		await page(swarm({ state: "stopped", workers: [worker({ state: "working" })] }));

		await userEvent.click(await screen.findByRole("button", { name: "View active swarm" }));

		expect(useSwarmStore.getState().chosen.orch).toBe("sw1");
		expect(screen.queryByRole("button", { name: "Use goal again" })).not.toBeInTheDocument();
	});

	it("offers neither where its own worker still works and it has no chat to show it", async () => {
		load(session("orch", { kind: "orchestrator", mode: "tui" }), session("w1"));
		await page(swarm({ state: "stopped", workers: [worker({ state: "working" })] }));
		await waitFor(() => expect(screen.queryByRole("button", { name: "Use goal again" })).not.toBeInTheDocument());

		expect(screen.queryByRole("button", { name: "View active swarm" })).not.toBeInTheDocument();
	});

	it("offers to use an ended goal again, in New task for its project", async () => {
		await page(swarm({ state: "stopped" }));
		await userEvent.click(await screen.findByRole("button", { name: "Use goal again" }));
		expect(useGoalAgainStore.getState().asked?.swarm.id).toBe("sw1");
		expect(useUiStore.getState().newTaskRequest).toMatchObject({ projectId: "storefront" });
	});

	it.each([
		["a swarm still running", () => running()],
		["a swarm whose project was removed", () => swarm({ projectId: "gone" })],
	])("offers no goal to use again for %s", async (_name, make) => {
		await page(make());
		expect(screen.queryByRole("button", { name: "Use goal again" })).not.toBeInTheDocument();
	});

	it("offers no running swarm where none has the same goal", async () => {
		await page(swarm({ state: "stopped" }));
		expect(screen.queryByRole("button", { name: "View active swarm" })).not.toBeInTheDocument();
	});

	it("says who stopped it", async () => {
		await page(swarm({ state: "stopped" }));
		expect(screen.getByText("Stopped by you")).toBeInTheDocument();
	});

	it("shows the question that waits, with a way to its decision", async () => {
		app.calls = [{ id: "call-1", title: "Keep the old filter?", state: "needs_you", hostId: "h_here", ownerSessionId: "w1", raisedAt: at(5) }];
		await page(running());

		expect(within(group("Decision needed")).getByText("Keep the old filter?")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Open decision" }));
		expect(app.navigate).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "call-1" } });
	});

	it("offers no goal to use again while its computer is offline", async () => {
		app.saved = [{ hostId: "h_near", label: "Near" }];
		app.connected = ["h_near"];
		app.remote = [{ id: "storefront", hostId: "h_near", name: "Storefront", path: "/s", sessions: [] }];
		const value = swarm({ state: "stopped" });
		const view = await page(value, "h_near");
		expect(await screen.findByRole("button", { name: "Use goal again" })).toBeInTheDocument();

		app.connected = [];
		view.redraw(<SwarmRecordView hostId="h_near" swarmId={value.id} />);
		await waitFor(() => expect(screen.queryByRole("button", { name: "Use goal again" })).not.toBeInTheDocument());
	});

	it("keeps what it read when the computer goes offline, and holds Open chat", async () => {
		app.saved = [{ hostId: "h_near", label: "Near" }];
		app.connected = ["h_near"];
		const value = running();
		const view = await page(value, "h_near");

		app.connected = [];
		view.redraw(<SwarmRecordView hostId="h_near" swarmId={value.id} />);
		expect(await screen.findByText("Offline. Current status is unknown.")).toBeInTheDocument();
		expect(group("Workers")).toHaveTextContent("Status unknown");
		expect(screen.getByRole("button", { name: "Open chat" })).toBeDisabled();
	});

	it("goes back to Search, with its words, from a page Search opened", async () => {
		useSwarmListStore.setState({ openedSearch: "wishlist" });
		openSwarmRecord(app.navigate, { swarm: swarm(), offline: false }, "search");
		await page(swarm());
		await userEvent.click(screen.getByRole("button", { name: "Search" }));
		expect(app.back).toHaveBeenCalledTimes(1);
		expect(useUiStore.getState().isCommandPaletteOpen).toBe(true);
		expect(useSwarmListStore.getState().paletteQuery).toBe("wishlist");
		useUiStore.getState().setCommandPaletteOpen(false);
	});

	it("keeps its own way back after Search opened another swarm from it", async () => {
		openSwarmRecord(app.navigate, { swarm: swarm(), offline: false }, "home");
		const first = app.navigate.mock.lastCall![0];
		openSwarmRecord(app.navigate, { swarm: swarm({ id: "sw2" }), offline: false }, "search");
		// Going back from the second swarm puts the first one's entry in view again.
		app.navigate(first);

		await page(swarm());
		await userEvent.click(screen.getByRole("button", { name: "Home" }));
		expect(app.back).toHaveBeenCalledTimes(1);
		expect(useSwarmListStore.getState()).toMatchObject({ openedKey: "sw1", openedFrom: "home", returning: true, paletteQuery: undefined });
	});

	it("is not opened again while on screen, so no second entry is added", async () => {
		const open = (id: string, hostId?: string) => openSwarmRecord(app.navigate, { swarm: swarm({ id }), hostId, offline: false }, "search");
		const view = await page(swarm());

		open("sw1");
		expect(app.navigate).not.toHaveBeenCalled();
		// Another swarm, or one with the same id on another computer, still opens.
		open("sw2");
		open("sw1", "h_near");
		expect(app.navigate).toHaveBeenCalledTimes(2);
		view.unmount();
		open("sw1");
		expect(app.navigate).toHaveBeenCalledTimes(3);
	});

	it("says when there is no such record", async () => {
		computer("local", []);
		draw(<SwarmRecordView swarmId="nothing" />);
		expect(await screen.findByText("This swarm isn’t recorded here.")).toBeInTheDocument();
	});
});

describe("swarms on Home", () => {
	const homeRows = () => rows("Swarms");

	it("shows three rows, what waits first, then what runs, then what ended", async () => {
		computer("local", [
			swarm({ id: "new", goal: "Ended just now", requestedAt: at(2) }),
			swarm({ id: "old", goal: "Ended before", requestedAt: at(200) }),
			running({ id: "run", goal: "Running goal", requestedAt: at(30), workers: [worker({ sessionId: "w2", state: "working" })] }),
			running({ id: "ask", goal: "Waiting goal", requestedAt: at(90) }),
		]);
		app.calls = [{ id: "call-1", title: "Keep the old filter?", state: "needs_you", hostId: "h_here", ownerSessionId: "w1", raisedAt: at(5) }];
		draw(<HomeSwarms />);

		await screen.findByText("Ended just now");
		await waitFor(() => expect(homeRows()[0]).toHaveTextContent("Waiting goal"));
		expect(homeRows().map((one) => one.dataset.swarm)).toEqual(["ask", "run", "new"]);
		expect(screen.queryByRole("button", { name: /decisions/ })).not.toBeInTheDocument();

		await userEvent.click(screen.getByRole("button", { name: "See all" }));
		expect(app.navigate).toHaveBeenCalledWith({ to: "/swarms" });
	});

	it("offers to show all that wait where more than three do", async () => {
		computer("local", ["a", "b", "c", "d"].map((id, index) => running({ id, goal: `Waiting ${id}`, requestedAt: at(10 + index), workers: [worker({ sessionId: id, state: "working" })] })));
		app.calls = ["a", "b", "c", "d"].map((id) => ({ id: `call-${id}`, title: `Question ${id}`, state: "needs_you", hostId: "h_here", ownerSessionId: id, raisedAt: at(5) }));
		load(session("orch", { kind: "orchestrator" }), ...["a", "b", "c", "d"].map((id) => session(id)));
		// The list was last left narrowed, which would hide some of them.
		useSwarmListStore.setState({ filter: "failed", search: "words" });
		draw(<HomeSwarms />);

		await userEvent.click(await screen.findByRole("button", { name: "Show all 4 waiting" }));
		expect(homeRows()).toHaveLength(3);
		expect(app.navigate).toHaveBeenCalledWith({ to: "/swarms" });
		expect(useSwarmListStore.getState()).toMatchObject({ filter: "all", search: "", allWaiting: true });
	});

	it.each(["ok", "gone", "no-count"] as const)("shows nothing where nothing is recorded or the service is older (%s)", async (recordRoute) => {
		const daemon = computer("local", recordRoute === "ok" ? [] : [swarm()]);
		daemon.recordRoute = recordRoute;
		const view = draw(<HomeSwarms />);
		await waitFor(() => expect(daemon.calls.length).toBeGreaterThan(1));
		await waitFor(() => expect(client.isFetching()).toBe(0));
		expect(view.container).toBeEmptyDOMElement();
	});

	it("opens a row's page, whose way back is Home, and takes the keyboard back to the row", async () => {
		computer("local", [swarm({ id: "a", goal: "First goal", requestedAt: at(10) }), swarm({ id: "b", goal: "Second goal", requestedAt: at(20) })]);
		const home = draw(<HomeSwarms />);
		await userEvent.click((await screen.findByText("Second goal")).closest("button")!);
		expect(app.navigate).toHaveBeenCalledWith({ to: "/swarms/$swarmId", params: { swarmId: "b" }, search: {}, state: expect.anything() });
		home.unmount();

		const page = draw(<SwarmRecordView swarmId="b" />);
		await userEvent.click(await screen.findByRole("button", { name: "Home" }));
		expect(app.back).toHaveBeenCalledTimes(1);
		page.unmount();

		draw(<HomeSwarms />);
		await waitFor(() => expect(row("Second goal")).toHaveFocus());
	});
});
