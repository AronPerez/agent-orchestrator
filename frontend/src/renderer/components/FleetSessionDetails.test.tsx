import { act, cleanup, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { appI18n } from "../i18n";
import { FleetSessionDetails } from "./FleetSessionDetails";
import type { WorkspaceSession } from "../types/workspace";
import { sessionUiKey } from "../lib/hosts";
import { useUiStore } from "../stores/ui-store";

const { get, resolveHost } = vi.hoisted(() => ({ get: vi.fn(), resolveHost: vi.fn() }));
// The block must not read anything: both ways to reach a daemon are watched.
vi.mock("../lib/api-client", () => ({ apiClient: { GET: get } }));
vi.mock("../lib/host-clients", () => ({
	clientForSessionHost: (hostId?: string) => {
		resolveHost(hostId);
		return { GET: get };
	},
}));

const orchestrator: WorkspaceSession = {
	id: "orch",
	workspaceId: "p",
	updatedAt: "2026-11-03T00:00:00Z",
	prs: [],
	workspaceName: "P",
	title: "Orchestrator",
	kind: "orchestrator",
	provider: "codex",
	status: "working",
};
const worker: WorkspaceSession = {
	...orchestrator,
	id: "worker",
	parentSessionId: "manager",
	title: "Implement login",
	kind: "worker",
	issueId: "TASK-1",
};

function renderDetails(session = orchestrator, parentName?: string) {
	const open = vi.fn();
	const close = vi.fn();
	const rendered = render(
		<FleetSessionDetails
			onClose={close}
			onOpen={open}
			parentName={parentName}
			roleLabel="Worker"
			session={session}
			statusLabel="Working"
		/>,
	);
	return { ...rendered, open, close };
}

beforeEach(() => {
	get.mockReset();
	resolveHost.mockClear();
});
afterEach(cleanup);

describe("FleetSessionDetails", () => {
	it("localizes its labels", async () => {
		await appI18n.changeLanguage("es");
		try {
			renderDetails();
			expect(screen.getByRole("group", { name: appI18n.t("fleet.selected") })).toBeInTheDocument();
			expect(screen.getByText(appI18n.t("fleet.work"))).toBeInTheDocument();
		} finally {
			await appI18n.changeLanguage("en");
		}
	});

	it("shows the session's work and parent, opens it and closes on Escape", () => {
		const { open, close } = renderDetails(worker, "Release coordination");
		expect(screen.getByText("TASK-1")).toBeInTheDocument();
		expect(screen.getByText("Worker · Working")).toBeInTheDocument();
		expect(screen.getByText("Spawned by Release coordination")).toBeInTheDocument();
		fireEvent.click(screen.getByRole("button", { name: "Open session" }));
		expect(open).toHaveBeenCalledTimes(1);
		fireEvent.keyDown(screen.getByRole("button", { name: "Open session" }), { key: "Escape" });
		expect(close).toHaveBeenCalledTimes(1);
	});

	it("says when no parent is recorded", () => {
		renderDetails(worker);
		expect(screen.getByText("No recorded parent. Older sessions may predate lineage tracking.")).toBeInTheDocument();
	});

	it("shows PR, checks and artifact details", () => {
		renderDetails({
			...worker,
			prs: [{ url: "https://example.test/pr/44", number: 44, state: "open", ci: "passing", review: "approved", mergeability: "clean", reviewComments: false, updatedAt: worker.updatedAt }],
			artifactFiles: [{ kind: "file", name: "evidence.txt", path: "evidence.txt", size: 12, updatedAt: worker.updatedAt }],
		});
		expect(screen.getByRole("link", { name: "PR #44" })).toHaveAttribute("href", "https://example.test/pr/44");
		expect(screen.getByText("CI: passing · Review: approved")).toBeVisible();
		expect(screen.getByText("Artifacts: 1 · Open session to inspect")).toBeVisible();
	});

	it("lists no reports or messages and reads nothing from a daemon", async () => {
		renderDetails(worker, "Release coordination");
		// Give any stray request a turn to start before checking that none did.
		await new Promise((resolve) => setTimeout(resolve, 0));
		expect(screen.queryByText("Communication")).not.toBeInTheDocument();
		expect(screen.queryByRole("list")).not.toBeInTheDocument();
		expect(get).not.toHaveBeenCalled();
		expect(resolveHost).not.toHaveBeenCalled();
	});

	it.each([
		["a needs_input status", { status: "needs_input" }],
		["an agent waiting for input", { activity: { state: "waiting_input", lastActivityAt: worker.updatedAt } }],
		["a blocked agent", { activity: { state: "blocked", lastActivityAt: worker.updatedAt } }],
		["a Needs input row", { displayStatus: "Needs input" }],
	] satisfies [string, Partial<WorkspaceSession>][])("offers Reply for %s, which only opens the session", (_, facts) => {
		const { open, close } = renderDetails({ ...worker, ...facts });
		expect(screen.queryByRole("button", { name: "Open session" })).not.toBeInTheDocument();
		fireEvent.click(screen.getByRole("button", { name: "Reply" }));
		expect(open).toHaveBeenCalledTimes(1);
		expect(close).not.toHaveBeenCalled();
		expect(screen.queryByText("Waiting for your answer in the session.")).not.toBeInTheDocument();
		expect(get).not.toHaveBeenCalled();
	});

	// Reply asks for the chat, which a narrow window's side panel would lie over.
	it.each([["here", undefined], ["on another machine", "build-box"]])("closes a side panel left open for a session %s before Reply opens it, on a narrow window", (_, hostId) => {
		const width = window.innerWidth;
		window.innerWidth = 390;
		const key = sessionUiKey(worker.id, hostId);
		useUiStore.setState({ inspectorSessions: { [key]: { isOpen: true, view: "summary" } } });
		try {
			const { open } = renderDetails({ ...worker, hostId, status: "needs_input" });
			fireEvent.click(screen.getByRole("button", { name: "Reply" }));
			expect(useUiStore.getState().inspectorSessions[key]?.isOpen).toBe(false);
			expect(open).toHaveBeenCalledTimes(1);
		} finally {
			window.innerWidth = width;
		}
	});

	it.each([
		["failing checks", { status: "ci_failed" }],
		["no recent signal", { status: "no_signal" }],
		["a terminated session with a stale request", { status: "terminated", isTerminated: true, activity: { state: "waiting_input", lastActivityAt: worker.updatedAt } }],
		["a terminated status without the flag", { status: "terminated", activity: { state: "waiting_input", lastActivityAt: worker.updatedAt } }],
		["the terminated flag without the status", { status: "needs_input", isTerminated: true }],
	] satisfies [string, Partial<WorkspaceSession>][])("keeps Open session for %s", (_, facts) => {
		renderDetails({ ...worker, ...facts });
		expect(screen.getByRole("button", { name: "Open session" })).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Reply" })).not.toBeInTheDocument();
	});

	it("keeps a branch that is still being named private, and shows the real one", () => {
		const provisional: WorkspaceSession = { ...worker, branch: "wip/provisional", branchNaming: true };
		const view = renderDetails(provisional);
		expect(screen.queryByText("wip/provisional")).not.toBeInTheDocument();
		view.rerender(<FleetSessionDetails onClose={vi.fn()} onOpen={vi.fn()} roleLabel="Worker" session={{ ...provisional, branchNaming: false, branch: "fix/login" }} statusLabel="Working" />);
		expect(screen.getByText("fix/login")).toBeInTheDocument();
	});

	it("says the session ID once, above the reason and role, then the actions", () => {
		const open = vi.fn();
		const focusTeam = vi.fn();
		const view = render(
			<FleetSessionDetails onClose={vi.fn()} onFocusTeam={focusTeam} onOpen={open} roleLabel="Worker" session={{ ...worker, id: "store-214" }} statusLabel="Needs input" />,
		);
		const id = screen.getByText("store-214");
		const reason = screen.getByText("Worker · Needs input");
		const action = screen.getByRole("button", { name: "Open session" });
		const team = screen.getByRole("button", { name: "Focus team" });
		for (const [before, after] of [[screen.getByRole("heading", { level: 2, name: "Implement login" }), id], [id, reason], [reason, action], [action, team]]) {
			expect(before!.compareDocumentPosition(after!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
		}
		expect(team).toHaveClass("w-full");
		fireEvent.click(team);
		expect(focusTeam).toHaveBeenCalledTimes(1);
		expect(open).not.toHaveBeenCalled();

		view.rerender(<FleetSessionDetails onClose={vi.fn()} onOpen={open} roleLabel="Worker" session={{ ...worker, id: "store-214", title: "" }} statusLabel="Working" />);
		expect(screen.getByRole("heading", { level: 2, name: "store-214" })).toBeInTheDocument();
		expect(screen.getAllByText("store-214")).toHaveLength(1);
		expect(screen.queryByRole("button", { name: "Focus team" })).not.toBeInTheDocument();
	});

	describe("what to do when the session needs the person", () => {
		const checkFailed = "The last check failed. Open the session to review what happened.";
		const awaitsAnswer = "The agent is waiting for your answer. Reply to let it continue.";
		const waiting = (state: "waiting_input" | "blocked") => ({ activity: { state, lastActivityAt: worker.updatedAt } });
		const failingPr = { url: "https://example.test/pr/44", number: 44, state: "open", ci: "failing", review: "approved", mergeability: "clean", reviewComments: false, updatedAt: worker.updatedAt } as const;

		it.each([
			["a failed check", { status: "ci_failed", displayStatus: "CI failing" }, checkFailed, "Open session"],
			["a failed check from an older service", { status: "ci_failed" }, checkFailed, "Open session"],
			["a question", { status: "needs_input", displayStatus: "Needs input", ...waiting("waiting_input") }, awaitsAnswer, "Reply"],
			["an approval", { status: "needs_input", displayStatus: "Blocked", ...waiting("blocked") }, awaitsAnswer, "Reply"],
			["a question while a check failed", { status: "ci_failed", displayStatus: "Needs input", ...waiting("waiting_input") }, awaitsAnswer, "Reply"],
		] satisfies [string, Partial<WorkspaceSession>, string, string][])("says it for %s, right after the status", (_, facts, sentence, action) => {
			renderDetails({ ...worker, ...facts });
			const hint = screen.getByText(sentence);
			expect(screen.getByText("Worker · Working").nextElementSibling).toBe(hint);
			expect(screen.getByRole("button", { name: action })).toBeInTheDocument();
			expect(screen.queryByText(sentence === checkFailed ? awaitsAnswer : checkFailed)).not.toBeInTheDocument();
		});

		it.each([
			["a working session", {}],
			["an agent already fixing the check", { displayStatus: "Fixing CI failures", prs: [failingPr] }],
			["merge conflicts", { displayStatus: "Merge conflicts" }],
			["requested changes", { status: "changes_requested", displayStatus: "Changes requested", prs: [failingPr] }],
			["a mergeable session", { status: "mergeable", displayStatus: "Mergeable" }],
			["an archived session with a failed check", { status: "ci_failed", isTerminated: true }],
			["an archived session with a stale question", { status: "needs_input", isTerminated: true }],
		] satisfies [string, Partial<WorkspaceSession>][])("says nothing for %s", (_, facts) => {
			renderDetails({ ...worker, ...facts });
			expect(screen.queryByText(checkFailed)).not.toBeInTheDocument();
			expect(screen.queryByText(awaitsAnswer)).not.toBeInTheDocument();
		});
	});

	it("leaves out a parent the view already shows and keeps the context it is given", () => {
		render(
			<FleetSessionDetails context={["On Build box · Offline", "Parent unavailable"]} onClose={vi.fn()} onOpen={vi.fn()} parentName={null} roleLabel="Worker" session={worker} statusLabel="Working" />,
		);
		expect(screen.queryByText(/Spawned by|No recorded parent/)).not.toBeInTheDocument();
		expect(screen.getByText("On Build box · Offline")).toBeInTheDocument();
		expect(screen.getByText("Parent unavailable")).toBeInTheDocument();
	});

	describe("goal", () => {
		const now = new Date("2026-11-03T10:00:00Z");
		const goal = "Update an archive list and keep the existing sort order.";
		const heading = () => screen.queryByRole("heading", { level: 3, name: "Goal" });

		beforeEach(() => {
			vi.useFakeTimers({ toFake: ["Date", "setInterval", "clearInterval"] });
			vi.setSystemTime(now);
		});
		afterEach(() => {
			vi.useRealTimers();
			vi.restoreAllMocks();
			vi.unstubAllGlobals();
		});

		it("shows the goal between the parent and the work, with a time left that keeps counting", () => {
			renderDetails({ ...worker, goal, timeboxDeadlineAt: "2026-11-03T10:45:00Z" }, "Release coordination");
			expect(screen.getAllByRole("heading", { level: 3 }).map((item) => item.textContent)).toEqual(["Goal", "Work"]);
			expect(screen.getByText(goal)).toBeInTheDocument();
			expect(screen.getByText("45m left")).toBeInTheDocument();
			act(() => vi.advanceTimersByTime(5 * 60_000));
			expect(screen.getByText("40m left")).toBeInTheDocument();
		});

		it("hides stopped session time and restores it when the session resumes", () => {
			const interval = vi.spyOn(window, "setInterval");
			const stopped = { ...worker, status: "merged" as const, isTerminated: true, goal: "Finish work", timeboxDeadlineAt: "2026-11-03T10:45:00Z" };
			const view = renderDetails(stopped);
			expect(screen.getByText("Finish work")).toBeInTheDocument();
			expect(screen.queryByText("45m left")).not.toBeInTheDocument();
			expect(interval).not.toHaveBeenCalled();
			view.rerender(<FleetSessionDetails onClose={vi.fn()} onOpen={vi.fn()} roleLabel="Worker" session={{ ...stopped, isTerminated: false }} statusLabel="Working" />);
			expect(screen.getByText("45m left")).toBeInTheDocument();
		});

		it("says when the time has run out", () => {
			renderDetails({ ...worker, goal, timeboxDeadlineAt: "2026-11-03T09:59:00Z" });
			expect(screen.getByText("Time limit reached")).toBeInTheDocument();
		});

		it("keeps saying the limit is reached once it is recorded, even when the app clock is behind, and runs no clock", () => {
			const interval = vi.spyOn(window, "setInterval");
			const reached = { ...worker, goal, timeboxDeadlineAt: "2026-11-03T12:00:00Z", contractOutcome: "limit_hit" as const };
			const view = renderDetails(reached);
			expect(screen.getByText("Time limit reached")).toBeInTheDocument();
			expect(interval).not.toHaveBeenCalled();
			view.rerender(<FleetSessionDetails onClose={vi.fn()} onOpen={vi.fn()} roleLabel="Worker" session={{ ...reached, isTerminated: true }} statusLabel="Terminated" />);
			expect(screen.queryByText("Time limit reached")).not.toBeInTheDocument();
		});

		it.each(["met", "blocked"] as const)("shows an ended contract (%s) without a time, and runs no clock", (contractOutcome) => {
			const interval = vi.spyOn(window, "setInterval");
			renderDetails({ ...worker, goal, timeboxDeadlineAt: "2026-11-03T12:00:00Z", contractOutcome });
			expect(heading()).toBeInTheDocument();
			expect(screen.getByText(goal)).toBeInTheDocument();
			expect(screen.queryByText(/left$|Time limit reached/)).not.toBeInTheDocument();
			expect(interval).not.toHaveBeenCalled();
		});

		it("shows no goal and no verification when the session has neither", () => {
			renderDetails({ ...worker, goal: "  ", timeboxDeadlineAt: "2026-11-03T12:00:00Z" });
			expect(screen.getAllByRole("heading", { level: 3 }).map((item) => item.textContent)).toEqual(["Work"]);
			expect(screen.queryByText(/left$/)).not.toBeInTheDocument();
		});

		/** jsdom has no layout: a goal of `lines` lines, cut to three while it is clamped. */
		function layOut(initialLines: number) {
			let lines = initialLines;
			const observers = new Set<ResizeObserverCallback>();
			vi.stubGlobal("ResizeObserver", class {
				constructor(private callback: ResizeObserverCallback) {}
				observe() { observers.add(this.callback); }
				unobserve() {}
				disconnect() { observers.delete(this.callback); }
			});
			vi.spyOn(Element.prototype, "scrollHeight", "get").mockImplementation(() => lines * 16);
			vi.spyOn(Element.prototype, "clientHeight", "get").mockImplementation(function (this: Element) {
				return (this.classList.contains("line-clamp-3") ? Math.min(lines, 3) : lines) * 16;
			});
			return (next: number) => act(() => {
				lines = next;
				observers.forEach((callback) => callback([], {} as ResizeObserver));
			});
		}

		it("opens and closes a cut goal from the keyboard", async () => {
			layOut(5);
			renderDetails({ ...worker, goal, timeboxDeadlineAt: "2026-11-03T12:00:00Z" });
			const text = screen.getByText(goal);
			const more = screen.getByRole("button", { name: "Show more" });
			expect(text).toHaveClass("line-clamp-3");
			expect(text).not.toHaveAttribute("title");
			expect(more).toHaveAttribute("aria-expanded", "false");
			expect(more).toHaveAttribute("aria-controls", text.id);
			// Goal, then its button, then the time left.
			expect(text.compareDocumentPosition(more) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
			expect(more.compareDocumentPosition(screen.getByText("2h left")) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();

			more.focus();
			await userEvent.keyboard("{Enter}");
			const less = screen.getByRole("button", { name: "Show less" });
			expect(less).toHaveAttribute("aria-expanded", "true");
			expect(less).toHaveFocus();
			expect(text).not.toHaveClass("line-clamp-3");

			await userEvent.keyboard(" ");
			expect(screen.getByRole("button", { name: "Show more" })).toHaveAttribute("aria-expanded", "false");
			expect(text).toHaveClass("line-clamp-3");
		});

		it("preserves list lines and blank lines when opened", () => {
			layOut(7);
			const list = "One\r\nTwo\r\nThree\r\n\r\nFour\r\nFive\r\nSix";
			renderDetails({ ...worker, goal: list });
			const text = screen.getByText((_, element) => element?.textContent === list && element.tagName === "P");
			expect(text).toHaveClass("whitespace-pre-line", "line-clamp-3");
			fireEvent.click(screen.getByRole("button", { name: "Show more" }));
			expect(text).not.toHaveClass("line-clamp-3");
			expect(text.textContent).toBe(list);
		});

		it("has no button when the goal fits", () => {
			layOut(3);
			renderDetails({ ...worker, goal });
			expect(screen.getByText(goal)).toBeInTheDocument();
			expect(screen.queryByRole("button", { name: /Show (more|less)/ })).not.toBeInTheDocument();
		});

		it("keeps the button of an open goal through a resize, until the goal fits", () => {
			const resizeTo = layOut(5);
			renderDetails({ ...worker, goal });
			fireEvent.click(screen.getByRole("button", { name: "Show more" }));
			resizeTo(4);
			expect(screen.getByRole("button", { name: "Show less" })).toHaveAttribute("aria-expanded", "true");
			expect(screen.getByText(goal)).not.toHaveClass("line-clamp-3");
			resizeTo(2);
			expect(screen.queryByRole("button", { name: /Show (more|less)/ })).not.toBeInTheDocument();
		});

		it("keeps focus in the details when a focused toggle disappears", () => {
			const resizeTo = layOut(5);
			const { close } = renderDetails({ ...worker, goal });
			fireEvent.click(screen.getByRole("button", { name: "Show more" }));
			screen.getByRole("button", { name: "Show less" }).focus();
			resizeTo(2);
			expect(screen.getByText(goal)).toHaveFocus();
			fireEvent.keyDown(document.activeElement!, { key: "Escape" });
			expect(close).toHaveBeenCalledTimes(1);
		});

		it("does not move focus when an unfocused toggle disappears", () => {
			const resizeTo = layOut(5);
			renderDetails({ ...worker, goal });
			fireEvent.click(screen.getByRole("button", { name: "Show more" }));
			const open = screen.getByRole("button", { name: "Open session" });
			open.focus();
			resizeTo(2);
			expect(open).toHaveFocus();
		});
	});

	describe("verification", () => {
		const revision = "clean-revision";
		const passed: WorkspaceSession = {
			...worker,
			branchState: { commits: 1, unpushed: 0, behind: 0, workspaceRevision: revision },
			latestDoneReport: {
				id: "report",
				verification: {
					state: "passed",
					evidence: "verification/report.txt",
					startedAt: "2026-11-03T09:00:00Z",
					completedAt: "2026-11-03T09:05:00Z",
					workspaceRevision: revision,
					interactionAt: "2026-11-03T09:05:00Z",
				},
			},
		};
		const tampered: WorkspaceSession["prs"] = [{
			url: "https://example.test/pr/45", number: 45, state: "open", ci: "passing", review: "none", mergeability: "clean", reviewComments: false, updatedAt: worker.updatedAt,
			tamper: { headSha: "head", assessedAt: worker.updatedAt, testFilesDeleted: 2 },
		}];

		it.each([
			["Verified", passed],
			["Unverified", { ...passed, latestDoneReport: { id: "report" } }],
			["Unverified", { ...passed, latestDoneReport: { ...passed.latestDoneReport!, superseded: true } }],
			["Tampering suspected", { ...passed, prs: tampered }],
			// Pull request facts alone are enough: no done report here.
			["Tampering suspected", { ...worker, prs: tampered }],
		] satisfies [string, WorkspaceSession][])("says %s in words beside a hidden icon, before the work", (label, session) => {
			renderDetails(session);
			expect(screen.getAllByRole("heading", { level: 3 }).map((item) => item.textContent)).toEqual(["Verification", "Work"]);
			const marker = screen.getByText(label);
			expect(marker.parentElement!.querySelector("svg")).toHaveAttribute("aria-hidden", "true");
			// The reasons and the evidence stay in the session.
			expect(screen.queryByRole("list")).not.toBeInTheDocument();
			expect(screen.getAllByRole("button")).toHaveLength(1);
		});

		it("comes after the goal", () => {
			renderDetails({ ...passed, goal: "Update an archive list." });
			expect(screen.getAllByRole("heading", { level: 3 }).map((item) => item.textContent)).toEqual(["Goal", "Verification", "Work"]);
		});
	});
});
