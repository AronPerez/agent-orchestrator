import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { createRef, useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setApiBaseUrl } from "../../lib/api-client";
import { newChatDraftScope, readChatSessionDraft, writeChatAttachments, writeChatComposerText } from "../../lib/chat-drafts";
import { resetSwarmDaemon, swarmSends, type SwarmDaemon } from "../../test/swarm-daemon";
import type { WorkspaceSession, WorkspaceSummary } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { OptionMenu, OptionMenuContent, OptionMenuTrigger } from "../ui/option-menu";
import { useSwarmStore } from "./swarm-request";
import { useNewTaskSwarm } from "./NewTaskSwarm";

const h = vi.hoisted(() => ({
	daemon: {} as SwarmDaemon,
	navigate: vi.fn(),
	workspaces: [] as WorkspaceSummary[],
	config: {} as { sessionInterface?: "chat" | "tui" },
	decisions: [] as Array<{ sourceHostId: string; call: Record<string, unknown> }>,
	stagedFrom: {} as { origin?: string; sessionId?: string },
	filesPending: false,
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
vi.mock("../../hooks/useDecisionInbox", () => ({ useDecisionInbox: () => ({ entries: h.decisions }) }));

const GOAL = "Add a print view to the reading list.";
const draftScope = newChatDraftScope(undefined);
const session = (id: string, over: Partial<WorkspaceSession> = {}) =>
	({ id, workspaceId: "proj-1", title: id, provider: "codex", kind: "worker", mode: "chat", status: "working", createdAt: "2026-01-01T00:00:00Z", ...over }) as WorkspaceSession;
const orchestrator = (over: Partial<WorkspaceSession> = {}) => session("orch-1", { kind: "orchestrator", status: "idle", ...over });
const project = (sessions: WorkspaceSession[]) => [{ id: "proj-1", name: "Reading list", path: "/reading-list", sessions }] as WorkspaceSummary[];

const submitted = vi.fn();

function Harness({ goalOpen }: { goalOpen: boolean }) {
	const [text, setText] = useState(() => readChatSessionDraft(draftScope).composer.text);
	const [composerRef] = useState(() => {
		const ref = createRef<ChatComposerHandle>() as { current: ChatComposerHandle };
		ref.current = {
			hasUnsavedText: () => false, hasPendingAttachments: () => h.filesPending, focus: vi.fn(), isEmpty: () => false, takeDraft: () => undefined,
			setDraft: (next: string) => { writeChatComposerText(draftScope, next); setText(next); },
		};
		return ref;
	});
	const addButton = useRef<HTMLButtonElement>(null);
	composerRef.current.focusAddMenu = () => addButton.current?.focus();
	const swarm = useNewTaskSwarm({
		enabled: true, hostId: undefined, projectId: "proj-1", goalOpen, preparing: false,
		composerRef, draftScope, heldAttachments: [], stagedFrom: { origin: h.stagedFrom.origin, sessionId: h.stagedFrom.sessionId },
		agents: undefined, defaultAgent: "codex", tray: <p>tray proj-1</p>,
	});
	// The row is drawn in the + menu of the message box, which is a form.
	return (
		<>
			<form onSubmit={(event) => { event.preventDefault(); submitted(); }}>
				<OptionMenu>
					<OptionMenuTrigger ref={addButton} aria-label="Add">{text}</OptionMenuTrigger>
					<OptionMenuContent>{swarm.menuItem}</OptionMenuContent>
				</OptionMenu>
			</form>
			{swarm.page}
			{swarm.dialog}
		</>
	);
}

function renderPage({ goalOpen = false } = {}) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = (key: number) => <QueryClientProvider client={client}><Harness key={key} goalOpen={goalOpen} /></QueryClientProvider>;
	let visit = 0;
	const { rerender } = render(view(visit));
	return { user: userEvent.setup(), visitAgain: () => rerender(view(++visit)) };
}

const addButton = () => screen.getByRole("button", { name: "Add" });
const startRow = () => screen.queryByRole("menuitem", { name: /^Start swarm/ });
const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
const press = (user: ReturnType<typeof userEvent.setup>, name: string | RegExp) => user.click(screen.getByRole("button", { name }));
const sentText = () => swarmSends(h.daemon)[0].body!.text as string;

async function openPlan(user: ReturnType<typeof userEvent.setup>) {
	await user.click(addButton());
	await user.click(await screen.findByRole("menuitem", { name: /^Start swarm/ }));
	return screen.findByRole("dialog", { name: "Plan swarm" });
}

// Named by the worker and the visible question, so each worker's box can be told apart.
const taskBox = (number: number) => screen.getByRole("textbox", { name: `Worker ${number} What should this worker do?` });

async function addWorker(user: ReturnType<typeof userEvent.setup>, number: number, task: string) {
	await press(user, "Add worker");
	await user.type(taskBox(number), task);
	// The form's own button; the opener is gone while it is open.
	await press(user, "Add worker");
}

async function startSwarmFromPlan(user: ReturnType<typeof userEvent.setup>) {
	await openPlan(user);
	await press(user, "Start swarm");
}

beforeEach(() => {
	window.localStorage.clear();
	useSwarmStore.setState({ requests: {}, sending: {}, plans: {} });
	resetSwarmDaemon(h.daemon);
	h.navigate.mockReset();
	submitted.mockReset();
	h.workspaces = project([orchestrator()]);
	h.config = {};
	h.decisions = [];
	h.stagedFrom = {};
	h.filesPending = false;
	writeChatAttachments(draftScope, []);
	writeChatComposerText(draftScope, GOAL);
});

describe("where Start swarm is offered", () => {
	it.each([["with text in the box", GOAL], ["with an empty box", ""]])("is in the + menu %s", async (_name, text) => {
		writeChatComposerText(draftScope, text);
		const { user } = renderPage();

		await user.click(addButton());

		const row = await screen.findByRole("menuitem", { name: /^Start swarm/ });
		expect(row).toHaveTextContent("Review a goal and workers");
	});

	it.each([
		["the orchestrator is a terminal one", () => { h.workspaces = project([orchestrator({ mode: "tui" })]); }],
		["the project starts terminal orchestrators", () => { h.workspaces = project([]); h.config = { sessionInterface: "tui" }; }],
		["the service has no task route", () => { h.daemon.taskRefusal = { status: 404, code: "ROUTE_NOT_FOUND" }; }],
		["the service cannot read tasks", () => { h.daemon.taskRefusal = { status: 501, code: "NOT_IMPLEMENTED" }; }],
	])("is not offered when %s", async (_name, arrange) => {
		arrange();
		const { user } = renderPage();

		await settle();
		await user.click(addButton());

		expect(startRow()).not.toBeInTheDocument();
	});

	it("is not offered while the Goal field is open", async () => {
		const { user } = renderPage({ goalOpen: true });

		await settle();
		await user.click(addButton());

		expect(startRow()).not.toBeInTheDocument();
	});
});

describe("with nothing in the box", () => {
	beforeEach(() => writeChatComposerText(draftScope, ""));
	const goalBox = () => screen.getByRole("textbox", { name: "Goal" });

	it("asks for the goal first, with the cursor in it, then sends it", async () => {
		const { user } = renderPage();
		await openPlan(user);

		expect(goalBox()).toHaveFocus();
		expect(goalBox()).toHaveAttribute("placeholder", "What should the swarm do?");
		expect(screen.getByRole("button", { name: "Save" })).toBeDisabled();
		await user.type(goalBox(), "Add page numbers.");
		await press(user, "Save");
		await press(user, "Start swarm");

		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(sentText()).toBe("Add page numbers.");
	});

	it.each([
		["Cancel", (user: ReturnType<typeof userEvent.setup>) => press(user, "Cancel")],
		["Escape", (user: ReturnType<typeof userEvent.setup>) => user.keyboard("{Escape}")],
	])("closes on %s and returns to the + button", async (_name, leave) => {
		const { user } = renderPage();
		await openPlan(user);

		await leave(user);

		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		await waitFor(() => expect(addButton()).toHaveFocus());
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});
});

describe("planning a swarm", () => {
	// Submitting that form is the ordinary send: it would start a single worker too.
	it("opens the plan without sending the message box", async () => {
		const { user } = renderPage();

		await openPlan(user);

		expect(submitted).not.toHaveBeenCalled();
	});

	it.each([["an orchestrator runs", [orchestrator()]], ["none runs yet", []]])("is headed by the project's orchestrator when %s", async (_name, sessions) => {
		h.workspaces = project(sessions);
		const { user } = renderPage();

		const dialog = await openPlan(user);

		expect(dialog).toHaveAccessibleDescription("Reading list · Project orchestrator");
		expect(dialog).toHaveTextContent(GOAL);
		expect(dialog).toHaveTextContent("Workers (optional)");
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it("adds, edits and removes workers, then sends once with the ones left", async () => {
		const { user } = renderPage();
		const dialog = await openPlan(user);

		await addWorker(user, 1, "Lay out the page.");
		await addWorker(user, 2, "Check long titles.");
		await addWorker(user, 3, "Write the tests.");
		expect(dialog).toHaveTextContent("3 workers requested");
		expect(dialog).toHaveAccessibleDescription("Reading list · Project orchestrator");
		expect(dialog).not.toHaveTextContent(/assignment/i);

		await press(user, "Edit worker 1");
		expect(screen.getByText("What should this worker do?")).toBeVisible();
		await user.type(taskBox(1), " Use two columns.");
		await press(user, "Save");
		await press(user, "Edit worker 2");
		await press(user, "Remove");
		expect(dialog).toHaveTextContent("2 workers requested");
		await press(user, "Start swarm");

		await screen.findByRole("dialog", { name: "Swarm in progress" });
		expect(swarmSends(h.daemon)).toHaveLength(1);
		expect(sentText()).toBe(`${GOAL}\n\nRequested workers (you may change them):\n1. Codex: Lay out the page. Use two columns.\n2. Codex: Write the tests.`);
	});

	it("cannot add a worker without a task, and Escape closes that editor before the dialog", async () => {
		const { user } = renderPage();
		await openPlan(user);
		await press(user, "Add worker");

		// One button of that name: the form's own.
		expect(screen.getByRole("button", { name: "Add worker" })).toBeDisabled();
		expect(screen.queryByRole("button", { name: "Save" })).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Start swarm" })).not.toBeInTheDocument();
		await user.keyboard("{Escape}");

		expect(screen.getByRole("dialog", { name: "Plan swarm" })).toHaveTextContent("Workers (optional)");
		expect(screen.getByRole("button", { name: "Start swarm" })).toBeInTheDocument();
	});

	it("goes Back with the text and workers untouched, focus on the + button", async () => {
		const { user } = renderPage();
		await openPlan(user);
		await addWorker(user, 1, "Lay out the page.");

		await press(user, "Back");

		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		await waitFor(() => expect(addButton()).toHaveFocus());
		expect(readChatSessionDraft(draftScope).composer.text).toBe(GOAL);
		expect(await openPlan(user)).toHaveTextContent("Lay out the page.");
		expect(swarmSends(h.daemon)).toHaveLength(0);
	});

	it("returns to the + button on Escape", async () => {
		const { user } = renderPage();
		await openPlan(user);

		await user.keyboard("{Escape}");

		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		await waitFor(() => expect(addButton()).toHaveFocus());
	});

	it("holds Start swarm while a file is still being read into the box", async () => {
		h.filesPending = true;
		const { user } = renderPage();
		await openPlan(user);
		expect(screen.getByRole("button", { name: "Start swarm" })).toBeDisabled();

		h.filesPending = false;

		await waitFor(() => expect(screen.getByRole("button", { name: "Start swarm" })).toBeEnabled());
	});

	it("sends the goal as edited in the dialog and writes it back to the box", async () => {
		const { user } = renderPage();
		await openPlan(user);
		await press(user, "Edit goal");
		await user.type(screen.getByRole("textbox", { name: "Goal" }), " Keep it to one page.");
		await press(user, "Save");

		expect(readChatSessionDraft(draftScope).composer.text).toBe(`${GOAL} Keep it to one page.`);
		await press(user, "Start swarm");
		await waitFor(() => expect(swarmSends(h.daemon)).toHaveLength(1));
		expect(sentText()).toBe(`${GOAL} Keep it to one page.`);
	});

	it("keeps the plan and shows the reason when the start is refused", async () => {
		h.daemon.spawnFails = true;
		const { user } = renderPage();
		await openPlan(user);
		await addWorker(user, 1, "Lay out the page.");

		await press(user, "Start swarm");

		expect(await screen.findByRole("alert")).toHaveTextContent("Sign in to the agent first");
		expect(screen.getByRole("dialog", { name: "Plan swarm" })).toHaveTextContent("Lay out the page.");
		expect(readChatSessionDraft(draftScope).composer.text).toBe(GOAL);
	});
});

describe("after Start swarm", () => {
	it("shows the request as sending, with one send for one press", async () => {
		h.daemon.send = "hold";
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		const dialog = await screen.findByRole("dialog", { name: "Sending request..." });
		expect(dialog).toHaveTextContent("Reading list · Project orchestrator");
		expect(dialog).toHaveTextContent("Waiting for the orchestrator to confirm receipt.");
		await within(dialog).findByRole("button", { name: "Close" });
		await waitFor(() => expect(h.daemon.answer).toBeDefined());
		await act(async () => { h.daemon.answer!(); });
		await screen.findByRole("dialog", { name: "Swarm in progress" });
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("shows the workers the task names and opens a worker's chat", async () => {
		h.workspaces = project([orchestrator(), session("w1", { title: "Page layout", goal: "Lay out the printed page.\nThen test it." }), session("other", { title: "Unrelated" })]);
		h.daemon.task = { status: "running", reason: "", sessionIds: ["orch-1", "w1"] };
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		const dialog = await screen.findByRole("dialog", { name: "Swarm in progress" });
		await within(dialog).findByText("1 working");
		const row = within(dialog).getByRole("button", { name: /Page layout/ });
		expect(row).toHaveTextContent("Codex");
		expect(row).toHaveTextContent("Lay out the printed page.");
		expect(row).not.toHaveTextContent("Then test it.");
		expect(dialog).not.toHaveTextContent("Unrelated");
		await user.click(row);
		expect(h.navigate).toHaveBeenCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "w1" }) }));
	});

	it("opens the orchestrator and Fleet from the progress view", async () => {
		h.workspaces = project([orchestrator(), session("w1")]);
		h.daemon.task = { status: "running", reason: "", sessionIds: ["orch-1", "w1"] };
		const { user } = renderPage();
		await startSwarmFromPlan(user);
		await screen.findByRole("dialog", { name: "Swarm in progress" });

		await press(user, "View in Fleet");
		expect(h.navigate).toHaveBeenLastCalledWith({ to: "/fleet" });
		await press(user, "View swarm");
		await press(user, "Open orchestrator");
		expect(h.navigate).toHaveBeenLastCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: "orch-1" }) }));
	});

	it("says when one worker could not start", async () => {
		h.workspaces = project([orchestrator(), session("w1"), session("w2", { provisionState: "failed" })]);
		h.daemon.task = { status: "running", reason: "", sessionIds: ["orch-1", "w1", "w2"] };
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		expect(await screen.findByRole("dialog", { name: "Swarm partially started" })).toHaveTextContent("One worker could not start");
	});

	const twoWorkers = () => {
		h.workspaces = project([orchestrator(), session("w1", { title: "Page layout" }), session("w2", { title: "Print check" })]);
		h.daemon.task = { status: "failed", reason: "worker w1 failed: the agent stopped", sessionIds: ["orch-1", "w1", "w2"] };
	};

	const workerReads = () => h.daemon.calls.filter((call) => call.path.endsWith("/task") && call.sessionId?.startsWith("w"));

	// One line, from the swarm's own reply: the route names the first failed worker of the current attempt.
	it.each([
		["a chat worker", "chat"],
		["a terminal worker", "tui"],
	] as const)("says why %s failed, with no read of its own", async (_name, mode) => {
		twoWorkers();
		h.workspaces = project([orchestrator(), session("w1", { title: "Page layout", mode }), session("w2", { title: "Print check" })]);
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		const dialog = await screen.findByRole("dialog", { name: "Project orchestrator answered" });
		expect(await within(dialog).findByText("Page layout: the agent stopped")).toBeInTheDocument();
		expect(dialog).not.toHaveTextContent("worker w1");
		expect(dialog).not.toHaveTextContent("Print check:");
		expect(workerReads()).toEqual([]);
	});

	// A retried orchestrator turn keeps the earlier attempt's workers in the list.
	it("shows only the current reason after a retried turn", async () => {
		twoWorkers();
		h.daemon.task = { status: "failed", reason: "worker w2 failed: out of usage", sessionIds: ["orch-1", "w1", "w2"] };
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		const dialog = await screen.findByRole("dialog", { name: "Project orchestrator answered" });
		expect(await within(dialog).findByText("Print check: out of usage")).toBeInTheDocument();
		expect(dialog).not.toHaveTextContent("Page layout:");
	});

	// The task reply and the session list refresh on their own; the reason does not wait for the list.
	it("shows the reason before the failed worker is listed here", async () => {
		h.daemon.task = { status: "failed", reason: "worker w1 failed: the agent stopped", sessionIds: ["orch-1", "w1"] };
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		const dialog = await screen.findByRole("dialog", { name: "Project orchestrator answered" });
		expect(await within(dialog).findByText("the agent stopped")).toBeInTheDocument();
		expect(dialog).not.toHaveTextContent("w1");
	});

	it("adds nothing when the route gives no reason", async () => {
		twoWorkers();
		h.daemon.task = { status: "failed", reason: "worker w1 failed: ", sessionIds: ["orch-1", "w1", "w2"] };
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		const dialog = await screen.findByRole("dialog", { name: "Project orchestrator answered" });
		await within(dialog).findByRole("button", { name: /Page layout/ });
		expect(dialog).not.toHaveTextContent("Page layout:");
	});

	it("asks for the decision a worker is waiting on", async () => {
		h.workspaces = project([orchestrator(), session("w1", { title: "Page layout" })]);
		h.daemon.task = { status: "needs_input", reason: "", sessionIds: ["orch-1", "w1"] };
		h.decisions = [{ sourceHostId: "local", call: { id: "call-7", ownerSessionId: "w1", title: "Which paper size?", urgency: "blocking", state: "needs_you" } }];
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		const dialog = await screen.findByRole("dialog", { name: "Waiting for your decision" });
		expect(dialog).toHaveTextContent("Page layout asks: Which paper size?");
		// Waiting on the person is the amber question mark, not the clock of a request still out.
		const line = within(dialog).getByText("Page layout asks: Which paper size?").parentElement!;
		expect(line.querySelector("svg")).toHaveClass("icon-question-mark", "text-status-in-review");
		await press(user, "Open decision");
		expect(h.navigate).toHaveBeenCalledWith({ to: "/decisions", search: { call: "call-7" } });
	});

	it.each([
		["Project orchestrator answered", { status: "done", reason: "", sessionIds: ["orch-1"] }],
		["The orchestrator’s turn failed", { status: "failed", reason: "the agent's turn failed", sessionIds: ["orch-1"] }],
	])("is titled %s from the task route", async (title, task) => {
		h.daemon.task = task;
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		const dialog = await screen.findByRole("dialog", { name: title });
		if (task.reason) expect(dialog).toHaveTextContent(task.reason);
	});

	it("asks whether the swarm started after a lost reply, and checking sends nothing more", async () => {
		h.daemon.send = "lose-reply";
		const { user } = renderPage();
		await startSwarmFromPlan(user);
		const dialog = await screen.findByRole("dialog", { name: "Did the swarm start?" });
		expect(dialog).toHaveTextContent("No reply yet. Check before starting another swarm.");

		await press(user, "Check status");

		await screen.findByRole("dialog", { name: "Swarm in progress" });
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it("drops a request the orchestrator never got only after saying so, keeping text and workers", async () => {
		h.daemon.send = "lose-request";
		const { user } = renderPage();
		await openPlan(user);
		await addWorker(user, 1, "Lay out the page.");
		await press(user, "Start swarm");
		await screen.findByRole("dialog", { name: "Did the swarm start?" });
		await press(user, "Close");
		expect(screen.getByRole("heading", { name: "Swarm request" })).toBeInTheDocument();
		expect(screen.getByText("tray proj-1")).toBeInTheDocument();

		await press(user, "View request");
		await press(user, "Check status");
		expect(await screen.findByText("The orchestrator did not get this request.")).toBeInTheDocument();
		await press(user, "Close");

		expect(screen.queryByRole("heading", { name: "Swarm request" })).not.toBeInTheDocument();
		expect(readChatSessionDraft(draftScope).composer.text).toBe(GOAL);
		expect(await openPlan(user)).toHaveTextContent("Lay out the page.");
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	const CANNOT_TELL = "Could not tell whether it arrived. Look in the orchestrator’s chat.";
	const ended = () => orchestrator({ isTerminated: true, status: "terminated" });

	/** Start swarm whose message never arrives, then a Check status after `arrange`. */
	async function checkALostRequest(arrange: () => void) {
		h.daemon.send = "lose-request";
		const { user } = renderPage();
		await openPlan(user);
		await addWorker(user, 1, "Lay out the page.");
		await press(user, "Start swarm");
		await screen.findByRole("dialog", { name: "Did the swarm start?" });
		expect(screen.queryByRole("button", { name: "Discard request" })).not.toBeInTheDocument();
		arrange();
		await press(user, "Check status");
		return user;
	}

	it.each([
		["its orchestrator ended and none runs", () => {
			h.daemon.terminated = ["orch-1"];
			h.workspaces = project([ended()]);
		}],
		["the chat is too busy to read back to the press", () => {
			h.daemon.endless = true;
			h.daemon.chats["orch-1"] = [{ clientMessageId: "other", createdAt: new Date().toISOString() }];
		}],
	])("says it cannot tell when %s, and Discard request gives the box back", async (_name, arrange) => {
		const user = await checkALostRequest(arrange);
		expect(await screen.findByText(CANNOT_TELL)).toBeInTheDocument();
		// Close keeps the request.
		await press(user, "Close");
		await press(user, "View request");
		expect(screen.getByText(CANNOT_TELL)).toBeInTheDocument();

		await press(user, "Discard request");

		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		expect(screen.queryByRole("heading", { name: "Swarm request" })).not.toBeInTheDocument();
		expect(readChatSessionDraft(draftScope).composer.text).toBe(GOAL);
		expect(await openPlan(user)).toHaveTextContent("Lay out the page.");
		expect(swarmSends(h.daemon)).toHaveLength(1);
	});

	it.each([
		["the one it was sent to, though ended", () => [ended()], "orch-1"],
		["the current one when that one is gone", () => [session("orch-2", { kind: "orchestrator", status: "idle" })], "orch-2"],
	])("offers to open %s after a check that cannot tell", async (_name, sessions, opened) => {
		const user = await checkALostRequest(() => {
			h.daemon.unreadable = ["chat:orch-1"];
			h.workspaces = project(sessions());
		});
		await screen.findByText(CANNOT_TELL);

		await press(user, "Open orchestrator");

		expect(h.navigate).toHaveBeenLastCalledWith(expect.objectContaining({ params: expect.objectContaining({ sessionId: opened }) }));
	});

	it("offers no orchestrator to open when there is none", async () => {
		await checkALostRequest(() => {
			h.daemon.unreadable = ["chat:orch-1"];
			h.workspaces = project([]);
		});

		await screen.findByText(CANNOT_TELL);

		expect(screen.queryByRole("button", { name: "Open orchestrator" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Discard request" })).toBeInTheDocument();
	});

	it("comes back with the request after a restart and sends nothing", async () => {
		useSwarmStore.setState({
			requests: { "local:proj-1": { projectId: "proj-1", orchestratorId: "orch-1", clientMessageId: "ao-task-1", text: GOAL, goal: GOAL, draftText: GOAL, workers: [], paths: [], createdAt: new Date().toISOString() } },
		});
		renderPage();

		expect(screen.getByRole("heading", { name: "Swarm request" })).toBeInTheDocument();
		expect(screen.getByText("Did the swarm start?")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "View request" })).toBeInTheDocument();
		expect(h.daemon.calls).toHaveLength(0);
	});

	it("clears the sent text once confirmed and leaves the card behind on the next visit", async () => {
		const page = renderPage();
		await startSwarmFromPlan(page.user);
		await screen.findByRole("dialog", { name: "Swarm in progress" });
		await press(page.user, "Close");
		expect(screen.getByRole("button", { name: "View swarm" })).toBeInTheDocument();
		expect(readChatSessionDraft(draftScope).composer.text).toBe("");

		page.visitAgain();

		await waitFor(() => expect(screen.queryByRole("heading", { name: "Swarm request" })).not.toBeInTheDocument());
		fireEvent.keyDown(document.body, { key: "Escape" });
		expect(useSwarmStore.getState().requests["local:proj-1"]).toBeUndefined();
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

		await startSwarmFromPlan(user);

		await waitFor(() => expect(staged()).toEqual([{ mimeType: "text/markdown", data: btoa("# Notes") }]));
	});

	it("uploads a large file instead of putting it in the request", async () => {
		const size = 10 * 1024 * 1024 + 1;
		const uploaded = stagedOnTheService("trace.bin", "application/octet-stream", "x".repeat(size));
		const { user } = renderPage();

		await startSwarmFromPlan(user);

		await waitFor(() => expect(staged()).toEqual([{ mimeType: "application/octet-stream", uploadId: "upload-1" }]));
		expect(uploaded).toEqual([size]);
	});
});
