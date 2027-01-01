import { describe, expect, it } from "vitest";
import { fleetManagerChoices, fleetReportReceivers, fleetReportsGoTo, followFleetReports, type FleetReportingSession } from "./fleet-teams";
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
const goTo = (sessions: FleetReportingSession[], id: string, there: FleetReportingSession[] = [], showArchived = false) => {
	const [project] = buildFleetTree([["mac", sessions], ["box", there]].map(([machine, items]) => ({
		project: { id: "store", name: "Store" },
		projectLinkId: "store",
		machine: { id: machine as string, name: machine as string, reachable: true },
		sessions: followFleetReports(items as FleetReportingSession[]),
	})), { showArchived });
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

	it("keeps a worker whose manager no longer exists where it is, and names the current orchestrator, which gets its reports", () => {
		const sessions = [old, current, worker("a", "gone"), worker("b", "current", { managerSessionId: "gone" })];
		for (const id of ["a", "b"]) {
			expect(lineOf(sessions, id)).toEqual({ under: "gone", reportsTo: "current" });
			expect(lineOf(sessions.filter((session) => session !== current), id)).toEqual({ under: "gone", reportsTo: null });
		}
		expect(drawn(sessions)).toEqual(["current", "a ?", "b ?"]);
	});

	it("keeps a session that is its own parent as one with an unavailable parent", () => {
		const sessions = [current, worker("c", "c")];
		expect(lineOf(sessions, "c")).toEqual({ under: "c", reportsTo: undefined });
		expect(drawn(sessions)).toEqual(["current", "c ?"]);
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

describe("followFleetReports with what the service says", () => {
	const exited = { activity: "exited" };
	const to = (sessionId?: string) => ({ reportsTo: { sessionId } });
	/**
	 * The situations of the service's own test, each with a manager "lead" that started "task". `said` is
	 * who the service names there, null for nobody, and `older` what a service without the field leaves us to say.
	 */
	const situations: [string, { lead?: Partial<FleetReportingSession>; task?: Partial<FleetReportingSession>; others?: FleetReportingSession[]; said: string | null; older?: string | null }][] = [
		["a manager in a chat", { said: "lead" }],
		["a manager in another project", { others: [current], said: "lead", older: "current" }],
		["a terminal that cannot confirm", { said: "current", older: "lead" }],
		["a terminal that is starting", { said: "current", older: "lead" }],
		["a manager that has exited", { lead: exited, said: "current" }],
		["a closed manager", { lead: closed, said: "current" }],
		["a manager that no longer exists", { others: [current], said: "current" }],
		["an older orchestrator", { lead: { kind: "orchestrator", createdAt: MONDAY }, said: "current" }],
		["started from another computer", { task: { parentHostId: "box" }, said: "current" }],
		["a closed manager and no orchestrator", { lead: closed, others: [old, worker("lead", undefined, closed)], said: null }],
		["a subagent", { said: "lead" }],
		["a subagent of a session that no longer exists", { others: [current], said: "current" }],
		["a subagent of a closed session", { lead: closed, said: null, older: "current" }],
		["a subagent of a session that exited", { lead: exited, said: null, older: "current" }],
		["a subagent of a terminal that cannot confirm", { said: null, older: "lead" }],
	];

	it.each(situations)("names who the service names, and keeps its own rule for an older one: %s", (_what, { lead, task, others, said, older = said }) => {
		const above = others ?? [current, worker("lead", undefined, lead)];
		const without = [...above, worker("task", "lead", task)];
		const withField = [...above, worker("task", "lead", { ...task, ...to(said ?? undefined) })];
		expect(lineOf(without, "task").reportsTo).toBe(older);
		expect(lineOf(withField, "task").reportsTo).toBe(said);
		// The field never moves a card.
		expect({ ...lineOf(withField, "task"), reportsTo: older }).toEqual(lineOf(without, "task"));
		expect(drawn(withField)).toEqual(drawn(without));
	});

	it("shows nobody for a worker that nobody started and nobody manages, though the service names the orchestrator", () => {
		const alone = worker("alone", undefined, to("current"));
		expect(followFleetReports([current, alone])[1]).toBe(alone);
		expect(fleetReportReceivers([current, alone]).size).toBe(0);
	});

	it("says that an orchestrator reports to nobody, also when it carries the field", () => {
		expect(lineOf([current, { ...orchestrator("first", MONDAY), ...to("current") }], "first").reportsTo).toBeNull();
	});

	it("moves the workers of a closed orchestrator to the current one, whoever gets their reports", () => {
		expect(lineOf([old, current, worker("task", "old", to())], "task")).toEqual({ under: "current", reportsTo: null });
	});

	it("does not go by the field of a closed session, whose copy can be older than the list", () => {
		const sessions = [old, current, worker("lead", "old", closed), worker("inner", "lead", { ...closed, ...to("old") }), worker("task", "inner")];
		expect(lineOf(sessions, "inner").reportsTo).toBe("current");
		expect(goTo(sessions, "lead")).toBe("current");
	});

	it("names a receiver that is not in the list", () => {
		expect(lineOf([worker("lead"), worker("task", "lead", to("unlisted"))], "task")).toEqual({ under: "lead", reportsTo: "unlisted" });
	});

	it("says on the card of a running manager that cannot take a message where its workers' reports go", () => {
		const team = (...receivers: (string | undefined)[]) => [current, worker("lead", "current"), ...receivers.map((id, index) => worker(`task ${index}`, "lead", to(id)))];
		expect(goTo(team("current", "current"), "lead")).toBe("current");
		expect(goTo(team("lead", "lead"), "lead")).toBeUndefined();
		expect(goTo(team(undefined, undefined), "lead")).toBeUndefined();
		// Different ones: nobody is named.
		expect(goTo(team("current", "lead"), "lead")).toBeUndefined();
		expect(goTo(team("current", undefined), "lead")).toBeUndefined();
	});

	it("goes by each computer's own service when only one of them says it", () => {
		const team = (extra?: Partial<FleetReportingSession>) => [current, worker("lead", "current"), worker("task", "lead", extra)];
		expect(goTo(team(to("current")), "lead", [orchestrator("there", MONDAY), worker("boss", "there"), worker("other", "boss")])).toBe("current");
		expect(goTo([current, worker("boss", "current"), worker("other", "boss")], "lead", team(to("current")))).toBe("current");
		expect(goTo(team(), "lead", [orchestrator("there", MONDAY), worker("boss", "there"), worker("other", "boss", to("there"))])).toBeUndefined();
	});

	it("lists the receivers the service names", () => {
		expect(Object.fromEntries(fleetReportReceivers([
			current, worker("lead", "current", to("current")), worker("a", "lead", to("current")), worker("b", "lead", to()), worker("c", "lead"),
			worker("alone", undefined, to("current")),
		]))).toEqual({ lead: "current", a: "current", b: null, c: "lead" });
	});
});

describe("fleetReportsGoTo", () => {
	const manager = (extra: Partial<FleetReportingSession> = {}) => [current, worker("lead", "current", extra), worker("a", "lead"), worker("b", "lead")];

	it("names the one who gets the reports of a card's workers when that is not the card", () => {
		expect(goTo(manager(closed), "lead")).toBe("current");
		expect(goTo(manager({ activity: "exited" }), "lead")).toBe("current");
		expect(goTo([orchestrator("first", MONDAY), current, worker("a", "first")], "first")).toBe("current");
	});

	it("uses the open workers' receiver unless all workers are archived", () => {
		const archived = worker("b", "lead", closed);
		const live = worker("a", "lead", { reportsTo: { sessionId: current.id } });
		expect(goTo([current, worker("lead", "current"), live, archived], "lead", [], true)).toBe("current");
		expect(goTo([current, worker("lead", "current", closed), archived], "lead", [], true)).toBe("current");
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

describe("fleetManagerChoices", () => {
	const choicesFor = (id: string, sessions: FleetReportingSession[]) => {
		const { managerId, choices, comingAlong } = fleetManagerChoices(id, sessions);
		return { managerId, ids: choices.map(({ session }) => session.id), managing: choices.filter(({ manages }) => manages).map(({ session }) => session.id), comingAlong };
	};

	it("offers open workers and orchestrators, the orchestrator first and then those with workers", () => {
		expect(choicesFor("Task", [
			worker("Task", "current"), worker("Alone", "current"), worker("Closed", "current", closed), old,
			worker("Release", "current"), worker("Tax", "Release"), worker("Left alone", "current"), worker("Gone", "Left alone", closed), current,
		])).toEqual({ managerId: "current", ids: ["current", "Release", "Alone", "Tax", "Left alone"], managing: ["current", "Release"], comingAlong: 0 });
	});

	it("leaves out the session and everyone below it, through a closed one too, and counts the open ones that come along", () => {
		expect(choicesFor("Release", [
			current, worker("Release", "current"), worker("Tax", "Release"), worker("Closed", "Release", closed), worker("Refunds", "Closed"),
			worker("Moved in", "Reporting", { managerSessionId: "Tax" }), worker("Moved out", "Release", { managerSessionId: "Reporting" }), worker("Reporting", "current"),
		])).toEqual({ managerId: "current", ids: ["current", "Reporting", "Moved out"], managing: ["current", "Reporting"], comingAlong: 3 });
	});

	it("does not offer an orchestrator that the session started, as the service would refuse it", () => {
		expect(choicesFor("Lead", [worker("Lead"), orchestrator("current", TUESDAY, { parentSessionId: "Lead" }), worker("Task", "current")]).ids).toEqual([]);
	});

	it("offers the current orchestrator only, and an older open one just to the workers it still has", () => {
		const older = orchestrator("older", MONDAY);
		const sessions = [older, current, worker("Kept", "older"), worker("Given", "current", { managerSessionId: "older" }), worker("Task", "current"), worker("Closed's", "old"), old];
		expect(choicesFor("Task", sessions).ids).toEqual(["current", "Kept", "Given", "Closed's"]);
		expect(choicesFor("Closed's", sessions).ids).toEqual(["current", "Kept", "Given", "Task"]);
		expect(choicesFor("Kept", sessions)).toMatchObject({ managerId: "older", ids: ["older", "current", "Given", "Task", "Closed's"] });
		expect(choicesFor("Given", sessions)).toMatchObject({ managerId: "older", ids: ["older", "current", "Kept", "Task", "Closed's"] });
	});

	it("still offers an orchestrator that has exited while no other one runs", () => {
		expect(choicesFor("Task", [{ ...current, activity: "exited" }, worker("Release", "current"), worker("Task", "Release")]).ids).toEqual(["current", "Release"]);
	});

	it("names the manager it has now: the chosen one, also when that has exited, or the orchestrator that replaced a closed one", () => {
		const Release = worker("Release", "current", { activity: "exited" });
		expect(choicesFor("Task", [current, Release, worker("Task", "current", { managerSessionId: "Release" })]).managerId).toBe("Release");
		expect(choicesFor("Task", [old, current, worker("Task", "old")]).managerId).toBe("current");
		expect(choicesFor("Task", [current, worker("Task", "far", { parentHostId: "mac" })]).managerId).toBeUndefined();
		expect(choicesFor("Task", [current, worker("Task")]).managerId).toBeUndefined();
	});

	it("ends when managers form a loop, and offers everyone for a session it does not know", () => {
		expect(choicesFor("a", [worker("a", "b"), worker("b", "a"), current]).ids).toEqual(["current"]);
		expect(choicesFor("gone", [current, worker("Task", "current")]).ids).toEqual(["current", "Task"]);
	});
});

describe("fleetReportReceivers", () => {
	const receivers = (...sessions: FleetReportingSession[]) => Object.fromEntries(fleetReportReceivers(sessions));

	it("says who gets each worker's reports now, not who started it", () => {
		expect(receivers(
			current, worker("Release", "current"), worker("Tax", "Release"),
			worker("Moved", "Release", { managerSessionId: "current" }), worker("Moved away", "current", { managerSessionId: "Release" }),
			worker("Exited", "current", { activity: "exited" }), worker("Left", "Exited"),
			worker("Far", "far", { parentHostId: "mac" }), worker("Own"),
		)).toEqual({ Release: "current", Tax: "Release", Moved: "current", "Moved away": "Release", Exited: "current", Left: "current", Far: "current" });
	});

	it("counts a manager that is not listed as closed", () => {
		expect(receivers(current, worker("Task", "closed one"))).toEqual({ Task: "current" });
		expect(receivers(worker("Task", "closed one"))).toEqual({ Task: null });
	});

	it("says nobody while the reports wait for an orchestrator", () => {
		const exited = { ...current, activity: "exited" };
		expect(receivers(
			exited, worker("Release", "current"), worker("Tax", "Release"),
			worker("Far", "far", { parentHostId: "mac" }), worker("Own"),
		)).toEqual({ Release: null, Tax: "Release", Far: null });
	});
});
