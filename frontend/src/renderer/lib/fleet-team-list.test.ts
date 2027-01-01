import { buildFleetTree, type FleetReportLine, type FleetSessionAddress, type FleetSessionNode, type FleetTreeSession } from "@aoagents/product-ui";
import { describe, expect, it } from "vitest";
import { fleetTeams, type FleetTeamRow } from "./fleet-team-list";

type Session = FleetTreeSession & FleetReportLine & { startedBy?: FleetSessionAddress };

function rowsOf(projects: Record<string, Session[]>): FleetTeamRow<Session>[] {
	const machine = { id: "this-computer", name: "This computer", reachable: true };
	const tree = buildFleetTree(Object.entries(projects).map(([id, sessions]) => ({ project: { id, name: id }, machine, sessions })));
	const walk = (node: FleetSessionNode<Session>, parentKey: string): FleetTeamRow<Session>[] =>
		[{ key: node.key, parentKey, node }, ...node.children.flatMap((child) => walk(child, node.key))];
	return tree.flatMap((project) => project.machines.flatMap((branch) => branch.sessions.flatMap((node) => walk(node, branch.key))));
}

const worker = (id: string, parentSessionId?: string): Session => ({
	id, kind: "worker", status: "working", parentSessionId,
	startedBy: parentSessionId ? { machineId: "this-computer", sessionId: parentSessionId } : undefined,
});
const lead = (id: string): Session => ({ id, kind: "orchestrator", status: "working" });
const drawn = (rows: FleetTeamRow<Session>[]) =>
	fleetTeams(rows).map((team) => [team.lead?.node.session.id, team.members.map((row) => row.node.session.id)]);

describe("fleetTeams", () => {
	it("puts each worker under who it reports to, a team under a team after it, and keeps the lead's own workers together", () => {
		const rows = rowsOf({ store: [lead("lead"), worker("release", "lead"), worker("tax", "release"), worker("refunds", "release"), worker("docs", "lead")] });
		expect(drawn(rows)).toEqual([["lead", ["docs"]], ["release", ["tax", "refunds"]]]);
	});

	it("closes each project with the sessions that have no manager there, apart from those whose manager is missing", () => {
		const rows = rowsOf({
			bakery: [worker("alone"), lead("baker"), worker("oven", "baker"), worker("orphan", "gone"), worker("orphan-2", "gone")],
			store: [worker("solo")],
		});
		expect(drawn(rows)).toEqual([["baker", ["oven"]], [undefined, ["alone"]], [undefined, ["orphan", "orphan-2"]], [undefined, ["solo"]]]);
		const keys = fleetTeams(rows).map((team) => team.key);
		expect(new Set(keys).size).toBe(keys.length);
		expect(new Set(fleetTeams(rows).map((team) => team.placeKey)).size).toBe(2);
	});

	it("lists sessions without a lead here together when the same session gets their reports, whoever started them", () => {
		const started = (id: string, machineId: string, reportsToId?: string | null): Session => ({ ...worker(id, "gone"), startedBy: { machineId, sessionId: "starter" }, reportsToId });
		const rows = rowsOf({ store: [started("a", "far", "lead"), started("b", "farther", "lead"), started("c", "far", null), started("d", "farther", null)] });
		expect(drawn(rows)).toEqual([[undefined, ["a", "b"]], [undefined, ["c"]], [undefined, ["d"]]]);
	});

	it("keeps every session exactly once", () => {
		const rows = rowsOf({ store: [lead("lead"), lead("second"), worker("a", "lead"), worker("b", "a"), worker("c", "b"), worker("d")] });
		const listed = fleetTeams(rows).flatMap((team) => [...(team.lead ? [team.lead] : []), ...team.members]);
		expect(listed).toHaveLength(rows.length);
		expect(new Set(listed)).toEqual(new Set(rows));
	});
});
