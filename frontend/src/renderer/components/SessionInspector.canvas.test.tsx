import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import { Activity } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { conversationQueryKey } from "../hooks/useConversation";
import { type CanvasFrame, sessionCanvasQueryKey } from "../hooks/useSessionCanvas";
import { settingsQueryKey } from "../hooks/useSettings";
import { panelTabId } from "../lib/dock-panels";
import { heldForNarrowChat } from "../lib/held-agent-view";
import { deactivatePRTab, isPRTabInFront, isPRTabOpen, openPRTab, resetPRTabs } from "../lib/pr-tabs";
import { useUiStore } from "../stores/ui-store";
import type { WorkspaceSession } from "../types/workspace";
import { SessionInspector } from "./SessionInspector";
import { TooltipProvider } from "./ui/tooltip";

const { getMock } = vi.hoisted(() => ({ getMock: vi.fn() }));

vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn() }));
vi.mock("../lib/api-client", () => ({
	apiClient: { GET: getMock, PATCH: vi.fn(), POST: vi.fn(), PUT: vi.fn() },
	getApiBaseUrl: () => "http://127.0.0.1:3001",
	reportingFetch: async () => Response.json({}),
	hasTrustedApiBaseUrl: () => false,
	subscribeApiBaseUrl: () => () => {},
	apiErrorCode: () => undefined,
	apiErrorMessage: (_error: unknown, fallback = "Request failed") => fallback,
}));
vi.mock("./SessionCanvasView", () => ({
	SessionCanvasView: ({ canvas }: { canvas?: { frames: CanvasFrame[] } }) => <div data-testid="canvas">{canvas?.frames.map((frame) => frame.title).join(", ")}</div>,
}));

const worker = (id: string): WorkspaceSession => ({
	id,
	workspaceId: "ws-1",
	workspaceName: "lantern-kite",
	title: "Draw the upload page",
	provider: "claude-code",
	kind: "worker",
	branch: "feat/upload",
	status: "working",
	updatedAt: "2026-06-15T00:00:00Z",
	prs: [],
	artifactFiles: [{ id: "a1", kind: "file", name: "times.csv", path: "times.csv", size: 1, updatedAt: "2026-06-15T00:00:00Z", registered: true }],
});

const frame = (id: string): CanvasFrame => ({ id, title: id, revision: 1, updatedAt: new Date().toISOString(), x: 0, y: 0, width: 390, height: 844 });

/** What the service answers a canvas read with, by session. */
const boards = new Map<string, { revision: number; frames: CanvasFrame[] } | "failing">();
const originalWidth = window.innerWidth;
let client: QueryClient;

const panel = (id = "sess-1") => useUiStore.getState().inspectorSessions[id];
/** Whether the panel button would show its dot: something an agent opened waits in the closed panel. */
const waits = (id = "sess-1") => Boolean(panel(id)?.agentViewsWaiting) && !panel(id)?.isOpen;
const openPanel = () => act(() => useUiStore.getState().setInspectorOpen("sess-1", true));
const closePanel = () => act(() => useUiStore.getState().setInspectorOpen("sess-1", false));

function Host({ id }: { id: string }) {
	const state = useUiStore((ui) => ui.inspectorSessions[id]);
	return (
		<QueryClientProvider client={client}>
			<TooltipProvider>
				<SessionInspector
					isInspectorVisible={state?.isOpen ?? false}
					onViewChange={(view) => useUiStore.getState().setInspectorView(id, view)}
					session={worker(id)}
					view={state?.view ?? "summary"}
				/>
			</TooltipProvider>
		</QueryClientProvider>
	);
}

/** Lets a read that landed, or that a change asked for, reach the inspector. */
const settle = () => new Promise((resolve) => setTimeout(resolve, 0));

/** The canvas changed: the inspector reads it again, as its live stream asks it to. */
async function readBoard(board: Parameters<typeof boards.set>[1], id = "sess-1") {
	boards.set(id, board);
	await act(async () => {
		await client.invalidateQueries({ queryKey: sessionCanvasQueryKey(id) });
		await settle();
	});
}

/** The chat reports the agent's canvas call as running, or its turn as over. */
async function setDrawing(drawing: boolean, id = "sess-1") {
	const at = new Date().toISOString();
	await act(async () => {
		client.setQueryData(conversationQueryKey(id, undefined), {
			pageParams: [undefined],
			pages: [{
				turns: [{ id: "turn-1", state: drawing ? "running" : "completed" }],
				items: [{ kind: "activity", id: "call-1", turnId: "turn-1", sequence: 1, revision: 1, activityKind: "mcp_tool", status: "running", summary: "mcp__ao__canvas_put_frames", detail: { providerToolName: "mcp__ao__canvas_put_frames" }, createdAt: at }],
			}],
		});
		await settle();
	});
}

async function openChat(width: number) {
	window.innerWidth = width;
	const view = render(<Host id="sess-1" />);
	await waitFor(() => expect(client.getQueryData(sessionCanvasQueryKey("sess-1"))).toBeDefined());
	await act(settle);
	return view;
}

beforeEach(() => {
	vi.stubGlobal("IntersectionObserver", class {
		observe() {}
		unobserve() {}
		disconnect() {}
	});
	client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } } });
	client.setQueryData(settingsQueryKey, { canvas: true });
	boards.clear();
	resetPRTabs();
	useUiStore.setState({ developerMode: true, inspectorSessions: {} });
	getMock.mockImplementation(async (path: string, options?: { params: { path: { sessionId: string } } }) => {
		if (path !== "/api/v1/sessions/{sessionId}/canvas") return { data: undefined };
		const board = boards.get(options!.params.path.sessionId) ?? { revision: 0, frames: [] };
		return board === "failing" ? { error: { message: "unavailable" } } : { data: { ...board, comments: [] } };
	});
});

afterEach(() => {
	window.innerWidth = originalWidth;
	client.clear();
	vi.unstubAllGlobals();
});

const starts: [string, () => Promise<void>][] = [
	["lands its first frame", () => readBoard({ revision: 1, frames: [frame("Upload")] })],
	["starts drawing", () => setDrawing(true)],
];

describe("an agent's first Canvas frame", () => {
	it.each(starts)("waits in a closed panel on a phone-width screen when the agent %s", async (_, draw) => {
		await openChat(390);
		expect(waits()).toBe(false);
		await draw();
		expect(panel()).toMatchObject({ isOpen: false, canvasUnseen: true });
		expect(waits()).toBe(true);

		openPanel();
		expect(panel()).toMatchObject({ isOpen: true, view: "canvas", canvasUnseen: false });
		expect(screen.getByTestId("canvas")).toBeInTheDocument();
		closePanel();
		expect(waits()).toBe(false);
	});

	it.each(starts)("opens the panel on a wide screen when the agent %s", async (_, draw) => {
		await openChat(1280);
		await draw();
		expect(panel()).toMatchObject({ isOpen: true, view: "canvas" });
		expect(panel()?.agentViewsWaiting).toBeUndefined();
	});

	it.each(starts)("switches a panel already open on a phone-width screen when the agent %s", async (_, draw) => {
		await openChat(390);
		openPanel();
		await draw();
		expect(panel()).toMatchObject({ isOpen: true, view: "canvas" });
	});

	it("opens at once on a phone-width screen when the person asks for it", async () => {
		boards.set("sess-1", { revision: 1, frames: [{ ...frame("Old"), updatedAt: "2020-01-01T00:00:00Z" }] });
		await openChat(390);
		act(() => useUiStore.getState().openInspectorTab("sess-1", "canvas"));
		openPanel();
		expect(screen.getByTestId("canvas")).toHaveTextContent("Old");
	});

	it("stops waiting when the agent's run ends without a frame, and leaves the panel as it was", async () => {
		await openChat(390);
		act(() => useUiStore.getState().setInspectorView("sess-1", "files"));
		const before = panel();
		await setDrawing(true);
		expect(panel()?.view).toBe("canvas");
		await setDrawing(false);
		await waitFor(() => expect(waits()).toBe(false));
		expect(panel()).toMatchObject({ isOpen: false, view: "files", openTabs: before!.openTabs, canvasUnseen: false });
	});

	it("stops waiting when the agent removes every frame, and waits again for the next one", async () => {
		await openChat(390);
		await readBoard({ revision: 2, frames: [frame("Upload"), frame("Done")] });
		await readBoard({ revision: 3, frames: [frame("Done")] });
		expect(waits()).toBe(true);
		await readBoard({ revision: 4, frames: [] });
		expect(waits()).toBe(false);
		expect(panel()?.view).toBe("summary");

		await readBoard({ revision: 5, frames: [frame("Again")] });
		expect(waits()).toBe(true);
	});

	it("waits for a frame that lands after a drawing that came to nothing", async () => {
		await openChat(390);
		await setDrawing(true);
		await setDrawing(false);
		await waitFor(() => expect(waits()).toBe(false));
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		expect(waits()).toBe(true);
	});

	it("keeps waiting for a frame the chat reports done before the canvas has it", async () => {
		await openChat(390);
		await setDrawing(true);
		// Every change from here on, so a gap in the wait would show.
		const gaps: boolean[] = [];
		const stop = useUiStore.subscribe(() => gaps.push(waits()));
		boards.set("sess-1", { revision: 1, frames: [frame("Upload")] });
		await setDrawing(false);
		await waitFor(() => expect(client.getQueryData(sessionCanvasQueryKey("sess-1"))).toMatchObject({ revision: 1 }));
		stop();
		expect(gaps).not.toContain(false);
		expect(waits()).toBe(true);
	});

	it("does not take a failed read for a canvas the agent cleared", async () => {
		await openChat(390);
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		await readBoard("failing");
		expect(waits()).toBe(true);
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		expect(waits()).toBe(true);
	});

	it("keeps the dot of a drawing that ended while the canvas cannot be read, until a read shows nothing came", async () => {
		await openChat(390);
		await setDrawing(true);
		boards.set("sess-1", "failing");
		await setDrawing(false);
		expect(waits()).toBe(true);
		await readBoard({ revision: 0, frames: [] });
		await waitFor(() => expect(waits()).toBe(false));
	});

	it.each([
		["a session's page, which shows the next session in place", (id: string) => <Host id={id} />],
		["an orchestrator's page, kept hidden meanwhile", (id: string) => ["sess-1", "sess-2"].map((each) => <Activity key={each} mode={each === id ? "visible" : "hidden"}><Host id={each} /></Activity>)],
	])("keeps what waits through a visit elsewhere, also where its frame landed meanwhile, on %s", async (_, page) => {
		window.innerWidth = 390;
		const view = render(page("sess-1"));
		await waitFor(() => expect(client.getQueryData(sessionCanvasQueryKey("sess-1"))).toBeDefined());
		await act(settle);
		await setDrawing(true);
		expect(waits()).toBe(true);
		view.rerender(page("sess-2"));
		await setDrawing(false);
		boards.set("sess-1", { revision: 1, frames: [frame("Upload")] });

		// The copy kept from before still has no frame.
		const gaps: boolean[] = [];
		const stop = useUiStore.subscribe(() => gaps.push(waits()));
		view.rerender(page("sess-1"));
		await waitFor(() => expect(client.getQueryData(sessionCanvasQueryKey("sess-1"))).toMatchObject({ revision: 1 }));
		stop();
		expect(gaps).not.toContain(false);
		expect(waits()).toBe(true);
		expect(waits("sess-2")).toBe(false);
	});

	it("stops waiting on a return to a session whose frames were removed meanwhile", async () => {
		const view = await openChat(390);
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		view.rerender(<Host id="sess-2" />);
		view.rerender(<Host id="sess-1" />);
		expect(waits()).toBe(true);
		await readBoard({ revision: 2, frames: [] });
		expect(waits()).toBe(false);
	});

	it("does not open the panel when its frame lands after the window widened", async () => {
		await openChat(390);
		await setDrawing(true);
		window.innerWidth = 1280;
		act(() => void window.dispatchEvent(new Event("resize")));
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		expect(waits()).toBe(true);
		openPanel();
		expect(panel()?.view).toBe("canvas");
	});

	it("falls back to what waited before it when the agent clears the canvas", async () => {
		await openChat(390);
		act(() => useUiStore.getState().holdAgentView("sess-1", "artifacts", ["a1"]));
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		await readBoard({ revision: 2, frames: [] });
		expect(waits()).toBe(true);
		openPanel();
		expect(panel()?.view).toBe("artifacts");
	});

	it("stays behind something newer, and leaves that in front when it is cleared", async () => {
		await openChat(390);
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		act(() => useUiStore.getState().holdAgentView("sess-1", "artifacts", ["a1"]));
		await readBoard({ revision: 2, frames: [] });
		expect(waits()).toBe(true);
		expect(panel()).toMatchObject({ view: "artifacts", canvasUnseen: false });
	});

	it("stops waiting when Canvas is turned off", async () => {
		await openChat(390);
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		await act(async () => {
			client.setQueryData(settingsQueryKey, { canvas: false });
			await settle();
		});
		expect(waits()).toBe(false);
	});

	it("comes back from a tab behind the chat into the closed panel, not over the chat", async () => {
		await openChat(390);
		act(() => {
			openPRTab("sess-1", panelTabId("canvas"));
			deactivatePRTab("sess-1");
		});
		await readBoard({ revision: 1, frames: [frame("Upload")] });
		expect(isPRTabOpen("sess-1", panelTabId("canvas"))).toBe(false);
		expect(waits()).toBe(true);
	});
});

// The inspector brings a docked tab forward when its view is asked for, which here would cover the chat.
it("keeps Artifacts from coming over the chat for a new file when it is a tab behind it", async () => {
	await openChat(390);
	act(() => {
		openPRTab("sess-1", panelTabId("artifacts"));
		deactivatePRTab("sess-1");
	});
	act(() => void heldForNarrowChat("sess-1", "artifacts", ["a2"]));
	expect(isPRTabInFront("sess-1", panelTabId("artifacts"))).toBe(false);
	expect(isPRTabOpen("sess-1", panelTabId("artifacts"))).toBe(false);
	expect(waits()).toBe(true);
});
