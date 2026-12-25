import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useMemo, useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setApiBaseUrl } from "../../lib/api-client";
import { chatFixtureEmpty } from "../../lib/chat-fixture";
import { purgeFileAttachments } from "../../hooks/useFileAttachments";
import { chatDraftScopeKey, readChatSessionDraft, writeChatAttachments, writeChatComposerText, writeChatExcerptReferences } from "../../lib/chat-drafts";
import { placeLexicalCaret, typeInLexicalEditor } from "../../test/lexical";
import { resetSwarmDaemon, swarmSends, type SwarmDaemon } from "../../test/swarm-daemon";
import type { ConversationSnapshot } from "../../types/conversation";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import { STANDALONE_WORKSPACE_ID } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { ChatWorkspace } from "../chat/ChatWorkspace";
import { TooltipProvider } from "../ui/tooltip";
import { ChatSwarm } from "./ChatSwarm";
import { SwarmBoxContext, type SwarmBox } from "./SwarmBoxContext";
import { setSwarmOn, useSwarmStore } from "./swarm-request";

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
	send: vi.fn(async () => undefined),
	stage: vi.fn(async () => [] as string[]),
	steer: vi.fn(async () => undefined),
	/** What the chat on screen holds besides its session. */
	snapshot: {} as Partial<ConversationSnapshot>,
}));

vi.mock("../../lib/host-clients", async (original) => {
	const { swarmClient } = await import("../../test/swarm-daemon");
	return { ...await original<typeof import("../../lib/host-clients")>(), clientForSessionHost: () => swarmClient(h.daemon) };
});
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
		useWorkspaceQuery: () => ({ data: useSyncExternalStore(subscribe, () => h.workspaces) }),
		useRemoteWorkspaces: () => ({ data: [] }),
	};
});
vi.mock("../../hooks/useProjectSettingsQuery", () => ({
	useProjectSettingsQuery: () => ({ query: { data: h.config && { config: h.config }, isError: h.settingsFailed, refetch: h.readSettings }, hostConnected: true }),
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

function Chat({ of, unavailable = false, swarmOf = of }: { of: WorkspaceSession; unavailable?: boolean; swarmOf?: WorkspaceSession }) {
	const composerRef = useRef<ChatComposerHandle | null>(null);
	h.composer = composerRef;
	h.screenRenders++;
	const [swarmBox, setSwarmBox] = useState<SwarmBox>();
	const swarmRef = useMemo(() => ({
		get current() {
			const box = composerRef.current;
			return box && h.boxHeld ? { ...box, clearSent: () => false } : box;
		},
	}), []);
	return (
		<>
			<SwarmBoxContext.Provider value={swarmBox}>
				<ChatWorkspace
					snapshot={{ ...chatFixtureEmpty, sessionId: of.id, ...h.snapshot }}
					session={of}
					composerRef={composerRef}
					onSend={h.send}
					sendBlockedReason={h.blockedReason}
					offlineReason={h.offlineReason}
					onStageAttachments={h.stage}
					onSteer={h.steer}
					onCompact={h.compact}
					onEditQueuedTurn={h.editQueued}
					filePaths={["README.md"]}
				/>
			</SwarmBoxContext.Provider>
			<ChatSwarm session={swarmOf} unavailable={unavailable} composerRef={swarmRef} onBox={setSwarmBox} />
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
	return { user: userEvent.setup(), show: (next: WorkspaceSession) => rerender(view(next)) };
}

type User = ReturnType<typeof userEvent.setup>;
const addButton = () => screen.getByRole("button", { name: "Add" });
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const press = (user: User, name: string | RegExp) => user.click(screen.getByRole("button", { name }));
const swarmRow = () => screen.findByRole("menuitem", { name: /^Start swarm/ });
const anySwarmRow = () => screen.queryByRole("menuitem", { name: /swarm/i });
const marker = () => screen.queryByRole("button", { name: "Swarm mode is on. Turn it off" });
const sendButton = () => screen.getByRole("button", { name: "Send message" });
/** The box, which an open dialog hides from the accessibility tree. */
const messageBox = () => screen.getByRole("combobox", { name: "Message the agent", hidden: true });
const pressEnter = (with_: { metaKey?: boolean; ctrlKey?: boolean } = {}) => fireEvent.keyDown(messageBox(), { key: "Enter", ...with_ });
const PAST_MESSAGE = "Add page numbers.";
const withPastMessage = { turns: [turn("done", "completed")], items: [userMessage("done", PAST_MESSAGE)] };
const NO_REPLY = "No reply yet. Check before starting another swarm.";
const NOT_RECEIVED = "The orchestrator did not get this request.";
const CANNOT_TELL = "Could not tell whether it arrived. Look in the orchestrator’s chat.";
const IN_TERMINAL = "This project’s orchestrator runs in a terminal, so it can’t start a swarm. Turn Swarm off to send normally.";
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

/** A started swarm that the orchestrator has. */
async function startedSwarm(user: User, of: WorkspaceSession = worker) {
	await startSwarm(user);
	await waitFor(() => expect(boxText(of)).toBe(""));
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
	useSwarmStore.setState({ requests: {}, sending: {}, plans: {}, on: {} });
	resetSwarmDaemon(h.daemon);
	h.navigate.mockReset();
	h.send.mockClear();
	h.steer.mockClear();
	h.compact.mockClear();
	h.editQueued.mockClear();
	h.snapshot = {};
	h.boxHeld = false;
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
		["a project with a terminal orchestrator", worker, () => { h.workspaces = project([session("orch-1", { kind: "orchestrator", mode: "tui" }), worker]); }],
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

	it("keeps the unanswered request's notice when the orchestrator turns out to run in a terminal", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderChat();
		await startSwarm(user);
		expect(await screen.findByText(NO_REPLY)).toBeInTheDocument();

		act(() => {
			h.workspaces = project([worker, session("orch-1", { kind: "orchestrator", mode: "tui" })]);
			h.listeners.forEach((listener) => listener());
		});

		expect(screen.getByRole("button", { name: "Check status" })).toBeEnabled();
		expect(screen.queryByText(IN_TERMINAL)).not.toBeInTheDocument();
	});

	it.each([
		["it is running", () => { h.workspaces = project([worker, session("orch-1", { kind: "orchestrator", mode: "tui" })]); }],
		["none runs yet", () => { h.workspaces = project([worker]); h.config = { sessionInterface: "tui" }; }],
	])("says why Send is off when the orchestrator runs in a terminal and %s", async (_name, arrange) => {
		useSwarmStore.setState({ on: { [worker.id]: true } });
		arrange();
		const { user } = renderChat();
		await settle();

		expect(screen.getByText(IN_TERMINAL)).toBeInTheDocument();
		expect(sendButton()).toBeDisabled();
		pressEnter();
		await settle();
		expect(posts()).toEqual([]);
		expect(h.send).not.toHaveBeenCalled();
		await openMenu(user);
		expect(await swarmRow()).not.toHaveAttribute("aria-disabled");
		await user.keyboard("{Escape}");

		await press(user, "Swarm mode is on. Turn it off");

		expect(screen.queryByText(IN_TERMINAL)).not.toBeInTheDocument();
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
		expect(screen.queryByText(IN_TERMINAL)).not.toBeInTheDocument();
		await press(user, "Swarm mode is on. Turn it off");
		expect(marker()).not.toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
	});

	it("is disabled while a request is unconfirmed, and again usable once known not to have arrived", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderChat();
		await startSwarm(user);
		expect(await screen.findByText(NO_REPLY)).toBeInTheDocument();

		await openMenu(user);
		expect(await swarmRow()).toHaveAttribute("aria-disabled", "true");
		await user.keyboard("{Escape}");

		await press(user, "Check status");
		expect(await screen.findByText(NOT_RECEIVED)).toBeInTheDocument();
		await openMenu(user);
		expect(await swarmRow()).not.toHaveAttribute("aria-disabled");
	});
});

describe("an ended chat with a saved Swarm mode", () => {
	const ended = session("worker-1", { status: "terminated", isTerminated: true });
	const key = "local:proj-1:worker-1";
	const WORKERS = [{ agent: "codex", task: "Shorten the titles." }];
	const savedOn = () => Boolean(useSwarmStore.getState().on[worker.id]);
	beforeEach(() => {
		useSwarmStore.setState({ on: { [worker.id]: true }, plans: { [key]: { workers: WORKERS } } });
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
		expect(useSwarmStore.getState().plans[key]?.workers).toEqual(WORKERS);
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
		expect(useSwarmStore.getState().plans[key]?.workers).toEqual(WORKERS);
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

	it("says it is sending from the press on, and takes no second press while the settings are read", async () => {
		h.workspaces = project([worker]);
		let answer = () => {};
		h.readSettings.mockImplementationOnce(() => new Promise((resolve) => { answer = () => resolve({ data: { config: {} } }); }));
		const { user } = renderChat();

		await startSwarm(user);

		expect(screen.getByText("Sending request...")).toBeInTheDocument();
		expect(sendButton()).toBeDisabled();
		pressEnter();
		pressEnter({ metaKey: true, ctrlKey: true });
		await settle();
		expect(h.readSettings).toHaveBeenCalledTimes(1);
		expect(posts()).toEqual([]);

		await act(async () => answer());

		await waitFor(() => expect(boxText()).toBe(""));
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

		await waitFor(() => expect(boxText()).toBe(""));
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

		await waitFor(() => expect(boxText(orchestrator)).toBe(""));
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

		await waitFor(() => expect(boxText()).toBe(""));
		expect(swarmSends(h.daemon).map((call) => call.sessionId)).toEqual(["orch-1"]);
		expect(h.send).not.toHaveBeenCalled();
		expect(h.steer).not.toHaveBeenCalled();
	});

	it("says it is sending, holds the text and takes no second press", async () => {
		h.daemon.send = "hold";
		const { user } = renderChat();
		await startSwarm(user);

		expect(await screen.findByText("Sending request...")).toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
		expect(sendButton()).toBeDisabled();
		pressEnter();
		await act(async () => h.daemon.answer!());

		await waitFor(() => expect(boxText()).toBe(""));
		expect(swarmSends(h.daemon)).toHaveLength(1);
		expect(h.send).not.toHaveBeenCalled();
		expect(screen.queryByText("Sending request...")).not.toBeInTheDocument();
	});

	it("keeps text rewritten while the send was out", async () => {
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

	it("says why a start failed and keeps everything", async () => {
		h.daemon.spawnFails = true;
		const { user } = renderChat();

		await startSwarm(user);

		expect(await screen.findByRole("alert")).toHaveTextContent("Sign in to the agent first");
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		h.daemon.spawnFails = false;
		await user.click(sendButton());
		await waitFor(() => expect(boxText()).toBe(""));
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
});

describe("a send that was not confirmed", () => {
	it("is checked from the box, which then clears, sending nothing more", async () => {
		h.daemon.send = "lose-reply";
		const { user } = renderChat();
		await startSwarm(user);

		expect(await screen.findByText(NO_REPLY)).toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		expect(sendButton()).toBeDisabled();
		pressEnter();
		expect(screen.queryByRole("button", { name: "Discard request" })).not.toBeInTheDocument();

		await press(user, "Check status");

		await waitFor(() => expect(boxText()).toBe(""));
		expect(marker()).not.toBeInTheDocument();
		expect(screen.queryByText(NO_REPLY)).not.toBeInTheDocument();
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		expect(swarmSends(h.daemon)).toHaveLength(1);
		expect(h.send).not.toHaveBeenCalled();
	});

	it("can be sent again once the orchestrator is known not to have it", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderChat();
		await startSwarm(user);
		await screen.findByText(NO_REPLY);

		await press(user, "Check status");

		expect(await screen.findByText(NOT_RECEIVED)).toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
		h.daemon.send = "accept";
		await user.click(sendButton());
		await waitFor(() => expect(boxText()).toBe(""));
		expect(swarmSends(h.daemon)).toHaveLength(2);
		expect(screen.queryByText(NOT_RECEIVED)).not.toBeInTheDocument();
	});

	const ended = () => session("orch-1", { kind: "orchestrator", isTerminated: true, status: "terminated" });

	/** A send that never arrives, then a Check status after `arrange`. */
	async function checkALostRequest(arrange: () => void) {
		h.daemon.send = "lose-request";
		const { user } = renderChat();
		await startSwarm(user);
		await screen.findByText(NO_REPLY);
		arrange();
		await press(user, "Check status");
		return user;
	}

	it.each([
		["its orchestrator ended and none runs", () => {
			h.daemon.terminated = ["orch-1"];
			h.workspaces = project([ended(), worker]);
		}],
		["the chat is too busy to read back to the press", () => {
			h.daemon.endless = true;
			h.daemon.chats["orch-1"] = [{ clientMessageId: "other", createdAt: new Date().toISOString() }];
		}],
	])("says it cannot tell when %s, and Discard request keeps the text and Swarm", async (_name, arrange) => {
		const user = await checkALostRequest(arrange);
		expect(await screen.findByText(CANNOT_TELL)).toBeInTheDocument();

		await press(user, "Discard request");

		expect(screen.queryByText(CANNOT_TELL)).not.toBeInTheDocument();
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it.each([
		["the one it was sent to, though ended", () => [ended()], "orch-1"],
		["the current one when that one is gone", () => [session("orch-2", { kind: "orchestrator", status: "idle" })], "orch-2"],
	])("offers to open %s after a check that cannot tell", async (_name, sessions, opened) => {
		const user = await checkALostRequest(() => {
			h.daemon.unreadable = ["chat:orch-1"];
			h.workspaces = project([...sessions(), worker]);
		});
		await screen.findByText(CANNOT_TELL);

		await press(user, "Open orchestrator");

		expect(h.navigate).toHaveBeenLastCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: opened }) }));
	});

	it("offers no orchestrator to open when there is none", async () => {
		await checkALostRequest(() => {
			h.daemon.unreadable = ["chat:orch-1"];
			h.workspaces = project([worker]);
		});

		await screen.findByText(CANNOT_TELL);

		expect(screen.queryByRole("button", { name: "Open orchestrator" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Discard request" })).toBeInTheDocument();
	});

	it("can still be checked with Swarm off", async () => {
		h.daemon.send = "lose-reply";
		const { user } = renderChat();
		await startSwarm(user);
		await screen.findByText(NO_REPLY);

		await user.click(marker()!);

		await press(user, "Check status");
		await waitFor(() => expect(boxText()).toBe(""));
	});

	it("is still there when the app is reopened", async () => {
		useSwarmStore.setState({
			requests: { "local:proj-1:worker-1": { projectId: "proj-1", sessionId: "worker-1", orchestratorId: "orch-1", clientMessageId: "ao-task-1", text: GOAL, draftText: GOAL, workers: [], paths: [], createdAt: new Date().toISOString() } },
			on: { "worker-1": true },
		});
		renderChat();

		expect(await screen.findByText(NO_REPLY)).toBeInTheDocument();
		expect(marker()).toBeInTheDocument();
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});
});

describe("a box holding something else when the send is confirmed", () => {
	it("loses the sent text once the recalled message is put away", async () => {
		h.snapshot = withPastMessage;
		h.daemon.send = "hold";
		const { user } = renderChat();
		await startSwarm(user);
		await waitFor(() => expect(h.daemon.answer).toBeDefined());
		await recallMessage();

		await act(async () => h.daemon.answer!());
		await settle();
		expect(messageBox()).toHaveTextContent(PAST_MESSAGE);
		fireEvent.keyDown(messageBox(), { key: "ArrowDown" });

		await waitFor(() => expect(boxText()).toBe(""));
		expect(messageBox()).not.toHaveTextContent(GOAL);
	});

	it("keeps the request until the sent text has left, taking no second send meanwhile", async () => {
		h.boxHeld = true;
		const { user } = renderChat();
		await startSwarm(user);
		await waitFor(() => expect(marker()).not.toBeInTheDocument());
		expect(boxText()).toBe(GOAL);
		expect(Object.keys(useSwarmStore.getState().requests)).toEqual(["local:proj-1:worker-1"]);
		await openMenu(user);
		expect(await swarmRow()).toHaveAttribute("aria-disabled", "true");
		await user.keyboard("{Escape}");
		act(() => setSwarmOn(worker.id, true));
		expect(sendButton()).toBeDisabled();
		h.boxHeld = false;

		await waitFor(() => expect(boxText()).toBe(""));
		expect(useSwarmStore.getState().requests).toEqual({});
		expect(swarmSends(h.daemon)).toHaveLength(1);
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

	it("go with the goal and leave the box once confirmed", async () => {
		writeChatAttachments(scope(worker), [file("notes")]);
		const { user } = renderChat();

		await startedSwarm(user);

		expect(h.daemon.calls.find((call) => call.path.endsWith("/attachments"))).toMatchObject({ sessionId: "orch-1" });
		expect(vi.mocked(fetch).mock.calls[0][0]).toContain("/sessions/worker-1/");
		await waitFor(() => expect(boxFiles()).toEqual([]));
	});

	it("stay in the box when added after Send", async () => {
		h.daemon.send = "lose-reply";
		writeChatAttachments(scope(worker), [file("notes")]);
		const { user, show } = renderChat();
		await startSwarm(user);
		await screen.findByText(NO_REPLY);
		// Added later, as the box would hold it after a restart.
		show(session("worker-2"));
		writeChatAttachments(scope(worker), [file("notes"), file("later")]);
		show(worker);

		await press(user, "Check status");

		await waitFor(() => expect(boxFiles()).toEqual(["later.txt"]));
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
	});

	it("opens nothing, and nothing is read about its progress", async () => {
		const { user } = renderChat();

		await startedSwarm(user);
		await settle();

		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		expect(h.daemon.calls.filter((call) => call.path.endsWith("/task") && call.sessionId === "orch-1")).toEqual([]);
	});
});
