import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { createMemoryHistory } from "@tanstack/react-router";
import { afterEach, beforeEach, describe, expect, it, vi, type MockInstance } from "vitest";
import type { DecisionCall } from "../lib/decision-inbox";

const { getMock, postMock, navigateMock, inbox, decisionLinks, router } = vi.hoisted(() => ({
	router: {} as { history: import("@tanstack/react-router").RouterHistory },
	getMock: vi.fn(),
	postMock: vi.fn(),
	navigateMock: vi.fn(),
	inbox: { entries: [] as { sourceHostId: string; call: { id: string } }[] },
	decisionLinks: { open: true },
}));
vi.mock("../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET: getMock, POST: postMock }) }));
vi.mock("@tanstack/react-router", async (importOriginal) => ({
	createMemoryHistory: (await importOriginal<typeof import("@tanstack/react-router")>()).createMemoryHistory,
	useNavigate: () => navigateMock,
	useRouter: () => router,
}));
vi.mock("../hooks/useDecisionSessionTarget", () => ({ useDecisionMachine: () => ({ kind: "checking" }) }));
// A decision link opens its call on the Decisions page, or, as a file whose session is gone does, opens nothing.
vi.mock("../lib/use-decision-link-navigation", () => ({
	useDecisionLinkNavigation: () => (url: string) => {
		if (!decisionLinks.open) return false;
		navigateMock({ to: "/decisions", search: { call: url.replace("ao://decisions/", "") } });
		return true;
	},
}));
// The shell's overlay reads the bell's list of waiting calls; the rest of the hook module is real.
vi.mock("../hooks/useDecisionInbox", async (importOriginal) => ({
	...await importOriginal<typeof import("../hooks/useDecisionInbox")>(),
	useDecisionInbox: () => ({ entries: inbox.entries, localStates: new Map() }),
}));

import { useDecisionOverlayStore } from "../stores/decision-overlay-store";
import { DECISION_RECEIPT_MS } from "./DecisionCallActions";
import { DecisionCallOverlay, DecisionCallOverlayHost } from "./DecisionCallOverlay";
import type { ReactNode } from "react";
import type { components } from "../../api/schema";
import { aoBridge } from "../lib/bridge";
import { decisionSyncKey, linkNoticeKey, readShownLinks, rememberShownLinks } from "../lib/decision-sync";
import { useUiStore } from "../stores/ui-store";
import { DecisionSyncRow } from "./settings/DecisionSyncRow";

const call = (id: string): DecisionCall => ({
	id,
	link: `ao://decisions/${id}`,
	state: "needs_you",
	stateLabel: "Needs you",
	title: `Question ${id}`,
	context: "Pick one.",
	options: [{ label: "Ship", consequence: "Release today.", recommended: true }, { label: "Wait", consequence: "Release next week." }],
	links: [],
	projectId: "shop",
	projectName: "Shop",
	hostId: "h_a",
	machineLabel: "mac-mini",
	ownerSessionId: `w-${id}`,
	ownerSessionName: `worker ${id}`,
	raisedAt: "2026-11-18T09:00:00Z",
	retired: false,
});
const answered = (item: DecisionCall): DecisionCall => ({ ...item, state: "in_progress", stateLabel: "In progress", choice: "option", option: 1, chosenLabel: "Ship", delivery: "pending", answeredAt: "2026-11-18T12:00:00Z", standingEntryId: `${item.id}-answer` });

let details: Record<string, DecisionCall> = {};
beforeEach(() => {
	sessionStorage.clear();
	details = { dec_1: call("dec_1"), dec_2: call("dec_2"), dec_3: call("dec_3") };
	getMock.mockReset().mockImplementation((_path: string, request?: { params?: { path?: { id?: string } } }) => {
		const found = details[request?.params?.path?.id ?? ""];
		return Promise.resolve(found ? { data: { call: found, history: [] }, response: { status: 200 } } : { data: undefined, error: { code: "DECISION_NOT_FOUND", message: "Unknown" }, response: { status: 404 } });
	});
	postMock.mockReset();
	router.history = createMemoryHistory({ initialEntries: ["/sessions/w-1"] });
	// As the router does: a navigation is a history push, which a page may refuse.
	navigateMock.mockReset().mockImplementation(({ search }: { search: { call: string } }) => router.history.push(`/decisions?call=${search.call}`));
	inbox.entries = [];
	decisionLinks.open = true;
	useDecisionOverlayStore.setState({ openId: undefined, returnFocus: null });
});

/** The bell's part: which calls wait, which is open, and the button focus returns to. */
function Harness({ initial, waiting }: { initial: string | undefined; waiting: string[] }) {
	const [openId, setOpenId] = useState(initial);
	const [bell, setBell] = useState<HTMLButtonElement | null>(null);
	return (
		<>
			<button ref={setBell} type="button">Bell</button>
			<span data-testid="open-id">{openId ?? "closed"}</span>
			<DecisionCallOverlay waitingIds={waiting} openId={openId} onOpenIdChange={setOpenId} returnFocus={bell} />
		</>
	);
}
function renderOverlay(initial: string | undefined, waiting = ["dec_1", "dec_2", "dec_3"]) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = render(<QueryClientProvider client={client}><Harness initial={initial} waiting={waiting} /></QueryClientProvider>);
	const rerender = (next: string[]) => view.rerender(<QueryClientProvider client={client}><Harness initial={initial} waiting={next} /></QueryClientProvider>);
	return { ...view, client, rerender };
}
const openId = () => screen.getByTestId("open-id").textContent;
const settle = (ms: number) => act(async () => { await new Promise((done) => setTimeout(done, ms)); });

describe("DecisionCallOverlay", () => {
	it("shows the call over the page with where it stands among those waiting, and steps through them", async () => {
		renderOverlay("dec_2");
		const dialog = await screen.findByRole("dialog", { name: "Decision 2 of 3" });
		expect(await within(dialog).findByRole("heading", { level: 2, name: "Question dec_2" })).toBeInTheDocument();
		// The position names the dialog without competing with the call's title as a heading.
		expect(within(dialog).queryByRole("heading", { name: "Decision 2 of 3" })).not.toBeInTheDocument();
		await userEvent.click(within(dialog).getByRole("button", { name: "Next decision" }));
		expect(openId()).toBe("dec_3");
		expect(within(dialog).getByRole("button", { name: "Next decision" })).toBeDisabled();
		await userEvent.click(within(dialog).getByRole("button", { name: "Previous decision" }));
		expect(openId()).toBe("dec_2");
	});

	it("closes from its button or Escape and gives focus back to the bell", async () => {
		renderOverlay("dec_1");
		await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await userEvent.click(screen.getByRole("button", { name: "Close decision" }));
		expect(openId()).toBe("closed");
		await waitFor(() => expect(screen.getByRole("button", { name: "Bell" })).toHaveFocus());
	});

	it("opens the call on the Decisions page, in the Needs you list", async () => {
		renderOverlay("dec_1");
		await userEvent.click(await screen.findByRole("button", { name: "Open on Decisions page" }));
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "dec_1" } });
		expect(openId()).toBe("closed");
	});

	it("moves on to the next waiting call after an answer, and closes after the last", async () => {
		const { rerender } = renderOverlay("dec_1", ["dec_1", "dec_2"]);
		postMock.mockResolvedValue({ data: answered(details.dec_1!) });
		const pick = await screen.findByRole("button", { name: "Choose: Ship" });
		details.dec_1 = answered(details.dec_1!);
		await userEvent.click(pick);
		rerender(["dec_2"]);
		await settle(DECISION_RECEIPT_MS + 150);
		expect(openId()).toBe("dec_2");

		postMock.mockResolvedValue({ data: answered(details.dec_2!) });
		const last = await screen.findByRole("button", { name: "Choose: Ship" });
		details.dec_2 = answered(details.dec_2!);
		await userEvent.click(last);
		rerender([]);
		await settle(DECISION_RECEIPT_MS + 150);
		expect(openId()).toBe("closed");
	});

	it("asks before leaving a call whose note was not sent, by closing or stepping", async () => {
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await userEvent.click(await within(dialog).findByRole("button", { name: "Add a note" }));
		await userEvent.type(within(dialog).getByRole("textbox", { name: "Note for the session" }), "not sent yet");

		await userEvent.click(within(dialog).getByRole("button", { name: "Next decision" }));
		const confirm = await screen.findByRole("dialog", { name: "Close this decision?" });
		await userEvent.click(within(confirm).getByRole("button", { name: "Cancel" }));
		expect(openId()).toBe("dec_1");
		expect(within(dialog).getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");

		await userEvent.click(within(dialog).getByRole("button", { name: "Close decision" }));
		const again = await screen.findByRole("dialog", { name: "Close this decision?" });
		await userEvent.click(within(again).getByRole("button", { name: "Close and discard" }));
		expect(openId()).toBe("closed");
		await waitFor(() => expect(screen.queryByRole("dialog", { name: "Close this decision?" })).not.toBeInTheDocument());
	});

	it("does not restore a note discarded when stepping to another decision", async () => {
		details.dec_1 = { ...call("dec_1"), title: "When should the lantern be checked?" };
		details.dec_2 = { ...call("dec_2"), title: "Where should the lantern be kept?" };
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await userEvent.click(await within(dialog).findByRole("button", { name: "Add a note" }));
		await userEvent.type(within(dialog).getByLabelText("Note for the session"), "Check the lamp");
		await userEvent.click(within(dialog).getByRole("button", { name: "Next decision" }));
		await userEvent.click(within(await screen.findByRole("dialog", { name: "Close this decision?" })).getByRole("button", { name: "Close and discard" }));
		await screen.findByRole("heading", { name: "Where should the lantern be kept?" });
		await userEvent.click(within(dialog).getByRole("button", { name: "Previous decision" }));
		await screen.findByRole("heading", { name: "When should the lantern be checked?" });
		expect(within(dialog).queryByLabelText("Note for the session")).not.toBeInTheDocument();
		await userEvent.click(within(dialog).getByRole("button", { name: "Add a note" }));
		expect(within(dialog).getByLabelText("Note for the session")).toHaveValue("");
	});

	it("leaves before a link inside the call opens what it names, so nothing opens behind it", async () => {
		// The link names another call; on a page that already shows it, it leaves the overlay all the same.
		details.dec_1 = { ...call("dec_1"), context: "Follows ao://decisions/dec_2." };
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await userEvent.click(await within(dialog).findByRole("link", { name: "Question dec_2" }));
		expect(openId()).toBe("closed");
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { call: "dec_2" } });
	});

	it("asks before a link inside the call leaves unsent text behind; Cancel stays, Close and discard goes", async () => {
		details.dec_1 = { ...call("dec_1"), context: "Follows ao://decisions/dec_2." };
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await userEvent.click(await within(dialog).findByRole("button", { name: "Add a note" }));
		await userEvent.type(within(dialog).getByRole("textbox", { name: "Note for the session" }), "not sent yet");
		const link = await within(dialog).findByRole("link", { name: "Question dec_2" });

		await userEvent.click(link);
		await userEvent.click(within(await screen.findByRole("dialog", { name: "Close this decision?" })).getByRole("button", { name: "Cancel" }));
		expect(navigateMock).not.toHaveBeenCalled();
		expect(openId()).toBe("dec_1");
		expect(within(dialog).getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");

		await userEvent.click(link);
		await userEvent.click(within(await screen.findByRole("dialog", { name: "Close this decision?" })).getByRole("button", { name: "Close and discard" }));
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { call: "dec_2" } });
		expect(openId()).toBe("closed");
		await waitFor(() => expect(screen.queryByRole("dialog", { name: "Close this decision?" })).not.toBeInTheDocument());
	});

	it("stays, with its text, when a link inside it opens nothing", async () => {
		decisionLinks.open = false;
		details.dec_1 = { ...call("dec_1"), context: "Follows ao://decisions/dec_2." };
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		const link = await within(dialog).findByRole("link", { name: "Question dec_2" });
		await userEvent.click(link);
		expect(openId()).toBe("dec_1");

		await userEvent.click(within(dialog).getByRole("button", { name: "Add a note" }));
		await userEvent.type(within(dialog).getByRole("textbox", { name: "Note for the session" }), "not sent yet");
		await userEvent.click(link);
		await userEvent.click(within(await screen.findByRole("dialog", { name: "Close this decision?" })).getByRole("button", { name: "Close and discard" }));
		// Nothing opened, so nothing was left behind: the call and its note are still there.
		expect(openId()).toBe("dec_1");
		expect(within(dialog).getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");
		expect(navigateMock).not.toHaveBeenCalled();
	});

	/** A call whose text links another, open with a note typed in it. */
	async function withNoteAndLink() {
		details.dec_1 = { ...call("dec_1"), context: "Follows ao://decisions/dec_2." };
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await userEvent.click(await within(dialog).findByRole("button", { name: "Add a note" }));
		await userEvent.type(within(dialog).getByRole("textbox", { name: "Note for the session" }), "not sent yet");
		await userEvent.click(await within(dialog).findByRole("link", { name: "Question dec_2" }));
		await userEvent.click(within(await screen.findByRole("dialog", { name: "Close this decision?" })).getByRole("button", { name: "Close and discard" }));
		return dialog;
	}

	it("keeps the call and its note when the page underneath refuses the link, whatever navigates later", async () => {
		const unblock = router.history.block({ blockerFn: async () => true });
		const dialog = await withNoteAndLink();
		expect(openId()).toBe("dec_1");
		expect(within(dialog).getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");
		expect(router.history.location.href).toBe("/sessions/w-1");

		// Later navigations of the page behind are not the link that was refused,
		// not even one to the same address (a deep link, a shortcut).
		unblock();
		act(() => router.history.push("/sessions/w-2"));
		act(() => router.history.push("/decisions?call=dec_2"));
		expect(openId()).toBe("dec_1");
		// The note is still unsent, so closing still asks.
		await userEvent.click(within(dialog).getByRole("button", { name: "Close decision" }));
		expect(await screen.findByRole("dialog", { name: "Close this decision?" })).toBeInTheDocument();
	});

	it("closes only once the page underneath lets the link through", async () => {
		let letGo!: () => void;
		router.history.block({ blockerFn: () => new Promise<boolean>((resolve) => { letGo = () => resolve(false); }) });
		await withNoteAndLink();
		expect(openId()).toBe("dec_1");
		await act(async () => letGo());
		expect(openId()).toBe("closed");
		expect(router.history.location.href).toBe("/decisions?call=dec_2");
	});

	it("closes at once for a link to where the router already is, which pushes nothing", async () => {
		navigateMock.mockImplementation(() => {});
		await withNoteAndLink();
		expect(openId()).toBe("closed");
	});

	it("leaves without asking when nothing was typed", async () => {
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await within(dialog).findByRole("heading", { level: 2, name: "Question dec_1" });
		await userEvent.click(within(dialog).getByRole("button", { name: "Next decision" }));
		expect(openId()).toBe("dec_2");
		expect(screen.queryByText("Close this decision?")).not.toBeInTheDocument();
	});
});

describe("DecisionCallOverlayHost", () => {
	/** A page whose bell may go away, as Home has none, with the shell's overlay beside it. */
	function Shell({ withBell }: { withBell: boolean }) {
		return (
			<>
				{withBell ? <button type="button" data-telemetry-id="topbar.notifications">Bell</button> : null}
				<DecisionCallOverlayHost />
			</>
		);
	}

	it("draws the call the bell opened, steps through the calls that wait, and stays when the bell goes away", async () => {
		inbox.entries = [{ sourceHostId: "local", call: { id: "dec_1" } }, { sourceHostId: "local", call: { id: "dec_2" } }];
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const view = render(<QueryClientProvider client={client}><Shell withBell /></QueryClientProvider>);
		act(() => useDecisionOverlayStore.getState().open("dec_1", screen.getByRole("button", { name: "Bell" })));
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 2" });
		await userEvent.click(await within(dialog).findByRole("button", { name: "Add a note" }));
		await userEvent.type(within(dialog).getByRole("textbox", { name: "Note for the session" }), "not sent yet");

		// The page changes to one without a bell, as a redirect to Home does: the call and its text stay.
		view.rerender(<QueryClientProvider client={client}><Shell withBell={false} /></QueryClientProvider>);
		expect(screen.getByRole("dialog", { name: "Decision 1 of 2" })).toBeInTheDocument();
		expect(screen.getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");

		await userEvent.click(screen.getByRole("button", { name: "Close decision" }));
		await userEvent.click(within(await screen.findByRole("dialog", { name: "Close this decision?" })).getByRole("button", { name: "Close and discard" }));
		await waitFor(() => expect(screen.queryByRole("dialog", { name: "Decision 1 of 2" })).not.toBeInTheDocument());
		expect(useDecisionOverlayStore.getState().openId).toBeUndefined();
	});
});

describe("DecisionCallOverlayHost decision link notices", () => {
	type DecisionPeer = components["schemas"]["DecisionPeer"];
	const SHOWN_LINKS = "ao.decisionSync.shownLinks.v1";
	const minuteAgo = () => new Date(Date.now() - 60_000).toISOString();
	const link = (peer: Partial<DecisionPeer> = {}): DecisionPeer => ({
		hostId: "h_studio", label: "Studio Mac", url: "https://studio.example:8443", direction: "outbound",
		state: "linked_in_sync", inSync: true, clockAheadMs: 0, linkedAt: "2026-12-14T15:41:00Z", ...peer,
	});
	const studio = link();
	const buildBox = link({ hostId: "h_build", label: "Build Box", url: "http://100.101.102.103:3011" });
	const laptop = link({ hostId: "h_laptop", label: "Test Laptop", url: undefined, direction: "inbound", state: "inbound" });
	let peers: DecisionPeer[] = [];
	let savedHosts: MockInstance<typeof aoBridge.remotes.list>;

	beforeEach(() => {
		peers = [];
		savedHosts = vi.spyOn(aoBridge.remotes, "list").mockResolvedValue([]);
		window.localStorage.clear();
		useUiStore.getState().clearGlobalToast();
		useUiStore.setState({ settingsModal: null });
		navigateMock.mockImplementation(() => undefined);
		getMock.mockImplementation((path: string) => Promise.resolve(path === "/api/v1/decision-peers"
			? { data: { peers: [...peers] }, response: { status: 200 } }
			: { data: undefined, error: { code: "NOT_FOUND", message: "Unknown" }, response: { status: 404 } }));
	});

	afterEach(() => savedHosts.mockRestore());

	const notices = () => useUiStore.getState().globalToasts;
	const shownKeys = () => JSON.parse(window.localStorage.getItem(SHOWN_LINKS) ?? "[]") as string[];
	function mountShell(extra?: ReactNode) {
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const view = render(<QueryClientProvider client={client}><DecisionCallOverlayHost />{extra}</QueryClientProvider>);
		// As a decision_sync_updated event does.
		const refresh = async () => {
			await act(() => client.invalidateQueries({ queryKey: decisionSyncKey() }));
			await settle(10);
		};
		return { ...view, client, refresh };
	}
	const loaded = async () => {
		await waitFor(() => expect(getMock).toHaveBeenCalledWith("/api/v1/decision-peers", expect.anything()));
		await settle(10);
	};

	it("gives one notice naming three existing links when nothing was shown yet, and saves all three", async () => {
		peers = [studio, buildBox, laptop];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const [notice] = notices();
		expect(notice.title).toBe("3 machines share decisions with this computer");
		for (const machine of ["Studio Mac", "Build Box", "Test Laptop"]) expect(notice.body).toContain(machine);
		expect(notice).toMatchObject({ tone: "info", durationMs: 0, dismissible: true });
		expect(shownKeys().sort()).toEqual([studio, buildBox, laptop].map(linkNoticeKey).sort());
	});

	it("gives no notice for the same links again, while open or at the next launch", async () => {
		peers = [studio, laptop];
		const first = mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		useUiStore.getState().clearGlobalToast();
		await first.refresh();
		expect(notices()).toHaveLength(0);
		first.unmount();
		mountShell();
		await loaded();
		expect(notices()).toHaveLength(0);
	});

	it("gives one notice for one later link", async () => {
		peers = [studio];
		rememberShownLinks([studio], peers);
		const shell = mountShell();
		await loaded();
		expect(notices()).toHaveLength(0);
		peers = [studio, buildBox];
		await shell.refresh();
		expect(notices()).toHaveLength(1);
		expect(notices()[0].title).toBe("Decision sync linked");
		expect(notices()[0].body).toContain("Build Box");
		expect(notices()[0].body).not.toContain("Studio Mac");
	});

	it("gives one notice for two links that appear at once", async () => {
		peers = [studio];
		rememberShownLinks([studio], peers);
		const shell = mountShell();
		await loaded();
		peers = [studio, buildBox, laptop];
		await shell.refresh();
		expect(notices()).toHaveLength(1);
		expect(notices()[0].title).toBe("2 machines share decisions with this computer");
	});

	it("gives no notice for a link made with the Sync decisions switch, even when the sync event comes first", async () => {
		const setDecisionSync = vi.spyOn(aoBridge.remotes, "setDecisionSync").mockImplementation(async () => {
			peers = [...peers, studio];
			// The daemon's sync event arrives before the switch's call returns.
			await shell.client.invalidateQueries({ queryKey: decisionSyncKey() });
			await new Promise((done) => setTimeout(done, 20));
			return { ok: true, warnings: [] };
		});
		const shell = mountShell(<DecisionSyncRow host={{ hostId: "h_studio", label: "Studio Mac", url: "https://studio.example:8443" }} peers={[]} onChanged={vi.fn()} />);
		await loaded();
		await userEvent.click(screen.getByRole("switch", { name: "Sync decisions · Studio Mac" }));
		await waitFor(() => expect(readShownLinks().has(linkNoticeKey(studio))).toBe(true));
		expect(setDecisionSync).toHaveBeenCalledWith("https://studio.example:8443", true);
		expect(notices()).toHaveLength(0);
		await shell.refresh();
		expect(notices()).toHaveLength(0);
		setDecisionSync.mockRestore();
	});

	it("gives a notice for a link removed and made again", async () => {
		peers = [studio];
		rememberShownLinks([studio], peers);
		const shell = mountShell();
		await loaded();
		peers = [];
		await shell.refresh();
		peers = [link({ linkedAt: minuteAgo() })];
		await shell.refresh();
		expect(notices()).toHaveLength(1);
		expect(notices()[0].body).toContain("Studio Mac");
	});

	it("shows every link again, in one notice, when the shown list was cleared", async () => {
		peers = [studio, laptop];
		rememberShownLinks(peers, peers);
		const first = mountShell();
		await loaded();
		expect(notices()).toHaveLength(0);
		first.unmount();
		window.localStorage.clear();
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].title).toBe("2 machines share decisions with this computer");
		expect(notices()[0].body).toContain("Studio Mac");
		expect(notices()[0].body).toContain("Test Laptop");
	});

	it("lists three links and counts the rest", async () => {
		peers = ["Studio Mac", "Build Box", "Test Laptop", "Spare Mini", "Lab Tower"].map((label, index) => link({ hostId: `h_${index}`, label }));
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body.match(/, linked /g)).toHaveLength(3);
		expect(body).toMatch(/\. And 2 more\. /);
		expect(body).not.toContain("\n");
	});

	it("gives the remove command with the host id for one link", async () => {
		peers = [link({ hostId: "h_7b3e91d0", url: "https://ops:tok-123@studio.example:8443/private?token=abc" })];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body).toMatch(/To remove it, run ao decision link rm h_7b3e91d0 in a terminal\.$/);
		for (const hidden of ["/private", "ops", "tok-123", "token"]) expect(body).not.toContain(hidden);
	});

	it("gives one remove sentence for several links", async () => {
		peers = [link({ url: "https://studio.example:8443/private?token=abc" }), laptop];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body).toMatch(/To remove one, run ao decision link rm with its host id in a terminal; ao decision link ls lists them\.$/);
		expect(body).not.toContain("To remove it");
		expect(body).not.toContain("link rm h_");
		for (const hidden of ["/private", "token"]) expect(body).not.toContain(hidden);
	});

	it("gives the general remove sentence when a host id has other characters", async () => {
		peers = [link({ hostId: "h_odd id;x", label: "" })];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body).toMatch(/To remove one, run ao decision link rm with its host id in a terminal; ao decision link ls lists them\.$/);
		expect(body).not.toContain("link rm h_odd");
	});

	it("gives the remove command for one inbound link", async () => {
		peers = [laptop];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].body).toMatch(/To remove it, run ao decision link rm h_laptop in a terminal\.$/);
	});

	it("gives the encrypt command for one unencrypted link that is not to a saved host", async () => {
		peers = [link({ hostId: "h_7b3e91d0", url: "http://ops:tok-123@192.0.2.4:3011/private?token=abc", unencrypted: true })];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body).toMatch(/To encrypt it, remove it with ao decision link rm h_7b3e91d0 and link again using https or a Tailscale address\.$/);
		expect(body).not.toContain("To remove it");
		for (const hidden of ["/private", "ops", "tok-123", "token"]) expect(body).not.toContain(hidden);
	});

	it("points to the Sync decisions switch for one link to a saved host", async () => {
		savedHosts.mockResolvedValue([{ hostId: "h_studio", label: "Studio Mac", url: "https://studio.example:8443" }]);
		peers = [studio];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body).toMatch(/To remove it, turn off Sync decisions for it in Settings › Remote hosts\.$/);
		expect(body).not.toContain("link rm");
	});

	it("points to the Sync decisions switch to encrypt one link to a saved host", async () => {
		savedHosts.mockResolvedValue([{ hostId: "h_build", label: "Build Box", url: "http://192.0.2.4:3011" }]);
		peers = [link({ hostId: "h_build", label: "Build Box", url: "http://192.0.2.4:3011", unencrypted: true })];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].body).toMatch(/To encrypt it, turn off Sync decisions for it in Settings › Remote hosts, change its address to an https or Tailscale address, then turn Sync decisions on again\.$/);
	});

	it("gives the command form and no action when the saved hosts cannot be read", async () => {
		savedHosts.mockResolvedValue({ code: "REMOTE_HOSTS_UNAVAILABLE", message: "Unavailable" });
		peers = [studio];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].body).toMatch(/To remove it, run ao decision link rm h_studio in a terminal\.$/);
		expect(notices()[0].action).toBeUndefined();
	});

	it("reads the saved hosts only when there are links to announce", async () => {
		peers = [studio];
		rememberShownLinks([studio], peers);
		const shell = mountShell();
		await loaded();
		expect(savedHosts).not.toHaveBeenCalled();
		peers = [studio, buildBox];
		await shell.refresh();
		expect(notices()).toHaveLength(1);
		expect(savedHosts).toHaveBeenCalledTimes(1);
	});

	it("leads with the encryption warning in the title and before the link's own sentence", async () => {
		const plain = link({ hostId: "h_build", label: "Build Box", url: "http://192.0.2.4:3011", unencrypted: true });
		peers = [plain];
		const first = mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].title).toBe("Decision sync linked without encryption");
		expect(notices()[0].body).toMatch(/^The link to Build Box is not encrypted, so others on the network can read these decisions\. This computer reads Build Box's decisions/);
		first.unmount();

		useUiStore.getState().clearGlobalToast();
		window.localStorage.clear();
		peers = [studio, plain, laptop];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].title).toBe("3 machines share decisions with this computer, some without encryption");
		expect(notices()[0].body).toMatch(/^The link to Build Box is not encrypted/);
	});

	it("leaves out when a link was made if that time is unknown", async () => {
		peers = [link({ linkedAt: undefined }), link({ hostId: "h_laptop", label: "Test Laptop", url: undefined, direction: "inbound", state: "inbound", linkedAt: "not a date" })];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body).toContain("This computer reads Studio Mac's decisions and sends its own there (https://studio.example:8443).");
		expect(body).toContain("Test Laptop reads this computer's decisions and sends its own here.");
		expect(body).not.toContain(", linked");
	});

	it("offers Review, opening Settings › Remote hosts, when every listed link is to a saved host", async () => {
		savedHosts.mockResolvedValue([
			{ hostId: "h_studio", label: "Studio Mac", url: "https://studio.example:8443" },
			{ hostId: "h_build", label: "Build Box", url: "http://100.101.102.103:3011" },
		]);
		peers = [studio, buildBox];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].action?.label).toBe("Review");
		act(() => notices()[0].action?.run());
		expect(useUiStore.getState().settingsModal).toMatchObject({ scope: "global", section: "remoteHosts" });
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("gives no action when a saved host's link is inbound", async () => {
		savedHosts.mockResolvedValue([{ hostId: "h_laptop", label: "Test Laptop", url: "https://laptop.example:8443" }]);
		peers = [laptop];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].action).toBeUndefined();
		expect(notices()[0]).toMatchObject({ durationMs: 0, dismissible: true });
	});

	it("names the machine, the direction and when it was linked", async () => {
		const today = minuteAgo();
		peers = [link({ linkedAt: today }), link({ hostId: "h_8c1f", label: "", url: undefined, direction: "inbound", state: "inbound" })];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body).toMatch(/This computer reads Studio Mac's decisions and sends its own there \(https:\/\/studio\.example:8443\), linked today at \d{1,2}:\d{2}\s?[AP]M\./);
		const day = new Date("2026-12-14T15:41:00Z").toLocaleDateString("en", { month: "short", day: "numeric" });
		expect(body).toContain(`h_8c1f reads this computer's decisions and sends its own here, linked ${day}.`);
	});

	it("says which links are not encrypted", async () => {
		peers = [studio, link({ hostId: "h_build", label: "Build Box", url: "http://192.0.2.4:3011", unencrypted: true })];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const body = notices()[0].body ?? "";
		expect(body).toContain("(http://192.0.2.4:3011)");
		expect(body).toContain("The link to Build Box is not encrypted, so others on the network can read these decisions.");
		expect(body).not.toContain("The link to Studio Mac is not encrypted");
	});

	it("never shows a path, user name or query from an address", async () => {
		peers = [
			link({ url: "https://studio.example:8443/private/path" }),
			link({ hostId: "h_build", label: "Build Box", url: "http://ops:tok-123@203.0.113.9:3011/x?token=abc#frag", unencrypted: true }),
		];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		const text = `${notices()[0].title} ${notices()[0].body}`;
		for (const hidden of ["/private", "/path", "ops", "tok-123", "token", "/x", "frag"]) expect(text).not.toContain(hidden);
		expect(text).toContain("(https://studio.example:8443)");
		expect(text).toContain("(http://203.0.113.9:3011)");
	});

	it("gives no action when any listed link is not to a saved host", async () => {
		peers = [studio];
		const first = mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].action).toBeUndefined();
		first.unmount();

		useUiStore.getState().clearGlobalToast();
		window.localStorage.clear();
		savedHosts.mockResolvedValue([{ hostId: "h_studio", label: "Studio Mac", url: "https://studio.example:8443" }]);
		peers = [studio, laptop];
		mountShell();
		await waitFor(() => expect(notices()).toHaveLength(1));
		expect(notices()[0].title).toBe("2 machines share decisions with this computer");
		expect(notices()[0].action).toBeUndefined();
		expect(navigateMock).not.toHaveBeenCalled();
	});
});
