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

/** The session it was given, else whoever started it. Nobody when that was on another computer. */
const managerIdOf = (session: FleetReportingSession): string | undefined =>
	session.managerSessionId || (session.parentHostId ? undefined : session.parentSessionId);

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

/** Who gets the reports of a card's workers, when that is one session and not the card itself. */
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
	const isCard = receiver?.machineId === machineId && receiver.sessionId === session.id;
	return receivers.size === 1 && !isCard ? receiver : undefined;
}

/**
 * Who gets the reports of each worker now, by the worker's ID, on the workers' own computer.
 * Takes every open session of one project there: a manager that is not among them counts as closed.
 */
export function fleetReportReceivers(sessions: readonly FleetReportingSession[]): Map<string, string> {
	const open = new Set(sessions.map((session) => session.id));
	const current = currentOrchestrator(sessions);
	return new Map(followFleetReports(sessions).flatMap(({ id, kind, parentSessionId, reportsToId }) => {
		if (kind === "orchestrator" || !parentSessionId) return [];
		const receiver = reportsToId ?? (open.has(parentSessionId) ? parentSessionId : current?.id);
		return receiver ? [[id, receiver] as const] : [];
	}));
}

export type FleetManagerChoices<Session> = {
	/** The manager it has now, on its own computer. */
	managerId?: string;
	choices: { session: Session; /** It has open workers already. */ manages: boolean }[];
	/** How many open sessions below it move with it. */
	comingAlong: number;
};

/**
 * Who a session can be moved to: the open sessions of its project on its computer, without itself
 * and without anybody below it, which the service refuses. Closed sessions are not offered, but
 * they are needed among `sessions` to know who is below. The orchestrator comes first, then managers.
 */
export function fleetManagerChoices<Session extends FleetReportingSession>(
	sessionId: string,
	sessions: readonly Session[],
): FleetManagerChoices<Session> {
	const below = new Set([sessionId]);
	for (let size = 0; size !== below.size;) {
		size = below.size;
		for (const session of sessions) if (below.has(managerIdOf(session) ?? "")) below.add(session.id);
	}
	const open = sessions.filter((session) => !isFleetSessionArchived(session));
	const managers = new Set(open.map(managerIdOf));
	const rank = ({ session, manages }: { session: Session; manages: boolean }) => isOrchestrator(session) ? 0 : manages ? 1 : 2;
	const drawn = followFleetReports(sessions).find((session) => session.id === sessionId);
	return {
		managerId: drawn?.parentHostId ? undefined : drawn?.parentSessionId,
		choices: open
			.filter((session) => !below.has(session.id))
			.map((session) => ({ session, manages: managers.has(session.id) }))
			.sort((left, right) => rank(left) - rank(right)),
		comingAlong: open.filter((session) => below.has(session.id) && session.id !== sessionId).length,
	};
}
