import { createHash } from "node:crypto";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, fireEvent, render, renderHook, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi, onTestFinished } from "vitest";
import { decisionKeys, type DecisionCall, type DecisionHistoryEntry } from "../lib/decision-inbox";
import { resolveDecisionMachine } from "../lib/decision-session-target";
import * as sessionNavigation from "../lib/use-session-link-navigation";

const { getMock, postMock, openExternalMock } = vi.hoisted(() => ({ getMock: vi.fn(), postMock: vi.fn(), openExternalMock: vi.fn() }));
vi.mock("../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET: getMock, POST: postMock }) }));
vi.mock("../lib/external-link-policy", async (importOriginal) => ({ ...await importOriginal<typeof import("../lib/external-link-policy")>(), openLinkInSystemBrowser: openExternalMock }));
const { navigateMock, sessionMachine } = vi.hoisted(() => ({
	navigateMock: vi.fn(),
	sessionMachine: { current: { kind: "checking" } as import("../lib/decision-session-target").DecisionMachine },
}));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigateMock, useRouter: () => ({}) }));
vi.mock("../hooks/useDecisionSessionTarget", () => ({ useDecisionMachine: () => sessionMachine.current }));

import { useDecisionBoard } from "../hooks/useDecisionInbox";
import { DECISION_RECEIPT_MS } from "./DecisionCallActions";
import { DecisionCallPanel, type DecisionCallPanelProps } from "./DecisionCallPanel";
import { appI18n } from "../i18n";
import { TooltipProvider } from "./ui/tooltip";

const call: DecisionCall = {
	id: "dec_1",
	link: "ao://decisions/dec_1",
	state: "in_progress",
	stateLabel: "In progress",
	title: "Which auth scheme for the Nango proxy?",
	context: "The Power BI connector needs to call Nango for each tenant.",
	options: [
		{ label: "OAuth client credentials", consequence: "One app registration per tenant.", recommended: true },
		{ label: "Per-tenant API keys", consequence: "Customers rotate keys by hand." },
	],
	links: [
		{ label: "Nango docs", url: "https://docs.nango.dev/auth" },
		{ label: "Local file", url: "file:///etc/passwd" },
	],
	projectId: "cloud",
	projectName: "skyvern-cloud",
	streamSessionId: "nango",
	streamName: "Power BI and Nango",
	hostId: "h_a",
	machineLabel: "mac-mini",
	ownerSessionId: "w-5512",
	ownerSessionName: "worker 5512",
	raisedAt: "2026-11-18T09:00:00Z",
	choice: "option",
	option: 1,
	chosenLabel: "OAuth client credentials",
	delivery: "sent",
	deliveredToName: "worker 5512",
	retired: false,
	changedAfterClose: true,
};

const at = (minute: number) => `2026-11-18T10:${String(minute).padStart(2, "0")}:00Z`;
const entry = (overrides: Partial<DecisionHistoryEntry> & { id: string; kind: string }): DecisionHistoryEntry => ({
	writtenAt: at(0),
	hostId: "h_a",
	authorKind: "person",
	...overrides,
});

const history: DecisionHistoryEntry[] = [
	entry({ id: "e1", kind: "raised", authorKind: "session", authorSession: "w-5512", writtenAt: at(1) }),
	entry({ id: "e2", kind: "answered", choice: "option", option: 2, authorSurface: "mobile", writtenAt: at(2) }),
	entry({ id: "e3", kind: "answered", choice: "other", note: "Use the vault instead", authorSurface: "desktop", writtenAt: at(3) }),
	entry({ id: "e4", kind: "dismissed", note: "Not needed", authorSurface: "cli", writtenAt: at(4) }),
	entry({ id: "e5", kind: "delivered", authorKind: "system", status: "sent", sessionName: "worker 5512", writtenAt: at(5) }),
	entry({ id: "e6", kind: "delivered", authorKind: "system", status: "sent", sessionName: "orchestrator", fallback: true, writtenAt: at(6) }),
	entry({ id: "e7", kind: "delivered", authorKind: "system", status: "no_session", writtenAt: at(7) }),
	entry({ id: "e8", kind: "outcome", authorKind: "session", authorSession: "w-5512", text: "Shipped", link: "https://github.com/acme/app/pull/412", writtenAt: at(8) }),
	entry({ id: "e9", kind: "withdrawn", authorKind: "session", authorSession: "w-5512", writtenAt: at(9) }),
	entry({ id: "e10", kind: "retired", retired: true, authorSurface: "desktop", writtenAt: at(10) }),
	entry({ id: "e11", kind: "retired", retired: false, authorSurface: "desktop", writtenAt: at(11) }),
	entry({ id: "e12", kind: "asked", authorSurface: "desktop", writtenAt: at(12) }),
];

function renderPanel(callId = "dec_1", onClose = vi.fn(), client = new QueryClient({ defaultOptions: { queries: { retry: false } } }), onAnswered?: () => void, options: Pick<DecisionCallPanelProps, "showProjectLink" | "reviewFirstAnswer"> = {}) {
	const view = render(<QueryClientProvider client={client}><TooltipProvider><DecisionCallPanel callId={callId} onClose={onClose} onAnswered={onAnswered} {...options} /></TooltipProvider></QueryClientProvider>);
	return { ...view, onClose, client };
}

beforeEach(() => {
	sessionStorage.clear();
	getMock.mockReset().mockResolvedValue({ data: { call, history }, response: { status: 200 } });
	postMock.mockReset().mockResolvedValue({ data: call });
	navigateMock.mockReset();
	sessionMachine.current = { kind: "checking" };
	openExternalMock.mockReset();
});

function serve(next: DecisionCall, entries: DecisionHistoryEntry[] = history) {
	getMock.mockImplementation((path: string) => Promise.resolve({
		data: path === "/api/v1/decisions/board" ? { calls: [], needsYouCount: 0, servingHostId: next.hostId, doneSince: "2026-11-11T12:00:00Z" }
			: path === "/api/v1/decisions" ? { calls: [] }
				: path === "/api/v1/decision-sync/status" ? { hostId: next.hostId, peers: [], origins: [], conflicts: [] } : { call: next, history: entries },
		response: { status: 200 },
	}));
}

/** History starts closed; its entries are drawn once it is opened. */
async function openHistory(): Promise<HTMLElement> {
	await userEvent.click(await screen.findByRole("button", { name: "History" }));
	return screen.getByRole("list", { name: "History" });
}

/** The sentence naming the session, whose name is drawn apart from the words around it. */
const sentence = (text: string) => (_: string, element: Element | null) => element?.tagName === "P" && element.textContent === text;

describe("DecisionCallPanel", () => {
	it("says under an open remote call's machine when answers reach it", async () => {
		const syncStatus = { hostId: "h_me", machineLabel: "laptop", peers: [], conflicts: [], origins: [{ hostId: "h_a", machineLabel: "mac-mini", lastHeardAt: "2026-11-18T09:00:00Z" }] };
		const respond = (next: DecisionCall) => getMock.mockImplementation((path: string) => Promise.resolve(path === "/api/v1/decision-sync/status"
			? { data: syncStatus, response: { status: 200 } }
			: { data: { call: next, history }, response: { status: 200 } }));
		respond(call);
		renderPanel();
		const details = await screen.findByRole("region", { name: "Request details" });
		const line = await within(details).findByText("On mac-mini. Answers reach it when it syncs.");
		expect(within(details).getByText("Machine").nextElementSibling).toContainElement(line);
	});

	it("shows no origin line for this computer's call or a closed remote call", async () => {
		const own = { hostId: "h_a", machineLabel: "mac-mini", peers: [], conflicts: [], origins: [] };
		getMock.mockImplementation((path: string) => Promise.resolve(path === "/api/v1/decision-sync/status"
			? { data: own, response: { status: 200 } }
			: { data: { call, history }, response: { status: 200 } }));
		const view = renderPanel();
		await screen.findByText(call.title);
		expect(view.container.querySelector("[data-decision-origin-line]")).toBeNull();
	});

	it("names the project, work stream, session and machine in the request's details", async () => {
		const view = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		const raisedBy = view.container.querySelector<HTMLElement>("[data-decision-raised-by]")!;
		expect(within(raisedBy).getByText("Project").nextElementSibling).toHaveTextContent("skyvern-cloudPower BI and Nango");
		expect(within(raisedBy).getByText("Session").nextElementSibling).toHaveTextContent("worker 5512w-5512");
		expect(within(raisedBy).getByText("Machine").nextElementSibling).toHaveTextContent("mac-mini");
		expect(screen.queryByText("Checking session…")).not.toBeInTheDocument();
		expect(screen.getByText("In progress")).toBeInTheDocument();
		expect(screen.getByText("Changed after it closed")).toBeInTheDocument();
		expect(screen.getByText(call.context)).toBeInTheDocument();
		expect(screen.getByRole("complementary", { name: "Decision" })).toBeInTheDocument();
	});

	it("shows the options side by side with the recommendation in words and the standing pick marked", async () => {
		renderPanel();
		const answer = await screen.findByRole("region", { name: "Your decision" });
		const items = within(within(answer).getByRole("list", { name: "Options" })).getAllByRole("listitem");
		expect(items.map((item) => item.hasAttribute("data-chosen"))).toEqual([true, false]);
		expect(within(items[0]!).getByText("Recommended")).toBeInTheDocument();
		expect(within(items[0]!).getByText("Chosen")).toBeInTheDocument();
		expect(within(answer).queryByRole("button", { name: /^Choose:/ })).not.toBeInTheDocument();
		expect(within(answer).getByRole("button", { name: "Change answer" })).toBeInTheDocument();
	});

	it("puts the context first, then the recommended option, then the options", async () => {
		serve({ ...call, state: "needs_you", stateLabel: "Needs you", choice: undefined, option: undefined, chosenLabel: undefined, delivery: undefined, changedAfterClose: false });
		const view = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		const recommended = view.container.querySelector("[data-decision-recommended]")!;
		expect(recommended).toHaveTextContent("RecommendedOAuth client credentials");
		const options = screen.getByRole("list", { name: "Options" });
		const context = screen.getByText(call.context);
		expect(context.compareDocumentPosition(recommended) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(recommended.compareDocumentPosition(options) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	});

	it("gives the reason for the recommendation when the call carries one, and nothing in its place when it does not", async () => {
		const waiting: DecisionCall = { ...call, state: "needs_you", stateLabel: "Needs you", choice: undefined, option: undefined, chosenLabel: undefined, delivery: undefined, changedAfterClose: false };
		serve({ ...waiting, recommendWhy: "Rotating one secret per tenant is cheaper than keys." });
		const view = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		const recommended = view.container.querySelector("[data-decision-recommended]")!;
		expect(recommended).toHaveTextContent("RecommendedOAuth client credentialsRotating one secret per tenant is cheaper than keys.");
		view.unmount();

		serve(waiting);
		const plain = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		expect(plain.container.querySelector("[data-decision-recommended]")).toHaveTextContent(/^RecommendedOAuth client credentials$/);
	});

	it("keeps the reason for the recommendation once the call is answered, on the recommended option", async () => {
		const reason = "Rotating one secret per tenant is cheaper than keys.";
		const waiting: DecisionCall = { ...call, state: "needs_you", stateLabel: "Needs you", choice: undefined, option: undefined, chosenLabel: undefined, delivery: undefined, changedAfterClose: false, recommendWhy: reason };
		serve(waiting);
		const view = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		// While it waits, the line above the options shows it, once; the recommended Choose button still gives it.
		expect(screen.getAllByText(reason, { exact: false }).filter((element) => !element.closest("[hidden]"))).toHaveLength(1);
		expect(screen.getByRole("button", { name: "Choose: OAuth client credentials" })).toHaveAccessibleDescription(`One app registration per tenant. Recommended: ${reason}`);
		view.unmount();

		serve({ ...call, standingEntryId: "dent_answer", changedAfterClose: false, recommendWhy: reason });
		const answered = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		expect(answered.container.querySelector("[data-decision-recommended]")).toBeNull();
		expect(screen.getByText(`Recommended: ${reason}`)).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Change answer" }));
		expect(screen.getByText(`Recommended: ${reason}`)).toBeInTheDocument();
		answered.unmount();

		serve({ ...call, state: "done", stateLabel: "Done", outcome: "Shipped", changedAfterClose: false, recommendWhy: reason });
		renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		expect(screen.getByText(`Recommended: ${reason}`)).toBeInTheDocument();
	});

	it("shows no recommendation line when no option is recommended", async () => {
		serve({ ...call, state: "needs_you", stateLabel: "Needs you", choice: undefined, option: undefined, chosenLabel: undefined, options: call.options.map((option) => ({ ...option, recommended: false })) });
		const view = renderPanel();
		await screen.findByRole("list", { name: "Options" });
		expect(view.container.querySelector("[data-decision-recommended]")).toBeNull();
		expect(screen.queryByText("Recommended")).not.toBeInTheDocument();
	});

	it("drops the recommendation line once the call is answered, keeping it on the option", async () => {
		const view = renderPanel();
		const options = await screen.findByRole("list", { name: "Options" });
		expect(view.container.querySelector("[data-decision-recommended]")).toBeNull();
		expect(within(options).getByText("Recommended")).toBeInTheDocument();
	});

	it("shows a closed call's options without buttons, the final pick marked", async () => {
		serve({ ...call, state: "done", stateLabel: "Done", outcome: "Shipped", changedAfterClose: false });
		renderPanel();
		const options = await screen.findByRole("list", { name: "Options" });
		const items = within(options).getAllByRole("listitem");
		expect(items.map((item) => item.hasAttribute("data-chosen"))).toEqual([true, false]);
		expect(screen.queryByRole("button", { name: /^Choose:/ })).not.toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Change answer" })).not.toBeInTheDocument();
		// What happened is read before anything can be done about the call.
		const outcome = screen.getByRole("region", { name: "Outcome" });
		expect(within(outcome).getByRole("heading", { level: 3, name: "Outcome" })).toBeInTheDocument();
		expect(within(outcome).getByText("Shipped")).toBeInTheDocument();
		const retire = screen.getByRole("button", { name: "Mark no longer applies" });
		expect(options.compareDocumentPosition(outcome) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		expect(outcome.compareDocumentPosition(retire) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	});

	it("says a call closed because its session ended was not carried out, in muted text rather than as an outcome", async () => {
		const closedText = "Session ended. No outcome was recorded.";
		serve({ ...call, state: "done", stateLabel: "Done", outcome: closedText, outcomeReason: "session_ended", changedAfterClose: false }, [
			...history.slice(0, 2),
			entry({ id: "e5", kind: "delivered", authorKind: "system", status: "sent", sessionName: "worker 5512", writtenAt: at(5) }),
			entry({ id: "e8", kind: "outcome", authorKind: "system", text: closedText, reason: "session_ended", writtenAt: at(8) }),
		]);
		renderPanel();
		const outcome = await screen.findByRole("region", { name: "Outcome" });
		const line = within(outcome).getByText(closedText);
		expect(line).toHaveClass("text-muted-foreground");
		expect(line).not.toHaveClass("font-medium");
		const historyList = await openHistory();
		expect(within(historyList).getByText(closedText)).toBeInTheDocument();
		expect(within(historyList).queryByText(`Outcome: ${closedText}`)).not.toBeInTheDocument();
	});

	it("opens only web links, through the system browser", async () => {
		renderPanel();
		await userEvent.click(await screen.findByRole("link", { name: /^Nango docs/ }));
		expect(openExternalMock).toHaveBeenCalledWith("https://docs.nango.dev/auth");
		expect(screen.queryByRole("link", { name: "Local file" })).not.toBeInTheDocument();
		expect(screen.getByText("Local file")).toBeInTheDocument();
	});

	it("tells the whole history: who did what, from where, and when", async () => {
		renderPanel();
		const list = await openHistory();
		const lines = within(list).getAllByRole("listitem");
		expect(lines.map((line) => line.querySelector("[data-slot='history-what']")?.textContent)).toEqual([
			`Raised by ${call.ownerSessionName}`,
			"Answered: Per-tenant API keys",
			"Answered: Something else",
			"Dismissed",
			"Sent to worker 5512",
			"Sent to orchestrator instead",
			"No session to carry this out",
			"Outcome: Shipped",
			"Withdrawn",
			"Marked no longer applies",
			"Marked applies again",
			"asked recorded",
		]);
		expect(lines[0]).toHaveTextContent("worker 5512");
		expect(lines[1]).toHaveTextContent("You · Phone");
		expect(lines[2]).toHaveTextContent("Use the vault instead");
		expect(lines[3]).toHaveTextContent("You · Command line");
		expect(lines[4]).toHaveTextContent("Orchestrator");
		expect(within(lines[7]).getByRole("link", { name: "https://github.com/acme/app/pull/412" })).toBeInTheDocument();
		expect(lines[1].querySelector("time")).toHaveAttribute("dateTime", at(2));
	});

	it("closes from its close button and from Escape", async () => {
		const { onClose } = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		await userEvent.click(screen.getByRole("button", { name: "Close decision" }));
		expect(onClose).toHaveBeenCalledTimes(1);
		screen.getByRole("button", { name: "Close decision" }).focus();
		await userEvent.keyboard("{Escape}");
		expect(onClose).toHaveBeenCalledTimes(2);
	});

	it("says a call that no longer exists is unavailable and can be closed", async () => {
		getMock.mockResolvedValue({ error: { code: "DECISION_NOT_FOUND", message: "Unknown decision" }, response: { status: 404 } });
		const { onClose } = renderPanel("dec_gone");
		expect(await screen.findByText("This decision is no longer available")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Close decision" }));
		expect(onClose).toHaveBeenCalledOnce();
	});

	it("shows loading, then a failure it can retry", async () => {
		getMock.mockReturnValue(new Promise(() => {}));
		const { unmount } = renderPanel();
		expect(screen.getByRole("status", { name: "Loading decision" })).toBeInTheDocument();
		unmount();

		getMock.mockResolvedValue({ error: { code: "DECISION_GET_FAILED", message: "Unable to get decision", requestId: "req-7" }, response: { status: 500 } });
		renderPanel();
		const alert = await screen.findByRole("alert", undefined, { timeout: 4_000 });
		expect(alert).toHaveTextContent("Unable to get decision");
		expect(alert).toHaveTextContent("Request req-7");
		getMock.mockResolvedValue({ data: { call, history }, response: { status: 200 } });
		await userEvent.click(within(alert).getByRole("button", { name: "Retry" }));
		expect(await screen.findByRole("heading", { level: 2, name: call.title })).toBeInTheDocument();
	});

	it("keeps showing the call while it refreshes after a live change", async () => {
		const { client } = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		let resolve!: (value: unknown) => void;
		getMock.mockReturnValue(new Promise((done) => { resolve = done; }));
		void client.invalidateQueries();
		expect(await screen.findByRole("heading", { level: 2, name: call.title })).toBeInTheDocument();
		resolve({ data: { call: { ...call, state: "done", stateLabel: "Done", outcome: "Shipped" }, history }, response: { status: 200 } });
		expect(await screen.findByText("Done")).toBeInTheDocument();
	});

	describe("actions", () => {
		const needsYou: DecisionCall = { ...call, state: "needs_you", stateLabel: "Needs you", choice: undefined, option: undefined, chosenLabel: undefined, delivery: undefined, changedAfterClose: false, standingEntryId: undefined };
		const inProgress: DecisionCall = { ...call, changedAfterClose: false, standingEntryId: "dent_answer" };
		const done: DecisionCall = { ...call, state: "done", stateLabel: "Done", outcome: "Shipped", changedAfterClose: false };

		it("starts the answer form over when the standing answer changes", async () => {
			const first: DecisionCall = { ...inProgress, title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }, { label: "At dusk", consequence: "" }], chosenLabel: "At dawn", standingEntryId: "lantern-first" };
			serve(first);
			const { client } = renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			await userEvent.click(screen.getByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Check the lamp");
			serve({ ...first, standingEntryId: "lantern-second", option: 2, chosenLabel: "At dusk" });
			await act(async () => { await client.invalidateQueries(); });
			expect(await screen.findByRole("button", { name: "Change answer" })).toBeInTheDocument();
			expect(screen.queryByRole("form", { name: "Your decision" })).not.toBeInTheDocument();
			expect(screen.queryByText("Check the lamp")).not.toBeInTheDocument();
		});

		it("restores an unsent note after the form is remounted", async () => {
			sessionStorage.clear();
			const waiting: DecisionCall = { ...needsYou, id: "dec_lantern", title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			serve(waiting);
			const view = renderPanel("dec_lantern");
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Check the lamp");
			view.unmount();
			renderPanel("dec_lantern");
			expect(await screen.findByLabelText("Note for the session")).toHaveValue("Check the lamp");
			expect(postMock).not.toHaveBeenCalled();
		});

		it("replaces malformed stored notes before saving new text", async () => {
			const waiting: DecisionCall = { ...needsYou, id: "dec_lantern_malformed", title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			serve(waiting);
			const first = renderPanel(waiting.id);
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Old note");
			first.unmount();
			const key = `decision-notes:${JSON.stringify(["page", waiting.hostId, waiting.id])}`;
			const stored = JSON.parse(sessionStorage.getItem(key)!);
			sessionStorage.setItem(key, JSON.stringify({ ...stored, notes: [] }));
			const second = renderPanel(waiting.id);
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Check the lamp");
			second.unmount();
			renderPanel(waiting.id);
			expect(await screen.findByLabelText("Note for the session")).toHaveValue("Check the lamp");
		});

		it("reopens an unsent edit to a standing answer", async () => {
			const answered: DecisionCall = { ...inProgress, id: "dec_lantern_edit", title: "When should the lantern be checked?", standingEntryId: "lantern-answer", options: [{ label: "At dawn", consequence: "" }], chosenLabel: "At dawn" };
			serve(answered);
			const view = renderPanel(answered.id);
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			await userEvent.click(screen.getByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Check the lamp");
			view.unmount();
			renderPanel(answered.id);
			expect(await screen.findByLabelText("Note for the session")).toHaveValue("Check the lamp");
			expect(postMock).not.toHaveBeenCalled();
		});

		it("does not reopen an edit restored to the standing note", async () => {
			const answered: DecisionCall = { ...inProgress, id: "dec_lantern_unchanged", title: "When should the lantern be checked?", standingEntryId: "lantern-answer", note: "Check the lamp", options: [{ label: "At dawn", consequence: "" }], chosenLabel: "At dawn" };
			serve(answered);
			const view = renderPanel(answered.id);
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			const note = screen.getByLabelText("Note for the session");
			await userEvent.type(note, " later");
			await userEvent.clear(note);
			await userEvent.type(note, "Check the lamp");
			view.unmount();
			renderPanel(answered.id);
			expect(await screen.findByRole("button", { name: "Change answer" })).toBeInTheDocument();
			expect(screen.queryByLabelText("Note for the session")).not.toBeInTheDocument();
			expect(postMock).not.toHaveBeenCalled();
		});

		it("drops a kept note before an answer request completes", async () => {
			const waiting: DecisionCall = { ...needsYou, id: "dec_lantern_send", title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			serve(waiting);
			postMock.mockReturnValue(new Promise(() => {}));
			const view = renderPanel(waiting.id);
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Check the lamp");
			await userEvent.click(screen.getByRole("button", { name: "Choose: At dawn" }));
			view.unmount();
			renderPanel(waiting.id);
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			expect(screen.getByLabelText("Note for the session")).toHaveValue("");
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
		});

		it("drops a kept note when the question changes", async () => {
			const waiting: DecisionCall = { ...needsYou, id: "dec_lantern_changed", title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			serve(waiting);
			const view = renderPanel(waiting.id);
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Check the lamp");
			view.unmount();
			serve({ ...waiting, title: "Where should the lantern be checked?" });
			renderPanel(waiting.id);
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			expect(screen.getByLabelText("Note for the session")).toHaveValue("");
		});

		it.each(["dismiss", "overrule"])("restores an unsent %s note", async (kind) => {
			const waiting: DecisionCall = { ...needsYou, id: `dec_lantern_${kind}`, title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			const shown: DecisionCall = kind === "overrule" ? { ...waiting, state: "decided", stateLabel: "Decided for you", options: [], decided: { undo: "Check again.", carriedOut: false } } : waiting;
			serve(shown);
			const view = renderPanel(shown.id);
			if (kind === "dismiss") await userEvent.click(await screen.findByRole("button", { name: "Dismiss" }));
			const label = kind === "dismiss" ? "Why (optional)" : "What to do instead";
			await userEvent.type(await screen.findByLabelText(label), "Check the lamp");
			view.unmount();
			renderPanel(shown.id);
			expect(await screen.findByLabelText(label)).toHaveValue("Check the lamp");
			expect(postMock).not.toHaveBeenCalled();
		});

		it("continues to accept and send a note when storage is blocked", async () => {
			const blocked = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("blocked"); });
			onTestFinished(() => blocked.mockRestore());
			const waiting: DecisionCall = { ...needsYou, id: "dec_lantern_blocked", title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			serve(waiting);
			renderPanel(waiting.id);
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Check the lamp");
			await userEvent.click(screen.getByRole("button", { name: "Choose: At dawn" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledWith(expect.anything(), expect.objectContaining({ body: { choice: "option", option: 1, note: "Check the lamp" } })));
		});

		it("keeps a daemon error and request ID visible after a failed answer", async () => {
			const waiting: DecisionCall = { ...needsYou, id: "dec_lantern_error", title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			serve(waiting);
			postMock.mockResolvedValue({ error: { code: "DECISION_WRONG_STATE", message: "The request is closed.", requestId: "req-lantern" }, response: { status: 409 } });
			renderPanel(waiting.id);
			await userEvent.click(await screen.findByRole("button", { name: "Choose: At dawn" }));
			const alert = await screen.findByRole("alert", undefined, { timeout: 4_000 });
			expect(alert).toHaveTextContent("The request is closed.");
			expect(alert).toHaveTextContent("req-lantern");
		});

		it("hides a raw network error when an answer is unconfirmed", async () => {
			const waiting: DecisionCall = { ...needsYou, id: "dec_lantern", title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			serve(waiting);
			postMock.mockRejectedValue(new TypeError("Failed to fetch"));
			renderPanel("dec_lantern");
			const pick = await screen.findByRole("button", { name: "Choose: At dawn" });
			getMock.mockRejectedValue(new Error("offline"));
			await userEvent.click(pick);
			expect(await screen.findByText("Your answer may have been recorded. Check again before sending it.")).toBeInTheDocument();
			await act(async () => { await new Promise((resolve) => setTimeout(resolve, 2000)); });
			expect(screen.queryByText("Failed to fetch")).not.toBeInTheDocument();
		});

		it("hides the bare refresh error only alongside an unconfirmed answer", async () => {
			const waiting: DecisionCall = { ...needsYou, id: "dec_lantern_offline", title: "When should the lantern be checked?", options: [{ label: "At dawn", consequence: "" }] };
			serve(waiting);
			const first = renderPanel(waiting.id);
			const pick = await screen.findByRole("button", { name: "Choose: At dawn" });
			postMock.mockRejectedValue(new TypeError("Failed to fetch"));
			getMock.mockRejectedValue(new TypeError("Failed to fetch"));
			await userEvent.click(pick);
			await vi.waitFor(() => expect(first.client.getQueryState(decisionKeys.detail(waiting.id))?.status).toBe("error"), { timeout: 4_000 });
			expect(screen.getAllByText("Your answer may have been recorded. Check again before sending it.")).toHaveLength(1);
			expect(screen.queryByText("Failed to fetch")).not.toBeInTheDocument();
			getMock.mockRejectedValue(new Error("Failed to fetch", { cause: { code: "DECISION_GET_FAILED", requestId: "req-lantern" } }));
			await act(async () => { await first.client.invalidateQueries({ queryKey: decisionKeys.detail(waiting.id) }); });
			expect(await screen.findByText("req-lantern", { exact: false })).toBeInTheDocument();
			serve(waiting);
			await act(async () => { await first.client.invalidateQueries({ queryKey: decisionKeys.detail(waiting.id) }); });
			expect(await screen.findByText("Failed to fetch")).toBeInTheDocument();
			expect(screen.queryByText("Your answer may have been recorded. Check again before sending it.")).not.toBeInTheDocument();
			first.unmount();

			serve(waiting);
			const second = renderPanel(waiting.id);
			await screen.findByRole("button", { name: "Choose: At dawn" });
			getMock.mockRejectedValue(new TypeError("Failed to fetch"));
			await act(async () => { await second.client.invalidateQueries({ queryKey: decisionKeys.detail(waiting.id) }); });
			expect(await screen.findByText("Failed to fetch")).toBeInTheDocument();
			expect(screen.queryByText("Your answer may have been recorded. Check again before sending it.")).not.toBeInTheDocument();
		});

		it("reviews without writing and confirms one first answer", async () => {
			serve(needsYou);
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" }));
			expect(postMock).not.toHaveBeenCalled();
			expect(screen.getByRole("heading", { name: "Review your answer" })).toHaveFocus();
			expect(screen.getByRole("button", { name: "Send answer" })).not.toHaveAttribute("aria-describedby");
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			expect(postMock.mock.calls[0]![1].body).toEqual({ choice: "option", option: 1, onlyWhileNeedsYou: true });
		});

		it("keeps a confirmed answer blocked until its saved call appears", async () => {
			const waiting: DecisionCall = {
				id: "sample-pressure", link: "ao://decisions/sample-pressure", state: "needs_you", stateLabel: "Needs you",
				title: "When should the gauge be checked?", context: "Choose a schedule.",
				options: [{ label: "Each morning", consequence: "Check daily.", recommended: true }], links: [],
				projectId: "gauge-lab", projectName: "Gauge lab", hostId: "host-gauge", machineLabel: "Desk",
				ownerSessionId: "worker-gauge", ownerSessionName: "Sable", raisedAt: "2026-12-20T12:00:00Z", retired: false,
			};
			const saved: DecisionCall = { ...waiting, state: "in_progress", stateLabel: "In progress", choice: "option", option: 1, chosenLabel: "Each morning", delivery: "pending", standingEntryId: "answer-pressure" };
			const serveSample = (next: DecisionCall) => getMock.mockImplementation((path: string) => Promise.resolve({
				data: path === "/api/v1/decisions/board" ? { calls: [], needsYouCount: 0, servingHostId: next.hostId, doneSince: "2026-12-13T12:00:00Z" }
					: path === "/api/v1/decisions" ? { calls: [] } : { call: next, history: [] },
				response: { status: 200 },
			}));
			serveSample(waiting);
			postMock.mockImplementationOnce(() => { serveSample(saved); return Promise.resolve({ data: saved }); })
				.mockResolvedValue({ error: { code: "DECISION_NOT_NEEDS_YOU", message: "Already answered" }, response: { status: 409 } });
			renderPanel(waiting.id, undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Each morning, recommended" }));
			const send = screen.getByRole("button", { name: "Send answer" });
			const disabled: boolean[] = [];
			const observer = new MutationObserver((records) => {
				records.forEach((_record, index) => {
					const next = records.slice(index + 1).find((item) => item.attributeName === "disabled");
					disabled.push(next ? next.oldValue !== null : send.hasAttribute("disabled"));
				});
			});
			observer.observe(send, { attributes: true, attributeFilter: ["disabled"], attributeOldValue: true });
			send.focus();
			await userEvent.keyboard("{Enter}{Enter}");
			await screen.findByRole("button", { name: "Change answer" });
			observer.disconnect();
			expect(disabled).toContain(true);
			expect(disabled.slice(disabled.indexOf(true) + 1)).not.toContain(false);
			expect(postMock).toHaveBeenCalledTimes(1);
			expect(screen.queryByRole("alert")).not.toBeInTheDocument();
		});

		it("reviews a custom answer with a required note before sending", async () => {
			serve(needsYou);
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Something else" }));
			expect(screen.getByRole("heading", { name: "Review your answer" })).toBeVisible();
			const send = screen.getByRole("button", { name: "Send answer" });
			expect(send).toBeDisabled();
			expect(screen.getByLabelText("What should the session do instead? (required)")).toBeRequired();
			await userEvent.type(screen.getByLabelText("What should the session do instead? (required)"), "Use another route");
			await userEvent.click(screen.getByRole("button", { name: "Back to choices" }));
			expect(screen.getByRole("button", { name: "Something else" })).toHaveFocus();
			await userEvent.click(screen.getByRole("button", { name: "Something else" }));
			expect(screen.getByLabelText("What should the session do instead? (required)")).toHaveValue("Use another route");
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			expect(postMock.mock.calls[0]![1].body).toEqual({ choice: "other", note: "Use another route", onlyWhileNeedsYou: true });
		});

		it("retires a review if an option changes before sending", async () => {
			serve(needsYou);
			const { client } = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" }));
			serve({ ...needsYou, options: [{ ...needsYou.options[0]!, consequence: "Changed consequence" }, needsYou.options[1]!] });
			await act(async () => { await client.invalidateQueries(); });
			await vi.waitFor(() => expect(screen.queryByRole("button", { name: "Send answer" })).not.toBeInTheDocument());
			serve(needsYou);
			await act(async () => { await client.invalidateQueries(); });
			await screen.findByText("One app registration per tenant.");
			expect(screen.queryByRole("button", { name: "Send answer" })).not.toBeInTheDocument();
			expect(postMock).not.toHaveBeenCalled();
		});

		it("keeps the reason for the review, and restores focus and the note on return", async () => {
			serve({ ...needsYou, recommendWhy: "It is easier to maintain." });
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Per-tenant API keys" }));
			expect(screen.getByText("It is easier to maintain.")).toBeVisible();
			expect(screen.getByText(sentence("worker 5512 recommends “OAuth client credentials”"))).toBeVisible();
			await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			await userEvent.type(screen.getByLabelText("Note for the session (optional)"), "Please check");
			await userEvent.click(screen.getByRole("button", { name: "Back to choices" }));
			expect(screen.queryByText("It is easier to maintain.")).not.toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Review Per-tenant API keys" })).toHaveFocus();
			await userEvent.keyboard("{Enter}");
			expect(screen.getByLabelText("Note for the session (optional)")).toHaveValue("Please check");
			expect(postMock).not.toHaveBeenCalled();
		});

		it("cancels the receipt move when leaving and returning to a reviewed question", async () => {
			serve(needsYou);
			const onAnswered = vi.fn();
			const view = renderPanel("dec_1", undefined, undefined, onAnswered, { reviewFirstAnswer: true });
			postMock.mockResolvedValue({ data: inProgress });
			await userEvent.click(await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" }));
			getMock.mockReturnValue(new Promise(() => {}));
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			await screen.findByRole("button", { name: "Change answer" });
			view.rerender(<QueryClientProvider client={view.client}><TooltipProvider><DecisionCallPanel callId="dec_1" onAnswered={onAnswered} reviewFirstAnswer={false} /></TooltipProvider></QueryClientProvider>);
			view.rerender(<QueryClientProvider client={view.client}><TooltipProvider><DecisionCallPanel callId="dec_1" onAnswered={onAnswered} reviewFirstAnswer /></TooltipProvider></QueryClientProvider>);
			await new Promise((resolve) => setTimeout(resolve, DECISION_RECEIPT_MS + 150));
			expect(onAnswered).not.toHaveBeenCalled();
		});

		it("rechecks an unconfirmed reviewed answer without resending", async () => {
			serve(needsYou);
			const online = getMock.getMockImplementation()!;
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Per-tenant API keys" }));
			postMock.mockRejectedValue(new Error("connection reset"));
			getMock.mockImplementation((path: string) => path === "/api/v1/decisions/{id}" ? Promise.reject(new Error("offline")) : online(path));
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			await screen.findByText("Your answer may have been recorded. Check again before sending it.");
			expect(screen.getByRole("button", { name: "Send answer" })).toBeDisabled();
			expect(screen.getByRole("button", { name: "Send answer" })).not.toHaveAttribute("aria-busy", "true");
			await userEvent.click(screen.getByRole("button", { name: "Check again" }));
			expect(postMock).toHaveBeenCalledTimes(1);
			serve(needsYou);
			await userEvent.click(screen.getByRole("button", { name: "Check again" }));
			await vi.waitFor(() => expect(screen.getByRole("button", { name: "Send answer" })).toBeEnabled());
			expect(postMock).toHaveBeenCalledTimes(1);
		});

		it("retires a review when another window has answered", async () => {
			serve(needsYou);
			const { client } = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Per-tenant API keys" }));
			serve(inProgress);
			await act(async () => { await client.invalidateQueries(); });
			await screen.findByRole("button", { name: "Change answer" });
			expect(screen.queryByRole("button", { name: "Send answer" })).not.toBeInTheDocument();
			expect(postMock).not.toHaveBeenCalled();
		});

		const warning = "The requesting session is unavailable. Your answer may be sent to the project orchestrator.";
		const announced = (container: HTMLElement) => container.querySelector("[aria-live='polite']")?.textContent;
		const review = "Review Per-tenant API keys";
		const choice = (name: string) => () => screen.getByRole("button", { name });
		const [first, second] = needsYou.options as [DecisionCall["options"][number], DecisionCall["options"][number]];
		// Shares the recommended option's label; only one of the two says "recommended" in its name.
		const twin = { label: first.label, consequence: "Another way in." };
		const plainTwin = "Review OAuth client credentials";
		it.each<[string, string, () => void, () => HTMLElement, string, DecisionCall["options"]?]>([
			["its option changes", review, () => serve({ ...needsYou, options: [first, { ...second, consequence: "Changed consequence" }] }), choice(review), ""],
			["its option moves", review, () => serve({ ...needsYou, options: [second, first] }), choice(review), ""],
			["its option is gone", review, () => serve({ ...needsYou, options: [first] }), choice("Review OAuth client credentials, recommended"), ""],
			["two options with its label swap places", plainTwin, () => serve({ ...needsYou, options: [twin, first] }), choice(plainTwin), "", [first, twin]],
			["it is gone and another with its label stays", plainTwin, () => serve({ ...needsYou, options: [second, first] }), choice(review), "", [second, first, twin]],
			["the requester ends", review, () => { sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions: [{ id: "w-5512", isTerminated: true }] }] }; }, choice(review), warning],
			["Something else is under review and the options change", "Something else", () => serve({ ...needsYou, options: [first] }), choice("Something else"), ""],
			["another window answers", review, () => serve(inProgress), () => screen.getByRole("heading", { name: "Answer saved" }), ""],
			["another window dismisses", review, () => serve({ ...needsYou, state: "dismissed", stateLabel: "Dismissed" }), choice("Choose: Per-tenant API keys"), "Dismissed"],
			["the call is withdrawn", review, () => serve({ ...needsYou, state: "withdrawn", stateLabel: "Withdrawn" }), () => screen.getByRole("heading", { level: 2, name: call.title }), "Withdrawn"],
			["another window finishes it", review, () => serve(done), () => screen.getByRole("heading", { name: "Answer saved" }), ""],
		])("keeps keyboard focus when a review closes because %s", async (_what, opened, change, focused, said, options = needsYou.options) => {
			serve({ ...needsYou, options });
			const view = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: opened }));
			change();
			view.rerender(<QueryClientProvider client={view.client}><TooltipProvider><DecisionCallPanel callId="dec_1" onClose={view.onClose} reviewFirstAnswer /></TooltipProvider></QueryClientProvider>);
			await act(async () => { await view.client.invalidateQueries(); });
			await vi.waitFor(() => expect(screen.queryByRole("heading", { name: "Review your answer" })).not.toBeInTheDocument());
			await vi.waitFor(() => expect(focused()).toHaveFocus());
			expect(announced(view.container) ?? "").toBe(said);
			expect(postMock).not.toHaveBeenCalled();
		});

		it("announces a closed review without taking focus from a control the person moved to", async () => {
			serve(needsYou);
			const view = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: review }));
			const elsewhere = screen.getByRole("button", { name: "History" });
			elsewhere.focus();
			serve({ ...needsYou, state: "withdrawn", stateLabel: "Withdrawn" });
			await act(async () => { await view.client.invalidateQueries(); });
			await vi.waitFor(() => expect(announced(view.container)).toBe("Withdrawn"));
			expect(elsewhere).toHaveFocus();
		});

		it("keeps focus and announces nothing when the person leaves the review themselves", async () => {
			serve(needsYou);
			const view = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: review }));
			await userEvent.click(screen.getByRole("button", { name: "Back to choices" }));
			expect(screen.getByRole("button", { name: review })).toHaveFocus();
			expect(announced(view.container) ?? "").toBe("");
		});

		it("keeps focus when a lost answer's recheck shows the question already answered", async () => {
			serve(needsYou);
			const online = getMock.getMockImplementation()!;
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: review }));
			postMock.mockRejectedValue(new Error("connection reset"));
			getMock.mockImplementation((path: string) => path === "/api/v1/decisions/{id}" ? Promise.reject(new Error("offline")) : online(path));
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			const again = await screen.findByRole("button", { name: "Check again" });
			serve(inProgress);
			await userEvent.click(again);
			await vi.waitFor(() => expect(screen.getByRole("heading", { name: "Answer saved" })).toHaveFocus());
			expect(postMock).toHaveBeenCalledTimes(1);
		});

		describe("after Check again on an answer whose reply was lost", () => {
			const unsure = "Your answer may have been recorded. Check again before sending it.";
			// The second choice, so that focus on it is not just "the first button".
			const pick = "Choose: Per-tenant API keys";
			const review = "Review Per-tenant API keys";
			const button = (name: string) => () => screen.getByRole("button", { name });
			const question = () => screen.getByRole("heading", { level: 2 });
			const note = () => screen.getByRole("textbox");
			const savedTitle = () => screen.getByRole("heading", { name: "Answer saved" });
			// A finished question draws its saved answer outside the answer controls.
			const finished: DecisionCall = { ...inProgress, state: "done", stateLabel: "Done", outcome: "Checked the lamp" };
			const press = async (name: string) => {
				(await screen.findByRole("button", { name })).focus();
				await userEvent.keyboard("{Enter}");
			};
			// Presses through to Send by keyboard, then loses the reply and the read after it.
			const loseReply = async (steps: () => Promise<void>) => {
				const online = getMock.getMockImplementation()!;
				postMock.mockRejectedValue(new Error("connection reset"));
				getMock.mockImplementation((path: string) => path === "/api/v1/decisions/{id}" ? Promise.reject(new Error("offline")) : online(path));
				await steps();
				await screen.findByText(unsure, undefined, { timeout: 4_000 });
			};
			const check = async (found: DecisionCall) => {
				serve(found);
				await press("Check again");
				await vi.waitFor(() => expect(screen.queryByText(unsure)).not.toBeInTheDocument());
			};
			const open = (reviewFirstAnswer: boolean) => {
				serve(needsYou);
				return renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer });
			};
			const direct = () => press(pick);
			const withNote = async () => {
				await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
				await userEvent.type(note(), "Check the lamp");
				await press(pick);
			};
			const somethingElse = async () => {
				await press("Something else");
				await userEvent.type(note(), "Check the lamp");
				await press("Send decision");
			};
			const reviewed = async () => {
				await press(review);
				await press("Send answer");
			};
			const reviewedWithNote = async () => {
				await press(review);
				await userEvent.click(await screen.findByRole("button", { name: /^Add a note/ }));
				await userEvent.type(note(), "Check the lamp");
				await press("Send answer");
			};

			it.each([
				["the choice that was pressed", false, direct, button(pick)],
				["the pressed choice, not the note sent with it", false, withNote, button(pick)],
				["the Something else send", false, somethingElse, button("Send decision")],
				["the review's title", true, reviewed, () => screen.getByRole("heading", { name: "Review your answer" })],
				["the review's note", true, reviewedWithNote, note],
			])("returns to %s when nothing was saved", async (_what, reviewFirstAnswer, send, target) => {
				open(reviewFirstAnswer);
				await loseReply(send);
				await check(needsYou);
				await vi.waitFor(() => expect(target()).toHaveFocus());
				expect(postMock).toHaveBeenCalledTimes(1);
			});

			it.each([
				["saved", false, direct, inProgress, question],
				["dismissed", false, direct, { ...needsYou, state: "dismissed", stateLabel: "Dismissed" } as DecisionCall, question],
				["saved", true, reviewed, inProgress, savedTitle],
				["already done", false, direct, finished, question],
				["already done", true, reviewed, finished, savedTitle],
			])("goes on when the answer is %s (review step: %s)", async (_what, reviewFirstAnswer, send, found, target) => {
				open(reviewFirstAnswer);
				await loseReply(send);
				await check(found);
				await vi.waitFor(() => expect(target()).toHaveFocus());
			});

			it("returns there too when the send had finished before the check", async () => {
				const { client } = open(false);
				await loseReply(direct);
				await vi.waitFor(() => expect(client.isMutating()).toBe(0), { timeout: 4_000 });
				await check(needsYou);
				await vi.waitFor(() => expect(screen.getByRole("button", { name: pick })).toHaveFocus());
			});

			// Opened again, the panel no longer knows what was pressed, and no review is open.
			const reopened = async (reviewFirstAnswer: boolean, send: () => Promise<void>) => {
				const first = open(reviewFirstAnswer);
				await loseReply(send);
				first.unmount();
				renderPanel("dec_1", vi.fn(), first.client, undefined, { reviewFirstAnswer });
			};

			it.each([
				["the first answer", false, direct, button("Choose: OAuth client credentials")],
				["the first review button", true, reviewed, button("Review OAuth client credentials, recommended")],
			])("goes to %s after the panel was opened again", async (_what, reviewFirstAnswer, send, target) => {
				await reopened(reviewFirstAnswer, send);
				await check(needsYou);
				await vi.waitFor(() => expect(target()).toHaveFocus());
			});

			it.each([["saved", inProgress], ["already done", finished]])("goes to the answer a check finds %s after the panel was opened again", async (_what, found) => {
				await reopened(true, reviewed);
				await check(found);
				await vi.waitFor(() => expect(savedTitle()).toHaveFocus());
			});

			it("leaves focus where the person moved it", async () => {
				open(false);
				await loseReply(direct);
				const elsewhere = screen.getByRole("button", { name: "Close decision" });
				serve(needsYou);
				await press("Check again");
				elsewhere.focus();
				await vi.waitFor(() => expect(screen.queryByText(unsure)).not.toBeInTheDocument());
				expect(elsewhere).toHaveFocus();
			});
		});

		describe("a result under review", () => {
			const line = "This result changed while you were reviewing it. Check it, then choose again.";
			type Result = NonNullable<DecisionCall["result"]>;
			const head = { name: "__root__", commit: "abc1234" };
			const current: Result = { sessionId: "w-5512", sessionName: "Builder", reportId: "report-1", workspaceRevision: "revision-1", repositories: [head], currentRepositories: [head], freshness: "current" };
			// The check could not run: it says nothing about the work.
			const unknown: Result = { ...current, currentRepositories: undefined, freshness: "unknown" };
			const outdated: Result = { ...current, currentRepositories: [{ name: "__root__", commit: "def5678" }], freshness: "outdated" };
			const newer: Result = { ...outdated, currentRepositories: [{ name: "__root__", commit: "fed9876" }] };
			const uncommitted: Result = { ...current, currentRepositories: undefined, freshness: "outdated" };
			const asked: DecisionCall = { ...needsYou, options: [{ label: "Accept result", consequence: "Accepting this result won't merge it.", recommended: false }, { label: "Request changes", consequence: "", recommended: false }], result: current };
			const accept = "Review Accept result";
			const request = "Review Request changes";
			const speaking = (container: HTMLElement) => container.querySelector("[aria-live='polite']");
			const reviewHeading = () => screen.queryByRole("heading", { name: "Review your answer" });

			function opened(result: Result) {
				serve({ ...asked, result });
				const view = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
				let reads = 0;
				// The new title shows that this read is on the page, also when nothing else may change.
				const refresh = async (next: Result, over: Partial<DecisionCall> = {}) => {
					const title = `Read ${++reads}`;
					serve({ ...asked, result: next, ...over, title });
					await act(async () => { await view.client.invalidateQueries(); });
					await screen.findByRole("heading", { level: 2, name: title });
				};
				return { view, refresh };
			}

			async function reviewing(name: string, result: Result = current) {
				const shown = opened(result);
				await userEvent.click(await screen.findByRole("button", { name }));
				return shown;
			}

			it("shows only the lost change's notice for a lost dismissal, and the line beside it for a later changed result", async () => {
				const unchecked = "Your change may have been recorded. Check again before sending it.";
				const { view, refresh } = opened(current);
				await userEvent.click(await screen.findByRole("button", { name: "Dismiss" }));
				postMock.mockRejectedValue(new TypeError("Failed to fetch"));
				// The read that follows the lost reply already finds newer work.
				serve({ ...asked, result: outdated });
				await userEvent.click(screen.getByRole("button", { name: "Dismiss call" }));
				expect(await screen.findByText(unchecked)).toBeInTheDocument();
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				await userEvent.click(await screen.findByRole("button", { name: request }));
				await refresh(newer);
				await vi.waitFor(() => expect(announced(view.container)).toBe(line));
				expect(screen.getByText(unchecked)).toBeInTheDocument();
			});

			it.each<[string, string, Result, Result[], string]>([
				["the work moves on under Accept result", accept, current, [outdated], request],
				["the work moves on under Request changes", request, current, [outdated], request],
				["the work gets uncommitted changes", request, current, [uncommitted], request],
				["a newer commit follows the one already shown", request, outdated, [newer], request],
				["the work is back at the reviewed head", request, outdated, [current], request],
				["an unchecked result turns out to differ", request, unknown, [outdated], request],
				["a check that could not run comes back different", accept, current, [unknown, outdated], request],
				["an unchecked result turns out to have uncommitted changes", accept, unknown, [uncommitted], request],
				["a newer commit gives way to uncommitted changes", request, outdated, [uncommitted], request],
				["uncommitted changes are committed", request, uncommitted, [outdated], request],
			])("closes and says why when %s", async (_what, chosen, from, reads, focused) => {
				const { view, refresh } = await reviewing(chosen, from);
				for (const next of reads) await refresh(next);
				await vi.waitFor(() => expect(reviewHeading()).not.toBeInTheDocument());
				await vi.waitFor(() => expect(screen.getByRole("button", { name: focused })).toHaveFocus());
				// The one node that speaks it is the line on the page: there is no second copy.
				expect(screen.getByText(line)).toBe(speaking(view.container));
				expect(speaking(view.container)).not.toHaveClass("sr-only");
				expect(postMock).not.toHaveBeenCalled();
			});

			it.each<[string, string, Result, Result[]]>([
				["the check cannot run", accept, current, [unknown]],
				["a check that could not run finds the reviewed head", accept, current, [unknown, current]],
				["an unchecked result turns out current", accept, unknown, [current]],
				["a check that could not run finds the same newer commit", request, outdated, [unknown, outdated]],
			])("keeps the review open when %s", async (_what, chosen, from, reads) => {
				const { view, refresh } = await reviewing(chosen, from);
				for (const next of reads) await refresh(next);
				expect(reviewHeading()).toBeInTheDocument();
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				expect(announced(view.container)).toBe("");
				expect(postMock).not.toHaveBeenCalled();
			});

			it("still sends the reviewed revision for the service to check after a check that could not run", async () => {
				const { refresh } = await reviewing(accept);
				await refresh(unknown);
				await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
				await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
				expect(postMock.mock.calls[0]![1].body).toMatchObject({ option: 1, seenResultRevision: "revision-1" });
			});

			it("keeps the line until another review opens, and says a later change again", async () => {
				const { view, refresh } = await reviewing(request);
				await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
				await userEvent.type(screen.getByLabelText("Note for the session (optional)"), "Please check");
				await refresh(outdated);
				const shown = await screen.findByText(line);
				await refresh(outdated);
				await refresh(unknown);
				expect(screen.getByText(line)).toBe(shown);
				await userEvent.click(screen.getByRole("button", { name: request }));
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				expect(announced(view.container)).toBe("");
				expect(screen.getByLabelText("Note for the session (optional)")).toHaveValue("Please check");
				await userEvent.click(screen.getByRole("button", { name: "Back to choices" }));
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				await userEvent.click(screen.getByRole("button", { name: request }));
				await refresh(newer);
				await vi.waitFor(() => expect(announced(view.container)).toBe(line));
				expect(screen.getByText(line)).toBe(shown);
				expect(postMock).not.toHaveBeenCalled();
			});

			it.each<[string, Partial<DecisionCall>]>([
				["is answered", { ...inProgress, options: asked.options }],
				["is dismissed", { state: "dismissed", stateLabel: "Dismissed" }],
			])("drops the line for good when the question %s", async (_what, over) => {
				const { refresh } = await reviewing(request);
				await refresh(outdated);
				await screen.findByText(line);
				await refresh(outdated, over);
				await vi.waitFor(() => expect(screen.queryByText(line)).not.toBeInTheDocument());
				await refresh(outdated);
				await screen.findByRole("button", { name: request });
				expect(screen.queryByText(line)).not.toBeInTheDocument();
			});

			it("drops the line when the person goes to another question", async () => {
				const { view, refresh } = await reviewing(request);
				await refresh(outdated);
				await screen.findByText(line);
				const open = (callId: string) => view.rerender(<QueryClientProvider client={view.client}><TooltipProvider><DecisionCallPanel callId={callId} onClose={view.onClose} reviewFirstAnswer /></TooltipProvider></QueryClientProvider>);
				serve({ ...asked, id: "dec_2", title: "Which region first?" });
				open("dec_2");
				await screen.findByRole("heading", { level: 2, name: "Which region first?" });
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				serve({ ...asked, result: outdated });
				open("dec_1");
				await screen.findByRole("heading", { level: 2, name: asked.title });
				expect(screen.queryByText(line)).not.toBeInTheDocument();
			});

			it("keeps the requester's warning, not the line, when the requester ends as the result changes", async () => {
				const { view, refresh } = await reviewing(request);
				sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions: [{ id: "w-5512", isTerminated: true }] }] };
				await refresh(outdated);
				await vi.waitFor(() => expect(announced(view.container)).toBe(warning));
				expect(screen.queryByText(line)).not.toBeInTheDocument();
			});

			const refusal = { error: { code: "DECISION_RESULT_OUTDATED", message: "The result changed after you accepted it." }, response: { status: 409 } };

			it("shows the line beside Save failed when the service refuses the answer for a changed result", async () => {
				const { view } = await reviewing(accept);
				await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
				await userEvent.type(screen.getByLabelText("Note for the session (optional)"), "Please check");
				postMock.mockResolvedValue(refusal);
				// The panel only learns of the change from the read that follows the refusal.
				serve({ ...asked, result: outdated });
				await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
				expect(await screen.findByRole("alert")).toHaveTextContent("Save failed");
				expect(reviewHeading()).not.toBeInTheDocument();
				expect(screen.getByText(line)).toBe(speaking(view.container));
				expect(speaking(view.container)).not.toHaveClass("sr-only");
				await userEvent.click(screen.getByRole("button", { name: request }));
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				expect(screen.getByLabelText("Note for the session (optional)")).toHaveValue("Please check");
				expect(postMock).toHaveBeenCalledTimes(1);
			});

			it("waits for the refusal before saying why, when the change is read first", async () => {
				const { view, refresh } = await reviewing(accept);
				let refuse!: () => void;
				postMock.mockReturnValue(new Promise((resolve) => { refuse = () => resolve(refusal); }));
				await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
				await refresh(outdated);
				await vi.waitFor(() => expect(reviewHeading()).not.toBeInTheDocument());
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				expect(announced(view.container)).toBe("");
				await act(async () => { refuse(); });
				await vi.waitFor(() => expect(announced(view.container)).toBe(line));
				expect(screen.getByRole("alert")).toHaveTextContent("Save failed");
			});

			it("says why when the change can only be read some time after the refusal", async () => {
				const { view, refresh } = await reviewing(accept);
				const online = getMock.getMockImplementation()!;
				getMock.mockImplementation((path: string) => path === "/api/v1/decisions/{id}" ? Promise.reject(new Error("offline")) : online(path));
				postMock.mockResolvedValue(refusal);
				await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
				// The failed read is tried once more, a second later, before the send settles.
				expect(await screen.findByText("Save failed", {}, { timeout: 3000 })).toBeInTheDocument();
				expect(reviewHeading()).toBeInTheDocument();
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				await refresh(outdated);
				await vi.waitFor(() => expect(announced(view.container)).toBe(line));
			});

			it.each<[string, () => void, string]>([
				["another refusal", () => postMock.mockResolvedValue({ error: { code: "DECISION_WRONG_STATE", message: "This call is closed." }, response: { status: 409 } }), "This call is closed."],
				["a lost response", () => postMock.mockRejectedValue(new Error("connection reset")), "connection reset"],
			])("shows no line after %s, though the result changed", async (_what, fail, shown) => {
				const { view, refresh } = await reviewing(accept);
				fail();
				serve({ ...asked, result: outdated });
				await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
				expect(await screen.findByRole("alert")).toHaveTextContent(shown);
				expect(reviewHeading()).not.toBeInTheDocument();
				await refresh(outdated);
				expect(screen.queryByText(line)).not.toBeInTheDocument();
				expect(announced(view.container)).toBe("");
			});
		});

		it("does not retry a refused reviewed answer as an unguarded change", async () => {
			serve(needsYou);
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Per-tenant API keys" }));
			postMock.mockResolvedValue({ error: { code: "CONFLICT", message: "Already answered" }, response: { status: 409 } });
			serve(inProgress);
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			await screen.findByRole("button", { name: "Change answer" });
			expect(postMock).toHaveBeenCalledTimes(1);
			expect(postMock.mock.calls[0]![1].body).toEqual({ choice: "option", option: 2, onlyWhileNeedsYou: true });
		});

		it("offers Send answer for a verified ended requester", async () => {
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions: [{ id: "w-5512", isTerminated: true }] }] };
			serve(needsYou);
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" }));
			expect(screen.getByRole("button", { name: "Send answer" })).toHaveAccessibleDescription("The requesting session is unavailable. Your answer may be sent to the project orchestrator.");
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			expect(postMock.mock.calls[0]![1].body).toEqual({ choice: "option", option: 1, onlyWhileNeedsYou: true });
		});

		it("offers Send answer when the requester is no longer available", async () => {
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions: [] }] };
			serve(needsYou);
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" }));
			expect(screen.getByText("This session is no longer available.")).toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Send answer" })).toHaveAccessibleDescription("The requesting session is unavailable. Your answer may be sent to the project orchestrator.");
			expect(screen.getByRole("button", { name: "Send answer" })).toBeInTheDocument();
		});

		it("offers Send for a verified live requester", async () => {
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions: [{ id: "w-5512", isTerminated: false }] }] };
			serve(needsYou);
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" }));
			expect(screen.getByRole("button", { name: "Send to worker 5512" })).toHaveTextContent("Send");
		});

		it("does not send twice on rapid activation or Enter", async () => {
			serve(needsYou);
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" }));
			postMock.mockReturnValue(new Promise(() => {}));
			const send = screen.getByRole("button", { name: "Send answer" });
			expect(send).not.toHaveAttribute("aria-busy");
			await userEvent.dblClick(send);
			await userEvent.keyboard("{Enter}");
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			await vi.waitFor(() => expect(send).toHaveAttribute("aria-busy", "true"));
			expect(send).toBeDisabled();
			expect(send).toHaveTextContent(/^Send answer$/);
		});

		it("returns focus to the selected duplicate option and keeps its note", async () => {
			serve({ ...needsYou, options: [{ label: "Proceed", consequence: "First route", recommended: true }, { label: "Proceed", consequence: "Second route" }] });
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click((await screen.findByRole("button", { name: "Review Proceed" })));
			await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			expect(screen.getByLabelText("Note for the session (optional)")).toHaveFocus();
			await userEvent.type(screen.getByLabelText("Note for the session (optional)"), "Check second route");
			await userEvent.click(screen.getByRole("button", { name: "Back to choices" }));
			expect(screen.getByRole("button", { name: "Review Proceed" })).toHaveFocus();
			expect(screen.getByRole("button", { name: "Review Proceed" })).toHaveAccessibleDescription("Second route");
			await userEvent.keyboard("{Enter}");
			expect(screen.getByLabelText("Note for the session (optional)")).toHaveValue("Check second route");
			expect(postMock).not.toHaveBeenCalled();
		});

		it("shows a note written on the board in the review that sends it", async () => {
			serve(needsYou);
			const view = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: false });
			await userEvent.click(await screen.findByRole("button", { name: "Something else" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Check the tenant list");
			view.rerender(<QueryClientProvider client={view.client}><TooltipProvider><DecisionCallPanel callId="dec_1" reviewFirstAnswer /></TooltipProvider></QueryClientProvider>);
			await userEvent.click(screen.getByRole("button", { name: "Review Per-tenant API keys" }));
			const note = screen.getByLabelText("Note for the session (optional)");
			expect(note).toHaveValue("Check the tenant list");
			expect(screen.queryByRole("button", { name: "Hide note" })).not.toBeInTheDocument();
			// Emptying it keeps the field, so it can be rewritten.
			await userEvent.clear(note);
			await userEvent.type(note, "Only the first tenant");
			expect(screen.getByLabelText("Note for the session (optional)")).toHaveValue("Only the first tenant");
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			expect(postMock.mock.calls[0]![1].body).toEqual({ choice: "option", option: 2, note: "Only the first tenant", onlyWhileNeedsYou: true });
		});

		it("offers Something else, not a Send without its note, once a board draft reaches the choices", async () => {
			serve(needsYou);
			const view = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: false });
			await userEvent.click(await screen.findByRole("button", { name: "Something else" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Use a proxy");
			view.rerender(<QueryClientProvider client={view.client}><TooltipProvider><DecisionCallPanel callId="dec_1" reviewFirstAnswer /></TooltipProvider></QueryClientProvider>);
			await userEvent.click(screen.getByRole("button", { name: "Something else" }));
			expect(screen.getByLabelText("What should the session do instead? (required)")).toHaveValue("Use a proxy");
			expect(postMock).not.toHaveBeenCalled();
		});

		it.each([["Something else", "What should the session do instead? (required)"], ["Review OAuth client credentials, recommended", "Note for the session (optional)"]])("shows a note written while reviewing %s when another option is reviewed instead", async (first, label) => {
			serve(needsYou);
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: first }));
			if (label.includes("optional")) await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			await userEvent.type(screen.getByLabelText(label), "Keep this in view");
			await userEvent.click(screen.getByRole("button", { name: "Back to choices" }));
			await userEvent.click(screen.getByRole("button", { name: "Review Per-tenant API keys" }));
			expect(screen.getByLabelText("Note for the session (optional)")).toHaveValue("Keep this in view");
			expect(screen.queryByRole("button", { name: "Hide note" })).not.toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			expect(postMock.mock.calls[0]![1].body).toEqual({ choice: "option", option: 2, note: "Keep this in view", onlyWhileNeedsYou: true });
		});

		it("keeps an unsent note when another window answers during review", async () => {
			serve(needsYou);
			const { client } = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Per-tenant API keys" }));
			await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			await userEvent.type(screen.getByLabelText("Note for the session (optional)"), "Keep this draft");
			serve(inProgress);
			await act(async () => { await client.invalidateQueries(); });
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			expect(screen.getByLabelText("Note for the session")).toHaveValue("Keep this draft");
			expect(postMock).not.toHaveBeenCalled();
		});

		it("requires and explains a plan-change note during review", async () => {
			serve({ ...needsYou, reference: "plan-first", options: [{ label: "Approve", consequence: "Start as planned.", recommended: true }, { label: "Approve with changes", consequence: "Start after changes." }] });
			renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Approve with changes" }));
			const note = screen.getByLabelText("Note for the session");
			expect(note).toBeRequired();
			expect(note).toHaveAccessibleDescription("Describe the changes you want.");
			expect(note).toHaveFocus();
			const send = screen.getByRole("button", { name: "Send answer" });
			await userEvent.type(note, "   ");
			expect(send).toBeDisabled();
			await userEvent.type(note, "Split the migration first  ");
			await userEvent.click(send);
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			expect(postMock.mock.calls[0]![1].body).toEqual({ choice: "option", option: 2, note: "Split the migration first", onlyWhileNeedsYou: true });
		});

		it("uses the standing note when a cleared review draft is overtaken", async () => {
			serve(needsYou);
			const { client } = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Per-tenant API keys" }));
			await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			const note = screen.getByLabelText("Note for the session (optional)");
			await userEvent.type(note, "discard me");
			await userEvent.clear(note);
			await userEvent.type(note, "   ");
			serve({ ...inProgress, note: "Saved elsewhere" });
			await act(async () => { await client.invalidateQueries(); });
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			expect(screen.getByLabelText("Note for the session")).toHaveValue("Saved elsewhere");
			expect(postMock).not.toHaveBeenCalled();
		});

		it("discards canceled changes while keeping a stale review draft", async () => {
			serve(needsYou);
			const { client } = renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
			await userEvent.click(await screen.findByRole("button", { name: "Review Per-tenant API keys" }));
			await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			await userEvent.type(screen.getByLabelText("Note for the session (optional)"), "Original draft");
			serve(inProgress);
			await act(async () => { await client.invalidateQueries(); });
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			await userEvent.clear(screen.getByLabelText("Note for the session"));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Canceled edit");
			await userEvent.click(screen.getByRole("button", { name: "Keep this answer" }));
			await userEvent.click(screen.getByRole("button", { name: "Change answer" }));
			expect(screen.getByLabelText("Note for the session")).toHaveValue("Original draft");
			expect(postMock).not.toHaveBeenCalled();
		});

		it("answers with one click on an option, through the shared answer request", async () => {
			serve(needsYou);
			renderPanel();
			expect(await screen.findByRole("form", { name: "Your decision" })).toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "Choose: OAuth client credentials" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/answer", {
				params: { path: { id: "dec_1" }, header: { "Idempotency-Key": expect.stringMatching(/^ans_/) } },
				body: { choice: "option", option: 1 },
			});
		});

		it("sends a note added first along with the picked option", async () => {
			serve(needsYou);
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Add a note" }));
			const note = screen.getByLabelText("Note for the session");
			expect(note).toHaveFocus();
			await userEvent.type(note, "Rotate monthly");
			await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/answer", {
				params: { path: { id: "dec_1" }, header: { "Idempotency-Key": expect.stringMatching(/^ans_/) } },
				body: { choice: "option", option: 2, note: "Rotate monthly" },
			});
		});

		it("requires a note for Something else and says so beside the field", async () => {
			serve(needsYou);
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Something else" }));
			const note = screen.getByLabelText("Note for the session");
			expect(note).toHaveFocus();
			await userEvent.click(screen.getByRole("button", { name: "Send decision" }));
			expect(postMock).not.toHaveBeenCalled();
			expect(note).toHaveAttribute("aria-invalid", "true");
			expect(note).toHaveAccessibleDescription("Say what to do instead.");
			await userEvent.type(note, "Use the shared vault");
			await userEvent.click(screen.getByRole("button", { name: "Send decision" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/answer", {
				params: { path: { id: "dec_1" }, header: { "Idempotency-Key": expect.stringMatching(/^ans_/) } },
				body: { choice: "other", note: "Use the shared vault" },
			}));
		});

		it("requires a note before approving a plan with changes, as the bell does", async () => {
			serve({
				...needsYou,
				reference: "plan-first",
				options: [
					{ label: "Approve", consequence: "Start as planned.", recommended: true },
					{ label: "Approve with changes", consequence: "Start after the changes." },
				],
			});
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Choose: Approve with changes" }));
			expect(postMock).not.toHaveBeenCalled();
			const note = screen.getByLabelText("Note for the session");
			expect(note).toHaveFocus();
			expect(note).toHaveAccessibleDescription("Describe the changes you want.");
			await userEvent.type(note, "Split the migration first");
			await userEvent.click(screen.getByRole("button", { name: "Choose: Approve with changes" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/answer", {
				params: { path: { id: "dec_1" }, header: { "Idempotency-Key": expect.stringMatching(/^ans_/) } },
				body: { choice: "option", option: 2, note: "Split the migration first" },
			}));
		});

		it("changes a standing pick only when asked to, and explains it reaches the session as an update", async () => {
			serve(inProgress);
			renderPanel();
			const change = await screen.findByRole("button", { name: "Change answer" });
			expect(screen.queryByText("Sending a different pick delivers it to the session as an update.")).not.toBeInTheDocument();
			await userEvent.click(change);
			expect(screen.getByText("Sending a different pick delivers it to the session as an update.")).toBeInTheDocument();
			// The answer that stands stays marked beside the buttons.
			const items = screen.getAllByRole("listitem").filter((item) => item.closest("[aria-label='Options']"));
			expect(items.map((item) => item.hasAttribute("data-chosen"))).toEqual([true, false]);
			expect(within(items[0]!).getByText("Chosen")).toBeInTheDocument();
			expect(items[1]).not.toHaveAttribute("data-dimmed");
			await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/answer", expect.objectContaining({ body: { choice: "option", option: 2 } })));
		});

		it("backs out of a change without sending anything", async () => {
			serve(inProgress);
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			await userEvent.click(screen.getByRole("button", { name: "Keep this answer" }));
			expect(screen.queryByRole("button", { name: /^Choose:/ })).not.toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Change answer" })).toBeInTheDocument();
			expect(postMock).not.toHaveBeenCalled();
		});

		it("shows a standing Something else with its note, and reopens the note to change it", async () => {
			serve({ ...inProgress, choice: "other", option: undefined, chosenLabel: "Something else", note: "Use the vault instead" });
			renderPanel();
			const answer = await screen.findByRole("region", { name: "Your decision" });
			expect(within(answer).getByText("Chosen: Something else")).toBeInTheDocument();
			expect(within(answer).getByText("Use the vault instead")).toBeInTheDocument();
			expect(within(answer).getAllByRole("listitem").some((item) => item.hasAttribute("data-chosen") || item.hasAttribute("data-dimmed"))).toBe(false);
			await userEvent.click(within(answer).getByRole("button", { name: "Change answer" }));
			// While it is being changed the custom answer is still named, and no option poses as the current one.
			const form = screen.getByRole("form", { name: "Your decision" });
			expect(within(form).getByText("Chosen: Something else")).toBeInTheDocument();
			expect(within(form).getAllByRole("listitem").some((item) => item.className.includes("bg-interactive-hover") || item.hasAttribute("data-chosen"))).toBe(false);
			expect(screen.getByLabelText("Note for the session")).toHaveValue("Use the vault instead");
			expect(screen.getByRole("button", { name: "Send decision" })).toBeDisabled();
			await userEvent.type(screen.getByLabelText("Note for the session"), " after all");
			await userEvent.click(screen.getByRole("button", { name: "Send decision" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/answer", expect.objectContaining({ body: { choice: "other", note: "Use the vault instead after all" } })));
		});

		it("turns an answered call into a receipt: where the answer went, when, and that the outcome is still to come", async () => {
			serve({ ...inProgress, answeredAt: "2026-11-18T10:03:00Z" });
			const view = renderPanel();
			const receipt = await vi.waitFor(() => {
				const line = view.container.querySelector("[data-decision-receipt]");
				expect(line).not.toBeNull();
				return line!;
			});
			expect(receipt).toHaveTextContent("Sent to worker 5512");
			// The time is when the answer was given, and says so: delivery can come later.
			expect(receipt.querySelector("time")).toHaveAttribute("datetime", "2026-11-18T10:03:00Z");
			expect(receipt.querySelector("time")).toHaveTextContent(/^Answered /);
			expect(screen.getByText("The outcome will show here when it is recorded.")).toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Change answer" })).toBeInTheDocument();
		});

		it.each([
			["an answer still on its way", { delivery: "pending" as const, deliveredToName: undefined }, "Not delivered yet"],
			["an answer with nobody to take it", { delivery: "no_session" as const, deliveredToName: undefined }, "No session to carry this out"],
			["an answer that went to a stand-in", { delivery: "sent" as const, deliveredToName: "orchestrator", deliveredFallback: true }, "Sent to orchestrator instead"],
		])("says so on the receipt for %s", async (_label, delivery, text) => {
			serve({ ...inProgress, ...delivery });
			const view = renderPanel();
			await screen.findByRole("button", { name: "Change answer" });
			expect(view.container.querySelector("[data-decision-receipt]")).toHaveTextContent(text);
		});

		it("keeps the person's own outcome form behind a button, so the receipt stays short", async () => {
			serve(inProgress);
			renderPanel();
			const open = await screen.findByRole("button", { name: "Record the outcome yourself" });
			expect(screen.queryByLabelText("What happened")).not.toBeInTheDocument();
			await userEvent.click(open);
			expect(screen.getByLabelText("What happened")).toBeInTheDocument();
			expect(screen.queryByRole("button", { name: "Record the outcome yourself" })).not.toBeInTheDocument();
		});

		it("keeps an open outcome form and its text when the session ends and the call closes meanwhile", async () => {
			serve(inProgress);
			const { client } = renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Record the outcome yourself" }));
			await userEvent.type(screen.getByLabelText("What happened"), "Rotated the keys by hand");

			serve({ ...inProgress, state: "done", stateLabel: "Done", outcome: "Session ended. No outcome was recorded.", outcomeReason: "session_ended" });
			await act(() => client.invalidateQueries());
			await screen.findByText("Session ended. No outcome was recorded.");
			expect(screen.getByLabelText("What happened")).toHaveValue("Rotated the keys by hand");
			// Without an open form, a call closed this way offers none.
			cleanup();
			renderPanel();
			await screen.findByText("Session ended. No outcome was recorded.");
			expect(screen.queryByLabelText("What happened")).not.toBeInTheDocument();
		});

		describe("moving on after an answer", () => {
			const answeredNow: DecisionCall = { ...inProgress, option: 2, chosenLabel: "Per-tenant API keys", standingEntryId: "dent_new", answeredAt: "2026-11-18T10:03:00Z" };
			const renderMovingOn = () => {
				const onAnswered = vi.fn();
				renderPanel("dec_1", vi.fn(), undefined, onAnswered);
				return onAnswered;
			};
			const settle = (ms: number) => act(async () => { await new Promise((done) => setTimeout(done, ms)); });

			it("shows the receipt first, then moves on once, about a second after a first answer is confirmed", async () => {
				serve(needsYou);
				const onAnswered = renderMovingOn();
				const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
				postMock.mockResolvedValue({ data: answeredNow });
				serve(answeredNow);
				await userEvent.click(pick);
				expect(await screen.findByRole("button", { name: "Change answer" })).toBeInTheDocument();
				expect(onAnswered).not.toHaveBeenCalled();
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).toHaveBeenCalledTimes(1);
				await settle(DECISION_RECEIPT_MS);
				expect(onAnswered).toHaveBeenCalledTimes(1);
			});

			it("moves on once the answer shows, without waiting for every other list to refresh", async () => {
				serve(needsYou);
				const onAnswered = renderMovingOn();
				const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
				postMock.mockResolvedValue({ data: answeredNow });
				// After the answer, every read hangs: the refresh that follows it never finishes.
				getMock.mockReturnValue(new Promise(() => {}));
				await userEvent.click(pick);
				expect(await screen.findByRole("button", { name: "Change answer" })).toBeInTheDocument();
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).toHaveBeenCalledTimes(1);
			});

			it("keeps the receipt's actions usable while the other lists are still refreshing", async () => {
				serve(needsYou);
				const onAnswered = renderMovingOn();
				const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
				postMock.mockResolvedValue({ data: answeredNow });
				getMock.mockReturnValue(new Promise(() => {}));
				await userEvent.click(pick);
				const change = await screen.findByRole("button", { name: "Change answer" });
				expect(change).toBeEnabled();
				expect(screen.getByRole("button", { name: "Record the outcome yourself" })).toBeEnabled();
				// So the person can still stop the move.
				await userEvent.click(change);
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).not.toHaveBeenCalled();
			});

			it("waits for this answer's own confirmation, not a refresh that shows the call answered", async () => {
				serve(needsYou);
				const onAnswered = vi.fn();
				const { client } = renderPanel("dec_1", vi.fn(), undefined, onAnswered);
				const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
				let fail!: (error: Error) => void;
				postMock.mockReturnValue(new Promise((_done, reject) => { fail = reject; }));
				await userEvent.click(pick);
				// A live update lands first and shows the call answered while the request is still out.
				serve(answeredNow);
				await act(() => client.invalidateQueries());
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).not.toHaveBeenCalled();
				// Then the request fails: the person stays with the warning to check again.
				getMock.mockRejectedValue(new Error("offline"));
				await act(async () => { fail(new Error("connection reset")); });
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).not.toHaveBeenCalled();
			});

			it("stays put when the person starts changing the answer they just gave", async () => {
				serve(needsYou);
				const onAnswered = renderMovingOn();
				const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
				postMock.mockResolvedValue({ data: answeredNow });
				serve(answeredNow);
				await userEvent.click(pick);
				await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).not.toHaveBeenCalled();
			});

			it("stays put when the person opens the outcome form instead", async () => {
				serve(needsYou);
				const onAnswered = renderMovingOn();
				const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
				postMock.mockResolvedValue({ data: answeredNow });
				serve(answeredNow);
				await userEvent.click(pick);
				await userEvent.click(await screen.findByRole("button", { name: "Record the outcome yourself" }));
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).not.toHaveBeenCalled();
			});

			it("does not move on after a changed answer", async () => {
				serve(inProgress);
				const onAnswered = renderMovingOn();
				await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
				postMock.mockResolvedValue({ data: answeredNow });
				serve(answeredNow);
				await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
				await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).not.toHaveBeenCalled();
			});

			it("does not move on when the answer could not be confirmed", async () => {
				serve(needsYou);
				const onAnswered = renderMovingOn();
				const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
				postMock.mockRejectedValue(new Error("connection reset"));
				getMock.mockRejectedValue(new Error("offline"));
				await userEvent.click(pick);
				expect(await screen.findByText("Your answer may have been recorded. Check again before sending it.")).toBeInTheDocument();
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).not.toHaveBeenCalled();
			});

			it("does not move on once the call's view has gone", async () => {
				serve(needsYou);
				const onAnswered = vi.fn();
				const view = renderPanel("dec_1", vi.fn(), undefined, onAnswered);
				const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
				postMock.mockResolvedValue({ data: answeredNow });
				serve(answeredNow);
				await userEvent.click(pick);
				await screen.findByRole("button", { name: "Change answer" });
				view.unmount();
				await settle(DECISION_RECEIPT_MS + 150);
				expect(onAnswered).not.toHaveBeenCalled();
			});
		});

		it("records an outcome for the standing answer, checking the text and link first", async () => {
			serve(inProgress);
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Record the outcome yourself" }));
			const record = screen.getByRole("button", { name: "Record outcome" });
			await userEvent.click(record);
			expect(screen.getByLabelText("What happened")).toHaveAccessibleDescription("Say what happened, in one line.");
			await userEvent.type(screen.getByLabelText("What happened"), "Shipped in PR 412");
			await userEvent.type(screen.getByLabelText("Link (optional)"), "ftp://nope");
			await userEvent.click(record);
			expect(screen.getByLabelText("Link (optional)")).toHaveAccessibleDescription("Use an http or https link.");
			expect(postMock).not.toHaveBeenCalled();
			await userEvent.clear(screen.getByLabelText("Link (optional)"));
			await userEvent.type(screen.getByLabelText("Link (optional)"), "https://github.com/acme/app/pull/412");
			await userEvent.click(record);
			expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/outcome", {
				params: { path: { id: "dec_1" } },
				body: { forEntry: "dent_answer", text: "Shipped in PR 412", link: "https://github.com/acme/app/pull/412" },
			});
		});

		it("keeps an outcome draft when the answer changes underneath it, and asks for a review first", async () => {
			serve(inProgress);
			const { client } = renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Record the outcome yourself" }));
			await userEvent.type(screen.getByLabelText("What happened"), "Shipped in PR 412");
			serve({ ...inProgress, standingEntryId: "dent_answer_2", option: 2, chosenLabel: "Per-tenant API keys" });
			await act(() => client.invalidateQueries());
			expect(await screen.findByText("The answer changed after you started. Review it, then record the outcome.")).toBeInTheDocument();
			expect(screen.getByLabelText("What happened")).toHaveValue("Shipped in PR 412");
			await userEvent.click(screen.getByRole("button", { name: "Record outcome" }));
			expect(postMock).not.toHaveBeenCalled();
			await userEvent.click(screen.getByRole("button", { name: "Record outcome" }));
			expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/outcome", {
				params: { path: { id: "dec_1" } },
				body: { forEntry: "dent_answer_2", text: "Shipped in PR 412" },
			});
		});

		it("dismisses only after a confirmation that takes an optional note", async () => {
			serve(needsYou);
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Dismiss" }));
			expect(postMock).not.toHaveBeenCalled();
			await userEvent.type(screen.getByLabelText("Why (optional)"), "Not needed");
			await userEvent.click(screen.getByRole("button", { name: "Dismiss call" }));
			expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/dismiss", { params: { path: { id: "dec_1" } }, body: { note: "Not needed" } });
		});

		describe("a double click that began on another control", () => {
			const press = (name: string) => screen.getByRole("button", { name });
			const type = (label: string, text: string) => userEvent.type(screen.getByLabelText(label), text);
			const decided: DecisionCall = { ...needsYou, state: "decided", stateLabel: "Decided for you", options: [], decided: { undo: "Reopen it.", carriedOut: false } };
			it.each<[string, DecisionCall, string, () => Promise<void>, boolean?]>([
				["send a reviewed answer", needsYou, "Send answer", () => userEvent.click(press("Review Per-tenant API keys")), true],
				["choose an option", needsYou, "Choose: Per-tenant API keys", async () => {}],
				["send Something else", needsYou, "Send decision", async () => { await userEvent.click(press("Something else")); await type("Note for the session", "Use the vault"); }],
				["dismiss", needsYou, "Dismiss call", () => userEvent.click(press("Dismiss"))],
				["record an outcome", inProgress, "Record outcome", async () => { await userEvent.click(press("Record the outcome yourself")); await type("What happened", "Shipped"); }],
				["overrule", decided, "Overrule", () => type("What to do instead", "Use the vault")],
				["mark a call as no longer applying", done, "Mark no longer applies", async () => {}],
			])("does not %s, which the keyboard still does", async (_what, shown, name, prepare, reviewFirstAnswer) => {
				serve(shown);
				renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer });
				await screen.findByRole("heading", { level: 2, name: shown.title });
				await prepare();
				const save = press(name);
				for (const detail of [2, 3]) fireEvent.click(save, { detail });
				// An answer's request goes out a moment after its click; its button is held at once.
				expect(save).toBeEnabled();
				await act(async () => { await new Promise((done) => setTimeout(done, 50)); });
				expect(postMock).not.toHaveBeenCalled();
				postMock.mockReturnValue(new Promise(() => {}));
				save.focus();
				await userEvent.keyboard("{Enter}");
				await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
			});
		});

		it("marks a finished call as no longer applying, and back", async () => {
			serve(done);
			const { unmount } = renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Mark no longer applies" }));
			expect(postMock).toHaveBeenLastCalledWith("/api/v1/decisions/{id}/retire", { params: { path: { id: "dec_1" } }, body: { retired: true } });
			expect(screen.queryByRole("button", { name: /^Choose:/ })).not.toBeInTheDocument();
			unmount();
			serve({ ...done, retired: true });
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Mark applies again" }));
			expect(postMock).toHaveBeenLastCalledWith("/api/v1/decisions/{id}/retire", { params: { path: { id: "dec_1" } }, body: { retired: false } });
		});

		it("lets a dismissed call be answered to reopen it, and leaves a withdrawn call read-only", async () => {
			serve({ ...needsYou, state: "dismissed", stateLabel: "Dismissed" });
			const { unmount } = renderPanel();
			expect(await screen.findByText("Answering reopens this dismissed call.")).toBeInTheDocument();
			expect(screen.getByRole("form", { name: "Your decision" })).toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toBeEnabled();
			expect(screen.queryByRole("button", { name: "Dismiss" })).not.toBeInTheDocument();
			unmount();
			serve({ ...needsYou, state: "withdrawn", stateLabel: "Withdrawn" });
			renderPanel();
			await screen.findByRole("heading", { level: 2, name: call.title });
			expect(screen.queryByRole("form")).not.toBeInTheDocument();
			expect(screen.queryByRole("button", { name: /Choose|Change answer|Send decision|Dismiss|Record outcome|Mark/ })).not.toBeInTheDocument();
		});

		// The daemon may commit an answer whose response is lost. Until a fresh
		// read says what the call is now, sending again could deliver it twice.
		it("keeps every Choose disabled after an answer it could not confirm, until the call is read again", async () => {
			serve(needsYou);
			const online = getMock.getMockImplementation()!;
			renderPanel();
			const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
			postMock.mockRejectedValue(new Error("connection reset"));
			getMock.mockImplementation((path: string) => path === "/api/v1/decisions/{id}" ? Promise.reject(new Error("offline")) : online(path));
			await userEvent.click(pick);
			expect(await screen.findByText("Your answer may have been recorded. Check again before sending it.")).toBeInTheDocument();
			for (const button of screen.getAllByRole("button", { name: /^Choose:/ })) expect(button).toBeDisabled();
			await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
			expect(postMock).toHaveBeenCalledTimes(1);

			serve(needsYou);
			await userEvent.click(screen.getByRole("button", { name: "Check again" }));
			await vi.waitFor(() => expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toBeEnabled());
			expect(screen.queryByText("Your answer may have been recorded. Check again before sending it.")).not.toBeInTheDocument();
		});

		it("keeps an unconfirmed answer held after the panel is closed and opened again", async () => {
			serve(needsYou);
			const first = renderPanel();
			const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
			postMock.mockRejectedValue(new Error("connection reset"));
			getMock.mockRejectedValue(new Error("offline"));
			await userEvent.click(pick);
			expect(await screen.findByText("Your answer may have been recorded. Check again before sending it.")).toBeInTheDocument();
			first.unmount();

			// The cached detail still shows the call waiting; the hold must survive the remount.
			renderPanel("dec_1", vi.fn(), first.client);
			const again = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
			expect(screen.getByText("Your answer may have been recorded. Check again before sending it.")).toBeInTheDocument();
			expect(again).toBeDisabled();
			await userEvent.click(again);
			expect(postMock).toHaveBeenCalledTimes(1);

			serve(needsYou);
			await userEvent.click(screen.getByRole("button", { name: "Check again" }));
			await vi.waitFor(() => expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toBeEnabled());
		});

		// The sidebar board can refresh while the panel's own detail read fails:
		// the panel still shows its cached waiting call, so it must stay held.
		it("keeps the panel held when only the board's refresh succeeds after a lost answer", async () => {
			serve(needsYou);
			const { client } = renderPanel();
			const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
			postMock.mockRejectedValue(new Error("connection reset"));
			getMock.mockRejectedValue(new Error("offline"));
			await userEvent.click(pick);
			expect(await screen.findByText("Your answer may have been recorded. Check again before sending it.")).toBeInTheDocument();

			// The board (sidebar count and page) refreshes successfully and already
			// shows the answer; the panel's own detail read keeps failing.
			const board = { calls: [{ ...inProgress, option: 2, standingEntryId: "dent_2" }], needsYouCount: 0, doneSince: "2026-11-11T00:00:00Z" };
			getMock.mockImplementation((path: string) => path === "/api/v1/decisions/board"
				? Promise.resolve({ data: board, response: { status: 200 } })
				: Promise.reject(new Error("offline")));
			const boardView = renderHook(() => useDecisionBoard(), {
				wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
			});
			await vi.waitFor(() => expect(boardView.result.current.isSuccess).toBe(true));
			boardView.unmount();
			// The person picks the option again on the still-waiting cached call.
			expect(screen.getByText("Your answer may have been recorded. Check again before sending it.")).toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toBeDisabled();
			await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
			expect(postMock).toHaveBeenCalledTimes(1);
		});

		// The answer was recorded but its response was lost; once a refresh shows
		// it, picking something else is a deliberate change and must not reuse
		// the lost attempt's key (the daemon would return the old answer).
		it("sends a deliberate change after a lost response with a new idempotency key", async () => {
			serve(needsYou);
			renderPanel();
			const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
			postMock.mockRejectedValueOnce(new Error("connection reset"));
			// The daemon recorded this very attempt: the call shows its key's digest.
			getMock.mockImplementation(async () => {
				const sent = (postMock.mock.calls[0]?.[1] as { params: { header: Record<string, string> } } | undefined)?.params.header["Idempotency-Key"] ?? "";
				const answerKeyDigest = createHash("sha256").update(sent).digest("hex");
				return { data: { call: { ...inProgress, option: 2, chosenLabel: "Per-tenant API keys", standingEntryId: "dent_2", answerKeyDigest }, history }, response: { status: 200 } };
			});
			await userEvent.click(pick);
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			expect(screen.getByText("Sending a different pick delivers it to the session as an update.")).toBeInTheDocument();

			postMock.mockResolvedValue({ data: { ...inProgress, option: 1, standingEntryId: "dent_3" } });
			await vi.waitFor(() => expect(screen.getByRole("button", { name: "Choose: OAuth client credentials" })).toBeEnabled());
			await userEvent.click(screen.getByRole("button", { name: "Choose: OAuth client credentials" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(2));
			const keyOf = (n: number) => (postMock.mock.calls[n][1] as { params: { header: Record<string, string> } }).params.header["Idempotency-Key"];
			expect(keyOf(1)).not.toBe(keyOf(0));
		});

		it("shows an answer recorded despite a lost response and does not send it again", async () => {
			serve(needsYou);
			renderPanel();
			const pick = await screen.findByRole("button", { name: "Choose: Per-tenant API keys" });
			postMock.mockRejectedValue(new Error("connection reset"));
			serve({ ...inProgress, option: 2, chosenLabel: "Per-tenant API keys", standingEntryId: "dent_2" });
			await userEvent.click(pick);
			const change = await screen.findByRole("button", { name: "Change answer" });
			expect(screen.getAllByRole("listitem").filter((item) => item.hasAttribute("data-chosen"))).toHaveLength(1);
			await userEvent.click(change);
			await vi.waitFor(() => expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toBeDisabled());
			await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
			expect(postMock).toHaveBeenCalledTimes(1);
		});

		it("does not resend an unchanged standing answer, but sends a changed pick or note", async () => {
			serve(inProgress);
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Change answer" }));
			expect(screen.getByRole("button", { name: "Choose: OAuth client credentials" })).toBeDisabled();
			expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toBeEnabled();
			await userEvent.click(screen.getByRole("button", { name: "Add a note" }));
			await userEvent.type(screen.getByLabelText("Note for the session"), "Use staging first");
			// Only the note changed: the standing pick, still marked, is the one to send it with.
			const standing = screen.getByRole("button", { name: "Choose: OAuth client credentials" });
			expect(standing).toBeEnabled();
			expect(within(standing.closest("li")!).getByText("Chosen")).toBeInTheDocument();
			await userEvent.click(standing);
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/answer", expect.objectContaining({ body: { choice: "option", option: 1, note: "Use staging first" } })));
		});

		it("allows one action at a time and shows the daemon's refusal with its request id", async () => {
			serve(inProgress);
			let finish!: (value: unknown) => void;
			postMock.mockReturnValue(new Promise((done) => { finish = done; }));
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Record the outcome yourself" }));
			await userEvent.click(screen.getByRole("button", { name: "Change answer" }));
			await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
			expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toBeDisabled();
			expect(screen.getByRole("button", { name: "Choose: Per-tenant API keys" })).toHaveAttribute("aria-busy", "true");
			expect(screen.getByRole("button", { name: "Choose: OAuth client credentials" })).toBeDisabled();
			expect(screen.getByRole("button", { name: "Record outcome" })).toBeDisabled();
			const reads = getMock.mock.calls.length;
			finish({ error: { code: "DECISION_WRONG_STATE", message: "This call is closed. Its state is \"Done\".", requestId: "req-9" } });
			const alert = await screen.findByRole("alert");
			expect(alert).toHaveTextContent("This call is closed.");
			expect(alert).toHaveTextContent("Request req-9");
			expect(postMock).toHaveBeenCalledTimes(1);
			await vi.waitFor(() => expect(getMock.mock.calls.length).toBeGreaterThan(reads));
		});

		describe("a dismissal, overrule or outcome whose reply is lost", () => {
			const notice = "Your change may have been recorded. Check again before sending it.";
			const button = (name: string) => screen.getByRole("button", { name });
			const decided: DecisionCall = { ...needsYou, state: "decided", stateLabel: "Decided for you", options: [], decided: { undo: "Reopen it.", carriedOut: false } };
			const lost: [string, DecisionCall, DecisionCall, string | undefined, string, string][] = [
				["a dismissal", needsYou, { ...needsYou, state: "dismissed", stateLabel: "Dismissed" }, "Dismiss", "Why (optional)", "Dismiss call"],
				["an overrule", decided, { ...decided, state: "in_progress", stateLabel: "In progress" }, undefined, "What to do instead", "Overrule"],
				["an outcome", inProgress, { ...inProgress, state: "done", stateLabel: "Done", outcome: "Checked the lamp" }, "Record the outcome yourself", "What happened", "Record outcome"],
			];
			const goOffline = () => getMock.mockRejectedValue(new TypeError("Failed to fetch"));
			const write = async (open: string | undefined, label: string) => {
				if (open) await userEvent.click(await screen.findByRole("button", { name: open }));
				await userEvent.type(await screen.findByLabelText(label), "Check the lamp");
			};
			const sendOffline = async (send: string) => {
				postMock.mockRejectedValue(new TypeError("Failed to fetch"));
				goOffline();
				await userEvent.click(button(send));
				expect(await screen.findByText(notice, undefined, { timeout: 4_000 })).toBeInTheDocument();
			};

			it.each(lost)("holds %s until a check reads the call, then keeps the text for a deliberate retry", async (_what, shown, _saved, open, label, send) => {
				serve(shown);
				const { client } = renderPanel();
				await write(open, label);
				await sendOffline(send);
				expect(screen.queryByText("Failed to fetch")).not.toBeInTheDocument();
				expect(button(send)).toBeDisabled();

				const failedReads = () => client.getQueryState(decisionKeys.detail(shown.id))!.errorUpdateCount;
				const before = failedReads();
				await userEvent.click(button("Check again"));
				await vi.waitFor(() => expect(failedReads()).toBeGreaterThan(before), { timeout: 4_000 });
				expect(screen.getByText(notice)).toBeInTheDocument();
				expect(button(send)).toBeDisabled();
				expect(postMock).toHaveBeenCalledTimes(1);

				serve(shown);
				await userEvent.click(button("Check again"));
				await vi.waitFor(() => expect(screen.queryByText(notice)).not.toBeInTheDocument());
				expect(screen.queryByText("Failed to fetch")).not.toBeInTheDocument();
				expect(screen.getByLabelText(label)).toHaveValue("Check the lamp");
				expect(screen.getByLabelText(label)).toHaveFocus();
				await userEvent.click(button(send));
				await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(2));
			});

			it.each(lost)("shows %s that a check finds saved, without sending it again", async (_what, shown, saved, open, label, send) => {
				serve(shown);
				renderPanel();
				await write(open, label);
				await sendOffline(send);
				serve(saved);
				await userEvent.click(button("Check again"));
				await vi.waitFor(() => expect(screen.queryByText(notice)).not.toBeInTheDocument());
				expect(screen.queryByRole("button", { name: send })).not.toBeInTheDocument();
				expect(screen.queryByText("Failed to fetch")).not.toBeInTheDocument();
				expect(screen.getByRole("heading", { level: 2 })).toHaveFocus();
				expect(postMock).toHaveBeenCalledTimes(1);
			});

			it.each(lost)("asks for no check when the reread after %s already shows it saved", async (_what, shown, saved, open, label, send) => {
				serve(shown);
				const { client } = renderPanel();
				await write(open, label);
				postMock.mockImplementation(() => {
					serve(saved);
					return Promise.reject(new TypeError("Failed to fetch"));
				});
				await userEvent.click(button(send));
				await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
				await vi.waitFor(() => expect(client.isMutating()).toBe(0), { timeout: 4_000 });
				await act(async () => { await new Promise((done) => setTimeout(done, 20)); });
				expect(screen.queryByRole("button", { name: send })).not.toBeInTheDocument();
				expect(screen.queryByText(notice)).not.toBeInTheDocument();
				expect(screen.queryByText("Failed to fetch")).not.toBeInTheDocument();
			});

			it("stays held after the panel is closed and opened again, and keeps a coded refresh error", async () => {
				serve(needsYou);
				const first = renderPanel();
				await write("Dismiss", "Why (optional)");
				await sendOffline("Dismiss call");
				first.unmount();

				renderPanel("dec_1", vi.fn(), first.client);
				expect(await screen.findByText(notice)).toBeInTheDocument();
				await userEvent.click(button("Dismiss"));
				expect(button("Dismiss call")).toBeDisabled();
				getMock.mockRejectedValue(new Error("Failed to fetch", { cause: { code: "DECISION_GET_FAILED", requestId: "req-lantern" } }));
				await act(async () => { await first.client.invalidateQueries({ queryKey: decisionKeys.detail("dec_1") }); });
				expect(await screen.findByText("req-lantern", { exact: false })).toBeInTheDocument();
				expect(screen.getByText(notice)).toBeInTheDocument();
			});

			it("holds nothing for another question, or for the same one once its state has changed", async () => {
				serve(needsYou);
				const view = renderPanel();
				await write("Dismiss", "Why (optional)");
				await sendOffline("Dismiss call");
				const show = (callId: string) => view.rerender(<QueryClientProvider client={view.client}><TooltipProvider><DecisionCallPanel callId={callId} onClose={view.onClose} /></TooltipProvider></QueryClientProvider>);
				const read = () => act(async () => { await view.client.invalidateQueries({ queryKey: decisionKeys.detail("dec_1") }); });

				serve({ ...needsYou, id: "dec_2", title: "Where should the lantern hang?" });
				show("dec_2");
				await screen.findByRole("heading", { name: "Where should the lantern hang?" });
				expect(screen.queryByText(notice)).not.toBeInTheDocument();
				expect(screen.queryByText("Failed to fetch")).not.toBeInTheDocument();
				await userEvent.click(button("Dismiss"));
				expect(button("Dismiss call")).toBeEnabled();

				serve(inProgress);
				show("dec_1");
				await read();
				await vi.waitFor(() => expect(screen.queryByText(notice)).not.toBeInTheDocument());
				serve(needsYou);
				await read();
				expect(await screen.findByRole("button", { name: "Choose: Per-tenant API keys" })).toBeEnabled();
				expect(screen.queryByText(notice)).not.toBeInTheDocument();
			});

			it("holds each lost action's own button on a decision made for the person", async () => {
				serve(decided);
				renderPanel();
				await write(undefined, "What to do instead");
				await sendOffline("Overrule");
				await userEvent.type(screen.getByLabelText("What happened"), "Checked the lamp");
				expect(button("Record outcome")).toBeEnabled();
				await userEvent.click(button("Record outcome"));
				await vi.waitFor(() => expect(button("Record outcome")).toBeDisabled(), { timeout: 4_000 });
				expect(button("Overrule")).toBeDisabled();
				expect(screen.getAllByText(notice)).toHaveLength(1);
			});

			const records = (client: QueryClient) => client.getMutationCache().getAll().map((mutation) => mutation.state.status);

			it("keeps a record of a lost reply only, until it is checked", async () => {
				serve(needsYou);
				const { client } = renderPanel();
				await write("Dismiss", "Why (optional)");
				postMock.mockResolvedValue({ error: { code: "DECISION_WRONG_STATE", message: "Nope", requestId: "req-lantern" } });
				await userEvent.click(button("Dismiss call"));
				expect(await screen.findByRole("alert")).toHaveTextContent("req-lantern");
				expect(records(client)).toEqual([]);
				await userEvent.type(screen.getByLabelText("Why (optional)"), " again");
				expect(screen.getByRole("alert")).toHaveTextContent("req-lantern");
				await sendOffline("Dismiss call");
				expect(records(client)).toEqual(["error"]);
				serve(needsYou);
				await userEvent.click(button("Check again"));
				await vi.waitFor(() => expect(records(client)).toEqual([]));
				postMock.mockResolvedValue({ data: { ...needsYou, state: "dismissed", stateLabel: "Dismissed" } });
				await userEvent.click(button("Dismiss call"));
				await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(3));
				await vi.waitFor(() => expect(records(client)).toEqual([]));
			});

			const sendAndClose = async () => {
				serve(needsYou);
				const view = renderPanel();
				await write("Dismiss", "Why (optional)");
				let reply!: { confirm: () => void; lose: () => void };
				postMock.mockImplementation(() => new Promise((resolve, reject) => {
					reply = { confirm: () => resolve({ data: { ...needsYou, state: "dismissed", stateLabel: "Dismissed" } }), lose: () => reject(new TypeError("Failed to fetch")) };
				}));
				await userEvent.click(button("Dismiss call"));
				await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
				view.unmount();
				return { client: view.client, reply };
			};

			it("still asks for a check when the panel closed before the reply was lost", async () => {
				const { client, reply } = await sendAndClose();
				await act(async () => { reply.lose(); });
				await vi.waitFor(() => expect(records(client)).toEqual(["error"]));
				renderPanel("dec_1", vi.fn(), client);
				expect(await screen.findByText(notice)).toBeInTheDocument();
			});

			it("keeps no record when the panel closed before the change was confirmed", async () => {
				const { client, reply } = await sendAndClose();
				await act(async () => { reply.confirm(); });
				await vi.waitFor(() => expect(records(client)).toEqual([]));
			});

			it("leaves a lost Retire, and a refusal with a reason, on their own lines", async () => {
				serve(done);
				const first = renderPanel();
				postMock.mockRejectedValue(new TypeError("Failed to fetch"));
				await userEvent.click(await screen.findByRole("button", { name: "Mark no longer applies" }));
				expect(await screen.findByRole("alert")).toHaveTextContent("Failed to fetch");
				expect(screen.queryByText(notice)).not.toBeInTheDocument();
				expect(records(first.client)).toEqual([]);
				first.unmount();

				serve(needsYou);
				renderPanel();
				await write("Dismiss", "Why (optional)");
				postMock.mockResolvedValue({ error: { code: "DECISION_WRONG_STATE", message: "Failed to fetch", requestId: "req-lantern" } });
				await userEvent.click(button("Dismiss call"));
				expect(await screen.findByRole("alert")).toHaveTextContent("req-lantern");
				expect(screen.queryByText(notice)).not.toBeInTheDocument();
				expect(button("Dismiss call")).toBeEnabled();
			});
		});
	});

	describe("who raised it", () => {
		const ready = (sessions: Array<{ id: string; title?: string; status?: string; isTerminated?: boolean; parentSessionId?: string; kind?: string }>, host = "local") => {
			sessionMachine.current = { kind: "ready", host, workspaces: [{ id: "shop", sessions }] };
		};

		const waiting: DecisionCall = { ...call, state: "needs_you", stateLabel: "Needs you", choice: undefined, option: undefined, chosenLabel: undefined, delivery: undefined, deliveredToName: undefined, changedAfterClose: false };
		const serveWaiting = (overrides: Partial<DecisionCall>) => {
			const next = { ...waiting, ...overrides };
			serve(next, [entry({ id: "raised", kind: "raised", authorKind: "session", authorSession: next.ownerSessionId, hostId: next.hostId })]);
		};

		it("opens only the verified project on the owner's machine", async () => {
			ready([{ id: "P-41", title: "Birch" }], "h_laptop");
			serveWaiting({ hostId: "h_laptop", projectId: "shop", projectName: "Shop", ownerSessionId: "P-41", ownerSessionName: "Birch" });
			renderPanel("dec_1", undefined, undefined, undefined, { showProjectLink: true });
			await userEvent.click(await screen.findByRole("button", { name: "Open Shop board" }));
			expect(navigateMock).toHaveBeenCalledWith({ to: "/host/$hostId/project/$projectId", params: { hostId: "h_laptop", projectId: "shop" } });
			expect(postMock).not.toHaveBeenCalled();
		});

		it("uses the question's machine when both machines list the same session ID", async () => {
			sessionMachine.current = resolveDecisionMachine({
				call: { hostId: "h_remote", machineLabel: "Studio" }, servingHostId: "h_local", connectedHosts: ["h_remote"],
				local: { status: "ready", workspaces: [{ id: "other", sessions: [{ id: "P-41" }] }] },
				remote: { status: "ready", workspaces: [{ id: "shop", sessions: [{ id: "P-41" }] }] },
			});
			serveWaiting({ hostId: "h_remote", machineLabel: "Studio", projectId: "shop", projectName: "Shop", ownerSessionId: "P-41", ownerSessionName: "Birch" });
			const view = renderPanel("dec_1", undefined, undefined, undefined, { showProjectLink: true });
			await screen.findByRole("button", { name: "Open Shop board" });
			const raised = view.container.querySelector<HTMLElement>("[data-decision-raised-by]");
			expect(raised).toHaveTextContent("P-41");
			expect(raised).toHaveTextContent("Studio");
			expect(within(raised!).getByRole("link", { name: "Birch" })).toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "Open Shop board" }));
			expect(navigateMock).toHaveBeenCalledWith({ to: "/host/$hostId/project/$projectId", params: { hostId: "h_remote", projectId: "shop" } });
		});

		it("opens a verified local project", async () => {
			ready([{ id: "P-41" }]);
			serveWaiting({ projectId: "shop", projectName: "Shop", ownerSessionId: "P-41" });
			renderPanel("dec_1", undefined, undefined, undefined, { showProjectLink: true });
			await userEvent.click(await screen.findByRole("button", { name: "Open Shop board" }));
			expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "shop" } });
		});

		it("opens only the board for an ended owner without restarting it", async () => {
			ready([{ id: "P-41", isTerminated: true }]);
			serveWaiting({ projectId: "shop", projectName: "Shop", ownerSessionId: "P-41", ownerSessionName: "Birch" });
			renderPanel("dec_1", undefined, undefined, undefined, { showProjectLink: true });
			await userEvent.click(await screen.findByRole("button", { name: "Open Shop board" }));
			expect(navigateMock).toHaveBeenCalledExactlyOnceWith({ to: "/projects/$projectId", params: { projectId: "shop" } });
			expect(postMock).not.toHaveBeenCalled();
		});

		it("does not substitute a same-ID local session for an offline owner", async () => {
			sessionMachine.current = resolveDecisionMachine({
				call: { hostId: "h_remote", machineLabel: "Studio" }, servingHostId: "h_local", connectedHosts: [],
				local: { status: "ready", workspaces: [{ id: "shop", sessions: [{ id: "P-41" }] }] },
				remote: { status: "loading", workspaces: [] },
			});
			serveWaiting({ hostId: "h_remote", projectId: "shop", projectName: "Shop", ownerSessionId: "P-41" });
			renderPanel("dec_1", undefined, undefined, undefined, { showProjectLink: true });
			await screen.findByRole("heading", { level: 2, name: call.title });
			expect(screen.queryByRole("button", { name: "Open Shop board" })).toBeNull();
			expect(navigateMock).not.toHaveBeenCalled();
		});

		it.each([
			["offline", { kind: "offline", machine: "Studio" }],
			["checking", { kind: "checking" }],
			["error", { kind: "error" }],
			["missing", { kind: "ready", host: "local", workspaces: [{ id: "shop", sessions: [] }] }],
			["mismatched", { kind: "ready", host: "local", workspaces: [{ id: "other", sessions: [{ id: "P-41" }] }] }],
		])("does not offer a project action for an %s owner", async (_label, machine) => {
			sessionMachine.current = machine as import("../lib/decision-session-target").DecisionMachine;
			serveWaiting({ projectId: "shop", projectName: "Shop", ownerSessionId: "P-41" });
			renderPanel("dec_1", undefined, undefined, undefined, { showProjectLink: true });
			await screen.findByRole("heading", { level: 2, name: call.title });
			expect(screen.queryByRole("button", { name: "Open Shop board" })).toBeNull();
			expect(navigateMock).not.toHaveBeenCalled();
		});

		it.each(["", "__standalone__", "__cloud_standalone__"])("does not open a non-project target %s", async (projectId) => {
			sessionMachine.current = { kind: "ready", host: "local", workspaces: [{ id: projectId, sessions: [{ id: "P-41" }] }] };
			serveWaiting({ projectId, projectName: "Shop", ownerSessionId: "P-41" });
			renderPanel("dec_1", undefined, undefined, undefined, { showProjectLink: true });
			await screen.findByRole("heading", { level: 2, name: call.title });
			expect(screen.queryByRole("button", { name: "Open Shop board" })).toBeNull();
		});

		it("does not offer a project action by default", async () => {
			ready([{ id: "P-41" }]);
			serveWaiting({ projectId: "shop", projectName: "Shop", ownerSessionId: "P-41" });
			renderPanel();
			await screen.findByRole("heading", { level: 2, name: call.title });
			expect(screen.queryByRole("button", { name: "Open Shop board" })).toBeNull();
		});

		it("opens exactly the owning session on its machine", async () => {
			ready([{ id: "w-5512", title: "worker 5512", status: "working" }], "h_laptop");
			const view = renderPanel();
			await screen.findByRole("heading", { level: 2, name: call.title });
			const owner = await within(view.container.querySelector<HTMLElement>("[data-decision-raised-by]")!).findByRole("link", { name: "worker 5512" });
			expect(owner.closest("[data-decision-raised-by]")).not.toHaveTextContent("Ended");
			await userEvent.click(owner);
			expect(navigateMock).toHaveBeenCalledWith({
				to: "/host/$hostId/project/$projectId/session/$sessionId",
				params: { hostId: "h_laptop", projectId: "shop", sessionId: "w-5512" },
			});
		});

		it("opens a finished call's ended session without restarting it", async () => {
			serve({ ...call, state: "done", stateLabel: "Done", outcome: "Shipped" });
			ready([{ id: "w-5512", isTerminated: true }]);
			const view = renderPanel();
			await screen.findByRole("heading", { level: 2, name: call.title });
			const owner = await within(view.container.querySelector<HTMLElement>("[data-decision-raised-by]")!).findByRole("link", { name: "worker 5512" });
			expect(owner.closest("[data-decision-raised-by]")).toHaveTextContent("Ended");
			await userEvent.click(owner);
			expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "shop", sessionId: "w-5512" } });
			expect(postMock).not.toHaveBeenCalled();
		});

		it("names the managers above it, each a link to its session", async () => {
			ready([
				{ id: "orch", kind: "orchestrator", title: "shop orchestrator" },
				{ id: "nango", title: "Power BI and Nango: stream manager", parentSessionId: "orch" },
				{ id: "w-5512", title: "worker 5512", parentSessionId: "nango", status: "idle" },
			]);
			renderPanel();
			const under = (await screen.findByText("Under")).nextElementSibling as HTMLElement;
			expect(within(under).getAllByRole("link").map((link) => link.textContent)).toEqual(["Orchestrator", "Power BI and Nango"]);
			// The stream is the same session, so it is not named a second time beside the project.
			expect(screen.getAllByRole("link", { name: "Power BI and Nango" })).toHaveLength(1);
		});

		it.each([
			["a waiting question of a worker that moved", waiting, "payments", "Payments", ["Orchestrator", "Payments"]],
			["a question it asked later", { ...waiting, id: "dec_1", raisedAt: at(9) }, "payments", "Payments", ["Orchestrator", "Payments"]],
			["a question answered before it moved", call, "checkout", "Checkout", ["Orchestrator", "Checkout"]],
			["a question without a team", waiting, undefined, undefined, ["Orchestrator"]],
		])("names the team %s stands under", async (_name, asked, streamSessionId, streamName, shown) => {
			ready([
				{ id: "orch", kind: "orchestrator", title: "shop orchestrator" },
				{ id: "checkout", title: "Checkout", parentSessionId: "orch" },
				{ id: "payments", title: "Payments", parentSessionId: "orch" },
				{ id: "w-5512", title: "worker 5512", parentSessionId: "checkout" },
			]);
			serve({ ...asked, projectId: "shop", projectName: "Shop", streamSessionId, streamName });
			renderPanel();
			const under = (await screen.findByText("Under")).nextElementSibling as HTMLElement;
			expect(within(under).getAllByRole("link").map((link) => link.textContent)).toEqual(shown);
			for (const team of ["Checkout", "Payments"]) {
				expect(screen.queryAllByRole("link", { name: team })).toHaveLength(shown.includes(team) ? 1 : 0);
			}
		});

		it("leaves a change of team out of the history", async () => {
			serve(call, [
				entry({ id: "r1", kind: "raised", authorKind: "session", authorSession: "w-5512" }),
				entry({ id: "m1", kind: "stream_changed", authorKind: "system" }),
			]);
			renderPanel();
			expect(within(await openHistory()).getAllByRole("listitem")).toHaveLength(1);
		});

		it.each([
			[{ kind: "checking" } as const, undefined],
			[{ kind: "offline", machine: "laptop" } as const, "Connect to laptop to open this session."],
			[{ kind: "error" } as const, "Could not check this session."],
		])("is plain text and says why when the session cannot be opened: %o", async (machine, reason) => {
			sessionMachine.current = machine;
			const view = renderPanel();
			await screen.findByRole("heading", { level: 2, name: call.title });
			expect(screen.queryByRole("link", { name: "worker 5512" })).not.toBeInTheDocument();
			const raisedBy = view.container.querySelector("[data-decision-raised-by]")!;
			expect(raisedBy).toHaveTextContent("worker 5512");
			if (reason) expect(raisedBy).toHaveTextContent(reason);
			expect(screen.queryByText("Checking session…")).not.toBeInTheDocument();
		});

		it("says a session the machine no longer lists is gone", async () => {
			ready([]);
			const view = renderPanel();
			await screen.findByRole("heading", { level: 2, name: call.title });
			expect(view.container.querySelector("[data-decision-raised-by]")).toHaveTextContent("This session is no longer available.");
		});

		it("makes the session an answer was sent to reachable from the history", async () => {
			ready([{ id: "w-5512", title: "worker 5512" }]);
			serve(call, [entry({ id: "d1", kind: "delivered", authorKind: "system", status: "sent", sessionId: "w-5512", sessionName: "worker 5512: does the work", writtenAt: at(5) })]);
			renderPanel();
			await openHistory();
			const what = await screen.findByText((_, element) => element?.getAttribute("data-slot") === "history-what" && element.textContent === "Sent to worker 5512");
			await userEvent.click(within(what).getByRole("link", { name: "worker 5512" }));
			expect(navigateMock).toHaveBeenCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "shop", sessionId: "w-5512" } });
		});
	});

	describe("what the call rests on", () => {
		const earlier: DecisionCall = { ...call, id: "dec_earlier", link: "ao://decisions/dec_earlier", title: "Which layout first?", state: "done", stateLabel: "Done", choice: "other", chosenLabel: "Something else", note: "Show me the trees", outcome: "Drew the trees", changedAfterClose: false };
		const later: DecisionCall = { ...call, id: "dec_later", link: "ao://decisions/dec_later", title: "With the trees in hand, which plan?", context: "Follow-up to ao://decisions/dec_1.", raisedAt: "2026-11-19T09:00:00Z", changedAfterClose: false };
		const unrelated: DecisionCall = { ...later, id: "dec_other", title: "Mentions dec_10 only", context: "About dec_10." };
		// Names this call only in how it ended.
		const citedInOutcome: DecisionCall = { ...later, id: "dec_outcome", title: "Ship the plan?", context: "Ready to go.", state: "done", stateLabel: "Done", outcome: "Shipped as ao://decisions/dec_1 asked.", raisedAt: "2026-11-20T09:00:00Z" };
		// Raised before this call, and closed with an outcome that names it: an earlier decision, not a later one.
		const olderCitingInOutcome: DecisionCall = { ...citedInOutcome, id: "dec_older", title: "Start the rebuild?", raisedAt: "2026-11-17T09:00:00Z" };
		// Names this call in its context, so it came later, though its machine's clock ran behind.
		const skewedFollowUp: DecisionCall = { ...later, id: "dec_skewed", title: "Which mirror for the trees?", context: "After ao://decisions/dec_1.", raisedAt: "2026-11-18T08:59:58Z" };

		function route(main: DecisionCall) {
			getMock.mockImplementation((path: string, init?: { params?: { path?: { id?: string }; query?: { q?: string } } }) => {
				if (path === "/api/v1/decisions/{id}") {
					const id = init?.params?.path?.id;
					const found = [main, earlier].find((candidate) => candidate.id === id);
					return Promise.resolve(found ? { data: { call: found, history: [] }, response: { status: 200 } } : { error: {}, response: { status: 404 } });
				}
				if (path === "/api/v1/decisions" && init?.params?.query?.q) return Promise.resolve({ data: { calls: [main, later, unrelated, citedInOutcome, olderCitingInOutcome, skewedFollowUp] }, response: { status: 200 } });
				return Promise.resolve({ data: { call: main, history }, response: { status: 200 } });
			});
		}

		it("draws the call's text with the calls and sessions it names as links, keeping its words", async () => {
			sessionMachine.current = { kind: "ready", host: "local", workspaces: [{ id: "shop", sessions: [{ id: "w-5512", title: "worker 5512" }, { id: "shop-7", title: "reviewer" }] }] };
			route({ ...call, context: "Your answer on ao://decisions/dec_earlier. The review is in shop-7; see #9." });
			renderPanel();
			const decision = await screen.findByRole("link", { name: "Which layout first?" });
			expect(decision.closest("p")).toHaveTextContent("Your answer on Which layout first?. The review is in shop-7; see #9.");
			await userEvent.click(decision);
			expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { call: "dec_earlier" } });
			await userEvent.click(screen.getByRole("link", { name: "shop-7" }));
			expect(navigateMock).toHaveBeenLastCalledWith({ to: "/projects/$projectId/sessions/$sessionId", params: { projectId: "shop", sessionId: "shop-7" } });
		});

		it("lists earlier and later calls with what you chose and how each ended", async () => {
			route({ ...call, context: "Follow-up to ao://decisions/dec_earlier." });
			renderPanel();
			const material = await screen.findByRole("region", { name: "Supporting material" });
			const earlierGroup = await within(material).findByRole("region", { name: "Earlier decisions" });
			expect(earlierGroup).toHaveTextContent("Which layout first?");
			expect(earlierGroup).toHaveTextContent("You chose Something else");
			expect(earlierGroup).toHaveTextContent("Your note: Show me the trees");
			expect(earlierGroup).toHaveTextContent("Outcome: Drew the trees");
			const laterGroup = await within(material).findByRole("region", { name: "Later decisions" });
			// Found by searching for this call's id, kept when its context names this call, or its outcome does and it was raised later; newest first.
			expect(within(laterGroup).getAllByRole("button").map((row) => row.textContent)).toEqual([
				expect.stringContaining("Ship the plan?"),
				expect.stringContaining("With the trees in hand"),
				expect.stringContaining("Which mirror for the trees?"),
			]);
			await userEvent.click(within(laterGroup).getByRole("button", { name: /With the trees in hand/ }));
			expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { call: "dec_later" } });
		});

		it("never reads a file the call names from this computer while its own machine is unavailable", async () => {
			const plan = "ao://sessions/shop/w-5512/artifacts/plan.md";
			sessionMachine.current = { kind: "offline", machine: "laptop" };
			route({ ...call, context: `Approve ${plan} before I start.` });
			renderPanel();
			const material = await screen.findByRole("region", { name: "Supporting material" });
			const files = within(material).getByRole("region", { name: "Files" });
			expect(files).toHaveTextContent("plan.md");
			expect(files).toHaveTextContent("Artifact unavailable");
			expect(within(files).queryByRole("button")).not.toBeInTheDocument();
			expect(screen.queryByRole("link", { name: "plan.md" })).not.toBeInTheDocument();
			expect(screen.getByText((_, element) => element?.tagName === "P" && element.textContent === `Approve ${plan} before I start.`)).toBeInTheDocument();
		});

		it("links the file once its machine is read, without carrying the earlier state over", async () => {
			const plan = "ao://sessions/shop/w-5512/artifacts/plan.md";
			sessionMachine.current = { kind: "checking" };
			route({ ...call, context: `Approve ${plan} before I start.` });
			const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
			const view = render(<QueryClientProvider client={client}><TooltipProvider><DecisionCallPanel callId="dec_1" /></TooltipProvider></QueryClientProvider>);
			await screen.findByText((_, element) => element?.tagName === "P" && element.textContent === `Approve ${plan} before I start.`);
			sessionMachine.current = { kind: "ready", host: "h_laptop", workspaces: [{ id: "shop", sessions: [{ id: "w-5512", artifactFiles: [{ path: "plan.md" }] }] }] };
			view.rerender(<QueryClientProvider client={client}><TooltipProvider><DecisionCallPanel callId="dec_1" /></TooltipProvider></QueryClientProvider>);
			expect(await screen.findByRole("link", { name: "plan.md" })).toHaveAttribute("href", plan);
		});

		it("names a file's session only when it is not the one that asked", async () => {
			sessionMachine.current = { kind: "ready", host: "local", workspaces: [{ id: "shop", sessions: [
				{ id: "w-5512", title: "worker 5512", artifactFiles: [{ path: "plan.md" }] },
				{ id: "shop-7", title: "reviewer", artifactFiles: [{ path: "notes.md" }] },
			] }] };
			route({ ...call, context: "Read ao://sessions/shop/w-5512/artifacts/plan.md and ao://sessions/shop/shop-7/artifacts/notes.md first." });
			renderPanel();
			const files = await screen.findByRole("region", { name: "Files" });
			expect(within(files).getAllByRole("button").map((row) => row.textContent)).toEqual(["plan.mdArtifact unavailable", "notes.mdshop-7 · Artifact unavailable"]);
		});

		it("shows nothing for a call that names nothing", async () => {
			route({ ...call, links: [] });
			getMock.mockImplementation((path: string) => Promise.resolve(path === "/api/v1/decisions/{id}"
				? { data: { call: { ...call, links: [] }, history }, response: { status: 200 } }
				: { data: { calls: [] }, response: { status: 200 } }));
			renderPanel();
			await screen.findByRole("heading", { level: 2, name: call.title });
			expect(screen.queryByRole("region", { name: "Supporting material" })).not.toBeInTheDocument();
		});

		it("draws the history as a timeline when the call fills the page", async () => {
			const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
			const view = render(<QueryClientProvider client={client}><TooltipProvider><DecisionCallPanel callId="dec_1" layout="page" /></TooltipProvider></QueryClientProvider>);
			const list = await openHistory();
			expect(list).toHaveAttribute("data-history-style", "timeline");
			view.rerender(<QueryClientProvider client={client}><TooltipProvider><DecisionCallPanel callId="dec_1" layout="panel" /></TooltipProvider></QueryClientProvider>);
			expect(screen.getByRole("list", { name: "History" })).toHaveAttribute("data-history-style", "list");
		});
	});

	describe("request details and review", () => {
		const reason = "Rotating one secret per tenant is cheaper than keys.";
		const waiting: DecisionCall = { ...call, state: "needs_you", stateLabel: "Needs you", choice: undefined, option: undefined, chosenLabel: undefined, delivery: undefined, changedAfterClose: false, links: [], recommendWhy: reason };
		const review = () => renderPanel("dec_1", undefined, undefined, undefined, { reviewFirstAnswer: true });
		const visible = (text: string) => screen.queryAllByText(text, { exact: false }).filter((element) => !element.closest("[hidden]"));
		const serveWithSync = (next: DecisionCall, peers: Array<{ hostId: string; label: string }>) => {
			getMock.mockImplementation((path: string) => Promise.resolve(path === "/api/v1/decision-sync/status"
				? { data: { hostId: "h_me", machineLabel: "laptop", peers, conflicts: [], origins: [{ hostId: "h_a", machineLabel: "mac-mini" }] }, response: { status: 200 } }
				: path === "/api/v1/decisions/{id}" ? { data: { call: next, history }, response: { status: 200 } } : { data: { calls: [] }, response: { status: 200 } }));
		};

		it("shows the reviewed and current heads and prevents accepting an outdated result", async () => {
			serve({ ...waiting, options: [{ label: "Accept result", consequence: "Accepting this result won’t merge it." }, { label: "Request changes", consequence: "" }], result: { sessionId: "w-5512", sessionName: "Builder", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "abc1234" }], currentRepositories: [{ name: "__root__", commit: "def5678" }], freshness: "outdated" } });
			review();
			expect(await screen.findByText("Reviewed head")).toBeInTheDocument();
			expect(screen.getByText("abc1234")).toBeInTheDocument();
			expect(screen.getByText("def5678")).toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Review Accept result" })).toBeDisabled();
			expect(screen.getByRole("button", { name: "Review Request changes" })).toBeEnabled();
			expect(screen.getByRole("button", { name: "Review Accept result" })).toHaveAccessibleDescription(/Current.*def5678/);
		});

		it("keeps a short recorded head intact and names each repository", async () => {
			serve({ ...waiting, result: { sessionId: "w-5512", sessionName: "Builder", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "head-test-1" }, { name: "client", commit: "head-test-2" }], freshness: "current" } });
			review();
			expect((await screen.findByText("Main repository")).parentElement).toHaveTextContent("Main repository head-test-1");
			expect(screen.getByText("client").parentElement).toHaveTextContent("client head-test-2");
			expect(screen.getByText("head-test-1").tagName).toBe("CODE");
			expect(screen.getByText("Main repository").tagName).not.toBe("CODE");
		});

		it("names the result session by name and id", async () => {
			serve({ ...waiting, result: { sessionId: "w-7781", sessionName: "Builder", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "abc1234" }], freshness: "current" } });
			review();
			const resultRows = (await screen.findByText("Reviewed head")).parentElement!.parentElement!;
			expect(resultRows).toHaveTextContent("Builder · w-7781");
		});

		it("renders unknown in ordinary text and current commits as code", async () => {
			serve({ ...waiting, result: { sessionId: "w-5512", sessionName: "Builder", reportId: "report-1", workspaceRevision: "revision-1", currentRepositories: [{ name: "__root__", commit: "def5678" }], freshness: "outdated" } });
			review();
			expect((await screen.findByText("Unknown")).tagName).not.toBe("CODE");
			expect(screen.getByText("def5678").tagName).toBe("CODE");
		});

		it("opens verification evidence only from the result session on its own computer", async () => {
			const open = vi.fn(() => true);
			const navigation = vi.spyOn(sessionNavigation, "useSessionLinkNavigation").mockReturnValue(open);
			onTestFinished(() => navigation.mockRestore());
			const result: NonNullable<DecisionCall["result"]> = { sessionId: "child-1", sessionName: "Builder", reportId: "report-1", workspaceRevision: "revision-1", freshness: "current", verificationState: "passed", evidence: "verification/report.txt" };
			sessionMachine.current = { kind: "ready", host: "local", workspaces: [{ id: "cloud", sessions: [{ id: "w-5512" }, { id: "child-1" }] }] };
			serve({ ...waiting, result });
			const view = review();
			await userEvent.click(await screen.findByRole("button", { name: "View evidence" }));
			expect(open).toHaveBeenCalledWith("ao://sessions/cloud/child-1/artifacts/verification/report.txt");
			view.unmount();
			sessionMachine.current = { kind: "offline", machine: "other" };
			review();
			expect(await screen.findByRole("button", { name: "View evidence" })).toBeDisabled();
			expect(screen.getByText("Artifact unavailable")).toBeInTheDocument();
		});

		it("reopens a returned question without treating its earlier answer as current", async () => {
			const returned: DecisionCall = { ...waiting, standingEntryId: "answer-1", delivery: "outdated", resultOutdatedReason: "not_seen", choice: "option", option: 1, chosenLabel: "Accept result", options: [{ label: "Accept result", consequence: "Accepting this result won't merge it." }, { label: "Request changes", consequence: "" }], result: { sessionId: "w-5512", sessionName: "Builder", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "abc1234" }], freshness: "current" } };
			const sessions = [{ id: "w-5512" }, { id: "w-2", waitingOn: { sessionId: "w-5512", reportId: "r1", since: "2026-01-01" } }];
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions }] };
			serve(returned);
			review();
			expect(await screen.findByText("You accepted this on a computer that could not show the result.")).toBeInTheDocument();
			expect(screen.getByText("Answered: Accept result")).toBeInTheDocument();
			expect(screen.queryByText(/sessions affected/)).not.toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "Review Accept result" }));
			await userEvent.click(screen.getByRole("button", { name: "Send to worker 5512" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/answer", expect.objectContaining({ body: { choice: "option", option: 1, onlyWhileNeedsYou: true, seenResultRevision: "revision-1" } })));
		});

		it("refreshes a refused result and preserves the unsent note", async () => {
			const result: NonNullable<DecisionCall["result"]> = { sessionId: "w-5512", sessionName: "Builder", reportId: "report-1", workspaceRevision: "revision-1", repositories: [{ name: "__root__", commit: "abc1234" }], freshness: "current" };
			const asked: DecisionCall = { ...waiting, options: [{ label: "Accept result", consequence: "Accepting this result won't merge it." }, { label: "Request changes", consequence: "" }], result };
			serve(asked);
			review();
			await userEvent.click(await screen.findByRole("button", { name: "Review Accept result" }));
			await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			await userEvent.type(screen.getByLabelText("Note for the session (optional)"), "Please check again");
			postMock.mockResolvedValue({ error: { code: "DECISION_RESULT_OUTDATED", message: "The result changed after you accepted it." }, response: { status: 409 } });
			serve({ ...asked, result: { ...result, freshness: "outdated", currentRepositories: [{ name: "__root__", commit: "def5678" }] } });
			await userEvent.click(screen.getByRole("button", { name: "Send answer" }));
			expect(await screen.findByRole("alert")).toHaveTextContent("Save failed");
			expect(await screen.findByRole("button", { name: "Review Accept result" })).toBeDisabled();
			await userEvent.click(screen.getByRole("button", { name: "Review Request changes" }));
			expect(screen.getByLabelText("Note for the session (optional)")).toHaveValue("Please check again");
			expect(screen.queryByText("Answered: Accept result")).not.toBeInTheDocument();
		});

		it("shows affected sessions under the context and in request details until an answer is saved", async () => {
			const sessions = [
				{ id: "w-5512", title: "Fix <b>login</b> & more", waitingOn: { sessionId: "w-2", reportId: "r1", note: "Owner note must not appear", since: "2026-01-01" } },
				{ id: "w-2", title: "Builder", waitingOn: { sessionId: "w-5512", reportId: "r2", note: "Waiting for the result", since: "2026-01-01" } },
			];
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions }] };
			serve(waiting);
			const view = review();
			const count = await screen.findByText("2 sessions affected");
			const context = screen.getByText(waiting.context);
			const choices = screen.getByRole("list", { name: "Options" });
			expect(context.compareDocumentPosition(count) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
			expect(count.compareDocumentPosition(choices) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
			const details = view.container.querySelector("[data-decision-raised-by]")!.closest("section")!.parentElement!;
			expect(within(details).getByText("Fix <b>login</b> & more · w-5512")).toBeInTheDocument();
			expect(within(details).getByText("Builder · w-2")).toBeInTheDocument();
			expect(within(details).getByText("Waiting for the result")).toBeInTheDocument();
			expect(within(details).queryByText("Owner note must not appear")).not.toBeInTheDocument();
			expect(within(details).queryByText("Fix ", { exact: false })?.querySelector("b")).toBeNull();
			await userEvent.click(screen.getByRole("button", { name: "Review Per-tenant API keys" }));
			serve({ ...call, changedAfterClose: false, standingEntryId: "dent_answer" });
			await userEvent.click(screen.getByRole("button", { name: "Send to worker 5512" }));
			await vi.waitFor(() => expect(screen.queryByText("Builder · w-2")).not.toBeInTheDocument());
			expect(screen.queryByText("2 sessions affected")).not.toBeInTheDocument();
		});

		it("shows an id only once when the title is absent or equals the id", async () => {
			const sessions = [
				{ id: "w-5512" },
				{ id: "w-2", title: "w-2", waitingOn: { sessionId: "w-5512", reportId: "r", note: "Waiting", since: "2026-01-01" } },
			];
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions }] };
			serve(waiting);
			const view = review();
			await screen.findByText("2 sessions affected");
			const details = view.container.querySelector("[data-decision-raised-by]")!.closest("section")!.parentElement!;
			expect(within(details).getAllByText("w-5512").length).toBeGreaterThan(0);
			expect(within(details).getByText("w-2")).toBeInTheDocument();
			expect(details).not.toHaveTextContent("w-5512 · w-5512");
			expect(details).not.toHaveTextContent("w-2 · w-2");
		});

		it("shows one live waiter and its note when the requester has ended", async () => {
			const sessions = [
				{ id: "w-5512", isTerminated: true, title: "Requester" },
				{ id: "w-2", title: "Builder", waitingOn: { sessionId: "w-5512", reportId: "r", note: "Waiting for the result", since: "2026-01-01" } },
			];
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions }] };
			serve(waiting);
			const view = review();
			expect(await screen.findByText("1 session affected")).toBeInTheDocument();
			const details = view.container.querySelector("[data-decision-raised-by]")!.closest("section")!.parentElement!;
			expect(within(details).getByText("Builder · w-2")).toBeInTheDocument();
			expect(within(details).getByText("Waiting for the result")).toBeInTheDocument();
			expect(within(details).queryByText("Requester · w-5512")).not.toBeInTheDocument();
		});

		it("omits affected sessions when the owner is alone or the machine is unavailable", async () => {
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions: [{ id: "w-5512" }] }] };
			serve(waiting);
			const view = review();
			await screen.findByText(waiting.context);
			expect(screen.queryByText(/sessions affected/)).not.toBeInTheDocument();
			view.unmount();
			sessionMachine.current = { kind: "offline", machine: "remote" };
			review();
			await screen.findByText(waiting.context);
			expect(screen.queryByText(/sessions affected/)).not.toBeInTheDocument();
		});

		it("shows the request's details for a call with nothing attached, behind one line when narrow", async () => {
			serveWithSync(waiting, []);
			review();
			const details = await screen.findByRole("region", { name: "Request details" });
			const facts = Object.fromEntries(within(details).getAllByRole("term").map((term) => [term.textContent, term.nextElementSibling?.textContent]));
			expect(facts).toMatchObject({ Project: expect.stringContaining("skyvern-cloud"), Session: expect.stringContaining("worker 5512"), Machine: "mac-mini", Raised: expect.stringMatching(/ago$/) });
			expect(screen.queryByRole("region", { name: "Supporting material" })).not.toBeInTheDocument();
			const toggle = screen.getByRole("button", { name: "worker 5512 session · skyvern-cloud on mac-mini" });
			expect(toggle).toHaveAttribute("aria-expanded", "false");
			await userEvent.click(toggle);
			expect(toggle).toHaveAttribute("aria-expanded", "true");
			expect(document.getElementById(toggle.getAttribute("aria-controls")!)).toContainElement(details);
		});

		it("keeps an attached file beneath the details, behind the same line", async () => {
			sessionMachine.current = { kind: "offline", machine: "mac-mini" };
			serveWithSync({ ...waiting, context: "Read ao://sessions/shop/w-5512/artifacts/plan.md first." }, []);
			review();
			const toggle = await screen.findByRole("button", { name: "worker 5512 session · skyvern-cloud on mac-mini" });
			const panel = document.getElementById(toggle.getAttribute("aria-controls")!)!;
			const details = within(panel).getByRole("region", { name: "Request details" });
			const material = within(panel).getByRole("region", { name: "Supporting material" });
			expect(details.compareDocumentPosition(material) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
			expect(material).toHaveTextContent("plan.md");
		});

		it("says on the narrow line when the requesting session has ended", async () => {
			sessionMachine.current = { kind: "ready", host: "h_a", workspaces: [{ id: "cloud", sessions: [{ id: "w-5512", isTerminated: true }] }] };
			serveWithSync(waiting, []);
			review();
			expect(await screen.findByRole("button", { name: "worker 5512 session ended · skyvern-cloud on mac-mini" })).toBeInTheDocument();
		});

		it("shows an option's own words in the review, even when they look like markup", async () => {
			serve({ ...waiting, options: [{ label: "Use <T> generics", consequence: "One typed helper.", recommended: true }, { label: "Copy it", consequence: "Two helpers." }] });
			review();
			await userEvent.click(await screen.findByRole("button", { name: "Review Copy it" }));
			expect(screen.getByRole("region", { name: "Review your answer" })).toHaveTextContent("worker 5512 recommends “Use <T> generics”");
		});

		it("marks the session's name wherever a language puts it, even when an option contains that name", async () => {
			const key = "decisions.reviewRecommends";
			const original = appI18n.getResource("en", "translation", key) as string;
			appI18n.addResource("en", "translation", key, "“{{option}}” is the pick of {{session}} here");
			try {
				serve({ ...waiting, options: [{ label: "Ask worker 5512 first", consequence: "Slower.", recommended: true }, { label: "Copy it", consequence: "Two helpers." }] });
				review();
				await userEvent.click(await screen.findByRole("button", { name: "Review Copy it" }));
				const card = screen.getByRole("region", { name: "Review your answer" });
				const name = within(card).getByText("worker 5512", { selector: "p > span" });
				expect(name.parentElement).toHaveTextContent("“Ask worker 5512 first” is the pick of worker 5512 here");
				expect(name.previousSibling).toHaveTextContent("“Ask worker 5512 first” is the pick of");
			} finally {
				appI18n.addResource("en", "translation", key, original);
			}
		});

		it("shows a machine's id only when another machine has the same name", async () => {
			serveWithSync(waiting, [{ hostId: "h_other", label: "studio" }]);
			const view = review();
			await screen.findByText("mac-mini");
			expect(screen.queryByText("h_a")).not.toBeInTheDocument();
			view.unmount();
			serveWithSync(waiting, [{ hostId: "h_other", label: "mac-mini" }]);
			review();
			expect(await screen.findByText("h_a")).toBeInTheDocument();
		});

		it("keeps the heading to the question, with no source, machine or sync lines in it", async () => {
			serveWithSync(waiting, []);
			review();
			const header = (await screen.findByRole("heading", { level: 2, name: call.title })).closest("header")!;
			for (const text of ["skyvern-cloud", "worker 5512", "mac-mini", "w-5512"]) expect(header).not.toHaveTextContent(text);
			expect(header).not.toHaveTextContent("Answers reach it when it syncs");
		});

		it("puts the context above the choices and a long one behind Details", async () => {
			const cut = vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockReturnValue(120);
			onTestFinished(() => cut.mockRestore());
			const long = `${"The connector calls Nango for each tenant. ".repeat(12)}Last line.`;
			serve({ ...waiting, context: long });
			review();
			const text = await screen.findByText(/Last line\.$/);
			const options = screen.getByRole("list", { name: "Options" });
			expect(text.compareDocumentPosition(options) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
			const more = screen.getByRole("button", { name: "Details" });
			expect(more).toHaveAttribute("aria-expanded", "false");
			await userEvent.click(more);
			expect(more).toHaveAttribute("aria-expanded", "true");
			// Reviewing an answer and coming back leaves it open.
			await userEvent.click(screen.getByRole("button", { name: "Review Per-tenant API keys" }));
			await userEvent.click(screen.getByRole("button", { name: "Back to choices" }));
			expect(screen.getByRole("button", { name: "Details" })).toHaveAttribute("aria-expanded", "true");
		});

		it("offers no Details for a context that is not cut", async () => {
			serve({ ...waiting, context: "One line.\n\nAnother line." });
			review();
			await screen.findByText(/Another line\.$/);
			expect(screen.queryByRole("button", { name: "Details" })).not.toBeInTheDocument();
		});

		it("offers Details once a linked decision's title arrives and pushes a fitting context past its cut", async () => {
			const title = "Move the weekly summary to the first working day of the month";
			// The clamped box keeps its size; only the text inside it grows.
			const height = vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(function (this: HTMLElement) {
				return this.textContent?.includes(title) ? 96 : 0;
			});
			onTestFinished(() => height.mockRestore());
			const asked = { ...waiting, context: "The board stays either way.\n\nThis follows ao://decisions/dec_7 and only changes the link." };
			let arrive!: () => void;
			const arrived = new Promise<void>((resolve) => { arrive = resolve; });
			getMock.mockImplementation(async (_path: string, options?: { params?: { path?: { id?: string } } }) => {
				if (options?.params?.path?.id !== "dec_7") return { data: { call: asked, history }, response: { status: 200 } };
				await arrived;
				return { data: { call: { ...call, id: "dec_7", link: "ao://decisions/dec_7", title }, history: [] }, response: { status: 200 } };
			});
			review();
			await screen.findByText(/The board stays either way\./);
			expect(screen.queryByRole("button", { name: "Details" })).not.toBeInTheDocument();

			await act(async () => arrive());
			const more = await screen.findByRole("button", { name: "Details" });
			const text = document.getElementById(more.getAttribute("aria-controls")!)!;
			expect(text).toHaveTextContent(title);
			expect(text).toHaveClass("line-clamp-3");
			await userEvent.click(more);
			expect(more).toHaveAttribute("aria-expanded", "true");
			expect(text).not.toHaveClass("line-clamp-3");
		});

		describe("while linked titles load", () => {
			const settle = (ms = 10) => act(() => vi.advanceTimersByTimeAsync(ms));
			const details = () => screen.queryByRole("button", { name: "Details" });

			/** Renders a context whose raw addresses are cut and whose loaded titles fit; each title waits for its release. */
			async function renderLinked(ids: string[], client?: QueryClient) {
				vi.useFakeTimers();
				onTestFinished(() => void vi.useRealTimers());
				const height = vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(function (this: HTMLElement) {
					return this.textContent?.includes("ao://decisions/") ? 96 : 0;
				});
				onTestFinished(() => height.mockRestore());
				const asked = { ...waiting, context: `The board stays either way.\n\nThis follows ${ids.map((id) => `ao://decisions/${id}`).join(" and ")} and only changes the link.` };
				const release = new Map<string, { resolve: () => void; reject: (error: Error) => void }>();
				const held = new Map(ids.map((id) => [id, new Promise<void>((resolve, reject) => release.set(id, { resolve, reject }))]));
				serve(asked);
				const served = getMock.getMockImplementation()!;
				getMock.mockImplementation(async (path: string, options?: { params?: { path?: { id?: string } } }) => {
					const id = options?.params?.path?.id ?? "";
					if (!held.has(id)) return served(path, options);
					await held.get(id);
					return { data: { call: { ...call, id, link: `ao://decisions/${id}`, title: `Title of ${id}` }, history: [] }, response: { status: 200 } };
				});
				// Also sees a button that is added and taken away again before the next assertion.
				let shown = false;
				const note = (records: MutationRecord[]) => {
					for (const node of records.flatMap((record) => [...record.addedNodes, ...record.removedNodes])) {
						if (!(node instanceof Element)) continue;
						if ([node, ...node.querySelectorAll("button")].some((element) => element.tagName === "BUTTON" && element.textContent === "Details")) shown = true;
					}
				};
				const observer = new MutationObserver(note);
				observer.observe(document.body, { childList: true, subtree: true });
				onTestFinished(() => observer.disconnect());
				const view = renderPanel("dec_1", undefined, client, undefined, { reviewFirstAnswer: true });
				await settle();
				return {
					view,
					context: screen.getByText(/The board stays either way\./).closest("p")!,
					arrive: async (id: string) => {
						release.get(id)!.resolve();
						await settle();
					},
					fail: async (id: string) => {
						release.get(id)!.reject(new Error("offline"));
						await settle();
					},
					hang: (id: string) => held.set(id, new Promise(() => {})),
					everShown: () => {
						note(observer.takeRecords());
						return shown;
					},
				};
			}

			it("never shows Details when the raw address is cut and the title fits", async () => {
				const { context, arrive, everShown } = await renderLinked(["dec_7"]);
				expect(context).toHaveTextContent("ao://decisions/dec_7");
				await arrive("dec_7");
				expect(context).toHaveTextContent("Title of dec_7");
				await settle(2000);
				expect(everShown()).toBe(false);
			});

			it("never shows Details between the first and the second of two titles", async () => {
				const { context, arrive, everShown } = await renderLinked(["dec_7", "dec_8"]);
				await arrive("dec_7");
				expect(context).toHaveTextContent("Title of dec_7");
				expect(context).toHaveTextContent("ao://decisions/dec_8");
				await settle(500);
				await arrive("dec_8");
				expect(context).toHaveTextContent("Title of dec_8");
				expect(everShown()).toBe(false);
			});

			it("offers Details after one second when a title is still loading", async () => {
				const { arrive } = await renderLinked(["dec_7"]);
				await settle(980);
				expect(details()).not.toBeInTheDocument();
				await settle(30);
				expect(details()).toHaveAttribute("aria-expanded", "false");
				await arrive("dec_7");
				expect(details()).not.toBeInTheDocument();
			});

			it("does not wait for a lookup that has already ended", async () => {
				const client = new QueryClient();
				client.setQueryData(decisionKeys.detail("dec_7"), null);
				await renderLinked(["dec_7"], client);
				expect(details()).toBeInTheDocument();
			});

			it("waits again for the next decision's titles", async () => {
				const { view, arrive, hang, everShown } = await renderLinked(["dec_7"]);
				await arrive("dec_7");
				const next = { ...waiting, id: "dec_2", context: "The board stays either way.\n\nThis follows ao://decisions/dec_9 and only changes the link." };
				view.client.setQueryData(decisionKeys.detail("dec_2"), { call: next, history });
				hang("dec_9");
				const linked = getMock.getMockImplementation()!;
				getMock.mockImplementation((path: string, options?: { params?: { path?: { id?: string } } }) =>
					options?.params?.path?.id === "dec_2" ? Promise.resolve({ data: { call: next, history }, response: { status: 200 } }) : linked(path, options));
				view.rerender(<QueryClientProvider client={view.client}><TooltipProvider><DecisionCallPanel callId="dec_2" onClose={view.onClose} reviewFirstAnswer /></TooltipProvider></QueryClientProvider>);
				await settle();
				expect(screen.getByText(/The board stays either way\./).closest("p")).toHaveTextContent("ao://decisions/dec_9");
				expect(everShown()).toBe(false);
			});

			it("offers Details once the lookup fails and keeps it through a later read", async () => {
				const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
				const { context, fail, hang, everShown } = await renderLinked(["dec_7"], client);
				expect(everShown()).toBe(false);
				await fail("dec_7");
				expect(context).toHaveTextContent("ao://decisions/dec_7");
				expect(details()).toBeInTheDocument();

				hang("dec_7");
				await act(async () => void client.refetchQueries({ queryKey: decisionKeys.detail("dec_7") }));
				await settle(2000);
				expect(details()).toBeInTheDocument();
				fireEvent.click(screen.getByRole("button", { name: "Review Per-tenant API keys" }));
				fireEvent.click(screen.getByRole("button", { name: "Back to choices" }));
				expect(details()).toBeInTheDocument();
			});

			it("keeps the button through a review, closed or open, while a title still loads", async () => {
				await renderLinked(["dec_7"]);
				await settle(1000);
				const reviewAndBack = () => {
					fireEvent.click(screen.getByRole("button", { name: "Review Per-tenant API keys" }));
					expect(details()).not.toBeInTheDocument();
					fireEvent.click(screen.getByRole("button", { name: "Back to choices" }));
				};
				reviewAndBack();
				expect(details()).toHaveAttribute("aria-expanded", "false");
				fireEvent.click(details()!);
				reviewAndBack();
				expect(details()).toHaveAttribute("aria-expanded", "true");
				fireEvent.click(details()!);
				expect(details()).toHaveAttribute("aria-expanded", "false");
			});
		});

		it("names the session and machine in the review only while the details above it are folded", async () => {
			serveWithSync(waiting, []);
			review();
			const line = await screen.findByRole("button", { name: "worker 5512 session · skyvern-cloud on mac-mini" });
			await userEvent.click(screen.getByRole("button", { name: "Review Per-tenant API keys" }));
			const card = screen.getByRole("region", { name: "Review your answer" });
			expect(card).toHaveTextContent("Session worker 5512");
			await userEvent.click(line);
			expect(card).not.toHaveTextContent("Session worker 5512");
			await userEvent.click(line);
			expect(card).toHaveTextContent("Session worker 5512");
		});

		it("offers Review choice with the reason only as its description", async () => {
			serve(waiting);
			review();
			const recommended = await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" });
			expect(recommended).toHaveTextContent(/^Review choice$/);
			expect(recommended).toHaveAccessibleDescription(`One app registration per tenant. Recommended: ${reason}`);
			expect(screen.getByRole("button", { name: "Review Per-tenant API keys" })).toHaveAccessibleDescription("Customers rotate keys by hand.");
			expect(screen.getByText("Recommended")).toBeInTheDocument();
			expect(visible(reason)).toHaveLength(0);
			expect(screen.queryByRole("button", { name: "Add a note" })).not.toBeInTheDocument();
		});

		it("replaces the context and choices with one review card, and Back restores them", async () => {
			serve(waiting);
			review();
			await userEvent.click(await screen.findByRole("button", { name: "Review OAuth client credentials, recommended" }));
			const card = screen.getByRole("region", { name: "Review your answer" });
			expect(within(card).getByRole("heading", { name: "Review your answer" })).toHaveFocus();
			expect(card).toHaveTextContent("OAuth client credentials");
			expect(card).toHaveTextContent("One app registration per tenant.");
			expect(card).toHaveTextContent("worker 5512 recommends this");
			expect(within(card).getByText(reason)).toBeInTheDocument();
			expect(within(card).queryByRole("textbox")).not.toBeInTheDocument();
			expect(within(card).getByRole("button", { name: "Send answer" })).toBeEnabled();
			expect(screen.queryByText(call.context)).not.toBeInTheDocument();
			expect(screen.queryByRole("list", { name: "Options" })).not.toBeInTheDocument();
			await userEvent.click(within(card).getByRole("button", { name: "Back to choices" }));
			expect(screen.getByText(call.context)).toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Review OAuth client credentials, recommended" })).toHaveFocus();
			expect(postMock).not.toHaveBeenCalled();
		});

		it("opens an optional note, and hides it again only while it is empty", async () => {
			serve(waiting);
			review();
			await userEvent.click(await screen.findByRole("button", { name: "Review Per-tenant API keys" }));
			await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			expect(screen.getByLabelText("Note for the session (optional)")).toHaveFocus();
			await userEvent.click(screen.getByRole("button", { name: "Hide note" }));
			expect(screen.queryByRole("textbox")).not.toBeInTheDocument();
			expect(screen.getByRole("button", { name: "Add a note (optional)" })).toHaveFocus();
			await userEvent.click(screen.getByRole("button", { name: "Add a note (optional)" }));
			await userEvent.type(screen.getByLabelText("Note for the session (optional)"), "Check returns");
			expect(screen.queryByRole("button", { name: "Hide note" })).not.toBeInTheDocument();
		});

		it("starts with History closed and opens it on request", async () => {
			serve(waiting);
			review();
			const trigger = await screen.findByRole("button", { name: "History" });
			expect(trigger).toHaveAttribute("aria-expanded", "false");
			expect(screen.queryByRole("list", { name: "History" })).not.toBeInTheDocument();
			await userEvent.click(trigger);
			expect(within(screen.getByRole("list", { name: "History" })).getByText(`Raised by ${call.ownerSessionName}`)).toBeInTheDocument();
		});

		it("keeps Choose and one-click answers where there is no review step", async () => {
			serve(waiting);
			renderPanel();
			expect(await screen.findByRole("button", { name: "Choose: OAuth client credentials" })).toHaveTextContent(/^Choose$/);
			expect(screen.getByRole("button", { name: "Add a note" })).toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "Choose: Per-tenant API keys" }));
			await vi.waitFor(() => expect(postMock).toHaveBeenCalledTimes(1));
		});
	});

	it("keeps the call and reports a failed refresh with a retry", async () => {
		const { client } = renderPanel();
		await screen.findByRole("heading", { level: 2, name: call.title });
		getMock.mockResolvedValue({ error: { code: "DECISION_GET_FAILED", message: "Unable to get decision" }, response: { status: 500 } });
		await act(() => client.invalidateQueries());
		const alert = await screen.findByRole("alert", undefined, { timeout: 4_000 });
		expect(alert).toHaveTextContent("Unable to get decision");
		expect(within(alert).getByRole("button", { name: "Retry" })).toBeInTheDocument();
		expect(screen.getByRole("heading", { level: 2, name: call.title })).toBeInTheDocument();
	}, 10_000);

	describe("decided for you", () => {
		const decidedCall: DecisionCall = {
			...call,
			state: "decided",
			stateLabel: "Decided for you",
			title: "Closed the duplicate pull request #12",
			context: "It repeated #9 exactly.",
			options: [],
			choice: undefined,
			option: undefined,
			chosenLabel: undefined,
			delivery: undefined,
			changedAfterClose: false,
			decided: { undo: "Reopen #12; its branch is kept.", verify: "#12 shows as closed.", carriedOut: false, outsidePolicy: "autonomy_not_on" },
		};
		const decidedHistory: DecisionHistoryEntry[] = [
			entry({ id: "d1", kind: "decided", authorKind: "session", authorSession: "w-5512", text: "Closed the duplicate pull request #12", writtenAt: at(1) }),
			entry({ id: "d2", kind: "carried_out", authorKind: "session", authorSession: "w-5512", writtenAt: at(2) }),
			entry({ id: "d3", kind: "overruled", note: "Keep #12 open", authorSurface: "desktop", writtenAt: at(3) }),
		];

		it("shows how to undo and verify it, whether it was carried out, and why it is outside policy", async () => {
			serve(decidedCall, decidedHistory);
			renderPanel();
			expect(await screen.findByRole("heading", { level: 2, name: decidedCall.title })).toBeInTheDocument();
			expect(screen.getByText("Decided for you")).toBeInTheDocument();
			expect(screen.getByText("Reopen #12; its branch is kept.")).toBeInTheDocument();
			expect(screen.getByText("#12 shows as closed.")).toBeInTheDocument();
			expect(screen.getByText("Not confirmed as carried out yet")).toBeInTheDocument();
			expect(screen.getByText("Recorded while autonomy was not on for this project")).toBeInTheDocument();
			expect(screen.queryByRole("form")).not.toBeInTheDocument();
			expect(screen.queryByRole("list", { name: "Options" })).not.toBeInTheDocument();
			expect(screen.queryByRole("region", { name: "Details" })).not.toBeInTheDocument();
			expect(document.querySelector("[data-decision-recommended]")).toBeNull();
		});

		it("names a reserved kind and a confirmed carry-out", async () => {
			serve({ ...decidedCall, decided: { ...decidedCall.decided!, outsidePolicy: "kind_reserved", carriedOut: true, carriedOutAt: "2026-11-18T10:05:00Z" } }, decidedHistory);
			renderPanel();
			expect(await screen.findByText("Recorded for a kind this project reserves for you")).toBeInTheDocument();
			expect(screen.getByText(/^Carried out \S/)).toBeInTheDocument();
		});

		// The daemon refuses an answer to a decision made for the person, so an
		// overruled one offers no answer form, only the outcome.
		it("offers no answer form once a decision is overruled", async () => {
			serve({ ...decidedCall, state: "in_progress", stateLabel: "In progress", note: "Keep #12 open", delivery: "pending", standingEntryId: "d3" }, decidedHistory);
			renderPanel();
			expect(await screen.findByRole("button", { name: "Record outcome" })).toBeInTheDocument();
			expect(screen.queryByRole("form")).not.toBeInTheDocument();
			expect(screen.queryByRole("button", { name: /Choose|Change answer|Send decision/ })).not.toBeInTheDocument();
			expect(screen.queryByRole("button", { name: "Overrule" })).not.toBeInTheDocument();
		});

		it("keeps an overruled decision's outcome form and its text when the session ends and the call closes meanwhile", async () => {
			const overruled: DecisionCall = { ...decidedCall, state: "in_progress", stateLabel: "In progress", note: "Keep #12 open", delivery: "sent", deliveredTo: "w-5512", standingEntryId: "d3" };
			serve(overruled, decidedHistory);
			const { client } = renderPanel();
			await userEvent.type(await screen.findByLabelText("What happened"), "Reopened #12 by hand");

			serve({ ...overruled, state: "done", stateLabel: "Done", outcome: "Session ended. No outcome was recorded.", outcomeReason: "session_ended" }, decidedHistory);
			await act(() => client.invalidateQueries());
			await screen.findByText("Session ended. No outcome was recorded.");
			expect(screen.getByLabelText("What happened")).toHaveValue("Reopened #12 by hand");
		});

		it.each([["not yet confirmed", false], ["confirmed", true]])("lets the person close a standing decision %s with an outcome", async (_label, carriedOut) => {
			serve({ ...decidedCall, decided: { ...decidedCall.decided!, carriedOut } }, decidedHistory);
			renderPanel();
			await userEvent.type(await screen.findByLabelText("What happened"), "Reviewed; #12 stays closed");
			await userEvent.click(screen.getByRole("button", { name: "Record outcome" }));
			expect(postMock).toHaveBeenCalledTimes(1);
			expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/outcome", {
				params: { path: { id: "dec_1" } },
				body: { text: "Reviewed; #12 stays closed" },
			});
		});

		it("overrules only with a note saying what to do instead", async () => {
			serve(decidedCall, decidedHistory);
			renderPanel();
			await userEvent.click(await screen.findByRole("button", { name: "Overrule" }));
			expect(postMock).not.toHaveBeenCalled();
			expect(screen.getByLabelText("What to do instead")).toHaveAccessibleDescription("Say what to do instead.");
			await userEvent.type(screen.getByLabelText("What to do instead"), "Keep #12 open");
			await userEvent.click(screen.getByRole("button", { name: "Overrule" }));
			expect(postMock).toHaveBeenCalledWith("/api/v1/decisions/{id}/overrule", { params: { path: { id: "dec_1" } }, body: { note: "Keep #12 open" } });
		});

		it("tells its history", async () => {
			serve(decidedCall, decidedHistory);
			renderPanel();
			const list = await openHistory();
			expect([...list.querySelectorAll("[data-slot='history-what']")].map((node) => node.textContent)).toEqual([
				"Decided for you: Closed the duplicate pull request #12",
				"Carried out",
				"Overruled",
			]);
			expect(within(list).getByText("Keep #12 open")).toBeInTheDocument();
		});
	});
});
