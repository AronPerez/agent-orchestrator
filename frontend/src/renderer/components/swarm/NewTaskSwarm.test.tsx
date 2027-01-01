import { sessionNavigateTarget } from "../../lib/navigate-to-session";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, useRef, useState, type ComponentProps } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setApiBaseUrl } from "../../lib/api-client";
import { chatDraftScopeKey, newChatDraftScope, readChatSessionDraft, writeChatAttachments, writeChatComposerText } from "../../lib/chat-drafts";
import * as heldFiles from "../../lib/held-files";
import { resetSwarmDaemon, swarmSends, type SwarmDaemon } from "../../test/swarm-daemon";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import { ChatComposer, type ChatComposerHandle } from "../chat/ChatComposer";
import { TooltipProvider } from "../ui/tooltip";
import { purgeFileAttachments, type FileAttachmentPayload } from "../../hooks/useFileAttachments";
import { SwarmBoxContext } from "./SwarmBoxContext";
import { OptionMenu, OptionMenuContent, OptionMenuTrigger } from "../ui/option-menu";
import { useSwarmStore, type SwarmRequest } from "./swarm-request";
import { useNewTaskSwarm } from "./NewTaskSwarm";
import { useUiStore } from "../../stores/ui-store";
import { withAttachmentReferences } from "../chat/messageAttachments";
import { askGoalAgain, useGoalAgain, useGoalAgainStore } from "../swarms/useGoalAgain";
import { REQUESTED_WORKERS_HEADING } from "./swarm-request";
import type { Swarm } from "./swarm-record";
import { useSuggestionStore } from "./worker-suggestions";

const h = vi.hoisted(() => ({
	daemon: {} as SwarmDaemon,
	navigate: vi.fn(),
	workspaces: [] as WorkspaceSummary[],
	config: {} as { sessionInterface?: "chat" | "tui" },
	/** What reading the settings again, at Send, finds; `config` when unset. */
	reread: undefined as { sessionInterface?: "chat" | "tui" } | undefined,
	stagedFrom: {} as { origin?: string; sessionId?: string },
	filesPending: false,
	unsaved: false,
	preparing: false,
	enabled: true,
	/** A start of the page's own is on its way. */
	paused: false,
	held: [] as Array<{ mimeType: string; data: string; name?: string }>,
	/** The box cannot give its text up just now. */
	boxHeld: false,
	/** The box stages a file as soon as it is attached. */
	staging: true,
	attached: [] as File[],
}));

vi.mock("../../lib/host-clients", async (original) => {
	const { swarmClient } = await import("../../test/swarm-daemon");
	return { ...await original<typeof import("../../lib/host-clients")>(), clientForSessionHost: () => swarmClient(h.daemon) };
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
		query: { data: { config: h.config }, refetch: async () => ({ data: { config: h.reread ?? h.config } }) },
		hostConnected: true,
	}),
}));
vi.mock("../../hooks/useDecisionInbox", () => ({ useDecisionInbox: () => ({ entries: [] }) }));
vi.mock("../../hooks/useAgentReadinessQuery", async (original) => ({
	...await original<typeof import("../../hooks/useAgentReadinessQuery")>(),
	useAgentReadinessQuery: () => ({ data: undefined }),
}));

const GOAL = "Add a print view to the reading list.";
const IN_TERMINAL = "The project orchestrator runs in a terminal.";
const DISCARD = "Discard unsent message";
const draftScope = newChatDraftScope(undefined);
const session = (id: string, over: Partial<WorkspaceSession> = {}) =>
	({ id, workspaceId: "proj-1", title: id, provider: "codex", kind: "worker", mode: "chat", status: "working", createdAt: "2026-01-01T00:00:00Z", ...over }) as WorkspaceSession;
const orchestrator = (over: Partial<WorkspaceSession> = {}) => session("orch-1", { kind: "orchestrator", status: "idle", ...over });
const project = (sessions: WorkspaceSession[]) => [{ id: "proj-1", name: "Reading list", path: "/reading-list", sessions }] as WorkspaceSummary[];

function Harness() {
	const [composerRef] = useState(() => {
		const ref = createRef<ChatComposerHandle>() as { current: ChatComposerHandle };
		ref.current = {
			hasUnsavedText: () => h.unsaved, hasPendingAttachments: () => h.filesPending, focus: vi.fn(), isEmpty: () => !readChatSessionDraft(draftScope).composer.text, takeDraft: () => undefined,
			attach: async (files: File[]) => {
				h.attached = files;
				return files.map((_file, index) => (h.staging ? `.ao/attachments/image-n${index}.png` : undefined));
			},
			setDraft: (next: string) => writeChatComposerText(draftScope, next),
			takeSent: (_id: string, sent: string) => {
				if (h.boxHeld || readChatSessionDraft(draftScope).composer.text !== sent) return null;
				writeChatComposerText(draftScope, "");
				return [];
			},
			putBack: (_id: string, text: string) => {
				writeChatComposerText(draftScope, text);
				return true;
			},
			saveDraft: () => ({ text: true, files: true, attached: [] }),
		};
		return ref;
	});
	const again = useGoalAgain({ enabled: h.enabled, hostId: undefined, projectId: "proj-1", composerRef, draftScope, origin: "http://service", staging: h.staging });
	const { box } = useNewTaskSwarm({
		holds: again.holds,
		enabled: h.enabled, hostId: undefined, projectId: "proj-1", preparing: h.preparing,
		composerRef, draftScope, heldAttachments: h.held, stagedFrom: { origin: h.stagedFrom.origin, sessionId: h.stagedFrom.sessionId }, paused: h.paused,
	});
	// The message box draws these; here they stand on their own.
	return (
		<>
			<OptionMenu>
				<OptionMenuTrigger aria-label="Add">+</OptionMenuTrigger>
				<OptionMenuContent>{box.menuItem}</OptionMenuContent>
			</OptionMenu>
			{box.on ? <button type="button" onClick={box.turnOff}>Swarm is on</button> : null}
			{box.on ? box.rows : null}
			{box.strip}
			{box.error ? <p role="alert">{box.error}</p> : null}
			{again.filesNotice}
			{again.dialog}
			<button type="button" disabled={box.blocked || box.sendOff} title={box.sendTitle} onClick={box.send}>Send</button>
		</>
	);
}

function renderPage() {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const page = () => <QueryClientProvider client={client}><TooltipProvider><Harness /></TooltipProvider></QueryClientProvider>;
	const view = render(page());
	return { user: userEvent.setup(), redraw: () => view.rerender(page()), unmount: view.unmount };
}

type User = ReturnType<typeof userEvent.setup>;
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const press = (user: User, name: string | RegExp) => user.click(screen.getByRole("button", { name }));
const swarmRow = () => screen.queryByRole("menuitem", { name: /swarm/i });
const marker = () => screen.queryByRole("button", { name: "Swarm is on" });
const boxText = () => readChatSessionDraft(draftScope).composer.text;
const strip = () => screen.getByTestId("unsent-message-strip");
const noStrip = () => expect(screen.queryByTestId("unsent-message-strip")).not.toBeInTheDocument();
const stripSays = (text: string) => waitFor(() => expect(strip()).toHaveTextContent(text));
const trash = () => screen.queryByRole("button", { name: DISCARD });
const posts = () => h.daemon.calls.filter((call) => call.method === "POST");
const saved = (over: Partial<SwarmRequest> = {}): SwarmRequest => ({
	projectId: "proj-1", orchestratorId: "orch-1", clientMessageId: "ao-task-1", text: GOAL, draftText: GOAL, workers: [], boxFiles: [], files: [], createdAt: new Date().toISOString(), ...over,
});
const sentText = () => swarmSends(h.daemon)[0].body!.text as string;

async function openMenu(user: User) {
	await settle();
	await press(user, "Add");
}

async function turnOn(user: User) {
	await openMenu(user);
	await user.click(await screen.findByRole("menuitem", { name: /^Start swarm/ }));
}

async function startSwarm(user: User) {
	await turnOn(user);
	await press(user, "Send");
}

beforeEach(() => {
	window.localStorage.clear();
	useSwarmStore.setState({ requests: {}, busy: {}, looked: {}, sent: {}, discarded: {}, on: {}, workers: {} });
	resetSwarmDaemon(h.daemon);
	h.navigate.mockReset();
	h.workspaces = project([orchestrator()]);
	h.config = {};
	h.reread = undefined;
	h.stagedFrom = {};
	h.filesPending = false;
	h.unsaved = false;
	h.preparing = false;
	h.enabled = true;
	h.paused = false;
	h.held = [];
	h.boxHeld = false;
	h.staging = true;
	h.attached = [];
	useGoalAgainStore.setState({ asked: undefined, filled: {} });
	writeChatAttachments(draftScope, []);
	writeChatComposerText(draftScope, GOAL);
});

describe("where Start swarm is offered", () => {
	it.each([["with text in the box", GOAL], ["with an empty box", ""]])("is in the + menu %s", async (_name, text) => {
		writeChatComposerText(draftScope, text);
		const { user } = renderPage();

		await openMenu(user);

		expect(await screen.findByRole("menuitem", { name: /^Start swarm/ })).toHaveTextContent("Turn swarm mode on");
	});

	it.each([
		["the service has no task route", () => { h.daemon.taskRefusal = { status: 404, code: "ROUTE_NOT_FOUND" }; }],
		["the service cannot read tasks", () => { h.daemon.taskRefusal = { status: 501, code: "NOT_IMPLEMENTED" }; }],
		["the project takes no swarm", () => { h.enabled = false; }],
	])("is not offered when %s", async (_name, arrange) => {
		arrange();
		const { user } = renderPage();

		await openMenu(user);

		expect(swarmRow()).not.toBeInTheDocument();
	});

	it.each([
		["the orchestrator is a terminal one", () => { h.workspaces = project([orchestrator({ mode: "tui" })]); }],
		["the project starts terminal orchestrators", () => { h.workspaces = project([]); h.config = { sessionInterface: "tui" }; }],
	])("stays in the menu, disabled, with the reason when %s", async (_name, arrange) => {
		arrange();
		const { user } = renderPage();

		await openMenu(user);

		const row = await screen.findByRole("menuitem", { name: /^Start swarm/ });
		expect(row).toHaveAttribute("aria-disabled", "true");
		expect(row).toHaveTextContent(IN_TERMINAL);
	});

	it("stays in the menu, disabled, while the page's own start is on its way", async () => {
		h.paused = true;
		const { user } = renderPage();

		await openMenu(user);

		expect(await screen.findByRole("menuitem", { name: /^Start swarm/ })).toHaveAttribute("aria-disabled", "true");
	});

	it("is not on where the project takes no swarm, whatever the box last had", async () => {
		useSwarmStore.setState({ on: { [draftScope.sessionId]: true } });
		h.enabled = false;
		renderPage();

		await settle();

		expect(marker()).not.toBeInTheDocument();
	});
});

describe("Send on New task with Swarm on", () => {
	it.each([["an orchestrator runs", [orchestrator()]], ["none runs yet", []]])("sends the goal once when %s, with the box emptied and Swarm off", async (_name, sessions) => {
		h.workspaces = project(sessions);
		const { user } = renderPage();

		await startSwarm(user);

		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(sentText()).toBe(GOAL);
		expect(boxText()).toBe("");
		expect(marker()).not.toBeInTheDocument();
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		// Nothing to follow here: the next one can be asked straight away.
		await waitFor(noStrip);
		expect(useSwarmStore.getState().requests).toEqual({});
		await openMenu(user);
		expect(await screen.findByRole("menuitem", { name: /^Start swarm/ })).not.toHaveAttribute("aria-disabled", "true");
	});

	it("tells the orchestrator the swarm was started from New task", async () => {
		const { user } = renderPage();

		await startSwarm(user);

		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(swarmSends(h.daemon)[0].body!.startedFrom).toBe("new_task");
		expect(swarmSends(h.daemon)[0].body).not.toHaveProperty("startedInSessionId");
	});

	it("shows the goal and workers as sending, takes no second swarm, and offers nothing to press", async () => {
		h.daemon.send = "hold";
		useSwarmStore.setState({ workers: { [draftScope.sessionId]: [{ agent: "codex", task: "Filter saved items." }] } });
		const { user } = renderPage();

		await startSwarm(user);

		await stripSays("Sending…");
		expect(strip()).toHaveTextContent(`${GOAL} Codex · Filter saved items.`);
		expect(strip().querySelectorAll("button")).toHaveLength(0);
		expect(boxText()).toBe("");
		await openMenu(user);
		expect(await screen.findByRole("menuitem", { name: /^Start swarm/ })).toHaveAttribute("aria-disabled", "true");
		await user.keyboard("{Escape}");
		await waitFor(() => expect(h.daemon.answer).toBeDefined());
		await act(async () => h.daemon.answer!());
		await waitFor(noStrip);
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it.each([
		["it is running", () => { h.workspaces = project([orchestrator({ mode: "tui" })]); }],
		["none runs yet", () => { h.workspaces = project([]); h.config = { sessionInterface: "tui" }; }],
	])("keeps a saved Swarm mode, with Send off and the reason on it, when the orchestrator runs in a terminal and %s", async (_name, arrange) => {
		useSwarmStore.setState({ on: { [draftScope.sessionId]: true } });
		arrange();
		const { user } = renderPage();
		await settle();

		expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
		expect(screen.getByRole("button", { name: "Send" })).toHaveAttribute("title", IN_TERMINAL);
		expect(screen.queryByText(IN_TERMINAL)).not.toBeInTheDocument();
		await press(user, "Swarm is on");

		expect(marker()).not.toBeInTheDocument();
		expect(posts()).toEqual([]);
	});

	it("starts no orchestrator when the settings read at Send says it would run in a terminal", async () => {
		h.workspaces = project([]);
		h.reread = { sessionInterface: "tui" };
		const { user } = renderPage();

		await startSwarm(user);

		await waitFor(() => expect(screen.getByRole("alert")).toBeInTheDocument());
		expect(posts()).toEqual([]);
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		noStrip();
	});

	it("waits for files still on their way", async () => {
		h.preparing = true;
		const { user } = renderPage();
		await turnOn(user);

		expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
	});

	it("sends nothing while a file is still being read into the box", async () => {
		h.filesPending = true;
		const { user } = renderPage();

		await startSwarm(user);
		await settle();

		expect(swarmSends(h.daemon)).toHaveLength(0);
		expect(boxText()).toBe(GOAL);
	});

	it("sends nothing when the box's text cannot be saved", async () => {
		h.unsaved = true;
		const { user } = renderPage();

		await startSwarm(user);
		await settle();

		expect(swarmSends(h.daemon)).toHaveLength(0);
		expect(useUiStore.getState().globalToast).toBeTruthy();
	});

	it("sends nothing while the box cannot give its text up", async () => {
		h.boxHeld = true;
		const { user } = renderPage();

		await startSwarm(user);
		await settle();

		expect(posts()).toEqual([]);
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		noStrip();
	});

	it("keeps what is typed while the send is out", async () => {
		h.daemon.send = "hold";
		const { user } = renderPage();
		await startSwarm(user);
		await waitFor(() => expect(h.daemon.answer).toBeDefined());
		writeChatComposerText(draftScope, "Something else.");

		await act(async () => h.daemon.answer!());
		await settle();

		expect(boxText()).toBe("Something else.");
		expect(marker()).not.toBeInTheDocument();
	});

	it("puts the goal and workers back with the service's reason when a start is refused", async () => {
		h.daemon.spawnFails = true;
		useSwarmStore.setState({ workers: { [draftScope.sessionId]: [{ agent: "codex", task: "Filter saved items." }] } });
		const { user } = renderPage();

		await startSwarm(user);

		expect(await screen.findByRole("alert")).toHaveTextContent("Sign in to the agent first");
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
		expect(screen.getByRole("textbox", { name: "Worker 1 task" })).toHaveValue("Filter saved items.");
		noStrip();
	});

	it("asks for files a restart lost, with the goal and workers back and nothing sent", async () => {
		// As a restart finds it: saved before the files were copied anywhere.
		useSwarmStore.setState({ requests: { "local:proj-1": saved({ orchestratorId: undefined, text: undefined, back: {}, unsavedFiles: true, workers: [{ agent: "codex", task: "Filter saved items." }] }) } });
		renderPage();

		expect(await screen.findByRole("alert")).toHaveTextContent("Attach its files again.");
		expect(boxText()).toBe(GOAL);
		expect(screen.getByRole("textbox", { name: "Worker 1 task" })).toHaveValue("Filter saved items.");
		expect(posts()).toEqual([]);
	});

	it("asks for no files while it still has them to put back", async () => {
		h.daemon.spawnFails = true;
		h.held = [{ mimeType: "text/markdown", data: "IyBOb3Rlcw==", name: "notes.md" }];
		const { user } = renderPage();

		await startSwarm(user);

		expect(await screen.findByRole("alert")).toHaveTextContent("Sign in to the agent first");
		expect(screen.getByRole("alert")).not.toHaveTextContent("Attach its files again.");
	});

	it("goes to the orchestrator's chat once the record has the goal, where the panel will open", async () => {
		const { user } = renderPage();

		await startSwarm(user);

		await waitFor(() => expect(h.navigate).toHaveBeenCalledWith(sessionNavigateTarget("proj-1", "orch-1", "local")));
		expect(Object.keys(useSwarmStore.getState().awaited)).toEqual(["orch-1"]);
	});

	it("stays on New task on a service that keeps no swarm record", async () => {
		h.daemon.recordRoute = "gone";
		const { user } = renderPage();

		await startSwarm(user);
		await waitFor(() => expect(h.daemon.calls.some((call) => call.path === "/api/v1/swarms")).toBe(true));
		await settle();

		expect(h.navigate).not.toHaveBeenCalled();
	});

	it("settles a lost reply from the record with no press, sending nothing more", async () => {
		h.daemon.send = "lose-reply";
		const { user } = renderPage();

		await startSwarm(user);

		await waitFor(() => expect(h.daemon.calls.some((call) => call.path === "/api/v1/swarms")).toBe(true));
		await waitFor(noStrip);
		expect(boxText()).toBe("");
		expect(useSwarmStore.getState().requests).toEqual({});
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("says there is no reply while the record cannot be read, with no trash, and Retry only looks", async () => {
		h.daemon.send = "lose-reply";
		h.daemon.recordRoute = "unreadable";
		const { user } = renderPage();
		await startSwarm(user);
		await stripSays("No reply yet");
		expect(trash()).not.toBeInTheDocument();
		expect(boxText()).toBe("");

		await press(user, /^Retry/);
		await settle();

		expect(swarmSends(h.daemon)).toHaveLength(1);
		expect(strip()).toHaveTextContent("No reply yet");
		h.daemon.recordRoute = "ok";
		await press(user, /^Retry/);
		await waitFor(noStrip);
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("says a goal that did not arrive was not sent, and Retry sends it once, with the same id", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderPage();
		await startSwarm(user);
		await stripSays("Not sent");
		h.daemon.send = "accept";

		await press(user, /^Retry/);

		await waitFor(noStrip);
		const sends = swarmSends(h.daemon);
		expect(sends).toHaveLength(2);
		expect(sends[1].body).toEqual(sends[0].body);
	});

	it("throws a goal that did not arrive away only with an Undo to bring it back", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderPage();
		await startSwarm(user);
		await stripSays("Not sent");

		await press(user, DISCARD);

		expect(strip()).toHaveTextContent("Unsent message discarded");
		await press(user, "Undo");
		expect(strip()).toHaveTextContent(GOAL);
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("comes back with an unanswered request after a restart, looks it up and sends nothing", async () => {
		h.daemon.recordRoute = "unreadable";
		useSwarmStore.setState({ requests: { "local:proj-1": saved() } });
		renderPage();

		await stripSays("No reply yet");
		expect(strip()).toHaveTextContent(GOAL);
		expect(posts()).toEqual([]);
	});
});

describe("files staged on the New task page", () => {
	beforeEach(() => setApiBaseUrl("http://127.0.0.1:3001"));
	afterEach(() => {
		setApiBaseUrl(null);
		vi.unstubAllGlobals();
	});

	// The preview route shows Markdown as a page unless the file itself is asked for.
	function stagedOnTheService(name: string, mimeType: string, contents: string) {
		h.stagedFrom = { origin: "http://127.0.0.1:3001", sessionId: "prep-1" };
		writeChatAttachments(draftScope, [{ id: "file-1", path: `.ao/attachments/${name}`, name, mimeType, bytes: contents.length }]);
		const uploaded: number[] = [];
		vi.stubGlobal("fetch", vi.fn(async (input: string | Request) => {
			if (typeof input !== "string") {
				uploaded.push((await input.blob()).size);
				return Response.json({ uploadId: "upload-1" });
			}
			const url = new URL(input);
			const rendered = mimeType === "text/markdown" && url.searchParams.get("raw") !== "true";
			return new Response(rendered ? "<html>a page</html>" : contents);
		}));
		return uploaded;
	}

	const staged = () => h.daemon.calls.find((call) => call.path === "/api/v1/sessions/{sessionId}/attachments")?.body?.attachments;

	it("sends a Markdown file as written, not as the page shown for it", async () => {
		stagedOnTheService("notes.md", "text/markdown", "# Notes");
		const { user } = renderPage();

		await startSwarm(user);

		await waitFor(() => expect(staged()).toEqual([{ mimeType: "text/markdown", data: btoa("# Notes") }]));
	});

	it("uploads a large file instead of putting it in the request", async () => {
		const size = 10 * 1024 * 1024 + 1;
		const uploaded = stagedOnTheService("trace.bin", "application/octet-stream", "x".repeat(size));
		const { user } = renderPage();

		await startSwarm(user);

		await waitFor(() => expect(staged()).toEqual([{ mimeType: "application/octet-stream", uploadId: "upload-1" }]));
		expect(uploaded).toEqual([size]);
	});
});

/** The real message box, as New task holds it before a session is prepared: a file added here stays in the box. */
function Box({ onStageAttachments }: { onStageAttachments?: ComponentProps<typeof ChatComposer>["onStageAttachments"] }) {
	const composerRef = useRef<ChatComposerHandle | null>(null);
	const [held, setHeld] = useState<FileAttachmentPayload[]>([]);
	// As the page does: a draft written from outside the box redraws it.
	const revision = useUiStore((state) => state.newChatDraftRevision);
	const { box } = useNewTaskSwarm({
		enabled: true, hostId: undefined, projectId: "proj-1", preparing: false, paused: false,
		composerRef, draftScope, heldAttachments: held, stagedFrom: { origin: h.stagedFrom.origin, sessionId: h.stagedFrom.sessionId },
	});
	return (
		<SwarmBoxContext.Provider value={box}>
			<ChatComposer key={revision} draftSessionId={draftScope.sessionId} draftSessionIncarnation={draftScope.incarnation} holdAttachments onHeldAttachmentsChange={setHeld} onStageAttachments={onStageAttachments} focusRef={composerRef} onSend={vi.fn()} />
		</SwarmBoxContext.Provider>
	);
}

describe("the files in New task's box after a swarm", () => {
	beforeEach(() => {
		purgeFileAttachments(chatDraftScopeKey(draftScope));
		useSwarmStore.setState({ on: { [draftScope.sessionId]: true } });
	});
	afterEach(() => {
		setApiBaseUrl(null);
		vi.unstubAllGlobals();
	});

	function renderBox(props: ComponentProps<typeof Box> = {}) {
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const page = render(<QueryClientProvider client={client}><TooltipProvider><Box {...props} /></TooltipProvider></QueryClientProvider>);
		return { user: userEvent.setup(), unmount: page.unmount };
	}
	const attach = (name: string) =>
		fireEvent.change(document.querySelector('input[type="file"]')!, { target: { files: [new File([name], name, { type: "text/plain" })] } });
	const tile = (name: string) => screen.queryByRole("button", { name: `Remove ${name}` });

	it.each([
		["the text is as it was sent", undefined],
		["the text was rewritten meanwhile", "Add a search box."],
	])("takes out the files that were sent and keeps one added after Send, when %s", async (_name, rewritten) => {
		h.stagedFrom = { origin: "http://127.0.0.1:3001", sessionId: "prep-1" };
		vi.stubGlobal("fetch", vi.fn(async () => new Response("staged")));
		writeChatAttachments(draftScope, [{ id: "file-1", path: ".ao/attachments/staged.txt", name: "staged.txt", mimeType: "text/plain", bytes: 6 }]);
		h.daemon.send = "hold";
		const { user } = renderBox();
		attach("held.txt");
		await waitFor(() => expect(tile("held.txt")).toBeInTheDocument());

		await waitFor(() => expect(screen.getByRole("button", { name: "Send and start swarm" })).toBeEnabled());
		await user.click(screen.getByRole("button", { name: "Send and start swarm" }));
		await waitFor(() => expect(h.daemon.answer).toBeDefined());
		if (rewritten) writeChatComposerText(draftScope, rewritten);
		attach("later.txt");
		await waitFor(() => expect(tile("later.txt")).toBeInTheDocument());
		await act(async () => h.daemon.answer!());

		await waitFor(() => expect(useSwarmStore.getState().requests).toEqual({}));
		expect(h.daemon.calls.find((call) => call.path === "/api/v1/sessions/{sessionId}/attachments")?.body?.attachments).toHaveLength(2);
		await waitFor(() => expect(tile("held.txt")).not.toBeInTheDocument());
		expect(tile("staged.txt")).not.toBeInTheDocument();
		expect(tile("later.txt")).toBeInTheDocument();
		expect(boxText()).toBe(rewritten ?? "");
	});

	it.each([true, false])("retries a refused goal without reloading after its prepared session disappears (copy available: %s)", async (copied) => {
		const path = ".ao/attachments/attachment-kept.bin";
		const bytes = new Uint8Array([0, 255, 42, 128]);
		const mimeType = "application/octet-stream";
		h.stagedFrom = { origin: "http://127.0.0.1:3001", sessionId: "prep-1" };
		const preview = vi.fn().mockResolvedValueOnce(new Response(bytes))
			.mockImplementation(async () => Response.json({ code: "SESSION_NOT_FOUND" }, { status: 404 }));
		vi.stubGlobal("fetch", preview);
		h.daemon.send = { status: 409, code: "CHAT_CONTROLLER_NOT_READY", message: "The agent is not running" };
		const { user } = renderBox({ onStageAttachments: async () => [path] });
		fireEvent.change(document.querySelector('input[type="file"]')!, { target: { files: [new File([bytes], "kept.bin", { type: mimeType })] } });
		await waitFor(() => expect(tile("kept.bin")).toBeInTheDocument());
		const send = () => press(user, "Send and start swarm");
		await send();
		await screen.findByRole("alert");
		const [file] = readChatSessionDraft(draftScope).composer.attachments;
		expect(file.path).toBe(path);
		expect(swarmSends(h.daemon)).toHaveLength(1);

		const data = btoa(String.fromCharCode(...bytes));
		const read = vi.spyOn(heldFiles, "readHeldFiles").mockResolvedValue(copied ? [{ ...file, data }] : []);
		try {
			h.daemon.send = "accept";
			await send();
			await waitFor(() => expect(preview).toHaveBeenCalledTimes(2));
			expect(preview).toHaveBeenLastCalledWith(`http://127.0.0.1:3001/api/v1/sessions/prep-1/preview/files/${path}?raw=true`);
			await waitFor(() => expect(useSwarmStore.getState().requests).toEqual({}));
			if (!copied) {
				expect(screen.getByRole("alert")).toHaveTextContent("The saved attachment could not be read");
				expect(boxText()).toBe(GOAL);
				expect(readChatSessionDraft(draftScope).composer.attachments).toEqual([file]);
				expect(swarmSends(h.daemon)).toHaveLength(1);
				return;
			}
			const sends = swarmSends(h.daemon);
			expect(sends).toHaveLength(2);
			expect(sends[1].body!.text).toBe(withAttachmentReferences(GOAL, [".ao/attachments/new-2.png"]));
			const stages = h.daemon.calls.filter((call) => call.path.endsWith("/attachments"));
			expect(stages).toHaveLength(2);
			expect(stages[1].body!.attachments).toEqual([{ mimeType, data }]);
			expect(boxText()).toBe("");
		} finally {
			read.mockRestore();
		}
	});

	it("keeps a pasted picture a picture after a refused swarm send, and sends it again", async () => {
		const path = ".ao/attachments/attachment-kept.png";
		const onStageAttachments = vi.fn().mockResolvedValue([path]);
		h.stagedFrom = { origin: "http://127.0.0.1:3001", sessionId: "prep-1" };
		vi.stubGlobal("fetch", vi.fn(async () => new Response("staged")));
		h.daemon.send = { status: 409, code: "CHAT_CONTROLLER_NOT_READY", message: "The agent is not running" };
		const first = renderBox({ onStageAttachments });
		const box = () => screen.getByLabelText("Message the agent");
		const picture = () => box().querySelector('[data-composer-token="image"]');
		const sendButton = () => screen.getByRole("button", { name: "Send and start swarm" });
		const png = new File([new Uint8Array([137, 80, 78, 71])], "kept.png", { type: "image/png" });
		fireEvent.paste(box(), { clipboardData: { files: [png], items: [], getData: () => "", setData: () => undefined } });
		await waitFor(() => expect(picture()).not.toBeNull());

		await waitFor(() => expect(sendButton()).toBeEnabled());
		await first.user.click(sendButton());
		await screen.findByRole("alert");
		await waitFor(() => expect(box()).toHaveTextContent(GOAL));
		await waitFor(() => expect(picture()).not.toBeNull());
		expect(box()).not.toHaveTextContent(".ao/attachments");

		// A reload reads the saved draft.
		first.unmount();
		h.daemon.send = "accept";
		const second = renderBox({ onStageAttachments });
		await waitFor(() => expect(picture()).not.toBeNull());
		expect(box()).not.toHaveTextContent(".ao/attachments");

		await waitFor(() => expect(sendButton()).toBeEnabled());
		await second.user.click(sendButton());
		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(2));
		expect(swarmSends(h.daemon)[1].body!.text).toContain(".ao/attachments/");
	});
});

describe("a goal asked for again", () => {
	const PICTURE = ".ao/attachments/image-a1.png";
	const LOG = ".ao/attachments/attachment-b2.log";
	const WORDS = "Match the header.";
	const asked = `${REQUESTED_WORKERS_HEADING}\n1. Codex: Check narrow windows`;
	const old = (goal = withAttachmentReferences(`Match ${PICTURE} in the header.\n\n${asked}`, [PICTURE, LOG]), over: Partial<Swarm> = {}) => ({
		id: "sw1", projectId: "proj-1", clientMessageId: "ao-task-0", recipientSessionId: "orch-0", sentToSessionId: "orch-0",
		goal, requestedAt: "2026-01-02T00:00:00Z", state: "done", workers: [], ...over,
	}) as Swarm;
	const serve = (files: Record<string, string>) =>
		vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
			const path = /\/preview\/files\/(.+)\?raw=true$/.exec(String(input))?.[1] ?? "";
			return path in files ? new Response(files[path]) : new Response("", { status: 404 });
		}));
	const filled = () => waitFor(() => expect(marker()).toBeInTheDocument());
	const running = () => old(WORDS, { id: "sw2", state: "open", requestedAt: "2026-01-03T00:00:00Z" });
	const warning = () => screen.queryByRole("dialog", { name: "Work is still running" });

	beforeEach(() => {
		writeChatComposerText(draftScope, "");
		useUiStore.setState({ globalToast: null });
	});
	afterEach(() => vi.unstubAllGlobals());

	it("puts its words and files in the box with Swarm on, each picture at its new copy", async () => {
		serve({ [PICTURE]: "pixels", [LOG]: "failed once" });
		askGoalAgain({ swarm: old() });
		renderPage();

		await filled();

		expect(boxText()).toBe("Match .ao/attachments/image-n0.png in the header.");
		expect(h.attached.map((file) => file.name)).toEqual(["image-a1.png", "attachment-b2.log"]);
		// Suggestions run again, as for any turn-on.
		expect(useSuggestionStore.getState().armed[draftScope.sessionId]).toBe(true);
		expect(useGoalAgainStore.getState().asked).toBeUndefined();
		expect(screen.queryByText("File unavailable")).not.toBeInTheDocument();
	});

	it("names a file it could not read, and sends none of it", async () => {
		serve({ [LOG]: "failed once" });
		askGoalAgain({ swarm: old() });
		const { user } = renderPage();

		await filled();

		expect(screen.getByRole("alert")).toHaveTextContent("File unavailable");
		expect(screen.getByRole("alert")).toHaveTextContent("image-a1.png");
		expect(boxText()).toBe("Match [Image 1] in the header.");
		expect(h.attached.map((file) => file.name)).toEqual(["attachment-b2.log"]);
		await press(user, "Dismiss");
		expect(screen.queryByText("File unavailable")).not.toBeInTheDocument();
	});

	it("leaves a box that already holds words as it is, and says why", async () => {
		writeChatComposerText(draftScope, GOAL);
		serve({});
		askGoalAgain({ swarm: old() });
		renderPage();

		await waitFor(() => expect(useUiStore.getState().globalToast?.title).toBe("Send or clear the message box, then use the goal again."));
		expect(boxText()).toBe(GOAL);
		expect(marker()).not.toBeInTheDocument();
		expect(useGoalAgainStore.getState().asked).toBeUndefined();
	});

	it("waits until a picture can be staged, so its path can follow", async () => {
		h.staging = false;
		serve({ [PICTURE]: "pixels", [LOG]: "failed once" });
		askGoalAgain({ swarm: old() });
		const { redraw } = renderPage();
		await settle();
		expect(boxText()).toBe("");

		h.staging = true;
		redraw();

		await filled();
		expect(boxText()).toBe("Match .ao/attachments/image-n0.png in the header.");
	});

	it("waits for the project the goal was in", async () => {
		askGoalAgain({ swarm: old(WORDS, { projectId: "proj-2" }) });
		renderPage();
		await settle();

		expect(boxText()).toBe("");
		expect(useGoalAgainStore.getState().asked).toBeDefined();
	});

	it("warns at Send that the same goal is still running, and sends nothing", async () => {
		h.daemon.swarms = [running()];
		askGoalAgain({ swarm: old(WORDS) });
		const { user } = renderPage();
		await filled();
		await settle();

		await press(user, "Send");

		expect(await screen.findByRole("dialog", { name: "Work is still running" })).toHaveTextContent(WORDS);
		expect(posts()).toHaveLength(0);
		await press(user, "View swarm");
		expect(h.navigate).toHaveBeenCalledWith({ to: "/swarms/$swarmId", params: { swarmId: "sw2" }, search: {} });
		expect(warning()).not.toBeInTheDocument();
	});

	it("warns the same while a file is held with no path yet", async () => {
		h.daemon.swarms = [running()];
		askGoalAgain({ swarm: old(WORDS) });
		const { user } = renderPage();
		await filled();
		// New task saves a file it holds before a workspace exists with no path.
		act(() => void writeChatAttachments(draftScope, [{ id: "held-1", path: "", name: "build.log", mimeType: "text/plain", bytes: 6 }]));
		await settle();

		await press(user, "Send");

		expect(await screen.findByRole("dialog", { name: "Work is still running" })).toBeInTheDocument();
		expect(posts()).toHaveLength(0);
	});

	it("still warns after New task was left and opened again, as View swarm leaves it", async () => {
		h.daemon.swarms = [running()];
		askGoalAgain({ swarm: old(WORDS) });
		const first = renderPage();
		await filled();
		first.unmount();
		const { user } = renderPage();
		await settle();

		await press(user, "Send");

		expect(await screen.findByRole("dialog", { name: "Work is still running" })).toBeInTheDocument();
		expect(posts()).toHaveLength(0);
	});

	it("keeps that a box was filled again across a restart, as Swarm on is kept", async () => {
		serve({});
		askGoalAgain({ swarm: old() });
		renderPage();
		await filled();

		vi.resetModules();
		const restarted = await import("../swarms/useGoalAgain");

		expect(restarted.useGoalAgainStore.getState().filled[draftScope.sessionId]).toEqual(["image-a1.png", "attachment-b2.log"]);
	});

	it("counts an ended swarm with a worker still working as running", async () => {
		h.daemon.swarms = [old(WORDS, { id: "sw2", workers: [{ name: "Header", state: "working" }] })];
		askGoalAgain({ swarm: old(WORDS) });
		const { user } = renderPage();
		await filled();
		await settle();

		await press(user, "Send");

		expect(await screen.findByRole("dialog", { name: "Work is still running" })).toBeInTheDocument();
		expect(posts()).toHaveLength(0);
	});

	it("reads again at Send, for a run that began after the box was filled", async () => {
		askGoalAgain({ swarm: old(WORDS) });
		const { user } = renderPage();
		await filled();
		await settle();
		h.daemon.swarms = [running()];

		await press(user, "Send");

		expect(await screen.findByRole("dialog", { name: "Work is still running" })).toBeInTheDocument();
		expect(posts()).toHaveLength(0);
	});

	it("sends a repeated goal that is not running", async () => {
		h.daemon.swarms = [old(WORDS)];
		askGoalAgain({ swarm: old(WORDS) });
		const { user } = renderPage();
		await filled();
		await settle();

		await press(user, "Send");

		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(warning()).not.toBeInTheDocument();
	});
});
