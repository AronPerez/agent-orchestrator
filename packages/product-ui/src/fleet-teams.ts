import { isFleetSessionArchived, type FleetSessionAddress, type FleetSessionNode, type FleetTreeSession } from "./fleet-tree";

export type FleetReportingSession = FleetTreeSession & {
	/** The manager a person chose. Absent: the session reports to whoever started it. */
	managerSessionId?: string;
	createdAt?: string;
	activity?: string | null;
};

export type FleetReportLine = {
	/**
	 * Who gets the session's reports now, on its own computer. Null: nobody, they wait for an
	 * orchestrator to start. Absent: not known here.
	 */
	reportsToId?: string | null;
};

const isOrchestrator = (session: FleetTreeSession): boolean => session.kind === "orchestrator";
const takesReports = (session: FleetReportingSession): boolean =>
	!isFleetSessionArchived(session) && session.activity !== "exited";

/** The project's current orchestrator, picked as the service does: the newest that is open and has not exited. */
function currentOrchestrator<Session extends FleetReportingSession>(sessions: readonly Session[]): Session | undefined {
	const startedAt = (session: Session) => Date.parse(session.createdAt ?? "");
	return sessions
		.filter((session) => isOrchestrator(session) && takesReports(session))
		// The service lists the oldest first, so without a start time the later one is newer.
		.reduce<Session | undefined>((newest, session) => newest && startedAt(session) <= startedAt(newest) ? newest : session, undefined);
}

/**
 * Say for each session of one project on one computer who it is drawn under, as the
 * parent `buildFleetTree` reads, and who gets its reports now, as the service sends them.
 *
 * It is drawn under the manager it was given, otherwise under who started it. Only a closed
 * orchestrator hands its workers on, to the project's current one. Its reports go to that
 * manager while it is a worker and running, otherwise to the current orchestrator, and to
 * nobody while there is none.
 *
 * Orchestrators stay where they are and report to nobody. Sessions nobody started stay as they are.
 */
export function followFleetReports<Session extends FleetReportingSession>(
	sessions: readonly Session[],
): (Session & FleetReportLine)[] {
	const byId = new Map(sessions.map((session) => [session.id, session]));
	// Without a manager here, a session started from another computer has nobody above it on this one.
	const managerIdOf = (session: Session): string | undefined =>
		session.managerSessionId || (session.parentHostId ? undefined : session.parentSessionId);
	const current = currentOrchestrator(sessions);
	const currentId = current?.id ?? null;
	// Nobody above the current orchestrator can be drawn under it.
	const aboveCurrent = new Set<string>();
	for (let above = current; above && !aboveCurrent.has(above.id); above = byId.get(managerIdOf(above) ?? "")) aboveCurrent.add(above.id);

	return sessions.map((session) => {
		if (isOrchestrator(session)) return { ...session, reportsToId: null };
		const managerId = managerIdOf(session);
		if (!managerId) return session.parentSessionId ? { ...session, reportsToId: currentId } : session;
		const manager = byId.get(managerId);
		const drawn = { ...session, parentHostId: undefined, parentSessionId: managerId };
		if (!manager || manager === session) return drawn;
		if (!isOrchestrator(manager)) return { ...drawn, reportsToId: takesReports(manager) ? managerId : currentId };
		const moves = current && isFleetSessionArchived(manager) && !aboveCurrent.has(session.id);
		return { ...drawn, parentSessionId: moves ? current.id : managerId, reportsToId: currentId };
	});
}

/** Who gets the reports of a card's workers, when that is one session on the card's computer and not the card itself. */
export function fleetReportsGoTo<Session extends FleetTreeSession & FleetReportLine>(
	{ machineId, session, children }: FleetSessionNode<Session>,
): FleetSessionAddress | undefined {
	const receivers = new Map(children.filter((child) => !isOrchestrator(child.session)).map((child) => {
		const { reportsToId } = child.session;
		if (reportsToId === null) return ["", undefined];
		const receiver = reportsToId ? { machineId: child.machineId, sessionId: reportsToId } : { machineId, sessionId: session.id };
		return [JSON.stringify([receiver.machineId, receiver.sessionId]), receiver];
	}));
	const [receiver] = receivers.values();
	const isNeighbor = receiver?.machineId === machineId && receiver.sessionId !== session.id;
	return receivers.size === 1 && isNeighbor ? receiver : undefined;
}
