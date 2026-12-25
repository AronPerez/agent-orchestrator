import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState, type ReactNode } from "react";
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
import { useSwarmStore } from "./swarm-request";

const h = vi.hoisted(() => ({
	daemon: {} as SwarmDaemon,
	navigate: vi.fn(),
	workspaces: [] as WorkspaceSummary[],
	listeners: new Set<() => void>(),
	/** How often the screen holding the chat has been drawn. */
	screenRenders: 0,
	config: {} as { sessionInterface?: "chat" | "tui" },
	composer: { current: null } as { current: ChatComposerHandle | null },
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
	useProjectSettingsQuery: () => ({ query: { data: { config: h.config } }, hostConnected: true }),
}));
vi.mock("../../hooks/useDecisionInbox", () => ({ useDecisionInbox: () => ({ entries: [] }) }));
vi.mock("../../hooks/useAgentReadinessQuery", () => ({ useAgentReadinessQuery: () => ({ data: undefined }) }));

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

function Chat({ of, unavailable = false }: { of: WorkspaceSession; unavailable?: boolean }) {
	const composerRef = useRef<ChatComposerHandle | null>(null);
	h.composer = composerRef;
	h.screenRenders++;
	const [swarmRow, setSwarmRow] = useState<ReactNode>();
	return (
		<>
			<ChatWorkspace
				snapshot={{ ...chatFixtureEmpty, sessionId: of.id, ...h.snapshot }}
				session={of}
				composerRef={composerRef}
				draftMenuItems={swarmRow}
				onSend={h.send}
				onStageAttachments={h.stage}
				onSteer={h.steer}
				onEditQueuedTurn={vi.fn()}
				filePaths={["README.md"]}
			/>
			<ChatSwarm session={of} unavailable={unavailable} composerRef={composerRef} onMenuItem={setSwarmRow} />
		</>
	);
}

function renderChat(of: WorkspaceSession = worker, { text = GOAL, unavailable = false } = {}) {
	writeChatComposerText(scope(of), text);
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = (shown: WorkspaceSession) => (
		<QueryClientProvider client={client}>
			<TooltipProvider><Chat key={shown.id} of={shown} unavailable={unavailable} /></TooltipProvider>
		</QueryClientProvider>
	);
	const { rerender } = render(view(of));
	return { user: userEvent.setup(), show: (next: WorkspaceSession) => rerender(view(next)) };
}

type User = ReturnType<typeof userEvent.setup>;
const addButton = () => screen.getByRole("button", { name: "Add" });
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const press = (user: User, name: string | RegExp) => user.click(screen.getByRole("button", { name }));
const swarmRow = (name: "Start" | "View") => screen.findByRole("menuitem", { name: new RegExp(`^${name} swarm`) });
const anySwarmRow = () => screen.queryByRole("menuitem", { name: /swarm/i });
/** The box, which an open dialog hides from the accessibility tree. */
const messageBox = () => screen.getByRole("combobox", { name: "Message the agent", hidden: true });
const PAST_MESSAGE = "Add page numbers.";
const withPastMessage = { turns: [turn("done", "completed")], items: [userMessage("done", PAST_MESSAGE)] };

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

async function openReview(user: User) {
	await openMenu(user);
	await user.click(await swarmRow("Start"));
	return screen.findByRole("dialog", { name: "Plan swarm" });
}

async function startSwarm(user: User, dialog = "Swarm in progress") {
	await openReview(user);
	await press(user, "Start swarm");
	await screen.findByRole("dialog", { name: dialog });
}

/** Opens the running swarm from the menu. */
async function viewSwarm(user: User) {
	await openMenu(user);
	await user.click(await swarmRow("View"));
	return screen.findByRole("dialog");
}

/** The + menu offers a new swarm again. */
async function expectStartAgain(user: User) {
	await openMenu(user);
	expect(await swarmRow("Start")).toBeInTheDocument();
}

beforeEach(() => {
	window.localStorage.clear();
	// The box keeps its files in memory too, past the storage.
	for (const id of ["worker-1", "worker-2", "orch-1"]) purgeFileAttachments(chatDraftScopeKey(scope(session(id))));
	useSwarmStore.setState({ requests: {}, sending: {}, plans: {} });
	resetSwarmDaemon(h.daemon);
	h.navigate.mockReset();
	h.send.mockClear();
	h.steer.mockClear();
	h.snapshot = {};
	h.workspaces = project([orchestrator, worker, session("worker-2")]);
	h.config = {};
});

describe("Start swarm in a chat's + menu", () => {
	it.each([["a worker's chat", worker], ["the orchestrator's own chat", orchestrator]])("is in %s, after Mention", async (_name, of) => {
		const { user } = renderChat(of);

		await openMenu(user);

		const row = await swarmRow("Start");
		expect(row).toHaveTextContent("Review a goal and workers");
		const rows = screen.getAllByRole("menuitem").map((item) => item.textContent);
		expect(rows.findIndex((text) => text?.startsWith("Start swarm"))).toBe(rows.findIndex((text) => text?.startsWith("Mention")) + 1);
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
		expect(await swarmRow("Start")).toBeInTheDocument();
		await user.keyboard("{Escape}");

		await press(user, "Edit queued message");
		await openMenu(user);

		expect(screen.getByRole("menuitem", { name: /^Files/ })).toBeInTheDocument();
		expect(anySwarmRow()).not.toBeInTheDocument();
	});

	it("is not offered while the box shows a recalled message", async () => {
		h.snapshot = { turns: [turn("done", "completed")], items: [userMessage("done", "Add page numbers.")] };
		const { user } = renderChat(worker, { text: "" });
		const field = screen.getByRole("combobox", { name: "Message the agent" });
		await typeInLexicalEditor(field, "");
		fireEvent.keyDown(field, { key: "ArrowUp" });
		await waitFor(() => expect(field).toHaveTextContent("Add page numbers."));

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

	it("is not offered while the chat takes no new work", async () => {
		const { user } = renderChat(worker, { unavailable: true });

		await openMenu(user);

		expect(anySwarmRow()).not.toBeInTheDocument();
	});
});

describe("starting from a chat", () => {
	it("reviews the box's text and sends it to the orchestrator, not to this chat's agent", async () => {
		const { user } = renderChat();
		const dialog = await openReview(user);
		expect(dialog).toHaveTextContent(GOAL);
		expect(dialog).toHaveAccessibleDescription("Reading list · Project orchestrator");

		await press(user, "Start swarm");

		await screen.findByRole("dialog", { name: "Swarm in progress" });
		expect(swarmSends(h.daemon).map((call) => call.sessionId)).toEqual(["orch-1"]);
		expect(swarmSends(h.daemon)[0].body!.text).toBe(GOAL);
		expect(h.send).not.toHaveBeenCalled();
		await waitFor(() => expect(boxText()).toBe(""));
		// The chat stays as it was: no card stands in for the box.
		expect(screen.queryByRole("heading", { name: "Swarm request" })).not.toBeInTheDocument();
	});

	it("opens with the focus on the dialog itself, so no button looks pressed", async () => {
		const { user } = renderChat();

		expect(await openReview(user)).toHaveFocus();
		await press(user, "Start swarm");
		await screen.findByRole("dialog", { name: "Swarm in progress" });
		await user.keyboard("{Escape}");

		expect(await viewSwarm(user)).toHaveFocus();
	});

	it("sends the orchestrator's own chat its goal once", async () => {
		const { user } = renderChat(orchestrator);

		await startSwarm(user);

		expect(swarmSends(h.daemon).map((call) => call.sessionId)).toEqual(["orch-1"]);
		await waitFor(() => expect(boxText(orchestrator)).toBe(""));
	});

	it.each(["running", "queued"] as const)("sends nothing to this chat's agent while a turn of it is %s", async (state) => {
		h.snapshot = { turns: [turn("own", state)], items: [userMessage("own", "Check the print layout.")] };
		const { user } = renderChat();

		await startSwarm(user);

		expect(swarmSends(h.daemon).map((call) => call.sessionId)).toEqual(["orch-1"]);
		expect(h.send).not.toHaveBeenCalled();
		expect(h.steer).not.toHaveBeenCalled();
		await waitFor(() => expect(boxText()).toBe(""));
	});

	it("leaves a quote in the box and out of the goal", async () => {
		writeChatExcerptReferences(scope(worker), [{ id: "quote", conversationId: chatFixtureEmpty.conversationId, messageId: "source", revision: 1, role: "assistant", text: "The titles wrap twice." }]);
		const { user } = renderChat();

		await startSwarm(user);

		expect(swarmSends(h.daemon)[0].body!.text).toBe(GOAL);
		await waitFor(() => expect(boxText()).toBe(""));
		expect(readChatSessionDraft(scope(worker)).composer.excerpts).toHaveLength(1);
	});

	it("asks for the goal first when the box is empty", async () => {
		const { user } = renderChat(worker, { text: "" });
		await openReview(user);

		const goal = screen.getByRole("textbox", { name: "Goal" });
		expect(goal).toHaveFocus();
		await user.type(goal, "Add page numbers.");
		await press(user, "Save");
		await press(user, "Start swarm");

		await waitFor(() => expect(swarmSends(h.daemon)[0]?.body?.text).toBe("Add page numbers."));
	});

	it.each([
		["Back", (user: User) => press(user, "Back")],
		["Escape", (user: User) => user.keyboard("{Escape}")],
	])("returns to the + button after %s, keeping the text", async (_name, leave) => {
		const { user } = renderChat();
		await openReview(user);

		await leave(user);

		await waitFor(() => expect(addButton()).toHaveFocus());
		expect(boxText()).toBe(GOAL);
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it("keeps the text until a lost reply is confirmed", async () => {
		h.daemon.send = "lose-reply";
		const { user } = renderChat();
		await startSwarm(user, "Did the swarm start?");
		expect(boxText()).toBe(GOAL);

		await press(user, "Check status");

		await waitFor(() => expect(boxText()).toBe(""));
	});

	it("keeps text rewritten while the send was out", async () => {
		h.daemon.send = "hold";
		const { user } = renderChat();
		await startSwarm(user, "Sending request...");
		act(() => h.composer.current!.setDraft("Something else."));

		await act(async () => h.daemon.answer!());

		await screen.findByRole("dialog", { name: "Swarm in progress" });
		expect(boxText()).toBe("Something else.");
	});
});

describe("a box holding something else when the send is confirmed", () => {
	it("loses the sent text once the recalled message is put away", async () => {
		h.snapshot = withPastMessage;
		h.daemon.send = "hold";
		const { user } = renderChat();
		await startSwarm(user, "Sending request...");
		await user.keyboard("{Escape}");
		await recallMessage();

		await act(async () => h.daemon.answer!());
		await settle();
		expect(messageBox()).toHaveTextContent(PAST_MESSAGE);
		fireEvent.keyDown(messageBox(), { key: "ArrowDown" });

		await waitFor(() => expect(boxText()).toBe(""));
		expect(messageBox()).not.toHaveTextContent(GOAL);
	});

	it("keeps a finished swarm until the sent text has left", async () => {
		h.snapshot = withPastMessage;
		h.daemon.send = "hold";
		h.daemon.task = { status: "done", reason: "", sessionIds: ["orch-1"] };
		const { user } = renderChat();
		await startSwarm(user, "Sending request...");
		await recallMessage();
		await act(async () => h.daemon.answer!());
		await screen.findByRole("dialog", { name: "Project orchestrator answered" });
		await settle();

		await user.keyboard("{Escape}");
		fireEvent.keyDown(messageBox(), { key: "ArrowDown" });

		await waitFor(() => expect(boxText()).toBe(""));
		await viewSwarm(user);
		await settle();
		await press(user, "Close");
		await expectStartAgain(user);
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

		await startSwarm(user);

		expect(h.daemon.calls.find((call) => call.path.endsWith("/attachments"))).toMatchObject({ sessionId: "orch-1" });
		expect(vi.mocked(fetch).mock.calls[0][0]).toContain("/sessions/worker-1/");
		await waitFor(() => expect(boxFiles()).toEqual([]));
	});

	it("stay in the box when added after Start swarm", async () => {
		h.daemon.send = "lose-reply";
		writeChatAttachments(scope(worker), [file("notes")]);
		const { user, show } = renderChat();
		await startSwarm(user, "Did the swarm start?");
		await press(user, "Close");
		// Added later, as the box would hold it after a restart.
		show(session("worker-2"));
		writeChatAttachments(scope(worker), [file("notes"), file("later")]);
		show(worker);

		await viewSwarm(user);
		await press(user, "Check status");

		await waitFor(() => expect(boxFiles()).toEqual(["later.txt"]));
	});
});

describe("a swarm already asked from a chat", () => {
	it("reads View swarm and opens what became of it", async () => {
		const { user } = renderChat();
		await startSwarm(user);
		await press(user, "Close");
		await waitFor(() => expect(addButton()).toHaveFocus());

		await openMenu(user);
		const row = await swarmRow("View");

		expect(row).toHaveTextContent("See worker activity");
		expect(screen.queryByRole("menuitem", { name: /^Start swarm/ })).not.toBeInTheDocument();
		await user.click(row);
		expect(await screen.findByRole("dialog", { name: "Swarm in progress" })).toBeInTheDocument();
	});

	it("leaves another chat of the project free to start its own", async () => {
		const { user, show } = renderChat();
		await startSwarm(user);
		await press(user, "Close");
		writeChatComposerText(scope(session("worker-2")), "Add page numbers.");
		show(session("worker-2"));

		await startSwarm(user);

		expect(swarmSends(h.daemon)).toHaveLength(2);
		expect(Object.keys(useSwarmStore.getState().requests).sort()).toEqual(["local:proj-1:worker-1", "local:proj-1:worker-2"]);
	});

	it("is still there when the app is reopened", async () => {
		useSwarmStore.setState({
			requests: { "local:proj-1:worker-1": { projectId: "proj-1", sessionId: "worker-1", orchestratorId: "orch-1", clientMessageId: "ao-task-1", text: GOAL, goal: GOAL, draftText: GOAL, workers: [], paths: [], createdAt: new Date().toISOString() } },
		});
		const { user } = renderChat();

		const dialog = await viewSwarm(user);

		expect(dialog).toHaveAccessibleName("Did the swarm start?");
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it.each([
		["it has been seen to end", () => { h.daemon.task = { status: "done", reason: "", sessionIds: ["orch-1"] }; }, "Project orchestrator answered"],
		["its queued message was removed", () => { h.daemon.task = { status: "failed", reason: "the task was cancelled before the agent started it", sessionIds: ["orch-1"] }; }, "The orchestrator’s turn failed"],
		["its orchestrator is gone", () => { h.daemon.taskRefusal = { status: 404, code: "SESSION_NOT_FOUND" }; }, "Swarm in progress"],
	])("gives Start swarm back once %s", async (_name, arrange, title) => {
		const { user } = renderChat();
		await startSwarm(user);
		await press(user, "Close");
		arrange();

		await viewSwarm(user);
		await screen.findByRole("dialog", { name: title });
		await settle();
		await press(user, "Close");

		await expectStartAgain(user);
	});

	it("gives Start swarm back for a goal sent with Send now, which cannot be followed", async () => {
		const { user } = renderChat(orchestrator);
		await startSwarm(user);
		await press(user, "Close");
		const [{ body }] = swarmSends(h.daemon);
		h.daemon.chats["orch-1"] = [];
		h.daemon.activities["orch-1"] = [{ turnId: "turn-running", activityKind: "system", detail: { event: "steer", clientMessageId: body!.clientMessageId } }];
		h.daemon.task = { status: "failed", reason: "turn turn-1 is not in session orch-1's history", sessionIds: ["orch-1"] };

		await viewSwarm(user);

		// Not reported as a failure: the goal was delivered into the running turn.
		expect(await screen.findByRole("dialog", { name: "Swarm in progress" })).toBeInTheDocument();
		expect(screen.queryByText(/not in session/)).not.toBeInTheDocument();
		await press(user, "Close");
		await expectStartAgain(user);
	});

	it("keeps View swarm while workers are still at work", async () => {
		const { user } = renderChat();
		await startSwarm(user);
		await press(user, "Close");

		await viewSwarm(user);
		await settle();
		await press(user, "Close");

		await openMenu(user);
		expect(await swarmRow("View")).toBeInTheDocument();
	});
});
