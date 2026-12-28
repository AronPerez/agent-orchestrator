import { describe, expect, it } from "vitest";
import { fleetReportsGoTo, followFleetReports, type FleetReportingSession } from "./fleet-teams";
import { buildFleetTree, flattenFleetSessions } from "./fleet-tree";

const worker = (id: string, parentSessionId?: string, extra: Partial<FleetReportingSession> = {}): FleetReportingSession => ({
	id,
	parentSessionId,
	kind: "worker",
	status: "working",
	...extra,
});
const orchestrator = (id: string, createdAt?: string, extra: Partial<FleetReportingSession> = {}): FleetReportingSession => ({
	id,
	kind: "orchestrator",
	status: "working",
	createdAt,
	...extra,
});
const closed = { status: "terminated", isTerminated: true } as const;
const MONDAY = "2026-12-21T09:00:00Z";
const TUESDAY = "2026-12-22T09:00:00Z";
const old = orchestrator("old", MONDAY, closed);
const current = orchestrator("current", TUESDAY);

/** Under whom a session is drawn, and who gets its reports. */
const lineOf = (sessions: FleetReportingSession[], id: string) => {
	const { parentHostId, parentSessionId, reportsToId } = followFleetReports(sessions).find((session) => session.id === id)!;
	return { host: parentHostId, under: parentSessionId, reportsTo: reportsToId };
};

/** The tree as drawn: each session after everyone above it. */
const drawn = (sessions: FleetReportingSession[]) => {
	const [project] = buildFleetTree([{
		project: { id: "store", name: "Store" },
		machine: { id: "mac", name: "Mac", reachable: true },
		sessions: followFleetReports(sessions),
	}]);
	return flattenFleetSessions(project!.machines[0]!.sessions, new Set())
		.map(({ node, depth }) => `${"  ".repeat(depth)}${node.session.id}${node.parentUnavailable ? " ?" : ""}`);
};

/** What the card of `id` says about its workers' reports, in a project whose other computer is "box". */
const goTo = (sessions: FleetReportingSession[], id: string, there: FleetReportingSession[] = []) => {
	const [project] = buildFleetTree([["mac", sessions], ["box", there]].map(([machine, items]) => ({
		project: { id: "store", name: "Store" },
		projectLinkId: "store",
		machine: { id: machine as string, name: machine as string, reachable: true },
		sessions: followFleetReports(items as FleetReportingSession[]),
	})));
	const nodes = project!.machines.flatMap((machine) => flattenFleetSessions(machine.sessions, new Set()).map(({ node }) => node));
	return fleetReportsGoTo(nodes.find((node) => node.session.id === id)!)?.sessionId;
};

describe("followFleetReports", () => {
	it("draws a session under the manager it was given, otherwise under who started it", () => {
		const sessions = [current, worker("lead", "current"), worker("started", "current"), worker("moved", "current", { managerSessionId: "lead" })];
		expect(lineOf(sessions, "started")).toEqual({ under: "current", reportsTo: "current" });
		expect(lineOf(sessions, "moved")).toEqual({ under: "lead", reportsTo: "lead" });
	});

	it("moves the workers of a closed orchestrator to the project's current one", () => {
		const sessions = [old, current, worker("lead", "old"), worker("task", "lead")];
		expect(lineOf(sessions, "lead")).toEqual({ under: "current", reportsTo: "current" });
		expect(lineOf(sessions, "task")).toEqual({ under: "lead", reportsTo: "lead" });
		expect(drawn(sessions)).toEqual(["current", "  lead", "    task"]);
	});

	it("also moves a worker whose chosen manager is a closed orchestrator", () => {
		expect(lineOf([old, current, worker("lead", "current"), worker("task", "lead", { managerSessionId: "old" })], "task"))
			.toEqual({ under: "current", reportsTo: "current" });
	});

	it("leaves the workers of a closed orchestrator there when the project has no current one", () => {
		const exited = orchestrator("exited", TUESDAY, { activity: "exited" });
		expect(lineOf([old, worker("task", "old")], "task")).toEqual({ under: "old", reportsTo: null });
		expect(lineOf([old, exited, worker("task", "old")], "task")).toEqual({ under: "old", reportsTo: null });
		expect(lineOf([exited, worker("task", "exited")], "task")).toEqual({ under: "exited", reportsTo: null });
	});

	it("takes the newest orchestrator that is open and has not exited", () => {
		const newest = orchestrator("newest", "2026-12-24T09:00:00.5Z");
		const second = orchestrator("second", "2026-12-24T09:00:00Z");
		const exited = orchestrator("exited", "2026-12-25T09:00:00Z", { activity: "exited" });
		const ended = orchestrator("ended", "2026-12-26T09:00:00Z", closed);
		for (const others of [[newest, second, current], [current, second, newest]]) {
			expect(lineOf([old, ...others, exited, ended, worker("task", "old")], "task")).toMatchObject({ under: "newest" });
		}
	});

	it("goes by the list's order, oldest first, when a start time is missing", () => {
		expect(lineOf([old, orchestrator("first"), orchestrator("last"), worker("task", "old")], "task")).toMatchObject({ under: "last" });
	});

	it("leaves a worker under the open orchestrator that started it, though the newest one gets its reports", () => {
		const sessions = [orchestrator("first", MONDAY), current, worker("a", "first"), worker("b", "current")];
		expect(lineOf(sessions, "a")).toEqual({ under: "first", reportsTo: "current" });
		expect(drawn(sessions)).toEqual(["first", "  a", "current", "  b"]);
	});

	it("leaves a worker under an orchestrator that has exited but is not closed", () => {
		const exited = orchestrator("first", MONDAY, { activity: "exited" });
		expect(lineOf([exited, current, worker("a", "first")], "a")).toEqual({ under: "first", reportsTo: "current" });
	});

	it("keeps an exited manager's workers under it, and sends their reports there again once it is back", () => {
		const team = (activity: string) => [current, worker("lead", "current", { activity }), worker("a", "lead")];
		expect(lineOf(team("exited"), "a")).toEqual({ under: "lead", reportsTo: "current" });
		expect(lineOf(team("active"), "a")).toEqual({ under: "lead", reportsTo: "lead" });
		expect(lineOf(team("exited").slice(1), "a")).toEqual({ under: "lead", reportsTo: null });
	});

	it("keeps the workers of a closed manager together under it, and says who gets their reports", () => {
		const sessions = [old, current, worker("lead", "old", closed), worker("a", "lead"), worker("b", "current", { managerSessionId: "lead" })];
		expect(lineOf(sessions, "a")).toEqual({ under: "lead", reportsTo: "current" });
		expect(lineOf(sessions, "b")).toEqual({ under: "lead", reportsTo: "current" });
		expect(lineOf(sessions.filter(({ id }) => id !== "current"), "a")).toEqual({ under: "lead", reportsTo: null });
		expect(drawn(sessions)).toEqual(["current", "  lead", "    a", "    b"]);
	});

	it("drops a closed manager with its last worker", () => {
		expect(drawn([current, worker("lead", "current", closed), worker("a", "lead", closed)])).toEqual(["current"]);
	});

	it("leaves a session started from another computer under who started it, unless it was given a manager", () => {
		const remote = { parentHostId: "box" };
		const sessions = [current, worker("lead", "current"), worker("there", "lead", remote), worker("here", "lead", { ...remote, managerSessionId: "current" })];
		expect(lineOf(sessions, "there")).toEqual({ host: "box", under: "lead", reportsTo: "current" });
		expect(lineOf(sessions.slice(1), "there")).toEqual({ host: "box", under: "lead", reportsTo: null });
		expect(lineOf(sessions, "here")).toEqual({ host: undefined, under: "current", reportsTo: "current" });
	});

	it("keeps an ID that points at nothing, or at the session itself, as an unavailable parent", () => {
		const sessions = [current, worker("a", "gone"), worker("b", "current", { managerSessionId: "gone" }), worker("c", "c")];
		expect(lineOf(sessions, "b")).toEqual({ under: "gone", reportsTo: undefined });
		expect(drawn(sessions)).toEqual(["current", "a ?", "b ?", "c ?"]);
	});

	it("leaves a session that nobody started and nobody manages where it is", () => {
		const alone = worker("alone");
		expect(followFleetReports([old, current, alone])[2]).toBe(alone);
	});

	it("leaves orchestrators where they are, also the one a closed orchestrator started", () => {
		const next = orchestrator("next", TUESDAY, { parentSessionId: "old" });
		expect(drawn([old, next, worker("task", "old")])).toEqual(["old", "  next", "    task"]);
		expect(lineOf([old, next], "next")).toEqual({ under: "old", reportsTo: null });
	});

	it("does not draw the current orchestrator under its own worker", () => {
		const next = orchestrator("next", TUESDAY, { parentSessionId: "starter" });
		const sessions = [old, next, worker("starter", "old"), worker("task", "old")];
		expect(lineOf(sessions, "starter")).toEqual({ under: "old", reportsTo: "next" });
		expect(drawn(sessions)).toEqual(["old", "  starter", "    next", "      task"]);
	});

	it("draws every session of a loop in old data once", () => {
		const sessions = [current, worker("a", "b"), worker("b", "a"), worker("c", "a", { managerSessionId: "b" })];
		expect(drawn(sessions).map((line) => line.replace(" ?", "").trim()).sort()).toEqual(["a", "b", "c", "current"]);
		const looped = orchestrator("looped", TUESDAY, { parentSessionId: "a" });
		expect(drawn([looped, worker("a", "b"), worker("b", "a")])).toHaveLength(3);
	});
});

describe("fleetReportsGoTo", () => {
	const manager = (extra: Partial<FleetReportingSession> = {}) => [current, worker("lead", "current", extra), worker("a", "lead"), worker("b", "lead")];

	it("names the one who gets the reports of a card's workers when that is not the card", () => {
		expect(goTo(manager(closed), "lead")).toBe("current");
		expect(goTo(manager({ activity: "exited" }), "lead")).toBe("current");
		expect(goTo([orchestrator("first", MONDAY), current, worker("a", "first")], "first")).toBe("current");
	});

	it("says nothing for a card that gets them itself, or has no workers", () => {
		expect(goTo(manager(), "lead")).toBeUndefined();
		expect(goTo(manager(closed), "current")).toBeUndefined();
		expect(goTo(manager(closed), "a")).toBeUndefined();
		expect(goTo(manager(closed).slice(1), "lead")).toBeUndefined();
		expect(goTo([orchestrator("only", MONDAY, { activity: "exited" }), worker("a", "only")], "only")).toBeUndefined();
	});

	it("says nothing when its workers' reports go to different sessions", () => {
		const away = worker("away", "lead", { parentHostId: "mac" });
		const there = orchestrator("there", MONDAY);
		expect(goTo(manager(), "lead", [there, away])).toBeUndefined();
		expect(goTo(manager(closed), "lead", [there, away])).toBeUndefined();
		expect(goTo(manager(closed).slice(1), "lead", [there, away])).toBeUndefined();
	});

	it("says nothing about a receiver on another computer, also when its ID is the same as one here", () => {
		const away = worker("away", "lead", { parentHostId: "mac" });
		expect(goTo([current, worker("lead", "current")], "lead", [orchestrator("there", MONDAY), away])).toBeUndefined();
		expect(goTo([current, worker("lead", "current")], "lead", [orchestrator("current", MONDAY), away])).toBeUndefined();
		expect(goTo([current, worker("lead", "current")], "lead", [orchestrator("lead", MONDAY), away])).toBeUndefined();
	});

	it("leaves out an orchestrator drawn under the card, which reports to nobody", () => {
		const next = orchestrator("next", TUESDAY, { parentSessionId: "first" });
		expect(goTo([orchestrator("first", MONDAY), next, worker("a", "first")], "first")).toBe("next");
	});
});
