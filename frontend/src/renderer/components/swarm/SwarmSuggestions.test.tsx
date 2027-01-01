import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { writeChatComposerText, type ChatDraftScope } from "../../lib/chat-drafts";
import { useUiStore } from "../../stores/ui-store";
import { resetSwarmDaemon, swarmSends, type SwarmDaemon } from "../../test/swarm-daemon";
import { clearLexicalEditor, typeInLexicalEditor } from "../../test/lexical";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import { ChatComposer, type ChatComposerHandle } from "../chat/ChatComposer";
import { TooltipProvider } from "../ui/tooltip";
import { useNewTaskSwarm } from "./NewTaskSwarm";
import { SwarmBoxContext } from "./SwarmBoxContext";
import { setSwarmWorkers, useSwarmStore, type SwarmWorker } from "./swarm-request";

type Ask = {
	projectId: string;
	goal: string;
	signal: AbortSignal;
	answer: (...workers: SwarmWorker[]) => Promise<void>;
	refuse: (status: number, code: string, message: string, harness?: string) => Promise<void>;
	drop: () => Promise<void>;
};

const h = vi.hoisted(() => ({
	daemon: {} as SwarmDaemon,
	navigate: vi.fn(),
	workspaces: [] as WorkspaceSummary[],
	/** The project says it can be asked for suggestions. */
	offered: true,
	asks: [] as unknown[],
}));

const flush = () => act(async () => { await vi.advanceTimersByTimeAsync(30); });

vi.mock("../../lib/host-clients", async (original) => {
	const { swarmClient } = await import("../../test/swarm-daemon");
	type Options = { params: { path: { id: string } }; body: { goal: string }; signal: AbortSignal };
	const suggest = (options: Options) => new Promise((resolve, reject) => {
		options.signal.addEventListener("abort", () => reject(options.signal.reason));
		h.asks.push({
			projectId: options.params.path.id,
			goal: options.body.goal,
			signal: options.signal,
			answer: async (...workers: unknown[]) => { resolve({ data: { workers }, response: { status: 200 } }); await flush(); },
			refuse: async (status: number, code: string, message: string, harness?: string) => { resolve({ error: { code, message, details: harness ? { harness } : undefined }, response: { status } }); await flush(); },
			drop: async () => { reject(new TypeError("Failed to fetch")); await flush(); },
		});
	});
	return {
		...await original<typeof import("../../lib/host-clients")>(),
		clientForSessionHost: () => {
			const base = swarmClient(h.daemon);
			return {
				...base,
				POST: (path: string, options: never) => path === "/api/v1/projects/{id}/worker-suggestions" ? suggest(options) : base.POST(path, options),
			};
		},
	};
});
vi.mock("../../lib/telemetry", () => ({ captureRendererEvent: vi.fn(async () => undefined) }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => h.navigate }));
vi.mock("../../hooks/useWorkspaceQuery", async (original) => ({
	...await original<typeof import("../../hooks/useWorkspaceQuery")>(),
	useWorkspaceQuery: () => ({ data: h.workspaces }),
	useRemoteWorkspaces: () => ({ data: [] }),
}));
vi.mock("../../hooks/useProjectSettingsQuery", () => ({
	useProjectSettingsQuery: () => ({
		query: { data: { config: {}, ...(h.offered ? { workerSuggestions: true } : {}) }, refetch: async () => ({ data: { config: {} } }) },
		hostConnected: true,
	}),
}));
vi.mock("../../hooks/useDecisionInbox", () => ({ useDecisionInbox: () => ({ entries: [] }) }));
vi.mock("../../hooks/useAgentReadinessQuery", async (original) => ({
	...await original<typeof import("../../hooks/useAgentReadinessQuery")>(),
	useAgentReadinessQuery: () => ({ data: undefined }),
}));

const GOAL = "Add a print view to the reading list.";
const PRINT: SwarmWorker = { agent: "claude-code", task: "Build the print view." };
const TESTS: SwarmWorker = { agent: "codex", task: "Cover the print view with tests." };
const DOCS: SwarmWorker = { agent: "codex", task: "Write the print view's help page." };

let drafts = 0;
/** Two chats of one window. Each test has its own, as nothing may carry over. */
let scopes: [ChatDraftScope, ChatDraftScope];
const orchestrator = (over: Partial<WorkspaceSession> = {}) =>
	({ id: "orch-1", workspaceId: "proj-1", title: "orch-1", provider: "claude-code", kind: "orchestrator", mode: "chat", status: "idle", createdAt: "2026-01-01T00:00:00Z", ...over }) as WorkspaceSession;
const project = (sessions: WorkspaceSession[]) => [{ id: "proj-1", name: "Reading list", path: "/reading-list", sessions }] as WorkspaceSummary[];

function Box({ scope, projectId }: { scope: ChatDraftScope; projectId: string }) {
	const composerRef = useRef<ChatComposerHandle | null>(null);
	const { box } = useNewTaskSwarm({
		enabled: true, hostId: undefined, projectId, preparing: false, paused: false,
		composerRef, draftScope: scope, heldAttachments: [], stagedFrom: { origin: undefined, sessionId: undefined }, defaultAgent: "codex",
	});
	return (
		<SwarmBoxContext.Provider value={box}>
			<ChatComposer key={scope.sessionId} draftSessionId={scope.sessionId} draftSessionIncarnation={scope.incarnation} holdAttachments focusRef={composerRef} onSend={vi.fn()} />
		</SwarmBoxContext.Provider>
	);
}

function Page() {
	const [chat, setChat] = useState(0);
	const [at, setAt] = useState(0);
	return (
		<>
			<button type="button" onClick={() => setChat((at) => 1 - at)}>Other chat</button>
			{/* As on New task: the page and its draft stay, only the project changes. */}
			<button type="button" onClick={() => setAt((was) => 1 - was)}>Other project</button>
			<Box scope={scopes[chat]!} projectId={at ? "proj-2" : "proj-1"} />
		</>
	);
}

function renderPage({ text = GOAL, on = false, workers }: { text?: string; on?: boolean; workers?: SwarmWorker[] } = {}) {
	writeChatComposerText(scopes[0], text);
	if (on) useSwarmStore.setState({ on: { [scopes[0].sessionId]: true } });
	if (workers) setSwarmWorkers(scopes[0].sessionId, workers);
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const page = () => <QueryClientProvider client={client}><TooltipProvider><Page /></TooltipProvider></QueryClientProvider>;
	const view = render(page());
	return { ...view, redraw: () => view.rerender(page()), user: userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) }) };
}

type User = ReturnType<typeof userEvent.setup>;
const idle = (ms: number) => act(async () => { await vi.advanceTimersByTimeAsync(ms); });
/** Longer than the wait before a run starts by itself. */
const wait = () => idle(1700);
const press = (user: User, name: string | RegExp) => user.click(screen.getByRole("button", { name }));
const button = (name: string) => screen.queryByRole("button", { name });
const messageBox = () => screen.getByRole("combobox", { name: "Message the agent", hidden: true });
const type = async (text: string) => { await typeInLexicalEditor(messageBox(), text); await flush(); };
const erase = async () => { await act(async () => clearLexicalEditor(messageBox())); await flush(); };
const asks = () => h.asks as Ask[];
const lastAsk = () => asks().at(-1)!;
const tasks = () => screen.queryAllByRole("textbox", { name: /^Worker \d+ task$/ }).map((box) => (box as HTMLTextAreaElement).value);
const suggestionButtons = () => ["Suggest workers", "Suggest again", "Stop suggesting"].filter((name) => button(name));

async function turnOn(user: User) {
	await flush();
	await press(user, "Add");
	await user.click(await screen.findByRole("menuitem", { name: /^Start swarm/ }));
	await flush();
}

async function turnOff(user: User) {
	await press(user, "Swarm mode is on. Turn it off");
	await flush();
}

/** Swarm turned on with a goal, and its one run answered. */
async function suggested(user: User, ...workers: SwarmWorker[]) {
	await turnOn(user);
	await wait();
	await lastAsk().answer(...(workers.length ? workers : [PRINT, TESTS]));
}

beforeEach(() => {
	vi.useFakeTimers({ shouldAdvanceTime: true });
	window.localStorage.clear();
	drafts += 1;
	scopes = [{ sessionId: `draft-${drafts}-a`, incarnation: "1" }, { sessionId: `draft-${drafts}-b`, incarnation: "1" }];
	useSwarmStore.setState({ requests: {}, busy: {}, looked: {}, sent: {}, discarded: {}, on: {}, workers: {} });
	resetSwarmDaemon(h.daemon);
	h.workspaces = project([orchestrator()]);
	h.offered = true;
	h.asks = [];
});

afterEach(() => {
	vi.useRealTimers();
	useUiStore.getState().closeSettings();
});

describe("a run by itself", () => {
	it("starts 1.5 s after Swarm is turned on with a goal and no rows, once", async () => {
		const { user } = renderPage();
		await turnOn(user);

		await idle(900);
		expect(asks()).toHaveLength(0);
		// Nothing new shows before it starts.
		expect(suggestionButtons()).toEqual([]);
		await wait();

		expect(asks()).toHaveLength(1);
		expect(lastAsk()).toMatchObject({ projectId: "proj-1", goal: GOAL });
		expect(button("Stop suggesting")).toBeInTheDocument();
		await lastAsk().answer(PRINT, TESTS);
		expect(tasks()).toEqual([PRINT.task, TESTS.task]);
		await wait();
		expect(asks()).toHaveLength(1);
		// The goal is the same, so nothing new is offered.
		expect(suggestionButtons()).toEqual([]);
		// Said once to a screen reader; nothing more shows.
		expect(screen.getByText("2 workers")).toHaveClass("sr-only");
	});

	it("counts a box turned on empty and then typed into, from the last key", async () => {
		const { user } = renderPage({ text: "" });
		await turnOn(user);
		await wait();
		expect(asks()).toHaveLength(0);

		await type("Add a print");
		await idle(900);
		await type(" view.");
		await idle(900);
		expect(asks()).toHaveLength(0);
		await wait();

		expect(asks()).toHaveLength(1);
		expect(lastAsk().goal).toBe("Add a print view.");
	});

	it("is ended by typing, and does not start again until Swarm is turned off and on", async () => {
		const { user } = renderPage();
		await turnOn(user);
		await wait();
		const first = lastAsk();

		await type(" In colour.");

		expect(first.signal.aborted).toBe(true);
		expect(suggestionButtons()).toEqual([]);
		await first.answer(PRINT);
		expect(tasks()).toEqual([]);
		await wait();
		expect(button("Suggest workers")).toBeInTheDocument();
		expect(asks()).toHaveLength(1);

		await turnOff(user);
		await turnOn(user);
		await wait();
		expect(asks()).toHaveLength(2);
		expect(lastAsk().goal).toBe(`${GOAL} In colour.`);
	});

	it("does not start for a restored draft, which offers Suggest workers", async () => {
		const { user } = renderPage({ on: true });
		await wait();

		expect(asks()).toHaveLength(0);
		await press(user, "Suggest workers");
		expect(lastAsk().goal).toBe(GOAL);
		await lastAsk().answer(PRINT);
		expect(tasks()).toEqual([PRINT.task]);
		// Kept with the rows, so that a restart offers nothing over an unchanged goal.
		expect(window.localStorage.getItem("ao.swarm.goals.v1")).toContain(GOAL);
	});

	it("keeps the turn-on over a project change, which ends a run that is going", async () => {
		const { user } = renderPage();
		await turnOn(user);
		await idle(500);

		await press(user, "Other project");
		await wait();
		expect(asks()).toHaveLength(1);
		expect(lastAsk()).toMatchObject({ projectId: "proj-2", goal: GOAL });

		await press(user, "Other project");
		expect(lastAsk().signal.aborted).toBe(true);
		await wait();
		expect(asks()).toHaveLength(1);
		expect(button("Suggest workers")).toBeInTheDocument();
	});

	it("offers Suggest again in another project, whose rows were made for the first", async () => {
		const { user } = renderPage();
		await suggested(user);
		expect(suggestionButtons()).toEqual([]);

		await press(user, "Other project");
		expect(tasks()).toEqual([PRINT.task, TESTS.task]);
		expect(suggestionButtons()).toEqual(["Suggest again"]);
		await wait();
		expect(asks()).toHaveLength(1);

		// Back in the project they were made for, they fit again.
		await press(user, "Other project");
		expect(suggestionButtons()).toEqual([]);

		await press(user, "Other project");
		await press(user, "Suggest again");
		expect(lastAsk()).toMatchObject({ projectId: "proj-2", goal: GOAL });
		await lastAsk().answer(DOCS);
		expect(tasks()).toEqual([DOCS.task]);
		expect(suggestionButtons()).toEqual([]);
	});

	it("keeps the row whose agent menu is open when a run lands", async () => {
		const { user } = renderPage();
		await suggested(user);
		await type(" In colour.");
		await wait();
		await press(user, "Suggest again");

		// The menu is drawn outside its row, and takes the focus there.
		await press(user, "Worker 2 agent");
		await lastAsk().answer(DOCS);
		await user.click(screen.getByRole("menuitem", { name: /^Claude Code/ }));
		await flush();

		expect(tasks()).toEqual([DOCS.task, TESTS.task]);
		expect(useSwarmStore.getState().workers[scopes[0].sessionId]?.[1]).toMatchObject({ agent: "claude-code", task: TESTS.task });
	});

	it("does not start after the chat was switched away and back", async () => {
		const { user } = renderPage({ text: "" });
		await turnOn(user);

		await press(user, "Other chat");
		await flush();
		await press(user, "Other chat");
		await flush();
		await type(GOAL);
		await wait();

		expect(asks()).toHaveLength(0);
		expect(button("Suggest workers")).toBeInTheDocument();
	});

	it("replaces untouched suggested rows when Swarm is turned on again", async () => {
		const { user } = renderPage();
		await suggested(user);

		await turnOff(user);
		await turnOn(user);
		await wait();

		expect(asks()).toHaveLength(2);
		await lastAsk().answer(DOCS);
		expect(tasks()).toEqual([DOCS.task]);
	});

	it.each([
		["a row added by hand", async (user: User) => press(user, "Add worker")],
		["an edited row", async (user: User) => user.type(screen.getByRole("textbox", { name: "Worker 1 task" }), " Today.")],
	])("does not start with %s", async (_name, touch) => {
		const { user } = renderPage();
		await suggested(user);
		await turnOff(user);
		await turnOn(user);
		await touch(user);

		await wait();

		expect(asks()).toHaveLength(1);
	});

	it("does not start for /compact, which is no goal", async () => {
		const { user } = renderPage({ text: "/compact" });
		await turnOn(user);
		await wait();

		expect(asks()).toHaveLength(0);
		expect(suggestionButtons()).toEqual([]);
	});
});

describe("asking again", () => {
	it("is offered only once the goal has changed, and keeps added and edited rows", async () => {
		const { user } = renderPage();
		await suggested(user);
		await user.type(screen.getByRole("textbox", { name: "Worker 2 task" }), " Today.");
		await press(user, "Add worker");
		await user.type(screen.getByRole("textbox", { name: "Worker 3 task" }), "Check it on paper.");
		expect(suggestionButtons()).toEqual([]);

		await type(" In colour");
		await idle(900);
		await type(".");
		await idle(900);
		expect(suggestionButtons()).toEqual([]);
		await wait();
		expect(suggestionButtons()).toEqual(["Suggest again"]);
		await press(user, "Suggest again");
		expect(lastAsk().goal).toBe(`${GOAL} In colour.`);
		await lastAsk().answer(DOCS, PRINT);
		// The control had the focus and went, so the goal takes it.
		expect(messageBox()).toHaveFocus();
		expect(tasks()).toEqual([DOCS.task, `${TESTS.task} Today.`, "Check it on paper.", PRINT.task]);
		expect(suggestionButtons()).toEqual([]);
	});

	it("goes away when the goal is put back as it was", async () => {
		const { user } = renderPage();
		await suggested(user);
		await type("!");
		await wait();
		await press(user, "Suggest again");

		await erase();
		await type(GOAL);
		expect(lastAsk().signal.aborted).toBe(true);
		await wait();

		expect(suggestionButtons()).toEqual([]);
	});

	it("leaves the row being written in place when the answer lands", async () => {
		const { user } = renderPage();
		await suggested(user, PRINT, TESTS);
		await type("!");
		await wait();
		await press(user, "Suggest again");
		await press(user, "Add worker");
		const mine = screen.getByRole("textbox", { name: "Worker 3 task" });
		await user.type(mine, "Check");

		await lastAsk().answer(DOCS);

		expect(mine).toHaveFocus();
		expect(tasks()).toEqual([DOCS.task, "Check"]);
	});
});

describe("a run that ends without rows", () => {
	it("is stopped by Stop suggesting, with Send on the whole time", async () => {
		const { user } = renderPage();
		await turnOn(user);
		await wait();
		expect(screen.getByRole("button", { name: "Send and start swarm" })).toBeEnabled();
		const first = lastAsk();

		await press(user, "Stop suggesting");

		expect(first.signal.aborted).toBe(true);
		expect(button("Suggest workers")).toBeInTheDocument();
		await first.answer(PRINT);
		expect(tasks()).toEqual([]);
	});

	it("offers Suggest again after a run by itself over suggested rows is stopped", async () => {
		const { user } = renderPage();
		await suggested(user);
		await turnOff(user);
		await turnOn(user);
		await wait();

		await press(user, "Stop suggesting");

		expect(suggestionButtons()).toEqual(["Suggest again"]);
		expect(tasks()).toEqual([PRINT.task, TESTS.task]);
	});

	it("is ended by turning Swarm off", async () => {
		const { user } = renderPage();
		await turnOn(user);
		await wait();

		await turnOff(user);

		expect(lastAsk().signal.aborted).toBe(true);
	});

	it("is ended by Send, and the next swarm starts with no rows and no earlier suggestion", async () => {
		const { user } = renderPage();
		await suggested(user);
		await type("!");
		await wait();
		await press(user, "Suggest again");
		const running = lastAsk();

		await press(user, "Send and start swarm");
		await flush();

		expect(running.signal.aborted).toBe(true);
		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		await running.answer(DOCS);
		await type("Add page numbers.");
		await turnOn(user);
		expect(tasks()).toEqual([]);
		await press(user, "Add worker");
		await wait();
		expect(asks()).toHaveLength(2);
		expect(suggestionButtons()).toEqual(["Suggest workers"]);
	});

	it("comes back with a refused send as rows a suggestion may still replace", async () => {
		h.daemon.send = { status: 409, code: "CHAT_SESSION_ENDED", message: "The chat has ended" };
		const { user } = renderPage();
		await suggested(user);

		await press(user, "Send and start swarm");
		await idle(500);

		expect(tasks()).toEqual([PRINT.task, TESTS.task]);
		expect(suggestionButtons()).toEqual([]);
		await type("!");
		await wait();
		await press(user, "Suggest again");
		await lastAsk().answer(DOCS);
		expect(tasks()).toEqual([DOCS.task]);
	});

	it("is ended by leaving the page", async () => {
		const { user, unmount } = renderPage();
		await turnOn(user);
		await wait();

		unmount();

		expect(lastAsk().signal.aborted).toBe(true);
	});

	it("is a reply with no worker in it, which keeps the rows and says nothing", async () => {
		const { user } = renderPage();
		await suggested(user);
		await turnOff(user);
		await turnOn(user);
		await wait();

		await lastAsk().answer();

		expect(tasks()).toEqual([PRINT.task, TESTS.task]);
		expect(button("Suggest again")).toBeInTheDocument();
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("is ended by switching to another chat", async () => {
		const { user } = renderPage();
		await turnOn(user);
		await wait();

		await press(user, "Other chat");

		expect(lastAsk().signal.aborted).toBe(true);
	});
});

describe("a run that fails", () => {
	async function failed(user: User, status: number, code: string, message: string) {
		await turnOn(user);
		await wait();
		await lastAsk().refuse(status, code, message);
	}

	it("says the service's reason on top of the box, until the goal changes", async () => {
		const { user } = renderPage();

		await failed(user, 503, "WORKER_SUGGESTIONS_TIMED_OUT", "Suggesting workers took too long");

		expect(screen.getByRole("alert")).toHaveTextContent("Suggesting workers took too long");
		expect(screen.getByRole("alert")).not.toContainElement(screen.queryByTestId("swarm-worker-rows"));
		expect(button("Suggest workers")).toBeInTheDocument();
		await type("!");
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("takes the reason away when the next run starts, and keeps the rows", async () => {
		const { user } = renderPage();
		await suggested(user);
		await type("!");
		await wait();
		await press(user, "Suggest again");
		await lastAsk().refuse(503, "WORKER_SUGGESTIONS_UNREADABLE", "The agent's reply could not be read");
		expect(tasks()).toEqual([PRINT.task, TESTS.task]);
		expect(screen.getByRole("alert")).toHaveTextContent("The agent's reply could not be read");

		await press(user, "Suggest again");

		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("says a lost connection too", async () => {
		const { user } = renderPage();
		await turnOn(user);
		await wait();

		await lastAsk().drop();

		expect(screen.getByRole("alert")).toHaveTextContent("Failed to fetch");
		expect(button("Suggest workers")).toBeInTheDocument();
	});

	it("says nothing when a newer request replaced it", async () => {
		const { user } = renderPage();

		await failed(user, 409, "WORKER_SUGGESTIONS_SUPERSEDED", "A newer request for this project replaced this one");

		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		expect(button("Suggest workers")).toBeInTheDocument();
	});

	it.each([undefined, "codex"])("sends a signed-out suggestion to its own login (%s)", async (harness) => {
		const { user } = renderPage();

		await turnOn(user);
		await wait();
		await lastAsk().refuse(409, "CHAT_AUTH_REQUIRED", "The agent is signed out", harness);

		const band = screen.getByTestId("login-band");
		expect(band).toHaveTextContent(harness ? "Codex is signed out" : "Claude Code is signed out");
		expect(band).not.toHaveTextContent("message");
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		await press(user, "Log in");
		// The login starts there, as it does from a chat's own band.
		expect(useUiStore.getState().settingsModal).toMatchObject({ section: "harness", focusAgentId: harness ?? "claude-code", startLogin: true });
		await type("!");
		expect(screen.queryByTestId("login-band")).not.toBeInTheDocument();
	});

	it("keeps the offer under the usage-limit strip, which the next run takes away", async () => {
		const { user } = renderPage();

		await failed(user, 409, "CHAT_USAGE_LIMITED", "The agent's account is at its usage limit");

		expect(screen.getByTestId("usage-limit-marker")).toHaveTextContent("Usage limit reached");
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		expect(suggestionButtons()).toEqual(["Suggest workers"]);
		await press(user, "Suggest workers");
		expect(screen.queryByTestId("usage-limit-marker")).not.toBeInTheDocument();
		expect(asks()).toHaveLength(2);
	});
});

describe("a suggestion refused for its usage limit, once the orchestrator is at one too", () => {
	/** Refused, then the orchestrator's own turn says until when; that time passes. */
	async function limitLifts(provider: WorkspaceSession["provider"]) {
		h.workspaces = project([orchestrator({ provider })]);
		const { user, redraw } = renderPage();
		await turnOn(user);
		await wait();
		await lastAsk().refuse(409, "CHAT_USAGE_LIMITED", "The agent's account is at its usage limit");
		h.workspaces = project([orchestrator({ provider, lastTurnFailure: { turnId: "turn-1", usageLimited: true } } as Partial<WorkspaceSession>)]);
		h.daemon.turns["orch-1"] = [{ id: "turn-1", state: "failed", usageLimit: { resetsAt: new Date(Date.now() + 60_000).toISOString(), autoResume: false } }];
		redraw();
		await wait();
		// One strip, and it names the time.
		expect(screen.getAllByTestId("usage-limit-marker")).toHaveLength(1);
		expect(screen.getByText(/^Resets at .+\.$/)).toBeInTheDocument();
		await idle(60_000);
	}

	it("goes with the orchestrator's limit when that runs on Claude Code too", async () => {
		await limitLifts("claude-code");
		expect(screen.queryByTestId("usage-limit-marker")).not.toBeInTheDocument();
		expect(suggestionButtons()).toEqual(["Suggest workers"]);
	});

	it("comes back when the orchestrator runs on another agent, whose limit is its own", async () => {
		await limitLifts("codex");
		expect(screen.getByTestId("usage-limit-marker")).toBeInTheDocument();
		expect(screen.queryByText(/^Resets at/)).not.toBeInTheDocument();
	});
});

describe("where there is no suggestion control", () => {
	it("is an orchestrator at its limit only until the reset time it named", async () => {
		h.workspaces = project([orchestrator({ lastTurnFailure: { turnId: "turn-1", usageLimited: true } } as Partial<WorkspaceSession>)]);
		h.daemon.turns["orch-1"] = [{ id: "turn-1", state: "failed", usageLimit: { resetsAt: new Date(Date.now() + 60_000).toISOString(), autoResume: false } }];
		const { user } = renderPage();
		await turnOn(user);
		await wait();
		expect(screen.getByTestId("usage-limit-marker")).toBeInTheDocument();
		expect(suggestionButtons()).toEqual([]);
		expect(asks()).toHaveLength(0);

		// Nothing else changes: the time alone lifts it.
		await idle(60_000);
		expect(screen.queryByTestId("usage-limit-marker")).not.toBeInTheDocument();
		await wait();
		expect(button("Stop suggesting")).toBeInTheDocument();
	});

	it("is a project that cannot be asked", async () => {
		h.offered = false;
		const { user } = renderPage();

		await turnOn(user);
		await wait();

		expect(asks()).toHaveLength(0);
		expect(suggestionButtons()).toEqual([]);
		expect(button("Add worker")).toBeInTheDocument();
	});

	it("is an orchestrator at its usage limit", async () => {
		h.workspaces = project([orchestrator({ lastTurnFailure: { turnId: "turn-1", usageLimited: true } } as Partial<WorkspaceSession>)]);
		const { user } = renderPage();

		await turnOn(user);
		await wait();

		expect(asks()).toHaveLength(0);
		expect(suggestionButtons()).toEqual([]);
		expect(screen.getByTestId("usage-limit-marker")).toBeInTheDocument();
	});
});
