import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { components } from "../../api/schema";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { toWorkspaceSession } from "../hooks/useWorkspaceQuery";
import { LOCAL_HOST } from "../lib/hosts";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import { FleetOverview } from "./FleetOverview";

const realDetails = vi.hoisted(() => ({ shown: false }));
// The details block is covered in FleetSessionDetails.test.tsx; here only what
// the tree hands it matters, unless a test asks for the real one.
vi.mock("./FleetSessionDetails", async (importOriginal) => {
	const { FleetSessionDetails: RealDetails } = await importOriginal<typeof import("./FleetSessionDetails")>();
	return { FleetSessionDetails: (props: {
		session: WorkspaceSession;
		parentName?: string;
		roleLabel: string;
		statusLabel: string;
		onOpen: () => void;
		onClose: () => void;
	}) => realDetails.shown ? <RealDetails {...props} /> : (
		<div role="group" aria-label={`Details for ${props.session.title}`}>
			<p>{`${props.roleLabel} · ${props.statusLabel}`}</p>
			<p>{props.parentName ? `Spawned by ${props.parentName}` : "No recorded parent"}</p>
			<button type="button" onClick={props.onOpen}>Open session</button>
			<button type="button" onClick={props.onClose}>Close details</button>
		</div>
	) };
});

function session(
	id: string,
	title: string,
	status: WorkspaceSession["status"] = "working",
	overrides: Partial<WorkspaceSession> = {},
): WorkspaceSession {
	return {
		id,
		workspaceId: overrides.workspaceId ?? "project",
		workspaceName: overrides.workspaceName ?? "Project",
		title,
		provider: "codex",
		kind: "worker",
		status,
		updatedAt: "2026-11-17T12:00:00Z",
		prs: [],
		...overrides,
	};
}

function workspace(
	id: string,
	name: string,
	sessions: WorkspaceSession[],
	overrides: Partial<WorkspaceSummary> = {},
): WorkspaceSummary {
	return {
		id,
		name,
		path: `/code/${id}`,
		sessions: sessions.map((item) => ({ ...item, workspaceId: id, workspaceName: name })),
		...overrides,
	};
}

function host(hostId: string, label: string, status: RemoteHost["status"]): RemoteHost {
	return { hostId, label, status, url: `https://${hostId}.example.test` };
}

function pr(number: number, overrides: Partial<WorkspaceSession["prs"][number]> = {}): WorkspaceSession["prs"][number] {
	return {
		url: `https://example.test/pr/${number}`,
		number,
		state: "open",
		ci: "passing",
		review: "review_required",
		mergeability: "blocked",
		reviewComments: false,
		updatedAt: "2026-11-17T12:00:00Z",
		...overrides,
	};
}

function mappedSessionWithFailingPR(): WorkspaceSession {
	const view: components["schemas"]["ControllersSessionView"] = {
		activity: { state: "idle", lastActivityAt: "2026-11-17T12:00:00Z" },
		autoInjectCI: true,
		autoInjectReview: true,
		autoReviewEnabled: false,
		chatProviderPreserved: false,
		contractStalled: false,
		createdAt: "2026-11-17T12:00:00Z",
		displayStatus: "CI failing",
		id: "mapped-worker",
		isPinned: false,
		isTerminated: false,
		kanbanColumn: "validating",
		kind: "worker",
		lastEventAt: "2026-11-17T12:00:00Z",
		mode: "chat",
		unread: false,
		needsResume: false,
		outputType: "pr",
		prs: [{
			url: "https://example.test/pr/1",
			number: 1,
			state: "open",
			ci: "failing",
			review: "review_required",
			mergeability: "blocked",
			reviewComments: false,
			updatedAt: "2026-11-17T12:00:00Z",
		}],
		scmStatus: "ci_failed",
		status: "working",
		statusReadiness: "ready",
		terminateOnPrMerge: false,
		updatedAt: "2026-11-17T12:00:00Z",
		workspacePublished: true,
	};
	return toWorkspaceSession(view, { id: "project", name: "Project" });
}

/** A row counts what is under it only while it is folded, so fold it to read its roll-up. */
function fold(row: HTMLElement): HTMLElement {
	// The chevron folds any row; a click on a session row picks it instead.
	fireEvent.click(within(row).getByRole("button", { name: /^Collapse / }));
	expect(row).toHaveAttribute("aria-expanded", "false");
	return row;
}

function fleetNumber(element: HTMLElement | SVGSVGElement, name: string) {
	const value = element.style.getPropertyValue(name).trim();
	if (!/^-?(?:\d+\.?\d*|\.\d+)(?:px)?$/.test(value) || !Number.isFinite(parseFloat(value))) {
		throw new Error(`Missing or invalid ${name}: ${value}`);
	}
	return parseFloat(value);
}

/** Where a card sits in the canvas's room: its place in the drawing with the pan and zoom applied. */
function drawnAt(card: HTMLElement) {
	const surface = card.closest<HTMLElement>(".fleet-canvas")!;
	const [x, y, k] = ["--fleet-pan-x", "--fleet-pan-y", "--fleet-zoom"].map((name) => fleetNumber(surface, name));
	const top = parseFloat(card.style.top);
	return { left: x + k * parseFloat(card.style.left), top: y + k * top, bottom: y + k * (top + parseFloat(card.style.height)) };
}

describe("FleetOverview", () => {
	beforeEach(() => window.localStorage.clear());

	it("keeps host-local project and session identities separate and opens the selected machine", async () => {
		const onOpen = vi.fn();
		const local = workspace("project", "Alpha", [session("same", "Fix cache")]);
		const remote = workspace("project", "Alpha", [session("same", "Fix cache", "idle", { hostId: "build-box" })], { hostId: "build-box" });

		render(
			<FleetOverview
				localWorkspaces={[local]}
				onOpen={onOpen}
				remoteHosts={[host("build-box", "Build box", "connected")]}
				remoteWorkspaces={[remote]}
			/>,
		);

		expect(screen.getAllByText("Alpha")).toHaveLength(2);
		expect(screen.getByText("This computer")).toBeInTheDocument();
		expect(screen.getByText("Build box")).toBeInTheDocument();
		const sessions = screen.getAllByRole("treeitem", { name: /Fix cache/ });
		expect(sessions).toHaveLength(2);

		await userEvent.click(sessions[1]!);
		expect(onOpen).not.toHaveBeenCalled();
		expect(screen.getByRole("group", { name: "Details for Fix cache" })).toBeInTheDocument();
		await userEvent.dblClick(sessions[1]!);
		expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ id: "same" }), "build-box");
	});

	it("toggles a session row's children on a chevron double-click without opening the session", async () => {
		const onOpen = vi.fn();
		const manager = session("manager", "Release manager", "working");
		const worker = session("worker", "Ship notes", "working", { parentSessionId: manager.id });
		render(<FleetOverview localWorkspaces={[workspace("project", "Alpha", [manager, worker])]} onOpen={onOpen} />);

		const managerRow = screen.getByRole("treeitem", { name: /Release manager/ });
		expect(managerRow).toHaveAttribute("aria-expanded", "true");
		await userEvent.dblClick(within(managerRow).getByRole("button", { name: "Collapse Release manager" }));

		expect(onOpen).not.toHaveBeenCalled();
		// Two clicks: collapse, then expand again.
		expect(managerRow).toHaveAttribute("aria-expanded", "true");
		expect(screen.getByRole("treeitem", { name: /Ship notes/ })).toBeInTheDocument();
	});

	it("orders branches that need a person first and shows ancestor rollups", () => {
		const manager = session("manager", "Release manager", "working");
		const blocked = session("blocked", "Answer deploy question", "needs_input", { parentSessionId: manager.id });
		const background = workspace("background", "Background", [session("background-worker", "Index docs")]);
		const urgent = workspace("urgent", "Urgent", [manager, blocked]);

		render(<FleetOverview localWorkspaces={[background, urgent]} onOpen={vi.fn()} />);

		const level = (depth: string) => screen.getAllByRole("treeitem").filter((row) => row.getAttribute("aria-level") === depth);
		const machines = level("1");
		expect(machines).toHaveLength(1);
		expect(machines[0]).toHaveTextContent("This computer");
		const projects = level("2");
		expect(projects[0]).toHaveTextContent("Urgent");
		expect(projects[1]).toHaveTextContent("Background");

		const managerRow = fold(screen.getByRole("treeitem", { name: /Release manager/ }));
		expect(managerRow).toHaveTextContent("Working");
		expect(managerRow).toHaveTextContent("1 Needs you");
		fold(projects[0]!);
		expect(projects[0]).toHaveTextContent("1 Needs you");
		expect(projects[0]).toHaveTextContent("1 Working");
		fold(machines[0]!);
		expect(machines[0]).toHaveTextContent("1 Needs you");
		expect(machines[0]).toHaveTextContent("2 Working");
	});

	it("keeps cached sessions visible on unreachable machines and lists hosts without a cache", () => {
		const cached = workspace(
			"remote-project",
			"Remote project",
			[session("cached-worker", "Cached worker", "idle", { hostId: "build-box" })],
			{ hostId: "build-box" },
		);

		render(
			<FleetOverview
				localWorkspaces={[]}
				onOpen={vi.fn()}
				remoteHosts={[
					host("build-box", "Build box", "offline"),
					host("empty-box", "Empty box", "offline"),
					host("checking-box", "Checking box", "connecting"),
				]}
				remoteWorkspaces={[cached]}
			/>,
		);

		const cachedMachine = screen.getByText("Build box").closest<HTMLElement>('[role="treeitem"]');
		expect(cachedMachine).not.toBeNull();
		expect(within(cachedMachine!).getByText("Offline")).toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: /Cached worker/ })).toBeInTheDocument();
		const uncachedMachine = screen.getByText("Empty box").closest<HTMLElement>('[role="treeitem"]');
		expect(uncachedMachine).not.toBeNull();
		expect(within(uncachedMachine!).getByText("Offline")).toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: /Checking box, Checking/ })).toBeInTheDocument();
	});

	it("does not apply empty remote readiness arrays to the local machine", () => {
		render(
			<FleetOverview
				localWorkspaces={[workspace("project", "Project", [session("local", "Local worker")])]}
				onOpen={vi.fn()}
				remoteFailedHostIds={[]}
				remoteLoadedProjectHostIds={[]}
				remoteLoadedSessionHostIds={[]}
			/>,
		);

		expect(screen.getByRole("treeitem", { name: /This computer/ })).not.toHaveAccessibleName(/Checking/);
	});

	it("hides cached project and session names immediately when a host rejects access", () => {
		const refused = {
			...host("build-box", "Build box", "offline"),
			failureReason: "unauthorized" as const,
		};
		const cached = workspace(
			"private-project",
			"Private project",
			[session("private-worker", "Private worker", "idle", { hostId: "build-box" })],
			{ hostId: "build-box" },
		);

		render(<FleetOverview localWorkspaces={[]} onOpen={vi.fn()} remoteHosts={[refused]} remoteWorkspaces={[cached]} />);

		expect(screen.queryByText("Private project")).not.toBeInTheDocument();
		expect(screen.queryByText("Private worker")).not.toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: /Build box, Access rejected/ })).toBeInTheDocument();
	});

	it("labels failed cached reads as stale and a connected first read as checking", () => {
		const cached = workspace(
			"remote-project",
			"Remote project",
			[session("cached", "Cached worker", "idle", { hostId: "build-box" })],
			{ hostId: "build-box" },
		);
		const { rerender } = render(
			<FleetOverview
				localWorkspaces={[]}
				onOpen={vi.fn()}
				remoteFailedHostIds={["build-box"]}
				remoteHosts={[host("build-box", "Build box", "connected")]}
				remoteLoadedProjectHostIds={["build-box"]}
				remoteLoadedSessionHostIds={["build-box"]}
				remoteWorkspaces={[cached]}
			/>,
		);

		expect(screen.getByRole("treeitem", { name: /Build box, Could not refresh sessions/ })).toBeInTheDocument();

		rerender(
			<FleetOverview
				localWorkspaces={[]}
				onOpen={vi.fn()}
				remoteFailedHostIds={[]}
				remoteHosts={[host("first-read", "New machine", "connected")]}
				remoteLoadedProjectHostIds={[]}
				remoteLoadedSessionHostIds={[]}
				remoteWorkspaces={[]}
			/>,
		);
		expect(screen.getByRole("treeitem", { name: /New machine, Checking/ })).toBeInTheDocument();
	});

	it("rolls multiple PRs and failing checks from an active worker through every ancestor", () => {
		const coordinator = session("orch", "Coordinator", "working", { kind: "orchestrator" });
		const worker = session("worker", "Ship release", "working", {
			parentSessionId: coordinator.id,
			prs: [
				pr(1, { ci: "failing" }),
				pr(2),
			],
		});
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [coordinator, worker])]} onOpen={vi.fn()} />);

		// Each ancestor carries the roll-up once it is folded, innermost first.
		const rows = [
			screen.getByRole("treeitem", { name: /Ship release/ }),
			screen.getByRole("treeitem", { name: /Coordinator/ }),
			screen.getByRole("treeitem", { name: /^Project/ }),
			screen.getByRole("treeitem", { name: /This computer/ }),
		];
		for (const [index, row] of rows.entries()) {
			if (index > 0) fold(row);
			expect(within(row).getByText("PRs: 2")).toBeInTheDocument();
			expect(within(row).getByText("Checks failing")).toBeInTheDocument();
		}
		expect(rows[2]).toHaveTextContent("1 Needs you");
	});

	it("rolls failing checks from the real lightweight workspace mapper without inventing a count", () => {
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [mappedSessionWithFailingPR()])]} onOpen={vi.fn()} />);

		const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
		expect(within(project).getByText("PRs: 1")).toBeInTheDocument();
		expect(within(project).getByText("Checks failing")).toBeInTheDocument();
		expect(project).not.toHaveTextContent("Checks failing:");
	});

	it("uses daemon PR precedence when scmStatus is unavailable", () => {
		const commented = session("commented", "Address feedback", "working", {
			prs: [pr(1, { review: "none", mergeability: "blocked", reviewComments: true })],
		});
		const blocked = session("blocked", "Wait for base", "working", {
			prs: [pr(2, { review: "approved", mergeability: "blocked" })],
		});
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [commented, blocked])]} onOpen={vi.fn()} />);

		const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
		expect(project).toHaveTextContent("1 Needs you");
		expect(project).toHaveTextContent("1 In review");
		expect(project).not.toHaveTextContent("Ready");
	});

	it("keeps urgent live state above a less urgent open PR", () => {
		const blocked = session("blocked", "Answer deploy question", "needs_input", {
			scmStatus: "pr_open",
			prs: [pr(1)],
		});
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [blocked])]} onOpen={vi.fn()} />);

		const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
		expect(project).toHaveTextContent("1 Needs you");
		expect(project).not.toHaveTextContent("In review");
	});

	it.each(["merged", undefined] as const)("keeps live work above a merged-only PR with scmStatus %s", (scmStatus) => {
		const worker = session("worker", "Continue work", "working", {
			scmStatus,
			prs: [pr(1, { state: "merged" })],
		});
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [worker])]} onOpen={vi.fn()} />);

		const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
		expect(project).toHaveTextContent("1 Working");
		expect(project).not.toHaveTextContent("Ready");
	});

	it.each(["merged", undefined] as const)("counts a non-terminated merged session as idle, not ready or working, with scmStatus %s", (scmStatus) => {
		const worker = session("worker", "Continue work", "merged", {
			isTerminated: false,
			scmStatus,
			prs: [pr(1, { state: "merged" })],
		});
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [worker])]} onOpen={vi.fn()} />);

		expect(screen.getByRole("treeitem", { name: /Continue work/ })).toHaveTextContent("Merged");
		const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
		// Its work is merged and its agent is still up with nothing to do.
		expect(project).toHaveTextContent("1 Idle");
		expect(project).not.toHaveTextContent("Working");
		expect(project).not.toHaveTextContent("Ready");
	});

	describe("a session whose agent is running", () => {
		const running = { activity: { state: "active" as const, lastActivityAt: "2026-11-17T12:00:00Z" } };
		const stopped = { activity: { state: "idle" as const, lastActivityAt: "2026-11-17T12:00:00Z" } };
		const states = () => within(screen.getByRole("group", { name: "Show one state" })).getAllByRole("button").map((button) => button.textContent);

		it("counts as Working whatever its pull request says, and by its pull request once the agent stops", () => {
			const prStates = [
				{ scmStatus: "commented" as const, prs: [pr(1, { reviewComments: true })] },
				{ scmStatus: "ci_failed" as const, prs: [pr(2, { ci: "failing" })] },
				{ scmStatus: "changes_requested" as const, prs: [pr(3, { review: "changes_requested" })] },
				{ scmStatus: "review_pending" as const, prs: [pr(4)] },
				{ scmStatus: "mergeable" as const, prs: [pr(5, { review: "approved", mergeability: "mergeable" })] },
			];
			const fleet = (activity: typeof running | typeof stopped) =>
				[workspace("project", "Project", prStates.map((state, index) => session(`s${index}`, `Session ${index}`, "working", { ...state, ...activity })))];
			const view = render(<FleetOverview localWorkspaces={fleet(running)} onOpen={vi.fn()} />);
			expect(states()).toEqual(["Working5"]);
			const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
			expect(project).toHaveTextContent("5 Working");
			expect(project).not.toHaveTextContent("Needs you");
			// The row still says its own pull requests and failing checks.
			expect(project).toHaveTextContent("Checks failing");
			view.unmount();
			window.localStorage.clear();

			render(<FleetOverview localWorkspaces={fleet(stopped)} onOpen={vi.fn()} />);
			expect(states()).toEqual(["Needs you3", "Ready to merge1", "In review1"]);
		});

		it("still needs you when it is waiting on you", () => {
			const comments = { scmStatus: "commented" as const, prs: [pr(1, { reviewComments: true })] };
			render(<FleetOverview
				localWorkspaces={[workspace("project", "Project", [
					// The daemon says the agent runs, and also that it asked a question.
					session("asked", "Asked a question", "needs_input", { ...comments, ...running }),
					session("waiting", "Waiting for an answer", "working", { ...comments, activity: { state: "waiting_input", lastActivityAt: "2026-11-17T12:00:00Z" } }),
					session("busy", "Addressing comments", "working", { ...comments, ...running }),
				])]}
				onOpen={vi.fn()}
			/>);
			expect(states()).toEqual(["Needs you2", "Working1"]);
		});

		it("counts as Working after its work merged, not Idle", () => {
			const merged = session("merged", "Tidy up after merge", "merged", { isTerminated: false, scmStatus: "merged", prs: [pr(1, { state: "merged" })], ...running });
			render(<FleetOverview localWorkspaces={[workspace("project", "Project", [merged])]} onOpen={vi.fn()} />);
			expect(states()).toEqual(["Working1"]);
		});
	});

	it("collapses branches and reveals archived sessions on request", async () => {
		const active = session("active", "Active worker");
		const archived = session("archived", "Archived worker", "terminated", { isTerminated: true });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [active, archived])]} onOpen={vi.fn()} />);

		expect(screen.queryByText("Archived worker")).not.toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Show archived" }));
		expect(screen.getByText("Archived worker")).toBeInTheDocument();

		const project = screen.getByRole("treeitem", { name: /^Project/ });
		expect(project).toHaveAttribute("aria-expanded", "true");
		await userEvent.click(project);
		expect(project).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByText("Active worker")).not.toBeInTheDocument();

		const machine = screen.getByRole("treeitem", { name: /^This computer/ });
		expect(machine).toHaveAttribute("aria-expanded", "true");
		await userEvent.click(machine);
		expect(machine).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByRole("treeitem", { name: /^Project/ })).not.toBeInTheDocument();
	});

	it("includes archived and missing-parent state in the accessible name without a leaf rollup", async () => {
		const orphan = session("orphan", "Archived orphan", "terminated", {
			isTerminated: true,
			parentSessionId: "deleted-parent",
		});
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [orphan])]} onOpen={vi.fn()} />);
		await userEvent.click(screen.getByRole("button", { name: "Show archived" }));

		const row = screen.getByRole("treeitem", { name: /Archived orphan.*Archived.*Parent unavailable/ });
		expect(row).not.toHaveAccessibleName(/No sessions/);
	});

	it("draws a remote worker under its orchestrator on this computer by exact address", async () => {
		const onOpen = vi.fn();
		const orchestrator = session("orch", "Coordinator", "working", { kind: "orchestrator" });
		const sameId = session("orch", "Remote namesake", "idle", { hostId: "build-box" });
		const worker = session("worker", "Remote worker", "needs_input", {
			hostId: "build-box",
			parentHostId: "h_local",
			parentSessionId: "orch",
		});
		render(
			<FleetOverview
				localHostId="h_local"
				localWorkspaces={[workspace("project", "Alpha", [orchestrator])]}
				onOpen={onOpen}
				remoteHosts={[host("build-box", "Build box", "connected")]}
				remoteWorkspaces={[
					workspace("remote-project", "Alpha box", [worker], { hostId: "build-box" }),
					workspace("other", "Other", [sameId], { hostId: "build-box" }),
				]}
			/>,
		);

		const parent = screen.getByRole("treeitem", { name: /^Coordinator/ });
		const child = screen.getByRole("treeitem", { name: /^Remote worker/ });
		expect(parent).toHaveAttribute("aria-level", "3");
		expect(child).toHaveAttribute("aria-level", "4");
		expect(child).toHaveAccessibleName(/On Build box/);
		expect(child).not.toHaveAccessibleName(/Parent/);
		expect(within(child).getByText("On Build box")).toBeInTheDocument();
		expect(screen.queryByText("Alpha box")).not.toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: /^Remote namesake/ })).toHaveAttribute("aria-level", "3");

		await userEvent.click(child);
		const details = screen.getByRole("group", { name: "Details for Remote worker" });
		expect(details).toHaveTextContent("Spawned by Coordinator");
		await userEvent.click(within(details).getByRole("button", { name: "Open session" }));
		expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ id: "worker" }), "build-box");
	});

	it("keeps a remote child as a marked root when its parent machine is offline or unknown", () => {
		const parent = session("orch", "Cached coordinator", "working", { kind: "orchestrator", hostId: "parent-box" });
		const offlineChild = session("offline-child", "Waiting worker", "working", {
			hostId: "build-box",
			parentHostId: "parent-box",
			parentSessionId: "orch",
		});
		const unknownChild = session("unknown-child", "Stranger worker", "working", {
			hostId: "build-box",
			parentHostId: "h_unpaired",
			parentSessionId: "orch",
		});
		render(
			<FleetOverview
				localWorkspaces={[]}
				onOpen={vi.fn()}
				remoteHosts={[host("build-box", "Build box", "connected"), host("parent-box", "Parent box", "offline")]}
				remoteWorkspaces={[
					workspace("parents", "Parents", [parent], { hostId: "parent-box" }),
					workspace("children", "Children", [offlineChild, unknownChild], { hostId: "build-box" }),
				]}
			/>,
		);

		const offline = screen.getByRole("treeitem", { name: /^Waiting worker/ });
		expect(offline).toHaveAttribute("aria-level", "3");
		expect(within(offline).getByText("Parent's machine not connected")).toBeInTheDocument();
		const unknown = screen.getByRole("treeitem", { name: /^Stranger worker/ });
		expect(unknown).toHaveAttribute("aria-level", "3");
		expect(unknown).toHaveAccessibleName(/Parent on an unknown machine/);
	});

	it("moves along the drawing with the arrow keys and opens sessions with Enter", () => {
		const onOpen = vi.fn();
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		const first = session("first", "First worker", "working", { parentSessionId: "lead" });
		const second = session("second", "Second worker", "idle", { parentSessionId: "lead" });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, first, second])]} onOpen={onOpen} />);

		const machine = screen.getByRole("treeitem", { name: /This computer/ });
		const project = screen.getByRole("treeitem", { name: /^Project/ });
		const leadCard = screen.getByRole("treeitem", { name: /^Lead/ });
		const firstCard = screen.getByRole("treeitem", { name: /^First worker/ });
		const secondCard = screen.getByRole("treeitem", { name: /^Second worker/ });
		machine.focus();

		// Down goes to the first card under this one, up to the card above it.
		fireEvent.keyDown(machine, { key: "ArrowDown" });
		expect(project).toHaveFocus();
		fireEvent.keyDown(project, { key: "ArrowDown" });
		expect(leadCard).toHaveFocus();
		fireEvent.keyDown(leadCard, { key: "ArrowDown" });
		expect(firstCard).toHaveFocus();
		// Left and right move along the cards that share a parent.
		fireEvent.keyDown(firstCard, { key: "ArrowRight" });
		expect(secondCard).toHaveFocus();
		fireEvent.keyDown(secondCard, { key: "ArrowLeft" });
		expect(firstCard).toHaveFocus();
		fireEvent.keyDown(firstCard, { key: "Enter" });
		expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ id: "first" }), undefined);
		fireEvent.keyDown(firstCard, { key: "ArrowUp" });
		expect(leadCard).toHaveFocus();
		fireEvent.keyDown(leadCard, { key: "ArrowUp" });
		expect(project).toHaveFocus();
		// Enter folds a card that is not a session; Down on a folded card opens it again.
		fireEvent.keyDown(project, { key: "Enter" });
		expect(project).toHaveAttribute("aria-expanded", "false");
		fireEvent.keyDown(project, { key: "ArrowDown" });
		expect(project).toHaveAttribute("aria-expanded", "true");
		fireEvent.keyDown(project, { key: "End" });
		expect(screen.getByRole("treeitem", { name: /^Second worker/ })).toHaveFocus();
		fireEvent.keyDown(screen.getByRole("treeitem", { name: /^Second worker/ }), { key: "Home" });
		expect(machine).toHaveFocus();
	});

	it("folds and opens a session branch from the keyboard alone, without picking or opening the session", async () => {
		const onOpen = vi.fn();
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		const worker = session("worker", "Only worker", "working", { parentSessionId: "lead" });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, worker])]} onOpen={onOpen} />);
		const user = userEvent.setup();
		const card = screen.getByRole("treeitem", { name: /^Lead/ });

		// Space picks a session and Enter opens it, so its chevron is the way to fold it: Tab reaches it from the card.
		act(() => card.focus());
		await user.tab();
		expect(screen.getByRole("button", { name: "Collapse Lead" })).toHaveFocus();
		await user.keyboard("{Enter}");
		expect(card).toHaveAttribute("aria-expanded", "false");
		expect(screen.getByRole("button", { name: "Expand Lead" })).toHaveFocus();
		await user.keyboard(" ");
		expect(card).toHaveAttribute("aria-expanded", "true");
		expect(onOpen).not.toHaveBeenCalled();
		expect(screen.queryByRole("complementary", { name: "Session details" })).not.toBeInTheDocument();

		// Only the focused card's chevron is a tab stop, so Tab still leaves the tree after it.
		const chevrons = screen.getAllByRole("button", { name: /^(Collapse|Expand) / });
		expect(chevrons.filter((chevron) => chevron.tabIndex === 0)).toEqual([screen.getByRole("button", { name: "Collapse Lead" })]);
	});

	it("draws each machine once with its projects under it, this computer first and saved hosts in saved order", () => {
		const remote = (id: string, name: string, hostId: string, status: WorkspaceSession["status"]) =>
			workspace(id, name, [session(`${id}-worker`, `${name} worker`, status, { hostId })], { hostId });

		render(
			<FleetOverview
				localWorkspaces={[
					workspace("docs", "Docs", [session("docs-worker", "Docs worker", "idle")]),
					workspace("api", "Api", [session("api-worker", "Api worker", "idle")]),
				]}
				onOpen={vi.fn()}
				remoteHosts={[host("zeta", "Zeta box", "connected"), host("build-box", "Build box", "connected")]}
				// The machine that needs a person is saved second: it must not jump ahead.
				remoteWorkspaces={[remote("deploy", "Deploy", "build-box", "needs_input"), remote("site", "Site", "zeta", "idle")]}
			/>,
		);

		const rows = screen.getAllByRole("treeitem");
		const level = (depth: string) => rows.filter((row) => row.getAttribute("aria-level") === depth);
		expect(level("1").map((row) => row.textContent)).toEqual([
			expect.stringContaining("This computer"),
			expect.stringContaining("Zeta box"),
			expect.stringContaining("Build box"),
		]);
		expect(level("2").map((row) => row.getAttribute("aria-label")?.split(",")[0])).toEqual(["Docs", "Api", "Site", "Deploy"]);
		// Both local projects sit under the one row for this computer.
		const machine = level("1")[0]!;
		expect(rows.indexOf(screen.getByRole("treeitem", { name: "Docs" }))).toBeGreaterThan(rows.indexOf(machine));
		expect(rows.indexOf(screen.getByRole("treeitem", { name: "Api" }))).toBeLessThan(rows.indexOf(level("1")[1]!));
		expect(fold(level("1")[2]!)).toHaveTextContent("1 Needs you");
	});

	it("shows counts on a parent row only while it is folded", async () => {
		const manager = session("manager", "Release manager", "working");
		const blocked = session("blocked", "Answer deploy question", "needs_input", { parentSessionId: manager.id });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [manager, blocked])]} onOpen={vi.fn()} />);

		const machine = screen.getByRole("treeitem", { name: /^This computer/ });
		const project = screen.getByRole("treeitem", { name: /^Project/ });
		const managerRow = screen.getByRole("treeitem", { name: /^Release manager/ });
		// Open rows: their sessions are right under them, so they carry no counts.
		for (const row of [machine, project, managerRow]) {
			expect(row).not.toHaveTextContent("Needs you");
			expect(row.getAttribute("aria-label")).not.toMatch(/Needs you/);
		}
		// A session row still says its own state.
		expect(managerRow).toHaveTextContent("Manager · Working");

		await userEvent.click(screen.getByRole("button", { name: "Collapse Release manager" }));
		expect(managerRow).toHaveTextContent("1 Needs you");
		expect(managerRow.getAttribute("aria-label")).toMatch(/1 Needs you/);
		expect(project).not.toHaveTextContent("Needs you");

		await userEvent.click(project);
		expect(project).toHaveTextContent("1 Needs you");
		expect(project).toHaveTextContent("1 Working");
		expect(machine).not.toHaveTextContent("Needs you");

		await userEvent.click(machine);
		expect(machine).toHaveTextContent("1 Needs you");
		expect(machine.getAttribute("aria-label")).toMatch(/1 Needs you, 1 Working/);

		await userEvent.click(machine);
		expect(machine).not.toHaveTextContent("Needs you");
	});

	it("shows only a session's own pull requests while its workers are in view", async () => {
		const manager = session("manager", "Release manager", "working", { prs: [pr(1)] });
		const worker = session("worker", "Fix the build", "working", { parentSessionId: manager.id, prs: [pr(2), pr(3, { ci: "failing" })] });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [manager, worker])]} onOpen={vi.fn()} />);

		const managerRow = screen.getByRole("treeitem", { name: /^Release manager/ });
		expect(managerRow).toHaveTextContent("PRs: 1");
		expect(managerRow).not.toHaveTextContent("Checks failing");
		expect(screen.getByRole("treeitem", { name: /^Fix the build/ })).toHaveTextContent("PRs: 2");
		expect(screen.getByRole("treeitem", { name: /^Project/ })).not.toHaveTextContent("PRs:");

		await userEvent.click(screen.getByRole("button", { name: "Collapse Release manager" }));
		expect(managerRow).toHaveTextContent("PRs: 3");
		expect(managerRow).toHaveTextContent("Checks failing");
	});

	it("keeps a saved host with nothing cached in its saved place among the machines", () => {
		const cached = workspace("deploy", "Deploy", [session("deploy-worker", "Deploy worker", "idle", { hostId: "build-box" })], { hostId: "build-box" });

		render(
			<FleetOverview
				localWorkspaces={[workspace("docs", "Docs", [session("docs-worker", "Docs worker", "idle")])]}
				onOpen={vi.fn()}
				// The first saved host has no cache yet; it must not drop below the second.
				remoteHosts={[host("empty-box", "Empty box", "connecting"), host("build-box", "Build box", "connected"), host("last-box", "Last box", "offline")]}
				remoteWorkspaces={[cached]}
			/>,
		);

		const machines = screen.getAllByRole("treeitem").filter((row) => row.getAttribute("aria-level") === "1");
		expect(machines.map((row) => row.getAttribute("aria-label")?.split(",")[0])).toEqual(["This computer", "Empty box", "Build box", "Last box"]);
	});

	it("counts idle sessions as Idle, not Working", () => {
		const working = session("working", "Ship release", "working");
		const idleA = session("idle-a", "Waiting on review notes", "idle");
		const idleB = session("idle-b", "Done for now", "idle");
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [working, idleA, idleB])]} onOpen={vi.fn()} />);

		const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
		expect(project).toHaveTextContent("1 Working");
		expect(project).toHaveTextContent("2 Idle");
		expect(project).not.toHaveTextContent("3 Working");
		expect(project.getAttribute("aria-label")).toMatch(/1 Working, 2 Idle/);
		const machine = fold(screen.getByRole("treeitem", { name: /^This computer/ }));
		expect(machine).toHaveTextContent("1 Working");
		expect(machine).toHaveTextContent("2 Idle");
	});

	it("counts a settled session whose row says Awaiting review as In review, not Idle", async () => {
		// Files, not a pull request: once its agent settles the daemon says the work waits for review.
		const waiting = session("guide", "Write the migration guide", "idle", { displayStatus: "Awaiting review" });
		const resting = session("rest", "Resting worker", "idle", { displayStatus: "Idle" });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [waiting, resting])]} onOpen={vi.fn()} />);
		const states = within(screen.getByRole("group", { name: "Show one state" }));

		expect(screen.getByRole("treeitem", { name: /^Write the migration guide, Worker, Awaiting review/ })).toBeInTheDocument();
		expect(states.getByRole("button", { name: /^In review/ })).toHaveTextContent("In review1");
		expect(states.getByRole("button", { name: /^Idle/ })).toHaveTextContent("Idle1");

		await userEvent.click(states.getByRole("button", { name: /^Idle/ }));
		expect(screen.getByRole("treeitem", { name: /^Resting worker/ })).toBeInTheDocument();
		expect(screen.queryByRole("treeitem", { name: /^Write the migration guide/ })).not.toBeInTheDocument();
		await userEvent.click(states.getByRole("button", { name: /^In review/ }));
		expect(screen.getByRole("treeitem", { name: /^Write the migration guide/ })).toBeInTheDocument();
		expect(screen.queryByRole("treeitem", { name: /^Resting worker/ })).not.toBeInTheDocument();
		await userEvent.click(states.getByRole("button", { name: /^In review/ }));

		const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
		expect(project.getAttribute("aria-label")).toMatch(/1 In review, 1 Idle/);
	});

	it("running fix, settled review and absent activity agree", async () => {
		const activity = (state: NonNullable<WorkspaceSession["activity"]>["state"]) =>
			({ activity: { state, lastActivityAt: "2026-11-17T12:00:00Z" } });
		const failing = { prs: [pr(1, { ci: "failing" })] };
		// One project each, so every folded project row counts exactly one session.
		const observations = [
			{ name: "Active fix", counted: "1 Working", row: session("fix", "Fix checks", "working", { ...failing, ...activity("active") }) },
			{ name: "Missing activity", counted: "1 Needs you", row: session("quiet", "Quiet checks", "working", failing) },
			{ name: "Waiting", counted: "1 Needs you", row: session("asked", "Asked a question", "working", activity("waiting_input")) },
			{ name: "Review", counted: "1 In review", row: session("guide", "Write the guide", "idle", { ...activity("idle"), displayStatus: "Awaiting review" }) },
			{ name: "Resting", counted: "1 Idle", row: session("rest", "Nothing to do", "idle", activity("idle")) },
			{ name: "Old", counted: "1 Terminated", row: session("old", "Archived work", "terminated", { isTerminated: true }) },
		];
		render(<FleetOverview localWorkspaces={observations.map(({ name, row }) => workspace(row.id, name, [row]))} onOpen={vi.fn()} />);
		await userEvent.click(screen.getByRole("button", { name: "Show archived" }));

		for (const { name, counted } of observations) {
			const project = fold(screen.getByRole("treeitem", { name: new RegExp(`^${name}`) }));
			expect(project).toHaveTextContent(counted);
		}
	});

	it("shows no Working count for a branch whose sessions are all idle", () => {
		const manager = session("manager", "Release manager", "idle");
		const worker = session("worker", "Fix the build", "idle", { parentSessionId: manager.id });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [manager, worker])]} onOpen={vi.fn()} />);

		const managerRow = fold(screen.getByRole("treeitem", { name: /^Release manager/ }));
		expect(managerRow).toHaveTextContent("1 Idle");
		expect(managerRow).not.toHaveTextContent("1 Working");
		const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
		expect(project).toHaveTextContent("2 Idle");
		expect(project).not.toHaveTextContent("Working");
	});

	it("says a machine's connection state once, on its own row", () => {
		const cached = workspace(
			"remote-project",
			"Remote project",
			[session("cached-worker", "Cached worker", "idle", { hostId: "build-box" })],
			{ hostId: "build-box" },
		);

		render(
			<FleetOverview
				localWorkspaces={[]}
				onOpen={vi.fn()}
				remoteHosts={[host("build-box", "Build box", "offline")]}
				remoteWorkspaces={[cached]}
			/>,
		);

		expect(screen.getByRole("treeitem", { name: /^Build box, Offline/ })).toBeInTheDocument();
		const project = screen.getByRole("treeitem", { name: /^Remote project/ });
		expect(project).not.toHaveTextContent("Offline");
		expect(screen.getAllByText("Offline")).toHaveLength(1);
	});

	it("keeps a machine open however many sessions it holds, and remembers a person folding it", async () => {
		const busy = Array.from({ length: 9 }, (_, index) => workspace(`p${index}`, `Project ${index}`, [session(`w${index}`, `Worker ${index}`)]));
		const view = render(<FleetOverview localWorkspaces={busy} onOpen={vi.fn()} />);

		const machine = screen.getByRole("treeitem", { name: /^This computer/ });
		expect(machine).toHaveAttribute("aria-expanded", "true");
		expect(screen.getByRole("treeitem", { name: /^Project 0/ })).toBeInTheDocument();

		await userEvent.click(machine);
		expect(machine).toHaveAttribute("aria-expanded", "false");
		view.unmount();
		render(<FleetOverview localWorkspaces={busy} onOpen={vi.fn()} />);
		expect(screen.getByRole("treeitem", { name: /^This computer/ })).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByRole("treeitem", { name: /^Project 0/ })).not.toBeInTheDocument();
	});

	it("starts a large branch collapsed, keeps its rollup visible, and remembers an explicit expansion", async () => {
		const busy = Array.from({ length: 8 }, (_, index) => session(`worker-${index}`, `Worker ${index}`));
		const view = render(<FleetOverview localWorkspaces={[workspace("project", "Busy project", busy)]} onOpen={vi.fn()} />);

		const project = screen.getByRole("treeitem", { name: /^Busy project/ });
		expect(project).toHaveAttribute("aria-expanded", "false");
		expect(project).toHaveTextContent("8 Working");
		expect(screen.queryByText("Worker 0")).not.toBeInTheDocument();

		// Opened, its eight working sessions are one stack; the stack opens into them.
		await userEvent.click(project);
		await userEvent.click(screen.getByRole("treeitem", { name: "8 Working" }));
		expect(screen.getByText("Worker 0")).toBeInTheDocument();
		expect(Object.values(JSON.parse(window.localStorage.getItem("ao.fleet.branch-state.v1") ?? "{}"))).toContain(false);

		view.unmount();
		render(<FleetOverview localWorkspaces={[workspace("project", "Busy project", busy)]} onOpen={vi.fn()} />);
		expect(screen.getByRole("treeitem", { name: /^Busy project/ })).toHaveAttribute("aria-expanded", "true");
		expect(screen.getByRole("treeitem", { name: "8 Working" })).toHaveAttribute("aria-expanded", "false");
	});

	it("evicts the oldest collapse choice when storage is full", async () => {
		window.localStorage.setItem("ao.fleet.branch-state.v1", JSON.stringify(Object.fromEntries(
			Array.from({ length: 2_000 }, (_, index) => [`old-${index}`, true]),
		)));
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [session("worker", "Worker")])]} onOpen={vi.fn()} />);

		await userEvent.click(screen.getByRole("treeitem", { name: /^Project/ }));

		const saved = JSON.parse(window.localStorage.getItem("ao.fleet.branch-state.v1") ?? "{}");
		expect(Object.keys(saved)).toHaveLength(2_000);
		expect(saved["old-0"]).toBeUndefined();
		expect(Object.keys(saved).some((key) => key.startsWith("["))).toBe(true);
	});

	it("remembers a collapsed host-local project without folding the same id on another machine", async () => {
		const local = workspace("same", "Same", [session("local", "Local")]);
		const remote = workspace("same", "Same", [session("remote", "Remote", "idle", { hostId: "build-box" })], { hostId: "build-box" });
		const view = render(
			<FleetOverview
				localWorkspaces={[local]}
				onOpen={vi.fn()}
				remoteHosts={[host("build-box", "Build box", "connected")]}
				remoteWorkspaces={[remote]}
			/>,
		);
		const [first, second] = screen.getAllByRole("treeitem", { name: /^Same/ });
		await userEvent.click(first!);
		expect(first).toHaveAttribute("aria-expanded", "false");
		expect(second).toHaveAttribute("aria-expanded", "true");

		view.unmount();
		render(
			<FleetOverview
				localWorkspaces={[local]}
				onOpen={vi.fn()}
				remoteHosts={[host("build-box", "Build box", "connected")]}
				remoteWorkspaces={[remote]}
			/>,
		);
		const restored = screen.getAllByRole("treeitem", { name: /^Same/ });
		expect(restored[0]).toHaveAttribute("aria-expanded", "false");
		expect(restored[1]).toHaveAttribute("aria-expanded", "true");
	});
	it("scopes to one project on one machine by exact identity and starts at its machine", () => {
		const local = workspace("alpha", "Alpha", [session("same", "Local fix")]);
		const remote = workspace("alpha", "Alpha", [session("same", "Remote fix", "idle", { hostId: "build-box" })], { hostId: "build-box" });
		const other = workspace("beta", "Beta", [session("other", "Other project work")]);
		const props = {
			localWorkspaces: [local, other],
			onOpen: vi.fn(),
			remoteHosts: [host("build-box", "Build box", "connected"), host("idle-box", "Idle box", "connected")],
			remoteWorkspaces: [remote],
		};
		const view = render(<FleetOverview {...props} scope={{ projectId: "alpha", machineId: LOCAL_HOST }} />);

		expect(screen.queryByRole("treeitem", { name: /^Alpha/ })).not.toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: /^This computer/ })).toHaveAttribute("aria-level", "1");
		expect(screen.getByRole("treeitem", { name: /^Local fix/ })).toHaveAttribute("aria-level", "2");
		expect(screen.queryByText("Remote fix")).not.toBeInTheDocument();
		expect(screen.queryByText("Other project work")).not.toBeInTheDocument();
		expect(screen.queryByText("Build box")).not.toBeInTheDocument();
		expect(screen.queryByText("Idle box")).not.toBeInTheDocument();

		view.unmount();
		render(<FleetOverview {...props} scope={{ projectId: "alpha", machineId: "build-box" }} />);
		expect(screen.getByRole("treeitem", { name: /^Build box/ })).toHaveAttribute("aria-level", "1");
		expect(screen.getByRole("treeitem", { name: /^Remote fix/ })).toBeInTheDocument();
		expect(screen.queryByText("Local fix")).not.toBeInTheDocument();
		expect(screen.queryByText("This computer")).not.toBeInTheDocument();
	});

	it("keeps a child on another machine under its parent in a project-scoped tree", () => {
		const orchestrator = session("orch", "Coordinator", "working", { kind: "orchestrator" });
		const worker = session("worker", "Remote worker", "needs_input", {
			hostId: "build-box",
			parentHostId: "h_local",
			parentSessionId: "orch",
		});
		render(
			<FleetOverview
				localHostId="h_local"
				localWorkspaces={[workspace("project", "Alpha", [orchestrator])]}
				onOpen={vi.fn()}
				remoteHosts={[host("build-box", "Build box", "connected")]}
				remoteWorkspaces={[workspace("remote-project", "Alpha box", [worker], { hostId: "build-box" })]}
				scope={{ projectId: "project", machineId: LOCAL_HOST }}
			/>,
		);

		expect(screen.getByRole("treeitem", { name: /^Coordinator/ })).toHaveAttribute("aria-level", "2");
		const child = screen.getByRole("treeitem", { name: /^Remote worker/ });
		expect(child).toHaveAttribute("aria-level", "3");
		expect(within(child).getByText("On Build box")).toBeInTheDocument();
		expect(fold(screen.getByRole("treeitem", { name: /^This computer/ }))).toHaveTextContent("1 Needs you");
	});

	it("opens a project-scoped tree on its machine and top sessions, folding only deeper large branches", () => {
		const orchestrator = session("orch", "Coordinator", "working", { kind: "orchestrator" });
		const manager = session("manager", "Busy manager", "working", { parentSessionId: "orch" });
		const workers = Array.from({ length: 8 }, (_, index) => session(`worker-${index}`, `Worker ${index}`, "working", { parentSessionId: "manager" }));
		const local = workspace("project", "Alpha", [orchestrator, manager, ...workers]);
		const view = render(<FleetOverview localWorkspaces={[local]} onOpen={vi.fn()} />);
		expect(screen.getByRole("treeitem", { name: /^Alpha/ })).toHaveAttribute("aria-expanded", "false");

		view.unmount();
		render(<FleetOverview localWorkspaces={[local]} onOpen={vi.fn()} scope={{ projectId: "project", machineId: LOCAL_HOST }} />);
		expect(screen.getByRole("treeitem", { name: /^This computer/ })).toHaveAttribute("aria-expanded", "true");
		expect(screen.getByRole("treeitem", { name: /^Coordinator/ })).toHaveAttribute("aria-expanded", "true");
		expect(screen.getByRole("treeitem", { name: /^Busy manager/ })).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByText("Worker 0")).not.toBeInTheDocument();
	});

	it("shows an empty project's machine with no sessions", () => {
		render(
			<FleetOverview
				localWorkspaces={[workspace("empty", "Empty", []), workspace("busy", "Busy", [session("w", "Elsewhere")])]}
				onOpen={vi.fn()}
				scope={{ projectId: "empty", machineId: LOCAL_HOST }}
			/>,
		);

		expect(screen.getAllByRole("treeitem")).toHaveLength(1);
		expect(screen.getByRole("treeitem", { name: /^This computer/ })).toHaveTextContent("No sessions to display.");
		expect(screen.queryByText("Elsewhere")).not.toBeInTheDocument();
	});

	it("opens a picked session's details in a panel beside the tree, and closes them with a second pick, Escape or the close button", async () => {
		const onOpen = vi.fn();
		const orchestrator = session("orch", "Coordinator", "working", { kind: "orchestrator" });
		const worker = session("worker", "Picked worker", "working", { parentSessionId: "orch" });
		const orphan = session("orphan", "Orphan", "working", { parentSessionId: "gone", parentHostId: "h_unpaired" });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [orchestrator, worker, orphan])]} onOpen={onOpen} />);
		const panel = () => screen.queryByRole("complementary", { name: "Session details" });

		const card = screen.getByRole("treeitem", { name: /^Picked worker/ });
		expect(card).toHaveAttribute("aria-selected", "false");
		await userEvent.click(card);
		expect(card).toHaveAttribute("aria-selected", "true");
		const details = within(panel()!).getByRole("group", { name: "Details for Picked worker" });
		expect(details).toHaveTextContent("Worker · Working");
		expect(details).toHaveTextContent("Spawned by Coordinator");
		expect(screen.getByRole("tree")).not.toContainElement(panel());
		expect(onOpen).not.toHaveBeenCalled();

		await userEvent.click(card);
		expect(panel()).not.toBeInTheDocument();

		card.focus();
		fireEvent.keyDown(card, { key: " " });
		expect(within(panel()!).getByRole("group", { name: "Details for Picked worker" })).toBeInTheDocument();
		fireEvent.keyDown(card, { key: "Escape" });
		expect(panel()).not.toBeInTheDocument();
		expect(card).toHaveFocus();

		await userEvent.click(screen.getByRole("treeitem", { name: /^Orphan/ }));
		expect(within(panel()!).getByRole("group", { name: "Details for Orphan" })).toHaveTextContent("Spawned by h_unpaired/gone");
		await userEvent.click(screen.getByRole("treeitem", { name: /^Coordinator/ }));
		expect(screen.getAllByRole("group", { name: /^Details for/ })).toHaveLength(1);
		expect(within(panel()!).getByRole("group", { name: "Details for Coordinator" })).toHaveTextContent("No recorded parent");
		await userEvent.click(within(panel()!).getAllByRole("button", { name: "Close details" })[0]!);
		expect(panel()).not.toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: /^Coordinator/ })).toHaveFocus();
	});

	describe("a long goal opened in the details panel", () => {
		beforeEach(() => {
			realDetails.shown = true;
			// jsdom has no layout: every clamped goal is cut.
			vi.spyOn(Element.prototype, "scrollHeight", "get").mockReturnValue(80);
			vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(48);
		});
		afterEach(() => {
			realDetails.shown = false;
			vi.restoreAllMocks();
		});

		async function openGoalThenPick(first: HTMLElement, second: HTMLElement) {
			await userEvent.click(first);
			await userEvent.click(screen.getByRole("button", { name: "Show more" }));
			expect(screen.getByRole("button", { name: "Show less" })).toBeInTheDocument();
			await userEvent.click(second);
			expect(second).toHaveAttribute("aria-selected", "true");
			expect(screen.getByRole("button", { name: "Show more" })).toHaveAttribute("aria-expanded", "false");
		}

		it("is closed again after picking another session", async () => {
			const goal = "The same long goal on both sessions.";
			render(<FleetOverview localWorkspaces={[workspace("project", "Project", [session("one", "First", "working", { goal }), session("two", "Second", "working", { goal })])]} onOpen={vi.fn()} />);
			await openGoalThenPick(screen.getByRole("treeitem", { name: /^First/ }), screen.getByRole("treeitem", { name: /^Second/ }));
		});

		it("is closed again after picking the same session id on another machine", async () => {
			const goal = "The same long goal on both machines.";
			render(
				<FleetOverview
					localWorkspaces={[workspace("project", "Alpha", [session("same", "Fix cache", "working", { goal })])]}
					onOpen={vi.fn()}
					remoteHosts={[host("build-box", "Build box", "connected")]}
					remoteWorkspaces={[workspace("project", "Alpha", [session("same", "Fix cache", "working", { goal, hostId: "build-box" })], { hostId: "build-box" })]}
				/>,
			);
			const [local, remote] = screen.getAllByRole("treeitem", { name: /^Fix cache/ });
			await openGoalThenPick(local!, remote!);
		});
	});

	describe("stacks", () => {
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		// A branch of eight or more starts folded, so each of these stays under that.
		const workers = (count: number, status: WorkspaceSession["status"], name: string) =>
			Array.from({ length: count }, (_, index) => session(`${name}-${index}`, `${name} ${index + 1}`, status, { parentSessionId: "lead" }));

		it("piles five sessions in one state under their parent into one stack, and opens it into its sessions", async () => {
			render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers(5, "working", "Builder")])]} onOpen={vi.fn()} />);

			const stack = screen.getByRole("treeitem", { name: "5 Working" });
			expect(stack).toHaveAttribute("aria-expanded", "false");
			expect(screen.queryByRole("treeitem", { name: /^Builder 1/ })).not.toBeInTheDocument();

			await userEvent.click(stack);
			expect(stack).toHaveAttribute("aria-expanded", "true");
			const level = Number(stack.getAttribute("aria-level"));
			for (const index of [1, 2, 3, 4, 5]) {
				expect(screen.getByRole("treeitem", { name: new RegExp(`^Builder ${index},`) })).toHaveAttribute("aria-level", String(level + 1));
			}

			await userEvent.click(stack);
			expect(screen.queryByRole("treeitem", { name: /^Builder 1/ })).not.toBeInTheDocument();
		});

		it("holds a stack where it is drawn when it opens into its tray", async () => {
			render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers(5, "working", "Builder")])]} onOpen={vi.fn()} />);
			const stack = screen.getByRole("treeitem", { name: "5 Working" });
			const place = drawnAt(stack);

			await userEvent.click(stack);
			expect(screen.getByRole("treeitem", { name: /^Builder 1,/ })).toBeInTheDocument();
			expect(drawnAt(stack)).toEqual(place);
		});

		it("leaves four alone, and never piles sessions that need the person", () => {
			render(
				<FleetOverview
					localWorkspaces={[
						workspace("builders", "Builders", [lead, ...workers(4, "working", "Builder")]),
						workspace("askers", "Askers", [lead, ...workers(5, "needs_input", "Asker")]),
					]}
					onOpen={vi.fn()}
				/>,
			);

			expect(screen.getAllByRole("treeitem", { name: /^Builder \d/ })).toHaveLength(4);
			expect(screen.getAllByRole("treeitem", { name: /^Asker \d/ })).toHaveLength(5);
		});

		it("draws every match while a state button narrows the fleet", async () => {
			render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers(5, "idle", "Sleeper")])]} onOpen={vi.fn()} />);

			expect(screen.getByRole("treeitem", { name: "5 Idle" })).toBeInTheDocument();
			await userEvent.click(within(screen.getByRole("group", { name: "Show one state" })).getByRole("button", { name: /^Idle/ }));
			expect(screen.queryByRole("treeitem", { name: "5 Idle" })).not.toBeInTheDocument();
			expect(screen.getAllByRole("treeitem", { name: /^Sleeper \d/ })).toHaveLength(5);
			// Nothing piles while the fleet is narrowed, so there is nothing for the Stacks button to turn off.
			expect(screen.getByRole("button", { name: "Stacks" })).toBeDisabled();
			expect(screen.getByRole("button", { name: "Stacks" })).toHaveAttribute("aria-pressed", "false");
		});

		it("draws every session with Stacks turned off, and piles them again when it is turned back on", async () => {
			render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers(5, "working", "Builder")])]} onOpen={vi.fn()} />);
			const stacks = screen.getByRole("button", { name: "Stacks" });

			expect(stacks).toHaveAttribute("aria-pressed", "true");
			expect(screen.getByRole("treeitem", { name: "5 Working" })).toBeInTheDocument();

			await userEvent.click(stacks);
			expect(stacks).toHaveAttribute("aria-pressed", "false");
			expect(screen.queryByRole("treeitem", { name: "5 Working" })).not.toBeInTheDocument();
			expect(screen.getAllByRole("treeitem", { name: /^Builder \d/ })).toHaveLength(5);

			await userEvent.click(stacks);
			expect(screen.getByRole("treeitem", { name: "5 Working" })).toBeInTheDocument();
			expect(screen.queryByRole("treeitem", { name: /^Builder \d/ })).not.toBeInTheDocument();
		});
	});

	it("keeps a picked session picked while the fleet changes, and closes its panel once the session is gone", async () => {
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		const worker = (status: WorkspaceSession["status"]) => session("worker", "Picked worker", status, { parentSessionId: "lead" });
		const fleet = (sessions: WorkspaceSession[]) => [workspace("project", "Project", sessions)];
		const { rerender } = render(<FleetOverview localWorkspaces={fleet([lead, worker("working")])} onOpen={vi.fn()} />);
		const panel = () => screen.queryByRole("complementary", { name: "Session details" });

		await userEvent.click(screen.getByRole("treeitem", { name: /^Picked worker/ }));
		expect(within(panel()!).getByRole("group", { name: "Details for Picked worker" })).toHaveTextContent("Worker · Working");

		rerender(<FleetOverview localWorkspaces={fleet([lead, worker("idle")])} onOpen={vi.fn()} />);
		expect(screen.getByRole("treeitem", { name: /^Picked worker/ })).toHaveAttribute("aria-selected", "true");
		expect(within(panel()!).getByRole("group", { name: "Details for Picked worker" })).toHaveTextContent("Worker · Idle");

		rerender(<FleetOverview localWorkspaces={fleet([lead])} onOpen={vi.fn()} />);
		expect(panel()).not.toBeInTheDocument();

		// A session that was really gone comes back unpicked.
		rerender(<FleetOverview localWorkspaces={fleet([lead, worker("working")])} onOpen={vi.fn()} />);
		expect(screen.getByRole("treeitem", { name: /^Picked worker/ })).toHaveAttribute("aria-selected", "false");
		expect(panel()).not.toBeInTheDocument();
	});

	it("holds a card where it is drawn when the person opens or closes it, with its line still on it", () => {
		const width = vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
		const height = vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		const statuses: WorkspaceSession["status"][] = ["working", "idle", "exited"];
		const workers = statuses.map((status, index) => session(`worker-${index}`, `Worker ${index}`, status, { parentSessionId: "lead" }));
		const { container } = render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers])]} onOpen={vi.fn()} />);
		const card = screen.getByRole("treeitem", { name: /^Lead/ });
		// The arrowhead of the line into the card, measured from the card's corner.
		const lineEnd = () => {
			const line = [...container.querySelectorAll(".fleet-canvas-line-strong")].at(-1)!;
			const [, , tipX, tipY] = line.lastElementChild!.getAttribute("d")!.match(/-?[\d.]+/g)!.map(Number);
			const drawing = line.parentElement as unknown as SVGSVGElement;
			return [
				fleetNumber(drawing, "--fleet-left") + tipX - parseFloat(card.style.left),
				fleetNumber(drawing, "--fleet-top") + tipY - parseFloat(card.style.top),
			];
		};
		fireEvent.focus(card);
		const place = drawnAt(card);
		const end = lineEnd();

		// Folded, the drawing is one card wide, so the card's place in it changes.
		fold(card);
		expect(drawnAt(card)).toEqual(place);
		expect(lineEnd()).toEqual(end);

		fireEvent.keyDown(card, { key: "ArrowDown" });
		expect(card).toHaveAttribute("aria-expanded", "true");
		expect(drawnAt(card)).toEqual(place);
		expect(lineEnd()).toEqual(end);

		// A click anywhere on a project card folds it, and it holds its place the same way.
		const project = screen.getByRole("treeitem", { name: /^Project/ });
		const projectPlace = drawnAt(project);
		fireEvent.click(project);
		expect(project).toHaveAttribute("aria-expanded", "false");
		expect(drawnAt(project)).toEqual(projectPlace);
		width.mockRestore();
		height.mockRestore();
	});

	it("keeps the fitted drawing, and a card brought into view, above the zoom controls", async () => {
		const width = vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
		const height = vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
		// Machine, project and six sessions under each other are taller than the room.
		const chain = Array.from({ length: 6 }, (_, index) =>
			session(`link-${index}`, `Link ${index}`, "working", index ? { parentSessionId: `link-${index - 1}` } : {}));
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", chain)]} onOpen={vi.fn()} />);
		const last = screen.getByRole("treeitem", { name: /^Link 5/ });
		// The controls are 34px tall and sit 12px above the bottom edge.
		const controlsTop = 700 - 46;

		expect(Number(screen.getByRole("tree").getAttribute("data-zoom"))).toBeLessThan(1);
		expect(drawnAt(last).bottom).toBeLessThanOrEqual(controlsTop);

		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		expect(drawnAt(last).bottom).toBeGreaterThan(700);
		fireEvent.keyDown(screen.getByRole("treeitem", { name: /^Link 0/ }), { key: "End" });
		expect(last).toHaveFocus();
		expect(drawnAt(last).bottom).toBeLessThanOrEqual(controlsTop);
		width.mockRestore();
		height.mockRestore();
	});

	it("stays fitted when its room changes, until the person moves the view or opens or closes a card", async () => {
		let room = 1200;
		const width = vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(() => room);
		const height = vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
		const resized: ResizeObserverCallback[] = [];
		vi.stubGlobal("ResizeObserver", class {
			constructor(callback: ResizeObserverCallback) {
				resized.push(callback);
			}
			observe() {}
			unobserve() {}
			disconnect() {}
		});
		const resizeTo = (next: number) => {
			room = next;
			act(() => resized.forEach((callback) => callback([], {} as ResizeObserver)));
		};
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		const statuses: WorkspaceSession["status"][] = ["working", "idle", "needs_input", "exited"];
		const workers = statuses.map((status, index) => session(`worker-${index}`, `Worker ${index}`, status, { parentSessionId: "lead" }));
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers])]} onOpen={vi.fn()} />);
		const zoom = () => Number(screen.getByRole("tree").getAttribute("data-zoom"));

		expect(zoom()).toBe(1);
		resizeTo(800);
		expect(zoom()).toBeLessThan(1);
		resizeTo(1200);
		expect(zoom()).toBe(1);

		// The details panel takes room too, but a picked card is kept in view at the size it had, not squeezed.
		const card = screen.getByRole("treeitem", { name: /^Worker 0/ });
		await userEvent.click(card);
		resizeTo(860);
		expect(zoom()).toBe(1);
		fireEvent.keyDown(card, { key: "Escape" });
		resizeTo(1200);
		expect(zoom()).toBe(1);

		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		const chosen = zoom();
		resizeTo(800);
		expect(zoom()).toBe(chosen);

		await userEvent.click(screen.getByRole("button", { name: "Fit to view" }));
		expect(zoom()).toBeLessThan(1);
		resizeTo(1200);
		expect(zoom()).toBe(1);
		// Opening a card is the person arranging the view too: the wider drawing is not squeezed into less room.
		const folded = fold(screen.getByRole("treeitem", { name: /^Lead/ }));
		await userEvent.click(screen.getByRole("button", { name: "Fit to view" }));
		fireEvent.click(within(folded).getByRole("button", { name: /^Expand / }));
		resizeTo(800);
		expect(zoom()).toBe(1);

		vi.unstubAllGlobals();
		width.mockRestore();
		height.mockRestore();
	});

	it("draws the line from the focused or picked card back to its machine stronger", () => {
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		const worker = session("worker", "Traced worker", "working", { parentSessionId: "lead" });
		const other = session("other", "Other worker", "idle", { parentSessionId: "lead" });
		const { container } = render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, worker, other])]} onOpen={vi.fn()} />);
		const strongLines = () => container.querySelectorAll(".fleet-canvas-line-strong").length;
		const card = screen.getByRole("treeitem", { name: /^Traced worker/ });

		expect(container.querySelectorAll(".fleet-canvas-line")).toHaveLength(4);
		expect(strongLines()).toBe(0);
		// Machine to project, project to lead, lead to this worker.
		fireEvent.focus(card);
		expect(strongLines()).toBe(3);
		expect(container.querySelectorAll(".fleet-canvas-line")).toHaveLength(1);
		fireEvent.blur(card);
		expect(strongLines()).toBe(0);
		fireEvent.keyDown(card, { key: " " });
		fireEvent.blur(card);
		expect(strongLines()).toBe(3);
	});

	it("keeps the view where the person left it when the fleet changes, and fits it again when they change what is shown", async () => {
		const width = vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
		const height = vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
		const fleet = (status: WorkspaceSession["status"]) => [workspace("project", "Project", [session("worker", "Steady worker", status)])];
		const { rerender } = render(<FleetOverview localWorkspaces={fleet("working")} onOpen={vi.fn()} />);
		const zoom = () => screen.getByRole("tree").getAttribute("data-zoom");

		expect(zoom()).toBe("1.000");
		await userEvent.click(screen.getByRole("button", { name: "Zoom out" }));
		const chosen = zoom();
		expect(chosen).not.toBe("1.000");

		rerender(<FleetOverview localWorkspaces={fleet("idle")} onOpen={vi.fn()} />);
		expect(screen.getByRole("treeitem", { name: /^Steady worker, Worker, Idle/ })).toBeInTheDocument();
		expect(zoom()).toBe(chosen);

		await userEvent.click(within(screen.getByRole("group", { name: "Show one state" })).getByRole("button", { name: /^Idle/ }));
		expect(zoom()).toBe("1.000");
		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		expect(zoom()).not.toBe("1.000");
		await userEvent.click(screen.getByRole("button", { name: "Fit to view" }));
		expect(zoom()).toBe("1.000");
		// Turning stacks off or on changes what is shown too; it is available once the state button is released.
		await userEvent.click(within(screen.getByRole("group", { name: "Show one state" })).getByRole("button", { name: /^Idle/ }));
		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		expect(zoom()).not.toBe("1.000");
		await userEvent.click(screen.getByRole("button", { name: "Stacks" }));
		expect(zoom()).toBe("1.000");
		width.mockRestore();
		height.mockRestore();
	});

	it("draws cards as tiles below 50% zoom, still named for assistive technology and on hover", async () => {
		const width = vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
		const height = vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [session("worker", "Far worker")])]} onOpen={vi.fn()} />);
		const tree = screen.getByRole("tree");
		const zoomOut = screen.getByRole("button", { name: "Zoom out" });

		// Three steps of 1.2 leave 58%, the fourth 48%.
		for (let step = 0; step < 3; step += 1) await userEvent.click(zoomOut);
		expect(tree).not.toHaveAttribute("data-tiles");
		await userEvent.click(zoomOut);
		expect(Number(tree.getAttribute("data-zoom"))).toBeLessThan(0.5);
		expect(tree).toHaveAttribute("data-tiles");
		const card = screen.getByRole("treeitem", { name: /^Far worker, Worker, Working/ });
		expect(card).toHaveAttribute("title", "Far worker");

		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		expect(tree).not.toHaveAttribute("data-tiles");
		width.mockRestore();
		height.mockRestore();
	});

	describe("narrowing by search and state", () => {
		const titles = () => screen.queryAllByRole("treeitem").map((row) => row.getAttribute("aria-label")!.split(",")[0]);
		const stateButton = (name: RegExp) => within(screen.getByRole("group", { name: "Show one state" })).getByRole("button", { name });
		const manager = session("manager", "Release manager", "working");
		const blocked = session("blocked", "Answer deploy question", "needs_input", { parentSessionId: manager.id });
		const docs = session("docs", "Write release notes", "idle", { parentSessionId: manager.id, prs: [pr(12, { state: "merged" })] });
		const other = session("other", "Tidy the changelog", "working");
		const fleet = [workspace("alpha", "Alpha", [manager, blocked, docs]), workspace("beta", "Beta", [other])];

		it("keeps the sessions a search matches and the rows that lead to them", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			const search = screen.getByRole("searchbox", { name: "Search fleet" });

			await userEvent.type(search, "DEPLOY");
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Answer deploy question"]);
			// A parent kept only for its match has nothing else under it.
			fold(screen.getByRole("treeitem", { name: /^Release manager/ }));
			expect(screen.getByRole("treeitem", { name: /^Release manager/ })).toHaveTextContent("1 Needs you");
			expect(screen.getByRole("treeitem", { name: /^Release manager/ })).not.toHaveTextContent("Idle");

			// Searched as the board searches: every word, and a PR number too.
			await userEvent.clear(search);
			await userEvent.type(search, "notes #12");
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Write release notes"]);
			// A search that matches a parent does not bring its children.
			await userEvent.clear(search);
			await userEvent.type(search, "manager");
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager"]);
			expect(screen.getByRole("treeitem", { name: /^Release manager/ })).not.toHaveAttribute("aria-expanded");

			await userEvent.clear(search);
			expect(titles()).toHaveLength(7);
		});

		it("search includes project and counts only matches, not the context above them", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			const search = screen.getByRole("searchbox", { name: "Search fleet" });

			await userEvent.type(search, "Alpha deploy");
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Answer deploy question"]);
			const alpha = fold(screen.getByRole("treeitem", { name: /^Alpha/ }));
			expect(alpha).toHaveTextContent("1 Needs you");
			expect(alpha).not.toHaveTextContent("Working");

			await userEvent.clear(search);
			await userEvent.type(search, "beta");
			expect(titles()).toEqual(["This computer", "Beta", "Tidy the changelog"]);
		});

		it("keeps a picked session through a filter that hides it or leaves it only as context", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			const panel = () => screen.queryByRole("complementary", { name: "Session details" });

			await userEvent.click(screen.getByRole("treeitem", { name: /^Release manager/ }));
			await userEvent.click(stateButton(/^Needs you/));
			expect(screen.getByRole("treeitem", { name: /^Release manager/ })).toHaveAttribute("aria-selected", "true");

			await userEvent.type(screen.getByRole("searchbox", { name: "Search fleet" }), "tidy");
			expect(panel()).not.toBeInTheDocument();
			await userEvent.clear(screen.getByRole("searchbox", { name: "Search fleet" }));
			await userEvent.click(stateButton(/^Needs you/));
			expect(screen.getByRole("treeitem", { name: /^Release manager/ })).toHaveAttribute("aria-selected", "true");
			expect(panel()).toBeInTheDocument();
		});

		it("shows one state at a time, counts the whole fleet on the buttons, and combines with a search", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			expect(stateButton(/^Needs you/)).toHaveTextContent("Needs you1");
			expect(stateButton(/^Working/)).toHaveTextContent("Working2");
			expect(stateButton(/^Idle/)).toHaveTextContent("Idle1");
			// A state nothing is in has no button.
			expect(within(screen.getByRole("group", { name: "Show one state" })).getAllByRole("button")).toHaveLength(3);

			await userEvent.click(stateButton(/^Working/));
			expect(stateButton(/^Working/)).toHaveAttribute("aria-pressed", "true");
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Beta", "Tidy the changelog"]);

			await userEvent.type(screen.getByRole("searchbox", { name: "Search fleet" }), "tidy");
			expect(titles()).toEqual(["This computer", "Beta", "Tidy the changelog"]);
			// The numbers do not move with what is typed.
			expect(stateButton(/^Working/)).toHaveTextContent("Working2");

			await userEvent.click(stateButton(/^Idle/));
			expect(stateButton(/^Working/)).toHaveAttribute("aria-pressed", "false");
			expect(screen.queryByRole("tree")).not.toBeInTheDocument();
			expect(screen.getByText("No sessions match.")).toBeInTheDocument();

			await userEvent.click(stateButton(/^Idle/));
			expect(stateButton(/^Idle/)).toHaveAttribute("aria-pressed", "false");
			expect(titles()).toEqual(["This computer", "Beta", "Tidy the changelog"]);
		});

		it("opens saved folds while narrowed, and brings them back after", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			fold(screen.getByRole("treeitem", { name: /^Alpha/ }));
			expect(screen.queryByRole("treeitem", { name: /^Answer deploy question/ })).not.toBeInTheDocument();

			await userEvent.click(stateButton(/^Needs you/));
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Answer deploy question"]);
			// A fold made while narrowed counts only the matches, not the manager that leads to one, and is not remembered.
			const alpha = fold(screen.getByRole("treeitem", { name: /^Alpha/ }));
			expect(alpha).toHaveTextContent("1 Needs you");
			expect(alpha).not.toHaveTextContent("Working");
			expect(alpha).not.toHaveTextContent("Idle");
			await userEvent.click(stateButton(/^Idle/));
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Write release notes"]);

			await userEvent.click(stateButton(/^Idle/));
			expect(screen.getByRole("treeitem", { name: /^Alpha/ })).toHaveAttribute("aria-expanded", "false");
			expect(titles()).toEqual(["This computer", "Alpha", "Beta", "Tidy the changelog"]);
		});

		it("counts only matches on a folded row, leaving out a parent that only leads to one", async () => {
			const lead = session("lead", "Release manager", "working", { prs: [pr(1)] });
			const idle = session("idle", "Write release notes", "idle", { parentSessionId: lead.id });
			render(<FleetOverview localWorkspaces={[workspace("alpha", "Alpha", [lead, idle])]} onOpen={vi.fn()} />);

			await userEvent.click(stateButton(/^Idle/));
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Write release notes"]);
			// The manager's own row still says what is its own.
			expect(screen.getByRole("treeitem", { name: /^Release manager/ })).toHaveTextContent("PRs: 1");
			for (const name of [/^Alpha/, /^This computer/]) {
				const row = fold(screen.getByRole("treeitem", { name }));
				expect(row).toHaveTextContent("1 Idle");
				expect(row).not.toHaveTextContent("Working");
				expect(row).not.toHaveTextContent("PRs");
				expect(row.getAttribute("aria-label")).not.toMatch(/Working|PRs/);
			}
		});

		it("opens the whole tree again on returning to a search or state that was folded before", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			await userEvent.click(stateButton(/^Needs you/));
			fold(screen.getByRole("treeitem", { name: /^Alpha/ }));
			expect(screen.queryByRole("treeitem", { name: /^Answer deploy question/ })).not.toBeInTheDocument();

			await userEvent.click(stateButton(/^Needs you/));
			await userEvent.click(stateButton(/^Needs you/));
			expect(screen.getByRole("treeitem", { name: /^Alpha/ })).toHaveAttribute("aria-expanded", "true");
			expect(screen.getByRole("treeitem", { name: /^Answer deploy question/ })).toBeInTheDocument();
		});

		it("leaves out machines with nothing to match and narrows a project's own tab", async () => {
			const view = render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} remoteHosts={[host("m4", "M4 Mini", "connected")]} />);
			expect(screen.getByRole("treeitem", { name: /^M4 Mini/ })).toBeInTheDocument();
			await userEvent.click(stateButton(/^Idle/));
			expect(screen.queryByRole("treeitem", { name: /^M4 Mini/ })).not.toBeInTheDocument();
			view.unmount();

			// A project's tab is searched from its page's own field, so Fleet draws none.
			const scope = { projectId: "alpha", machineId: LOCAL_HOST };
			const tab = render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} query="" scope={scope} />);
			expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
			// Only this project's sessions are counted.
			expect(stateButton(/^Working/)).toHaveTextContent("Working1");
			expect(titles()).toHaveLength(4);
			tab.rerender(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} query="notes" scope={scope} />);
			expect(titles()).toEqual(["This computer", "Release manager", "Write release notes"]);
		});
	});
	it("keeps this project's session spawned from another machine as a root that names its parent", async () => {
		const orchestrator = session("orch", "M6 coordinator", "working", { kind: "orchestrator" });
		const aide = session("aide", "Rotation aide", "working", { hostId: "m4", parentHostId: "h_local", parentSessionId: "orch" });
		render(
			<FleetOverview
				localHostId="h_local"
				localWorkspaces={[workspace("sky", "Sky", [orchestrator])]}
				onOpen={vi.fn()}
				remoteHosts={[host("m4", "M4 Mini", "connected")]}
				remoteWorkspaces={[workspace("sky", "Sky", [aide], { hostId: "m4" })]}
				scope={{ projectId: "sky", machineId: "m4" }}
			/>,
		);

		const row = screen.getByRole("treeitem", { name: /^Rotation aide.*Spawned by M6 coordinator/ });
		expect(row).toHaveAttribute("aria-level", "2");
		expect(screen.queryByText("M6 coordinator")).not.toBeInTheDocument();
		await userEvent.click(row);
		expect(screen.getByRole("group", { name: "Details for Rotation aide" })).toHaveTextContent("Spawned by M6 coordinator");
	});
});
