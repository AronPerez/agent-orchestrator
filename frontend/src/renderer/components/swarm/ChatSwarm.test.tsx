import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useEffect, useMemo, useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { aoBridge } from "../../lib/bridge";
import { setApiBaseUrl } from "../../lib/api-client";
import { chatFixtureEmpty } from "../../lib/chat-fixture";
import { sessionCanvasQueryKey } from "../../hooks/useSessionCanvas";
import { purgeFileAttachments } from "../../hooks/useFileAttachments";
import { chatDraftScopeKey, readChatSessionDraft, writeChatAttachments, writeChatComposerText, writeChatExcerptReferences, writeChatFileReferences } from "../../lib/chat-drafts";
import { placeLexicalCaret, typeInLexicalEditor } from "../../test/lexical";
import { resetSwarmDaemon, swarmSends, type SwarmDaemon } from "../../test/swarm-daemon";
import type { ChatConfigOptionValue, ConversationSnapshot, TurnSettings } from "../../types/conversation";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import { STANDALONE_WORKSPACE_ID } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { ChatWorkspace } from "../chat/ChatWorkspace";
import { TooltipProvider } from "../ui/tooltip";
import { ChatSwarm } from "./ChatSwarm";
import { useOpenSwarmPanelOnFirstWorker, viewSwarmResult } from "./openSwarm";
import { useChatSwarm } from "./useSwarmRecords";
import { SwarmBoxContext, type SwarmBox } from "./SwarmBoxContext";
import { resetSwarmViews } from "./swarm-feed";
import { createFeedService, feedEntry } from "./swarm-feed-service.fixtures";
import { SwarmPanel } from "./SwarmPanel";
import type { Swarm, SwarmWorker } from "./swarm-record";
import { setSwarmOn, setSwarmWorkers, useSwarmStore, type SwarmWorker as SwarmDraftWorker } from "./swarm-request";
import { inspectorIsOpen, useUiStore } from "../../stores/ui-store";
import { peekSessionSearchReveal, requestSessionSearchReveal, resetSessionSearchReveals, subscribeSessionSearchReveal, takeSessionSearchReveal, type SessionSearchReveal } from "../../lib/session-search-reveal";

const h = vi.hoisted(() => ({
	daemon: {} as SwarmDaemon,
	navigate: vi.fn(),
	workspaces: [] as WorkspaceSummary[],
	listeners: new Set<() => void>(),
	/** How often the screen holding the chat has been drawn. */
	screenRenders: 0,
	/** Undefined while the project's settings load. */
	config: {} as { sessionInterface?: "chat" | "tui" } | undefined,
	/** The settings read gave up. */
	settingsFailed: false,
	/** Why the surface says a message cannot go, and whether that is for want of a connection. */
	blockedReason: undefined as string | undefined,
	offlineReason: undefined as string | undefined,
	/** What reading the settings again, at Send, finds. */
	readSettings: vi.fn(),
	compact: vi.fn(async () => undefined),
	editQueued: vi.fn(async () => undefined),
	composer: { current: null } as { current: ChatComposerHandle | null },
	/** The box cannot give its text up just now. */
	boxHeld: false,
	/** The chat offers its model and approval pickers. */
	pickers: false,
	/** The chat has a Plan mode, on to begin with: its own setting, or its provider's option. */
	plan: undefined as "chat" | "provider" | undefined,
	/** Whether that Plan mode is on now. */
	planOn: false,
	/** The agent enters Plan mode by itself. */
	enterPlan: () => {},
	send: vi.fn(async () => undefined),
	stage: vi.fn(async () => [] as string[]),
	steer: vi.fn(async () => undefined),
	/** What the chat on screen holds besides its session. */
	snapshot: {} as Partial<ConversationSnapshot>,
	/** The chat takes requests to show a row, as the surface around it does. */
	reveals: false,
	/** Messages further back than what the chat has loaded. */
	older: undefined as ConversationSnapshot["items"] | undefined,
	/** The swarm whose panel stands beside the chat. */
	panel: undefined as Swarm | undefined,
	/** The chat's own panel stands beside it, as on the session screen. */
	sidePanel: false,
}));

vi.mock("../../lib/host-clients", async (original) => {
	const { swarmClient } = await import("../../test/swarm-daemon");
	return { ...await original<typeof import("../../lib/host-clients")>(), clientForSessionHost: () => swarmClient(h.daemon) };
});
vi.mock("../../hooks/useDecisionInbox", async (original) => ({
	...await original<typeof import("../../hooks/useDecisionInbox")>(),
	useDecisionBoard: () => ({ isError: false }),
}));
vi.mock("../../lib/telemetry", () => ({ captureRendererEvent: vi.fn(async () => undefined) }));
vi.mock("@tanstack/react-router", async (original) => ({
	...await original<typeof import("@tanstack/react-router")>(),
	useNavigate: () => h.navigate,
}));
vi.mock("../../hooks/useWorkspaceQuery", async (original) => {
	const { useSyncExternalStore } = await import("react");
	const subscribe = (listener: () => void) => {
		h.listeners.add(listener);
		return () => void h.listeners.delete(listener);
	};
	return {
		...await original<typeof import("../../hooks/useWorkspaceQuery")>(),
		useWorkspaceQuery: () => ({ data: useSyncExternalStore(subscribe, () => h.workspaces), isSuccess: true }),
		useRemoteWorkspaces: () => ({ data: [] }),
	};
});
// Unread, so the worker's agent picker offers every agent the app knows.
vi.mock("../../hooks/useAgentReadinessQuery", async (original) => ({
	...await original<typeof import("../../hooks/useAgentReadinessQuery")>(),
	useAgentReadinessQuery: () => ({ data: undefined }),
}));
vi.mock("../../hooks/useProjectSettingsQuery", () => ({
	useProjectSettingsQuery: () => ({ query: { data: h.config && { config: h.config, workerSuggestions: Boolean(h.daemon.suggestions) }, isError: h.settingsFailed, refetch: h.readSettings }, hostConnected: true }),
}));

const GOAL = "Fix long titles in the reading list.";
const session = (id: string, over: Partial<WorkspaceSession> = {}) =>
	({ id, workspaceId: "proj-1", title: id, provider: "codex", kind: "worker", mode: "chat", status: "idle", createdAt: "2026-01-01T00:00:00Z", ...over }) as WorkspaceSession;
const worker = session("worker-1");
const orchestrator = session("orch-1", { kind: "orchestrator" });
const project = (sessions: WorkspaceSession[]) => [{ id: "proj-1", name: "Reading list", path: "/reading-list", sessions }] as WorkspaceSummary[];
const scope = (of: WorkspaceSession) => ({ sessionId: of.id, incarnation: of.createdAt! });
const userMessage = (turnId: string, text: string): ConversationSnapshot["items"][number] =>
	({ kind: "message", id: `${turnId}-message`, turnId, role: "user", origin: "human", streaming: false, text, sequence: 1, revision: 0, createdAt: "2026-01-01T00:00:00Z" });
const turn = (id: string, state: "running" | "queued" | "completed") => ({ id, state, requestedAt: "2026-01-01T00:00:00Z" });

/** The panel as the session screen mounts it. */
function SidePanel({ of }: { of: WorkspaceSession }) {
	const swarm = useChatSwarm({ projectId: of.workspaceId, sessionId: of.id, enabled: true });
	const open = useUiStore((state) => inspectorIsOpen(state.inspectorSessions, of.id) && state.inspectorSessions[of.id]?.view === "swarm");
	useOpenSwarmPanelOnFirstWorker(swarm.swarm, of.id, open);
	return open && swarm.shown ? <SwarmPanel swarm={swarm.shown} /> : null;
}

function Chat({ of, unavailable = false, swarmOf = of }: { of: WorkspaceSession; unavailable?: boolean; swarmOf?: WorkspaceSession }) {
	const composerRef = useRef<ChatComposerHandle | null>(null);
	h.composer = composerRef;
	h.screenRenders++;
	const [swarmBox, setSwarmBox] = useState<SwarmBox>();
	const [planOn, setPlanOn] = useState(Boolean(h.plan));
	h.planOn = planOn;
	h.enterPlan = () => setPlanOn(true);
	const planSettings = !h.plan ? undefined : {
		agentSwitch: { projectId: "proj-1", onPendingChange: () => {} },
		...(h.plan === "chat" ? {
			onChooseSettings: (next: TurnSettings) => setPlanOn(Boolean(next.planMode)),
		} : {
			configOptions: [{
				id: "mode", name: "Mode", category: "mode", type: "select" as const,
				currentValue: planOn ? "plan" : "agent",
				choices: [{ value: "agent", name: "Agent" }, { value: "plan", name: "Plan" }],
			}],
			onChooseConfigOption: async (_id: string, value: ChatConfigOptionValue) => setPlanOn("value" in value && value.value === "plan"),
		}),
	};
	const swarmRef = useMemo(() => ({
		get current() {
			const box = composerRef.current;
			return box && h.boxHeld ? { ...box, takeSent: () => null } : box;
		},
	}), []);
	const [reveal, setReveal] = useState<SessionSearchReveal & { id: string }>();
	useEffect(() => {
		if (!h.reveals) return;
		return subscribeSessionSearchReveal(of.id, () => {
			const next = takeSessionSearchReveal(of.id);
			// As the chat surface does: a request with no row only brings the chat forward.
			if (next?.messageId) setReveal({ ...next, id: crypto.randomUUID() });
		});
	}, [of.id]);
	const [olderLoaded, setOlderLoaded] = useState(false);
	const older = h.older && {
		items: olderLoaded ? [...h.older, ...(h.snapshot.items ?? [])] : (h.snapshot.items ?? []),
		hasMoreBefore: !olderLoaded,
		oldestSequence: olderLoaded ? 1 : h.snapshot.oldestSequence,
	};
	return (
		<>
			<SwarmBoxContext.Provider value={swarmBox}>
				<ChatWorkspace
					snapshot={{
						...chatFixtureEmpty, sessionId: of.id, ...h.snapshot, ...older,
						...(h.plan === "chat" ? { capabilities: ["plan_mode" as const], settings: { planMode: planOn || undefined } } : {}),
					}}
					session={of}
					composerRef={composerRef}
					annotationNavigationRequest={reveal}
					onAnnotationNavigationHandled={() => setReveal(undefined)}
					hasOlder={older?.hasMoreBefore}
					onLoadOlder={() => setOlderLoaded(true)}
					onSend={h.send}
					onChooseSettings={h.pickers ? () => {} : undefined}
					{...planSettings}
					sendBlockedReason={h.blockedReason}
					offlineReason={h.offlineReason}
					onStageAttachments={h.stage}
					onSteer={h.steer}
					onCompact={h.compact}
					onEditQueuedTurn={h.editQueued}
					filePaths={["README.md"]}
				/>
			</SwarmBoxContext.Provider>
			{h.panel ? <SwarmPanel swarm={h.panel} onViewResult={() => void viewSwarmResult(h.panel!, of.id)} /> : null}
			{h.sidePanel ? <SidePanel of={of} /> : null}
			<ChatSwarm session={swarmOf} unavailable={unavailable} composerRef={swarmRef} latestSequence={h.snapshot.latestSequence ?? 0} onBox={setSwarmBox} />
		</>
	);
}

function renderChat(of: WorkspaceSession = worker, { text = GOAL, unavailable = false, swarmOf }: { text?: string; unavailable?: boolean; swarmOf?: WorkspaceSession } = {}) {
	writeChatComposerText(scope(of), text);
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = (shown: WorkspaceSession) => (
		<QueryClientProvider client={client}>
			<TooltipProvider><Chat key={shown.id} of={shown} unavailable={unavailable} swarmOf={swarmOf} /></TooltipProvider>
		</QueryClientProvider>
	);
	const { rerender } = render(view(of));
	return { client, user: userEvent.setup(), show: (next: WorkspaceSession) => rerender(view(next)) };
}

type User = ReturnType<typeof userEvent.setup>;
const addButton = () => screen.getByRole("button", { name: "Add" });
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const press = (user: User, name: string | RegExp) => user.click(screen.getByRole("button", { name }));
const swarmRow = () => screen.findByRole("menuitem", { name: /^Start swarm/ });
const anySwarmRow = () => screen.queryByRole("menuitem", { name: /swarm/i });
const marker = () => screen.queryByRole("button", { name: "Swarm mode is on. Turn it off" });
const sendButton = () => screen.getByRole("button", { name: /^(Send message|Send and start swarm)$/ });
/** The box, which an open dialog hides from the accessibility tree. */
const messageBox = () => screen.getByRole("combobox", { name: "Message the agent", hidden: true });
const pressEnter = (with_: { metaKey?: boolean; ctrlKey?: boolean } = {}) => fireEvent.keyDown(messageBox(), { key: "Enter", ...with_ });
const PAST_MESSAGE = "Add page numbers.";
const withPastMessage = { turns: [turn("done", "completed")], items: [userMessage("done", PAST_MESSAGE)] };
const NO_REPLY = "No reply yet from Project orchestrator";
const NOT_DELIVERED = "Not delivered to Project orchestrator";
const IN_TERMINAL = "The project orchestrator runs in a terminal.";
const posts = () => h.daemon.calls.filter((call) => call.method === "POST");

/** Up in the box: an earlier message shows while the typed text is held aside. */
async function recallMessage() {
	const field = messageBox();
	await placeLexicalCaret(field, 0);
	fireEvent.keyDown(field, { key: "ArrowUp" });
	await waitFor(() => expect(field).toHaveTextContent(PAST_MESSAGE));
}
const boxText = (of: WorkspaceSession = worker) => readChatSessionDraft(scope(of)).composer.text;

async function openMenu(user: User) {
	await settle();
	await user.click(addButton());
}

async function turnOn(user: User) {
	await openMenu(user);
	await user.click(await swarmRow());
	await waitFor(() => expect(marker()).toBeInTheDocument());
}

/** Turns Swarm on and presses Send. */
async function startSwarm(user: User) {
	await turnOn(user);
	await user.click(sendButton());
}

/** A started swarm that the orchestrator has: its card says nothing more. */
async function startedSwarm(user: User, of: WorkspaceSession = worker) {
	const before = useSwarmStore.getState().sent[`local:proj-1:${of.id}`]?.length ?? 0;
	await startSwarm(user);
	await waitFor(() => expect(useSwarmStore.getState().sent[`local:proj-1:${of.id}`]).toHaveLength(before + 1));
	expect(boxText(of)).toBe("");
}

const cards = () => screen.queryAllByTestId("swarm-card");
const card = () => screen.getByTestId("swarm-card");
const cardSays = (text: string) => waitFor(() => expect(card()).toHaveTextContent(text));
const inCard = (name: string) => within(card()).queryByRole("button", { name });
const trash = () => inCard("Discard unsent message");
const addWorker = () => screen.queryByRole("button", { name: "Add worker" });
const taskBox = (number: number) => screen.getByRole("textbox", { name: `Worker ${number} task` });
const storedWorkers = () => useSwarmStore.getState().workers[worker.id] ?? [];
async function tooltip(user: User) {
	await user.hover(sendButton().parentElement!);
	return screen.findByRole("tooltip");
}

/** The + menu offers a new swarm, off. */
async function expectStartAgain(user: User) {
	await openMenu(user);
	expect(await swarmRow()).toHaveTextContent("Turn swarm mode on");
}

beforeEach(() => {
	window.localStorage.clear();
	// The box keeps its files in memory too, past the storage.
	for (const id of ["worker-1", "worker-2", "orch-1"]) purgeFileAttachments(chatDraftScopeKey(scope(session(id))));
	useSwarmStore.setState({ requests: {}, busy: {}, looked: {}, sent: {}, discarded: {}, on: {}, workers: {}, awaited: {}, chosen: {} });
	resetSwarmDaemon(h.daemon);
	h.navigate.mockReset();
	h.send.mockClear();
	h.steer.mockClear();
	h.compact.mockClear();
	h.editQueued.mockClear();
	h.snapshot = {};
	h.reveals = false;
	h.older = undefined;
	h.panel = undefined;
	h.sidePanel = false;
	h.boxHeld = false;
	h.pickers = false;
	h.plan = undefined;
	h.workspaces = project([orchestrator, worker, session("worker-2")]);
	h.config = {};
	h.settingsFailed = false;
	h.blockedReason = undefined;
	h.offlineReason = undefined;
	h.readSettings.mockReset().mockImplementation(async () => ({ data: { config: h.config } }));
});

describe("Start swarm in a chat's + menu", () => {
	it.each([["a worker's chat", worker], ["the orchestrator's own chat", orchestrator]])("is in %s, after Mention", async (_name, of) => {
		const { user } = renderChat(of);

		await openMenu(user);

		const row = await swarmRow();
		expect(row).toHaveTextContent("Turn swarm mode on");
		const rows = screen.getAllByRole("menuitem").map((item) => item.textContent);
		expect(rows.findIndex((text) => text?.startsWith("Start swarm"))).toBe(rows.findIndex((text) => text?.startsWith("Mention")) + 1);
	});

	it.each([worker, orchestrator])("warns about skipping a question only when the message goes to $id", async (of) => {
		h.snapshot = {
			items: [{
				kind: "activity", id: "question", activityKind: "user_input", status: "pending", requestId: "ao-ask-1",
				sequence: 1, revision: 0, createdAt: "2026-01-01T00:00:00Z", summary: "Which order?",
			}],
		};
		const { user } = renderChat(of);
		const warning = () => screen.queryByText("Sending a message skips this question.");
		expect(warning()).toBeVisible();
		await turnOn(user);
		if (of === worker) expect(warning()).toBeNull();
		else expect(warning()).toBeVisible();
		await user.click(marker()!);
		expect(warning()).toBeVisible();
	});

	it("turns Swarm on and off, opening nothing", async () => {
		const { user } = renderChat();

		await turnOn(user);

		expect(marker()).toHaveTextContent("Swarm");
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		await openMenu(user);
		const row = await swarmRow();
		expect(row).toHaveTextContent("Turn swarm mode off");
		await user.click(row);
		expect(marker()).not.toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it("fills the rows with suggested workers once the goal has stood for a moment", async () => {
		h.daemon.suggestions = [{ agent: "claude-code", task: "Wrap long titles." }];
		const { user } = renderChat();

		await turnOn(user);

		await waitFor(() => expect(taskBox(1)).toHaveValue("Wrap long titles."), { timeout: 3000 });
		expect(posts()).toEqual([expect.objectContaining({ path: "/api/v1/projects/{id}/worker-suggestions", body: { goal: GOAL } })]);
	});

	// Editing a queued message takes the box away, with its rows and Stop.
	it.each([
		["ends a run that is going", true],
		["keeps a run that had not started for the box's return", false],
	])("%s when a queued message is edited", async (_name, started) => {
		h.daemon.suggestions = [{ agent: "claude-code", task: "Wrap long titles." }];
		h.daemon.holdSuggestions = true;
		h.snapshot = { turns: [turn("running", "running"), turn("queued", "queued")], items: [userMessage("queued", "Add page numbers.")] };
		const { user } = renderChat();
		await turnOn(user);
		if (started) await waitFor(() => expect(posts()).toHaveLength(1), { timeout: 3000 });
		/** Longer than the pause a run by itself waits for. */
		const pause = () => act(() => new Promise((resolve) => setTimeout(resolve, 1700)));

		await press(user, "Edit queued message");
		await act(async () => h.daemon.answer?.());
		await pause();
		expect(posts()).toHaveLength(started ? 1 : 0);
		await press(user, "Cancel edit");
		await waitFor(() => expect(marker()).toBeInTheDocument());
		await pause();

		expect(posts()).toHaveLength(1);
		expect(screen.queryByDisplayValue("Wrap long titles.")).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: started ? "Suggest workers" : "Stop suggesting" })).toBeInTheDocument();
	});

	it("turns Swarm off from the marker, keeping the text, and Send is a message again", async () => {
		const { user } = renderChat();
		await turnOn(user);

		await user.click(marker()!);
		await user.click(sendButton());

		expect(marker()).not.toBeInTheDocument();
		await waitFor(() => expect(h.send).toHaveBeenCalled());
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it("keeps Swarm on with the draft of its own chat", async () => {
		const { user, show } = renderChat();
		await turnOn(user);

		show(session("worker-2"));
		await settle();
		expect(marker()).not.toBeInTheDocument();
		show(worker);

		await waitFor(() => expect(marker()).toBeInTheDocument());
		expect(boxText()).toBe(GOAL);
		expect(JSON.parse(window.localStorage.getItem("ao.swarm.on.v1")!)).toEqual(["worker-1"]);
	});

	it("leaves a message box of another chat alone", async () => {
		useSwarmStore.setState({ on: { "worker-2": true } });
		const { user } = renderChat(worker, { swarmOf: session("worker-2") });
		await settle();

		expect(marker()).not.toBeInTheDocument();
		await user.click(sendButton());

		await waitFor(() => expect(h.send).toHaveBeenCalled());
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it.each([
		["a terminal session", session("worker-1", { mode: "tui" }), () => {}],
		["a Cloud session", session("worker-1", { cloud: {} as WorkspaceSession["cloud"] }), () => {}],
		["a chat without a project", session("worker-1", { workspaceId: STANDALONE_WORKSPACE_ID }), () => {}],
		["an ended session", session("worker-1", { isTerminated: true, status: "terminated" }), () => {}],
		["a service with no task route", worker, () => { h.daemon.taskRefusal = { status: 404, code: "ROUTE_NOT_FOUND" }; }],
	])("is not in %s", async (_name, of, arrange) => {
		arrange();
		const { user } = renderChat(of);

		await openMenu(user);

		expect(anySwarmRow()).not.toBeInTheDocument();
	});

	it("is not offered while the box edits a queued message", async () => {
		h.snapshot = { turns: [turn("running", "running"), turn("queued", "queued")], items: [userMessage("queued", "Add page numbers.")] };
		const { user } = renderChat();
		await openMenu(user);
		expect(await swarmRow()).toBeInTheDocument();
		await user.keyboard("{Escape}");

		await press(user, "Edit queued message");
		await openMenu(user);

		expect(screen.getByRole("menuitem", { name: /^Files/ })).toBeInTheDocument();
		expect(anySwarmRow()).not.toBeInTheDocument();
	});

	it("is not offered while the box shows a recalled message", async () => {
		h.snapshot = withPastMessage;
		const { user } = renderChat(worker, { text: "" });
		const field = screen.getByRole("combobox", { name: "Message the agent" });
		await typeInLexicalEditor(field, "");
		fireEvent.keyDown(field, { key: "ArrowUp" });
		await waitFor(() => expect(field).toHaveTextContent(PAST_MESSAGE));

		await openMenu(user);

		expect(anySwarmRow()).not.toBeInTheDocument();
	});

	it("does not redraw the chat screen when another session changes", async () => {
		renderChat();
		await settle();
		const drawn = h.screenRenders;

		act(() => {
			h.workspaces = project([orchestrator, worker, session("worker-2", { status: "working" })]);
			for (const listener of h.listeners) listener();
		});

		expect(h.screenRenders).toBe(drawn);
	});

	it.each([
		["the project's settings are still loading", worker, false, () => { h.workspaces = project([worker]); h.config = undefined; }],
		["the service has not answered yet", worker, false, () => { h.daemon.holdTask = true; }],
		["the chat takes no new work", worker, true, () => {}],
		["the chat is still being set up", session("worker-1", { provisionState: "provisioning" }), false, () => {}],
	])("stays in the menu, disabled, while %s", async (_name, of, unavailable, arrange) => {
		arrange();
		const { user } = renderChat(of, { unavailable });

		await openMenu(user);

		expect(await swarmRow()).toHaveAttribute("aria-disabled", "true");
	});

	it.each([
		["the project's settings", "Project settings could not be read", () => {
			h.config = undefined;
			h.settingsFailed = true;
			h.readSettings.mockRejectedValue(new Error("Project settings could not be read"));
		}],
		["the service check", "Failed to fetch", () => { h.daemon.unreadable = ["task"]; }],
	])("can be chosen when %s could not be read, and Send starts nothing if it still cannot", async (_name, reason, arrange) => {
		h.workspaces = project([worker]);
		arrange();
		const { user } = renderChat();

		await startSwarm(user);

		expect(await screen.findByRole("alert")).toHaveTextContent(reason);
		expect(posts()).toEqual([]);
		expect(boxText()).toBe(GOAL);
	});

	it.each([
		["the project's settings", () => {
			h.config = undefined;
			h.settingsFailed = true;
			h.readSettings.mockResolvedValue({ data: { config: {} } });
		}, () => undefined],
		["the service check", () => { h.daemon.unreadable = ["task"]; }, () => { h.daemon.unreadable = []; }],
	])("starts the swarm when %s can be read at Send", async (_name, arrange, recover) => {
		h.workspaces = project([worker]);
		arrange();
		const { user } = renderChat();
		await turnOn(user);
		await settle();
		recover();

		await user.click(sendButton());

		await waitFor(() => expect(boxText()).toBe(""));
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it.each([
		["had failed before", () => { h.config = undefined; h.settingsFailed = true; }],
		["said Chat before", () => undefined],
	])("starts no orchestrator when the settings %s and now say it runs in a terminal", async (_name, arrange) => {
		h.workspaces = project([worker]);
		arrange();
		h.readSettings.mockResolvedValue({ data: { config: { sessionInterface: "tui" } } });
		const { user } = renderChat();

		await startSwarm(user);

		expect(await screen.findByText(IN_TERMINAL)).toBeInTheDocument();
		expect(posts()).toEqual([]);
		expect(boxText()).toBe(GOAL);
	});

	it.each([
		["it is running", () => { h.workspaces = project([worker, session("orch-1", { kind: "orchestrator", mode: "tui" })]); }],
		["none runs yet", () => { h.workspaces = project([worker]); h.config = { sessionInterface: "tui" }; }],
	])("cannot be chosen, and says why, when the orchestrator runs in a terminal and %s", async (_name, arrange) => {
		arrange();
		const { user } = renderChat();

		await openMenu(user);

		const row = await swarmRow();
		expect(row).toHaveAttribute("aria-disabled", "true");
		expect(row).toHaveTextContent(IN_TERMINAL);
	});

	it.each([
		["it is running", () => { h.workspaces = project([worker, session("orch-1", { kind: "orchestrator", mode: "tui" })]); }],
		["none runs yet", () => { h.workspaces = project([worker]); h.config = { sessionInterface: "tui" }; }],
	])("keeps a saved Swarm mode from sending while %s, with the reason on Send only", async (_name, arrange) => {
		useSwarmStore.setState({ on: { [worker.id]: true } });
		arrange();
		const { user } = renderChat();
		await settle();

		expect(screen.queryByText(IN_TERMINAL)).not.toBeInTheDocument();
		expect(sendButton()).toBeDisabled();
		expect(await tooltip(user)).toHaveTextContent(IN_TERMINAL);
		pressEnter();
		await settle();
		expect(posts()).toEqual([]);
		expect(h.send).not.toHaveBeenCalled();
		await openMenu(user);
		expect(await swarmRow()).not.toHaveAttribute("aria-disabled");
		await user.keyboard("{Escape}");

		await press(user, "Swarm mode is on. Turn it off");

		expect(sendButton()).toBeEnabled();
		expect(boxText()).toBe(GOAL);
	});

	it("can be chosen while the agent is replying", async () => {
		h.snapshot = { turns: [turn("running", "running")] };
		const { user } = renderChat();

		await openMenu(user);

		expect(await swarmRow()).not.toHaveAttribute("aria-disabled");
	});

	it("keeps Send from this chat's agent while the chat takes no new work", async () => {
		useSwarmStore.setState({ on: { [worker.id]: true } });
		renderChat(worker, { unavailable: true });
		await settle();

		expect(marker()).toBeInTheDocument();
		pressEnter();
		await settle();

		expect(h.send).not.toHaveBeenCalled();
		expect(swarmSends(h.daemon)).toHaveLength(0);
		expect(sendButton()).toBeDisabled();
	});

	it.each([
		["the project's settings are still loading", () => { h.workspaces = project([worker]); h.config = undefined; }],
		["the service has not answered yet", () => { h.daemon.holdTask = true; }],
		["the service turns out to have no task route", () => { h.daemon.taskRefusal = { status: 404, code: "ROUTE_NOT_FOUND" }; }],
	])("sends nothing with a saved Swarm mode while %s, and can still turn it off", async (_name, arrange) => {
		useSwarmStore.setState({ on: { [worker.id]: true } });
		arrange();
		const { user } = renderChat();
		await settle();

		expect(sendButton()).toBeDisabled();
		pressEnter();
		await settle();

		expect(posts()).toEqual([]);
		expect(h.send).not.toHaveBeenCalled();
		await press(user, "Swarm mode is on. Turn it off");
		expect(marker()).not.toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
	});

	it("is disabled while a goal is unanswered or can still be brought back", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderChat();
		await startSwarm(user);
		await cardSays(NOT_DELIVERED);

		await openMenu(user);
		expect(await swarmRow()).toHaveAttribute("aria-disabled", "true");
		await user.keyboard("{Escape}");

		await user.click(trash()!);
		await openMenu(user);
		expect(await swarmRow()).toHaveAttribute("aria-disabled", "true");
		await user.keyboard("{Escape}");
	});
});

describe("an ended chat with a saved Swarm mode", () => {
	const ended = session("worker-1", { status: "terminated", isTerminated: true });
	const WORKERS = [{ agent: "codex", task: "Shorten the titles." }];
	const savedOn = () => Boolean(useSwarmStore.getState().on[worker.id]);
	beforeEach(() => {
		useSwarmStore.setState({ on: { [worker.id]: true }, workers: { [worker.id]: WORKERS } });
	});

	/** A send that stays out until it is answered, as one that restores the chat does. */
	function holdSend() {
		let accept = () => {};
		h.send.mockImplementationOnce(() => new Promise<undefined>((resolve) => { accept = () => resolve(undefined); }));
		return () => act(async () => accept());
	}

	it("gives an ordinary Send to its own agent, and is not in Swarm mode once restored", async () => {
		const accept = holdSend();
		const { user, show } = renderChat(ended);
		await settle();
		expect(marker()).not.toBeInTheDocument();

		await user.click(sendButton());
		await waitFor(() => expect(h.send).toHaveBeenCalledTimes(1));
		show(worker);
		await accept();
		await settle();

		expect(posts()).toEqual([]);
		expect(marker()).not.toBeInTheDocument();
		expect(savedOn()).toBe(false);
		expect(storedWorkers()).toEqual(WORKERS);
	});

	it("keeps the mode when the chat cannot be restored and the text comes back", async () => {
		h.send.mockRejectedValueOnce(Object.assign(new Error("The chat could not be restored"), { code: "SESSION_RESTORE_FAILED" }));
		const { user, show } = renderChat(ended);
		await settle();

		await user.click(sendButton());
		await waitFor(() => expect(h.send).toHaveBeenCalledTimes(1));
		await settle();
		show(worker);
		await settle();

		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
	});

	it("turns the mode off when an unanswered Send has already taken the text out of the box", async () => {
		h.send.mockRejectedValueOnce(new Error("No reply"));
		const { user, show } = renderChat(ended);
		await settle();

		await user.click(sendButton());
		await waitFor(() => expect(h.send).toHaveBeenCalledTimes(1));
		await settle();
		show(worker);
		await settle();

		expect(boxText()).toBe("");
		expect(savedOn()).toBe(false);
	});

	it("brings back the goal, the marker and the workers when restored without sending", async () => {
		const { show } = renderChat(ended);
		await settle();
		expect(marker()).not.toBeInTheDocument();

		show(worker);
		await settle();

		expect(marker()).toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
		expect(storedWorkers()).toEqual(WORKERS);
	});

	it("stays in Swarm mode after saving an edit to a queued message", async () => {
		h.snapshot = { turns: [turn("running", "running"), turn("queued", "queued")], items: [userMessage("queued", PAST_MESSAGE)] };
		const { user } = renderChat(ended);
		await press(user, "Edit queued message");
		await waitFor(() => expect(messageBox()).toHaveTextContent(PAST_MESSAGE));

		pressEnter();
		await waitFor(() => expect(h.editQueued).toHaveBeenCalled());
		await settle();

		expect(savedOn()).toBe(true);
	});

	it("leaves Swarm mode after sending a recalled message", async () => {
		h.snapshot = withPastMessage;
		renderChat(ended);
		await settle();
		await recallMessage();

		pressEnter();
		await waitFor(() => expect(h.send).toHaveBeenCalledTimes(1));
		await settle();

		expect(savedOn()).toBe(false);
	});

	it("leaves on a mode chosen while an ordinary Send is still out", async () => {
		useSwarmStore.setState({ on: {} });
		const accept = holdSend();
		const { user } = renderChat();
		await settle();
		await user.click(sendButton());
		await waitFor(() => expect(h.send).toHaveBeenCalledTimes(1));

		act(() => setSwarmOn(worker.id, true));
		await accept();
		await settle();

		expect(savedOn()).toBe(true);
	});
});

describe("Send with Swarm on", () => {
	it.each([
		["says why when the computer is not connected", "Host is offline. You can send when it connects.", true],
		["gives no other reason, which is about this chat's own agent", "Sign in to Codex to send.", false],
	])("on a held Send, %s", async (_name, reason, offline) => {
		useSwarmStore.setState({ on: { [worker.id]: true } });
		h.blockedReason = reason;
		h.offlineReason = offline ? reason : undefined;
		const { user } = renderChat(worker, { unavailable: offline });
		await settle();

		await user.hover(sendButton().parentElement!);

		const tooltip = await screen.findByRole("tooltip");
		if (offline) expect(tooltip).toHaveTextContent(reason);
		else expect(tooltip).not.toHaveTextContent(reason);
	});

	it("empties the box and shows the goal in the chat from the press on, taking no second press", async () => {
		h.workspaces = project([worker]);
		let answer = () => {};
		h.readSettings.mockImplementationOnce(() => new Promise((resolve) => { answer = () => resolve({ data: { config: {} } }); }));
		const { user } = renderChat();

		await startSwarm(user);

		expect(boxText()).toBe("");
		expect(marker()).not.toBeInTheDocument();
		expect(card()).toHaveTextContent(GOAL);
		expect(card()).toHaveTextContent("Sending…");
		pressEnter();
		await settle();
		expect(h.readSettings).toHaveBeenCalledTimes(1);
		expect(posts()).toEqual([]);

		await act(async () => answer());

		await waitFor(() => expect(card()).not.toHaveTextContent("Sending…"));
		expect(posts().filter((call) => call.path === "/api/v1/orchestrators")).toHaveLength(1);
		expect(swarmSends(h.daemon)).toHaveLength(1);
		expect(h.send).not.toHaveBeenCalled();
	});

	it.each([
		["the Send button", async (user: User) => { await user.click(sendButton()); }],
		["Enter", async () => { pressEnter(); }],
		["Cmd+Enter", async () => { pressEnter({ metaKey: true, ctrlKey: true }); }],
	])("starts the swarm from %s, and nothing goes to this chat's agent", async (_name, submit) => {
		const { user } = renderChat();
		await turnOn(user);

		await submit(user);

		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(boxText()).toBe("");
		expect(swarmSends(h.daemon).map((call) => call.sessionId)).toEqual(["orch-1"]);
		expect(swarmSends(h.daemon)[0].body!.text).toBe(GOAL);
		expect(h.send).not.toHaveBeenCalled();
		expect(h.steer).not.toHaveBeenCalled();
		// Swarm turns off as the box clears, and nothing opens.
		expect(marker()).not.toBeInTheDocument();
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		expect(useSwarmStore.getState().requests).toEqual({});
		await expectStartAgain(user);
	});

	it("tells the orchestrator which chat the swarm was started from", async () => {
		const { user } = renderChat();

		await startedSwarm(user);

		expect(swarmSends(h.daemon)[0].body!.startedInSessionId).toBe(worker.id);
		expect(swarmSends(h.daemon)[0].body).not.toHaveProperty("startedFrom");
	});

	it("sends the orchestrator's own chat its goal once", async () => {
		const { user } = renderChat(orchestrator);

		await startedSwarm(user, orchestrator);

		expect(swarmSends(h.daemon).map((call) => call.sessionId)).toEqual(["orch-1"]);
		expect(h.send).not.toHaveBeenCalled();
	});

	it("queues in the orchestrator's own chat while its turn runs, as any swarm start does", async () => {
		h.snapshot = { turns: [turn("own", "running")], items: [userMessage("own", "Check the print layout.")] };
		const { user } = renderChat(orchestrator);
		await turnOn(user);

		pressEnter({ metaKey: true, ctrlKey: true });

		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(boxText(orchestrator)).toBe("");
		// The conversation route queues it behind the turn; nothing is steered into it.
		expect(swarmSends(h.daemon).map((call) => call.sessionId)).toEqual(["orch-1"]);
		expect(h.send).not.toHaveBeenCalled();
		expect(h.steer).not.toHaveBeenCalled();
	});

	it.each([
		["running", () => pressEnter()],
		["running", () => pressEnter({ metaKey: true, ctrlKey: true })],
		["queued", () => pressEnter()],
	] as const)("neither queues nor steers while a turn of this chat is %s", async (state, submit) => {
		h.snapshot = { turns: [turn("own", state)], items: [userMessage("own", "Check the print layout.")] };
		const { user } = renderChat();
		await turnOn(user);
		expect(sendButton()).toBeEnabled();

		submit();

		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(boxText()).toBe("");
		expect(swarmSends(h.daemon).map((call) => call.sessionId)).toEqual(["orch-1"]);
		expect(h.send).not.toHaveBeenCalled();
		expect(h.steer).not.toHaveBeenCalled();
	});

	it("keeps what is typed while the send is out", async () => {
		h.daemon.send = "hold";
		const { user } = renderChat();
		await startSwarm(user);
		await waitFor(() => expect(h.daemon.answer).toBeDefined());
		act(() => h.composer.current!.setDraft("Something else."));

		await act(async () => h.daemon.answer!());
		await settle();

		expect(boxText()).toBe("Something else.");
		expect(marker()).not.toBeInTheDocument();
	});

	it("sends nothing and keeps everything when the box cannot give its text up", async () => {
		h.boxHeld = true;
		const { user } = renderChat();

		await startSwarm(user);
		await settle();

		expect(posts()).toEqual([]);
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		expect(cards()).toEqual([]);
	});

	it("takes no empty goal", async () => {
		const { user } = renderChat(worker, { text: "" });
		await turnOn(user);

		expect(sendButton()).toBeDisabled();
		pressEnter();
		await settle();

		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it("leaves a quote in the box and out of the goal", async () => {
		writeChatExcerptReferences(scope(worker), [{ id: "quote", conversationId: chatFixtureEmpty.conversationId, messageId: "source", revision: 1, role: "assistant", text: "The titles wrap twice." }]);
		const { user } = renderChat();

		await startedSwarm(user);

		expect(swarmSends(h.daemon)[0].body!.text).toBe(GOAL);
		expect(readChatSessionDraft(scope(worker)).composer.excerpts).toHaveLength(1);
	});

	it("still runs /compact on this chat", async () => {
		const { user } = renderChat(worker, { text: "/compact" });
		await turnOn(user);

		pressEnter();

		await waitFor(() => expect(h.compact).toHaveBeenCalled());
		expect(swarmSends(h.daemon)).toHaveLength(0);
		expect(marker()).toBeInTheDocument();
	});

	it("saves an edit to a queued message instead", async () => {
		h.snapshot = { turns: [turn("running", "running"), turn("queued", "queued")], items: [userMessage("queued", "Add page numbers.")] };
		const { user } = renderChat();
		await turnOn(user);

		await press(user, "Edit queued message");
		await waitFor(() => expect(messageBox()).toHaveTextContent("Add page numbers."));
		expect(marker()).not.toBeInTheDocument();
		pressEnter();

		await waitFor(() => expect(h.editQueued).toHaveBeenCalled());
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it("gives everything back when the start is refused, with the reason outside the box", async () => {
		h.daemon.spawnFails = true;
		setSwarmWorkers(worker.id, [{ agent: "codex", task: "Shorten the titles." }]);
		const { user } = renderChat();

		await startSwarm(user);

		const alert = await screen.findByRole("alert");
		expect(alert).toHaveTextContent("Sign in to the agent first");
		expect(alert.closest("form")).toBeNull();
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		expect(taskBox(1)).toHaveValue("Shorten the titles.");
		expect(cards()).toEqual([]);
		h.daemon.spawnFails = false;
		await user.click(sendButton());
		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("drops the failure once Swarm is turned off", async () => {
		h.daemon.spawnFails = true;
		const { user } = renderChat();
		await startSwarm(user);
		await screen.findByRole("alert");

		await user.click(marker()!);

		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		await turnOn(user);
		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
	});

	it("gives everything back when the service refuses the message", async () => {
		h.daemon.send = { status: 400, code: "CHAT_MESSAGE_TOO_LONG", message: "The message is too long" };
		const { user } = renderChat();

		await startSwarm(user);

		expect(await screen.findByRole("alert")).toHaveTextContent("The message is too long");
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		expect(cards()).toEqual([]);
	});

	it("says a refused send in the box's notice, and dismissing it keeps the goal and workers", async () => {
		h.daemon.send = { status: 400, code: "CHAT_MESSAGE_TOO_LONG", message: "The message is too long" };
		setSwarmWorkers(worker.id, [{ agent: "codex", task: "Shorten the titles." }]);
		const { user } = renderChat();
		await startSwarm(user);

		const notice = await screen.findByRole("alert");
		expect(notice).toHaveAttribute("data-composer-notice");
		expect(notice).toHaveTextContent("Not sent");
		expect(notice).toHaveTextContent("The message is too long");
		await user.click(within(notice).getByRole("button", { name: "Dismiss" }));

		expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		expect(taskBox(1)).toHaveValue("Shorten the titles.");
	});

	it("puts a refused goal back once a recalled message is put away", async () => {
		h.snapshot = withPastMessage;
		h.daemon.spawnFails = true;
		h.daemon.holdSpawn = false;
		let answer = () => {};
		h.workspaces = project([worker]);
		h.readSettings.mockImplementationOnce(() => new Promise((resolve) => { answer = () => resolve({ data: { config: {} } }); }));
		const { user } = renderChat();
		await startSwarm(user);
		// The box has emptied, so Up brings the earlier message back.
		await typeInLexicalEditor(messageBox(), "");
		fireEvent.keyDown(messageBox(), { key: "ArrowUp" });
		await waitFor(() => expect(messageBox()).toHaveTextContent(PAST_MESSAGE));

		await act(async () => answer());
		await settle();
		expect(messageBox()).toHaveTextContent(PAST_MESSAGE);
		fireEvent.keyDown(messageBox(), { key: "ArrowDown" });

		await waitFor(() => expect(boxText()).toBe(GOAL));
		expect(marker()).toBeInTheDocument();
	});
});

describe("the box with Swarm on", () => {
	it("asks what the swarm should do, with no rows until there is a goal", async () => {
		const { user } = renderChat(worker, { text: "" });
		await turnOn(user);

		expect(await screen.findByText("What should the swarm do?")).toBeInTheDocument();
		expect(addWorker()).not.toBeInTheDocument();
		expect(sendButton()).toBeDisabled();
		act(() => h.composer.current!.setDraft(GOAL));
		expect(addWorker()).toBeInTheDocument();
	});

	it("adds a worker with this chat's agent and will not send until its task is written", async () => {
		const { user } = renderChat();
		await turnOn(user);
		expect(await tooltip(user)).toHaveTextContent("Send and start swarm");
		await user.unhover(sendButton().parentElement!);

		await user.click(addWorker()!);

		expect(screen.getByRole("button", { name: "Worker 1 agent" })).toHaveTextContent("Codex");
		expect(taskBox(1)).toHaveFocus();
		expect(sendButton()).toBeDisabled();
		expect(await tooltip(user)).toHaveTextContent("Describe each worker's task");
		pressEnter();
		await settle();
		expect(posts()).toEqual([]);
		await user.unhover(sendButton().parentElement!);

		await user.type(taskBox(1), "Filter saved items.");
		expect(sendButton()).toBeEnabled();
		expect(await tooltip(user)).toHaveTextContent("Send and start swarm with 1 worker");
		await user.unhover(sendButton().parentElement!);

		await user.click(addWorker()!);
		await user.type(taskBox(2), "Check the keyboard.");
		expect(await tooltip(user)).toHaveTextContent("Send and start swarm with 2 workers");
		await user.unhover(sendButton().parentElement!);

		await press(user, "Remove worker 1");
		await press(user, "Cancel");
		expect(taskBox(1)).toHaveValue("Filter saved items.");
		await press(user, "Remove worker 1");
		await press(user, "Remove worker 1");
		expect(taskBox(1)).toHaveValue("Check the keyboard.");
		expect(screen.queryByRole("textbox", { name: "Worker 2 task" })).not.toBeInTheDocument();
		expect(storedWorkers()).toEqual([{ agent: "codex", task: "Check the keyboard." }]);
	});

	it("goes back to the goal from a task on Enter, sending nothing", async () => {
		const { user } = renderChat();
		await turnOn(user);
		await user.click(addWorker()!);

		await user.type(taskBox(1), "Filter saved items.{Enter}");

		expect(messageBox()).toHaveFocus();
		expect(taskBox(1)).toHaveValue("Filter saved items.");
		expect(posts()).toEqual([]);
	});

	it("sends the rows with the goal and shows them in the card", async () => {
		const { user } = renderChat();
		await turnOn(user);
		await user.click(addWorker()!);
		await user.type(taskBox(1), "Filter saved items.");

		await user.click(sendButton());

		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(swarmSends(h.daemon)[0].body!.text).toBe(`${GOAL}\n\nRequested workers (you may change them):\n1. Codex: Filter saved items.`);
		expect(card()).toHaveTextContent("Swarm");
		expect(card()).toHaveTextContent(GOAL);
		expect(card()).toHaveTextContent("Codex · Filter saved items.");
		expect(storedWorkers()).toEqual([]);
	});

	it("has no model or approval picker and rests one line high", async () => {
		h.pickers = true;
		const { user } = renderChat();
		const tools = () => within(screen.getByRole("group", { name: "Message tools" })).getAllByRole("button").map((button) => button.getAttribute("aria-label") ?? button.textContent);
		const approval = () => within(screen.getByRole("group", { name: "Send message controls" })).queryByRole("button", { name: /access|approval|permission/i });
		await settle();
		const before = tools();
		expect(before.length).toBeGreaterThan(1);
		expect(messageBox().className).toContain("min-h-14");

		await turnOn(user);

		expect(tools()).toEqual(["Add"]);
		// The marker stands where the approval picker was, before the mic and Send.
		const controls = screen.getByRole("group", { name: "Send message controls" });
		expect(within(controls).getAllByRole("button")[0]).toBe(marker());
		expect(approval()).not.toBeInTheDocument();
		expect(messageBox().className).not.toContain("min-h-14");
		await user.click(marker()!);
		expect(tools()).toEqual(before);
		expect(messageBox().className).toContain("min-h-14");
	});

	it("keeps a quote, a file line and a canvas comment in the draft, each removable", async () => {
		writeChatExcerptReferences(scope(worker), [{ id: "quote", conversationId: chatFixtureEmpty.conversationId, messageId: "source", revision: 1, role: "assistant", text: "The titles wrap twice." }]);
		writeChatFileReferences(scope(worker), [{ id: "line", order: 2, sessionId: worker.id, path: "src/Size.tsx", side: "file", line: 42, endLine: 42, lines: [{ kind: "context", text: "const size = 1;" }], source: { kind: "workspace" }, truncated: false } as never]);
		const { client, user } = renderChat();
		act(() => { client.setQueryData(sessionCanvasQueryKey(worker.id), { frames: [], comments: [{ id: "note", frameId: "one", text: "Widen the list.", x: 1, y: 1, createdAt: "2026-01-01T00:00:00Z" }] }); });
		await turnOn(user);

		const kept = screen.getByRole("group", { name: "Stays in draft" });
		expect(kept).toHaveTextContent("“The titles wrap twice.”");
		expect(kept).toHaveTextContent("Size.tsx · L42 · file");
		expect(kept).toHaveTextContent("Canvas comment");

		await user.click(within(kept).getByRole("button", { name: "Remove “The titles wrap twice.”" }));

		expect(readChatSessionDraft(scope(worker)).composer.excerpts ?? []).toEqual([]);
		await user.click(within(kept).getByRole("button", { name: "Remove Size.tsx · L42 · file" }));
		expect(readChatSessionDraft(scope(worker)).composer.fileReferences ?? []).toEqual([]);
		expect(kept).toHaveTextContent("Canvas comment");
	});

	it.each([
		["with the time it resets", new Date(Date.now() + 3_600_000).toISOString(), true],
		["with no time when none is known", undefined, false],
	])("says the orchestrator is at its usage limit, %s, and still sends", async (_name, resetsAt, timed) => {
		h.workspaces = project([session("orch-1", { kind: "orchestrator", lastTurnFailure: { turnId: "held", usageLimited: true } }), worker]);
		h.daemon.turns["orch-1"] = [{ id: "held", state: "failed", usageLimit: { resetsAt, autoResume: false } }];
		useSwarmStore.setState({ on: { [worker.id]: true } });
		renderChat();

		expect(await screen.findByText("Usage limit reached")).toBeInTheDocument();
		if (timed) expect(await screen.findByText(/^Resets at .+\.$/)).toBeInTheDocument();
		else expect(screen.queryByText(/^Resets at/)).not.toBeInTheDocument();
		await waitFor(() => expect(sendButton()).toBeEnabled());
	});

	it("reads no chat of an orchestrator that is at no limit", async () => {
		useSwarmStore.setState({ on: { [worker.id]: true } });
		renderChat();
		await settle();

		expect(h.daemon.calls.filter((call) => call.path.endsWith("/conversation"))).toEqual([]);
		expect(screen.queryByText("Usage limit reached")).not.toBeInTheDocument();
	});
});

describe("the card of a sent goal", () => {
	it("keeps its place, with no status, while later messages come after it", async () => {
		h.snapshot = { ...withPastMessage, latestSequence: 1 };
		const { user, show } = renderChat();
		await startedSwarm(user);

		h.snapshot = { turns: [turn("done", "completed"), turn("next", "completed")], items: [userMessage("done", PAST_MESSAGE), { ...userMessage("next", "Check the print layout."), sequence: 2 }], latestSequence: 2 };
		show(worker);
		await settle();

		expect(card()).not.toHaveTextContent("Sending…");
		expect(within(card()).queryByRole("button")).not.toBeInTheDocument();
		expect(card().compareDocumentPosition(screen.getByText("Check the print layout.")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(card().compareDocumentPosition(screen.getByText(PAST_MESSAGE)) & Node.DOCUMENT_POSITION_PRECEDING).toBeTruthy();
	});

	it("goes, in the orchestrator's own chat, once the goal is a message there", async () => {
		h.daemon.send = "hold";
		const { user, show } = renderChat(orchestrator);
		await startSwarm(user);
		await waitFor(() => expect(h.daemon.answer).toBeDefined());
		expect(cards()).toHaveLength(1);
		const clientMessageId = swarmSends(h.daemon)[0].body!.clientMessageId as string;

		h.snapshot = { turns: [turn("own", "running")], items: [{ ...userMessage("own", GOAL), clientMessageId } as never] };
		show(orchestrator);

		expect(cards()).toEqual([]);
	});

	it("is found, with no press, when only the reply was lost", async () => {
		h.daemon.send = "lose-reply";
		const { user } = renderChat();

		await startSwarm(user);

		await waitFor(() => expect(useSwarmStore.getState().requests).toEqual({}));
		expect(card()).not.toHaveTextContent("No reply yet");
		expect(within(card()).queryByRole("button")).not.toBeInTheDocument();
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("says no reply yet while the record cannot be read, and Retry only looks", async () => {
		h.daemon.send = "lose-request";
		h.daemon.recordRoute = "unreadable";
		const { user } = renderChat();
		await startSwarm(user);
		await cardSays(NO_REPLY);
		expect(boxText()).toBe("");
		expect(trash()).not.toBeInTheDocument();

		await user.click(inCard("Retry")!);
		await settle();

		expect(card()).toHaveTextContent(NO_REPLY);
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("says it was not delivered once that is known, and Retry sends the same goal once", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderChat();
		await startSwarm(user);
		await cardSays(NOT_DELIVERED);
		expect(trash()).toBeInTheDocument();
		h.daemon.send = "accept";

		await user.click(inCard("Retry")!);

		await waitFor(() => expect(useSwarmStore.getState().requests).toEqual({}));
		expect(card()).not.toHaveTextContent(NOT_DELIVERED);
		const sends = swarmSends(h.daemon);
		expect(sends).toHaveLength(2);
		expect(sends[1].body).toEqual(sends[0].body);
	});

	it("can be thrown away and brought back", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderChat();
		await startSwarm(user);
		await cardSays(NOT_DELIVERED);

		await user.click(trash()!);
		expect(screen.getByText("Unsent message discarded")).toBeInTheDocument();
		expect(screen.queryByText(GOAL)).not.toBeInTheDocument();
		await press(user, "Undo");

		await cardSays(GOAL);
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("opens the orchestrator's chat from its name", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderChat();
		await startSwarm(user);
		await cardSays(NOT_DELIVERED);

		await user.click(inCard("Project orchestrator")!);

		expect(h.navigate).toHaveBeenLastCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "orch-1" }) }));
	});

	it("is still there when the app is reopened", async () => {
		useSwarmStore.setState({
			requests: { "local:proj-1:worker-1": { projectId: "proj-1", sessionId: "worker-1", orchestratorId: "orch-1", clientMessageId: "ao-task-1", text: GOAL, draftText: GOAL, workers: [], boxFiles: [], files: [], createdAt: new Date().toISOString() } },
		});
		renderChat(worker, { text: "" });

		await cardSays(NOT_DELIVERED);
		expect(card()).toHaveTextContent(GOAL);
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});
});

describe("files in the box", () => {
	const file = (id: string) => ({ id, path: `.ao/attachments/${id}.txt`, name: `${id}.txt`, mimeType: "text/plain", bytes: 2 });
	const boxFiles = () => readChatSessionDraft(scope(worker)).composer.attachments.map((entry) => entry.name);

	beforeEach(() => {
		setApiBaseUrl("http://127.0.0.1:3001");
		vi.stubGlobal("fetch", vi.fn(async () => new Response("hi")));
	});
	afterEach(() => vi.unstubAllGlobals());

	it("go with the goal and leave the box at Send", async () => {
		writeChatAttachments(scope(worker), [file("notes")]);
		const { user } = renderChat();

		await startedSwarm(user);

		expect(boxFiles()).toEqual([]);
		expect(h.daemon.calls.find((call) => call.path.endsWith("/attachments"))).toMatchObject({ sessionId: "orch-1" });
		expect(vi.mocked(fetch).mock.calls[0][0]).toContain("/sessions/worker-1/");
	});

	it("come back with the text when the send is refused", async () => {
		h.daemon.send = { status: 400, code: "CHAT_MESSAGE_TOO_LONG", message: "The message is too long" };
		writeChatAttachments(scope(worker), [file("notes")]);
		const { user } = renderChat();

		await startSwarm(user);

		await screen.findByRole("alert");
		await waitFor(() => expect(boxFiles()).toEqual(["notes.txt"]));
		expect(screen.getByRole("button", { name: "Remove notes.txt" })).toBeInTheDocument();
	});

	it("do not make a goal on their own", async () => {
		writeChatAttachments(scope(worker), [file("notes")]);
		const { user } = renderChat(worker, { text: "" });
		await turnOn(user);

		expect(sendButton()).toBeDisabled();
	});
});

describe("a swarm the orchestrator has", () => {
	it("leaves the chat free to start the next one", async () => {
		const { user } = renderChat();
		await startedSwarm(user);
		act(() => h.composer.current!.setDraft("Add page numbers."));

		await startedSwarm(user);

		expect(swarmSends(h.daemon).map((call) => call.body!.text)).toEqual([GOAL, "Add page numbers."]);
		expect(cards()).toHaveLength(2);
	});

	it("opens nothing, and nothing is read about its progress", async () => {
		const { user } = renderChat();

		await startedSwarm(user);
		await settle();

		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		expect(h.daemon.calls.filter((call) => call.path.endsWith("/task") && call.sessionId === "orch-1")).toEqual([]);
	});
});

describe("a chat's recorded swarms", () => {
	const SENT = "Fix long titles.\n\nRequested workers (you may change them):\n1. Claude Code: Review the keyboard\n2. Codex: Add a test\n   for long titles";
	const record = (over: Partial<Swarm> = {}): Swarm => ({
		id: "sw1", projectId: "proj-1", clientMessageId: "ao-task-1", recipientSessionId: "orch-1", sentToSessionId: "orch-1",
		startedInSessionId: "worker-1", goal: SENT, turnId: "turn-goal", requestedAt: "2026-01-01T00:00:00Z", state: "open", workers: [], ...over,
	});
	const started = (id: string, over: Partial<SwarmWorker> = {}): SwarmWorker => ({ sessionId: id, name: id, agent: "claude-code", state: "working", ...over });
	const shown = (swarm: Swarm, over: WorkspaceSession[] = []) => {
		h.daemon.swarms = [swarm];
		h.workspaces = project([worker, orchestrator, ...over]);
		return renderChat(worker, { text: "" });
	};
	const entry = (name: string | RegExp) => screen.findByRole("button", { name });
	const view = () => useUiStore.getState().inspectorSessions[worker.id];

	beforeEach(() => {
		h.pickers = true;
		resetSessionSearchReveals();
		useUiStore.setState({ inspectorSessions: {} });
	});

	it("shows the card again after a reload, with the workers asked for", async () => {
		shown(record());

		await waitFor(() => expect(card()).toHaveTextContent("Fix long titles."));
		expect(card()).not.toHaveTextContent("Requested workers");
		expect(card()).toHaveTextContent("Claude Code · Review the keyboard");
		expect(card()).toHaveTextContent("Codex · Add a test for long titles");
		expect(card()).toHaveTextContent("Waiting for workers");
		// As the approved design has it: the way in before a worker starts is the + menu.
		expect(screen.queryByRole("button", { name: "View swarm" })).not.toBeInTheDocument();
	});

	it("offers the view in the + menu while waiting for the first worker", async () => {
		const { user } = shown(record());
		await cardSays("Waiting for workers");

		await openMenu(user);

		await user.click(await screen.findByRole("menuitem", { name: /View swarm/ }));
		expect(view()).toMatchObject({ view: "swarm", isOpen: true });
	});

	it.each([
		["Swarm started", record({ workers: [started("w1")] })],
		["Swarm partly started", record({ workers: [started("w1"), { name: "Tests", agent: "codex", state: "failed", reasonCode: "never_started" }] })],
		["Failed", record({ state: "failed", reason: "The orchestrator stopped.", workers: [] })],
		["Stopped", record({ state: "stopped", workers: [] })],
	])("says %s under the goal", async (line, swarm) => {
		shown(swarm);

		await cardSays(line);
		expect(card()).not.toHaveTextContent("Review the keyboard");
		expect(within(card()).getByRole("button", { name: "View swarm" })).toBeInTheDocument();
	});

	it("says Swarm paused and until when, while every worker's account is out", async () => {
		const resetsAt = new Date(Date.now() + 3_600_000).toISOString();
		h.daemon.turns.w1 = [{ id: "t1", usageLimit: { resetsAt } }];
		shown(record({ workers: [started("w1")] }), [session("w1", { lastTurnFailure: { turnId: "t1", usageLimited: true } as WorkspaceSession["lastTurnFailure"] })]);

		await cardSays("Swarm paused");
		expect(card()).toHaveTextContent("Usage limit reached");
		await waitFor(() => expect(card()).toHaveTextContent(/Resets at \d/));
	});

	it("shows a finished swarm's answer and files after the goal, and no status line", async () => {
		shown(record({
			state: "done", endedAt: "2026-01-01T01:00:00Z", result: "Both titles wrap now.",
			workers: [started("w1", { state: "finished", files: ["notes.md"] }), started("w2", { state: "finished", reused: true, files: ["other.md"] })],
		}));

		const result = await screen.findByTestId("swarm-result");
		expect(result).toHaveTextContent("Project orchestrator");
		expect(result).toHaveTextContent("Both titles wrap now.");
		expect(result).toHaveTextContent("notes.md");
		expect(result).not.toHaveTextContent("other.md");
		expect(within(result).getByRole("button", { name: "Open" })).toBeInTheDocument();
		expect(card()).not.toHaveTextContent("Swarm started");
		expect(within(card()).queryByRole("button", { name: "View swarm" })).not.toBeInTheDocument();
	});

	it("says in the answer's place which worker failed and why, with its name as it was typed", async () => {
		shown(record({
			state: "failed", endedAt: "2026-01-01T01:00:00Z",
			reason: 'worker w1 failed: The agent refused the effort setting "*Max*". Choose another one in the chat\'s settings, then send your message again.\nset ACP session option "effort": {"code":-32602,"message":"Invalid params"}',
			workers: [started("w1", { name: "1. Update <notes> *tests*", state: "failed" })],
		}));

		const result = await screen.findByTestId("swarm-result");
		await waitFor(() => expect(result).toHaveTextContent("1. Update <notes> *tests*: the agent refused the effort setting “*Max*”."));
		expect(result).not.toHaveTextContent("Invalid params");
	});

	it("says Failed in the answer's place when no plain message covers the error", async () => {
		shown(record({
			state: "failed", endedAt: "2026-01-01T01:00:00Z",
			reason: 'worker w1 failed: ACP session/prompt: {"code":-32603,"message":"Internal error"}',
			workers: [started("w1", { state: "failed" })],
		}));

		expect(await screen.findByTestId("swarm-result")).toHaveTextContent(/^Project orchestratorFailed$/);
	});

	it("says Finished under the goal when a finished swarm left no result text", async () => {
		shown(record({ state: "done", workers: [started("w1", { state: "finished" })] }));

		await cardSays("Finished");
		expect(screen.queryByTestId("swarm-result")).not.toBeInTheDocument();
		expect(within(card()).getByRole("button", { name: "View swarm" })).toBeInTheDocument();
	});

	const DRAWN = ["Fix long titles.", "Both titles wrap now.", "Sort the sizes.", "Sizes are in order."];
	/** Two settled goals, one after the other, by the service's clock. */
	const settled = (firstId: string, secondId: string) => [
		record({ clientMessageId: firstId, goal: DRAWN[0], state: "done", endedAt: "2026-01-01T01:00:00Z", result: DRAWN[1] }),
		record({ id: "sw2", clientMessageId: secondId, goal: DRAWN[2], requestedAt: "2026-01-01T02:00:00Z", endedAt: "2026-01-01T03:00:00Z", state: "done", result: DRAWN[3] }),
	];
	const drawnOrder = () => [...cards(), ...screen.queryAllByTestId("swarm-result")]
		.sort((a, b) => (a.compareDocumentPosition(b) & Node.DOCUMENT_POSITION_FOLLOWING ? -1 : 1))
		.map((row) => row.textContent);
	const inOrder = DRAWN.map((text) => expect.stringContaining(text));
	const sentIds = () => (useSwarmStore.getState().sent[`local:proj-1:${worker.id}`] ?? []).map((of) => of.clientMessageId);
	// A chat whose counter is past its last row, as after an edit hid later ones.
	const chatAt = (latestSequence: number) => {
		h.snapshot = { turns: [turn("done", "completed")], items: [userMessage("done", PAST_MESSAGE)], latestSequence };
	};

	it("keeps each answer under its own goal after a reload, the records newest first", async () => {
		h.daemon.swarms = settled("ao-task-1", "ao-task-2").reverse();
		h.workspaces = project([worker, orchestrator]);
		renderChat(worker, { text: "" });

		await screen.findByText(DRAWN[3]!);
		expect(drawnOrder()).toEqual(inOrder);
	});

	it.each([["", 1], [", with the counter past the last row", 7]])("keeps each answer under its own goal while they are sent here%s", async (_name, latestSequence) => {
		chatAt(latestSequence);
		const { user, client } = renderChat(worker, { text: DRAWN[0] });
		const listed = async (swarms: Swarm[]) => {
			h.daemon.swarms = swarms;
			await client.invalidateQueries({ queryKey: ["swarms"] });
		};
		await startedSwarm(user);
		await listed(settled(sentIds()[0]!, "unsent").slice(0, 1));
		await screen.findByText(DRAWN[1]!);
		act(() => h.composer.current!.setDraft(DRAWN[2]!));
		await startedSwarm(user);
		await listed(settled(sentIds()[0]!, sentIds()[1]!).reverse());

		await screen.findByText(DRAWN[3]!);
		expect(drawnOrder()).toEqual(inOrder);
	});

	it("keeps a goal sent from another window under the one sent here, with the counter past the last row", async () => {
		chatAt(7);
		const { user, client } = renderChat(worker, { text: DRAWN[0] });
		await startedSwarm(user);

		h.daemon.swarms = settled(sentIds()[0]!, "sent-elsewhere").reverse();
		await client.invalidateQueries({ queryKey: ["swarms"] });

		await screen.findByText(DRAWN[3]!);
		expect(drawnOrder()).toEqual(inOrder);
	});

	it("takes over the card drawn at Send, never a second one", async () => {
		const { user, client } = renderChat();
		await startedSwarm(user);
		const id = useSwarmStore.getState().sent[`local:proj-1:${worker.id}`]![0]!.clientMessageId;

		h.daemon.swarms = [record({ clientMessageId: id, goal: GOAL, requestedAt: new Date().toISOString() })];
		await client.invalidateQueries({ queryKey: ["swarms"] });

		await cardSays("Waiting for workers");
		expect(cards()).toHaveLength(1);
	});

	it("says what the record holds once it is read, as after the queued goal was edited", async () => {
		const { user, client } = renderChat();
		await startedSwarm(user);

		const goal = "Shorten the shelf names.\n\nRequested workers (you may change them):\n1. Codex: Check narrow windows";
		h.daemon.swarms = [record({ clientMessageId: sentIds()[0]!, goal, requestedAt: new Date().toISOString() })];
		await client.invalidateQueries({ queryKey: ["swarms"] });

		await cardSays("Shorten the shelf names.");
		expect(card()).not.toHaveTextContent(GOAL);
		expect(card()).toHaveTextContent("Codex · Check narrow windows");
		expect(card()).not.toHaveTextContent("Requested workers");
		expect(cards()).toHaveLength(1);
	});

	describe("of a goal with an image", () => {
		beforeEach(() => {
			setApiBaseUrl("http://127.0.0.1:3001");
			vi.stubGlobal("fetch", vi.fn(async () => new Response("hi")));
		});
		afterEach(() => vi.unstubAllGlobals());

		const image = ".ao/attachments/attachment-a1.png";
		const asked: SwarmDraftWorker[] = [{ agent: "codex", task: "Check narrow windows" }];

		it.each([
			["with words", `Match ${image} exactly.`, [], "Match [Image 1] exactly."],
			["alone", image, [], "[Image 1]"],
			["alone with workers asked for", image, asked, "[Image 1]"],
		])("reads as it did at Send once the record is read, sent %s", async (_, text, workers, says) => {
			// As the service names them, so the app reads them back as its own.
			h.daemon.stagedName = "attachment";
			writeChatAttachments(scope(worker), [{ id: "shot", path: image, name: "shot.png", mimeType: "image/png", bytes: 2 }]);
			h.sidePanel = true;
			const { user, client } = renderChat(worker, { text });
			act(() => setSwarmWorkers(worker.id, workers));
			await startedSwarm(user);
			await cardSays(says);

			// The record keeps the message as sent.
			const goal = swarmSends(h.daemon)[0]!.body!.text as string;
			h.daemon.swarms = [record({ clientMessageId: sentIds()[0]!, goal, requestedAt: new Date().toISOString() })];
			await client.invalidateQueries({ queryKey: ["swarms"] });

			await cardSays("Waiting for workers");
			expect(card()).toHaveTextContent(says);
			expect(card()).not.toHaveTextContent(".ao/attachments");
			expect(card()).not.toHaveTextContent("Requested workers");
			for (const each of workers) expect(card()).toHaveTextContent(each.task);

			// The panel shows its state without repeating the goal or attachment path.
			await openMenu(user);
			await user.click(await screen.findByRole("menuitem", { name: /View swarm/ }));
			const panel = await screen.findByTestId("swarm-panel");
			await within(panel).findByText("In progress");
			expect(panel).not.toHaveTextContent(says);
			expect(panel).not.toHaveTextContent(".ao/attachments");
		});
	});

	it("keeps the workers asked for listed while the record has started none", async () => {
		const { user, client } = renderChat();
		act(() => setSwarmWorkers(worker.id, [{ agent: "codex", task: "Check narrow windows" }]));
		await startedSwarm(user);

		// The service keeps the message as it was sent.
		const goal = swarmSends(h.daemon)[0]!.body!.text as string;
		h.daemon.swarms = [record({ clientMessageId: sentIds()[0]!, goal, requestedAt: new Date().toISOString() })];
		await client.invalidateQueries({ queryKey: ["swarms"] });

		await cardSays("Waiting for workers");
		expect(card()).toHaveTextContent("Codex · Check narrow windows");
		expect(card()).not.toHaveTextContent("Requested workers");
	});

	it("keeps the answer under a goal sent from here when the service's clock is behind", async () => {
		const { user, client } = renderChat();
		await startedSwarm(user);
		const id = useSwarmStore.getState().sent[`local:proj-1:${worker.id}`]![0]!.clientMessageId;

		h.daemon.swarms = [record({ clientMessageId: id, goal: GOAL, state: "done", endedAt: "2026-01-01T01:00:00Z", result: "Done and tested." })];
		await client.invalidateQueries({ queryKey: ["swarms"] });

		const result = await screen.findByTestId("swarm-result");
		expect(card().compareDocumentPosition(result) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	});

	it("draws no card for a goal this chat already shows as its own message", async () => {
		h.daemon.swarms = [record({ startedInSessionId: "orch-1", workers: [started("w1")] })];
		renderChat(orchestrator, { text: "" });

		expect(await entry("View swarm")).toBeInTheDocument();
		expect(cards()).toHaveLength(0);
	});

	it("keeps to what a service without the record can show", async () => {
		h.daemon.recordRoute = "gone";
		shown(record());

		await settle();
		expect(cards()).toHaveLength(0);
		expect(screen.queryByRole("button", { name: /swarm|result/i })).not.toBeInTheDocument();
	});

	it("waits for the first worker of a swarm started here, and not of a refused one", async () => {
		h.daemon.send = { status: 400, code: "CHAT_MESSAGE_TOO_LONG", message: "The message is too long" };
		const { user } = renderChat();
		await startSwarm(user);
		await screen.findByRole("alert");
		expect(useSwarmStore.getState().awaited).toEqual({});

		h.daemon.send = "accept";
		await user.click(sendButton());

		await waitFor(() => expect(useSwarmStore.getState().sent[`local:proj-1:${worker.id}`]).toHaveLength(1));
		const [sent] = useSwarmStore.getState().sent[`local:proj-1:${worker.id}`]!;
		expect(useSwarmStore.getState().awaited[worker.id]).toBe(sent!.clientMessageId);
	});

	it("says Swarm needs you at the message box before any worker exists, and opens the panel", async () => {
		h.daemon.turns["orch-1"] = [{ id: "turn-goal" }];
		h.daemon.activities["orch-1"] = [{ id: "q1", requestId: "req-1", turnId: "turn-goal", activityKind: "user_input", status: "pending" }];
		h.daemon.swarms = [record()];
		h.workspaces = project([worker, session("orch-1", { kind: "orchestrator", status: "needs_input", activity: { state: "blocked", lastActivityAt: "2026-01-01T00:00:00Z" } })]);
		const { user } = renderChat(worker, { text: "" });

		const needs = await entry("Swarm needs you");
		expect(view()?.view).not.toBe("swarm");
		needs.focus();
		await user.keyboard("{Enter}");
		expect(view()).toMatchObject({ view: "swarm", isOpen: true });
	});

	describe("while the goal's agent waits for the person", () => {
		const asking = session("orch-1", { kind: "orchestrator", status: "needs_input" });
		const finished = (id: string, over: Partial<Swarm> = {}) =>
			record({ id, clientMessageId: `ao-task-${id}`, state: "done", endedAt: "2026-01-01T01:00:00Z", workers: [started(`${id}-worker`, { state: "finished" })], ...over });

		it("asks for the reports of a running swarm for its card, and of no finished one", async () => {
			h.daemon.swarms = [
				finished("answered", { result: "Done." }),
				finished("unanswered"),
				record({ id: "older", clientMessageId: "ao-task-older", requestedAt: "2026-01-01T02:00:00Z", workers: [started("older-worker")] }),
				// The chat's own, which the message box asks for too.
				record({ id: "newest", clientMessageId: "ao-task-newest", requestedAt: "2026-01-01T03:00:00Z", workers: [started("newest-worker")] }),
			];
			h.workspaces = project([worker, asking]);
			const { client } = renderChat(worker, { text: "" });

			await waitFor(() => expect(cards()).toHaveLength(4));
			await waitFor(() => expect(h.daemon.reportReads.flat()).toContain("older-worker"));
			await waitFor(() => expect(client.isFetching()).toBe(0));
			expect(new Set(h.daemon.reportReads.flat())).toEqual(new Set(["older-worker", "newest-worker"]));
			expect(cards().filter((drawn) => drawn.textContent?.includes("Finished"))).toHaveLength(1);
		});

		it("still needs you at the message box for a finished swarm, asked about a report from before its end", async () => {
			h.daemon.reports = [{ sessionId: "sw1-worker", deliveredTurnId: "turn-report", createdAt: "2026-01-01T00:59:00Z" }];
			h.daemon.activities["orch-1"] = [{ id: "q1", requestId: "req-1", turnId: "turn-report", activityKind: "user_input", status: "pending" }];
			h.daemon.swarms = [finished("sw1", { result: "Done." })];
			h.workspaces = project([worker, asking]);
			renderChat(worker, { text: "" });

			expect(await entry("Swarm needs you")).toBeInTheDocument();
		});
	});

	it("offers only the view of an open swarm in the + menu", async () => {
		const { user } = shown(record({ workers: [started("w1")] }));
		// On the card and at the message box.
		await waitFor(() => expect(screen.getAllByRole("button", { name: "View swarm" })).toHaveLength(2));

		await openMenu(user);

		expect(await screen.findByRole("menuitem", { name: /View swarm\s*See worker activity/ })).toBeInTheDocument();
		expect(screen.queryByRole("menuitem", { name: /^Start swarm/ })).not.toBeInTheDocument();
	});

	it("offers the result and a new swarm in the + menu once finished, and goes to the result", async () => {
		const { user } = shown(record({ state: "done", result: "Done.", workers: [started("w1", { state: "finished" })] }));
		// The message box's button goes to the answer, as the menu row does, not to the panel.
		await user.click(await entry("View result"));
		await waitFor(() => expect(peekSessionSearchReveal(worker.id)).toMatchObject({ messageId: "swarm-result:sw1" }));
		expect(view()?.view).not.toBe("swarm");
		resetSessionSearchReveals();

		await openMenu(user);
		expect(await swarmRow()).toBeInTheDocument();
		await user.click(screen.getByRole("menuitem", { name: /View result\s*See the result in chat/ }));

		expect(peekSessionSearchReveal(worker.id)).toMatchObject({ messageId: "swarm-result:sw1" });
	});

	describe("going from an update to its row", () => {
		type Item = ConversationSnapshot["items"][number];
		const later = { ...userMessage("late", "A later turn."), sequence: 40 } as Item;
		const activity = (id: string, activityKind: string, status: string, over: Record<string, unknown> = {}) =>
			({ kind: "activity", id, turnId: "late", activityKind, status, summary: `Ask ${id}`, requestId: `request-${id}`, sequence: 41, revision: 0, createdAt: "2026-01-01T00:00:00Z", ...over }) as unknown as Item;
		const steer = activity("steer-1", "status", "completed", { summary: "Also wrap the subtitle.", detail: { event: "steer", text: "Also wrap the subtitle.", origin: "automation", senderSessionId: "orch-1" } });
		const approval = (status: string) => activity("ask-1", "approval", status, { detail: { toolName: "Bash", input: { command: "npm test" } } });
		const choice = (status: string) =>
			activity("ask-2", "user_input", status, { detail: { message: "Which order?", requestedSchema: { type: "object", properties: { order: { type: "string", title: "Which order?", enum: ["Newest", "Oldest"] } } } } });
		const line = (id: string, over: Parameters<typeof feedEntry>[1]) =>
			feedEntry(1, { id, text: "Look at the titles.", from: { sessionId: "orch-1", name: "Orchestrator" }, to: { sessionId: "worker-1", name: "worker-1" }, chat: { sessionId: "worker-1", sequence: 1 }, ...over });
		const question = (id: string, state: string) => line(id, { kind: "question", state, from: { sessionId: "worker-1", name: "worker-1" }, to: undefined });

		/** Opens the entry from Updates. */
		const jump = async (entry: ReturnType<typeof line>, items: Item[], older?: Item[], late: "running" | "completed" = "completed") => {
			const swarm = record({ workers: [started("worker-1")] });
			h.reveals = true;
			h.panel = swarm;
			h.older = older;
			h.daemon.swarms = [swarm];
			h.daemon.feed = createFeedService();
			h.daemon.feed.write(entry);
			h.workspaces = project([worker, orchestrator]);
			h.snapshot = { turns: [turn("near", "completed"), turn("late", late)], items, latestSequence: 41, oldestSequence: older ? 40 : 1 };
			const { user } = renderChat(worker, { text: "" });
			await settle();
			await user.click(await screen.findByRole("tab", { name: "Updates" }));
			const conversations = await screen.findByRole("list", { name: "Conversations" });
			await user.click(await within(conversations).findByRole("button", { name: /Look at the titles/ }));
			const updates = await screen.findByRole("list", { name: "Swarm updates" });
			await user.click(await within(updates).findByRole("button", { name: /Look at the titles/ }));
		};
		/** The row the chat lit up, by the id the jump looked for. */
		const reached = (id: string) =>
			waitFor(() => {
				const marked = Array.from(document.querySelectorAll(".chat-annotation-target"), (row) => row.closest<HTMLElement>("[data-chat-message-id], [data-chat-activity-id], [data-chat-focus-id]")?.dataset);
				expect(marked.map((row) => row?.chatMessageId ?? row?.chatActivityId ?? row?.chatFocusId)).toEqual([id]);
			}, { timeout: 3_000 });

		beforeEach(() => resetSwarmViews());

		it("reaches a message the chat holds", async () => {
			await jump(line("message:near-message", {}), [userMessage("near", "The near one."), later]);
			await reached("near-message");
		});

		it("reads further back for a message not loaded yet, and reaches it", async () => {
			await jump(line("message:near-message", {}), [later], [userMessage("near", "The near one.")]);
			await reached("near-message");
		});

		it("reaches a message another session sent", async () => {
			const sent = { ...userMessage("near", "The near one."), origin: "automation", senderSessionId: "orch-1" } as Item;
			await jump(line("message:near-message", {}), [sent, later]);
			await reached("near-message");
		});

		it("reaches a message steered into a running turn", async () => {
			await jump(line("steer:steer-1", {}), [later, steer]);
			await reached("steer-1");
		});

		it.each([["a permission", approval("approved")], ["a choice", choice("completed")]])("reaches %s that was answered", async (_, item) => {
			const { id } = item as { id: string };
			await jump(question(`question:${id}`, "resolved"), [later, item]);
			await reached(id);
		});

		it.each([["a permission", approval("pending")], ["a choice", choice("pending")]])("opens the chat without a failure for %s still waiting", async (_, item) => {
			// As it waits for real: in the turn still running.
			await jump(question(`question:${(item as { id: string }).id}`, "pending"), [later, item], undefined, "running");
			expect(h.navigate).toHaveBeenCalled();
			// Past every retry the reveal makes for a row. Not inside act(), which
			// holds back the renders those retries run on.
			await expect(screen.findByText(/could not be brought into view|no longer available/, undefined, { timeout: 3_500 })).rejects.toThrow();
		});
	});

	describe("going to the answer", () => {
		const done = record({ state: "done", endedAt: "2026-01-01T01:00:00Z", result: "Both titles wrap now.", workers: [started("w1", { state: "finished" })] });
		const reached = async () => {
			const answer = await screen.findByTestId("swarm-result");
			await waitFor(() => expect(answer).toHaveClass("chat-annotation-target"));
			// Past the chat's retries for a row it cannot find.
			await act(() => new Promise((resolve) => setTimeout(resolve, 2_000)));
			expect(screen.queryByText(/could not be brought into view/)).not.toBeInTheDocument();
		};

		beforeEach(() => {
			h.reveals = true;
		});

		it.each<[string, (user: User) => Promise<void>]>([
			["the message box", async (user) => user.click(await entry("View result"))],
			["the + menu", async (user) => {
				await openMenu(user);
				await user.click(await screen.findByRole("menuitem", { name: /View result\s*See the result in chat/ }));
			}],
			["the panel", async (user) => user.click(await entry("View result in chat"))],
		])("marks it from %s", async (_from, click) => {
			h.panel = done;
			const { user } = shown(done);
			await screen.findByTestId("swarm-result");

			await click(user);

			await reached();
		}, 10_000);

		it("loads back to an answer further back than the loaded messages", async () => {
			h.snapshot = {
				turns: [turn("late", "completed")],
				items: [{ ...userMessage("late", "A later question."), sequence: 40, createdAt: "2026-01-02T00:00:00Z" }],
				latestSequence: 40,
				oldestSequence: 40,
			};
			h.older = [userMessage("done", PAST_MESSAGE)];
			const { user } = shown(done);
			const button = await entry("View result");
			expect(screen.queryByTestId("swarm-result")).not.toBeInTheDocument();

			await user.click(button);

			await reached();
		}, 10_000);
	});

	// The orchestrator's own chat, or the one that got the goal: the goal is a message there.
	describe("in the chat that got the goal", () => {
		type Item = ConversationSnapshot["items"][number];
		const message = (id: string, over: Record<string, unknown>) =>
			({ kind: "message", id, turnId: "turn-goal", role: "user", origin: "human", streaming: false, text: "", sequence: 1, revision: 0, createdAt: "2026-01-01T00:00:00Z", ...over }) as Item;
		const goal = (over: Record<string, unknown> = {}) => message("goal-message", { clientMessageId: "ao-task-1", text: SENT, ...over });
		const answer = (id: string, text: string, over: Record<string, unknown> = {}) =>
			message(id, { turnId: "turn-wake", role: "assistant", origin: "agent", text, sequence: 3, createdAt: "2026-01-01T00:50:00Z", ...over });
		const chat = (...items: Item[]) => ({ turns: [turn("turn-goal", "completed"), turn("turn-wake", "completed")], items, latestSequence: Math.max(0, ...items.map((item) => item.sequence)) });
		const row = (id: string) => document.querySelector<HTMLElement>(`[data-chat-message-id="${id}"]`)!;
		const goalRow = () => row("goal-message");
		const queuedRow = () => document.querySelector<HTMLElement>(".queue-dock-row-content")!;
		const goalQueued = () => ({ turns: [turn("busy", "running"), turn("turn-goal", "queued")], items: [goal()] });
		const rowSays = (text: string | RegExp, id = "goal-message") => waitFor(() => expect(row(id)).toHaveTextContent(text));
		const opened = (swarm: Swarm | undefined, ...items: Item[]) => {
			h.daemon.swarms = swarm ? [swarm] : [];
			h.snapshot = chat(...items);
			h.workspaces = project([orchestrator, worker, session("w1", { title: "Keyboard review" }), session("w2", { title: "Page count" })]);
			return renderChat(orchestrator, { text: "" });
		};
		const done = record({
			state: "done", endedAt: "2026-01-01T01:00:00Z", result: "Both titles wrap now.",
			workers: [started("w1", { state: "finished", files: ["notes.md"] }), started("w2", { state: "finished", reused: true, files: ["other.md"] })],
		});

		it("draws the goal as a swarm in its own message row, copying what was sent", async () => {
			const { user } = opened(record(), goal());

			await rowSays("Waiting for workers");
			expect(goalRow()).toHaveTextContent("Swarm");
			expect(goalRow()).toHaveTextContent("Fix long titles.");
			expect(goalRow()).toHaveTextContent("Claude Code · Review the keyboard");
			expect(goalRow()).toHaveTextContent("Codex · Add a test for long titles");
			expect(goalRow()).not.toHaveTextContent("Requested workers");
			expect(cards()).toHaveLength(0);

			const copied = vi.spyOn(aoBridge.clipboard, "writeText").mockResolvedValue(undefined);
			await user.click(within(goalRow()).getByRole("button", { name: "Copy user message" }));
			expect(copied).toHaveBeenCalledWith(SENT);
			copied.mockRestore();
		});

		it.each([["a goal sent there from another chat", {}], ["a goal from New task", { startedInSessionId: undefined, startedFrom: "new_task" as const }]])(
			"says Swarm started and opens the panel from %s",
			async (_from, over) => {
				const { user } = opened(record({ ...over, workers: [started("w1")] }), goal());
				await rowSays("Swarm started");
				expect(goalRow()).not.toHaveTextContent("Review the keyboard");

				await user.click(within(goalRow()).getByRole("button", { name: "View swarm" }));

				expect(useUiStore.getState().inspectorSessions[orchestrator.id]).toMatchObject({ view: "swarm", isOpen: true });
			},
		);

		it("puts the workers' files under the answer it already holds, with no second answer", async () => {
			const { user } = opened(done, goal(), answer("first-reply", "Starting the workers.", { turnId: "turn-goal", sequence: 2, createdAt: "2026-01-01T00:00:10Z" }), answer("answer-message", "Both titles wrap now."));

			await rowSays("notes.md", "answer-message");
			expect(row("answer-message")).not.toHaveTextContent("other.md");
			expect(row("first-reply")).not.toHaveTextContent("notes.md");
			expect(screen.getAllByText("Both titles wrap now.")).toHaveLength(1);
			expect(screen.queryByTestId("swarm-result")).not.toBeInTheDocument();
			expect(screen.queryByText("Project orchestrator")).not.toBeInTheDocument();
			expect(goalRow()).not.toHaveTextContent("Swarm started");

			await user.click(within(row("answer-message")).getByRole("button", { name: "Open" }));

			await waitFor(() => expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "w1" }) })));
		});

		it("keeps each of two goals' rows and files to itself, though their answers read the same", async () => {
			const second = record({
				id: "sw2", clientMessageId: "ao-task-2", turnId: "turn-goal-2", goal: "Count the pages.", state: "done",
				requestedAt: "2026-01-01T02:00:00Z", endedAt: "2026-01-01T03:00:00Z", result: "Done.",
				workers: [started("w2", { state: "finished", files: ["pages.md"] })],
			});
			h.daemon.swarms = [second, record({ ...done, result: "Done." })];
			h.snapshot = chat(
				goal(), answer("answer-message", "Done."),
				message("goal-2", { turnId: "turn-goal-2", clientMessageId: "ao-task-2", text: "Count the pages.", sequence: 4, createdAt: "2026-01-01T02:00:00Z" }),
				answer("answer-2", "Done.", { turnId: "turn-goal-2", sequence: 5, createdAt: "2026-01-01T02:30:00Z" }),
			);
			h.workspaces = project([orchestrator, worker]);
			renderChat(orchestrator, { text: "" });

			await rowSays("notes.md", "answer-message");
			await rowSays("pages.md", "answer-2");
			expect(row("answer-message")).not.toHaveTextContent("pages.md");
			expect(row("answer-2")).not.toHaveTextContent("notes.md");
			expect(goalRow()).toHaveTextContent("Fix long titles.");
			expect(row("goal-2")).toHaveTextContent("Swarm");
		});

		describe("with two goals", () => {
			beforeEach(() => resetSwarmViews());

			const second = (over: Partial<Swarm> = {}) => record({
				id: "sw2", clientMessageId: "ao-task-2", turnId: "turn-goal-2", goal: "Count the pages.", requestedAt: "2026-01-01T02:00:00Z", ...over,
			});
			const secondGoal = () => message("goal-2", { turnId: "turn-goal-2", clientMessageId: "ao-task-2", text: "Count the pages.", sequence: 4, createdAt: "2026-01-01T02:00:00Z" });
			const panel = () => screen.getByTestId("swarm-panel");
			const panelSays = (text: string) => waitFor(() => expect(panel()).toHaveTextContent(text));
			const sidebar = () => useUiStore.getState().inspectorSessions[orchestrator.id];
			const viewOn = async (user: ReturnType<typeof userEvent.setup>, id: string) => {
				await rowSays(/View swarm/, id);
				await user.click(within(row(id)).getByRole("button", { name: "View swarm" }));
			};
			/** The message box's button; the others stand under a goal. */
			const boxButton = () => {
				const found = screen.getAllByRole("button", { name: "View swarm" }).find((button) => !button.closest("[data-chat-message-id]"));
				expect(found, "the message box's View swarm").toBeDefined();
				return found!;
			};
			const both = (first: Partial<Swarm>, later: Partial<Swarm>) => {
				h.sidePanel = true;
				const rendered = opened(undefined, goal(), secondGoal());
				h.daemon.swarms = [second(later), record(first)];
				return rendered;
			};

			it("shows the running one while the other waits in the queue", async () => {
				h.sidePanel = true;
				h.daemon.swarms = [second(), record({ workers: [started("w1", { name: "Keyboard review" })] })];
				h.snapshot = { turns: [turn("turn-goal", "running"), turn("turn-goal-2", "queued")], items: [goal(), secondGoal()] };
				h.workspaces = project([orchestrator, worker, session("w1", { title: "Keyboard review" }), session("w2", { title: "Page count" })]);
				const { user } = renderChat(orchestrator, { text: "" });
				await rowSays("Swarm started");

				await user.click(boxButton());

				await panelSays("Keyboard review");
				expect(panel()).not.toHaveTextContent("Page count");
			});

			it("opens the one asked for under each goal while both run, and the box drops that choice", async () => {
				const { user } = both({ workers: [started("w1", { name: "Keyboard review" })] }, { workers: [started("w2", { name: "Page count" })] });

				await viewOn(user, "goal-message");
				await panelSays("Keyboard review");
				await viewOn(user, "goal-2");
				await panelSays("Page count");
				await viewOn(user, "goal-message");
				await panelSays("Keyboard review");

				await user.click(boxButton());

				await panelSays("Page count");
			});

			it("drops the choice from the + menu as well", async () => {
				const { user } = both({ workers: [started("w1", { name: "Keyboard review" })] }, { workers: [started("w2", { name: "Page count" })] });
				await viewOn(user, "goal-message");
				await panelSays("Keyboard review");

				await openMenu(user);
				await user.click(await screen.findByRole("menuitem", { name: /View swarm/ }));

				await panelSays("Page count");
			});

			it("opens an older one that ended, as it ended", async () => {
				const { user } = both({ state: "done", endedAt: "2026-01-01T01:00:00Z", workers: [started("w1", { name: "Keyboard review", state: "finished" })] }, { workers: [started("w2", { name: "Page count" })] });
				await rowSays("Finished");

				await viewOn(user, "goal-message");

				await panelSays("Keyboard review");
				expect(panel()).toHaveTextContent("Finished");
			});

			it("goes back to its own rule once the chosen record is gone", async () => {
				const { user, client } = both({ workers: [started("w1", { name: "Keyboard review" })] }, { workers: [started("w2", { name: "Page count" })] });
				await viewOn(user, "goal-message");
				await panelSays("Keyboard review");

				h.daemon.swarms = [second({ workers: [started("w2", { name: "Page count" })] })];
				await act(() => client.invalidateQueries({ queryKey: ["swarms"] }));

				await panelSays("Page count");
			});

			it("keeps a chosen goal in the panel when the other's first worker shows", async () => {
				const { user, client } = both({ workers: [started("w1", { name: "Keyboard review" })] }, {});
				await viewOn(user, "goal-message");
				await panelSays("Keyboard review");
				act(() => useSwarmStore.setState({ awaited: { [orchestrator.id]: "ao-task-2" } }));

				h.daemon.swarms = [second({ workers: [started("w2", { name: "Page count" })] }), record({ workers: [started("w1", { name: "Keyboard review" })] })];
				await act(() => client.invalidateQueries({ queryKey: ["swarms"] }));
				await rowSays("Swarm started", "goal-2");

				expect(panel()).toHaveTextContent("Keyboard review");
				expect(panel()).not.toHaveTextContent("Page count");
			});

			it("opens a closed panel on the new one, once", async () => {
				const { user, client } = both({ workers: [started("w1", { name: "Keyboard review" })] }, {});
				await viewOn(user, "goal-message");
				await panelSays("Keyboard review");
				act(() => useUiStore.getState().setInspectorOpen(orchestrator.id, false));
				act(() => useSwarmStore.setState({ awaited: { [orchestrator.id]: "ao-task-2" } }));

				h.daemon.swarms = [second({ workers: [started("w2", { name: "Page count" })] }), record({ workers: [started("w1", { name: "Keyboard review" })] })];
				await act(() => client.invalidateQueries({ queryKey: ["swarms"] }));

				await panelSays("Page count");
				expect(sidebar()).toMatchObject({ view: "swarm", isOpen: true });
			});
		});

		it("says on a queued goal what was asked, not how it was sent", async () => {
			h.daemon.swarms = [record()];
			h.snapshot = goalQueued();
			renderChat(orchestrator, { text: "" });

			await waitFor(() => expect(queuedRow()).toHaveTextContent("Swarm"));
			expect(queuedRow()).toHaveTextContent("Fix long titles.");
			expect(queuedRow()).not.toHaveTextContent("Requested workers");
			expect(goalRow()).toBeNull();
			expect(cards()).toHaveLength(0);
		});

		it("edits a queued goal as it was sent, the workers asked for included", async () => {
			h.daemon.swarms = [record()];
			h.snapshot = goalQueued();
			const { user } = renderChat(orchestrator, { text: "" });
			await waitFor(() => expect(queuedRow()).toHaveTextContent("Swarm"));

			await press(user, "Edit queued message");
			await waitFor(() => expect(messageBox()).toHaveTextContent("Requested workers"));
			pressEnter();

			await waitFor(() => expect(h.editQueued).toHaveBeenCalled());
			expect(h.editQueued.mock.calls[0]).toContain(SENT);
		});

		it("draws a goal loaded from further back as a swarm, and a request to show it reaches that row", async () => {
			h.reveals = true;
			h.daemon.swarms = [record()];
			h.snapshot = { turns: [turn("late", "completed")], items: [{ ...userMessage("late", "A later question."), sequence: 40, createdAt: "2026-01-02T00:00:00Z" }], latestSequence: 40, oldestSequence: 40 };
			h.older = [goal()];
			renderChat(orchestrator, { text: "" });
			await settle();
			expect(cards()).toHaveLength(0);

			act(() => requestSessionSearchReveal(orchestrator.id, { messageId: "goal-message", text: "" }));

			await waitFor(() => expect(goalRow().querySelector("[data-chat-message-body]")).toHaveClass("chat-annotation-target"));
			await rowSays("Waiting for workers");
			expect(goalRow()).not.toHaveTextContent("Requested workers");
		});

		it("draws a goal sent from this chat as a swarm before the record is read, and once only", async () => {
			const { user, show } = renderChat(orchestrator);
			await startedSwarm(user, orchestrator);
			const id = useSwarmStore.getState().sent[`local:proj-1:${orchestrator.id}`]![0]!.clientMessageId;
			expect(cards()).toHaveLength(1);

			h.snapshot = chat(goal({ clientMessageId: id, text: GOAL }));
			show(orchestrator);

			expect(goalRow()).toHaveTextContent("Swarm");
			expect(cards()).toHaveLength(0);
		});

		it("reads the record again when a goal arrives in the open chat", async () => {
			const { show } = opened(undefined);
			await settle();

			h.daemon.swarms = [record()];
			h.snapshot = chat(goal());
			show(orchestrator);

			await rowSays("Waiting for workers");
		});

		it.each([
			["a swarm no person started", () => opened(record({ startedInSessionId: undefined }), goal())],
			["a service without the record", () => {
				h.daemon.recordRoute = "gone";
				return opened(record(), goal());
			}],
		])("leaves the message as it was for %s", async (_case, open) => {
			open();
			await settle();

			expect(goalRow()).toHaveTextContent("Requested workers");
			expect(goalRow()).not.toHaveTextContent("Swarm");
			expect(screen.queryByRole("button", { name: "View swarm" })).not.toBeInTheDocument();
		});
	});
});

describe("Plan mode and Swarm in the message box", () => {
	const planRow = () => screen.getByRole("menuitem", { name: /^Plan mode/ });

	it.each([
		["the chat's own Plan setting", "chat"],
		["a provider's Plan option", "provider"],
	] as const)("switches %s off when Swarm is chosen", async (_name, kind) => {
		h.plan = kind;
		const { user } = renderChat();
		await openMenu(user);
		expect(planRow()).toHaveTextContent("Turn plan mode off");

		await user.click(await swarmRow());

		await waitFor(() => expect(marker()).toBeInTheDocument());
		expect(h.planOn).toBe(false);
		await openMenu(user);
		expect(planRow()).toHaveTextContent("Turn plan mode on");
		expect(await swarmRow()).toHaveTextContent("Turn swarm mode off");
	});

	it.each([
		["the chat's own Plan setting", "chat"],
		["a provider's Plan option", "provider"],
	] as const)("leaves %s alone while a queued message is edited", async (_name, kind) => {
		h.plan = kind;
		h.snapshot = { turns: [turn("running", "running"), turn("queued", "queued")], items: [userMessage("queued", PAST_MESSAGE)] };
		const { user } = renderChat();
		await turnOn(user);
		// The agent's own doing, which leaves Swarm on.
		await act(async () => h.enterPlan());

		await press(user, "Edit queued message");
		await settle();

		expect(h.planOn).toBe(true);
		await press(user, "Cancel edit");
		await waitFor(() => expect(marker()).toBeInTheDocument());
		expect(h.planOn).toBe(true);
	});
});
