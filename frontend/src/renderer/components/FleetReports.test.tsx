import { fleetSessionKey } from "@aoagents/product-ui";
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { LOCAL_HOST } from "../lib/hosts";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import { FleetOverview } from "./FleetOverview";

type Overrides = Partial<WorkspaceSession>;

const session = (id: string, title: string, overrides: Overrides = {}): WorkspaceSession => ({
	id,
	workspaceId: "store",
	workspaceName: "Storefront",
	title,
	provider: "codex",
	kind: "worker",
	status: "working",
	updatedAt: "2026-12-27T12:00:00Z",
	prs: [],
	...overrides,
});
const orchestrator = (id: string, title: string, day: number, overrides: Overrides = {}) =>
	session(id, title, { kind: "orchestrator", createdAt: `2026-12-${day}T09:00:00Z`, ...overrides });
const from = (parentSessionId: string, overrides: Overrides = {}): Overrides => ({ parentSessionId, ...overrides });
const closed: Overrides = { status: "terminated", isTerminated: true };
const exited: Overrides = { activity: { state: "exited", lastActivityAt: "2026-12-27T12:00:00Z" } };
const workspace = (sessions: WorkspaceSession[], overrides: Partial<WorkspaceSummary> = {}): WorkspaceSummary =>
	({ id: "store", name: "Storefront", path: "/code/store", sessions, ...overrides });
const buildBox: RemoteHost = { hostId: "box", label: "Build box", status: "connected", url: "https://box.example.test" };
const scope = { projectId: "store", machineId: LOCAL_HOST };

const old = orchestrator("store-1", "store-1", 21, closed);
const current = orchestrator("store-9", "store-9", 24);
const release = session("release", "Checkout release", from("store-1"));
const tax = session("tax", "Confirm tax rounding", from("release"));
const audit = session("audit", "Audit the footer", from("store-9"));

const card = (name: string) => screen.getByRole("treeitem", { name: new RegExp(`^${name}(,|$)`) });
/** The map from top to bottom, each card indented under the one it is drawn under. */
const outline = () => screen.getAllByRole("treeitem").map((item) => `${"  ".repeat(Number(item.getAttribute("aria-level")) - 1)}${item.getAttribute("title")}`);
const panel = () => screen.queryByRole("complementary", { name: "Session details" });
const lines = () => [...panel()!.querySelectorAll("p")].map((line) => line.textContent);
const position = () => within(panel()!).getByText(/^\d+ of \d+$/).textContent;
const result = (name: string) => screen.getAllByRole("button", { name: new RegExp(`^${name}`) }).find((button) => button.hasAttribute("aria-pressed"))!;

const show = (sessions: WorkspaceSession[], props: Partial<Parameters<typeof FleetOverview>[0]> = {}) => {
	const view = (items: WorkspaceSession[]) => <FleetOverview localWorkspaces={[workspace(items)]} onOpen={vi.fn()} scope={scope} {...props} />;
	const { rerender } = render(view(sessions));
	return (items: WorkspaceSession[]) => rerender(view(items));
};
const inspect = async (name: string) => {
	await userEvent.click(card(name));
	return lines();
};
async function openMenu() {
	fireEvent.contextMenu(screen.queryByRole("tree") ?? screen.getByRole("region", { name: "Session fleet" }).querySelector("h3")!);
	return screen.findByRole("menu", { name: "Fleet options" });
}
async function choose(menu: RegExp, choice: string) {
	await userEvent.click(within(await openMenu()).getByRole("menuitem", { name: menu }));
	await userEvent.click(within(await screen.findByRole("menu", { name: menu })).getByRole("menuitemradio", { name: choice }));
}

/** All that is drawn and read out about a session: its card, its details, and its entry in both lists. */
async function everythingSaid(name: string) {
	const spokenCard = card(name).getAttribute("aria-label");
	const details = await inspect(name);
	await choose(/^Group sessions/, "By status");
	await userEvent.click(within(await openMenu()).getByRole("menuitemcheckbox", { name: "Show archived" }));
	const status = { text: result(name).textContent, spoken: result(name).getAttribute("aria-label") };
	await choose(/^Group sessions/, "Team list");
	const team = result(name).textContent;
	return { details, status, team, all: [spokenCard, ...details, status.text, status.spoken, team].join("\n") };
}

describe("Fleet follows the reports", () => {
	beforeEach(() => window.localStorage.clear());

	describe("where a session is drawn", () => {
		it("is under the manager it was given, and under the current orchestrator once an older one closed, for each project on each computer", () => {
			const there = [
				orchestrator("store-1", "Box lead", 21, { hostId: "box" }),
				session("oven", "Watch the oven", from("store-1", { hostId: "box" })),
			];
			render(
				<FleetOverview
					localWorkspaces={[
						workspace([old, current, release, tax, { ...audit, managerSessionId: "release" }]),
						workspace([orchestrator("notes-1", "Notes lead", 25), session("notes-2", "Write notes", from("notes-1"))], { id: "notes", name: "Notes" }),
					]}
					onOpen={vi.fn()}
					remoteHosts={[buildBox]}
					remoteWorkspaces={[workspace(there, { hostId: "box" })]}
				/>,
			);
			expect(outline()).toEqual([
				"This computer",
				"  Storefront",
				"    store-9",
				"      Checkout release",
				"        Confirm tax rounding",
				"        Audit the footer",
				"  Notes",
				"    Notes lead",
				"      Write notes",
				"Build box",
				"  Storefront",
				"    Box lead",
				"      Watch the oven",
			]);
		});

		it("is as today with a service that sends no manager", async () => {
			show([current, { ...release, parentSessionId: "store-9" }, tax]);
			expect(outline()).toEqual(["This computer", "  store-9", "    Checkout release", "      Confirm tax rounding"]);
			expect(screen.queryByText(/Reports go to/)).not.toBeInTheDocument();
		});

		it("keeps the workers of a closed manager under its card, found among the closed sessions", () => {
			show([current, { ...release, ...closed }, tax]);
			expect(outline().join("\n")).toContain("  Checkout release\n    Confirm tax rounding");
			expect(card("Checkout release")).toHaveAccessibleName(/, Archived/);
		});

		it("survives a loop in old data", () => {
			show([current, session("a", "First of a loop", from("b")), session("b", "Second of a loop", from("a"))]);
			expect(outline().map((line) => line.trim()).sort()).toEqual(["First of a loop", "Second of a loop", "This computer", "store-9"]);
		});

		it("joins the end of its new team when its manager changes, and nobody else moves", () => {
			const team = [current, { ...release, parentSessionId: "store-9" }, tax, session("copy", "Update receipt copy", from("release")), audit];
			const update = show(team);
			expect(outline().slice(1)).toEqual(["  store-9", "    Checkout release", "      Confirm tax rounding", "      Update receipt copy", "    Audit the footer"]);
			update(team.map((item) => item.id === "audit" ? { ...item, managerSessionId: "release", status: "needs_input" } : item));
			expect(outline().slice(1)).toEqual(["  store-9", "    Checkout release", "      Confirm tax rounding", "      Update receipt copy", "      Audit the footer"]);
		});

		it("uses the service's receiver without moving the worker, including while reports wait", async () => {
			const managed = { ...audit, managerSessionId: release.id };
			const update = show([old, current, release, { ...managed, reportsTo: { sessionId: current.id } }]);
			expect(outline().slice(-2)).toEqual(["    Checkout release", "      Audit the footer"]);
			expect(card("Checkout release")).toHaveTextContent("Reports go to Orchestrator");
			expect(await inspect("Audit the footer")).toContain("Reports to Orchestrator · store-9");
			update([old, current, release, { ...managed, reportsTo: {} }]);
			expect(lines().join()).not.toContain("Reports to");
			expect(card("Checkout release")).not.toHaveTextContent("Reports go to");
			update([old, current, release, managed]);
			expect(lines()).toContain("Reports to Checkout release");
		});

		it("groups waiting workers by the starter in each heading after their manager is removed", async () => {
			const missing = { managerSessionId: "gone", reportsTo: {} };
			show([{ ...tax, ...missing }, { ...audit, ...missing }, session("other", "Other", missing)]);
			await choose(/^Group sessions/, "Team list");
			for (const name of ["Spawned by This computer/release", "Spawned by This computer/store-9", "No manager"]) {
				expect(screen.getByRole("heading", { name: `${name} · 1` })).toBeInTheDocument();
			}
		});

		it("keeps a temporarily missing worker's place but appends one that leaves and rejoins", async () => {
			const team = [current, { ...release, parentSessionId: current.id }, tax, { ...audit, managerSessionId: release.id }];
			const update = show(team);
			update(team.filter((item) => item !== tax));
			update(team);
			expect(outline().slice(-2)).toEqual(["      Confirm tax rounding", "      Audit the footer"]);
			update(team.map((item) => item.id === release.id ? { ...item, ...closed } : item));
			update(team);
			expect(outline().slice(-2)).toEqual(["      Confirm tax rounding", "      Audit the footer"]);
			update(team.map((item) => item === tax ? { ...tax, managerSessionId: current.id } : item));
			update(team);
			expect(outline().slice(-2)).toEqual(["      Audit the footer", "      Confirm tax rounding"]);
			await choose(/^Group sessions/, "Team list");
			expect(result("Audit the footer").compareDocumentPosition(result("Confirm tax rounding"))).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
			update(team.map((item) => item.id === audit.id ? { ...item, managerSessionId: undefined } : item));
			update(team);
			expect(result("Confirm tax rounding").compareDocumentPosition(result("Audit the footer"))).toBe(Node.DOCUMENT_POSITION_FOLLOWING);
		});

		it("moves only its line in My layout", async () => {
			vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
			vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
			const places = () => Object.fromEntries(screen.getAllByRole("treeitem").map((item) => [item.getAttribute("title"), [item.style.left, item.style.top]]));
			const team = [current, { ...release, parentSessionId: "store-9" }, tax, audit];
			const update = show(team);
			act(() => card("Audit the footer").focus());
			fireEvent.keyDown(card("Audit the footer"), { key: "ArrowDown", shiftKey: true });
			const before = places();

			update(team.map((item) => item.id === "audit" ? { ...item, managerSessionId: "release" } : item));
			expect(places()).toEqual(before);
			expect(card("Audit the footer")).toHaveAttribute("aria-level", "4");
			update(team);
			expect(places()).toEqual(before);
			vi.restoreAllMocks();
		});

		it("counts, folds, focuses and finds it with its new team", async () => {
			show([old, current, release, tax, { ...audit, managerSessionId: "release", status: "needs_input" }]);
			fireEvent.click(within(card("Checkout release")).getByRole("button", { name: /^Collapse / }));
			expect(card("Checkout release")).toHaveTextContent("1 Needs you");
			expect(card("Checkout release")).toHaveTextContent("1 Working");
			fireEvent.click(within(card("Checkout release")).getByRole("button", { name: /^Expand / }));

			await choose(/^Focus a team/, "Checkout release");
			await userEvent.click(card("Audit the footer"));
			const here = position();
			await userEvent.click(within(panel()!).getByRole("button", { name: "Previous result" }));
			await userEvent.click(within(panel()!).getByRole("button", { name: "Next result" }));
			expect(position()).toBe(here);

			await userEvent.click(within(await openMenu()).getByRole("menuitem", { name: "Search fleet" }));
			await userEvent.type(screen.getByRole("searchbox", { name: "Search fleet" }), "audit");
			expect((await screen.findAllByText(/^1 of /)).length).toBeGreaterThan(0);
			expect(outline().map((line) => line.trim())).toEqual(["This computer", "store-9", "Checkout release", "Audit the footer"]);
			await userEvent.click(screen.getByRole("button", { name: "Close search" }));
			act(() => card("Audit the footer").focus());
			await userEvent.keyboard("{Escape}");
			expect(panel()).not.toBeInTheDocument();

			await choose(/^Group sessions/, "Team list");
			await userEvent.click(result("Audit the footer"));
			const steps = within(within(panel()!).getByRole("navigation", { name: "Breadcrumb" })).getAllByRole("listitem").map((step) => step.textContent);
			expect(steps).toEqual(["This computer", "Orchestrator · store-9", "Checkout release", "Audit the footer"]);
		});

		it("starts a large team folded, wherever its workers were started", () => {
			const crew = Array.from({ length: 12 }, (_, index) => session(`crew-${index}`, `Crew ${index}`, from("store-9", { managerSessionId: "tax" })));
			show([current, { ...release, parentSessionId: "store-9" }, tax, ...crew]);
			expect(card("Checkout release")).toHaveAttribute("aria-expanded", "false");
			expect(card("Checkout release")).toHaveTextContent("13 Working");
		});
	});

	describe("who gets the reports", () => {
		it.each([false, true])("keeps the live receiver on the card, in details and in Team list with Show archived %s", async (archived) => {
			show([old, current, release, { ...tax, reportsTo: { sessionId: current.id } }, { ...audit, managerSessionId: release.id, ...closed }]);
			if (archived) await userEvent.click(within(await openMenu()).getByRole("menuitemcheckbox", { name: "Show archived" }));
			expect(card("Checkout release")).toHaveTextContent("Reports go to Orchestrator");
			expect(await inspect("Checkout release")).toContain("Reports go to Orchestrator · store-9");
			await choose(/^Group sessions/, "Team list");
			expect(result("Checkout release")).toHaveTextContent("Reports go to Orchestrator · store-9");
		});

		it.each([
			["a closed manager", closed, "Manager · Terminated · Reports go to Orchestrator · store-9 · Archived"],
			["a manager that exited", exited, "Manager · Working · Reports go to Orchestrator · store-9"],
		])("is said on the card of %s, and in Team list without its own receiver", async (_, state, line) => {
			show([old, current, { ...release, ...state }, tax]);
			expect(within(card("Checkout release")).getByText("Reports go to Orchestrator")).toBeInTheDocument();
			expect(card("Checkout release")).toHaveAccessibleName(/, Reports go to Orchestrator · store-9/);
			expect(await inspect("Checkout release")).toContain("Reports go to Orchestrator · store-9");
			await choose(/^Group sessions/, "Team list");
			expect(within(result("Checkout release")).getByText(line)).toBeInTheDocument();
			expect(result("Checkout release")).not.toHaveTextContent("Reports to");
		});

		it.each([
			["the one who gets them", "store-9", "Spawned by Orchestrator · store-9"],
			["somebody else", "store-1", "Spawned by Orchestrator · store-1 · Archived"],
		])("of a closed manager's team is all that is said, never who it reported to itself, with who started it: %s", async (_, parentSessionId, spawnedBy) => {
			show([old, current, { ...release, parentSessionId, ...closed }, tax]);
			const { details, status, team, all } = await everythingSaid("Checkout release");
			expect(all).not.toContain("Reports to");
			expect(details).toEqual(expect.arrayContaining([spawnedBy, "Reports go to Orchestrator · store-9"]));
			expect(status.spoken).toBe("Checkout release, Manager, Terminated, Archived");
			expect(status.text).toContain("Manager");
			expect(team).toContain("Manager · Terminated · Reports go to Orchestrator · store-9 · Archived");
		});

		it.each([
			["a manager that exited", "Checkout release", [{ ...release, ...exited }, tax]],
			["a closed worker", "Confirm tax rounding", [release, { ...tax, ...closed, managerSessionId: "store-9" }, session("copy", "Update receipt copy", from("release"))]],
		])("does not hide who %s reports to", async (_, name, team) => {
			show([old, current, ...team]);
			if (name === "Confirm tax rounding") await userEvent.click(within(await openMenu()).getByRole("menuitemcheckbox", { name: "Show archived" }));
			expect(await inspect(name)).toContain("Reports to Orchestrator · store-9");
			await choose(/^Group sessions/, "By status");
			expect(result(name)).toHaveAccessibleName(/, Reports to Orchestrator · store-9, /);
		});

		it("is said on the card of an older orchestrator that is still open, telling two of one name apart", () => {
			show([orchestrator("store-1", "Lead", 21), orchestrator("store-9", "Lead", 24), release, audit]);
			const [older, newer] = screen.getAllByRole("treeitem", { name: /^Lead/ });
			expect(outline()).toContain("    Checkout release");
			const texts = [older!, newer!].map((item) => item.textContent);
			expect(texts.filter((text) => text!.includes("Reports go to Orchestrator"))).toHaveLength(1);
			expect(texts.filter((text) => text!.includes("Reports go to"))).toHaveLength(1);
			expect(screen.getAllByRole("treeitem", { name: /, Reports go to Orchestrator · store-9/ })).toHaveLength(1);
		});

		it("is said on the card with the name of an orchestrator that has one of its own", () => {
			show([orchestrator("store-9", "Storefront lead", 24), { ...release, parentSessionId: "store-9", ...closed }, tax]);
			expect(within(card("Checkout release")).getByText("Reports go to Storefront lead")).toBeInTheDocument();
		});

		it("is said whatever a search leaves of the team", async () => {
			show([old, current, { ...release, ...exited }, tax, session("own", "Has its own", from("release", { status: "idle" }))]);
			await choose(/^Statuses/, "Idle1");
			expect(card("Checkout release")).toHaveTextContent("Reports go to Orchestrator");
		});

		it.each([
			["closed", { ...release, ...closed }],
			["exited", { ...release, ...exited }],
		])("is not said when the manager is %s and no orchestrator is open", async (_, manager) => {
			show([old, manager, { ...tax, parentSessionId: "store-1", managerSessionId: "release" }]);
			expect(await inspect("Confirm tax rounding")).toContain("Spawned by Orchestrator · store-1 · Archived");
			expect(screen.queryByText(/Reports (go )?to/)).not.toBeInTheDocument();
			await choose(/^Group sessions/, "By status");
			expect(result("Confirm tax rounding")).toHaveAccessibleName("Confirm tax rounding, Worker, Working");
			await choose(/^Group sessions/, "Team list");
			expect(screen.queryByText(/Reports (go )?to/)).not.toBeInTheDocument();
		});

		it("is the orchestrator here for a session started from another computer, and nobody without one", async () => {
			const started = session("tax", "Confirm tax rounding", from("far", { parentHostId: "box" }));
			const remoteWorkspaces = [workspace([orchestrator("far", "Box lead", 25, { hostId: "box" })], { hostId: "box" })];
			const update = show([current, started], { remoteHosts: [buildBox], remoteWorkspaces });
			expect((await inspect("Confirm tax rounding")).slice(1)).toEqual(expect.arrayContaining(["Reports to Orchestrator · store-9", "Spawned by Box lead"]));
			update([started]);
			expect(lines()).toContain("Spawned by Box lead");
			expect(lines().join()).not.toContain("Reports to");
		});

		describe("for a closed manager on another computer whose list was read", () => {
			const there: Overrides = { hostId: "box" };
			const oven = session("oven", "Watch the oven", from("release", there));
			// Started from there, and working here under the same IDs.
			const crumbs = session("crumbs", "Sweep the crumbs", from("release", { parentHostId: "box" }));
			const showBoth = (here: WorkspaceSession[], away: WorkspaceSession[]) => show([current, { ...release, parentSessionId: "store-9" }, ...here], {
				scope: undefined,
				remoteHosts: [buildBox],
				remoteWorkspaces: [workspace([
					orchestrator("store-9", "Box lead", 24, there),
					session("release", "Bakery release", from("store-9", { ...there, ...closed })),
					...away,
				], { hostId: "box" })],
			});

			it("is said by the names of that computer", async () => {
				showBoth([], [oven]);
				expect(card("Bakery release")).toHaveAccessibleName(/, Reports go to Box lead/);
				expect(card("Bakery release")).toHaveAccessibleName(/, Archived/);
				expect(await inspect("Watch the oven")).toEqual(expect.arrayContaining(["Reports to Box lead", "Spawned by Bakery release · Archived"]));
			});

			it("is left to a worker's own details when they go to the orchestrator here", async () => {
				showBoth([crumbs], []);
				expect(card("Bakery release")).not.toHaveAccessibleName(/Reports go to/);
				expect(card("Bakery release")).not.toHaveTextContent("Reports go to");
				expect(await inspect("Sweep the crumbs")).toEqual(expect.arrayContaining(["Reports to Orchestrator · store-9", "Spawned by Bakery release · Archived"]));
			});

			it.each([
				["two", [crumbs], [oven]],
				["one on another computer", [crumbs], []],
			])("leaves the closed manager without either line when its workers report to %s", async (_, here, away) => {
				showBoth(here, away);
				const { details, status, team, all } = await everythingSaid("Bakery release");
				expect(all).not.toMatch(/Reports (go )?to/);
				expect(details).toContain("Spawned by Box lead");
				expect(status.spoken).toBe("Bakery release, Manager, Terminated, Storefront, Build box, Archived");
				expect(team).toContain("Manager · Terminated · Archived");
			});

			it("is left to the workers' own details when they report to two", async () => {
				showBoth([crumbs], [oven]);
				expect(card("Bakery release")).not.toHaveAccessibleName(/Reports go to/);
				expect(await inspect("Watch the oven")).toContain("Reports to Box lead");
				expect(await inspect("Sweep the crumbs")).toContain("Reports to Orchestrator · store-9");
			});
		});

		it("names no session of this computer for a starter on another one whose list could not be read", async () => {
			const here = session("crumbs", "Sweep the crumbs", from("release", { parentHostId: "box" }));
			show([current, { ...release, parentSessionId: "store-9" }, here], { remoteHosts: [{ ...buildBox, status: "offline" }] });
			expect(card("Sweep the crumbs")).toHaveAttribute("aria-level", "2");
			expect(card("Sweep the crumbs")).toHaveTextContent("Parent's machine not connected");
			const said = await inspect("Sweep the crumbs");
			expect(said).toEqual(expect.arrayContaining(["Reports to Orchestrator · store-9", "Spawned by Build box/release", "Parent's machine not connected"]));
			expect(said.join()).not.toContain("Checkout release");
		});

		it("is not a manager Fleet cannot find: the orchestrator is, once there is one", async () => {
			const lost = session("lost", "Lost worker", from("gone"));
			const redraw = show([lost]);
			const said = await inspect("Lost worker");
			expect(said).toEqual(expect.arrayContaining(["Spawned by This computer/gone", "Parent unavailable"]));
			expect(said.join()).not.toContain("Reports to");
			await choose(/^Group sessions/, "Team list");
			expect(screen.getByRole("heading", { name: "Spawned by This computer/gone · 1" })).toBeInTheDocument();
			await choose(/^Group sessions/, "By status");
			expect(result("Lost worker")).toHaveAccessibleName("Lost worker, Worker, Working, Parent unavailable");

			redraw([current, lost]);
			expect(lines()).toEqual(expect.arrayContaining(["Reports to Orchestrator · store-9", "Spawned by This computer/gone", "Parent unavailable"]));
			expect(result("Lost worker")).toHaveAccessibleName("Lost worker, Reports to Orchestrator · store-9, Working, Parent unavailable");
			await choose(/^Group sessions/, "Team list");
			expect(screen.getByRole("heading", { name: "Reports to Orchestrator · store-9 · 1" })).toBeInTheDocument();
		});
	});

	describe("in the details and the lists", () => {
		it("says who it reports to, and on its own line who started it when that is somebody else", async () => {
			show([old, current, release, tax, { ...audit, managerSessionId: "release" }]);
			let said = await inspect("Checkout release");
			expect(said.slice(said.indexOf("Reports to Orchestrator · store-9"))[1]).toBe("Spawned by Orchestrator · store-1 · Archived");
			said = await inspect("Audit the footer");
			expect(said).toEqual(expect.arrayContaining(["Reports to Checkout release", "Spawned by Orchestrator · store-9"]));
			said = await inspect("Confirm tax rounding");
			expect(said).toContain("Reports to Checkout release");
			expect(said.join()).not.toContain("Spawned by");
		});

		it("has no such line for an orchestrator, or for a session nobody started", async () => {
			show([current, session("alone", "Old check-in")]);
			for (const name of ["store-9", "Old check-in"]) {
				const said = await inspect(name);
				expect(said.join()).not.toMatch(/Reports to|Spawned by/);
				expect(said).toContain("No recorded parent. Older sessions may predate lineage tracking.");
			}
		});

		it("names an orchestrator by its title while only one has it", async () => {
			show([orchestrator("store-1", "Lead", 21, closed), orchestrator("store-9", "Storefront lead", 24), release]);
			expect(await inspect("Checkout release")).toEqual(expect.arrayContaining(["Reports to Storefront lead", "Spawned by Lead · Archived"]));
		});

		it("uses the same names By status and in Team list", async () => {
			show([old, current, release, tax, audit]);
			await choose(/^Group sessions/, "By status");
			expect(result("Checkout release")).toHaveAccessibleName(/, Reports to Orchestrator · store-9, /);
			expect(result("Confirm tax rounding")).toHaveAccessibleName(/, Reports to Checkout release, /);
			expect(result("store-9")).toHaveAccessibleName("store-9, Orchestrator, Working");
			await choose(/^Group sessions/, "Team list");
			expect(result("Checkout release")).toHaveTextContent("Manager · Reports to Orchestrator · store-9 · Working");
		});
	});

	it("opens the session itself, not a copy with another starter", async () => {
		const onOpen = vi.fn();
		show([old, current, release], { onOpen });
		await userEvent.dblClick(card("Checkout release"));
		expect(onOpen).toHaveBeenCalledWith(expect.objectContaining({ id: "release", parentSessionId: "store-1" }), undefined, expect.objectContaining({ targetKey: fleetSessionKey("store", LOCAL_HOST, "release") }));
	});
});
