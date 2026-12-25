import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setApiBaseUrl } from "../../lib/api-client";
import { newChatDraftScope, readChatSessionDraft, writeChatAttachments, writeChatComposerText } from "../../lib/chat-drafts";
import { resetSwarmDaemon, swarmSends, type SwarmDaemon } from "../../test/swarm-daemon";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { OptionMenu, OptionMenuContent, OptionMenuTrigger } from "../ui/option-menu";
import { useSwarmStore } from "./swarm-request";
import { useNewTaskSwarm } from "./NewTaskSwarm";
import { useUiStore } from "../../stores/ui-store";

const h = vi.hoisted(() => ({
	daemon: {} as SwarmDaemon,
	navigate: vi.fn(),
	workspaces: [] as WorkspaceSummary[],
	config: {} as { sessionInterface?: "chat" | "tui" },
	stagedFrom: {} as { origin?: string; sessionId?: string },
	filesPending: false,
	unsaved: false,
	preparing: false,
	enabled: true,
	held: [] as Array<{ mimeType: string; data: string; name?: string }>,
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
	useProjectSettingsQuery: () => ({ query: { data: { config: h.config } }, hostConnected: true }),
}));
vi.mock("../../hooks/useDecisionInbox", () => ({ useDecisionInbox: () => ({ entries: [] }) }));

const GOAL = "Add a print view to the reading list.";
const draftScope = newChatDraftScope(undefined);
const session = (id: string, over: Partial<WorkspaceSession> = {}) =>
	({ id, workspaceId: "proj-1", title: id, provider: "codex", kind: "worker", mode: "chat", status: "working", createdAt: "2026-01-01T00:00:00Z", ...over }) as WorkspaceSession;
const orchestrator = (over: Partial<WorkspaceSession> = {}) => session("orch-1", { kind: "orchestrator", status: "idle", ...over });
const project = (sessions: WorkspaceSession[]) => [{ id: "proj-1", name: "Reading list", path: "/reading-list", sessions }] as WorkspaceSummary[];

function Harness() {
	const [composerRef] = useState(() => {
		const ref = createRef<ChatComposerHandle>() as { current: ChatComposerHandle };
		ref.current = {
			hasUnsavedText: () => h.unsaved, hasPendingAttachments: () => h.filesPending, focus: vi.fn(), isEmpty: () => false, takeDraft: () => undefined,
			setDraft: (next: string) => writeChatComposerText(draftScope, next),
		};
		return ref;
	});
	const { box } = useNewTaskSwarm({
		enabled: h.enabled, hostId: undefined, projectId: "proj-1", preparing: h.preparing,
		composerRef, draftScope, heldAttachments: h.held, stagedFrom: { origin: h.stagedFrom.origin, sessionId: h.stagedFrom.sessionId },
	});
	// The message box draws these; here they stand on their own.
	return (
		<>
			<OptionMenu>
				<OptionMenuTrigger aria-label="Add">+</OptionMenuTrigger>
				<OptionMenuContent>{box.menuItem}</OptionMenuContent>
			</OptionMenu>
			{box.on ? <button type="button" onClick={box.turnOff}>Swarm is on</button> : null}
			{box.notice}
			<button type="button" disabled={box.blocked} onClick={box.send}>Send</button>
		</>
	);
}

function renderPage() {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	render(<QueryClientProvider client={client}><Harness /></QueryClientProvider>);
	return { user: userEvent.setup() };
}

type User = ReturnType<typeof userEvent.setup>;
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const press = (user: User, name: string | RegExp) => user.click(screen.getByRole("button", { name }));
const swarmRow = () => screen.queryByRole("menuitem", { name: /swarm/i });
const marker = () => screen.queryByRole("button", { name: "Swarm is on" });
const boxText = () => readChatSessionDraft(draftScope).composer.text;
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
	useSwarmStore.setState({ requests: {}, sending: {}, plans: {}, on: {} });
	resetSwarmDaemon(h.daemon);
	h.navigate.mockReset();
	h.workspaces = project([orchestrator()]);
	h.config = {};
	h.stagedFrom = {};
	h.filesPending = false;
	h.unsaved = false;
	h.preparing = false;
	h.enabled = true;
	h.held = [];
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
		["the orchestrator is a terminal one", () => { h.workspaces = project([orchestrator({ mode: "tui" })]); }],
		["the project starts terminal orchestrators", () => { h.workspaces = project([]); h.config = { sessionInterface: "tui" }; }],
		["the service has no task route", () => { h.daemon.taskRefusal = { status: 404, code: "ROUTE_NOT_FOUND" }; }],
		["the service cannot read tasks", () => { h.daemon.taskRefusal = { status: 501, code: "NOT_IMPLEMENTED" }; }],
		["the project takes no swarm", () => { h.enabled = false; }],
	])("is not offered when %s", async (_name, arrange) => {
		arrange();
		const { user } = renderPage();

		await openMenu(user);

		expect(swarmRow()).not.toBeInTheDocument();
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
	it.each([["an orchestrator runs", [orchestrator()]], ["none runs yet", []]])("sends the goal once when %s, then clears the box and turns Swarm off", async (_name, sessions) => {
		h.workspaces = project(sessions);
		const { user } = renderPage();

		await startSwarm(user);

		await waitFor(() => expect(boxText()).toBe(""));
		expect(swarmSends(h.daemon)).toHaveLength(1);
		expect(sentText()).toBe(GOAL);
		expect(marker()).not.toBeInTheDocument();
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		// Nothing to follow here: the next one can be asked straight away.
		expect(useSwarmStore.getState().requests).toEqual({});
		await openMenu(user);
		expect(await screen.findByRole("menuitem", { name: /^Start swarm/ })).toBeInTheDocument();
	});

	it("says it is sending and takes no second press", async () => {
		h.daemon.send = "hold";
		const { user } = renderPage();

		await startSwarm(user);

		expect(await screen.findByText("Sending request...")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Send" })).toBeDisabled();
		expect(boxText()).toBe(GOAL);
		await waitFor(() => expect(h.daemon.answer).toBeDefined());
		await act(async () => h.daemon.answer!());
		await waitFor(() => expect(boxText()).toBe(""));
		expect(swarmSends(h.daemon)).toHaveLength(1);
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
	});

	it("sends nothing when the box's text cannot be saved", async () => {
		h.unsaved = true;
		const { user } = renderPage();

		await startSwarm(user);
		await settle();

		expect(swarmSends(h.daemon)).toHaveLength(0);
		expect(useUiStore.getState().globalToast).toBeTruthy();
	});

	it("keeps text rewritten while the send was out", async () => {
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

	it("says why a start failed and keeps the text and Swarm", async () => {
		h.daemon.spawnFails = true;
		const { user } = renderPage();

		await startSwarm(user);

		expect(await screen.findByRole("alert")).toHaveTextContent("Sign in to the agent first");
		expect(boxText()).toBe(GOAL);
		expect(marker()).toBeInTheDocument();
	});

	it("checks a lost reply from the box, then clears it, sending nothing more", async () => {
		h.daemon.send = "lose-reply";
		const { user } = renderPage();
		await startSwarm(user);
		expect(await screen.findByText("No reply yet. Check before starting another swarm.")).toBeInTheDocument();
		expect(boxText()).toBe(GOAL);

		await press(user, "Check status");

		await waitFor(() => expect(boxText()).toBe(""));
		expect(marker()).not.toBeInTheDocument();
		expect(useSwarmStore.getState().requests).toEqual({});
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("comes back with an unanswered request after a restart and sends nothing", async () => {
		useSwarmStore.setState({
			requests: { "local:proj-1": { projectId: "proj-1", orchestratorId: "orch-1", clientMessageId: "ao-task-1", text: GOAL, draftText: GOAL, workers: [], paths: [], createdAt: new Date().toISOString() } },
			on: { [draftScope.sessionId]: true },
		});
		renderPage();

		expect(screen.getByText("No reply yet. Check before starting another swarm.")).toBeInTheDocument();
		expect(marker()).toBeInTheDocument();
		await settle();
		expect(swarmSends(h.daemon)).toHaveLength(0);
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
