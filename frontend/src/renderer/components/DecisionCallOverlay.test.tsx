import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { createMemoryHistory } from "@tanstack/react-router";
import { beforeEach, describe, expect, it, vi } from "vitest";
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
