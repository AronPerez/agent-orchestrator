import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { DecisionCall } from "../lib/decision-inbox";
import type { DecisionMachine } from "../lib/decision-session-target";
import type { DecisionSyncStatus } from "../lib/decision-sync";

const { getMock, postMock, navigateMock, sessionMachine } = vi.hoisted(() => ({
	getMock: vi.fn(),
	postMock: vi.fn(),
	navigateMock: vi.fn(),
	sessionMachine: { current: { kind: "checking" } as import("../lib/decision-session-target").DecisionMachine },
}));
vi.mock("../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET: getMock, POST: postMock }) }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigateMock, useRouter: () => ({}) }));
vi.mock("../hooks/useDecisionSessionTarget", () => ({ useDecisionMachine: () => sessionMachine.current }));
vi.mock("./PageTopbar", () => ({
	PageTopbar: ({ lead, actions }: { lead?: ReactNode; actions?: ReactNode }) => <header>{lead}{actions}</header>,
	PageTopbarTitle: ({ children }: { children: ReactNode }) => <h1>{children}</h1>,
}));

import { DECISION_TABS_STORAGE_KEY } from "../lib/decision-tabs";
import { TooltipProvider } from "./ui/tooltip";
import { DECISION_RECEIPT_MS } from "./DecisionCallActions";
import { DecisionCallPanel } from "./DecisionCallPanel";
import { DecisionsView } from "./DecisionsView";

const waiting: DecisionCall = {
	id: "dec_1",
	link: "ao://decisions/dec_1",
	state: "needs_you",
	stateLabel: "Needs you",
	title: "When should the dome close for rain?",
	context: "The dome can close by itself once it knows how long to wait.",
	options: [
		{ label: "At the first alert", consequence: "Some clear nights end early.", recommended: true },
		{ label: "After ten minutes", consequence: "A second sensor comes first." },
	],
	links: [],
	projectId: "night-dome",
	projectName: "Night dome",
	hostId: "h_a",
	machineLabel: "Workbench",
	ownerSessionId: "w-1",
	ownerSessionName: "Quill",
	raisedAt: "2026-11-18T09:00:00Z",
	retired: false,
};
const saved: DecisionCall = { ...waiting, state: "in_progress", stateLabel: "In progress", choice: "option", option: 2, chosenLabel: "After ten minutes", delivery: "pending", answeredAt: "2026-11-18T10:00:00Z", standingEntryId: "dent_1" };
const PENDING = "Delivery to Quill on Workbench is pending.";
const finished: DecisionCall = { ...saved, state: "done", stateLabel: "Done", outcome: "The dome closed on time", outcomeAt: "2026-11-18T11:00:00Z" };
const requester = (isTerminated: boolean, status = "idle", activity?: { state: string }, host = "local"): DecisionMachine => ({ kind: "ready", host, workspaces: [{ id: "night-dome", sessions: [{ id: "w-1", isTerminated, status, activity }] }] });

function serve(calls: DecisionCall[], sync: Partial<DecisionSyncStatus> = {}, syncState?: "loading" | "error", boardState?: "loading" | "error") {
	getMock.mockImplementation((path: string, request?: { params?: { path?: { id?: string } } }) => {
		if (path === "/api/v1/decision-sync/status") {
			if (syncState === "loading") return new Promise(() => {});
			if (syncState === "error") return Promise.resolve({ error: { message: "unavailable" }, response: { status: 500 } });
			return Promise.resolve({ data: { hostId: "h_a", machineLabel: "Workbench", peers: [], origins: [], conflicts: [], ...sync }, response: { status: 200 } });
		}
		if (path === "/api/v1/decisions/board" && boardState === "loading") return new Promise(() => {});
		if (path === "/api/v1/decisions/board" && boardState === "error") return Promise.resolve({ error: { message: "unavailable" }, response: { status: 500 } });
		if (path === "/api/v1/decisions/board") return Promise.resolve({ data: { calls, needsYouCount: calls.filter((item) => item.state === "needs_you").length, servingHostId: "h_a", doneSince: "2026-11-11T12:00:00Z" } });
		const found = calls.find((item) => item.id === request?.params?.path?.id);
		return Promise.resolve(found
			? { data: { call: found, history: [] }, response: { status: 200 } }
			: { error: { code: "DECISION_NOT_FOUND", message: "Unknown decision" }, response: { status: 404 } });
	});
}

function renderWith(node: ReactNode) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const wrap = (child: ReactNode) => <QueryClientProvider client={client}><TooltipProvider>{child}</TooltipProvider></QueryClientProvider>;
	const view = render(wrap(node));
	return { show: (next: ReactNode) => view.rerender(wrap(next)), refresh: () => act(async () => { await client.invalidateQueries(); }) };
}

const callView = (onAnswered?: () => void) => renderWith(<DecisionCallPanel callId="dec_1" layout="page" reviewFirstAnswer onAnswered={onAnswered} />);
const card = () => screen.findByRole("region", { name: "Answer saved" });
const noCard = () => expect(screen.queryByText("Answer saved")).not.toBeInTheDocument();
const options = () => screen.queryByRole("list", { name: "Options" });
const settle = (ms: number) => act(async () => { await new Promise((done) => setTimeout(done, ms)); });

/** A second machine with the call's machine name, so synced data shows on screen: the call's machine id appears. */
const sameName = (machineLabel: string) => ({ origins: [{ hostId: "h_c", machineLabel }] as DecisionSyncStatus["origins"] });

/** The card holds these lines and no delivery line, empty or not; the explanation and outcome follow it. */
function expectNoDeliveryLine(shown: HTMLElement, lines: string[]) {
	expect(within(shown).getByRole("heading", { name: "Answer saved" })).toBeInTheDocument();
	expect(shown.querySelector("[data-decision-receipt]")).not.toBeInTheDocument();
	expect([...shown.querySelectorAll("p")].map((line) => line.textContent)).toEqual(lines);
	const explanation = screen.getByText(waiting.context);
	const outcome = screen.getByRole("region", { name: "Outcome" });
	expect(shown.compareDocumentPosition(explanation) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	expect(explanation.compareDocumentPosition(outcome) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
}

async function send(choice: string, next: DecisionCall, others: DecisionCall[] = []) {
	await userEvent.click(await screen.findByRole("button", { name: `Review ${choice}` }));
	postMock.mockResolvedValue({ data: next });
	serve([next, ...others]);
	await userEvent.click(screen.getByRole("button", { name: /^Send/ }));
}

beforeEach(() => {
	getMock.mockReset();
	postMock.mockReset();
	navigateMock.mockReset();
	sessionMachine.current = requester(false);
	window.localStorage.clear();
});

describe("the Answer saved card", () => {
	it.each(["loading", "error"] as const)("waits for a remote machine while sync is %s", async (syncState) => {
		const remote = { ...saved, hostId: "h_remote", machineLabel: "Harbor", title: "Which gate opens?", options: [{ label: "North gate", consequence: "Open the north entrance." }], option: 1, chosenLabel: "North gate" };
		sessionMachine.current = requester(false, "idle", undefined, "h_remote");
		serve([remote], {}, syncState);
		callView();
		await card();
		await vi.waitFor(() => expect(document.querySelector("[data-decision-receipt]")).toHaveTextContent("Not delivered yet · waiting for Harbor"));
	});

	it.each(["loading", "error"] as const)("uses the sync host when the board is %s", async (boardState) => {
		const remote = { ...saved, hostId: "h_remote", machineLabel: "Harbor" };
		sessionMachine.current = { kind: "checking" };
		serve([remote], { origins: [{ hostId: "h_remote", machineLabel: "Harbor" }] as DecisionSyncStatus["origins"] }, undefined, boardState);
		callView();
		await card();
		await vi.waitFor(() => expect(document.querySelector("[data-decision-receipt]")).toHaveTextContent("Not delivered yet · waiting for Harbor"));
	});

	it.each([
		["local pending", { hostId: "h_a" }, "Not delivered yet"],
		["remote sent", { hostId: "h_remote", delivery: "sent", deliveredToName: "Quill" }, "Sent to Quill"],
		["remote without a session", { hostId: "h_remote", delivery: "no_session" }, "No session to carry this out"],
	] as const)("preserves %s while the board is unavailable", async (_label, delivery, expected) => {
		sessionMachine.current = { kind: "checking" };
		serve([{ ...saved, ...delivery }], sameName("Workbench"), undefined, "error");
		callView();
		const shown = await card();
		await screen.findByText(delivery.hostId);
		const line = shown.querySelector("[data-decision-receipt]");
		expect(line).toHaveTextContent(new RegExp(`^${expected}$`));
		expect(line).not.toHaveTextContent(/waiting for|last heard/);
	});

	it("warns when the requesting agent has exited", async () => {
		sessionMachine.current = requester(false, "exited");
		serve([{ ...waiting, title: "Which gate opens?", options: [{ label: "North gate", consequence: "Open the north entrance." }] }]);
		callView();
		await userEvent.click(await screen.findByRole("button", { name: "Review North gate" }));
		expect(screen.getByRole("button", { name: "Send answer" })).toBeInTheDocument();
		expect(screen.getByText("The requesting session is unavailable. Your answer may be sent to the project orchestrator.")).toBeInTheDocument();
	});

	it("retains title focus when an outcome arrives", async () => {
		const question = { ...waiting, title: "Which gate opens?", options: [{ label: "North gate", consequence: "Open the north entrance." }] };
		const answer: DecisionCall = { ...question, state: "in_progress", choice: "option", option: 1, delivery: "pending", standingEntryId: "dent_1" };
		serve([question]);
		const view = renderWith(<DecisionsView view="needs" callId="dec_1" />);
		await userEvent.click(await screen.findByRole("button", { name: "Keep open" }));
		await send("North gate", answer);
		const title = within(await card()).getByRole("heading", { name: "Answer saved" });
		act(() => title.focus());
		expect(title).toHaveFocus();
		serve([{ ...answer, state: "done", outcome: "Gate opened" }]);
		await view.refresh();
		await screen.findByText("Gate opened");
		expect(within(await card()).getByRole("heading", { name: "Answer saved" })).toHaveFocus();
	});

	it("removes the saved card when an answered question is withdrawn", async () => {
		const answer = { ...saved, title: "Which gate opens?", options: [{ label: "North gate", consequence: "Open the north entrance." }], option: 1 };
		serve([answer]);
		const view = callView();
		await card();
		serve([{ ...answer, state: "withdrawn", stateLabel: "Withdrawn" }]);
		await view.refresh();
		await screen.findByText("Withdrawn");
		noCard();
	});

	it("resets the counter after closing and reopening a question", async () => {
		const question = { ...waiting, title: "Which gate opens?", options: [{ label: "North gate", consequence: "Open the north entrance." }] };
		const answer: DecisionCall = { ...question, state: "in_progress", choice: "option", option: 1, delivery: "pending", standingEntryId: "dent_1" };
		serve([question]);
		const view = renderWith(<DecisionsView view="needs" callId="dec_1" />);
		await screen.findByText("1/1");
		await send("North gate", answer);
		await card();
		view.show(<DecisionsView view="needs" />);
		view.show(<DecisionsView view="needs" callId="dec_1" />);
		await card();
		expect(screen.queryByText(/^\d+\/\d+$/)).not.toBeInTheDocument();
	});
	it("takes the place of the choices once the answer is saved", async () => {
		serve([waiting]);
		callView();
		await send("After ten minutes", saved);
		const shown = await card();
		expect(within(shown).getByText("After ten minutes")).toBeInTheDocument();
		expect(within(shown).getByText(PENDING)).toBeInTheDocument();
		expect(options()).not.toBeInTheDocument();
		expect(screen.queryByText("At the first alert")).not.toBeInTheDocument();
		expect(screen.getByRole("heading", { level: 2, name: waiting.title })).toBeInTheDocument();
		expect(screen.queryByText(waiting.context)).not.toBeInTheDocument();
		expect(screen.queryByText("In progress")).not.toBeInTheDocument();
	});

	it.each<[string, Partial<DecisionCall>, DecisionMachine, string, boolean?]>([
		["on its way to the requester", {}, requester(false), PENDING],
		["not delivered while the requester has stopped", {}, requester(true), "Not delivered yet"],
		["not delivered while the requester is gone", {}, { kind: "ready", host: "local", workspaces: [{ id: "night-dome", sessions: [] }] }, "Not delivered yet"],
		["not delivered while the requester's agent has exited", {}, requester(false, "exited"), "Not delivered yet", true],
		["not delivered while the requester's activity has exited despite a working status", {}, requester(false, "working", { state: "exited" }), "Not delivered yet", true],
		["already delivered when the question is finished", { state: "done", outcome: "Finished", delivery: "sent", deliveredToName: "Quill" }, requester(false), "Sent to Quill"],
		["without a session when the question is finished", { state: "done", outcome: "Finished", delivery: "no_session" }, requester(true), "No session to carry this out"],
		["not delivered after an outcome is recorded", { outcome: "Finished" }, requester(false, "exited"), "Not delivered yet"],
		["not delivered after the question is retired", { retired: true }, requester(false, "exited"), "Not delivered yet"],
		["not delivered when an exited agent's session has ended", {}, requester(true, "exited"), "Not delivered yet"],
		["already delivered despite an exited agent", { delivery: "sent", deliveredToName: "Quill" }, requester(false, "exited"), "Sent to Quill"],
		["without a session despite an exited agent", { delivery: "no_session" }, requester(false, "exited"), "No session to carry this out"],
		["not delivered while the session list loads", {}, { kind: "checking" }, "Not delivered yet"],
		["not delivered while the session list cannot be read", {}, { kind: "error" }, "Not delivered yet"],
		["not delivered while the requester's machine is out of reach", {}, { kind: "offline", machine: "Workbench" }, "Not delivered yet"],
		["delivered to the requester", { delivery: "sent", deliveredToName: "Quill" }, requester(false), "Sent to Quill"],
		["delivered to the project's orchestrator instead", { delivery: "sent", deliveredToName: "Night dome orchestrator", deliveredFallback: true }, requester(true), "Sent to Night dome orchestrator instead"],
		["left with no session to take it", { delivery: "no_session" }, requester(true), "No session to carry this out"],
	])("says when the answer is %s", async (_state, delivery, machine, line, stoppedOwner = false) => {
		sessionMachine.current = machine;
		serve([{ ...saved, ...delivery }]);
		callView();
		const shown = await card();
		expect(shown.querySelector("[data-decision-receipt]")).toHaveTextContent(new RegExp(`^${line.replace(".", "\\.")}$`));
		expect(within(shown).getByText("After ten minutes")).toBeInTheDocument();
		const hint = within(shown).queryByText("Its agent is stopped; open the session to resume it.");
		if (stoppedOwner) expect(hint).toBeInTheDocument();
		else expect(hint).not.toBeInTheDocument();
	});

	it.each([
		["waits for", new Date().toISOString(), /^Not delivered yet · waiting for Field desk$/],
		["last heard from", "2026-11-18T08:00:00Z", /^Not delivered yet · Field desk last heard /],
	])("names the machine the answer %s when another one must deliver it", async (_state, lastHeardAt, line) => {
		sessionMachine.current = requester(false, "exited", undefined, "h_b");
		serve([{ ...saved, hostId: "h_b", machineLabel: "Field desk" }], { origins: [{ hostId: "h_b", machineLabel: "Field desk", lastHeardAt }] as DecisionSyncStatus["origins"] });
		callView();
		await card();
		await vi.waitFor(() => expect(document.querySelector("[data-decision-receipt]")).toHaveTextContent(line));
		expect(screen.queryByText("Its agent is stopped; open the session to resume it.")).not.toBeInTheDocument();
	});

	it.each([
		["local", "loading", true], ["local", "error", true], ["h_b", "loading", false], ["h_b", "error", false],
	] as const)("handles a stopped requester on %s while sync is %s", async (host, syncState, expected) => {
		sessionMachine.current = requester(false, "exited", undefined, host);
		serve([{ ...saved, hostId: host === "local" ? "h_a" : host }], {}, syncState);
		callView();
		const shown = await card();
		expect(getMock).toHaveBeenCalledWith("/api/v1/decision-sync/status", expect.anything());
		const hint = within(shown).queryByText("Its agent is stopped; open the session to resume it.");
		if (expected) expect(hint).toBeInTheDocument();
		else expect(hint).not.toBeInTheDocument();
	});

	it("follows the delivery as it happens", async () => {
		serve([saved]);
		const view = callView();
		expect(within(await card()).getByText(PENDING)).toBeInTheDocument();
		serve([{ ...saved, delivery: "sent", deliveredToName: "Quill" }]);
		await view.refresh();
		expect(within(await card()).getByText("Sent to Quill")).toBeInTheDocument();
		expect(screen.queryByText(PENDING)).not.toBeInTheDocument();
	});

	it.each<[string, Partial<DecisionCall>, DecisionMachine]>([
		["its requester is running", {}, requester(false)],
		["its requester has stopped", {}, requester(true)],
		["another machine had to deliver it", { hostId: "h_b", machineLabel: "Field desk" }, requester(false, "idle", undefined, "h_b")],
		["the reviewed result had changed", { delivery: "outdated" }, requester(false)],
	])("leaves the delivery line out of a finished question when %s", async (_why, change, machine) => {
		sessionMachine.current = machine;
		const call: DecisionCall = { ...finished, note: "Only for the north dome", ...change };
		serve([call], sameName(call.machineLabel!));
		callView();
		await screen.findByText(call.hostId!);
		expectNoDeliveryLine(await card(), ["After ten minutes", "Only for the north dome"]);
	});

	it("drops the line when a question whose answer reply was lost is finished", async () => {
		serve([waiting]);
		const view = callView();
		await userEvent.click(await screen.findByRole("button", { name: "Review After ten minutes" }));
		postMock.mockRejectedValue(new Error("connection reset"));
		getMock.mockRejectedValue(new Error("offline"));
		await userEvent.click(screen.getByRole("button", { name: "Send to Quill" }));
		await screen.findByText("Your answer may have been recorded. Check again before sending it.");
		serve([saved]);
		await view.refresh();
		expect(within(await card()).getByText(PENDING)).toBeInTheDocument();
		serve([finished]);
		await view.refresh();
		await screen.findByRole("region", { name: "Outcome" });
		expectNoDeliveryLine(await card(), ["After ten minutes"]);
		expect(postMock).toHaveBeenCalledTimes(1);
	});

	it("shows a note under the chosen answer", async () => {
		serve([{ ...saved, note: "Only for the north dome" }]);
		callView();
		const shown = await card();
		expect(within(shown).getByText("After ten minutes")).toBeInTheDocument();
		expect(within(shown).getByText("Only for the north dome")).toBeInTheDocument();
	});

	it("shows what was asked for instead, once, when no option was chosen", async () => {
		serve([{ ...saved, choice: "other", option: undefined, chosenLabel: "Something else", note: "Ring the bell instead" }]);
		callView();
		expect(within(await card()).getAllByText("Ring the bell instead")).toHaveLength(1);
		expect(screen.queryByText(/Something else/)).not.toBeInTheDocument();
	});

	it("keeps the review and its error, and claims nothing, when the save fails", async () => {
		serve([waiting]);
		callView();
		await userEvent.click(await screen.findByRole("button", { name: "Review After ten minutes" }));
		postMock.mockResolvedValue({ error: { code: "INTERNAL", message: "The ledger could not be written" }, response: { status: 500 } });
		await userEvent.click(screen.getByRole("button", { name: "Send to Quill" }));
		expect(await screen.findByRole("alert")).toHaveTextContent("The ledger could not be written");
		expect(screen.getByRole("heading", { name: "Review your answer" })).toBeInTheDocument();
		noCard();
	});

	it("claims nothing while it is unknown whether the answer was saved", async () => {
		serve([waiting]);
		callView();
		await userEvent.click(await screen.findByRole("button", { name: "Review After ten minutes" }));
		postMock.mockRejectedValue(new Error("connection reset"));
		getMock.mockRejectedValue(new Error("offline"));
		await userEvent.click(screen.getByRole("button", { name: "Send to Quill" }));
		expect(await screen.findByText("Your answer may have been recorded. Check again before sending it.")).toBeInTheDocument();
		noCard();
	});

	it("moves focus to the card after Send", async () => {
		serve([waiting]);
		callView();
		await send("After ten minutes", saved);
		expect(within(await card()).getByRole("heading", { name: "Answer saved" })).toHaveFocus();
	});

	it("leaves focus where the person has already moved it", async () => {
		serve([waiting]);
		renderWith(<><input aria-label="Elsewhere" /><DecisionCallPanel callId="dec_1" layout="page" reviewFirstAnswer /></>);
		await userEvent.click(await screen.findByRole("button", { name: "Review After ten minutes" }));
		let answered = (_result: { data: DecisionCall }) => {};
		postMock.mockReturnValue(new Promise((resolve) => { answered = resolve; }));
		await userEvent.click(screen.getByRole("button", { name: "Send to Quill" }));
		await userEvent.click(screen.getByRole("textbox", { name: "Elsewhere" }));
		serve([saved]);
		await act(async () => answered({ data: saved }));
		await card();
		expect(screen.getByRole("textbox", { name: "Elsewhere" })).toHaveFocus();
	});

	it("does not take focus when an answered call is opened", async () => {
		serve([saved]);
		callView();
		expect(within(await card()).getByRole("heading", { name: "Answer saved" })).not.toHaveFocus();
	});

	it("changes the answer from below the card, then shows the new one", async () => {
		serve([saved]);
		callView();
		const shown = await card();
		const change = screen.getByRole("button", { name: "Change answer" });
		expect(shown).not.toContainElement(change);
		expect(shown.compareDocumentPosition(change) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		await userEvent.click(change);
		noCard();
		expect(options()).toBeInTheDocument();
		expect(screen.getByText(waiting.context)).toBeInTheDocument();
		const next: DecisionCall = { ...saved, option: 1, chosenLabel: "At the first alert", standingEntryId: "dent_2" };
		postMock.mockResolvedValue({ data: next });
		serve([next]);
		await userEvent.click(screen.getByRole("button", { name: "Choose: At the first alert" }));
		expect(within(await card()).getByText("At the first alert")).toBeInTheDocument();
		expect(screen.queryByText("After ten minutes")).not.toBeInTheDocument();
		expect(postMock.mock.calls[0]![1].body).toEqual({ choice: "option", option: 1 });
	});

	it("lists every pick of a several-option answer and marks them all when it is changed", async () => {
		const several: DecisionCall = { ...saved, choice: "several", option: undefined, chosenOptions: [1, 2], chosenLabel: "At the first alert; After ten minutes" };
		serve([several]);
		callView();
		const items = within(await card()).getAllByRole("listitem");
		expect(items.map((item) => item.textContent)).toEqual(["At the first alert", "After ten minutes"]);
		await userEvent.click(screen.getByRole("button", { name: "Change answer" }));
		expect(within(options()!).getAllByRole("listitem").map((item) => item.dataset.chosen)).toEqual(["true", "true"]);
	});

	it("comes back when the person keeps the answer after all", async () => {
		serve([saved]);
		callView();
		await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
		await userEvent.click(screen.getByRole("button", { name: "Keep this answer" }));
		expect(within(await card()).getByText("After ten minutes")).toBeInTheDocument();
		expect(postMock).not.toHaveBeenCalled();
	});

	it("records the outcome from below the card, which then stays above it", async () => {
		serve([{ ...saved, delivery: "sent", deliveredToName: "Quill" }]);
		callView();
		const record = await screen.findByRole("button", { name: "Record the outcome yourself" });
		expect(await card()).not.toContainElement(record);
		await userEvent.click(record);
		await userEvent.type(screen.getByLabelText("What happened"), "The dome closed on time");
		const done: DecisionCall = { ...saved, delivery: "sent", deliveredToName: "Quill", state: "done", stateLabel: "Done", outcome: "The dome closed on time", outcomeAt: "2026-11-18T11:00:00Z" };
		postMock.mockResolvedValue({ data: done });
		serve([done]);
		await userEvent.click(screen.getByRole("button", { name: "Record outcome" }));
		const outcome = await screen.findByRole("region", { name: "Outcome" });
		expect(outcome).toHaveTextContent("The dome closed on time");
		const shown = await card();
		expect(within(shown).getByText("After ten minutes")).toBeInTheDocument();
		expect(within(shown).getByText("Sent to Quill")).toBeInTheDocument();
		expect(shown.compareDocumentPosition(outcome) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(options()).not.toBeInTheDocument();
		expect(screen.getByText("Done")).toBeInTheDocument();
	});

	it("is not shown for a question closed without an answer", async () => {
		serve([{ ...waiting, state: "withdrawn", stateLabel: "Withdrawn" }]);
		callView();
		expect(await screen.findByText("Withdrawn")).toBeInTheDocument();
		expect(options()).toBeInTheDocument();
		noCard();
	});

	it.each([
		["beside the board", {}],
		["in the list", { view: "list" as const }],
		["in a decision's own tab", { view: "needs" as const, tab: "dec_1" }],
	])("leaves the answered call %s as it was, with its options", async (_place, place) => {
		window.localStorage.setItem(DECISION_TABS_STORAGE_KEY, JSON.stringify("tab" in place ? ["dec_1"] : []));
		serve([saved]);
		renderWith(<DecisionsView callId="dec_1" {...place} />);
		const panel = await screen.findByRole("complementary", { name: "Decision" });
		expect(await within(panel).findByText("Chosen")).toBeInTheDocument();
		expect(within(panel).getByText("Not delivered yet")).toBeInTheDocument();
		noCard();
	});
});

describe("the progress counter after an answer is saved", () => {
	const first = waiting;
	const second: DecisionCall = { ...waiting, id: "dec_2", title: "When should the dome close for wind?", raisedAt: "2026-11-18T10:00:00Z" };
	const counter = () => screen.queryByText(/^\d+\/\d+$/)?.textContent;

	it("stays with the card, and the next question still opens a moment later", async () => {
		serve([first, second]);
		const view = renderWith(<DecisionsView view="needs" callId="dec_1" />);
		await screen.findByText("1/2");
		await send("After ten minutes", saved, [second]);
		await card();
		expect(counter()).toBe("1/2");
		navigateMock.mockClear();
		await settle(DECISION_RECEIPT_MS + 150);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "dec_2" } });
		expect(counter()).toBe("1/2");

		view.show(<DecisionsView view="needs" callId="dec_2" />);
		await screen.findByRole("heading", { level: 2, name: second.title });
		expect(counter()).toBe("2/2");
		noCard();
		await send("After ten minutes", { ...saved, id: "dec_2", title: second.title }, [saved]);
		await card();
		expect(counter()).toBe("2/2");
	});

	it("stays for a single question", async () => {
		serve([first]);
		renderWith(<DecisionsView view="needs" callId="dec_1" />);
		await screen.findByText("1/1");
		await send("After ten minutes", saved);
		await card();
		expect(counter()).toBe("1/1");
	});

	it("is not made up for a call that was already answered when it was opened", async () => {
		serve([saved, second]);
		renderWith(<DecisionsView view="needs" callId="dec_1" />);
		await card();
		expect(counter()).toBeUndefined();
	});

	it("goes when the question is closed without an answer", async () => {
		serve([first, second]);
		const view = renderWith(<DecisionsView view="needs" callId="dec_1" />);
		await screen.findByText("1/2");
		serve([{ ...first, state: "withdrawn", stateLabel: "Withdrawn" }, second]);
		await view.refresh();
		await screen.findByText("Withdrawn");
		expect(counter()).toBeUndefined();
	});
});

describe("Continue on a question kept open", () => {
	const second: DecisionCall = { ...waiting, id: "dec_2", title: "When should the dome close for wind?", raisedAt: "2026-11-18T10:00:00Z" };
	const third: DecisionCall = { ...waiting, id: "dec_3", title: "When should the dome close for snow?", raisedAt: "2026-11-18T11:00:00Z" };
	const goOn = () => screen.queryByRole("button", { name: "Continue" });
	const open = (id?: string) => <DecisionsView view="needs" callId={id} />;
	async function keepAndSend(others: DecisionCall[]) {
		serve([waiting, ...others]);
		const view = renderWith(open("dec_1"));
		await userEvent.click(await screen.findByRole("button", { name: "Keep open" }));
		await send("After ten minutes", saved, others);
		await card();
		return view;
	}

	it("shows below the card once the answer is saved, and nothing moves by itself", async () => {
		serve([waiting, second]);
		renderWith(open("dec_1"));
		await userEvent.click(await screen.findByRole("button", { name: "Keep open" }));
		expect(goOn()).not.toBeInTheDocument();
		await userEvent.click(await screen.findByRole("button", { name: "Review After ten minutes" }));
		expect(goOn()).not.toBeInTheDocument();
		postMock.mockResolvedValue({ data: saved });
		serve([saved, second]);
		await userEvent.click(screen.getByRole("button", { name: /^Send/ }));
		const shown = await card();
		expect(shown).not.toContainElement(goOn());
		expect(shown.compareDocumentPosition(goOn()!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		navigateMock.mockClear();
		await settle(DECISION_RECEIPT_MS + 150);
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("is not there for a question that was not kept open", async () => {
		serve([waiting, second]);
		renderWith(open("dec_1"));
		await screen.findByText("1/2");
		await send("After ten minutes", saved, [second]);
		await card();
		expect(goOn()).not.toBeInTheDocument();
	});

	it("opens the question that has waited longest, with its number and focus on its title", async () => {
		const view = await keepAndSend([third, second]);
		navigateMock.mockClear();
		// From the card's title, Tab reaches Change answer and then Continue. Without layout the board's
		// resize handle takes the focus of every click, so it starts there by hand; the browser test covers Send.
		act(() => screen.getByRole("heading", { name: "Answer saved" }).focus());
		await userEvent.tab();
		expect(screen.getByRole("button", { name: "Change answer" })).toHaveFocus();
		await userEvent.tab();
		expect(goOn()).toHaveFocus();
		await userEvent.keyboard("{Enter}");
		expect(navigateMock).toHaveBeenCalledTimes(1);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "dec_2" } });
		view.show(open("dec_2"));
		expect(await screen.findByRole("heading", { level: 2, name: second.title })).toHaveFocus();
		expect(screen.getByText("2/3")).toBeInTheDocument();
		expect(goOn()).not.toBeInTheDocument();
	});

	it("says nothing needs the person when no question is left, with focus there", async () => {
		const view = await keepAndSend([]);
		navigateMock.mockClear();
		await userEvent.click(goOn()!);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs" } });
		view.show(open());
		expect(await screen.findByRole("heading", { level: 2, name: "Nothing needs you" })).toHaveFocus();
	});

	it("stays, focus included, and still works when the outcome arrives while the card shows", async () => {
		const view = await keepAndSend([second]);
		act(() => goOn()!.focus());
		const done: DecisionCall = { ...saved, state: "done", stateLabel: "Done", outcome: "The dome closed on time", outcomeAt: "2026-11-18T11:00:00Z" };
		serve([done, second]);
		await view.refresh();
		const outcome = await screen.findByRole("region", { name: "Outcome" });
		expect((await card()).compareDocumentPosition(goOn()!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(goOn()!.compareDocumentPosition(outcome) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(goOn()).toHaveFocus();
		navigateMock.mockClear();
		await userEvent.keyboard("{Enter}");
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "dec_2" } });
		view.show(open("dec_2"));
		expect(await screen.findByRole("heading", { level: 2, name: second.title })).toHaveFocus();
	});

	it("ignores the second click of a double click that began on Send", async () => {
		await keepAndSend([second]);
		navigateMock.mockClear();
		fireEvent.click(goOn()!, { detail: 2 });
		expect(navigateMock).not.toHaveBeenCalled();
		fireEvent.click(goOn()!, { detail: 1 });
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "dec_2" } });
	});

	it("does not take the focus when the question is kept open again", async () => {
		await keepAndSend([second]);
		act(() => goOn()!.focus());
		// Closed without moving the focus, as a keyboard shortcut would.
		act(() => screen.getByRole("button", { name: `Close ${waiting.title}` }).click());
		expect(goOn()).not.toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Keep open" }));
		expect(goOn()).toBeInTheDocument();
		expect(goOn()).not.toHaveFocus();
	});

	it("is not there with an outcome when the question was not kept open", async () => {
		serve([{ ...saved, state: "done", stateLabel: "Done", outcome: "The dome closed on time", outcomeAt: "2026-11-18T11:00:00Z" }, second]);
		renderWith(open("dec_1"));
		await card();
		expect(goOn()).not.toBeInTheDocument();
	});

	it("goes while the answer is being changed, and when the question is no longer kept", async () => {
		await keepAndSend([second]);
		await userEvent.click(screen.getByRole("button", { name: "Change answer" }));
		expect(goOn()).not.toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Keep this answer" }));
		expect(goOn()).toBeInTheDocument();
		navigateMock.mockClear();
		await userEvent.click(screen.getByRole("button", { name: `Close ${waiting.title}` }));
		expect(goOn()).not.toBeInTheDocument();
		await card();
		expect(navigateMock).not.toHaveBeenCalled();
	});
});
