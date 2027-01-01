import { fleetProjectKey, fleetSessionKey } from "@aoagents/product-ui";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentProps } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { components } from "../../api/schema";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { toWorkspaceSession } from "../hooks/useWorkspaceQuery";
import { readPositions, writePositions } from "../lib/fleet-positions";
import { LOCAL_HOST } from "../lib/hosts";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import type { FleetReturn } from "../hooks/useOpenFleetSession";
import { FleetOverview } from "./FleetOverview";

const realDetails = vi.hoisted(() => ({ shown: false }));
const daemonRead = vi.hoisted(() => vi.fn());
vi.mock("../lib/api-client", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/api-client")>()),
	apiClient: { GET: daemonRead },
}));
vi.mock("../lib/host-clients", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/host-clients")>()),
	clientForSessionHost: () => ({ GET: daemonRead }),
}));
// The details block is covered in FleetSessionDetails.test.tsx; here only what
// the tree hands it matters, unless a test asks for the real one.
vi.mock("./FleetSessionDetails", async (importOriginal) => {
	const { FleetSessionDetails: RealDetails } = await importOriginal<typeof import("./FleetSessionDetails")>();
	return { FleetSessionDetails: (props: Parameters<typeof RealDetails>[0]) => realDetails.shown ? <RealDetails {...props} /> : (
		<div role="group" aria-label={`Details for ${props.session.title}`}>
			<p>{`${props.roleLabel} · ${props.statusLabel}`}</p>
			{props.parentName === null ? null : <p>{props.parentName ? `Spawned by ${props.parentName}` : "No recorded parent"}</p>}
			{props.context?.map((line) => <p key={line}>{line}</p>)}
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

const wholeFleetOrigin = (targetKey: string): FleetReturn => ({ targetKey, query: "", groupBy: "manager", layout: "down", showArchived: false });

async function openMapMenu(target?: HTMLElement) {
	// The map, else the first state heading of the status list, else the empty state; never the details panel.
	const region = () => screen.getByRole("region", { name: "Session fleet" });
	fireEvent.contextMenu(target ?? screen.queryByRole("tree") ?? region().querySelector("h3") ?? region().querySelector("p")!);
	return screen.findByRole("menu", { name: "Fleet options" });
}

async function openSubmenu(name: RegExp) {
	const menu = await openMapMenu();
	await userEvent.click(within(menu).getByRole("menuitem", { name }));
	return screen.findByRole("menu", { name });
}

async function chooseStatus(label: string) {
	const statuses = await openSubmenu(/^Statuses/);
	await userEvent.click(within(statuses).getByRole("menuitemradio", { name: new RegExp(`^${label}`) }));
}

async function chooseTeam(name: string) {
	const teams = await openSubmenu(/^Focus a team/);
	await userEvent.click(within(teams).getByRole("menuitemradio", { name }));
}

async function chooseGrouping(name: "By manager" | "By status") {
	const groupings = await openSubmenu(/^Group sessions/);
	await userEvent.click(within(groupings).getByRole("menuitemradio", { name }));
}

const closeMenus = () => userEvent.keyboard("{Escape}");

async function statusCounts() {
	const statuses = await openSubmenu(/^Statuses/);
	const rows = within(statuses).getAllByRole("menuitemradio").map((row) => row.textContent!.replace(/\s/g, ""));
	await closeMenus();
	return rows;
}

async function showArchived() {
	const menu = await openMapMenu();
	await userEvent.click(within(menu).getByRole("menuitemcheckbox", { name: "Show archived" }));
}

async function openSearch() {
	const menu = await openMapMenu();
	await userEvent.click(within(menu).getByRole("menuitem", { name: "Search fleet" }));
	return screen.getByRole("searchbox", { name: "Search fleet" });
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
		expect(onOpen).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ id: "same" }), "build-box", wholeFleetOrigin(fleetSessionKey("project", "build-box", "same")));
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

	describe("card order while Fleet is open", () => {
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		const worker = (id: string, title: string, status: WorkspaceSession["status"], overrides: Partial<WorkspaceSession> = {}) =>
			session(id, title, status, { parentSessionId: "lead", ...overrides });
		const alpha = worker("alpha", "Alpha", "working");
		const bravo = worker("bravo", "Bravo", "working");
		const answered = worker("answered", "Answered", "needs_input");
		const titles = () => screen.getAllByRole("treeitem").map((item) => item.getAttribute("title"));
		const places = () => Object.fromEntries(screen.getAllByRole("treeitem").map((item) => [item.getAttribute("title"), [item.style.left, item.style.top]]));

		it.each([
			["the whole fleet", undefined],
			["a project's own tab", { projectId: "project", machineId: LOCAL_HOST }],
		])("holds every card on %s as statuses change, and sorts by urgency at the next opening", (_, scope) => {
			const fleet = (...workers: WorkspaceSession[]) => (
				<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers])]} onOpen={vi.fn()} scope={scope} />
			);
			const opened = render(fleet(alpha, bravo, answered));
			expect(titles().slice(-3)).toEqual(["Answered", "Alpha", "Bravo"]);
			const before = places();

			const [working, waiting] = [{ ...answered, status: "working" as const }, { ...bravo, status: "needs_input" as const }];
			opened.rerender(fleet(alpha, waiting, working));
			expect(places()).toEqual(before);

			const newcomer = worker("newcomer", "Newcomer", "needs_input");
			opened.rerender(fleet(newcomer, alpha, waiting, working));
			expect(titles().slice(-4)).toEqual(["Answered", "Alpha", "Bravo", "Newcomer"]);

			opened.unmount();
			render(fleet(alpha, waiting, working));
			expect(titles().slice(-3)).toEqual(["Bravo", "Alpha", "Answered"]);
		});

		it.each(["Top down", "Left to right"])("moves only the worker that leaves a stack because it needs the person, in %s", async (layout) => {
			const crew = Array.from({ length: 5 }, (_, index) => worker(`crew-${index}`, `Crew ${index + 1}`, "working"));
			const review = worker("review", "Review", "review_pending");
			const fleet = (...workers: WorkspaceSession[]) => (
				<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers])]} onOpen={vi.fn()} />
			);
			const { rerender } = render(fleet(...crew, review));
			await userEvent.click(within(await openSubmenu(/^Layout/)).getByRole("menuitemradio", { name: layout }));
			const before = places();
			expect(titles().slice(-2)).toEqual(["Review", "5 Working"]);

			rerender(fleet({ ...crew[0]!, status: "needs_input" }, ...crew.slice(1), review));
			expect(titles().slice(-3)).toEqual(["Review", "4 Working", "Crew 1"]);
			expect(places()).toMatchObject({ Review: before.Review, "4 Working": before["5 Working"] });

			rerender(fleet(...crew, review));
			expect(places()).toEqual(before);
		});

		it("keeps a worker that is answered in its place, out of the stack, until the next opening", () => {
			const crew = Array.from({ length: 5 }, (_, index) => worker(`crew-${index}`, `Crew ${index + 1}`, "working"));
			const review = worker("review", "Review", "review_pending");
			const fleet = (...workers: WorkspaceSession[]) => (
				<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers])]} onOpen={vi.fn()} />
			);
			const opened = render(fleet(answered, review, ...crew));
			const before = places();
			expect(titles().slice(-3)).toEqual(["Answered", "Review", "5 Working"]);

			const working = { ...answered, status: "working" as const };
			opened.rerender(fleet(working, review, ...crew));
			expect(places()).toEqual(before);

			opened.unmount();
			render(fleet(working, review, ...crew));
			expect(titles().slice(-2)).toEqual(["Review", "6 Working"]);
		});

		it("stacks new workers once they work, though they were idle while they were set up", () => {
			const crew = (count: number, status: WorkspaceSession["status"], overrides: Partial<WorkspaceSession>) =>
				Array.from({ length: count }, (_, index) => worker(`${status}-${index}`, `Crew ${index + 1}`, status, overrides));
			const fleet = (...workers: WorkspaceSession[]) => (
				<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers])]} onOpen={vi.fn()} />
			);
			const idle = crew(5, "idle", { provisionState: "ready" });
			const fresh = Array.from({ length: 5 }, (_, index) => worker(`fresh-${index}`, `Fresh ${index + 1}`, "idle", { provisionState: "provisioning" }));
			const { rerender } = render(fleet(...idle, ...fresh));
			expect(titles().slice(-1)).toEqual(["10 Idle"]);

			rerender(fleet(...idle, ...fresh.map((each) => ({ ...each, status: "working" as const }))));
			expect(titles().slice(-2)).toEqual(["5 Idle", "5 Working"]);
		});

		it("holds the stacks through a filter that matches nothing", async () => {
			const crew = Array.from({ length: 5 }, (_, index) => worker(`crew-${index}`, `Crew ${index + 1}`, "working"));
			const fleet = (...workers: WorkspaceSession[]) => (
				<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers])]} onOpen={vi.fn()} />
			);
			const { rerender } = render(fleet(answered, ...crew));
			rerender(fleet({ ...answered, status: "working" }, { ...crew[0]!, status: "idle" }, ...crew.slice(1)));
			const before = titles();
			expect(before.slice(-3)).toEqual(["Answered", "4 Working", "Crew 1"]);

			await chooseStatus("Ready to merge");
			expect(screen.queryByRole("tree")).not.toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "View all sessions" }));
			expect(titles()).toEqual(before);
		});

		it("holds the projects too, and gives a worker that was away its place back", () => {
			const fleet = (first: WorkspaceSession["status"], second: WorkspaceSession["status"], away = false) => (
				<FleetOverview
					localWorkspaces={[
						workspace("one", "One", [session("a", "Apple", first), ...(away ? [] : [session("b", "Banana", "working")])]),
						workspace("two", "Two", [session("c", "Cherry", second)]),
					]}
					onOpen={vi.fn()}
				/>
			);
			const opened = render(fleet("working", "needs_input"));
			const before = titles();
			expect(before).toEqual(["This computer", "Two", "Cherry", "One", "Apple", "Banana"]);
			opened.rerender(fleet("needs_input", "working", true));
			opened.rerender(fleet("needs_input", "working"));
			expect(titles()).toEqual(before);
		});

		it("sorts another machine's projects once its first read arrives, not by what was saved from it", () => {
			const fleet = (status: RemoteHost["status"], first: WorkspaceSession["status"], second: WorkspaceSession["status"]) => (
				<FleetOverview
					localWorkspaces={[]}
					remoteHosts={[host("mini", "Mini", status)]}
					remoteWorkspaces={[
						workspace("one", "One", [session("a", "Apple", first)], { hostId: "mini" }),
						workspace("two", "Two", [session("b", "Banana", second)], { hostId: "mini" }),
					]}
					onOpen={vi.fn()}
				/>
			);
			const opened = render(fleet("connecting", "needs_input", "working"));
			expect(titles().slice(-4)).toEqual(["One", "Apple", "Two", "Banana"]);
			opened.rerender(fleet("connected", "working", "needs_input"));
			expect(titles().slice(-4)).toEqual(["Two", "Banana", "One", "Apple"]);
		});

		it("sorts another machine's sessions once its first read arrives, not by what was saved from it", () => {
			const mini = { id: "mini", name: "Mini" };
			const fleet = (status: RemoteHost["status"], first: WorkspaceSession["status"], second: WorkspaceSession["status"]) => (
				<FleetOverview
					localWorkspaces={[]}
					remoteHosts={[host(mini.id, mini.name, status)]}
					remoteWorkspaces={[workspace("app", "App", [session("a", "Apple", first), session("b", "Banana", second)], { hostId: mini.id })]}
					onOpen={vi.fn()}
				/>
			);
			const opened = render(fleet("connecting", "needs_input", "working"));
			expect(titles().slice(-2)).toEqual(["Apple", "Banana"]);
			opened.rerender(fleet("connected", "working", "needs_input"));
			expect(titles().slice(-2)).toEqual(["Banana", "Apple"]);
			opened.rerender(fleet("connected", "needs_input", "working"));
			expect(titles().slice(-2)).toEqual(["Banana", "Apple"]);
		});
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

		expect(screen.getByRole("treeitem", { name: /Ship release/ })).toHaveTextContent("Worker · Working · PRs: 2 · Checks failing");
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

		it("counts as Working whatever its pull request says, and by its pull request once the agent stops", async () => {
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
			expect(await statusCounts()).toEqual(["All5", "Needsyou0", "Readytomerge0", "Inreview0", "Working5", "Idle0"]);
			const project = fold(screen.getByRole("treeitem", { name: /^Project/ }));
			expect(project).toHaveTextContent("5 Working");
			expect(project).not.toHaveTextContent("Needs you");
			// The row still says its own pull requests and failing checks.
			expect(project).toHaveTextContent("Checks failing");
			view.unmount();
			window.localStorage.clear();

			render(<FleetOverview localWorkspaces={fleet(stopped)} onOpen={vi.fn()} />);
			expect(await statusCounts()).toEqual(["All5", "Needsyou3", "Readytomerge1", "Inreview1", "Working0", "Idle0"]);
		});

		it("still needs you when it is waiting on you", async () => {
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
			expect(await statusCounts()).toEqual(["All3", "Needsyou2", "Readytomerge0", "Inreview0", "Working1", "Idle0"]);
		});

		it("counts as Working after its work merged, not Idle", async () => {
			const merged = session("merged", "Tidy up after merge", "merged", { isTerminated: false, scmStatus: "merged", prs: [pr(1, { state: "merged" })], ...running });
			render(<FleetOverview localWorkspaces={[workspace("project", "Project", [merged])]} onOpen={vi.fn()} />);
			expect(await statusCounts()).toEqual(["All1", "Needsyou0", "Readytomerge0", "Inreview0", "Working1", "Idle0"]);
		});
	});

	it("collapses branches and reveals archived sessions on request", async () => {
		const active = session("active", "Active worker");
		const archived = session("archived", "Archived worker", "terminated", { isTerminated: true });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [active, archived])]} onOpen={vi.fn()} />);

		expect(screen.queryByText("Archived worker")).not.toBeInTheDocument();
		await showArchived();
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
		await showArchived();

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
		expect(details).not.toHaveTextContent("Spawned by");
		expect(details).toHaveTextContent("On Build box");
		await userEvent.click(within(details).getByRole("button", { name: "Open session" }));
		expect(onOpen).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ id: "worker" }), "build-box", wholeFleetOrigin(fleetSessionKey("remote-project", "build-box", "worker")));
	});

	it.each([
		["offline", "Offline", { remoteHosts: [host("old-mac", "Old Mac", "offline")] }],
		["still connecting", "Checking…", { remoteHosts: [host("old-mac", "Old Mac", "connecting")] }],
		["not refreshed", "Could not refresh sessions. Showing the last snapshot.", { remoteFailedHostIds: ["old-mac"] }],
	])("marks a cached worker under a lead on another machine while its own machine is %s", async (_, warning, unread) => {
		const sameId = session("index", "Local namesake", "needs_input", { parentSessionId: "lead" });
		const cached = session("index", "Rebuild search index", "needs_input", { hostId: "old-mac", parentHostId: "h_local", parentSessionId: "lead", prs: [pr(1, { ci: "failing" })] });
		const read = {
			localHostId: "h_local",
			localWorkspaces: [workspace("store", "Store", [session("lead", "Storefront lead", "working", { kind: "orchestrator" }), sameId])],
			onOpen: vi.fn(),
			remoteHosts: [host("old-mac", "Old Mac", "connected")],
			remoteWorkspaces: [workspace("store", "Store", [cached], { hostId: "old-mac" })],
		};
		const worker = () => screen.getByRole("treeitem", { name: /^Rebuild search index,/ });
		const { rerender } = render(<FleetOverview {...read} />);
		expect(worker()).toHaveAccessibleName("Rebuild search index, Worker, Input needed, On Old Mac, PRs: 1, Checks failing");

		rerender(<FleetOverview {...read} {...unread} />);
		for (const status of ["All", "Needs you"]) {
			await chooseStatus(status);
			expect(within(worker()).getByText(warning)).toBeInTheDocument();
			expect(within(worker()).getByText("Checks failing")).toBeInTheDocument();
			expect(worker()).toHaveAccessibleName(`Rebuild search index, Worker, Input needed, On Old Mac, ${warning}, PRs: 1, Checks failing`);
			expect(screen.getAllByText(warning)).toHaveLength(1);
		}

		rerender(<FleetOverview {...read} />);
		expect(worker()).not.toHaveTextContent(warning);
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
		expect(onOpen).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ id: "first" }), undefined, wholeFleetOrigin(fleetSessionKey("project", LOCAL_HOST, "first")));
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

	it("says a failed check once on a map card whose status already names it", async () => {
		const failing = (id: string, title: string, overrides: Partial<WorkspaceSession>) => session(id, title, "working", { prs: [pr(1, { ci: "failing" })], ...overrides });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [
			failing("failed", "Fix checkout timeout", { status: "ci_failed" }),
			failing("fixing", "Check payment retries", { displayStatus: "Fixing CI failures" }),
			failing("working", "Add refund metrics", {}),
			session("lead", "Release manager", "working"),
			failing("led", "Fix the build", { status: "ci_failed", parentSessionId: "lead" }),
			failing("red-lead", "Payments lead", { status: "ci_failed" }),
			failing("red-led", "Round the totals", { parentSessionId: "red-lead" }),
			failing("sole-lead", "Search lead", { status: "ci_failed" }),
			session("sole-led", "Sort the results", "working", { parentSessionId: "sole-lead" }),
		])]} onOpen={vi.fn()} />);

		const card = (name: RegExp) => screen.getByRole("treeitem", { name });
		expect(card(/^Fix checkout timeout/)).toHaveAccessibleName("Fix checkout timeout, Worker, CI failed, PRs: 1");
		expect(card(/^Fix checkout timeout/)).toHaveTextContent("Worker · CI failed · PRs: 1");
		expect(card(/^Check payment retries/)).toHaveAccessibleName("Check payment retries, Worker, Fixing CI failures, PRs: 1");
		for (const name of [/^Fix checkout timeout/, /^Check payment retries/]) expect(card(name)).not.toHaveTextContent("Checks failing");
		expect(card(/^Add refund metrics/)).toHaveAccessibleName("Add refund metrics, Worker, Working, PRs: 1, Checks failing");
		expect(within(card(/^Add refund metrics/)).getByText("Checks failing")).toHaveClass("text-destructive");
		// Folded, a manager whose own status says nothing of it speaks for its worker.
		expect(within(fold(card(/^Release manager/))).getByText("Checks failing")).toBeInTheDocument();
		// One whose status says it of itself still speaks for a worker with failing checks, and only then.
		expect(card(/^Payments lead/)).not.toHaveTextContent("Checks failing");
		const folded = fold(card(/^Payments lead/));
		expect(within(folded).getByText("Checks failing")).toBeInTheDocument();
		expect(folded).toHaveAccessibleName(/CI failed.*, PRs: 2, Checks failing$/);
		const alone = fold(card(/^Search lead/));
		expect(alone).not.toHaveTextContent("Checks failing");
		expect(alone).not.toHaveAccessibleName(/Checks failing/);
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

		expect(screen.getByRole("treeitem", { name: /^Write the migration guide, Worker, Awaiting review/ })).toBeInTheDocument();
		expect(await statusCounts()).toEqual(["All2", "Needsyou0", "Readytomerge0", "Inreview1", "Working0", "Idle1"]);

		await chooseStatus("Idle");
		expect(screen.getByRole("treeitem", { name: /^Resting worker/ })).toBeInTheDocument();
		expect(screen.queryByRole("treeitem", { name: /^Write the migration guide/ })).not.toBeInTheDocument();
		await chooseStatus("In review");
		expect(screen.getByRole("treeitem", { name: /^Write the migration guide/ })).toBeInTheDocument();
		expect(screen.queryByRole("treeitem", { name: /^Resting worker/ })).not.toBeInTheDocument();
		await chooseStatus("All");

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
		await showArchived();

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

	it.each([
		["the whole fleet", undefined, /^Alpha/],
		["a project's own tab", { projectId: "project", machineId: LOCAL_HOST }, /^This computer/],
	])("opens %s on its top sessions, folds only deeper large branches, and remembers a person's choices", async (_, scope, topName) => {
		const lead = session("lead", "Coordinator", "working", { kind: "orchestrator" });
		const manager = session("manager", "Busy manager", "working", { parentSessionId: "lead" });
		const workers = Array.from({ length: 8 }, (_, index) => session(`worker-${index}`, `Worker ${index}`, "working", { parentSessionId: "manager" }));
		const shown = () => render(<FleetOverview localWorkspaces={[workspace("project", "Alpha", [lead, manager, ...workers])]} onOpen={vi.fn()} scope={scope} />);
		const row = (name: RegExp) => screen.getByRole("treeitem", { name });
		const view = shown();

		expect(row(topName)).toHaveAttribute("aria-expanded", "true");
		expect(row(/^Coordinator/)).toHaveAttribute("aria-expanded", "true");
		expect(row(/^Busy manager/)).toHaveAttribute("aria-expanded", "false");
		expect(row(/^Busy manager/)).toHaveTextContent("8 Working");
		expect(screen.queryByText("Worker 0")).not.toBeInTheDocument();

		// Opened, its eight working sessions are one stack; the stack opens into them.
		await userEvent.click(screen.getByRole("button", { name: "Expand Busy manager" }));
		await userEvent.click(row(/^8 Working/));
		expect(screen.getByText("Worker 0")).toBeInTheDocument();
		expect(fold(row(topName))).toHaveTextContent("10 Working");

		view.unmount();
		shown();
		expect(row(topName)).toHaveAttribute("aria-expanded", "false");
		expect(row(topName)).toHaveTextContent("10 Working");
		await userEvent.click(row(topName));
		expect(row(/^Busy manager/)).toHaveAttribute("aria-expanded", "true");
		expect(row(/^8 Working/)).toHaveAttribute("aria-expanded", "false");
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
		expect(details).not.toHaveTextContent("Spawned by");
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

		const panel = () => screen.queryByRole("complementary", { name: "Session details" });
		const builders = (list: WorkspaceSession[]) => [workspace("project", "Project", [lead, ...list])];
		const builder = (number: number) => screen.queryByRole("treeitem", { name: new RegExp(`^Builder ${number},`) });
		const closeFromKeyboard = async () => {
			act(() => within(panel()!).getAllByRole("button", { name: "Close details" })[0]!.focus());
			await userEvent.keyboard("{Enter}");
		};

		it("keeps the picked worker drawn when a fifth sibling piles them, and returns the keyboard to it", async () => {
			const { rerender } = render(<FleetOverview localWorkspaces={builders(workers(4, "working", "Builder"))} onOpen={vi.fn()} />);
			await userEvent.click(builder(1)!);

			rerender(<FleetOverview localWorkspaces={builders(workers(5, "working", "Builder"))} onOpen={vi.fn()} />);
			expect(screen.getByRole("treeitem", { name: "5 Working" })).toHaveAttribute("aria-expanded", "true");
			expect(builder(1)).toHaveAttribute("aria-selected", "true");
			await closeFromKeyboard();

			expect(panel()).not.toBeInTheDocument();
			expect(builder(1)).toHaveFocus();
		});

		it("leaves a tray closed once the person closes it over the picked worker", async () => {
			render(<FleetOverview localWorkspaces={builders(workers(5, "working", "Builder"))} onOpen={vi.fn()} />);
			const stack = screen.getByRole("treeitem", { name: "5 Working" });
			await userEvent.click(stack);
			await userEvent.click(builder(1)!);
			await userEvent.click(stack);
			expect(builder(1)).not.toBeInTheDocument();

			await closeFromKeyboard();
			expect(stack).toHaveAttribute("aria-expanded", "false");
			expect(stack).toHaveFocus();
		});

		it("moves the keyboard to the surviving stack, then the parent, when the picked worker leaves", async () => {
			const all = workers(6, "working", "Builder");
			const { rerender } = render(<FleetOverview localWorkspaces={builders(all)} onOpen={vi.fn()} />);
			await userEvent.click(screen.getByRole("treeitem", { name: "6 Working" }));
			await userEvent.click(builder(1)!);
			act(() => within(panel()!).getByRole("button", { name: "Open session" }).focus());

			rerender(<FleetOverview localWorkspaces={builders(all.slice(1))} onOpen={vi.fn()} />);
			expect(panel()).not.toBeInTheDocument();
			expect(screen.getByRole("treeitem", { name: "5 Working" })).toHaveFocus();

			await userEvent.click(builder(2)!);
			act(() => within(panel()!).getByRole("button", { name: "Open session" }).focus());
			rerender(<FleetOverview localWorkspaces={builders(all.slice(2))} onOpen={vi.fn()} />);
			expect(screen.queryByRole("treeitem", { name: /^\d+ Working$/ })).not.toBeInTheDocument();
			expect(screen.getByRole("treeitem", { name: /^Lead,/ })).toHaveFocus();
		});

		const pickByKeyboard = async (element: HTMLElement) => {
			act(() => element.focus());
			await userEvent.keyboard(" ");
			expect(panel()).toBeInTheDocument();
			expect(element).toHaveFocus();
		};

		it("keeps the keyboard on the picked card when a fifth sibling piles it", async () => {
			const { rerender } = render(<FleetOverview localWorkspaces={builders(workers(4, "working", "Builder"))} onOpen={vi.fn()} />);
			await pickByKeyboard(builder(1)!);

			rerender(<FleetOverview localWorkspaces={builders(workers(5, "working", "Builder"))} onOpen={vi.fn()} />);
			expect(builder(1)).toHaveFocus();
			await userEvent.keyboard("{Escape}");
			expect(panel()).not.toBeInTheDocument();
			expect(builder(1)).toHaveFocus();
		});

		it("hands the keyboard from a removed card to the surviving stack, then the parent", async () => {
			const all = workers(6, "working", "Builder");
			const { rerender } = render(<FleetOverview localWorkspaces={builders(all)} onOpen={vi.fn()} />);
			await userEvent.click(screen.getByRole("treeitem", { name: "6 Working" }));
			await pickByKeyboard(builder(1)!);

			rerender(<FleetOverview localWorkspaces={builders(all.slice(1))} onOpen={vi.fn()} />);
			expect(panel()).not.toBeInTheDocument();
			expect(screen.getByRole("treeitem", { name: "5 Working" })).toHaveFocus();

			await pickByKeyboard(builder(2)!);
			rerender(<FleetOverview localWorkspaces={builders(all.slice(2))} onOpen={vi.fn()} />);
			expect(screen.getByRole("treeitem", { name: /^Lead,/ })).toHaveFocus();
		});

		it("follows a focused status-list entry to its new state, then to its parent", async () => {
			const [first, second] = workers(2, "working", "Builder");
			const { rerender } = render(<FleetOverview localWorkspaces={builders([first!, second!])} onOpen={vi.fn()} />);
			await chooseGrouping("By status");
			const entry = (name: RegExp) => screen.getByRole("button", { name });
			await pickByKeyboard(entry(/^Builder 1/));

			rerender(<FleetOverview localWorkspaces={builders([{ ...first!, status: "needs_input" }, second!])} onOpen={vi.fn()} />);
			expect(entry(/^Builder 1/)).toHaveFocus();
			expect(entry(/^Builder 1/)).toHaveAttribute("aria-pressed", "true");

			rerender(<FleetOverview localWorkspaces={builders([second!])} onOpen={vi.fn()} />);
			expect(panel()).not.toBeInTheDocument();
			expect(entry(/^Lead/)).toHaveFocus();
		});

		it("leaves the keyboard on another control when the picked card is piled or removed", async () => {
			const { rerender } = render(<FleetOverview localWorkspaces={builders(workers(4, "working", "Builder"))} onOpen={vi.fn()} />);
			await pickByKeyboard(builder(1)!);
			const stacks = screen.getByRole("button", { name: "Stacks" });
			act(() => stacks.focus());

			rerender(<FleetOverview localWorkspaces={builders(workers(5, "working", "Builder"))} onOpen={vi.fn()} />);
			expect(builder(1)).toHaveAttribute("aria-selected", "true");
			expect(stacks).toHaveFocus();
			rerender(<FleetOverview localWorkspaces={builders(workers(5, "working", "Builder").slice(1))} onOpen={vi.fn()} />);
			expect(stacks).toHaveFocus();
		});

		it("opens the tray over a worker picked in the status list when the map comes back", async () => {
			render(<FleetOverview localWorkspaces={builders(workers(5, "working", "Builder"))} onOpen={vi.fn()} />);
			await chooseGrouping("By status");
			await userEvent.click(screen.getByRole("button", { name: /^Builder 3/ }));
			await chooseGrouping("By manager");
			expect(builder(3)).toHaveAttribute("aria-selected", "true");
		});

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

		it("draws every match while a status filter narrows the fleet", async () => {
			render(<FleetOverview localWorkspaces={[workspace("project", "Project", [lead, ...workers(5, "idle", "Sleeper")])]} onOpen={vi.fn()} />);

			expect(screen.getByRole("treeitem", { name: "5 Idle" })).toBeInTheDocument();
			await chooseStatus("Idle");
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

	describe("managers side by side", () => {
		const DETAILS_WIDTH = 352;
		const names = ["Alpha", "Beta", "Gamma", "Delta", "Echo"];
		const room = { width: 1200, height: 1000 };
		const fleet = (teams: number) => [workspace("project", "Project", [
			session("lead", "Lead", "working", { kind: "orchestrator" }),
			...names.slice(0, teams).flatMap((name) => [
				session(name, `${name} team`, "working", { parentSessionId: "lead" }),
				...[1, 2, 3, 4].map((index) => session(`${name}-${index}`, `${name} worker ${index}`, "working", { parentSessionId: name })),
			]),
		])];
		const card = (name: string) => screen.getByRole("treeitem", { name: new RegExp(`^${name}(,|$)`) });
		const isShown = (element: HTMLElement) => {
			const { left, top, bottom } = drawnAt(element);
			const right = left + Number(screen.getByRole("tree").getAttribute("data-zoom")) * parseFloat(element.style.width);
			return left >= 8 && right <= room.width - 8 && top >= 24 && bottom <= room.height - 56;
		};
		let resized: ResizeObserverCallback[] = [];
		beforeEach(() => {
			Object.assign(room, { width: 1200, height: 1000 });
			resized = [];
			vi.stubGlobal("ResizeObserver", class {
				constructor(callback: ResizeObserverCallback) {
					resized.push(callback);
				}
				observe() {}
				unobserve() {}
				disconnect() {}
			});
			vi.spyOn(Element.prototype, "clientHeight", "get").mockImplementation(() => room.height);
			// The details stand beside the map, inside the same frame.
			vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(function (this: Element) {
				const detailsOpen = this.classList.contains("fleet-canvas") && screen.queryByRole("complementary", { name: "Session details" });
				return room.width - (detailsOpen ? DETAILS_WIDTH : 0);
			});
		});
		afterEach(() => {
			vi.restoreAllMocks();
			vi.unstubAllGlobals();
		});

		it("keeps the other teams in view when one is closed, and the closed one too", () => {
			render(<FleetOverview localWorkspaces={fleet(5)} onOpen={vi.fn()} />);
			const others = names.slice(1).flatMap((name) => [`${name} team`, ...[1, 2, 3, 4].map((index) => `${name} worker ${index}`)]);
			const before = others.filter((name) => isShown(card(name)));
			expect(before).toEqual(expect.arrayContaining(["Beta worker 4", "Gamma worker 1", "Delta worker 4"]));

			fold(card("Alpha team"));

			expect(card("Alpha team")).toHaveAttribute("aria-expanded", "false");
			for (const name of ["Alpha team", ...before]) expect(isShown(card(name)), name).toBe(true);
		});

		describe("opening a team", () => {
			const teamsOf = (counts: readonly number[], ownWorkers: number) => [workspace("project", "Project", [
				session("lead", "Lead", "working", { kind: "orchestrator" }),
				...counts.flatMap((count, team) => [
					session(names[team]!, `${names[team]} team`, "working", { parentSessionId: "lead" }),
					...Array.from({ length: count }, (_, index) => session(`${names[team]}-${index}`, `${names[team]} worker ${index}`, "idle", { parentSessionId: names[team] })),
				]),
				...Array.from({ length: ownWorkers }, (_, index) => session(`own-${index}`, `Own worker ${index}`, "working", { parentSessionId: "lead" })),
			])];
			const cutAtTheSides = () => screen.getAllByRole("treeitem").filter((element) => {
				const { left } = drawnAt(element);
				// The zoom attribute is rounded.
				return left < 7.5 || left + zoom() * parseFloat(element.style.width) > room.width - 7.5;
			}).map((element) => element.getAttribute("aria-label"));

			const unfold = (row: HTMLElement) => fireEvent.click(within(row).getByRole("button", { name: /^Expand / }));

			// The map's width beside the sidebar in a window of 1680 and of 1440.
			it.each([
				["a large first team that starts closed", 1430, [7, 4, 4], 0],
				["a large first team that starts closed", 1190, [7, 4, 4], 0],
				["the first of five", 1430, [8, 4, 4, 4, 4], 0],
				["the first of five", 1190, [8, 4, 4, 4, 4], 0],
			] as const)("cuts no card at the sides: %s, map %i", (_, width, counts, ownWorkers) => {
				Object.assign(room, { width, height: 841 });
				render(<FleetOverview localWorkspaces={teamsOf(counts, ownWorkers)} onOpen={vi.fn()} />);
				expect(card("Alpha team")).toHaveAttribute("aria-expanded", "false");
				expect(cutAtTheSides()).toEqual([]);

				unfold(card("Alpha team"));
				expect(card("Alpha team")).toHaveAttribute("aria-expanded", "true");
				expect(cutAtTheSides()).toEqual([]);
				expect(isShown(card("Alpha team"))).toBe(true);
			});

			it("keeps two managers under one manager side by side when it starts workers, and when one of them is closed", () => {
				Object.assign(room, { width: 1190, height: 841 });
				const fleet = (own: number) => [workspace("project", "Project", [
					session("lead", "Lead", "working", { kind: "orchestrator" }),
					session("top", "Top manager", "working", { parentSessionId: "lead" }),
					...["alpha", "beta"].flatMap((team) => [
						session(team, `${team} team`, "working", { parentSessionId: "top" }),
						...Array.from({ length: 2 }, (_, index) => session(`${team}-${index}`, `${team} worker ${index}`, "working", { parentSessionId: team })),
					]),
					...Array.from({ length: own }, (_, index) => session(`own-${index}`, `Own worker ${index}`, "working", { parentSessionId: "top" })),
				])];
				const areBeside = (one: string, other: string) => expect(drawnAt(card(one)).top).toBe(drawnAt(card(other)).top);
				const { rerender } = render(<FleetOverview localWorkspaces={fleet(0)} onOpen={vi.fn()} />);
				// Opened by the person, so it stays open when it grows to eight sessions.
				fold(card("Top manager"));
				unfold(card("Top manager"));
				for (const own of [0, 1, 2]) {
					rerender(<FleetOverview localWorkspaces={fleet(own)} onOpen={vi.fn()} />);
					areBeside("alpha team", "beta team");
					areBeside("beta worker 0", "beta worker 1");
				}
				fold(card("alpha team"));
				areBeside("alpha team", "beta team");
				areBeside("beta worker 0", "beta worker 1");
			});

			describe("a manager of managers while Fleet stays open", () => {
				const tiers = (alpha: number, own = 0, ...ended: string[]) => [workspace("project", "Project", [
					session("lead", "Lead", "working", { kind: "orchestrator" }),
					session("top", "Top manager", "working", { parentSessionId: "lead" }),
					...([["alpha", alpha], ["beta", 4]] as const).flatMap(([team, workers]) => [
						session(team, `${team} team`, "working", { parentSessionId: "top" }),
						...Array.from({ length: workers }, (_, index) => session(`${team}-${index}`, `${team} worker ${index}`, "working", { parentSessionId: team })),
					]),
					...Array.from({ length: own }, (_, index) => session(`own-${index}`, `Own worker ${index}`, "working", { parentSessionId: "top" })),
				].map((item) => ended.includes(item.id) ? { ...item, status: "terminated" as const, isTerminated: true } : item))];
				/** Opened by the person, so it stays open whatever its size. */
				const openTop = () => {
					if (card("Top manager").getAttribute("aria-expanded") === "true") fold(card("Top manager"));
					unfold(card("Top manager"));
				};
				const show = (fleet: WorkspaceSummary[], loaded = true) => {
					Object.assign(room, { width: 1190, height: 841 });
					const view = render(<FleetOverview localWorkspaces={fleet} localWorkspacesLoaded={loaded} onOpen={vi.fn()} />);
					openTop();
					return { ...view, change: (next: WorkspaceSummary[]) => view.rerender(<FleetOverview localWorkspaces={next} onOpen={vi.fn()} />) };
				};
				const isBeside = (one: string, other: string) => drawnAt(card(one)).top === drawnAt(card(other)).top;
				const areBeside = () => ({ teams: isBeside("alpha team", "beta team"), workers: isBeside("beta worker 0", "beta worker 1") });
				const SIDE_BY_SIDE = { teams: true, workers: true };
				const BELOW = { teams: false, workers: false };

				it("keeps its teams side by side when one of them drops to a single worker, to none, and ends", () => {
					const { change } = show(tiers(2));
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
					change(tiers(2, 0, "alpha-0"));
					expect(screen.queryByRole("treeitem", { name: /^alpha worker 0/ })).not.toBeInTheDocument();
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
					change(tiers(2, 0, "alpha-0", "alpha-1"));
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
					change(tiers(2, 1, "alpha-0", "alpha-1", "alpha"));
					expect(screen.queryByRole("treeitem", { name: /^alpha/ })).not.toBeInTheDocument();
					expect(isBeside("beta worker 0", "beta worker 1")).toBe(true);
				});

				it.each([0, 1])("sets a team of one beside a larger one when it has %s workers of its own", async (own) => {
					const { change, unmount } = show(tiers(1, own));
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
					for (const count of [2, 3, 2, own]) {
						change(tiers(1, count));
						expect(areBeside(), `${count}`).toEqual(SIDE_BY_SIDE);
					}
					unmount();
					show(tiers(2, own, "alpha-0"));
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
					await showArchived();
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
				});

				it("still counts a team whose workers have all ended", () => {
					show(tiers(1, 0, "alpha-0"));
					expect(screen.queryByRole("treeitem", { name: /^alpha worker/ })).not.toBeInTheDocument();
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
				});

				it("keeps its teams under each other when one of them gets its second worker", () => {
					const { change } = show(tiers(1, 2));
					expect(areBeside()).toEqual(BELOW);
					change(tiers(2, 2));
					expect(card("alpha worker 1")).toBeInTheDocument();
					expect(areBeside()).toEqual(BELOW);
				});

				it("does not hold what was saved from a machine until it has answered", () => {
					const { rerender } = show(tiers(1, 2), false);
					expect(areBeside()).toEqual(BELOW);
					rerender(<FleetOverview localWorkspaces={tiers(2, 2)} localWorkspacesLoaded onOpen={vi.fn()} />);
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
				});

				describe("with one of its teams on another computer", () => {
					type Props = Partial<ComponentProps<typeof FleetOverview>>;
					const remote = (id: string, title: string, parentSessionId: string) => session(id, title, "working", { hostId: "mini", parentSessionId, ...(parentSessionId === "top" ? { parentHostId: "h_local" } : {}) });
					const ownWorkers = (count: number) => Array.from({ length: count }, (_, index) => remote(`far-${index}`, `Far worker ${index}`, "top"));
					const onMini = (...sessions: WorkspaceSession[]) => [workspace("project", "Project", sessions, { hostId: "mini" })];
					const local = (alpha: number, own = 0) => tiers(alpha, own, "beta", "beta-0", "beta-1", "beta-2", "beta-3");
					const gamma = workspace("project", "Project", [remote("gamma", "gamma team", "top"), remote("gamma-0", "gamma worker 0", "gamma"), remote("gamma-1", "gamma worker 1", "gamma")], { hostId: "mini" });
					const arrived: Props = { localHostId: "h_local", remoteHosts: [host("mini", "Mini", "connected")], remoteWorkspaces: [gamma], remoteLoadedProjectHostIds: ["mini"], remoteLoadedSessionHostIds: ["mini"] };
					const offline: Props = { remoteHosts: [host("mini", "Mini", "offline")], remoteWorkspaces: [], remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [] };
					const waiting: Props = { ...offline, remoteHosts: [host("mini", "Mini", "connected")] };
					const draw = (alpha: number, props: Props, own = 0) => <FleetOverview localWorkspaces={local(alpha, own)} onOpen={vi.fn()} {...props} />;
					beforeEach(() => {
						Object.assign(room, { width: 1190, height: 841 });
					});

					it.each<[string, Props]>([
						["the list of computers is read last", { remoteHosts: [], remoteHostsLoaded: false, remoteWorkspaces: [] }],
						["that computer connects last", { remoteHosts: [host("mini", "Mini", "connecting")], remoteWorkspaces: [], remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [] }],
						["its sessions are read last", { remoteWorkspaces: [], remoteLoadedSessionHostIds: [] }],
						["the ID it knows this computer by is read last", { localHostId: undefined }],
					])("sets them side by side when %s", (_, before) => {
						const { rerender } = render(draw(2, { ...arrived, ...before }));
						expect(card("alpha worker 1")).toBeInTheDocument();
						rerender(draw(2, arrived));
						expect(card("gamma team")).toHaveAttribute("aria-level", card("alpha team").getAttribute("aria-level")!);
						expect(isBeside("alpha team", "gamma team")).toBe(true);
					});

					it.each<[string, Props]>([
						["has answered", arrived],
						["is offline", { ...arrived, remoteHosts: [host("mini", "Mini", "offline")] }],
					])("keeps them under each other when one gets its second worker and that computer %s", (_, props) => {
						const { rerender } = render(draw(1, props, 2));
						openTop();
						expect(isBeside("alpha team", "gamma team")).toBe(false);
						rerender(draw(2, props, 2));
						expect(card("alpha worker 1")).toBeInTheDocument();
						expect(isBeside("alpha team", "gamma team")).toBe(false);
					});

					it.each([[0, 1190], [2, 1700]])("sets them side by side when that computer was offline and comes back, with %s workers of its own", (own, width) => {
						Object.assign(room, { width });
						const { rerender } = render(draw(2, { ...arrived, ...offline }, own));
						openTop();
						expect(card("alpha worker 1")).toBeInTheDocument();
						rerender(draw(2, { ...arrived, ...waiting }, own));
						rerender(draw(2, arrived, own));
						expect(isBeside("alpha team", "gamma team")).toBe(true);
						// From then on it is held again.
						rerender(draw(2, { ...arrived, remoteWorkspaces: onMini(...gamma.sessions, ...ownWorkers(4)) }, own));
						expect(isBeside("alpha team", "gamma team")).toBe(true);
					});

					it("moves no team when that computer comes back without a session under their manager, nor when it starts one later", () => {
						const both = (alpha: number, props: Props) => <FleetOverview localWorkspaces={tiers(alpha, 2)} onOpen={vi.fn()} {...arrived} {...props} />;
						const { rerender } = render(both(1, offline));
						openTop();
						expect(areBeside()).toEqual(BELOW);
						rerender(both(2, offline));
						for (const [far, props] of [[0, waiting], [0, {}], [1, {}]] as const) {
							rerender(both(2, { remoteWorkspaces: onMini(...ownWorkers(far)), ...props }));
							expect(areBeside(), `${far}`).toEqual(BELOW);
						}
						expect(card("Far worker 0")).toBeInTheDocument();
					});

					it("moves no team when one gets its second worker and that computer has not answered", () => {
						const both = (alpha: number) => <FleetOverview localWorkspaces={tiers(alpha)} onOpen={vi.fn()} {...arrived} {...waiting} />;
						const { rerender } = render(both(1));
						openTop();
						expect(areBeside()).toEqual(SIDE_BY_SIDE);
						rerender(both(2));
						expect(card("alpha worker 1")).toBeInTheDocument();
						expect(areBeside()).toEqual(SIDE_BY_SIDE);
					});

					it("draws the same whether that computer's workers arrive first or last", () => {
						const props: Props = { ...arrived, remoteWorkspaces: onMini(...ownWorkers(2)) };
						const both = (more: Props) => <FleetOverview localWorkspaces={tiers(1)} onOpen={vi.fn()} {...props} {...more} />;
						const { rerender, unmount } = render(both(waiting));
						openTop();
						rerender(both({}));
						const last = areBeside();
						unmount();
						render(both({}));
						openTop();
						expect(last).toEqual(areBeside());
						expect(last).toEqual(BELOW);
					});
				});

				it("comes back from By status as it was", async () => {
					const { change } = show(tiers(2));
					change(tiers(2, 0, "alpha-0"));
					await chooseGrouping("By status");
					await chooseGrouping("By manager");
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
				});

				it("decides again when Fleet is opened again, and when the person changes what is shown", async () => {
					const { change, unmount } = show(tiers(1, 2));
					change(tiers(2, 2));
					expect(areBeside()).toEqual(BELOW);
					await showArchived();
					expect(areBeside()).toEqual(SIDE_BY_SIDE);
					unmount();
					show(tiers(1, 2));
					expect(areBeside()).toEqual(BELOW);
				});
			});

			it.each([1430, 1190])("cuts no card at the sides when the middle one is closed and opened again, map %i", (width) => {
				Object.assign(room, { width, height: 841 });
				render(<FleetOverview localWorkspaces={teamsOf([1, 3, 4], 2)} onOpen={vi.fn()} />);
				expect(cutAtTheSides(), "at first").toEqual([]);
				fold(card("Beta team"));
				expect(cutAtTheSides(), "closed").toEqual([]);
				unfold(card("Beta team"));
				expect(card("Beta team")).toHaveAttribute("aria-expanded", "true");
				expect(cutAtTheSides(), "opened again").toEqual([]);
			});

			const sidesOf = (element: HTMLElement) => {
				const { left } = drawnAt(element);
				return { left, right: left + zoom() * parseFloat(element.style.width) };
			};
			/** Closes a team, and returns the sides of the cards that were whole on the map and are still drawn. */
			const closeTeam = (name: string) => {
				const inView = screen.getAllByRole("treeitem").filter((element) => {
					const { left, right } = sidesOf(element);
					const { top, bottom } = drawnAt(element);
					return left >= -0.5 && right <= room.width + 0.5 && top >= -0.5 && bottom <= room.height - 55.5;
				});
				fold(card(name));
				expect(card(name)).toHaveAttribute("aria-expanded", "false");
				expect(sidesOf(card(name)).left, name).toBeGreaterThanOrEqual(-0.5);
				expect(sidesOf(card(name)).right, name).toBeLessThanOrEqual(room.width + 0.5);
				const kept = screen.getAllByRole("treeitem").filter((element) => inView.includes(element)).map(sidesOf);
				return { left: Math.min(...kept.map(({ left }) => left)), right: Math.max(...kept.map(({ right }) => right)) };
			};

			// The map's width beside the sidebar in a window of 1280.
			it.each([
				["when one closes", [2, 1, 3], ["Gamma team"]],
				["and again at the next close", [8, 4, 2, 1, 3], ["Beta team", "Echo team"]],
			] as const)("keeps every card that was in view when they only just fit, %s", (_, counts, closed) => {
				Object.assign(room, { width: 1030, height: 841 });
				render(<FleetOverview localWorkspaces={teamsOf(counts, 1)} onOpen={vi.fn()} />);
				for (const name of closed) {
					const { left, right } = closeTeam(name);
					expect(left, name).toBeGreaterThanOrEqual(-0.5);
					expect(right, name).toBeLessThanOrEqual(1030.5);
				}
			});

			it("leaves no side empty when the cards that were in view need more than the map's width", () => {
				Object.assign(room, { width: 1030, height: 841 });
				render(<FleetOverview localWorkspaces={teamsOf([8, 4, 2, 1, 3], 1)} onOpen={vi.fn()} />);
				const { left, right } = closeTeam("Gamma team");
				expect(right - left).toBeGreaterThan(1030.5);
				expect(left).toBeLessThanOrEqual(8.5);
				expect(right).toBeGreaterThanOrEqual(1021.5);
				// No more than is missing, although the closed card is at the edge and shows whole.
				expect(Math.max(-left, right - 1030)).toBeLessThanOrEqual(right - left - 1030 + 0.5);
			});

			// The project's page in a window of 1280 by 800, beside the sidebar.
			const openProject = (counts: readonly number[], ownWorkers: number, mixed = false) => {
				Object.assign(room, { width: 1030, height: 696 });
				vi.spyOn(Element.prototype, "getBoundingClientRect").mockImplementation(function (this: Element) {
					return this === screen.getByRole("button", { name: "Zoom out" }).parentElement ? new DOMRect(12, 650, 207, 34) : new DOMRect();
				});
				const [project] = teamsOf(counts, ownWorkers);
				// Workers in different states do not pile up.
				const sessions = project!.sessions.map((item, index) => mixed && /^[A-Z].*-/.test(item.id) ? { ...item, status: (["working", "needs_input", "idle"] as const)[index % 3]! } : item);
				render(<FleetOverview localWorkspaces={[{ ...project!, sessions }]} onOpen={vi.fn()} scope={{ projectId: "project", machineId: LOCAL_HOST }} />);
			};
			const wholeCards = () => screen.getAllByRole("treeitem").filter((element) => {
				const { left, right } = sidesOf(element);
				const { top, bottom } = drawnAt(element);
				const covered = left < 219 && right > 12 && top < 684 && bottom > 650;
				return left >= -0.5 && right <= 1030.5 && top >= -0.5 && bottom <= 696.5 && !covered;
			});
			const toggle = (name: string) => (card(name).getAttribute("aria-expanded") === "true" ? fold : unfold)(card(name));

			it.each<[string, number[], number, string[], "left" | "right" | "both", boolean?]>([
				["the left side whole", [1, 8], 1, ["Beta team"], "left"],
				["the right side whole", [8, 4, 2, 1, 3], 1, ["Gamma team", "Alpha team"], "right"],
				["the right side whole, as the controls cover a card at the left", [1, 7], 2, ["Beta team"], "right", true],
				["the left side whole when the right one keeps as many", [8, 4, 2, 1, 3], 1, ["Alpha team"], "left"],
				["both sides cut alike when no side keeps more", [8, 2, 3], 1, ["Alpha team"], "both", true],
			])("keeps the most cards whole when those in view need more than the width: %s", (_, counts, ownWorkers, toggled, whole, mixed = false) => {
				openProject(counts, ownWorkers, mixed);
				toggled.slice(0, -1).forEach(toggle);
				const seen = wholeCards().filter((element) => drawnAt(element).bottom <= 696 - 56);
				toggle(toggled.at(-1)!);
				const kept = seen.filter((element) => element.isConnected).map(sidesOf);
				const left = Math.min(...kept.map((sides) => sides.left));
				const right = Math.max(...kept.map((sides) => sides.right));
				expect(right - left).toBeGreaterThan(1030.5);
				if (whole === "left") expect(left).toBeCloseTo(0, 0);
				if (whole === "right") expect(right).toBeCloseTo(1030, 0);
				if (whole === "both") expect(-left).toBeCloseTo(right - 1030, 0);
			});

			it.each([
				["five teams, the large one opened", [8, 4, 2, 1, 3], 1, ["Alpha team"], 12],
				["three teams, the large one opened", [7, 3, 2], 0, ["Alpha team"], 10],
				["five teams, one closed and the large one opened", [8, 4, 2, 1, 3], 1, ["Gamma team", "Alpha team"], 13],
			] as const)("counts the cards that stay whole: %s", (_, counts, ownWorkers, toggled, whole) => {
				openProject(counts, ownWorkers);
				toggled.forEach(toggle);
				expect(wholeCards()).toHaveLength(whole);
			});

			it("shows the opened team's own workers too when they fit beside the cards that were in view", () => {
				Object.assign(room, { width: 1030, height: 741 });
				render(<FleetOverview localWorkspaces={teamsOf([9, 4, 2], 3)} onOpen={vi.fn()} />);
				unfold(card("Alpha team"));
				const { left, right } = sidesOf(screen.getByRole("treeitem", { name: "9 Idle" }));
				expect(left).toBeGreaterThanOrEqual(-0.5);
				expect(right).toBeLessThanOrEqual(1030.5);
			});

			it("gives the opened team's own workers only the room that the cards in view leave", () => {
				Object.assign(room, { width: 1030, height: 741 });
				render(<FleetOverview localWorkspaces={teamsOf([8, 4], 0)} onOpen={vi.fn()} />);
				const seen = screen.getAllByRole("treeitem");
				unfold(card("Alpha team"));
				const kept = seen.map(sidesOf);
				expect(Math.min(...kept.map(({ left }) => left))).toBeGreaterThanOrEqual(-0.5);
				expect(Math.max(...kept.map(({ right }) => right))).toBeCloseTo(1022, 0);
				expect(sidesOf(screen.getByRole("treeitem", { name: "8 Idle" })).left).toBeLessThan(-0.5);
			});

			describe("closing the details", () => {
				const measure = () => act(() => resized.forEach((callback) => callback([], {} as ResizeObserver)));
				/** Picks a session, as the details take room from the map. */
				const pick = async (name: string) => {
					await userEvent.click(card(name));
					await screen.findByRole("complementary", { name: "Session details" });
					measure();
				};
				const closeDetails = async () => {
					await userEvent.click(screen.getAllByRole("button", { name: "Close details" })[0]!);
					expect(screen.queryByRole("complementary", { name: "Session details" })).not.toBeInTheDocument();
					measure();
				};
				const drawing = () => {
					const sides = screen.getAllByRole("treeitem").map(sidesOf);
					return { left: Math.min(...sides.map(({ left }) => left)), right: Math.max(...sides.map(({ right }) => right)) };
				};
				it.each(["Beta worker 0", "Beta worker 1", "Beta worker 2", "Beta worker 3", "Gamma worker 0", "Gamma worker 1", "Delta worker 0"])("shows the whole width again: %s", async (name) => {
					openProject([8, 4, 2, 1, 3], 1);
					const before = wholeCards().length;
					await pick(name);
					expect(sidesOf(card(name)).right).toBeLessThanOrEqual(1030.5 - DETAILS_WIDTH);
					await closeDetails();
					expect(drawing().left).toBeGreaterThanOrEqual(-0.5);
					expect(drawing().right).toBeLessThanOrEqual(1030.5);
					expect(wholeCards()).toHaveLength(before);
				});

				it.each(["Beta worker 0", "Beta worker 2", "Gamma worker 0", "Gamma worker 1"])("leaves a map alone that was not cut on the left: %s", async (name) => {
					openProject([8, 4, 2, 1, 3], 1);
					// Low enough that a card in the last row moves the map up a little.
					room.height = 664;
					measure();
					const before = drawing();
					await pick(name);
					expect(drawing()).toEqual(before);
					await closeDetails();
					expect(drawing()).toEqual(before);
				});

				it("fills the width when the drawing needs more", async () => {
					openProject([8, 4, 2, 1, 3], 1);
					fold(card("Gamma team"));
					expect(drawing().right - drawing().left).toBeGreaterThan(1030.5);
					await pick("Gamma team");
					expect(drawing().right).toBeLessThan(1000);
					await closeDetails();
					expect(drawing().right).toBeCloseTo(1022, 0);
					expect(sidesOf(card("Gamma team")).right).toBeLessThanOrEqual(1030.5);
				});

				it("leaves the map alone when the person moved it meanwhile", async () => {
					openProject([8, 4, 2, 1, 3], 1);
					await pick("Beta worker 1");
					fireEvent.wheel(screen.getByRole("tree"), { deltaX: 40 });
					const moved = drawing();
					expect(moved.left).toBeLessThan(-0.5);
					await closeDetails();
					expect(drawing()).toEqual(moved);
				});

				it("keeps the card with the focus in view when the window narrows later", async () => {
					Object.assign(room, { width: 1030, height: 841 });
					render(<FleetOverview localWorkspaces={[workspace("project", "Project", [
						session("lead", "Lead", "working", { kind: "orchestrator" }),
						...[1, 2, 3, 4, 5].map((index) => session(`own-${index}`, `Own worker ${index}`, "working", { parentSessionId: "lead" })),
					])]} onOpen={vi.fn()} />);
					await userEvent.click(card("5 Working"));
					for (const index of [1, 2, 3]) {
						await pick(`Own worker ${index}`);
						await closeDetails();
						expect(card(`Own worker ${index}`)).toHaveFocus();
						room.width = 640;
						measure();
						const { left, right } = sidesOf(card(`Own worker ${index}`));
						expect([index, left >= -0.5, right <= 640.5]).toEqual([index, true, true]);
						room.width = 1030;
						measure();
					}
				});

				it("moves nothing while they are open, or for another session", async () => {
					openProject([8, 4, 2, 1, 3], 1);
					await pick("Beta worker 1");
					const picked = drawing();
					expect(picked.left).toBeLessThan(-0.5);
					measure();
					expect(drawing()).toEqual(picked);
					await pick("Beta worker 3");
					expect(drawing()).toEqual(picked);
				});

				it("counts a team closed beside them as no move of the person's", async () => {
					openProject([8, 4, 2, 1, 3], 1);
					await pick("Beta worker 1");
					fold(card("Delta team"));
					await closeDetails();
					const { left, right } = drawing();
					expect(left < -0.5 && right < 1021.5).toBe(false);
				});
			});

			it("leaves the card where it is when nothing would be cut", () => {
				Object.assign(room, { width: 1800, height: 1000 });
				render(<FleetOverview localWorkspaces={teamsOf([4, 4], 0)} onOpen={vi.fn()} />);
				fold(card("Alpha team"));
				const closed = drawnAt(card("Alpha team"));
				unfold(card("Alpha team"));
				expect(card("Alpha team")).toHaveAttribute("aria-expanded", "true");
				expect(drawnAt(card("Alpha team"))).toEqual(closed);
			});
		});

		const zoom = () => Number(screen.getByRole("tree").getAttribute("data-zoom"));
		const own = session("own", "Own worker", "working", { parentSessionId: "lead" });
		const loose = session("loose", "Loose session", "working");
		const other = workspace("other", "Other project", [session("other-lead", "Other lead", "working", { kind: "orchestrator" })]);
		it.each([
			["two managers", [], [], 1068],
			["a worker of the lead's own", [own], [], 1088],
			["a session without a manager too", [own, loose], [], 1092],
			["a second project too", [own, loose], [other], 1104],
		])("opens Top down with whole teams, two by two, in a 1280 window beside the sidebar: %s", (_, sessions, projects, width) => {
			// Too low to show it whole.
			Object.assign(room, { width: 1030, height: 420 });
			const [project] = fleet(2);
			render(<FleetOverview localWorkspaces={[{ ...project!, sessions: [...project!.sessions, ...sessions] }, ...projects]} onOpen={vi.fn()} />);
			expect(zoom()).toBeCloseTo(1014 / width, 2);
			expect(zoom() * 12).toBeGreaterThanOrEqual(11);
			expect(card("Alpha worker 1").style.top).toBe(card("Alpha worker 2").style.top);
			expect(card("Alpha team").style.top).toBe(card("Beta team").style.top);
			for (const element of screen.getAllByRole("treeitem")) {
				const { left } = drawnAt(element);
				expect(left).toBeGreaterThanOrEqual(8);
				// The zoom attribute is rounded.
				expect(left + zoom() * parseFloat(element.style.width)).toBeLessThan(1030 - 7);
			}
		});

		it("opens the other layouts at full size", async () => {
			Object.assign(room, { width: 1030, height: 720 });
			render(<FleetOverview localWorkspaces={fleet(5)} onOpen={vi.fn()} />);
			expect(zoom()).toBeLessThan(1);
			const choose = async (name: string) => userEvent.click(within(await openSubmenu(/^Layout/)).getByRole("menuitemradio", { name }));
			await choose("Left to right");
			expect(zoom()).toBe(1);
			await choose("Top down");
			expect(zoom()).toBeLessThan(1);
			// Moving a card is what makes a layout of one's own.
			act(() => card("Alpha team").focus());
			fireEvent.keyDown(card("Alpha team"), { key: "ArrowUp", shiftKey: true });
			await choose("Top down");
			await choose("My layout");
			expect(zoom()).toBe(1);
		});

		it("opens a drawing too wide and too tall at full size", () => {
			Object.assign(room, { width: 560, height: 500 });
			render(<FleetOverview localWorkspaces={fleet(5)} onOpen={vi.fn()} />);
			expect(screen.getByRole("tree")).toHaveAttribute("data-zoom", "1.000");
		});

		it("does not rearrange the teams when the details open or close", async () => {
			Object.assign(room, { width: 1030, height: 720 });
			render(<FleetOverview localWorkspaces={fleet(2)} onOpen={vi.fn()} />);
			const places = () => screen.getAllByRole("treeitem").map(({ style }) => [style.left, style.top]);
			const before = places();
			expect(card("Alpha worker 1").style.top).toBe(card("Alpha worker 2").style.top);

			await userEvent.click(card("Beta worker 4"));
			expect(screen.getByRole("complementary", { name: "Session details" })).toBeInTheDocument();
			act(() => resized.forEach((callback) => callback([], {} as ResizeObserver)));
			expect(places()).toEqual(before);
		});
	});

	it("keeps the fitted drawing, and a card brought into view, above the zoom controls", async () => {
		const width = vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
		const height = vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(760);
		// Machine, project and six sessions under each other are a little taller than the room, so the captions stay readable.
		const chain = Array.from({ length: 6 }, (_, index) =>
			session(`link-${index}`, `Link ${index}`, "working", index ? { parentSessionId: `link-${index - 1}` } : {}));
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", chain)]} onOpen={vi.fn()} />);
		const last = screen.getByRole("treeitem", { name: /^Link 5/ });
		// The controls are 34px tall and sit 12px above the bottom edge.
		const controlsTop = 760 - 46;

		expect(Number(screen.getByRole("tree").getAttribute("data-zoom"))).toBeLessThan(1);
		expect(drawnAt(last).bottom).toBeLessThanOrEqual(controlsTop);

		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		expect(drawnAt(last).bottom).toBeGreaterThan(760);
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
		resizeTo(1020);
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
		// The pointer moves the line, never the mark on the picked card.
		const hovered = screen.getByRole("treeitem", { name: /^Other worker/ });
		fireEvent.pointerEnter(hovered);
		expect(card).toHaveClass("border-logo-accent-text");
		expect(hovered).not.toHaveClass("border-logo-accent-text");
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

		await chooseStatus("Idle");
		expect(zoom()).toBe("1.000");
		await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		expect(zoom()).not.toBe("1.000");
		await userEvent.click(screen.getByRole("button", { name: "Fit to view" }));
		expect(zoom()).toBe("1.000");
		// Turning stacks off or on changes what is shown too; it is available once the status filter is cleared.
		await userEvent.click(screen.getByRole("button", { name: "Clear Idle filter" }));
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

	describe("a large set of requests on a 960 × 720 canvas", () => {
		const room = { width: 960, height: 720 };
		// Top down keeps 8px free at its sides, the other layouts 24px.
		let side = 8;
		let resized: ResizeObserverCallback[] = [];
		beforeEach(() => {
			side = 8;
			Object.assign(room, { width: 960, height: 720 });
			resized = [];
			vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(() => room.width);
			vi.spyOn(Element.prototype, "clientHeight", "get").mockImplementation(() => room.height);
			vi.stubGlobal("ResizeObserver", class {
				constructor(callback: ResizeObserverCallback) {
					resized.push(callback);
				}
				observe() {}
				unobserve() {}
				disconnect() {}
			});
		});
		afterEach(() => {
			vi.restoreAllMocks();
			vi.unstubAllGlobals();
		});

		const resizeTo = (width: number, height = 720) => {
			Object.assign(room, { width, height });
			act(() => resized.forEach((callback) => callback([], {} as ResizeObserver)));
		};
		const fleet = (leadStatus: WorkspaceSession["status"] = "working", count = 120) => [workspace("project", "Project", [
			session("lead", "Lead", leadStatus, { kind: "orchestrator" }),
			...Array.from({ length: count }, (_, index) => session(`ask-${index}`, `Request ${index}`, "needs_input", { parentSessionId: "lead" })),
		])];
		const tree = () => screen.getByRole("tree");
		const zoom = () => tree().getAttribute("data-zoom");
		const card = (name: string) => screen.getByRole("treeitem", { name: new RegExp(`^${name},`) });
		const expectInRoom = (element: HTMLElement) => {
			const { left, top, bottom } = drawnAt(element);
			expect(left).toBeGreaterThanOrEqual(side);
			expect(left + Number(zoom()) * parseFloat(element.style.width)).toBeLessThanOrEqual(room.width - side);
			expect(top).toBeGreaterThanOrEqual(24);
			expect(bottom).toBeLessThanOrEqual(room.height - 56);
		};
		const chooseLayout = async (name: "Top down" | "Left to right") => {
			side = name === "Top down" ? 8 : 24;
			const layouts = await openSubmenu(/^Layout/);
			await userEvent.click(within(layouts).getByRole("menuitemradio", { name }));
		};
		const panAway = () => fireEvent.wheel(tree(), { deltaX: 40, deltaY: 30 });

		it.each([
			["the whole fleet", undefined],
			["one project", { projectId: "project", machineId: LOCAL_HOST }],
		])("filtering 120 requests preserves labels on %s, in both layouts", async (_, scope) => {
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} scope={scope} />);
			await chooseStatus("Needs you");

			for (const layout of ["Top down", "Left to right", "Top down"] as const) {
				await chooseLayout(layout);
				expect(tree()).not.toHaveAttribute("data-tiles");
				expect(zoom()).toBe("1.000");
				expectInRoom(card("Request 0"));
			}
			await userEvent.click(screen.getByRole("button", { name: "Fit to view" }));
			expect(tree()).toHaveAttribute("data-tiles");
		});

		it("keeps a deliberate fit and zoom through resize, and the person's pan through refresh", async () => {
			const { rerender } = render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseStatus("Needs you");
			resizeTo(620, 500);
			expect(zoom()).toBe("1.000");
			expectInRoom(card("Request 0"));

			panAway();
			const panned = drawnAt(card("Request 0"));
			rerender(<FleetOverview localWorkspaces={fleet("idle")} onOpen={vi.fn()} />);
			resizeTo(960);
			expect(drawnAt(card("Request 0"))).toEqual(panned);
			await chooseGrouping("By status");
			await chooseGrouping("By manager");
			expect(drawnAt(card("Request 0"))).toEqual(panned);

			for (let step = 0; step < 4; step += 1) await userEvent.click(screen.getByRole("button", { name: "Zoom out" }));
			expect(tree()).toHaveAttribute("data-tiles");
			const chosen = zoom();
			resizeTo(700);
			expect(zoom()).toBe(chosen);

			fireEvent.keyDown(card("Lead"), { key: "0" });
			const fitted = Number(zoom());
			expect(fitted).toBeLessThan(0.5);
			resizeTo(500, 400);
			expect(Number(zoom())).toBeLessThan(fitted);
			expect(tree()).toHaveAttribute("data-tiles");
		});

		it("draws a small team at full size when fitting it would make its names too small to read", async () => {
			resizeTo(700);
			render(<FleetOverview localWorkspaces={fleet("working", 4)} onOpen={vi.fn()} />);
			expect(zoom()).toBe("1.000");
			expectInRoom(card("Lead"));

			await userEvent.click(screen.getByRole("button", { name: "Fit to view" }));
			expect(Number(zoom())).toBeLessThan(0.7);
		});

		it.each([
			["Top down", 972, 988, 720, 720],
			["Left to right", 1300, 1300, 321, 335],
		] as const)("opens %s at full size when a fit would make captions too small, and fits once they stay readable", async (layout, tightWidth, roomyWidth, tightHeight, roomyHeight) => {
			resizeTo(tightWidth, tightHeight);
			render(<FleetOverview localWorkspaces={fleet("working", 4)} onOpen={vi.fn()} />);
			await chooseLayout(layout);
			expect(zoom()).toBe("1.000");
			expectInRoom(card("Lead"));

			await userEvent.click(screen.getByRole("button", { name: "Fit to view" }));
			expect(Number(zoom()) * 13).toBeGreaterThan(11);
			expect(Number(zoom()) * 12).toBeLessThan(11);
			await chooseLayout(layout === "Top down" ? "Left to right" : "Top down");
			resizeTo(roomyWidth, roomyHeight);
			await chooseLayout(layout);
			expect(Number(zoom())).toBeLessThan(1);
			expect(Number(zoom()) * 12).toBeGreaterThanOrEqual(11);
		});

		it("keeps an automatic view readable, and on the keyboard's card, while its room shrinks", () => {
			resizeTo(1200);
			render(<FleetOverview localWorkspaces={fleet("working", 4)} onOpen={vi.fn()} />);
			expect(zoom()).toBe("1.000");

			resizeTo(800);
			expect(zoom()).toBe("1.000");
			expectInRoom(card("Lead"));

			resizeTo(1200);
			act(() => card("Request 3").focus());
			resizeTo(500);
			expect(zoom()).toBe("1.000");
			expectInRoom(card("Request 3"));
			// Fitted, the 13px titles would still be readable here, but not the 12px captions.
			resizeTo(972);
			expect(zoom()).toBe("1.000");
			resizeTo(988);
			expect(Number(zoom())).toBeCloseTo(972 / 1052, 2);
		});

		const fullRow = [workspace("project", "Project", (["needs_input", "working", "idle", "review_pending", "mergeable"] as const)
			.map((status, index) => session(`sibling-${index}`, `Sibling ${index}`, status)))];

		it.each([
			["cut off", 650, /^Sibling 0,/],
			["out of view", 510, /^Sibling 0,/],
			["in view", 1250, /^This computer$/],
		])("Tab and Shift+Tab reach a card in view, without moving the map, when the first card is %s", async (_, width, reached) => {
			resizeTo(width);
			for (const shift of [false, true]) {
				const { unmount } = render(<FleetOverview localWorkspaces={fullRow} onOpen={vi.fn()} />);
				const card = screen.getByRole("treeitem", { name: reached });
				const opened = drawnAt(card);
				if (shift) act(() => screen.getByRole("button", { name: "Zoom out" }).focus());
				await userEvent.tab({ shift });
				expect(card).toContainElement(document.activeElement as HTMLElement);
				expectInRoom(card);
				expect(drawnAt(card)).toEqual(opened);
				expect(document.querySelector('[aria-selected="true"]')).toBeNull();
				unmount();
			}
		});

		it("leaves a card cut off by the map's edge under the pointer that presses it", () => {
			resizeTo(682);
			render(<FleetOverview localWorkspaces={fullRow} onOpen={vi.fn()} />);
			const machine = screen.getByRole("treeitem", { name: "This computer" });
			const opened = drawnAt(machine);
			fireEvent.pointerDown(machine);
			act(() => machine.focus());
			expect(machine).toHaveFocus();
			expect(drawnAt(machine)).toEqual(opened);
		});

		it("keeps the picked card in view and on the same parent when the layout changes", async () => {
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseStatus("Needs you");
			await userEvent.click(card("Request 60"));
			await chooseLayout("Left to right");

			expect(card("Request 60")).toHaveAttribute("aria-selected", "true");
			expect(zoom()).toBe("1.000");
			expectInRoom(card("Request 60"));
			expect(parseFloat(card("Request 60").style.left)).toBeGreaterThanOrEqual(parseFloat(card("Lead").style.left) + 248);
			expect(screen.getByRole("group", { name: "Details for Request 60" })).toHaveTextContent("Worker");

			await chooseGrouping("By status");
			const menu = await openMapMenu();
			expect(within(menu).queryByRole("menuitem", { name: /^Layout/ })).not.toBeInTheDocument();
			await closeMenus();
			await chooseGrouping("By manager");
			const layouts = await openSubmenu(/^Layout/);
			expect(within(layouts).getByRole("menuitemradio", { name: "Left to right" })).toHaveAttribute("aria-checked", "true");
			await closeMenus();

			await chooseLayout("Top down");
			expectInRoom(card("Request 60"));

			const details = screen.getByRole("group", { name: "Details for Request 60" });
			await userEvent.click(within(details).getByRole("button", { name: "Close details" }));
			expect(card("Request 60")).toHaveFocus();
			expectInRoom(card("Request 60"));
		});

		it.each(["Top down", "Left to right"] as const)("keeps the arrow keys' meaning, %s", async (layout) => {
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseStatus("Needs you");
			await chooseLayout(layout);
			const press = (key: string) => fireEvent.keyDown(document.activeElement!, { key });
			const expectAt = (name: string) => {
				expect(card(name)).toHaveFocus();
				expectInRoom(card(name));
			};

			card("Lead").focus();
			press("ArrowDown");
			expectAt("Request 0");
			press("ArrowRight");
			expectAt("Request 1");
			press("ArrowLeft");
			expectAt("Request 0");
			press("ArrowUp");
			expectAt("Lead");
			press("End");
			expectAt("Request 119");
		});

		it.each([
			["from the card above the team", true],
			["with no card focused", false],
		])("gives the keyboard to the framed request when a turn %s leaves focus out of sight", async (_, fromCard) => {
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseStatus("Needs you");
			const root = screen.getAllByRole("treeitem")[0]!;
			if (fromCard) act(() => root.focus());
			else act(() => (document.activeElement as HTMLElement).blur());

			const menu = await openMapMenu(fromCard ? root : undefined);
			await userEvent.click(within(menu).getByRole("menuitem", { name: /^Layout/ }));
			await userEvent.click(await screen.findByRole("menuitemradio", { name: "Left to right" }));
			side = 24;

			await waitFor(() => expect(card("Request 0")).toHaveFocus());
			expectInRoom(card("Request 0"));
		});

		it.each([
			["Left to right", 960],
			["Top down", 640],
		] as const)("gives the keyboard to the framed request when a status filter redraws the map, %s at %i px", async (layout, width) => {
			resizeTo(width);
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseLayout(layout);
			const root = screen.getAllByRole("treeitem")[0]!;
			act(() => root.focus());

			const menu = await openMapMenu(root);
			await userEvent.click(within(menu).getByRole("menuitem", { name: /^Statuses/ }));
			await userEvent.click(await screen.findByRole("menuitemradio", { name: /^Needs you/ }));

			await waitFor(() => expect(card("Request 0")).toHaveFocus());
			expectInRoom(card("Request 0"));
		});

		it("gives the keyboard to the framed request when closing search redraws the map", async () => {
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseLayout("Left to right");
			await chooseStatus("Needs you");
			act(() => screen.getAllByRole("treeitem")[0]!.focus());

			await userEvent.type(await openSearch(), "Request 11");
			await userEvent.click(screen.getByRole("button", { name: "Close search" }));

			expect(card("Request 0")).toHaveFocus();
			expectInRoom(card("Request 0"));
		});

		it.each([
			["with the words still in it", false],
			["after clearing its words", true],
		])("keeps the found request in view when search closes %s, once its details are closed", async (_, clearsFirst) => {
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseStatus("Needs you");
			const search = await openSearch();
			await userEvent.type(search, "ask-110");
			await userEvent.click(card("Request 110"));
			await userEvent.keyboard("{Escape}");
			if (clearsFirst) await userEvent.clear(search);
			await userEvent.click(screen.getByRole("button", { name: "Close search" }));

			expect(card("Request 0")).toBeInTheDocument();
			expect(card("Request 110")).toHaveFocus();
			expectInRoom(card("Request 110"));
			expect(card("Request 110")).toHaveAttribute("aria-selected", "false");
			expect(screen.queryByRole("complementary", { name: "Session details" })).not.toBeInTheDocument();
		});

		it("never hands the keyboard to the map that By status hides", async () => {
			resizeTo(640);
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} query="Request" />);

			await chooseGrouping("By status");

			await waitFor(() => expect(document.activeElement).toBe(screen.getAllByRole("listitem")[0]!.querySelector("button")));
		});

		it("leaves focus and pan alone when the menu closes without turning the drawing", async () => {
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseStatus("Needs you");
			const root = screen.getAllByRole("treeitem")[0]!;
			act(() => root.focus());
			panAway();
			const panned = drawnAt(root);

			for (const dismiss of [true, false]) {
				const menu = await openMapMenu(root);
				if (dismiss) await closeMenus();
				else {
					await userEvent.click(within(menu).getByRole("menuitem", { name: /^Layout/ }));
					await userEvent.click(await screen.findByRole("menuitemradio", { name: "Top down" }));
				}
				await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());
				await waitFor(() => expect(root).toHaveFocus());
				expect(drawnAt(root)).toEqual(panned);
			}

			await openSearch();
			await userEvent.click(screen.getByRole("button", { name: "Close search" }));
			expect(root).toHaveFocus();
			expect(drawnAt(root)).toEqual(panned);
		});

		it("keeps the keyboard on a card that is still in sight after a turn", async () => {
			render(<FleetOverview localWorkspaces={fleet("working", 4)} onOpen={vi.fn()} />);
			const root = screen.getAllByRole("treeitem")[0]!;
			act(() => root.focus());

			const menu = await openMapMenu(root);
			await userEvent.click(within(menu).getByRole("menuitem", { name: /^Layout/ }));
			await userEvent.click(await screen.findByRole("menuitemradio", { name: "Left to right" }));

			await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());
			await waitFor(() => expect(root).toHaveFocus());
		});

		it("keeps the card the person was on in view when the layout changes with nothing picked", async () => {
			render(<FleetOverview localWorkspaces={fleet()} onOpen={vi.fn()} />);
			await chooseStatus("Needs you");
			act(() => card("Lead").focus());
			fireEvent.keyDown(card("Lead"), { key: "End" });

			const menu = await openMapMenu(card("Request 119"));
			await userEvent.click(within(menu).getByRole("menuitem", { name: /^Layout/ }));
			await userEvent.click(await screen.findByRole("menuitemradio", { name: "Left to right" }));

			expectInRoom(card("Request 119"));
		});
	});

	describe("narrowing by search and state", () => {
		const titles = () => screen.queryAllByRole("treeitem").map((row) => row.getAttribute("aria-label")!.split(",")[0]);
		const manager = session("manager", "Release manager", "working");
		const blocked = session("blocked", "Answer deploy question", "needs_input", { parentSessionId: manager.id });
		const docs = session("docs", "Write release notes", "idle", { parentSessionId: manager.id, prs: [pr(12, { state: "merged" })] });
		const other = session("other", "Tidy the changelog", "working");
		const fleet = [workspace("alpha", "Alpha", [manager, blocked, docs]), workspace("beta", "Beta", [other])];

		it("keeps the sessions a search matches and the rows that lead to them", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			const search = await openSearch();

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
			const search = await openSearch();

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
			await chooseStatus("Needs you");
			expect(screen.getByRole("treeitem", { name: /^Release manager/ })).toHaveAttribute("aria-selected", "true");

			await userEvent.type(await openSearch(), "tidy");
			expect(panel()).not.toBeInTheDocument();
			await userEvent.clear(screen.getByRole("searchbox", { name: "Search fleet" }));
			await chooseStatus("All");
			expect(screen.getByRole("treeitem", { name: /^Release manager/ })).toHaveAttribute("aria-selected", "true");
			expect(panel()).toBeInTheDocument();
		});

		it("shows one status at a time, counts the whole fleet in Statuses, and combines with a search", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			const whole = ["All4", "Needsyou1", "Readytomerge0", "Inreview0", "Working2", "Idle1"];
			expect(await statusCounts()).toEqual(whole);

			await chooseStatus("Working");
			const statuses = await openSubmenu(/^Statuses/);
			expect(within(statuses).getByRole("menuitemradio", { name: /^Working/ })).toHaveAttribute("aria-checked", "true");
			await closeMenus();
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Beta", "Tidy the changelog"]);

			await userEvent.type(await openSearch(), "tidy");
			expect(titles()).toEqual(["This computer", "Beta", "Tidy the changelog"]);
			// The numbers do not move with what is typed.
			expect(await statusCounts()).toEqual(whole);

			await chooseStatus("Idle");
			expect(screen.queryByRole("tree")).not.toBeInTheDocument();
			expect(screen.getByText("No matches")).toBeInTheDocument();

			await chooseStatus("All");
			expect(titles()).toEqual(["This computer", "Beta", "Tidy the changelog"]);
		});

		it("opens saved folds while narrowed, and brings them back after", async () => {
			render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} />);
			fold(screen.getByRole("treeitem", { name: /^Alpha/ }));
			expect(screen.queryByRole("treeitem", { name: /^Answer deploy question/ })).not.toBeInTheDocument();

			await chooseStatus("Needs you");
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Answer deploy question"]);
			// A fold made while narrowed counts only the matches, not the manager that leads to one, and is not remembered.
			const alpha = fold(screen.getByRole("treeitem", { name: /^Alpha/ }));
			expect(alpha).toHaveTextContent("1 Needs you");
			expect(alpha).not.toHaveTextContent("Working");
			expect(alpha).not.toHaveTextContent("Idle");
			await chooseStatus("Idle");
			expect(titles()).toEqual(["This computer", "Alpha", "Release manager", "Write release notes"]);

			await chooseStatus("All");
			expect(screen.getByRole("treeitem", { name: /^Alpha/ })).toHaveAttribute("aria-expanded", "false");
			expect(titles()).toEqual(["This computer", "Alpha", "Beta", "Tidy the changelog"]);
		});

		it("counts only matches on a folded row, leaving out a parent that only leads to one", async () => {
			const lead = session("lead", "Release manager", "working", { prs: [pr(1)] });
			const idle = session("idle", "Write release notes", "idle", { parentSessionId: lead.id });
			render(<FleetOverview localWorkspaces={[workspace("alpha", "Alpha", [lead, idle])]} onOpen={vi.fn()} />);

			await chooseStatus("Idle");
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
			await chooseStatus("Needs you");
			fold(screen.getByRole("treeitem", { name: /^Alpha/ }));
			expect(screen.queryByRole("treeitem", { name: /^Answer deploy question/ })).not.toBeInTheDocument();

			await chooseStatus("All");
			await chooseStatus("Needs you");
			expect(screen.getByRole("treeitem", { name: /^Alpha/ })).toHaveAttribute("aria-expanded", "true");
			expect(screen.getByRole("treeitem", { name: /^Answer deploy question/ })).toBeInTheDocument();
		});

		it("leaves out machines with nothing to match and narrows a project's own tab", async () => {
			const view = render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} remoteHosts={[host("m4", "M4 Mini", "connected")]} />);
			expect(screen.getByRole("treeitem", { name: /^M4 Mini/ })).toBeInTheDocument();
			await chooseStatus("Idle");
			expect(screen.queryByRole("treeitem", { name: /^M4 Mini/ })).not.toBeInTheDocument();
			view.unmount();

			// A project's tab has no field until a search is made.
			const scope = { projectId: "alpha", machineId: LOCAL_HOST };
			const tab = render(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} query="" scope={scope} />);
			expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
			// Only this project's sessions are counted.
			expect(await statusCounts()).toEqual(["All3", "Needsyou1", "Readytomerge0", "Inreview0", "Working1", "Idle1"]);
			expect(titles()).toHaveLength(4);
			tab.rerender(<FleetOverview localWorkspaces={fleet} onOpen={vi.fn()} query="notes" scope={scope} />);
			expect(titles()).toEqual(["This computer", "Release manager", "Write release notes"]);
			expect(screen.getAllByRole("searchbox")).toHaveLength(1);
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

describe("Fleet map menu", () => {
	beforeEach(() => window.localStorage.clear());

	const activity = (state: "active" | "idle") => ({ activity: { state, lastActivityAt: "2026-11-17T12:00:00Z" } });
	const under = (parentSessionId: string) => ({ parentSessionId });
	const lead = session("store-orchestrator", "Storefront lead", "working", { kind: "orchestrator" });
	const release = session("release", "Checkout release", "working", under(lead.id));
	const reporting = session("reporting", "Receipts & reporting", "working", under(lead.id));
	const tax = session("store-214", "Confirm tax rounding", "needs_input", under(release.id));
	const storefront = workspace("storefront", "Storefront", [
		lead,
		release,
		reporting,
		tax,
		session("store-215", "Review refund policy", "needs_input", under(reporting.id)),
		session("store-216", "Fix checkout timeout", "needs_input", under(release.id)),
		session("store-217", "Rebuild invoice PDF", "working", under(reporting.id)),
		session("store-218", "Check payment retries", "working", under(release.id)),
		session("store-219", "Update receipt copy", "review_pending", under(reporting.id)),
		session("store-220", "Reconcile test orders", "idle", { ...under(release.id), ...activity("idle") }),
		session("store-221", "Add refund metrics", "mergeable", under(reporting.id)),
	]);
	const scope = { projectId: "storefront", machineId: LOCAL_HOST };
	const whole = ["All11", "Needsyou3", "Readytomerge1", "Inreview1", "Working5", "Idle1"];
	const card = (name: string) => screen.getByRole("treeitem", { name: new RegExp(`^${name}`) });
	const results = () => screen.getAllByRole("listitem").map((item) => item.querySelector("button span.font-medium")!.textContent);
	const result = (name: string) => screen.getByRole("button", { name: new RegExp(`^${name}`) });

	it("gives the status list the keyboard back when the entry its menu opened on is not in the chosen team", async () => {
		render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
		const choose = async (menuItem: RegExp, choice: RegExp) => {
			await userEvent.keyboard("{Shift>}{F10}{/Shift}");
			act(() => within(screen.getByRole("menu", { name: "Fleet options" })).getByRole("menuitem", { name: menuItem }).focus());
			await userEvent.keyboard("{ArrowRight}");
			act(() => screen.getByRole("menuitemradio", { name: choice }).focus());
			await userEvent.keyboard("{Enter}");
			await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());
		};
		act(() => card("Checkout release").focus());
		await choose(/^Group sessions/, /^By status/);
		act(() => result("Confirm tax rounding").focus());
		await choose(/^Focus a team/, /^Receipts & reporting/);
		expect(screen.queryByRole("button", { name: /^Confirm tax rounding/ })).not.toBeInTheDocument();
		await waitFor(() => expect(result(results()[0]!)).toHaveFocus());
	});

	it("lists Focus a team before Layout, for the keyboard too, with an icon beside Search fleet", async () => {
		render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
		act(() => card("Checkout release").focus());
		await userEvent.keyboard("{Shift>}{F10}{/Shift}");
		const menu = screen.getByRole("menu", { name: "Fleet options" });
		const search = within(menu).getByRole("menuitem", { name: "Search fleet" });
		expect(search.querySelector("svg[aria-hidden]")).toBeInTheDocument();

		for (const name of [/^Archive session/, /^Search fleet/, /^Statuses/, /^Focus a team/, /^Layout/, /^Group sessions/]) {
			expect(within(menu).getByRole("menuitem", { name })).toHaveFocus();
			await userEvent.keyboard("{ArrowDown}");
		}
	});

	describe("Escape steps back to the whole map", () => {
		const details = () => screen.queryByRole("complementary", { name: "Session details" });
		const filterChip = () => screen.queryByRole("button", { name: "Clear Needs you filter" });
		const teamButton = () => screen.queryByRole("button", { name: "All teams" });
		const press = () => userEvent.keyboard("{Escape}");
		const show = () => render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);

		it.each([
			["the map", "By manager", card],
			["By status", "By status", result],
		] as const)("undoes one thing at a time on %s, and keeps the keyboard on the worker", async (_, grouping, entry) => {
			show();
			if (grouping === "By status") await chooseGrouping(grouping);
			await chooseTeam("Checkout release");
			await chooseStatus("Needs you");
			await userEvent.click(entry("Confirm tax rounding"));
			expect(details()).toBeInTheDocument();

			await press();
			expect(details()).not.toBeInTheDocument();
			expect(filterChip()).toBeInTheDocument();
			expect(entry("Confirm tax rounding")).toHaveFocus();

			await press();
			expect(filterChip()).not.toBeInTheDocument();
			expect(teamButton()).toBeInTheDocument();
			expect(entry("Confirm tax rounding")).toHaveFocus();

			await press();
			expect(teamButton()).not.toBeInTheDocument();
			expect(entry("Review refund policy")).toBeInTheDocument();
			expect(entry("Confirm tax rounding")).toHaveFocus();

			await press();
			expect(entry("Confirm tax rounding")).toHaveFocus();
		});

		it("closes a search before the filter, from the field and from a card", async () => {
			show();
			await chooseStatus("Needs you");
			const field = await openSearch();
			await userEvent.type(field, "tax");
			await press();
			expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
			expect(filterChip()).toBeInTheDocument();

			await userEvent.type(await openSearch(), "tax");
			act(() => card("Confirm tax rounding").focus());
			await press();
			expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
			expect(filterChip()).toBeInTheDocument();
			expect(card("Confirm tax rounding")).toHaveFocus();
			await press();
			expect(filterChip()).not.toBeInTheDocument();
		});

		it("leaves the filter alone while the menu or its submenu closes", async () => {
			show();
			await chooseStatus("Needs you");
			await openMapMenu();
			await press();
			expect(screen.queryByRole("menu")).not.toBeInTheDocument();
			expect(filterChip()).toBeInTheDocument();
			await openSubmenu(/^Statuses/);
			await press();
			expect(screen.queryByRole("menu")).not.toBeInTheDocument();
			expect(filterChip()).toBeInTheDocument();
		});

		it("works from the filter's own button and when nothing matches", async () => {
			render(<FleetOverview localWorkspaces={[{ ...storefront, sessions: storefront.sessions.filter(({ id }) => id !== "store-221") }]} onOpen={vi.fn()} scope={scope} />);
			act(() => card("Rebuild invoice PDF").focus());
			await chooseStatus("Ready to merge");
			act(() => screen.getByRole("button", { name: "View all sessions" }).focus());
			await press();
			expect(card("Rebuild invoice PDF")).toHaveFocus();

			await chooseStatus("Needs you");
			act(() => filterChip()!.focus());
			await press();
			expect(filterChip()).not.toBeInTheDocument();
			expect(card("Rebuild invoice PDF")).toHaveFocus();
		});

		it("clears the filter in one press when it hides the picked session", async () => {
			show();
			await userEvent.click(card("Rebuild invoice PDF"));
			await chooseStatus("Needs you");
			expect(details()).not.toBeInTheDocument();
			act(() => card("Confirm tax rounding").focus());
			await press();
			expect(filterChip()).not.toBeInTheDocument();
			expect(details()).toBeInTheDocument();
		});
	});

	describe("the match count", () => {
		const count = () => screen.queryByText(/^\d+ of \d+ sessions$/, { ignore: "[aria-live]" })?.textContent;
		const announced = () => document.querySelector("[aria-live]")!.textContent;

		it("shows only while a status or search is on, and counts matches without the cards that lead to them", async () => {
			render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
			expect(count()).toBeUndefined();
			await chooseStatus("Needs you");
			expect(count()).toBe("3 of 11 sessions");
			await chooseGrouping("By status");
			expect(count()).toBe("3 of 11 sessions");
			await chooseStatus("All");
			expect(count()).toBeUndefined();

			// Of the team, as the Statuses menu counts it.
			await chooseTeam("Checkout release");
			expect(count()).toBeUndefined();
			await chooseStatus("Needs you");
			expect(count()).toBe("2 of 5 sessions");
			await chooseStatus("All");
			await userEvent.type(await openSearch(), "tax");
			expect(count()).toBe("1 of 5 sessions");
			await userEvent.type(screen.getByRole("searchbox"), " nothing");
			expect(count()).toBe("0 of 5 sessions");
		});

		it("is announced when the filter changes, not when a session does", async () => {
			const { rerender } = render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
			expect(announced()).toBe("");
			await chooseStatus("Needs you");
			expect(announced()).toBe("3 of 11 sessions");

			const answered = storefront.sessions.map((item) => item.id === "store-214" ? { ...item, status: "working" as const } : item);
			rerender(<FleetOverview localWorkspaces={[{ ...storefront, sessions: answered }]} onOpen={vi.fn()} scope={scope} />);
			expect(count()).toBe("2 of 11 sessions");
			expect(announced()).toBe("3 of 11 sessions");

			await chooseStatus("Working");
			expect(announced()).toBe("6 of 11 sessions");
			await chooseStatus("All");
			expect(announced()).toBe("");
		});
	});

	it("Statuses owns every filter even with zero matches", async () => {
		render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
		expect(screen.queryByRole("group", { name: "Show one state" })).not.toBeInTheDocument();
		expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
		const expandedManager = card("Checkout release");

		let rootMenu = await openMapMenu(within(expandedManager).getByRole("button", { name: "Collapse Checkout release" }));
		expect(screen.getByRole("menuitem", { name: /^Statuses/ })).toBeVisible();
		expect(within(rootMenu).getByRole("menuitem", { name: /^Focus a team/ })).toHaveTextContent("All teams");
		expect(within(rootMenu).getByRole("menuitem", { name: /^Group sessions/ })).toHaveTextContent("By manager");
		expect(screen.queryByText("More statuses")).toBeNull();
		expect(within(rootMenu).queryByText("Needs you")).toBeNull();
		expect(within(rootMenu).queryByRole("menuitemradio")).toBeNull();
		await closeMenus();
		expect(screen.queryByRole("menu")).not.toBeInTheDocument();
		expect(expandedManager).toHaveAttribute("aria-expanded", "true");

		act(() => expandedManager.focus());
		await userEvent.keyboard("{Shift>}{F10}{/Shift}");
		rootMenu = screen.getByRole("menu", { name: "Fleet options" });
		await closeMenus();
		expect(expandedManager).toHaveFocus();
		await userEvent.keyboard("{ContextMenu}");
		rootMenu = screen.getByRole("menu", { name: "Fleet options" });
		await closeMenus();

		await openMapMenu(screen.getByRole("tree"));
		await userEvent.click(screen.getByRole("menuitem", { name: /^Statuses/ }));
		const statuses = await screen.findByRole("menu", { name: /^Statuses/ });
		const statusRows = within(statuses).getAllByRole("menuitemradio");
		expect(statusRows.map((row) => row.textContent?.replace(/\s/g, ""))).toEqual(whole);
		expect(statusRows[0]).toHaveAttribute("aria-checked", "true");
		await closeMenus();

		const search = await openSearch();
		expect(search).toHaveFocus();
		expect(screen.getAllByRole("searchbox")).toHaveLength(1);
		await chooseStatus("Needs you");
		await userEvent.click(card("Confirm tax rounding"));
		const details = () => screen.getByRole("group", { name: "Details for Confirm tax rounding" });
		expect(details()).toBeInTheDocument();

		await chooseTeam("Checkout release");
		expect(await statusCounts()).toEqual(["All5", "Needsyou2", "Readytomerge0", "Inreview0", "Working2", "Idle1"]);
		expect(screen.queryByRole("treeitem", { name: /^Review refund policy/ })).not.toBeInTheDocument();
		expect(details()).toBeInTheDocument();

		await chooseStatus("Ready to merge");
		expect(screen.queryByRole("tree")).not.toBeInTheDocument();
		expect(screen.getByText("No sessions here")).toBeInTheDocument();
		expect(await statusCounts()).toEqual(["All5", "Needsyou2", "Readytomerge0", "Inreview0", "Working2", "Idle1"]);
		await userEvent.click(screen.getByRole("button", { name: "Clear Ready to merge filter" }));
		expect(card("Confirm tax rounding")).toHaveAttribute("aria-selected", "true");

		await chooseStatus("Needs you");
		await userEvent.click(screen.getByRole("button", { name: "All teams" }));
		expect(card("Review refund policy")).toBeInTheDocument();
		expect(card("Confirm tax rounding")).toHaveAttribute("aria-selected", "true");
		expect(details()).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Clear Needs you filter" })).toBeInTheDocument();
		await chooseTeam("All teams");
		expect(await statusCounts()).toEqual(whole);
	});

	it("lists matches by state with the real reporting name and keeps the pick across groupings", async () => {
		const onOpen = vi.fn();
		render(<FleetOverview localWorkspaces={[storefront]} onOpen={onOpen} scope={scope} />);
		await userEvent.click(card("Confirm tax rounding"));

		await chooseGrouping("By status");
		expect(screen.queryByRole("tree")).not.toBeInTheDocument();
		expect(screen.getAllByRole("heading").map((heading) => heading.textContent)).toEqual([
			"Needs you · 3", "Ready to merge · 1", "In review · 1", "Working · 5", "Idle · 1",
		]);
		expect(results()).toEqual([
			"Confirm tax rounding", "Fix checkout timeout", "Review refund policy",
			"Add refund metrics",
			"Update receipt copy",
			"Storefront lead", "Checkout release", "Check payment retries", "Receipts & reporting", "Rebuild invoice PDF",
			"Reconcile test orders",
		]);
		expect(result("Confirm tax rounding")).toHaveAccessibleName(/, Reports to Checkout release, /);
		expect(result("Review refund policy")).toHaveAccessibleName(/, Reports to Receipts & reporting, /);
		expect(result("Checkout release")).toHaveAccessibleName(/, Reports to Storefront lead, /);
		expect(result("Storefront lead")).not.toHaveAccessibleName(/Reports to/);
		expect(result("Confirm tax rounding")).toHaveAttribute("aria-pressed", "true");
		expect(screen.getByRole("group", { name: "Details for Confirm tax rounding" })).toBeInTheDocument();

		act(() => result("Confirm tax rounding").focus());
		await userEvent.keyboard("{ArrowDown}");
		expect(result("Fix checkout timeout")).toHaveFocus();
		await userEvent.keyboard("{End}");
		expect(result("Reconcile test orders")).toHaveFocus();
		await userEvent.keyboard("{Home}{Enter}");
		expect(onOpen).toHaveBeenLastCalledWith(expect.objectContaining({ id: "store-214" }), undefined, expect.objectContaining({ targetKey: fleetSessionKey("storefront", LOCAL_HOST, "store-214"), groupBy: "status" }));
		await userEvent.dblClick(result("Review refund policy"));
		expect(onOpen).toHaveBeenLastCalledWith(expect.objectContaining({ id: "store-215" }), undefined, expect.objectContaining({ targetKey: fleetSessionKey("storefront", LOCAL_HOST, "store-215"), groupBy: "status" }));
		await userEvent.keyboard("{Escape}");
		expect(screen.queryByRole("complementary", { name: "Session details" })).not.toBeInTheDocument();

		await userEvent.click(result("Fix checkout timeout"));
		await userEvent.keyboard("{Shift>}{F10}{/Shift}");
		expect(screen.getByRole("menu", { name: "Fleet options" })).toBeInTheDocument();
		await closeMenus();
		expect(result("Fix checkout timeout")).toHaveFocus();

		await chooseGrouping("By manager");
		expect(card("Fix checkout timeout")).toHaveAttribute("aria-selected", "true");

		await chooseTeam("Checkout release");
		await chooseStatus("Needs you");
		await chooseGrouping("By status");
		expect(results()).toEqual(["Confirm tax rounding", "Fix checkout timeout"]);
		expect(result("Confirm tax rounding")).toHaveAccessibleName(/, Reports to Checkout release, /);
		expect(screen.getByRole("heading").textContent).toBe("Needs you · 2");
	});

	describe("the By status cards", () => {
		const facts = (id: string) => {
			const item = storefront.sessions.find((candidate) => candidate.id === id)!;
			const pr = { url: "https://example.test/pr/1", number: 1, state: "open", ci: "failing", review: "none", mergeability: "blocked", reviewComments: false, updatedAt: item.updatedAt } as const;
			return { ...item, prs: [pr] };
		};

		it("says who a session reports to, and its status only where the icon and heading do not", async () => {
			const sessions = storefront.sessions.map((item): WorkspaceSession => {
				switch (item.id) {
					case "store-216": return { ...facts(item.id), status: "ci_failed", displayStatus: "CI failing" };
					case "store-215": return { ...facts(item.id), status: "changes_requested", displayStatus: "Merge conflicts" };
					case "store-218": return { ...facts(item.id), displayStatus: "Fixing CI failures", ...activity("active") };
					default: return item;
				}
			});
			render(<FleetOverview localWorkspaces={[{ ...storefront, sessions }]} onOpen={vi.fn()} scope={scope} />);
			await chooseGrouping("By status");
			const text = (name: string) => result(name).textContent;

			expect(text("Confirm tax rounding")).toBe("Confirm tax roundingCheckout release");
			expect(text("Fix checkout timeout")).toBe("Fix checkout timeoutCheckout release · CI failing");
			expect(text("Review refund policy")).toBe("Review refund policyReceipts & reporting · Merge conflicts · Checks failing");
			expect(text("Check payment retries")).toBe("Check payment retriesCheckout release · Fixing CI failures");
			expect(text("Add refund metrics")).toBe("Add refund metricsReceipts & reporting");
			expect(text("Storefront lead")).toBe("Storefront leadOrchestrator");
			expect(text("Reconcile test orders")).toBe("Reconcile test ordersCheckout release");
			// What the card leaves out is still spoken.
			expect(result("Confirm tax rounding")).toHaveAccessibleName("Confirm tax rounding, Reports to Checkout release, Input needed");
			expect(result("Fix checkout timeout")).toHaveAccessibleName("Fix checkout timeout, Reports to Checkout release, CI failing, Checks failing");
			for (const [name, icon] of [
				["Confirm tax rounding", "circle-help"],
				["Fix checkout timeout", "circle-alert"],
				["Add refund metrics", "git-pull-request"],
				["Update receipt copy", "clock"],
				["Check payment retries", "activity"],
				["Reconcile test orders", "circle"],
			]) {
				const icons = [...result(name!).querySelectorAll("svg[aria-hidden]")].map((svg) => svg.classList.value);
				expect(icons, name).toEqual([expect.stringMatching(new RegExp(`\\bicon-${icon}( |$)`)), expect.stringContaining("icon-chevron-right")]);
			}
		});

		it("opens the session of the first click when the second one lands elsewhere, and presses nothing there", async () => {
			const onOpen = vi.fn();
			render(<FleetOverview localWorkspaces={[storefront]} onOpen={onOpen} scope={scope} />);
			await chooseGrouping("By status");
			const twice = (first: HTMLElement, second: () => HTMLElement) => {
				fireEvent.click(first, { detail: 1 });
				fireEvent.click(second(), { detail: 2 });
				fireEvent.doubleClick(second(), { detail: 2 });
			};
			const openedIds = () => onOpen.mock.calls.map(([opened]) => (opened as WorkspaceSession).id);
			const details = () => screen.getByRole("complementary", { name: "Session details" });

			twice(result("Fix checkout timeout"), () => result("Review refund policy"));
			expect(openedIds()).toEqual(["store-216"]);
			expect(result("Fix checkout timeout")).toHaveAttribute("aria-pressed", "true");
			// The first click may also be the one that closes the details.
			twice(result("Fix checkout timeout"), () => result("Review refund policy"));
			expect(openedIds()).toEqual(["store-216", "store-216"]);
			expect(screen.queryByRole("complementary", { name: "Session details" })).not.toBeInTheDocument();
			const next = () => within(details()).getByRole("button", { name: "Next result" });
			twice(result("Confirm tax rounding"), next);
			expect(openedIds()).toEqual(["store-216", "store-216", "store-214"]);
			expect(result("Confirm tax rounding")).toHaveAttribute("aria-pressed", "true");

			// Not a session's click first: nothing opens, and both clicks count.
			twice(next(), () => result("Review refund policy"));
			expect(openedIds()).toHaveLength(3);
			expect(result("Review refund policy")).toHaveAttribute("aria-pressed", "true");
			// Far from the first click it is a click of its own, as at the end of a drag.
			fireEvent.click(result("Fix checkout timeout"), { detail: 1, clientX: 10, clientY: 10 });
			fireEvent.doubleClick(result("Review refund policy"), { detail: 2, clientX: 90, clientY: 10 });
			expect(openedIds()).toHaveLength(3);
		});

		it("names the project of a session that reports to nobody, and the machine it is on, across the whole fleet", async () => {
			const away = session("away", "Remote lead", "working", { hostId: "build-box", kind: "orchestrator" });
			const fleet = (status: RemoteHost["status"]) => (
				<FleetOverview
					localWorkspaces={[storefront]}
					onOpen={vi.fn()}
					remoteHosts={[host("build-box", "Build box", status)]}
					remoteWorkspaces={[workspace("bakery", "Bakery", [away], { hostId: "build-box" })]}
				/>
			);
			const { rerender } = render(fleet("connected"));
			await chooseGrouping("By status");
			expect(result("Storefront lead").textContent).toBe("Storefront leadOrchestrator · Storefront");
			expect(result("Confirm tax rounding").textContent).toBe("Confirm tax roundingCheckout release");
			expect(result("Remote lead").textContent).toBe("Remote leadOrchestrator · BakeryBuild box");
			rerender(fleet("offline"));
			expect(screen.getByText("Build box · Offline")).toBeVisible();
			expect(result("Remote lead")).toHaveAccessibleName("Remote lead, Orchestrator, Working, Bakery, Build box, Offline");
		});

		it("moves along a row with Left and Right, and to the card above or below with Up and Down", async () => {
			render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
			await chooseGrouping("By status");
			// As drawn four across: a row for each state, and a second one under Working.
			const rows = [["Confirm tax rounding", "Fix checkout timeout", "Review refund policy"], ["Add refund metrics"], ["Update receipt copy"], ["Storefront lead", "Checkout release", "Check payment retries", "Receipts & reporting"], ["Rebuild invoice PDF"], ["Reconcile test orders"]];
			rows.forEach((row, top) => row.forEach((name, left) => {
				result(name).getBoundingClientRect = () => new DOMRect(left * 250, top * 70, 240, 58);
			}));
			act(() => result("Confirm tax rounding").focus());
			for (const [key, name] of [
				["ArrowRight", "Fix checkout timeout"],
				["ArrowRight", "Review refund policy"],
				["ArrowDown", "Add refund metrics"],
				["ArrowLeft", "Review refund policy"],
				["ArrowLeft", "Fix checkout timeout"],
				["End", "Reconcile test orders"],
				["ArrowUp", "Rebuild invoice PDF"],
				["ArrowUp", "Storefront lead"],
				["ArrowRight", "Checkout release"],
				["ArrowRight", "Check payment retries"],
				["ArrowDown", "Rebuild invoice PDF"],
				["Home", "Confirm tax rounding"],
				["ArrowUp", "Confirm tax rounding"],
			] as const) {
				await userEvent.keyboard(`{${key}}`);
				expect(result(name), key).toHaveFocus();
			}
		});
	});

	it("moves focus to the view drawn when the grouping changes or the picked session is not listed", async () => {
		render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
		const regroup = async (target: HTMLElement, name: string) => {
			act(() => target.focus());
			await openMapMenu(target);
			await userEvent.click(screen.getByRole("menuitem", { name: /^Group sessions/ }));
			await userEvent.click(await screen.findByRole("menuitemradio", { name }));
		};
		await regroup(card("Confirm tax rounding"), "By status");
		await waitFor(() => expect(result("Confirm tax rounding")).toHaveFocus());
		await regroup(result("Confirm tax rounding"), "By manager");
		await waitFor(() => expect(screen.getByRole("tree").contains(document.activeElement)).toBe(true));

		// Picked on the map, then left out of the list by a filter that keeps it only as context.
		await userEvent.click(card("Checkout release"));
		await chooseStatus("Needs you");
		await chooseGrouping("By status");
		// The panel's own header button, the first of the two close controls.
		await userEvent.click(screen.getAllByRole("button", { name: "Close details" })[0]!);
		expect(result("Confirm tax rounding")).toHaveFocus();
	});

	it("keeps host-first order and machine-qualified teams on the whole-fleet route", async () => {
		const onOpen = vi.fn();
		const team = (hostId: string | undefined) => [
			session("boss", "Release manager", "working", { hostId }),
			session("same", "Fix cache", "needs_input", { hostId, parentSessionId: "boss" }),
		];
		render(
			<FleetOverview
				localWorkspaces={[workspace("project", "Alpha", team(undefined))]}
				onOpen={onOpen}
				remoteHosts={[host("build-box", "Build box", "offline")]}
				remoteWorkspaces={[workspace("project", "Alpha", team("build-box"), { hostId: "build-box" })]}
			/>,
		);

		await chooseGrouping("By status");
		expect(results()).toEqual(["Fix cache", "Fix cache", "Release manager", "Release manager"]);
		const [local, remote] = screen.getAllByRole("button", { name: /^Fix cache/ });
		expect(local).not.toHaveTextContent("Build box");
		expect(remote).toHaveTextContent("Build box");
		expect(remote).toHaveTextContent("Offline");
		await userEvent.dblClick(remote!);
		expect(onOpen).toHaveBeenLastCalledWith(expect.objectContaining({ id: "same" }), "build-box", expect.objectContaining({ targetKey: expect.stringMatching(/"build-box","same"\]$/) }));

		const teams = await openSubmenu(/^Focus a team/);
		expect(within(teams).getAllByRole("menuitemradio").map((row) => row.textContent)).toEqual([
			"All teams",
			"Release managerAlpha · This computer",
			"Release managerAlpha · Build box",
		]);
		await userEvent.click(within(teams).getByRole("menuitemradio", { name: /Build box$/ }));
		expect(results()).toEqual(["Fix cache", "Release manager"]);
		expect(screen.getByRole("button", { name: /^Fix cache/ })).toHaveTextContent("Build box");
	});

	it("searches inside the focused team and keeps a manager out of the count when it only leads", async () => {
		render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
		await chooseTeam("Checkout release");
		await userEvent.type(await openSearch(), "refund");
		expect(screen.getByText("No matches")).toBeInTheDocument();

		await userEvent.click(screen.getByRole("button", { name: "Clear search" }));
		expect(card("Checkout release")).toBeInTheDocument();
		await chooseStatus("Needs you");
		const manager = fold(card("Checkout release"));
		expect(manager).toHaveTextContent("2 Needs you");
		// Its own caption says Working; its roll-up must not count itself, a lead-in.
		expect(manager).not.toHaveTextContent(/\d Working/);
		await chooseGrouping("By status");
		expect(results()).toEqual(["Confirm tax rounding", "Fix checkout timeout"]);
	});

	it("closes search on Escape and offers to view all sessions when a status matches nothing", async () => {
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [session("w", "Busy worker")])]} onOpen={vi.fn()} />);
		await userEvent.type(await openSearch(), "nothing");
		expect(screen.getByText("No matches")).toBeInTheDocument();
		await userEvent.keyboard("{Escape}");
		expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: /^Busy worker/ })).toBeInTheDocument();
		expect(screen.getByRole("treeitem", { name: /^This computer/ })).toHaveFocus();

		await openSearch();
		await userEvent.click(screen.getByRole("button", { name: "Close search" }));
		expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();

		await chooseStatus("Idle");
		const viewAll = screen.getByRole("button", { name: "View all sessions" });
		act(() => viewAll.focus());
		await userEvent.keyboard("{Shift>}{F10}{/Shift}");
		expect(screen.getByRole("menu", { name: "Fleet options" })).toBeInTheDocument();
		await closeMenus();
		await userEvent.click(viewAll);
		expect(screen.getByRole("treeitem", { name: /^Busy worker/ })).toBeInTheDocument();
	});

	it.each([
		["Clear Working filter", () => chooseStatus("Working"), false],
		["Clear Working filter", () => chooseStatus("Working"), true],
		["All teams", () => chooseTeam("Receipts & reporting"), false],
		["View all sessions", () => chooseStatus("Ready to merge"), false],
		["View all sessions", () => chooseStatus("Ready to merge"), true],
	])("hands the keyboard from %s back to the worker it was on", async (button, narrow, picked) => {
		// Without its one ready session, Ready to merge puts Fleet in its empty state.
		render(<FleetOverview localWorkspaces={[{ ...storefront, sessions: storefront.sessions.filter(({ id }) => id !== "store-221") }]} onOpen={vi.fn()} scope={scope} />);
		if (picked) await userEvent.click(card("Rebuild invoice PDF"));
		else act(() => card("Rebuild invoice PDF").focus());
		await narrow();
		act(() => screen.getByRole("button", { name: button }).focus());
		await userEvent.keyboard("{Enter}");

		expect(screen.queryByRole("button", { name: button })).not.toBeInTheDocument();
		expect(card("Rebuild invoice PDF")).toHaveFocus();
		expect(card("Rebuild invoice PDF")).toHaveAttribute("aria-selected", String(picked));
		await userEvent.keyboard("{Shift>}{F10}{/Shift}");
		expect(screen.getByRole("menu", { name: "Fleet options" })).toBeInTheDocument();
	});

	it("hands the keyboard from a cleared filter to the fold or stack that holds the worker, and opens neither", async () => {
		// Five working under one manager make a stack; the waiting ones would push it past its default fold.
		const crowd = Array.from({ length: 4 }, (_, index) => session(`crowd-${index}`, `Crowd ${index}`, "working", under("release")));
		render(<FleetOverview localWorkspaces={[{ ...storefront, sessions: [...storefront.sessions.filter(({ status }) => status !== "needs_input"), ...workspace("storefront", "Storefront", crowd).sessions] }]} onOpen={vi.fn()} scope={scope} />);
		fold(card("Receipts & reporting"));
		await chooseStatus("Working");
		for (const [worker, holder] of [["Rebuild invoice PDF", "Receipts & reporting"], ["Crowd 3", "5 Working"]] as const) {
			if (!screen.queryByRole("button", { name: "Clear Working filter" })) await chooseStatus("Working");
			act(() => card(worker).focus());
			await userEvent.click(screen.getByRole("button", { name: "Clear Working filter" }));
			expect(card(holder)).toHaveFocus();
			expect(card(holder)).toHaveAttribute("aria-expanded", "false");
		}
	});

	it("hands the keyboard from a cleared filter to the same entry of the status list", async () => {
		render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
		await chooseGrouping("By status");
		await chooseStatus("Working");
		act(() => result("Rebuild invoice PDF").focus());
		await userEvent.click(screen.getByRole("button", { name: "Clear Working filter" }));
		expect(results()).toHaveLength(11);
		expect(result("Rebuild invoice PDF")).toHaveFocus();
	});

	it("says why a view is empty, for the whole fleet and for the focused team", async () => {
		const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
		const under = (parentSessionId: string) => ({ parentSessionId });
		render(
			<FleetOverview
				localWorkspaces={[workspace("project", "Project", [
					lead,
					session("alpha", "Alpha manager", "working", under("lead")),
					session("a1", "Alpha worker", "working", under("alpha")),
					session("beta", "Beta manager", "working", under("lead")),
					session("b1", "Beta worker", "needs_input", under("beta")),
				])]}
				onOpen={vi.fn()}
			/>,
		);
		const heading = (name: string) => screen.getByRole("heading", { name });

		await chooseTeam("Alpha manager");
		await chooseStatus("Needs you");
		expect(heading("Nothing needs you in this team")).toBeInTheDocument();
		expect(screen.getByText("2 sessions are working. You can leave Fleet open or check progress.")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "View all sessions" }));
		expect(screen.getByRole("treeitem", { name: /^Alpha worker/ })).toBeInTheDocument();
		expect(screen.queryByRole("treeitem", { name: /^Beta worker/ })).not.toBeInTheDocument();

		await chooseStatus("Ready to merge");
		expect(heading("No sessions here")).toBeInTheDocument();
		expect(screen.getByText("This filter has no current matches.")).toBeInTheDocument();

		// Typed words may be what hides them, so the search message wins over the filter's.
		await chooseStatus("Needs you");
		await userEvent.type(await openSearch(), "zzz");
		expect(heading("No matches")).toBeInTheDocument();
		expect(screen.getByText("Try a different name, session ID, branch or pull request.")).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "View all sessions" })).not.toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Clear search" }));
		expect(screen.getByRole("searchbox", { name: "Search fleet" })).toHaveFocus();
		expect(heading("Nothing needs you in this team")).toBeInTheDocument();
	});

	it("leaves the team out of the empty message for the whole fleet, and counts one session as one", async () => {
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [session("w", "Busy worker")])]} onOpen={vi.fn()} />);
		await chooseStatus("Needs you");
		expect(screen.getByRole("heading", { name: "Nothing needs you" })).toBeInTheDocument();
		expect(screen.getByText("1 session is working. You can leave Fleet open or check progress.")).toBeInTheDocument();
	});

	describe("Needs you while a machine is not fully read", () => {
		const busy = workspace("store", "Store", [
			session("lead", "Storefront lead", "working", { kind: "orchestrator" }),
			session("release", "Checkout release", "working", { parentSessionId: "lead" }),
			session("local-worker", "Local worker", "working", { parentSessionId: "release" }),
			session("reporting", "Receipts", "working", { parentSessionId: "lead" }),
			session("receipts-worker", "Receipts worker", "working", { parentSessionId: "reporting" }),
		]);
		const other = workspace("docs", "Docs", [session("docs-worker", "Docs worker")]);
		const saved = (overrides: Partial<WorkspaceSession> = {}) =>
			workspace("store", "Store", [session("cached", "Private cached worker", "working", { hostId: "old-mac", ...overrides })], { hostId: "old-mac" });
		const inRelease = saved({ parentHostId: "h_local", parentSessionId: "release" });
		const connected = [host("old-mac", "Old Mac", "connected")];
		const offline = [host("old-mac", "Old Mac", "offline")];
		const refused = [{ ...host("old-mac", "Old Mac", "offline"), failureReason: "unauthorized" as const }];
		const read = { remoteFailedHostIds: [], remoteLoadedProjectHostIds: ["old-mac"], remoteLoadedSessionHostIds: ["old-mac"] };
		const view = (props: Partial<Parameters<typeof FleetOverview>[0]>) =>
			<FleetOverview localHostId="h_local" localWorkspaces={[busy, other]} onOpen={vi.fn()} remoteHosts={connected} {...read} {...props} />;
		const store = { projectId: "store", machineId: LOCAL_HOST };
		const clear = () => screen.queryByRole("heading", { name: /^Nothing needs you/ });
		const expectWarning = (warning: string) => {
			expect(screen.getByRole("heading", { name: "No sessions here" })).toBeInTheDocument();
			expect(screen.getByText(warning)).toBeInTheDocument();
			expect(clear()).not.toBeInTheDocument();
			expect(screen.queryByText(/working|Private cached worker/)).not.toBeInTheDocument();
		};
		const stale = "Old Mac · Could not refresh sessions. Showing the last snapshot.";
		const notLoaded = "Old Mac · Could not load sessions.";
		const projectOnly = workspace("store", "Store", [], { hostId: "old-mac" });

		it.each<[string, string, Partial<Parameters<typeof FleetOverview>[0]>]>([
			["offline and never read", "Old Mac · Offline", { remoteHosts: offline }],
			["offline with cached work", "Old Mac · Offline", { remoteHosts: offline, remoteWorkspaces: [saved()] }],
			["connecting", "Old Mac · Checking…", { remoteHosts: [host("old-mac", "Old Mac", "connecting")] }],
			["waiting for its first projects", "Old Mac · Checking…", { remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [] }],
			["waiting for its first sessions", "Old Mac · Checking…", { remoteLoadedSessionHostIds: [], remoteWorkspaces: [workspace("store", "Store", [], { hostId: "old-mac" })] }],
			["failing and never read", notLoaded, { remoteFailedHostIds: ["old-mac"], remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [] }],
			["failing with only its projects read", notLoaded, { remoteFailedHostIds: ["old-mac"], remoteLoadedSessionHostIds: [], remoteWorkspaces: [projectOnly] }],
			["failing after it was read and empty", stale, { remoteFailedHostIds: ["old-mac"] }],
			["failing after its sessions were read beside saved projects", stale, { remoteFailedHostIds: ["old-mac"], remoteLoadedProjectHostIds: [], remoteWorkspaces: [projectOnly] }],
			["failing with cached work", stale, { remoteFailedHostIds: ["old-mac"], remoteWorkspaces: [saved()] }],
			["failing since it reconnected, with cached work", stale, { remoteFailedHostIds: ["old-mac"], remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [], remoteWorkspaces: [saved()] }],
			["refusing access", "Old Mac · Access rejected", { remoteHosts: refused, remoteWorkspaces: [saved({ status: "needs_input" })] }],
		])("names a machine that is %s, in both groupings, until it is read", async (_, warning, unread) => {
			const { rerender } = render(view(unread));
			await chooseStatus("Needs you");
			expectWarning(warning);
			await chooseGrouping("By status");
			expectWarning(warning);

			rerender(view({ remoteWorkspaces: [saved()] }));
			expect(screen.getByRole("heading", { name: "Nothing needs you" })).toBeInTheDocument();
			expect(screen.getByText(/^7 sessions are working\./)).toBeInTheDocument();

			rerender(view(unread));
			await userEvent.click(screen.getByRole("button", { name: "View all sessions" }));
			expect(screen.getByRole("button", { name: /^Local worker/ })).toBeInTheDocument();
		});

		it("names this computer until its own list has loaded", async () => {
			const { rerender } = render(view({ localWorkspaces: [], localWorkspacesLoaded: false }));
			await chooseStatus("Needs you");
			expectWarning("This computer · Checking…");
			rerender(view({}));
			expect(clear()).toBeInTheDocument();
		});

		it("names every such machine in saved order, and lists a cached waiting worker instead once there is one", async () => {
			const remoteHosts = [...offline, host("den", "Den Mac", "connecting"), host("build-box", "Build Mac", "connected")];
			const ready = { remoteHosts, remoteLoadedProjectHostIds: ["build-box"], remoteLoadedSessionHostIds: ["build-box"] };
			const { rerender } = render(view(ready));
			await chooseStatus("Needs you");
			expect(screen.getAllByText(/ · (Offline|Checking…)$/).map((line) => line.textContent)).toEqual(["Old Mac · Offline", "Den Mac · Checking…"]);
			expect(screen.queryByText(/Build Mac/)).not.toBeInTheDocument();

			rerender(view({ ...ready, remoteWorkspaces: [saved({ status: "needs_input" })] }));
			expect(screen.getByRole("treeitem", { name: /^Old Mac, Offline/ })).toBeInTheDocument();
			expect(screen.getByRole("treeitem", { name: /^Private cached worker/ })).toBeInTheDocument();
		});

		it("keeps an ordinary search and other statuses as they are", async () => {
			render(view({ remoteHosts: offline }));
			await chooseStatus("Ready to merge");
			expect(screen.getByText("This filter has no current matches.")).toBeInTheDocument();
			await chooseStatus("Needs you");
			await userEvent.type(await openSearch(), "zzz");
			expect(screen.getByRole("heading", { name: "No matches" })).toBeInTheDocument();
			expect(screen.queryByText(/Old Mac/)).not.toBeInTheDocument();
		});

		it("on a project's own tab names only a machine that holds its work", async () => {
			const { rerender } = render(view({ remoteHosts: offline, remoteWorkspaces: [saved()], scope: store }));
			await chooseStatus("Needs you");
			expect(clear()).toBeInTheDocument();
			rerender(view({ remoteHosts: offline, scope: store }));
			expect(clear()).toBeInTheDocument();
			rerender(view({ remoteHosts: offline, remoteWorkspaces: [saved({ isTerminated: true, parentHostId: "h_local", parentSessionId: "release" })], scope: store }));
			expect(clear()).toBeInTheDocument();

			rerender(view({ remoteHosts: offline, remoteWorkspaces: [inRelease], scope: store }));
			expectWarning("Old Mac · Offline");
			rerender(view({ remoteHosts: refused, remoteWorkspaces: [inRelease], scope: store }));
			expectWarning("Old Mac · Access rejected");
			rerender(view({ remoteHosts: offline, remoteWorkspaces: [inRelease], scope: { ...store, projectId: "docs" } }));
			expect(clear()).toBeInTheDocument();
			rerender(view({ remoteHosts: offline, remoteWorkspaces: [saved()], scope: { projectId: "store", machineId: "old-mac" } }));
			expectWarning("Old Mac · Offline");
		});

		it("on a project's own tab names a machine that refused access and lost what was saved from it", async () => {
			const { rerender } = render(view({ remoteWorkspaces: [inRelease], scope: store }));
			await chooseStatus("Needs you");
			expect(clear()).toBeInTheDocument();
			rerender(view({ remoteHosts: refused, scope: store }));
			expectWarning("Old Mac · Access rejected");
			await chooseTeam("Receipts");
			expectWarning("Old Mac · Access rejected");
		});

		it("on a project's own tab keeps naming a machine that refused access until it has been read again", async () => {
			const connecting = [host("old-mac", "Old Mac", "connecting")];
			const unread = { remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [] };
			const { rerender } = render(view({ remoteHosts: refused, ...unread, scope: store }));
			await chooseStatus("Needs you");
			expectWarning("Old Mac · Access rejected");

			rerender(view({ remoteHosts: connecting, ...unread, scope: store }));
			expectWarning("Old Mac · Checking…");
			rerender(view({ remoteHosts: offline, ...unread, scope: store }));
			expectWarning("Old Mac · Offline");
			rerender(view({ ...unread, scope: store }));
			expectWarning("Old Mac · Checking…");
			rerender(view({ ...unread, remoteFailedHostIds: ["old-mac"], scope: store }));
			expectWarning(notLoaded);
			rerender(view({ ...unread, remoteLoadedProjectHostIds: ["old-mac"], scope: store }));
			expectWarning("Old Mac · Checking…");

			rerender(view({ scope: store }));
			expect(clear()).toBeInTheDocument();
			rerender(view({ remoteHosts: connecting, ...unread, scope: store }));
			expect(clear()).toBeInTheDocument();
		});

		it.each<[string, string, Partial<Parameters<typeof FleetOverview>[0]>]>([
			["is still being read", "Checking…", {}],
			["could not be read", "Could not load saved hosts.", { remoteHostsFailed: true }],
		])("gives no all-clear, on the page or a project's tab, while the list of saved machines %s", async (_, warning, unread) => {
			const { rerender } = render(view({ remoteHosts: [], remoteHostsLoaded: false, ...unread }));
			await chooseStatus("Needs you");
			expectWarning(warning);
			rerender(view({ remoteHosts: [], remoteHostsLoaded: false, ...unread, scope: store }));
			expectWarning(warning);
			rerender(view({ remoteHosts: [] }));
			expect(clear()).toBeInTheDocument();
		});

		it.each<[string, Partial<Parameters<typeof FleetOverview>[0]>]>([
			["its board cannot refresh it", { remoteProjectFailed: true }],
			["only the shell's lists fail", { remoteFailedHostIds: ["old-mac"] }],
		])("on a remote project's own tab keeps speaking of the board's snapshot when %s", async (_, failure) => {
			render(view({ remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [], remoteWorkspaces: [projectOnly], scope: { projectId: "store", machineId: "old-mac" }, ...failure }));
			await chooseStatus("Needs you");
			expectWarning(stale);
		});

		it("in a focused team names a machine that holds its work or was never read", async () => {
			const { rerender } = render(view({ remoteHosts: offline, remoteWorkspaces: [inRelease] }));
			await chooseTeam("Checkout release");
			await chooseStatus("Needs you");
			expectWarning("Old Mac · Offline");
			await chooseTeam("Receipts");
			expect(screen.getByRole("heading", { name: "Nothing needs you in this team" })).toBeInTheDocument();
			rerender(view({ remoteHosts: offline }));
			expectWarning("Old Mac · Offline");
			rerender(view({}));
			expect(screen.getByRole("heading", { name: "Nothing needs you in this team" })).toBeInTheDocument();
		});
	});

	it("names this computer's failed refresh only for a remote project or team that holds its work", async () => {
		const onOldMac = (id: string, title: string, overrides: Partial<WorkspaceSession> = {}) => session(id, title, "working", { hostId: "old-mac", ...overrides });
		const remote = workspace("docs", "Docs", [
			onOldMac("lead", "Docs lead", { kind: "orchestrator" }),
			onOldMac("guides", "Guides", { parentSessionId: "lead" }),
			onOldMac("guides-worker", "Guides worker", { parentSessionId: "guides" }),
		], { hostId: "old-mac" });
		const view = (local: WorkspaceSession, scope?: { projectId: string; machineId: string }) =>
			<FleetOverview localHostId="h_local" localWorkspaces={[workspace("store", "Store", [local])]} localWorkspacesFailed onOpen={vi.fn()} remoteHosts={[host("old-mac", "Old Mac", "connected")]} remoteWorkspaces={[remote]} scope={scope} />;
		const unrelated = session("local-worker", "Local worker");
		const inGuides = session("local-worker", "Local worker", "working", { parentHostId: "old-mac", parentSessionId: "guides" });
		const warning = "This computer · Could not refresh sessions. Showing the last snapshot.";
		const { rerender } = render(view(unrelated));
		await chooseStatus("Needs you");
		expect(screen.getByText(warning)).toBeInTheDocument();

		await chooseTeam("Guides");
		expect(screen.getByRole("heading", { name: "Nothing needs you in this team" })).toBeInTheDocument();
		rerender(view(inGuides));
		expect(screen.getByText(warning)).toBeInTheDocument();

		await userEvent.click(screen.getByRole("button", { name: "All teams" }));
		const docs = { projectId: "docs", machineId: "old-mac" };
		rerender(view(inGuides, docs));
		expect(screen.getByText(warning)).toBeInTheDocument();
		rerender(view(unrelated, docs));
		expect(screen.getByRole("heading", { name: "Nothing needs you" })).toBeInTheDocument();
	});

	it("offers a way out of a team whose every session is archived and hidden", async () => {
		const gone = { isTerminated: true };
		render(
			<FleetOverview
				localWorkspaces={[workspace("project", "Project", [
					session("boss", "Old manager", "terminated", gone),
					session("old", "Old worker", "terminated", { ...gone, parentSessionId: "boss" }),
					session("other", "Other work"),
				])]}
				onOpen={vi.fn()}
			/>,
		);
		await showArchived();
		await chooseTeam("Old manager");
		await showArchived();
		expect(screen.getByRole("heading", { name: "No sessions here" })).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "View all sessions" }));
		expect(screen.getByRole("treeitem", { name: /^Other work/ })).toBeInTheDocument();
	});

	it("keeps a focused team through a filter or fold and drops it once the manager is gone", async () => {
		const fleet = (sessions: WorkspaceSession[]) => [workspace("project", "Project", sessions)];
		const boss = session("boss", "Release manager", "working");
		const worker = session("worker", "Team worker", "working", { parentSessionId: "boss" });
		const other = session("other", "Other work", "working");
		const view = render(<FleetOverview localWorkspaces={fleet([boss, worker, other])} onOpen={vi.fn()} />);

		await chooseTeam("Release manager");
		expect(screen.queryByRole("treeitem", { name: /^Other work/ })).not.toBeInTheDocument();
		fold(screen.getByRole("treeitem", { name: /^Release manager/ }));
		await chooseStatus("Idle");
		await chooseStatus("All");
		expect(screen.getByRole("treeitem", { name: /^Release manager/ })).toHaveAttribute("aria-expanded", "true");
		expect(screen.queryByRole("treeitem", { name: /^Other work/ })).not.toBeInTheDocument();

		view.rerender(<FleetOverview localWorkspaces={fleet([other])} onOpen={vi.fn()} />);
		expect(screen.getByRole("treeitem", { name: /^Other work/ })).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "All teams" })).not.toBeInTheDocument();
		view.rerender(<FleetOverview localWorkspaces={fleet([boss, worker, other])} onOpen={vi.fn()} />);
		expect(screen.getByRole("treeitem", { name: /^Other work/ })).toBeInTheDocument();
	});

	it("keeps the Done filter in Statuses when archived work is shown", async () => {
		const gone = session("gone", "Archived worker", "terminated", { isTerminated: true });
		render(<FleetOverview localWorkspaces={[workspace("project", "Project", [gone])]} onOpen={vi.fn()} />);
		expect(screen.getByText("No sessions to display.")).toBeInTheDocument();
		expect(await statusCounts()).toEqual(["All0", "Needsyou0", "Readytomerge0", "Inreview0", "Working0", "Idle0"]);
		await showArchived();
		expect(screen.getByRole("treeitem", { name: /^Archived worker/ })).toBeInTheDocument();
		expect(await statusCounts()).toEqual(["All1", "Needsyou0", "Readytomerge0", "Inreview0", "Working0", "Idle0", "Terminated1"]);
		await chooseStatus("Terminated");
		expect(screen.getByRole("treeitem", { name: /^Archived worker/ })).toBeInTheDocument();
	});

	describe("moving between results from the details", () => {
		beforeEach(() => {
			realDetails.shown = true;
			daemonRead.mockReset();
		});
		afterEach(() => {
			realDetails.shown = false;
		});

		const panel = () => screen.queryByRole("complementary", { name: "Session details" });
		const next = () => screen.getByRole("button", { name: "Next result" });
		const previous = () => screen.getByRole("button", { name: "Previous result" });
		const title = () => within(panel()!).getByRole("heading", { level: 2 });
		const position = () => within(panel()!).queryByText(/^\d+ of \d+$/)?.textContent;

		it("steps through the matches in team order, skipping the managers that only lead to them", async () => {
			render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
			await chooseStatus("Needs you");
			await userEvent.click(card("Confirm tax rounding"));
			expect(position()).toBe("1 of 3");
			expect(previous()).toBeDisabled();

			await userEvent.click(next());
			expect(card("Fix checkout timeout")).toHaveAttribute("aria-selected", "true");
			expect(position()).toBe("2 of 3");
			expect(next()).toHaveFocus();
			await userEvent.keyboard("{Enter}");
			expect(card("Review refund policy")).toHaveAttribute("aria-selected", "true");
			expect(position()).toBe("3 of 3");
			expect(next()).toBeDisabled();
			expect(title()).toHaveFocus();
			expect(title()).toHaveTextContent("Review refund policy");
			await userEvent.click(previous());
			expect(position()).toBe("2 of 3");

			await userEvent.click(card("Checkout release"));
			expect(position()).toBeUndefined();
			expect(screen.queryByRole("button", { name: /^(Next|Previous) result$/ })).not.toBeInTheDocument();
		});

		it("focuses the worker's team, steps inside it, and keeps the filter across All teams", async () => {
			render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
			await chooseStatus("Needs you");
			await userEvent.click(card("Confirm tax rounding"));
			await userEvent.click(screen.getByRole("button", { name: "Focus team" }));

			expect(screen.queryByRole("treeitem", { name: /^Review refund policy/ })).not.toBeInTheDocument();
			expect(card("Confirm tax rounding")).toHaveAttribute("aria-selected", "true");
			expect(screen.queryByRole("button", { name: "Focus team" })).not.toBeInTheDocument();
			expect(title()).toHaveFocus();
			expect(position()).toBe("1 of 2");
			await userEvent.click(next());
			expect(position()).toBe("2 of 2");
			expect(next()).toBeDisabled();

			await userEvent.click(screen.getByRole("button", { name: "All teams" }));
			expect(screen.getByRole("button", { name: "Clear Needs you filter" })).toBeInTheDocument();
			expect(position()).toBe("2 of 3");
			await userEvent.click(next());
			expect(card("Review refund policy")).toHaveAttribute("aria-selected", "true");
		});

		it("offers Focus team to a manager or a manager's worker, and not above them", async () => {
			const lead = session("lead", "Lead", "working", { kind: "orchestrator" });
			const under = (parentSessionId: string) => ({ parentSessionId });
			render(
				<FleetOverview
					localWorkspaces={[workspace("project", "Project", [
						lead,
						session("boss", "Release manager", "working", under("lead")),
						session("w", "Team worker", "working", under("boss")),
						session("solo", "Solo worker", "working", under("lead")),
					])]}
					onOpen={vi.fn()}
				/>,
			);
			const focusTeam = () => screen.queryByRole("button", { name: "Focus team" });
			for (const name of ["Lead", "Solo worker"]) {
				await userEvent.click(card(name));
				expect(focusTeam()).not.toBeInTheDocument();
			}
			await userEvent.click(card("Release manager"));
			expect(focusTeam()).toBeInTheDocument();
			await userEvent.click(card("Team worker"));
			await userEvent.click(focusTeam()!);
			expect(screen.queryByRole("treeitem", { name: /^Solo worker/ })).not.toBeInTheDocument();
			expect(card("Release manager")).toBeInTheDocument();
		});

		it("steps in the status list's order and keeps the picked entry in view", async () => {
			const scrolled: (string | null)[] = [];
			const original = Element.prototype.scrollIntoView;
			Element.prototype.scrollIntoView = function (this: Element) { scrolled.push(this.textContent); };
			try {
				render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
				await chooseGrouping("By status");
				await userEvent.click(result("Review refund policy"));
				expect(position()).toBe("3 of 11");
				await userEvent.click(next());
				expect(result("Add refund metrics")).toHaveAttribute("aria-pressed", "true");
				expect(position()).toBe("4 of 11");
				expect(scrolled.at(-1)).toContain("Add refund metrics");
				expect(next()).toHaveFocus();
				await userEvent.keyboard("{Escape}");
				expect(panel()).not.toBeInTheDocument();
				expect(result("Add refund metrics")).toHaveFocus();
			} finally {
				Element.prototype.scrollIntoView = original;
			}
		});

		it("opens a folded branch only while a result inside it is stepped to, and saves nothing", async () => {
			render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
			const reporting = () => card("Receipts & reporting");
			const hidden = () => screen.queryByRole("treeitem", { name: /^Review refund policy/ });
			fold(reporting());
			const saved = window.localStorage.getItem("ao.fleet.branch-state.v1");

			await userEvent.click(card("Reconcile test orders"));
			await userEvent.click(next());
			expect(reporting()).toHaveAttribute("aria-selected", "true");
			expect(hidden()).not.toBeInTheDocument();
			await userEvent.click(next());
			expect(hidden()).toHaveAttribute("aria-selected", "true");
			expect(position()).toBe("8 of 11");
			expect(window.localStorage.getItem("ao.fleet.branch-state.v1")).toBe(saved);
			await userEvent.click(previous());
			expect(hidden()).not.toBeInTheDocument();

			await userEvent.click(next());
			fold(reporting());
			expect(hidden()).not.toBeInTheDocument();
			expect(panel()).not.toBeInTheDocument();
		});

		it("returns to the card from the header buttons with Escape", async () => {
			render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
			await userEvent.click(card("Confirm tax rounding"));
			await userEvent.click(next());
			await userEvent.keyboard("{Escape}");
			expect(panel()).not.toBeInTheDocument();
			expect(card("Fix checkout timeout")).toHaveFocus();
		});

		describe("over the map, where Fleet is narrow", () => {
			const stylesheet = document.createElement("style");
			let resized: ResizeObserverCallback[] = [];
			const setNarrow = (narrow: boolean) => {
				// jsdom has no container queries: this stands in for the panel's own breakpoint.
				stylesheet.textContent = narrow ? "aside { position: absolute; }" : "";
				act(() => resized.forEach((callback) => callback([], {} as ResizeObserver)));
			};
			beforeEach(() => {
				resized = [];
				vi.stubGlobal("ResizeObserver", class {
					constructor(callback: ResizeObserverCallback) {
						resized.push(callback);
					}
					observe() {}
					unobserve() {}
					disconnect() {}
				});
				document.head.append(stylesheet);
			});
			afterEach(() => {
				stylesheet.remove();
				vi.unstubAllGlobals();
			});
			const covered = () => screen.getByRole("tree").closest("[inert]") !== null;

			it("takes the keyboard into the details, names the manager, and gives the card back on Escape", async () => {
				setNarrow(true);
				render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
				expect(covered()).toBe(false);
				act(() => card("Fix checkout timeout").focus());
				await userEvent.keyboard(" ");

				expect(covered()).toBe(true);
				expect(title()).toHaveFocus();
				expect(panel()).toHaveTextContent("Reports to Checkout release");
				await userEvent.click(next());
				expect(next()).toHaveFocus();
				await userEvent.keyboard("{Escape}");
				expect(covered()).toBe(false);
				expect(card("Check payment retries")).toHaveFocus();
			});

			it("takes the keyboard off the map only while a resize leaves the details over it", async () => {
				setNarrow(false);
				render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
				await userEvent.click(card("Confirm tax rounding"));
				expect(card("Confirm tax rounding")).toHaveFocus();
				expect(panel()).not.toHaveTextContent("Spawned by");

				setNarrow(true);
				expect(covered()).toBe(true);
				expect(title()).toHaveFocus();
				expect(panel()).toHaveTextContent("Reports to Checkout release");

				setNarrow(false);
				expect(covered()).toBe(false);
				expect(title()).toHaveFocus();
				expect(panel()).not.toHaveTextContent("Spawned by");
			});

			it("keeps the keyboard in the details when a filter or search is cleared above them", async () => {
				setNarrow(true);
				render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
				await chooseStatus("Needs you");
				await userEvent.type(await openSearch(), "tax");
				await userEvent.click(card("Confirm tax rounding"));
				for (const button of ["Clear Needs you filter", "Close search"]) {
					await userEvent.click(screen.getByRole("button", { name: button }));
					expect(title()).toHaveFocus();
				}
				await userEvent.click(screen.getByRole("button", { name: "Close details" }));
				expect(card("Confirm tax rounding")).toHaveFocus();
			});
		});

		it("gives the keyboard to the empty state's action when the picked session stops matching", async () => {
			const fleet = (status: WorkspaceSession["status"]) => [workspace("project", "Project", [session("w", "Asking worker", status)])];
			const { rerender } = render(<FleetOverview localWorkspaces={fleet("needs_input")} onOpen={vi.fn()} />);
			await chooseStatus("Needs you");
			await userEvent.click(card("Asking worker"));
			act(() => screen.getByRole("button", { name: "Reply" }).focus());

			rerender(<FleetOverview localWorkspaces={fleet("working")} onOpen={vi.fn()} />);
			expect(panel()).not.toBeInTheDocument();
			expect(screen.getByRole("button", { name: "View all sessions" })).toHaveFocus();
		});

		it("Reply opens only the matching remote question", async () => {
			const onOpen = vi.fn();
			const question = (status: WorkspaceSession["status"], hostId?: string) =>
				workspace("storefront", "Storefront", [session("store-214", "Confirm tax rounding", status, { hostId })], { hostId });
			render(
				<FleetOverview
					localWorkspaces={[question("working")]}
					onOpen={onOpen}
					remoteHosts={[host("build-box", "Build box", "connected")]}
					remoteWorkspaces={[question("needs_input", "build-box")]}
				/>,
			);
			const [local, remote] = screen.getAllByRole("treeitem", { name: /^Confirm tax rounding/ });

			await userEvent.click(local!);
			expect(screen.queryByRole("button", { name: "Reply" })).not.toBeInTheDocument();
			expect(within(panel()!).queryByText(/^On /)).not.toBeInTheDocument();
			await userEvent.click(remote!);
			expect(within(panel()!).getByText("On Build box")).toBeInTheDocument();
			await userEvent.click(screen.getByRole("button", { name: "Reply" }));

			expect(onOpen).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ id: "store-214" }), "build-box", wholeFleetOrigin(fleetSessionKey("storefront", "build-box", "store-214")));
			// It reads no session; what the service can do is asked once, for the menu.
			expect(daemonRead.mock.calls).toEqual([["/api/v1/coordination/capabilities"]]);
			expect(screen.getByRole("button", { name: "Reply" })).toBeInTheDocument();
		});

		it("says who started a session only when that is not who it reports to, and keeps real warnings", async () => {
			render(
				<FleetOverview
					localWorkspaces={[workspace("storefront", "Storefront", [release, tax])]}
					onOpen={vi.fn()}
					remoteHosts={[host("build-box", "Build box", "offline")]}
					remoteWorkspaces={[workspace("far", "Far", [session("lost", "Lost worker", "working", { hostId: "build-box", parentSessionId: "gone" })], { hostId: "build-box" })]}
				/>,
			);
			await userEvent.click(card("Confirm tax rounding"));
			expect(panel()).not.toHaveTextContent("Spawned by");

			await userEvent.click(card("Lost worker"));
			expect(panel()).toHaveTextContent("Spawned by Build box/gone");
			expect(panel()).toHaveTextContent("On Build box · Offline");
			expect(panel()).toHaveTextContent("Parent unavailable");

			await chooseGrouping("By status");
			await userEvent.click(result("Confirm tax rounding"));
			expect(panel()).toHaveTextContent("Reports to Checkout release");
		});

		it("keeps an archived manager as context until archived sessions are shown", async () => {
			const under = (parentSessionId: string) => ({ parentSessionId });
			render(
				<FleetOverview
					localWorkspaces={[workspace("project", "Project", [
						session("lead", "Lead", "working", { kind: "orchestrator" }),
						session("old", "Old manager", "merged", { ...under("lead"), isTerminated: true }),
						session("w", "Live worker", "working", under("old")),
						session("landed", "Landed worker", "merged", { ...under("lead"), isTerminated: false }),
					])]}
					onOpen={vi.fn()}
				/>,
			);
			const statuses = ["All3", "Needsyou0", "Readytomerge0", "Inreview0", "Working2", "Idle1"];
			expect(await statusCounts()).toEqual(statuses);
			const manager = fold(card("Old manager"));
			expect(manager).toHaveTextContent("1 Working");
			const lead = fold(card("Lead"));
			expect(lead).toHaveTextContent("1 Working");
			expect(lead).toHaveTextContent("1 Idle");
			expect(lead).not.toHaveTextContent("Terminated");
			fireEvent.click(within(lead).getByRole("button", { name: /^Expand / }));
			fireEvent.click(within(card("Old manager")).getByRole("button", { name: /^Expand / }));

			await userEvent.click(card("Old manager"));
			expect(panel()).toBeInTheDocument();
			expect(position()).toBeUndefined();
			await userEvent.click(card("Live worker"));
			expect(position()).toMatch(/ of 3$/);
			await chooseGrouping("By status");
			expect(results()).toEqual(["Lead", "Live worker", "Landed worker"]);

			await showArchived();
			expect(results()).toContain("Old manager");
			expect(position()).toMatch(/ of 4$/);
			expect(await statusCounts()).toEqual(["All4", "Needsyou0", "Readytomerge0", "Inreview0", "Working2", "Idle1", "Terminated1"]);
			await userEvent.click(result("Old manager"));
			expect(position()).toBe("4 of 4");
		});
	});

	it("leaves the zoom controls and details panel out of the map menu", async () => {
		render(<FleetOverview localWorkspaces={[storefront]} onOpen={vi.fn()} scope={scope} />);
		fireEvent.contextMenu(screen.getByRole("button", { name: "Zoom in" }));
		expect(screen.queryByRole("menu")).not.toBeInTheDocument();
		await userEvent.click(card("Confirm tax rounding"));
		fireEvent.contextMenu(screen.getByRole("group", { name: "Details for Confirm tax rounding" }));
		expect(screen.queryByRole("menu")).not.toBeInTheDocument();
	});
});

describe("placing cards by hand", () => {
	const manager = session("release", "Checkout release", "working", { kind: "orchestrator" });
	const worker = (id: string, title: string, status: WorkspaceSession["status"] = "working") => session(id, title, status, { parentSessionId: manager.id });
	const tax = worker("store-214", "Confirm tax rounding", "needs_input");
	const timeout = worker("store-216", "Fix checkout timeout", "needs_input");
	const retries = worker("store-218", "Check payment retries");
	const sessions = [manager, tax, timeout, retries];
	const storefront = (extra: WorkspaceSession[] = [], overrides: Partial<WorkspaceSummary> = {}) =>
		workspace("storefront", "Storefront", [...sessions, ...extra], overrides);
	const scope = { projectId: "storefront", machineId: LOCAL_HOST };
	const projectScope = fleetProjectKey("storefront", LOCAL_HOST);
	const keyOf = (id: string, machineId: string = LOCAL_HOST) => fleetSessionKey("storefront", machineId, id);
	const card = (name: string) => screen.getByRole("treeitem", { name: new RegExp(`^${name}`) });
	const at = (name: string) => ({ x: parseFloat(card(name).style.left), y: parseFloat(card(name).style.top) });
	const everywhere = () => Object.fromEntries(screen.getAllByRole("treeitem").map((item) => [item.getAttribute("title"), [item.style.left, item.style.top]]));
	const notice = () => screen.getByRole("region", { name: "Session fleet" }).querySelector('[role="status"]')!.textContent;
	let pointer = { clientX: 300, clientY: 300 };
	const press = (element: HTMLElement, init: MouseEventInit = {}) => {
		pointer = { clientX: 300, clientY: 300 };
		fireEvent.pointerDown(element, { button: 0, buttons: 1, isPrimary: true, pointerId: 1, ...pointer, ...init });
	};
	const carry = (element: HTMLElement, x: number, y: number) => {
		pointer = { clientX: 300 + x, clientY: 300 + y };
		fireEvent.pointerMove(element, { buttons: 1, isPrimary: true, pointerId: 1, ...pointer });
	};
	const release = (element: HTMLElement) => {
		fireEvent.pointerUp(element, { button: 0, buttons: 0, isPrimary: true, pointerId: 1, ...pointer });
		fireEvent.click(element, { detail: 1 });
	};
	const drag = (name: string, x: number, y: number) => {
		press(card(name));
		carry(card(name), x, y);
		release(card(name));
	};
	const nudge = (name: string, key: string) => {
		act(() => card(name).focus());
		fireEvent.keyDown(card(name), { key, shiftKey: true });
	};
	const chooseLayout = async (name: string) => {
		const layouts = await openSubmenu(/^Layout/);
		await userEvent.click(within(layouts).getByRole("menuitemradio", { name }));
	};
	const layoutNames = async () => {
		const names = within(await openSubmenu(/^Layout/)).getAllByRole("menuitemradio").map((item) => item.textContent);
		await closeMenus();
		return names;
	};
	const undo = async () => userEvent.click(within(await openMapMenu()).getByRole("menuitem", { name: "Undo" }));
	const offersUndo = async () => {
		const offered = within(await openMapMenu()).queryByRole("menuitem", { name: "Undo" }) !== null;
		await closeMenus();
		return offered;
	};

	beforeEach(() => {
		window.localStorage.clear();
		vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
		vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
		Element.prototype.setPointerCapture = vi.fn();
	});
	afterEach(() => {
		vi.restoreAllMocks();
		Reflect.deleteProperty(Element.prototype, "setPointerCapture");
	});

	it("makes My layout from the first drag at 150%, keeps the view, and never inspects or opens the card", async () => {
		const onOpen = vi.fn();
		render(<FleetOverview localWorkspaces={[storefront()]} onOpen={onOpen} scope={scope} />);
		expect(await layoutNames()).toEqual(["Top down", "Left to right"]);
		for (let step = 0; step < 3; step += 1) await userEvent.click(screen.getByRole("button", { name: "Zoom in" }));
		expect(screen.getByRole("tree")).toHaveAttribute("data-zoom", "1.500");
		const [before, view] = [everywhere(), screen.getByRole("tree").getAttribute("style")];
		const start = at("Confirm tax rounding");

		press(card("Confirm tax rounding"));
		carry(card("Confirm tax rounding"), 18, 0);
		expect(at("Confirm tax rounding")).toEqual({ x: start.x + 12, y: start.y });
		expect(readPositions(projectScope).size).toBe(0);
		release(card("Confirm tax rounding"));

		expect(everywhere()).toEqual({ ...before, "Confirm tax rounding": [`${start.x + 12}px`, `${start.y}px`] });
		expect(screen.getByRole("tree").getAttribute("style")).toBe(view);
		expect(notice()).toBe("Moved in My layout. Right-click to undo.");
		expect(screen.queryByRole("complementary")).not.toBeInTheDocument();
		expect(onOpen).not.toHaveBeenCalled();
		expect(card("Confirm tax rounding")).toHaveFocus();
		expect(readPositions(projectScope).get(keyOf("store-214"))).toEqual({ x: start.x + 12, y: start.y });
		expect(await layoutNames()).toEqual(["Top down", "Left to right", "My layout"]);

		await userEvent.click(card("Confirm tax rounding"));
		expect(screen.getByRole("group", { name: "Details for Confirm tax rounding" })).toBeInTheDocument();
	});

	it("brings My layout back from both automatic layouts and a reload, and keeps saved cards still when a worker joins", async () => {
		const view = render(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		const automatic = everywhere();
		drag("Confirm tax rounding", -30, 90);
		const mine = everywhere();

		await chooseLayout("Left to right");
		expect(everywhere()).not.toEqual(mine);
		drag("Confirm tax rounding", 0, 200);
		nudge("Fix checkout timeout", "ArrowDown");
		await chooseLayout("Top down");
		expect(everywhere()).toEqual(automatic);
		await chooseLayout("My layout");
		expect(everywhere()).toEqual(mine);

		view.unmount();
		const again = render(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		expect(everywhere()).toEqual(automatic);
		expect(await offersUndo()).toBe(false);
		await chooseLayout("My layout");
		expect(everywhere()).toEqual(mine);

		again.rerender(<FleetOverview localWorkspaces={[storefront([worker("store-400", "Validate order totals")])]} onOpen={vi.fn()} scope={scope} />);
		expect(everywhere()).toMatchObject(mine);
		expect(card("Validate order totals")).toBeInTheDocument();

		again.rerender(<FleetOverview localWorkspaces={[workspace("storefront", "Storefront", [manager, timeout])]} onOpen={vi.fn()} scope={scope} />);
		nudge("Fix checkout timeout", "ArrowDown");
		again.rerender(<FleetOverview localWorkspaces={[]} onOpen={vi.fn()} scope={scope} />);
		again.rerender(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		expect(everywhere()["Confirm tax rounding"]).toEqual(mine["Confirm tax rounding"]);
		expect(at("Fix checkout timeout").y).toBe(parseFloat(mine["Fix checkout timeout"]![1]!) + 12);
	});

	it("keeps a dragged card, and every other card in My layout, where it is when statuses change", () => {
		const statuses = (...[first, second, third]: WorkspaceSession["status"][]) => (
			<FleetOverview
				localWorkspaces={[workspace("storefront", "Storefront", [manager, { ...tax, status: first! }, { ...timeout, status: second! }, { ...retries, status: third! }])]}
				onOpen={vi.fn()}
				scope={scope}
			/>
		);
		const view = render(statuses("needs_input", "needs_input", "working"));
		drag("Confirm tax rounding", -30, 90);
		const mine = everywhere();

		view.rerender(statuses("working", "ci_failed", "needs_input"));
		expect(everywhere()).toEqual(mine);
		view.rerender(statuses("mergeable", "working", "idle"));
		expect(everywhere()).toEqual(mine);
	});

	it("puts a carried card back on Escape before the filter is touched", async () => {
		render(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		await chooseStatus("Needs you");
		const chip = () => screen.queryByRole("button", { name: "Clear Needs you filter" });
		const before = everywhere();
		press(card("Confirm tax rounding"));
		carry(card("Confirm tax rounding"), 60, 90);
		expect(everywhere()).not.toEqual(before);
		fireEvent.keyDown(card("Confirm tax rounding"), { key: "Escape" });
		expect(everywhere()).toEqual(before);
		expect(chip()).toBeInTheDocument();
		release(card("Confirm tax rounding"));

		fireEvent.keyDown(card("Confirm tax rounding"), { key: "Escape" });
		expect(chip()).not.toBeInTheDocument();
	});

	it("starts only after 5 pixels with the main button on a session card, and a cancelled drag changes nothing", async () => {
		render(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		const before = everywhere();
		drag("Confirm tax rounding", 3, 3);
		expect(screen.getByRole("group", { name: "Details for Confirm tax rounding" })).toBeInTheDocument();
		fireEvent.keyDown(card("Confirm tax rounding"), { key: "Escape" });

		for (const [target, init] of [
			[card("Confirm tax rounding"), { button: 2, buttons: 2 }],
			[card("Confirm tax rounding"), { ctrlKey: true }],
			[within(card("Checkout release")).getByRole("button", { name: /^Collapse/ }), {}],
			[card("This computer"), {}],
		] as const) {
			press(target, init);
			carry(target, 60, 60);
			expect(everywhere()).toEqual(before);
			fireEvent.pointerUp(target, { pointerId: 1 });
		}

		press(card("Confirm tax rounding"));
		carry(card("Confirm tax rounding"), 60, 60);
		expect(everywhere()).not.toEqual(before);
		fireEvent.pointerCancel(card("Confirm tax rounding"), { pointerId: 1 });
		expect(everywhere()).toEqual(before);
		carry(card("Confirm tax rounding"), 90, 90);
		expect(everywhere()).toEqual(before);
		expect(await layoutNames()).toEqual(["Top down", "Left to right"]);
	});

	it("moves the focused card 12 pixels with Shift and an arrow, and says when a space is taken", async () => {
		render(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		const start = at("Confirm tax rounding");
		nudge("Confirm tax rounding", "ArrowDown");
		nudge("Confirm tax rounding", "ArrowLeft");
		expect(at("Confirm tax rounding")).toEqual({ x: start.x - 12, y: start.y + 12 });
		expect(card("Confirm tax rounding")).toHaveFocus();

		nudge("Confirm tax rounding", "ArrowRight");
		nudge("Confirm tax rounding", "ArrowRight");
		const beside = everywhere();
		nudge("Confirm tax rounding", "ArrowRight");
		expect(everywhere()).toEqual(beside);
		expect(notice()).toBe("Space occupied. Card returned to its previous position.");
		drag("Confirm tax rounding", 268, 0);
		expect(everywhere()).toEqual(beside);
		expect(notice()).toBe("Space occupied. Card returned to its previous position.");

		fireEvent.keyDown(card("Confirm tax rounding"), { key: "ArrowRight" });
		expect(card("Fix checkout timeout")).toHaveFocus();
		expect(notice()).toBe("");
	});

	it("undoes one move at a time, newest first", async () => {
		render(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		const start = at("Confirm tax rounding");
		drag("Confirm tax rounding", 0, 200);
		drag("Check payment retries", 0, 150);
		const moved = at("Confirm tax rounding");
		await undo();
		expect(notice()).toBe("Previous position restored.");
		expect(at("Confirm tax rounding")).toEqual(moved);

		await undo();
		expect(at("Confirm tax rounding")).toEqual(start);
		expect(await offersUndo()).toBe(false);
	});

	it("explains an undo a newcomer blocks, and undoes it once the space is free", async () => {
		const machine = JSON.stringify(["machine", "storefront", LOCAL_HOST]);
		writePositions(projectScope, new Map([
			[machine, { x: 220, y: -100 }], [keyOf("release"), { x: 220, y: 0 }], [keyOf("store-214"), { x: 220, y: 96 }],
			[keyOf("store-216"), { x: 600, y: 96 }], [keyOf("store-218"), { x: 900, y: 96 }],
		]));
		const only = [workspace("storefront", "Storefront", [manager, tax])];
		const { rerender } = render(<FleetOverview localWorkspaces={only} onOpen={vi.fn()} scope={scope} />);
		await chooseLayout("My layout");
		drag("Confirm tax rounding", 0, 200);
		rerender(<FleetOverview localWorkspaces={[workspace("storefront", "Storefront", [manager, worker("store-400", "Validate order totals")])]} onOpen={vi.fn()} scope={scope} />);
		expect(at("Validate order totals")).toEqual({ x: 220, y: 96 });
		const blocking = [workspace("storefront", "Storefront", [manager, worker("store-400", "Validate order totals"), tax])];
		rerender(<FleetOverview localWorkspaces={blocking} onOpen={vi.fn()} scope={scope} />);
		const newcomer = at("Validate order totals");
		expect(Math.abs(newcomer.x - 220)).toBeLessThan(248);
		expect(newcomer.y).toBe(96);

		await undo();
		expect(notice()).toBe("Another card occupies that space. Move it before undoing.");
		expect(at("Confirm tax rounding")).toEqual({ x: 220, y: 296 });
		expect(await offersUndo()).toBe(true);
		rerender(<FleetOverview localWorkspaces={only} onOpen={vi.fn()} scope={scope} />);
		await undo();
		expect(at("Confirm tax rounding")).toEqual({ x: 220, y: 96 });
	});

	it("opens a folded team to undo a move in it, and still keeps the card off a taken space", async () => {
		const newcomer = worker("store-400", "Validate order totals");
		const team = (...workers: WorkspaceSession[]) => <FleetOverview localWorkspaces={[workspace("storefront", "Storefront", [manager, ...workers])]} onOpen={vi.fn()} scope={scope} />;
		const fold = () => userEvent.click(within(card("Checkout release")).getByRole("button", { name: /^Collapse/ }));
		const { rerender } = render(team(tax));
		const start = at("Confirm tax rounding");
		drag("Confirm tax rounding", 0, 200);
		rerender(team(newcomer));
		expect(at("Validate order totals")).toEqual(start);
		rerender(team(newcomer, tax));
		const saved = readPositions(projectScope);
		await fold();
		expect(screen.queryByRole("treeitem", { name: /^Confirm tax rounding/ })).not.toBeInTheDocument();

		await undo();
		expect(notice()).toBe("Another card occupies that space. Move it before undoing.");
		expect(readPositions(projectScope)).toEqual(saved);
		expect(at("Confirm tax rounding")).toEqual({ x: start.x, y: start.y + 200 });
		expect(card("Validate order totals")).toBeInTheDocument();
		expect(await offersUndo()).toBe(true);

		rerender(team(tax));
		await fold();
		await undo();
		expect(notice()).toBe("Previous position restored.");
		expect(at("Confirm tax rounding")).toEqual(start);
		expect(await offersUndo()).toBe(false);
	});

	it("gives a missing card its saved place back after a newcomer sat there through other moves and a reload", async () => {
		const newcomer = worker("store-217", "Validate order totals", "needs_input");
		const team = (...workers: WorkspaceSession[]) => <FleetOverview localWorkspaces={[workspace("storefront", "Storefront", [manager, ...workers])]} onOpen={vi.fn()} scope={scope} />;
		const { rerender, unmount } = render(team(tax, timeout, retries));
		drag("Fix checkout timeout", 0, 60);
		const place = at("Check payment retries");

		rerender(team(tax, timeout, newcomer));
		expect(at("Validate order totals")).toEqual(place);
		nudge("Fix checkout timeout", "ArrowDown");
		nudge("Fix checkout timeout", "ArrowDown");
		expect(at("Validate order totals")).toEqual(place);

		rerender(team(tax, timeout, newcomer, retries));
		expect(at("Check payment retries")).toEqual(place);
		nudge("Fix checkout timeout", "ArrowDown");
		expect(at("Check payment retries")).toEqual(place);
		const mine = everywhere();
		unmount();
		render(team(tax, timeout, newcomer, retries));
		await chooseLayout("My layout");
		expect(everywhere()).toEqual(mine);
	});

	it("gives an undone newcomer no claim on a missing card's saved place", async () => {
		const newcomer = worker("store-217", "Validate order totals", "needs_input");
		const team = (...workers: WorkspaceSession[]) => <FleetOverview localWorkspaces={[workspace("storefront", "Storefront", [manager, ...workers])]} onOpen={vi.fn()} scope={scope} />;
		const { rerender } = render(team(tax, timeout, retries));
		drag("Fix checkout timeout", 0, 60);
		const place = at("Check payment retries");
		rerender(team(tax, timeout, newcomer));
		drag("Validate order totals", 0, 200);
		await undo();
		expect(at("Validate order totals")).toEqual(place);
		rerender(team(tax, timeout, newcomer, retries));
		expect(at("Check payment retries")).toEqual(place);
	});

	it("keeps a folded team's saved places while a newcomer sits on one and other cards move", async () => {
		const lead = (id: string, title: string) => worker(id, title);
		const under = (parent: string, id: string, title: string) => session(id, title, "working", { parentSessionId: parent });
		const teams = [manager, lead("tax-lead", "Tax lead"), under("tax-lead", "store-214", "Confirm tax rounding"), lead("retry-lead", "Retry lead"), under("retry-lead", "store-218", "Check payment retries")];
		const newcomer = under("tax-lead", "store-400", "Validate order totals");
		const fleet = (...extra: WorkspaceSession[]) => <FleetOverview localWorkspaces={[workspace("storefront", "Storefront", [...teams, ...extra])]} onOpen={vi.fn()} scope={scope} />;
		const first = render(fleet());
		drag("Confirm tax rounding", 0, 60);
		await userEvent.click(within(card("Retry lead")).getByRole("button", { name: /^Collapse/ }));
		first.rerender(fleet(newcomer));
		const place = at("Validate order totals");
		first.unmount();
		writePositions(projectScope, new Map([...readPositions(projectScope), [keyOf("store-218"), place]]));

		render(fleet(newcomer));
		await chooseLayout("My layout");
		expect(at("Validate order totals")).toEqual(place);
		nudge("Confirm tax rounding", "ArrowDown");
		nudge("Confirm tax rounding", "ArrowDown");
		expect(at("Validate order totals")).toEqual(place);
		await userEvent.click(within(card("Retry lead")).getByRole("button", { name: /^Expand/ }));
		expect(at("Check payment retries")).toEqual(place);
		nudge("Confirm tax rounding", "ArrowDown");
		expect(readPositions(projectScope).get(keyOf("store-218"))).toEqual(place);
	});

	it("gives a displaced card its saved place back once the card dropped there is undone, even after it or another card moved", async () => {
		const under = (parent: string, item: WorkspaceSession) => ({ ...item, parentSessionId: parent });
		const teams = [manager, worker("tax-lead", "Tax lead"), under("tax-lead", tax), worker("retry-lead", "Retry lead"), under("retry-lead", retries), timeout];
		const fleet = <FleetOverview localWorkspaces={[workspace("storefront", "Storefront", teams)]} onOpen={vi.fn()} scope={scope} />;
		const saved = (id: string) => readPositions(projectScope).get(keyOf(id));
		const { unmount } = render(fleet);
		drag("Fix checkout timeout", 0, 160);
		const [start, place, third] = [at("Confirm tax rounding"), at("Check payment retries"), at("Fix checkout timeout")];
		await userEvent.click(within(card("Retry lead")).getByRole("button", { name: /^Collapse/ }));
		drag("Confirm tax rounding", place.x - start.x, place.y - start.y);
		expect(at("Confirm tax rounding")).toEqual(place);
		await userEvent.click(within(card("Retry lead")).getByRole("button", { name: /^Expand/ }));
		const displaced = at("Check payment retries");
		expect(displaced).not.toEqual(place);

		nudge("Fix checkout timeout", "ArrowDown");
		expect(at("Fix checkout timeout")).toEqual({ x: third.x, y: third.y + 12 });
		expect(at("Confirm tax rounding")).toEqual(place);
		expect(at("Check payment retries")).toEqual(displaced);
		expect(saved("store-218")).toEqual(place);

		await undo();
		expect(at("Fix checkout timeout")).toEqual(third);
		expect(at("Check payment retries")).toEqual(displaced);
		expect(saved("store-218")).toEqual(place);

		const arrangement = [...readPositions(projectScope)];
		nudge("Check payment retries", "ArrowDown");
		expect(at("Check payment retries")).toEqual({ x: displaced.x, y: displaced.y + 12 });
		expect(saved("store-218")).toEqual({ x: displaced.x, y: displaced.y + 12 });
		await undo();
		expect(at("Confirm tax rounding")).toEqual(place);
		expect(at("Check payment retries")).toEqual(displaced);
		expect([...readPositions(projectScope)]).toEqual(arrangement);

		await undo();
		expect(notice()).toBe("Previous position restored.");
		expect(at("Confirm tax rounding")).toEqual(start);
		expect(at("Check payment retries")).toEqual(place);
		expect(saved("store-214")).toEqual(start);
		expect(saved("store-218")).toEqual(place);
		const mine = everywhere();

		unmount();
		render(fleet);
		await chooseLayout("My layout");
		expect(everywhere()).toEqual(mine);
	});

	it("never opens a card dragged right after a click, and still opens it on a double-click", () => {
		const onOpen = vi.fn();
		render(<FleetOverview localWorkspaces={[storefront()]} onOpen={onOpen} scope={scope} />);
		const start = at("Confirm tax rounding");
		const tapped = card("Confirm tax rounding");
		const tap = (detail: number) => {
			press(tapped);
			fireEvent.pointerUp(tapped, { pointerId: 1, ...pointer });
			fireEvent.click(tapped, { detail });
		};
		tap(1);
		expect(tapped).toHaveAttribute("aria-selected", "true");
		press(tapped);
		carry(tapped, 0, 60);
		fireEvent.pointerUp(tapped, { pointerId: 1, ...pointer });
		fireEvent.click(tapped, { detail: 2 });
		fireEvent.doubleClick(tapped, { detail: 2 });
		expect(at("Confirm tax rounding")).toEqual({ x: start.x, y: start.y + 60 });
		expect(tapped).toHaveAttribute("aria-selected", "true");
		expect(onOpen).not.toHaveBeenCalled();

		tap(1);
		expect(tapped).toHaveAttribute("aria-selected", "false");
		tap(2);
		fireEvent.doubleClick(tapped, { detail: 2 });
		expect(onOpen).toHaveBeenCalledTimes(1);
	});

	it("keeps a move made while narrowed to that view, with its own undo", async () => {
		render(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		drag("Check payment retries", 0, 60);
		const mine = everywhere();
		const saved = readPositions(projectScope);

		await chooseStatus("Needs you");
		expect(await offersUndo()).toBe(false);
		const narrowed = everywhere();
		drag("Confirm tax rounding", 0, 60);
		drag("Fix checkout timeout", 0, 90);
		expect(notice()).toBe("Moved in this view only. Right-click to undo.");
		expect(everywhere()).not.toEqual(narrowed);
		expect(readPositions(projectScope)).toEqual(saved);
		await undo();
		await undo();
		expect(everywhere()).toEqual(narrowed);
		expect(await offersUndo()).toBe(false);

		drag("Confirm tax rounding", 0, 60);
		await userEvent.click(screen.getByRole("button", { name: "Clear Needs you filter" }));
		expect(notice()).toBe("");
		expect(everywhere()).toEqual(mine);
		expect(await offersUndo()).toBe(true);
		await chooseStatus("Needs you");
		expect(everywhere()).toEqual(narrowed);

		drag("Confirm tax rounding", 0, 60);
		await chooseGrouping("By status");
		await chooseGrouping("By manager");
		expect(everywhere()).toEqual(narrowed);
		drag("Confirm tax rounding", 0, 60);
		await chooseLayout("Left to right");
		await chooseLayout("Top down");
		expect(everywhere()).toEqual(narrowed);
		expect(readPositions(projectScope)).toEqual(saved);
	});

	it("keeps a map per project and machine, and same-named workers apart in the whole fleet", async () => {
		const remote = storefront([], { hostId: "build-box" });
		const props = {
			localWorkspaces: [storefront()],
			remoteWorkspaces: [{ ...remote, sessions: remote.sessions.map((item) => ({ ...item, hostId: "build-box", parentHostId: item.parentSessionId ? "build-box" : undefined })) }],
			remoteHosts: [host("build-box", "Build box", "connected")],
			onOpen: vi.fn(),
		};
		const { rerender, unmount } = render(<FleetOverview {...props} />);
		const [here, there] = screen.getAllByRole("treeitem", { name: /^Confirm tax rounding/ }) as [HTMLElement, HTMLElement];
		const place = here.getAttribute("style");
		press(there);
		carry(there, 0, 300);
		release(there);
		expect(here.getAttribute("style")).toBe(place);
		const saved = readPositions("global");
		expect(saved.get(keyOf("store-214"))).not.toEqual(saved.get(keyOf("store-214", "build-box")));

		rerender(<FleetOverview {...props} scope={scope} />);
		expect(await layoutNames()).toEqual(["Top down", "Left to right"]);
		drag("Confirm tax rounding", 0, 80);
		expect(readPositions("global")).toEqual(saved);
		unmount();
		render(<FleetOverview {...props} scope={{ ...scope, machineId: "build-box" }} />);
		expect(await layoutNames()).toEqual(["Top down", "Left to right"]);
		expect(await offersUndo()).toBe(false);
	});

	it("says an arrangement that could not be saved lasts only for now, and still works", async () => {
		const { rerender } = render(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		const full = vi.spyOn(window.localStorage, "setItem").mockImplementation(() => { throw new Error("full"); });
		const unsaved = "Could not save this arrangement. It lasts until you leave Fleet.";
		const start = at("Confirm tax rounding");
		drag("Confirm tax rounding", 0, 60);
		expect(notice()).toBe(unsaved);
		expect(at("Confirm tax rounding").y).toBe(start.y + 60);
		fireEvent.keyDown(card("Confirm tax rounding"), { key: "ArrowRight" });
		rerender(<FleetOverview localWorkspaces={[storefront()]} onOpen={vi.fn()} scope={scope} />);
		expect(notice()).toBe(unsaved);
		await chooseLayout("Top down");
		await chooseLayout("My layout");
		expect(at("Confirm tax rounding").y).toBe(start.y + 60);

		full.mockRestore();
		nudge("Confirm tax rounding", "ArrowDown");
		expect(notice()).toBe("Moved in My layout. Right-click to undo.");
	});

	it("lets one worker out of an open tray and puts it back with undo", async () => {
		const piled = Array.from({ length: 6 }, (_, index) => worker(`piled-${index}`, `Piled ${index}`));
		render(<FleetOverview localWorkspaces={[workspace("storefront", "Storefront", [manager, tax, ...piled])]} onOpen={vi.fn()} scope={scope} />);
		fireEvent.click(screen.getByRole("treeitem", { name: "6 Working" }));
		const before = everywhere();
		const place = at("Piled 5");
		drag("Piled 5", 0, 300);
		expect(at("Piled 5")).toEqual({ x: place.x, y: place.y + 300 });
		expect(card("Piled 5")).toHaveAttribute("aria-level", "3");
		expect(card("Piled 5")).toHaveFocus();
		expect(screen.getByRole("treeitem", { name: "5 Working" })).toBeInTheDocument();
		expect([...readPositions(projectScope).keys()].some((key) => key.includes("stack"))).toBe(false);
		await undo();
		expect(everywhere()).toEqual(before);
	});
});

describe("coming back from a chat", () => {
	const lead = session("release", "Checkout release", "working", { kind: "orchestrator" });
	const under = { parentHostId: "h_local", parentSessionId: lead.id };
	const twin = (status: WorkspaceSession["status"], overrides: Partial<WorkspaceSession> = {}) => session("store-214", "Confirm tax rounding", status, { ...under, ...overrides });
	const local = (...sessions: WorkspaceSession[]) => workspace("store", "Store", [lead, ...sessions]);
	const onBuildMac = (...sessions: WorkspaceSession[]) => workspace("store", "Store", sessions.map((item) => ({ ...item, hostId: "build-box" })), { hostId: "build-box" });
	const targetKey = fleetSessionKey("store", "build-box", "store-214");
	const scope = { projectId: "store", machineId: LOCAL_HOST };
	const origin = (overrides: Partial<FleetReturn> = {}): FleetReturn => ({ ...wholeFleetOrigin(targetKey), ...overrides });
	const card = (name: RegExp) => screen.getByRole("treeitem", { name });
	const remoteCard = () => card(/^Confirm tax rounding.*On Build Mac/);
	const localTwin = () => card(/^Confirm tax rounding(?!.*On Build Mac)/);
	const view = (props: Partial<Parameters<typeof FleetOverview>[0]> = {}) => (
		<FleetOverview
			localHostId="h_local"
			localWorkspaces={[local(twin("needs_input"))]}
			onOpen={vi.fn()}
			remoteHosts={[host("build-box", "Build Mac", "connected")]}
			remoteWorkspaces={[onBuildMac(twin("working"))]}
			{...props}
		/>
	);
	const statusNow = async () => {
		const row = within(await openMapMenu()).getByRole("menuitem", { name: /^Statuses/ }).textContent;
		await closeMenus();
		return row;
	};

	beforeEach(() => {
		window.localStorage.clear();
		vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
		vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
	});
	afterEach(() => vi.restoreAllMocks());

	it("hands the whole view to the chat it opens, with the exact machine and project", async () => {
		writePositions(fleetProjectKey("store", LOCAL_HOST), new Map([[targetKey, { x: 900, y: 40 }]]));
		const onOpen = vi.fn();
		render(view({ onOpen, scope, returnTo: origin({ scope, layout: "mine", filter: "action", query: "tax" }), remoteWorkspaces: [onBuildMac(twin("needs_input"))] }));
		await userEvent.dblClick(remoteCard());
		expect(onOpen).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ id: "store-214" }), "build-box", { targetKey, scope, query: "tax", filter: "action", teamKey: undefined, groupBy: "manager", layout: "mine", showArchived: false });
	});

	it("selects the remote card beside a local duplicate, and clears only the filter it no longer matches", async () => {
		writePositions(fleetProjectKey("store", LOCAL_HOST), new Map([[targetKey, { x: 900, y: 40 }]]));
		render(view({ scope, returnTo: origin({ scope, layout: "mine", filter: "action", query: "tax" }) }));

		await waitFor(() => expect(remoteCard()).toHaveFocus());
		expect(remoteCard()).toHaveAttribute("aria-selected", "true");
		expect(localTwin()).toHaveAttribute("aria-selected", "false");
		expect(screen.queryByRole("button", { name: "Clear Needs you filter" })).not.toBeInTheDocument();
		expect(screen.getByRole("searchbox", { name: "Search fleet" })).toHaveValue("tax");
		expect(within(await openMapMenu()).getByRole("menuitem", { name: /^Layout/ })).toHaveTextContent("My layout");
		await closeMenus();
		expect(readPositions(fleetProjectKey("store", LOCAL_HOST))).toEqual(new Map([[targetKey, { x: 900, y: 40 }]]));
	});

	it("keeps the filter a waiting worker still matches, and clears only a search that hides it", async () => {
		render(view({ returnTo: origin({ filter: "action", query: "refund", layout: "right" }), remoteWorkspaces: [onBuildMac(twin("needs_input"))] }));
		await waitFor(() => expect(remoteCard()).toHaveFocus());
		expect(await statusNow()).toContain("Needs you");
		expect(screen.queryByRole("searchbox")).not.toBeInTheDocument();
		expect(within(await openMapMenu()).getByRole("menuitem", { name: /^Layout/ })).toHaveTextContent("Left to right");
	});

	it("keeps a team the worker is still in, and leaves one it has left", async () => {
		const helpers = [session("tests", "Test manager"), session("unit", "Unit tests", "working", { parentSessionId: "tests" })];
		const manager = session("crew", "Release crew", "working", { parentSessionId: lead.id });
		const crewKey = fleetSessionKey("store", LOCAL_HOST, manager.id);
		const inCrew = onBuildMac(twin("working", { parentSessionId: manager.id }));
		const { unmount } = render(view({ localWorkspaces: [local(manager)], remoteWorkspaces: [inCrew], returnTo: origin({ teamKey: crewKey, filter: "working" }) }));
		await waitFor(() => expect(remoteCard()).toHaveFocus());
		expect(screen.getByRole("button", { name: "All teams" })).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Clear Working filter" })).toBeInTheDocument();
		unmount();

		render(view({ localWorkspaces: [local(...helpers)], returnTo: origin({ teamKey: fleetSessionKey("store", LOCAL_HOST, "tests"), filter: "working" }) }));
		await waitFor(() => expect(remoteCard()).toHaveFocus());
		expect(screen.queryByRole("button", { name: "All teams" })).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Clear Working filter" })).toBeInTheDocument();
	});

	it("opens only the fold and the stack over the worker, and saves neither", async () => {
		const crowd = (count: number, prefix: string) => Array.from({ length: count }, (_, index) => session(`${prefix}-${index}`, `${prefix} ${index}`, "working", under));
		render(view({ localWorkspaces: [local(...crowd(4, "Local"), twin("needs_input"))], remoteWorkspaces: [onBuildMac(...crowd(5, "Remote"), twin("working"))], returnTo: origin() }));
		await waitFor(() => expect(remoteCard()).toHaveFocus());
		expect(remoteCard()).toHaveAttribute("aria-selected", "true");
		expect(window.localStorage.getItem("ao.fleet.branch-state.v1")).toBeNull();
	});

	it("finds the worker in the status list", async () => {
		render(view({ returnTo: origin({ groupBy: "status" }) }));
		const entry = await screen.findByRole("button", { name: /^Confirm tax rounding.*Build Mac/ });
		await waitFor(() => expect(entry).toHaveFocus());
		expect(entry).toHaveAttribute("aria-pressed", "true");
	});

	it("shows archived work for a worker that ended while its chat was open", async () => {
		render(view({ returnTo: origin(), remoteWorkspaces: [onBuildMac(twin("terminated", { isTerminated: true }))] }));
		await waitFor(() => expect(remoteCard()).toHaveFocus());
		expect(within(await openMapMenu()).getByRole("menuitemcheckbox", { name: "Show archived" })).toBeChecked();
	});

	it("waits for this computer's identity, so a remote worker is opened under its local manager", async () => {
		const screenView = render(view({ localHostId: undefined, returnTo: origin() }));
		expect(screen.getByRole("treeitem", { name: /^Confirm tax rounding, Worker, Working/ })).toHaveAttribute("aria-selected", "false");
		screenView.rerender(view({ returnTo: origin() }));
		await waitFor(() => expect(remoteCard()).toHaveFocus());
		expect(remoteCard()).toHaveAttribute("aria-selected", "true");
	});

	it("waits for the machine's first read, then goes there once and never again", async () => {
		const loading = { remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [] };
		const loaded = { remoteLoadedProjectHostIds: ["build-box"], remoteLoadedSessionHostIds: ["build-box"] };
		const screenView = render(view({ returnTo: origin({ filter: "working" }), remoteWorkspaces: [], ...loading }));
		expect(screen.getByText("Build Mac · Checking…")).toBeInTheDocument();
		expect(localTwin()).toHaveAttribute("aria-selected", "false");

		screenView.rerender(view({ returnTo: origin({ filter: "working" }), ...loaded }));
		await waitFor(() => expect(remoteCard()).toHaveFocus());
		expect(screen.queryByText("Build Mac · Checking…")).not.toBeInTheDocument();

		act(() => card(/^Checkout release/).focus());
		await userEvent.click(remoteCard());
		act(() => card(/^Checkout release/).focus());
		screenView.rerender(view({ returnTo: origin({ filter: "working" }), ...loaded, remoteWorkspaces: [onBuildMac(twin("working", { title: "Confirm tax rounding again" }))] }));
		expect(card(/^Confirm tax rounding again/)).toHaveAttribute("aria-selected", "false");
		expect(card(/^Checkout release/)).toHaveFocus();
	});

	it("leaves the person where they went when the machine answers after they moved on", async () => {
		const screenView = render(view({ returnTo: origin(), remoteWorkspaces: [], remoteLoadedProjectHostIds: [], remoteLoadedSessionHostIds: [] }));
		await userEvent.click(localTwin());
		screenView.rerender(view({ returnTo: origin() }));
		expect(localTwin()).toHaveAttribute("aria-selected", "true");
		expect(remoteCard()).toHaveAttribute("aria-selected", "false");
	});

	it("says why a worker is missing, and never picks one with the same ID elsewhere", () => {
		const empty = { remoteWorkspaces: [onBuildMac()], returnTo: origin({ filter: "action" }) };
		const screenView = render(view({ ...empty, remoteWorkspaces: [], remoteHosts: [host("build-box", "Build Mac", "offline")] }));
		expect(screen.getByText("Build Mac · Offline")).toBeInTheDocument();
		expect(card(/^Build Mac, Offline/)).toBeInTheDocument();
		screenView.rerender(view(empty));
		expect(screen.getByText(/^Session not found/)).toBeInTheDocument();
		expect(localTwin()).toHaveAttribute("aria-selected", "false");
	});

	describe("under a manager on another machine", () => {
		const crewKey = fleetSessionKey("store", "den", "crew");
		const den = workspace("store", "Store", [session("crew", "Release crew")], { hostId: "den" });
		const inCrew = onBuildMac(twin("working", { parentHostId: "den", parentSessionId: "crew" }));
		const hosts = (status: RemoteHost["status"] = "connected") => [host("build-box", "Build Mac", "connected"), host("den", "Den Mac", status)];
		const read = (...hostIds: string[]) => ({ remoteLoadedProjectHostIds: hostIds, remoteLoadedSessionHostIds: hostIds });
		const waiting = { localWorkspaces: [local()], remoteHosts: hosts(), remoteWorkspaces: [inCrew], ...read("build-box") };
		const arrived = { ...waiting, remoteWorkspaces: [inCrew, den], ...read("build-box", "den") };
		const worker = () => card(/^Confirm tax rounding/);
		const folds = JSON.stringify({ [crewKey]: true });

		beforeEach(() => window.localStorage.setItem("ao.fleet.branch-state.v1", folds));

		it.each<[string, Partial<Parameters<typeof FleetOverview>[0]>]>([
			["still being read", waiting],
			["still connecting, with its last copy", { ...arrived, remoteHosts: hosts("connecting") }],
		])("waits for one that is %s, keeps its team and opens its saved fold once", async (_name, before) => {
			const returnTo = origin({ teamKey: crewKey });
			const screenView = render(view({ ...before, returnTo }));
			expect(worker()).toHaveAttribute("aria-selected", "false");

			screenView.rerender(view({ ...arrived, returnTo }));
			await waitFor(() => expect(worker()).toHaveFocus());
			expect(worker()).toHaveAttribute("aria-selected", "true");
			await userEvent.click(screen.getByRole("button", { name: "All teams" }));
			expect(worker()).toHaveAttribute("aria-selected", "true");
			expect(window.localStorage.getItem("ao.fleet.branch-state.v1")).toBe(folds);

			act(() => card(/^Release crew/).focus());
			screenView.rerender(view({ ...arrived, remoteWorkspaces: [inCrew, { ...den }], returnTo }));
			expect(card(/^Release crew/)).toHaveFocus();
		});

		it("waits for one further up, over a manager that is already known", async () => {
			const crew = local(session("crew", "Release crew", "working", { parentHostId: "den", parentSessionId: "boss" }));
			const boss = workspace("store", "Store", [session("boss", "Program lead")], { hostId: "den" });
			const props = { ...waiting, localWorkspaces: [crew], remoteWorkspaces: [onBuildMac(twin("working", { parentSessionId: "crew" }))], returnTo: origin() };
			window.localStorage.setItem("ao.fleet.branch-state.v1", JSON.stringify({ [fleetSessionKey("store", "den", "boss")]: true }));
			const screenView = render(view(props));
			expect(worker()).toHaveAttribute("aria-selected", "false");
			screenView.rerender(view({ ...props, ...read("build-box", "den"), remoteWorkspaces: [...props.remoteWorkspaces, boss] }));
			await waitFor(() => expect(worker()).toHaveFocus());
			expect(worker()).toHaveAttribute("aria-selected", "true");
		});

		it("leaves the person where they went when the manager arrives after they moved on", async () => {
			const screenView = render(view({ ...waiting, returnTo: origin() }));
			await userEvent.click(card(/^Checkout release/));
			screenView.rerender(view({ ...arrived, returnTo: origin() }));
			expect(card(/^Checkout release/)).toHaveAttribute("aria-selected", "true");
			expect(screen.queryByRole("treeitem", { name: /^Confirm tax rounding/ })).not.toBeInTheDocument();
		});

		it.each<[string, Partial<Parameters<typeof FleetOverview>[0]>]>([
			["is offline", { remoteHosts: hosts("offline") }],
			["refused the password", { remoteHosts: [hosts()[0]!, { ...host("den", "Den Mac", "offline"), failureReason: "unauthorized" }] }],
			["could not be read", { remoteFailedHostIds: ["den"] }],
			["no longer has it", read("build-box", "den")],
			["is not saved here", { remoteHosts: [hosts()[0]!] }],
		])("goes to the worker at once when the manager's machine %s", async (_name, props) => {
			render(view({ ...waiting, ...props, returnTo: origin() }));
			await waitFor(() => expect(worker()).toHaveFocus());
			expect(worker()).toHaveAttribute("aria-selected", "true");
		});

		it("does not wait for a machine the worker has nothing to do with", async () => {
			render(view({ ...waiting, remoteWorkspaces: [onBuildMac(twin("working"))], returnTo: origin() }));
			await waitFor(() => expect(worker()).toHaveFocus());
		});

		it.each<[string, Partial<Parameters<typeof FleetOverview>[0]>]>([
			["runs on another machine", arrived],
			["is not in this project's own Fleet", { ...arrived, remoteWorkspaces: [onBuildMac(twin("working"))], scope: { projectId: "store", machineId: "build-box" }, returnTo: origin({ scope: { projectId: "store", machineId: "build-box" } }) }],
		])("does not wait for this computer's own list when the manager %s", async (_name, props) => {
			render(view({ returnTo: origin(), ...props, localWorkspaces: [], localWorkspacesLoaded: false }));
			await waitFor(() => expect(worker()).toHaveFocus());
		});

		it("says a worker of this computer is missing only once its own list is loaded", () => {
			const returnTo = origin({ targetKey: fleetSessionKey("store", LOCAL_HOST, "store-214") });
			const props = { ...waiting, localWorkspaces: [], remoteWorkspaces: [], returnTo };
			const screenView = render(view({ ...props, localWorkspacesLoaded: false }));
			expect(screen.queryByText(/^Session not found/)).not.toBeInTheDocument();
			screenView.rerender(view(props));
			expect(screen.getByText(/^Session not found/)).toBeInTheDocument();
		});

		it("does not wait for a manager that this project's own Fleet never draws", async () => {
			const adopted = workspace("store", "Store", [{ ...lead, parentHostId: "den", parentSessionId: "crew" }]);
			render(view({ ...waiting, localWorkspaces: [adopted], remoteWorkspaces: [onBuildMac(twin("working"))], scope, returnTo: origin({ scope }) }));
			await waitFor(() => expect(worker()).toHaveFocus());
		});
	});

	it("asks for the whole fleet as soon as the worker is known to have left this project's own", () => {
		const onReturnTaken = vi.fn();
		const slow = [host("build-box", "Build Mac", "connected"), host("den", "Den Mac", "connecting")];
		const props = { scope, onReturnTaken, returnTo: origin({ scope }), remoteHosts: slow };
		const screenView = render(view({ ...props, localHostId: undefined }));
		screenView.rerender(view({ ...props, remoteWorkspaces: [onBuildMac(twin("working", { parentHostId: "den" }))] }));
		expect(onReturnTaken).not.toHaveBeenCalled();
		screenView.rerender(view({ ...props, remoteWorkspaces: [onBuildMac(twin("working", { parentHostId: undefined, parentSessionId: undefined }))] }));
		expect(onReturnTaken).toHaveBeenCalledExactlyOnceWith("elsewhere");
	});
});
