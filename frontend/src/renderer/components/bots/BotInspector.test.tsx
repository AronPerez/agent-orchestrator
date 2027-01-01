import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ObservedBrowserAgentActivity } from "../../hooks/useBrowserView";
import { Activity, useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InspectorView } from "../../stores/ui-store";
import type { WorkspaceSession } from "../../types/workspace";
import type { BotOps, BotView } from "./bot-ops";

/** The home session's browser view: its id is empty until the view is found, and its page can outlive the preview. */
const browser = vi.hoisted(() => ({ viewId: "browser:home-1", url: "", agentBrowserActive: false, agentBrowserActivity: null as ObservedBrowserAgentActivity | null }));

vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn() }));
vi.mock("../../hooks/useCloudCp", () => ({ useCloudCp: () => ({ ready: false }) }));
vi.mock("../../hooks/useBrowserView", () => ({
	useBrowserView: () => ({ viewId: browser.viewId, navState: { viewId: browser.viewId, url: browser.url }, openLink: vi.fn(), agentBrowserActive: browser.agentBrowserActive, agentBrowserActivity: browser.agentBrowserActivity }),
}));
vi.mock("../BrowserPanel", () => ({ useBrowserAnnotationQueue: () => ({}) }));
vi.mock("../SessionInspector", async (importOriginal) => ({
	...(await importOriginal<typeof import("../SessionInspector")>()),
	SessionInspector: ({ view }: { view?: string }) => <div data-testid="inspector" data-view={view ?? ""} />,
}));

import { useUiStore } from "../../stores/ui-store";
import { BotOpsProvider } from "./bot-ops";
import { useBotInspector } from "./BotInspector";

const bot: BotView = { id: "p1", name: "Lantern lead", color: "teal", homeSessionId: "home-1", repos: [], orchestrator: true };
const ops = { sessions: { data: [], isLoading: false, failed: false } } as unknown as BotOps;
const home = (preview: Partial<WorkspaceSession> = {}): WorkspaceSession => ({
	id: "home-1",
	workspaceId: "ws-1",
	workspaceName: "lantern-kite",
	title: "Lantern lead",
	provider: "claude-code",
	kind: "orchestrator",
	branch: "main",
	status: "working",
	updatedAt: "2026-06-15T00:00:00Z",
	prs: [],
	...preview,
});
const previewed = (revision: number) => home({ previewUrl: "http://localhost:5173/", previewRevision: revision });

const originalWidth = window.innerWidth;
const panel = () => useUiStore.getState().inspectorSessions["home-1"];
const waits = () => Boolean(panel()?.agentViewsWaiting);
let page: { open: boolean; setOpen: (open: boolean) => void };

/** The page keeps whether its panel is open, as the route does. */
function Page({ session, startOpen, hostId }: { session: WorkspaceSession; startOpen: boolean; hostId?: string }) {
	const [open, setOpen] = useState(startOpen);
	const splitRef = useRef<HTMLDivElement>(null);
	page = { open, setOpen };
	const inspector = useBotInspector({ bot, home: session, hostId, panelOpen: open, onPanelOpenChange: setOpen, setupActive: false, settledClosed: false, splitRef });
	return <div ref={splitRef} data-testid="panel-open" data-open={String(open)}>
		{inspector.enabled ? inspector.chat.browserHandoff : null}
		{inspector.enabled ? inspector.rail : null}
		<button type="button" onClick={() => setOpen(false)}>close panel</button>
		<button type="button" onClick={() => setOpen(true)}>open panel</button>
	</div>;
}

function openPage(width: number, { startOpen = false, session = home(), hostId }: { startOpen?: boolean; session?: WorkspaceSession; hostId?: string } = {}) {
	window.innerWidth = width;
	const client = new QueryClient();
	const tree = (next: WorkspaceSession, visible = true) => (
		<QueryClientProvider client={client}>
			<BotOpsProvider ops={ops}>
				<Activity mode={visible ? "visible" : "hidden"}>
					<Page session={next} startOpen={startOpen} hostId={hostId} />
				</Activity>
			</BotOpsProvider>
		</QueryClientProvider>
	);
	const view = render(tree(session));
	return { ...view, show: (next: WorkspaceSession, visible?: boolean) => view.rerender(tree(next, visible)), leave: view.unmount };
}
const setPanelOpen = (open: boolean) => act(() => page.setOpen(open));

beforeEach(() => {
	browser.viewId = "browser:home-1";
	browser.url = "";
	browser.agentBrowserActive = false;
	browser.agentBrowserActivity = null;
	window.localStorage.removeItem("ao.inspector.tabs");
	useUiStore.setState({ inspectorSessions: {} });
});
afterEach(() => {
	window.innerWidth = originalWidth;
	vi.restoreAllMocks();
});

describe("a web preview from the orchestrator on its own page", () => {
	it("waits in a closed panel on a phone-width screen, and the panel opens on it", () => {
		const { show } = openPage(390);
		show(previewed(1));
		expect(page.open).toBe(false);
		expect(waits()).toBe(true);

		setPanelOpen(true);
		expect(panel()?.view).toBe("browser");
		expect(waits()).toBe(false);
		setPanelOpen(false);
		expect(waits()).toBe(false);
	});

	it("opens beside the chat on a wide screen", () => {
		const { show } = openPage(1280);
		show(previewed(1));
		expect(page.open).toBe(true);
		expect(panel()?.view).toBe("browser");
		expect(waits()).toBe(false);
	});

	it.each([390, 1280])("switches a panel that is already open at %i px", (width) => {
		const { show } = openPage(width, { startOpen: true });
		show(previewed(1));
		expect(page.open).toBe(true);
		expect(panel()?.view).toBe("browser");
		expect(waits()).toBe(false);
	});

	it("does not wait when it was there before the page opened", () => {
		openPage(390, { session: previewed(1) });
		expect(waits()).toBe(false);
	});

	it("no longer waits once the agent clears it, and the panel opens as it was left", () => {
		const { show } = openPage(390);
		act(() => useUiStore.getState().setInspectorView("home-1", "files"));
		const before = panel()?.openTabs;
		show(previewed(1));
		browser.url = "http://localhost:5173/";
		show(previewed(1));
		// The preview goes first; its page leaves the browser a moment later.
		show(home({ previewRevision: 2 }));
		expect(waits()).toBe(true);
		browser.url = "";
		show(home({ previewRevision: 2 }));
		expect(waits()).toBe(false);
		expect(panel()?.view).toBe("files");
		expect(panel()?.openTabs).toEqual(before);

		show(previewed(3));
		expect(waits()).toBe(true);
		expect(page.open).toBe(false);
	});

	it("leaves what else waits when the agent clears it", () => {
		const { show } = openPage(390);
		act(() => useUiStore.getState().holdAgentView("home-1", "canvas"));
		show(previewed(1));
		expect(panel()?.agentViewsWaiting?.views).toEqual<InspectorView[]>(["canvas", "browser"]);
		show(home({ previewRevision: 2 }));
		expect(panel()?.agentViewsWaiting?.views).toEqual<InspectorView[]>(["canvas"]);
		setPanelOpen(true);
		expect(panel()?.view).toBe("canvas");
	});

	it("still waits after a visit to another page, also before its browser is found again", () => {
		const first = openPage(390);
		first.show(previewed(1));
		first.show(previewed(1), false);
		first.show(previewed(1));
		expect(waits()).toBe(true);
		first.leave();

		browser.viewId = "";
		const second = openPage(390, { session: home({ previewRevision: 2 }) });
		expect(waits()).toBe(true);
		browser.viewId = "browser:home-1";
		second.show(home({ previewRevision: 2 }));
		expect(waits()).toBe(false);
	});

	it("does not open the panel when the window gets wider", () => {
		const { show } = openPage(390);
		show(previewed(1));
		window.innerWidth = 1280;
		act(() => void window.dispatchEvent(new Event("resize")));
		show(previewed(1));
		expect(page.open).toBe(false);
		expect(waits()).toBe(true);
	});
});

function renderHarness(home: WorkspaceSession, opts?: { hostId?: string; initialOpen?: boolean }) {
	const view = openPage(1280, { session: home, hostId: opts?.hostId, startOpen: opts?.initialOpen });
	return { ...view, rerenderHome: view.show };
}

describe("useBotInspector browser_run integration", () => {
	beforeEach(() => {
		browser.viewId = "browser:bot-home-1";
		browser.agentBrowserActive = false;
		browser.agentBrowserActivity = null;
		useUiStore.setState({ inspectorSessions: {} });
	});

	afterEach(() => {
		vi.restoreAllMocks();
	});

	it("reveals Browser once per user message for browser_run, badges follow-up runs while closed, and clears unseen when reopened", async () => {
		const home = { id: "bot-home-1", kind: "orchestrator", mode: "chat", lastUserMessageAt: "2026-12-30T10:00:00Z" } as WorkspaceSession;
		const { rerenderHome } = renderHarness(home);

		const run = (commandId: string, nextHome = home, opts?: { active?: boolean; phase?: "started" | "finished" }) => {
			const active = opts?.active ?? true;
			browser.agentBrowserActive = active;
			browser.agentBrowserActivity = {
				viewId: browser.viewId,
				active,
				action: "run",
				phase: opts?.phase ?? "started",
				commandId,
				startObserved: true,
			};
			rerenderHome(nextHome);
		};

		run("bot-run-1");
		expect(screen.getByTestId("panel-open")).toHaveAttribute("data-open", "true");
		expect(screen.getByTestId("inspector")).toHaveAttribute("data-view", "browser");

		await userEvent.click(screen.getByRole("button", { name: "close panel" }));
		expect(screen.getByTestId("panel-open")).toHaveAttribute("data-open", "false");

		run("bot-run-2");
		expect(screen.getByTestId("panel-open")).toHaveAttribute("data-open", "false");
		expect(useUiStore.getState().inspectorSessions["bot-home-1"]?.browserUnseen).toBe(true);

		await userEvent.click(screen.getByRole("button", { name: "open panel" }));
		expect(useUiStore.getState().inspectorSessions["bot-home-1"]?.browserUnseen).toBe(false);

		await userEvent.click(screen.getByRole("button", { name: "close panel" }));
		run("bot-run-2b", home, { active: false, phase: "finished" });
		expect(screen.getByTestId("panel-open")).toHaveAttribute("data-open", "false");
		expect(useUiStore.getState().inspectorSessions["bot-home-1"]?.browserUnseen).toBe(true);

		await userEvent.click(screen.getByRole("button", { name: "open panel" }));
		expect(useUiStore.getState().inspectorSessions["bot-home-1"]?.browserUnseen).toBe(false);

		await userEvent.click(screen.getByRole("button", { name: "close panel" }));
		expect(useUiStore.getState().inspectorSessions["bot-home-1"]?.browserUnseen).toBe(false);

		run("bot-run-3", { ...home, lastUserMessageAt: "2026-12-30T10:01:00Z" });
		expect(screen.getByTestId("panel-open")).toHaveAttribute("data-open", "true");
	});

	it("surfaces ComposerBrowserControl during a takeover hold on local bots and gives control back", async () => {
		const giveBack = vi.spyOn(window.ao!.browser, "giveBack");
		const home = { id: "bot-home-2", kind: "orchestrator", mode: "chat" } as WorkspaceSession;
		browser.viewId = "browser:bot-home-2";
		browser.agentBrowserActivity = {
			viewId: "browser:bot-home-2",
			active: false,
			action: "run",
			startObserved: false,
			personControl: { holdId: "hold-9" },
		};
		renderHarness(home);

		expect(screen.getByRole("status")).toHaveTextContent(/^You have controlGive back$/);
		await userEvent.click(screen.getByRole("button", { name: "You have control. The agent is waiting." }));
		expect(screen.getByTestId("panel-open")).toHaveAttribute("data-open", "true");
		expect(screen.getByTestId("inspector")).toHaveAttribute("data-view", "browser");

		await userEvent.click(screen.getByRole("button", { name: "Give back" }));
		expect(giveBack).toHaveBeenCalledWith({ viewId: "browser:bot-home-2", holdId: "hold-9" });
	});

	it("omits browser takeover handoff for Cloud, remote-host, and terminated bots", () => {
		browser.viewId = "browser:bot-home-3";
		browser.agentBrowserActivity = {
			viewId: "browser:bot-home-3",
			active: false,
			action: "run",
			startObserved: false,
			personControl: { holdId: "hold-1" },
		};

		const cloud = renderHarness({ id: "bot-home-3", kind: "orchestrator", mode: "chat", cloud: { orgId: "org-1" } } as WorkspaceSession);
		expect(screen.queryByTestId("composer-browser-handoff")).not.toBeInTheDocument();
		cloud.unmount();

		const remote = renderHarness({ id: "bot-home-3", kind: "orchestrator", mode: "chat" } as WorkspaceSession, { hostId: "host-1" });
		expect(screen.queryByTestId("composer-browser-handoff")).not.toBeInTheDocument();
		remote.unmount();

		act(() => useUiStore.setState({ inspectorSessions: {} }));
		renderHarness({ id: "bot-home-3", kind: "orchestrator", mode: "chat", isTerminated: true } as WorkspaceSession);
		expect(screen.queryByTestId("composer-browser-handoff")).not.toBeInTheDocument();
	});
});
