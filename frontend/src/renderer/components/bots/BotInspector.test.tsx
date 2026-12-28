import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render } from "@testing-library/react";
import { Activity, useRef, useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { InspectorView } from "../../stores/ui-store";
import type { WorkspaceSession } from "../../types/workspace";
import type { BotOps, BotView } from "./bot-ops";

/** The home session's browser view: its id is empty until the view is found, and its page can outlive the preview. */
const browser = vi.hoisted(() => ({ viewId: "browser:home-1", url: "" }));

vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn() }));
vi.mock("../../hooks/useCloudCp", () => ({ useCloudCp: () => ({ ready: false }) }));
vi.mock("../../hooks/useBrowserView", () => ({
	useBrowserView: () => ({ viewId: browser.viewId, navState: { viewId: browser.viewId, url: browser.url }, openLink: vi.fn() }),
}));
vi.mock("../BrowserPanel", () => ({ useBrowserAnnotationQueue: () => ({}) }));
vi.mock("../SessionInspector", async (importOriginal) => ({
	...(await importOriginal<typeof import("../SessionInspector")>()),
	SessionInspector: () => null,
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
function Page({ session, startOpen }: { session: WorkspaceSession; startOpen: boolean }) {
	const [open, setOpen] = useState(startOpen);
	const splitRef = useRef<HTMLDivElement>(null);
	page = { open, setOpen };
	const inspector = useBotInspector({ bot, home: session, panelOpen: open, onPanelOpenChange: setOpen, setupActive: false, settledClosed: false, splitRef });
	return <div ref={splitRef}>{inspector.enabled ? inspector.rail : null}</div>;
}

function openPage(width: number, { startOpen = false, session = home() } = {}) {
	window.innerWidth = width;
	const client = new QueryClient();
	const tree = (next: WorkspaceSession, visible = true) => (
		<QueryClientProvider client={client}>
			<BotOpsProvider ops={ops}>
				<Activity mode={visible ? "visible" : "hidden"}>
					<Page session={next} startOpen={startOpen} />
				</Activity>
			</BotOpsProvider>
		</QueryClientProvider>
	);
	const view = render(tree(session));
	return { show: (next: WorkspaceSession, visible?: boolean) => view.rerender(tree(next, visible)), leave: view.unmount };
}
const setPanelOpen = (open: boolean) => act(() => page.setOpen(open));

beforeEach(() => {
	browser.viewId = "browser:home-1";
	browser.url = "";
	useUiStore.setState({ inspectorSessions: {} });
});
afterEach(() => {
	window.innerWidth = originalWidth;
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
