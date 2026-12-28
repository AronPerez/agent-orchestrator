import { isFleetSessionArchived, type FleetTreeSession } from "./fleet-tree";

export type FleetReportingSession = FleetTreeSession & {
	/** The manager a person chose. Absent: the session reports to whoever started it. */
	managerSessionId?: string;
	createdAt?: string;
	activity?: string | null;
};

export type FleetReportLine = {
	/** Who gets the session's reports now, on its own computer. Absent when that isn't known. */
	reportsToId?: string;
};

const isOrchestrator = (session: FleetTreeSession): boolean => session.kind === "orchestrator";

/** The project's current orchestrator, picked as the service does: the newest that is open and has not exited. */
function currentOrchestrator<Session extends FleetReportingSession>(sessions: readonly Session[]): Session | undefined {
	const startedAt = (session: Session) => Date.parse(session.createdAt ?? "");
	return sessions
		.filter((session) => isOrchestrator(session) && !isFleetSessionArchived(session) && session.activity !== "exited")
		// The service lists the oldest first, so without a start time the later one is newer.
		.reduce<Session | undefined>((newest, session) => newest && startedAt(session) <= startedAt(newest) ? newest : session, undefined);
}

/**
 * Point each session of one project on one computer at who gets its reports now,
 * for `buildFleetTree` to draw it there:
 * - the manager it was given, otherwise who started it;
 * - the project's current orchestrator when that one is a closed orchestrator;
 * - a closed manager keeps its workers, though their reports go to the current orchestrator.
 *
 * Orchestrators, and sessions started from another computer without a manager here, stay where they are.
 */
export function followFleetReports<Session extends FleetReportingSession>(
	sessions: readonly Session[],
): (Session & FleetReportLine)[] {
	const byId = new Map(sessions.map((session) => [session.id, session]));
	const managerIdOf = (session: Session): string | undefined =>
		session.managerSessionId || (session.parentHostId ? undefined : session.parentSessionId);
	const current = currentOrchestrator(sessions);
	// Nobody above the current orchestrator can be drawn under it.
	const aboveCurrent = new Set<string>();
	for (let above = current; above && !aboveCurrent.has(above.id); above = byId.get(managerIdOf(above) ?? "")) aboveCurrent.add(above.id);

	return sessions.map((session) => {
		const managerId = managerIdOf(session);
		if (!managerId || isOrchestrator(session)) return session;
		const manager = byId.get(managerId);
		const line = { ...session, parentHostId: undefined, parentSessionId: managerId };
		if (!manager || manager === session) return line;
		if (!isFleetSessionArchived(manager)) return { ...line, reportsToId: managerId };
		if (!current) return line;
		const moves = isOrchestrator(manager) && !aboveCurrent.has(session.id);
		return { ...line, parentSessionId: moves ? current.id : managerId, reportsToId: current.id };
	});
}
