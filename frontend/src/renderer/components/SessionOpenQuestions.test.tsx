import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { DecisionCall } from "../lib/decision-inbox";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";

const { board, connected, local, navigateMock, remote } = vi.hoisted(() => ({
	board: { current: {} as { isError: boolean; data?: { calls: unknown[]; servingHostId: string } } },
	connected: { current: ["h_box"] as string[] },
	local: { current: [] as unknown[] },
	navigateMock: vi.fn(),
	remote: { current: [] as unknown[] },
}));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigateMock }));
vi.mock("../hooks/useDecisionInbox", () => ({ useDecisionBoard: () => board.current }));
vi.mock("../hooks/useHostConnection", () => ({ useConnectedHosts: () => connected.current }));
vi.mock("../hooks/useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ isSuccess: true, isError: false, data: local.current }),
	useRemoteHostWorkspacesQuery: () => ({ isSuccess: true, isError: false, data: remote.current }),
	useCachedRemoteWorkspaces: () => remote.current,
}));

import { SessionOpenQuestions } from "./SessionOpenQuestions";
import { SessionWaitingOn } from "./SessionWaitingOn";

const session = (id: string, overrides: Partial<WorkspaceSession> = {}) => ({ id, workspaceId: "shop", title: id, ...overrides }) as WorkspaceSession;
const workspaces = (...sessions: WorkspaceSession[]) => [{ id: "shop", name: "shop", path: "/shop", sessions }] as WorkspaceSummary[];

const call = (id: string, title: string, overrides: Partial<DecisionCall> = {}) => ({
	id,
	title,
	state: "needs_you",
	hostId: "h_here",
	ownerSessionId: "w-1",
	raisedAt: "2026-12-20T16:00:00Z",
	...overrides,
}) as DecisionCall;

const load = (...calls: DecisionCall[]) => {
	board.current = { isError: false, data: { calls, servingHostId: "h_here" } };
};

beforeEach(() => {
	navigateMock.mockReset();
	connected.current = ["h_box"];
	local.current = workspaces(session("w-1"), session("orch", { kind: "orchestrator" }));
	remote.current = workspaces(session("w-1"));
	load();
});

describe("SessionOpenQuestions", () => {
	it("shows one question with a dark button that opens it in Decisions", async () => {
		load(call("dec_1", "Which paper size should the recipe export use first?"));
		render(<SessionOpenQuestions session={session("w-1")} />);

		expect(screen.getByRole("button", { name: "Needs you" })).toHaveAttribute("aria-expanded", "true");
		const open = screen.getByRole("button", { name: "Open decision" });
		expect(open).toHaveAccessibleDescription("Which paper size should the recipe export use first?");
		expect(open).toHaveClass("text-primary-foreground");
		await userEvent.click(open);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "dec_1" } });
	});

	it("lists several questions longest waiting first, each with a quieter button of its own", async () => {
		load(
			call("dec_new", "Ship the export without photos?", { raisedAt: "2026-12-20T16:30:00Z" }),
			call("dec_old", "Which paper size should the recipe export use first?"),
		);
		render(<SessionOpenQuestions session={session("w-1")} />);

		const rows = screen.getAllByRole("listitem");
		expect(rows.map((row) => within(row).getByText(/\?$/).textContent)).toEqual([
			"Which paper size should the recipe export use first?",
			"Ship the export without photos?",
		]);
		const buttons = screen.getAllByRole("button", { name: "Open decision" });
		expect(buttons.map((button) => button.className.includes("text-secondary-foreground"))).toEqual([true, true]);
		expect(buttons[1]).toHaveAccessibleDescription("Ship the export without photos?");
		await userEvent.click(buttons[1]!);
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "dec_new" } });
	});

	it("shows the affected count beside the decision only when another active session waits", () => {
		load(call("dec_1", "First?"));
		const { rerender } = render(<SessionOpenQuestions session={session("w-1")} />);
		expect(screen.queryByText(/sessions affected/)).not.toBeInTheDocument();
		local.current = workspaces(session("w-1"), session("w-2", { waitingOn: { sessionId: "w-1", reportId: "r", note: "Waiting", since: "2026-01-01" } }));
		rerender(<SessionOpenQuestions session={session("w-1")} />);
		expect(screen.getByText("2 sessions affected")).toBeInTheDocument();
	});

	it("counts a live waiter even when the requester has ended", () => {
		load(call("dec_1", "First?"));
		const owner = session("w-1", { isTerminated: true });
		local.current = workspaces(owner, session("w-2", { waitingOn: { sessionId: "w-1", reportId: "r", note: "Waiting", since: "2026-01-01" } }));
		render(<SessionOpenQuestions session={owner} />);
		expect(screen.getByText("1 session affected")).toBeInTheDocument();
	});

	it("reaches each button with the keyboard", async () => {
		load(call("dec_1", "First?"));
		render(<SessionOpenQuestions session={session("w-1")} />);

		await userEvent.tab();
		await userEvent.tab();
		expect(screen.getByRole("button", { name: "Open decision" })).toHaveFocus();
		await userEvent.keyboard("{Enter}");
		expect(navigateMock).toHaveBeenCalledWith({ to: "/decisions", search: { view: "needs", call: "dec_1" } });
	});

	it("shows nothing without a question, while the board loads, and when it failed", () => {
		const { container, rerender } = render(<SessionOpenQuestions session={session("w-1")} />);
		expect(container).toBeEmptyDOMElement();

		board.current = { isError: false };
		rerender(<SessionOpenQuestions session={session("w-1")} />);
		expect(container).toBeEmptyDOMElement();

		load(call("dec_1", "First?"));
		board.current = { ...board.current, isError: true };
		rerender(<SessionOpenQuestions session={session("w-1")} />);
		expect(container).toBeEmptyDOMElement();
	});

	it("shows nothing when the board's answer has no list", () => {
		board.current = { isError: false, data: {} as { calls: unknown[]; servingHostId: string } };
		const { container } = render(<SessionOpenQuestions session={session("w-1")} />);
		expect(container).toBeEmptyDOMElement();
	});

	it("never matches a session with the same id on another computer", () => {
		load(call("dec_box", "Asked on the box?", { hostId: "h_box" }), call("dec_here", "Asked here?"), call("dec_far", "Asked far away?", { hostId: "h_far" }));
		const { rerender } = render(<SessionOpenQuestions session={session("w-1")} />);
		expect(screen.getAllByText(/^Asked/).map((node) => node.textContent)).toEqual(["Asked here?"]);

		rerender(<SessionOpenQuestions hostId="h_box" session={session("w-1", { hostId: "h_box" })} />);
		expect(screen.getAllByText(/^Asked/).map((node) => node.textContent)).toEqual(["Asked on the box?"]);
	});

	it("keeps one session id on two connected computers apart", () => {
		connected.current = ["box-a", "box-b"];
		remote.current = workspaces(session("same-session"));
		load(
			call("dec_a", "Asked on box A?", { hostId: "box-a", ownerSessionId: "same-session" }),
			call("dec_b", "Asked on box B?", { hostId: "box-b", ownerSessionId: "same-session" }),
		);
		const { rerender } = render(<SessionOpenQuestions hostId="box-a" session={session("same-session", { hostId: "box-a" })} />);
		expect(screen.getAllByText(/^Asked/).map((node) => node.textContent)).toEqual(["Asked on box A?"]);

		rerender(<SessionOpenQuestions hostId="box-b" session={session("same-session", { hostId: "box-b" })} />);
		expect(screen.getAllByText(/^Asked/).map((node) => node.textContent)).toEqual(["Asked on box B?"]);
	});

	it("shows nothing for a Cloud session that shares an id with a local one", () => {
		load(call("dec_1", "First?"));
		const { container } = render(<SessionOpenQuestions session={session("w-1", { cloud: { orgId: "org" } as WorkspaceSession["cloud"] })} />);
		expect(container).toBeEmptyDOMElement();
	});

	it("shows the orchestrator's question on the orchestrator only", () => {
		load(call("dec_1", "Which page first?", { ownerSessionId: "orch" }));
		const { container, rerender } = render(<SessionOpenQuestions session={session("w-1", { parentSessionId: "orch" })} />);
		expect(container).toBeEmptyDOMElement();

		rerender(<SessionOpenQuestions session={session("orch", { kind: "orchestrator" })} />);
		expect(screen.getByText("Which page first?")).toBeInTheDocument();
	});

	it("drops a question once it is answered elsewhere, and never shows one decided for the person", () => {
		load(call("dec_1", "First?"), call("dec_auto", "Decided already?", { state: "decided" }));
		const { container, rerender } = render(<SessionOpenQuestions session={session("w-1")} />);
		expect(screen.getByText("First?")).toBeInTheDocument();
		expect(screen.queryByText("Decided already?")).not.toBeInTheDocument();

		load(call("dec_1", "First?", { state: "in_progress" }));
		rerender(<SessionOpenQuestions session={session("w-1")} />);
		expect(container).toBeEmptyDOMElement();
	});
});

describe("SessionWaitingOn", () => {
	const waitingOn = { sessionId: "target", reportId: "r-1", note: "Need the results", since: "2026-12-20T16:00:00Z" };
	it("omits the section when there is no wait, including an older response", () => {
		const { container } = render(<SessionWaitingOn session={session("w-1")} />);
		expect(container).toBeEmptyDOMElement();
	});

	it("shows a question before the target and note", () => {
		local.current = workspaces(session("w-1", { waitingOn }), session("target", { title: "Builder" }));
		load(call("dec_1", "Choose a format?"));
		const worker = session("w-1", { waitingOn });
		render(<><SessionOpenQuestions session={worker} /><SessionWaitingOn session={worker} /></>);
		const headings = screen.getAllByRole("button");
		expect(headings[0]).toHaveTextContent("Needs you");
		expect(screen.getByRole("button", { name: "Waiting for Builder · target" })).toBeInTheDocument();
		expect(screen.getByText("Need the results")).toBeInTheDocument();
	});

	it("marks only an archived target as ended", () => {
		local.current = workspaces(session("target", { title: "Builder", isTerminated: true }));
		const { rerender } = render(<SessionWaitingOn session={session("w-1", { waitingOn })} />);
		expect(screen.getByText("Session ended")).toBeInTheDocument();
		local.current = workspaces(session("target", { title: "Builder", status: "exited" }));
		rerender(<SessionWaitingOn session={session("w-1", { waitingOn })} />);
		expect(screen.queryByText("Session ended")).not.toBeInTheDocument();
	});

	it("keeps the wait when its target is unknown and reads the owning remote computer", () => {
		remote.current = workspaces(session("w-1", { waitingOn }), session("target", { title: "Remote builder" }));
		local.current = workspaces(session("target", { title: "Local builder", isTerminated: true }));
		const { rerender } = render(<SessionWaitingOn hostId="h_box" session={session("w-1", { waitingOn })} />);
		expect(screen.getByRole("button", { name: "Waiting for Remote builder · target" })).toBeInTheDocument();
		remote.current = workspaces(session("w-1", { waitingOn }));
		rerender(<SessionWaitingOn hostId="h_box" session={session("w-1", { waitingOn })} />);
		expect(screen.getByRole("button", { name: "Waiting for target" })).toBeInTheDocument();
		expect(screen.queryByText("Session ended")).not.toBeInTheDocument();
	});

	it("uses the refreshed remote session instead of a stale inspector prop", () => {
		const worker = session("w-1");
		remote.current = workspaces(worker, session("target", { title: "Builder" }));
		const { container, rerender } = render(<SessionWaitingOn hostId="h_box" session={worker} />);
		expect(container).toBeEmptyDOMElement();
		remote.current = workspaces(session("w-1", { waitingOn }), session("target", { title: "Builder" }));
		rerender(<SessionWaitingOn hostId="h_box" session={worker} />);
		expect(screen.getByText("Need the results")).toBeInTheDocument();
		remote.current = workspaces(worker, session("target", { title: "Builder" }));
		rerender(<SessionWaitingOn hostId="h_box" session={session("w-1", { waitingOn })} />);
		expect(container).toBeEmptyDOMElement();
	});
});
