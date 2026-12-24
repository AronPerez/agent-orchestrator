import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { decisionKeys, type DecisionCall, type DecisionHistoryEntry } from "../lib/decision-inbox";

const { getMock, postMock } = vi.hoisted(() => ({ getMock: vi.fn(), postMock: vi.fn() }));
vi.mock("../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET: getMock, POST: postMock }) }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn(), useRouter: () => ({}) }));
vi.mock("../hooks/useDecisionSessionTarget", () => ({ useDecisionMachine: () => ({ kind: "checking" }) }));

import { DecisionCallPanel, type DecisionCallPanelProps } from "./DecisionCallPanel";
import { TooltipProvider } from "./ui/tooltip";

const call: DecisionCall = {
	id: "dec_1",
	link: "ao://decisions/dec_1",
	state: "needs_you",
	stateLabel: "Needs you",
	title: "Which checks should run first?",
	context: "The release needs checks.",
	options: [
		{ label: "Unit tests", consequence: "Takes a minute.", recommended: true },
		{ label: "Browser tests", consequence: "Takes ten minutes." },
		{ label: "Load test", consequence: "Takes an hour." },
	],
	links: [],
	choose: "several",
	projectId: "demo",
	projectName: "demo",
	streamSessionId: "s",
	streamName: "stream",
	hostId: "h_a",
	machineLabel: "laptop",
	ownerSessionId: "w-1",
	ownerSessionName: "worker 1",
	raisedAt: "2026-11-18T09:00:00Z",
	retired: false,
	changedAfterClose: false,
};

const answered: DecisionCall = {
	...call,
	state: "in_progress",
	stateLabel: "In progress",
	choice: "several",
	chosenOptions: [1, 3],
	chosenLabel: "Unit tests; Load test",
	standingEntryId: "e2",
	delivery: "sent",
	deliveredToName: "worker 1",
};

function serve(next: DecisionCall, history: DecisionHistoryEntry[] = []) {
	getMock.mockImplementation((path: string) => Promise.resolve({
		data: path === "/api/v1/decisions/board" ? { calls: [], needsYouCount: 0, servingHostId: next.hostId, doneSince: "2026-11-11T12:00:00Z" }
			: path === "/api/v1/decisions" ? { calls: [] }
				: path === "/api/v1/decision-sync/status" ? { hostId: next.hostId, peers: [], origins: [], conflicts: [] } : { call: next, history },
		response: { status: 200 },
	}));
}

function renderPanel(options: Pick<DecisionCallPanelProps, "reviewFirstAnswer"> = {}) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const panel = (callId: string) => <QueryClientProvider client={client}><TooltipProvider><DecisionCallPanel callId={callId} onClose={vi.fn()} {...options} /></TooltipProvider></QueryClientProvider>;
	const view = render(panel(call.id));
	return { ...view, client, show: (callId: string) => view.rerender(panel(callId)) };
}

const box = (label: string) => screen.getByRole("checkbox", { name: `Choose: ${label}` });
const sent = () => postMock.mock.calls.at(-1)?.[1]?.body;

beforeEach(() => {
	sessionStorage.clear();
	getMock.mockReset();
	postMock.mockReset().mockResolvedValue({ data: answered });
	serve(call);
});

describe("a call raised to take several options", () => {
	it("has a box on each option and one send button, off until something is ticked", async () => {
		renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		const options = screen.getByRole("list", { name: "Options" });
		expect(within(options).getAllByRole("checkbox")).toHaveLength(3);
		expect(within(options).queryByRole("button")).toBeNull();
		expect(screen.getByRole("button", { name: "Send decision" })).toBeDisabled();
		// Shade means ticked, so the recommendation has none before it is.
		for (const item of within(options).getAllByRole("listitem")) expect(item).not.toHaveClass("bg-interactive-hover");
	});

	it("sends every ticked option in the order of the call and hides Something else meanwhile", async () => {
		renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		await userEvent.click(box("Load test"));
		await userEvent.click(box("Unit tests"));
		expect(screen.queryByRole("button", { name: "Something else" })).toBeNull();
		expect(box("Unit tests").closest("li")).toHaveClass("bg-interactive-hover");
		await userEvent.click(screen.getByRole("button", { name: "Send decision" }));
		await waitFor(() => expect(sent()).toEqual({ choice: "several", options: [1, 3] }));
	});

	it("sends one ticked option as an ordinary one-option answer", async () => {
		renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		await userEvent.click(box("Browser tests"));
		await userEvent.click(screen.getByRole("button", { name: "Send decision" }));
		await waitFor(() => expect(sent()).toEqual({ choice: "option", option: 2 }));
	});

	it("shows Something else again once nothing is ticked", async () => {
		renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		await userEvent.click(box("Unit tests"));
		await userEvent.click(box("Unit tests"));
		expect(screen.getByRole("button", { name: "Something else" })).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Send decision" })).toBeDisabled();
	});

	it("reads every ticked option back before sending from Needs you", async () => {
		renderPanel({ reviewFirstAnswer: true });
		await screen.findByRole("heading", { level: 2, name: call.title });
		await userEvent.click(box("Unit tests"));
		await userEvent.click(box("Load test"));
		await userEvent.click(screen.getByRole("button", { name: "Review choice" }));
		const review = screen.getByRole("region", { name: "Review your answer" });
		for (const text of ["Unit tests", "Takes a minute.", "Load test", "Takes an hour."]) expect(within(review).getByText(text)).toBeInTheDocument();
		expect(within(review).queryByText("Browser tests")).toBeNull();
		expect(postMock).not.toHaveBeenCalled();

		await userEvent.click(within(review).getByRole("button", { name: "Back to choices" }));
		expect(box("Load test")).toBeChecked();
		expect(screen.getByRole("button", { name: "Review choice" })).toHaveFocus();

		await userEvent.click(screen.getByRole("button", { name: "Review choice" }));
		await userEvent.click(within(screen.getByRole("region", { name: "Review your answer" })).getByRole("button", { name: /Send/ }));
		await waitFor(() => expect(sent()).toEqual({ choice: "several", options: [1, 3], onlyWhileNeedsYou: true }));
	});

	it("starts a changed answer from the ticked boxes and sends only a difference", async () => {
		serve(answered);
		renderPanel();
		await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
		expect(box("Unit tests")).toBeChecked();
		expect(box("Browser tests")).not.toBeChecked();
		expect(box("Load test")).toBeChecked();
		expect(screen.getByRole("button", { name: "Send decision" })).toBeDisabled();
		await userEvent.click(box("Load test"));
		await userEvent.click(screen.getByRole("button", { name: "Send decision" }));
		await waitFor(() => expect(sent()).toEqual({ choice: "option", option: 1 }));
	});

	it("does not carry ticks over to another call", async () => {
		const view = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		await userEvent.click(box("Unit tests"));
		const other = { ...call, id: "dec_2", title: "Which reports?" };
		// Already read, so the panel is reused instead of starting over.
		view.client.setQueryData(decisionKeys.detail("dec_2"), { call: other, history: [] });
		serve(other);
		view.show("dec_2");
		await screen.findByRole("heading", { level: 2, name: "Which reports?" });
		for (const item of screen.getAllByRole("checkbox")) expect(item).not.toBeChecked();
	});

	it.each([
		["takes one answer", undefined],
		["may take several if the person asks", "any" as const],
	])("keeps the one-press buttons on a call that %s", async (_, choose) => {
		serve({ ...call, choose });
		renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		expect(screen.queryByRole("checkbox")).toBeNull();
		expect(screen.getByRole("button", { name: "Choose: Unit tests" })).toBeEnabled();
		cleanup();
	});
});

describe("an answer with several options", () => {
	it("marks every chosen option and names them in history", async () => {
		serve(answered, [{ id: "e2", kind: "answered", choice: "several", options: [1, 3], authorKind: "person", writtenAt: "2026-11-18T10:00:00Z", hostId: "h_a" }]);
		renderPanel();
		await screen.findByRole("button", { name: "Change answer" });
		const options = within(screen.getByRole("list", { name: "Options" })).getAllByRole("listitem");
		expect(options.map((item) => item.dataset.chosen)).toEqual(["true", undefined, "true"]);
		await userEvent.click(screen.getByRole("button", { name: "History" }));
		expect(within(screen.getByRole("list", { name: "History" })).getByText(/Unit tests; Load test/)).toBeInTheDocument();
	});
});
