import type { FleetReportLine, FleetSessionAddress, FleetSessionNode, FleetTreeSession } from "@aoagents/product-ui";

export type FleetTeamRow<Session extends FleetTreeSession> = { key: string; parentKey: string; node: FleetSessionNode<Session> };

export type FleetTeam<Row> = {
	key: string;
	/** The machine and project it is drawn under. */
	placeKey: string;
	/** Who leads it. Absent when the sessions report to nobody Fleet can draw. */
	lead?: Row;
	/** The workers right under the lead. A lead under this one has a team of its own. */
	members: Row[];
};

/**
 * The tree as one level of teams, in drawn order (`rows` depth first). A team that reports to another
 * follows it. Sessions with no lead here close their project, together only if they report to the same one.
 */
export function fleetTeams<Row extends FleetTeamRow<FleetTreeSession & FleetReportLine & { startedBy?: FleetSessionAddress }>>(rows: readonly Row[]): FleetTeam<Row>[] {
	const places = new Map<string, { led: Map<string, FleetTeam<Row>>; loose: Map<string, FleetTeam<Row>> }>();
	const drawn = new Set(rows.map((row) => row.key));
	let placeKey = "";
	for (const row of rows) {
		const isRoot = !drawn.has(row.parentKey);
		if (isRoot) placeKey = row.parentKey;
		const place = places.get(placeKey) ?? { led: new Map(), loose: new Map() };
		places.set(placeKey, place);
		const { role, session } = row.node;
		if (role !== "worker") {
			place.led.set(row.key, { key: row.key, placeKey, lead: row, members: [] });
			continue;
		}
		if (!isRoot) {
			place.led.get(row.parentKey)?.members.push(row);
			continue;
		}
		const { reportsToId, startedBy } = session;
		const key = JSON.stringify(reportsToId ? [placeKey, reportsToId] : [placeKey, startedBy?.machineId, startedBy?.sessionId]);
		const team = place.loose.get(key) ?? { key, placeKey, members: [] };
		team.members.push(row);
		place.loose.set(key, team);
	}
	return [...places.values()].flatMap(({ led, loose }) => [...led.values(), ...loose.values()]);
}
