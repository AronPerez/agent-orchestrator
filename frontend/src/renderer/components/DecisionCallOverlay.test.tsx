import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useRef, useState } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { DecisionCall } from "../lib/decision-inbox";

const { getMock, postMock, navigateMock, blocker } = vi.hoisted(() => ({
	getMock: vi.fn(),
	postMock: vi.fn(),
	navigateMock: vi.fn(),
	blocker: { current: undefined as undefined | { shouldBlockFn: (navigation: { action: string }) => boolean | Promise<boolean> } },
}));
vi.mock("../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET: getMock, POST: postMock }) }));
vi.mock("@tanstack/react-router", () => ({
	useNavigate: () => navigateMock,
	useBlocker: (options: { shouldBlockFn: (navigation: { action: string }) => boolean | Promise<boolean> }) => { blocker.current = options; },
}));
vi.mock("../hooks/useDecisionSessionTarget", () => ({ useDecisionMachine: () => ({ kind: "checking" }) }));

import { DECISION_RECEIPT_MS } from "./DecisionCallActions";
import { DecisionCallOverlay } from "./DecisionCallOverlay";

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
	navigateMock.mockReset();
	blocker.current = undefined;
});

/** The bell's part: which calls wait, which is open, and the button focus returns to. */
function Harness({ initial, waiting }: { initial: string | undefined; waiting: string[] }) {
	const [openId, setOpenId] = useState(initial);
	const bell = useRef<HTMLButtonElement>(null);
	return (
		<>
			<button ref={bell} type="button">Bell</button>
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

	it("leaves before a link inside the call opens its page, so the page is not hidden behind it", async () => {
		renderOverlay("dec_1");
		await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		let blocked: boolean | Promise<boolean> | undefined;
		act(() => { blocked = blocker.current!.shouldBlockFn({ action: "PUSH" }); });
		expect(blocked).toBe(false);
		expect(openId()).toBe("closed");
	});

	it("stays, with its text, while the page behind only tidies its own address", async () => {
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await userEvent.click(await within(dialog).findByRole("button", { name: "Add a note" }));
		await userEvent.type(within(dialog).getByRole("textbox", { name: "Note for the session" }), "not sent yet");
		let blocked: boolean | Promise<boolean> = true;
		act(() => { blocked = blocker.current!.shouldBlockFn({ action: "REPLACE" }); });
		expect(blocked).toBe(false);
		expect(openId()).toBe("dec_1");
		expect(screen.queryByRole("dialog", { name: "Close this decision?" })).not.toBeInTheDocument();
		expect(within(dialog).getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");
	});

	it("asks before a link inside the call leaves unsent text behind; Cancel stays, Close and discard goes", async () => {
		renderOverlay("dec_1");
		const dialog = await screen.findByRole("dialog", { name: "Decision 1 of 3" });
		await userEvent.click(await within(dialog).findByRole("button", { name: "Add a note" }));
		await userEvent.type(within(dialog).getByRole("textbox", { name: "Note for the session" }), "not sent yet");

		let first: boolean | Promise<boolean> = false;
		act(() => { first = blocker.current!.shouldBlockFn({ action: "PUSH" }); });
		await userEvent.click(within(await screen.findByRole("dialog", { name: "Close this decision?" })).getByRole("button", { name: "Cancel" }));
		await expect(first).resolves.toBe(true);
		expect(openId()).toBe("dec_1");
		expect(within(dialog).getByRole("textbox", { name: "Note for the session" })).toHaveValue("not sent yet");

		let second: boolean | Promise<boolean> = true;
		act(() => { second = blocker.current!.shouldBlockFn({ action: "PUSH" }); });
		await userEvent.click(within(await screen.findByRole("dialog", { name: "Close this decision?" })).getByRole("button", { name: "Close and discard" }));
		await expect(second).resolves.toBe(false);
		expect(openId()).toBe("closed");
		await waitFor(() => expect(screen.queryByRole("dialog", { name: "Close this decision?" })).not.toBeInTheDocument());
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
