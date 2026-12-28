// The V2 orchestrator that gets a worker's reports, for the board's "by {name}".
import { fleetReportReceivers } from "../../../product-ui/src/fleet-teams";
import { isArchived } from "../agentsView";
import type { DashboardSession } from "../api";
import { allLiveOrchestrators, mobileFleetScopes, mobileFleetSessions } from "../fleet-tree-model";
import { hostedRowKey, type HostedOrchestrator, type HostedSession } from "../hostedRows";
import type { OrchestratorMode } from "../orchestratorMode";
import { orchestratorPresentation } from "./identity";

export type WorkerOwner = { sessionId: string; name: string; look: string };

/** The session that gets each open worker's reports now, by the worker's host and session id. Null while they wait. */
export type ReportReceivers = ReadonlyMap<string, string | null>;

/** Each V2 orchestrator's session on each machine, by host and session id. */
export function workerOwnerIndex(orchestrators: readonly HostedOrchestrator[], modeOf: (hostId: string) => OrchestratorMode): ReadonlyMap<string, WorkerOwner> {
	const index = new Map<string, WorkerOwner>();
	for (const orchestrator of allLiveOrchestrators(orchestrators)) {
		const shown = orchestratorPresentation(modeOf(orchestrator.hostId), orchestrator.projectName, orchestrator.identity);
		if (shown.kind === "orchestrator") index.set(hostedRowKey(orchestrator.hostId, orchestrator.id), { sessionId: orchestrator.id, name: shown.name, look: shown.look });
	}
	return index;
}

export function reportReceivers(sessions: readonly HostedSession[], orchestrators: readonly HostedOrchestrator[]): ReportReceivers {
	const rows = mobileFleetSessions(sessions.filter((session) => !isArchived(session)), allLiveOrchestrators(orchestrators));
	return new Map([...mobileFleetScopes(rows).values()].flatMap((project) =>
		[...fleetReportReceivers(project)].map(([id, receiver]) => [hostedRowKey(project[0]!.hostId, id), receiver] as const)));
}

type Rows = { allSessions: readonly HostedSession[]; allOrchestrators: readonly HostedOrchestrator[] };
let latest: { rows: Rows; receivers: ReportReceivers } | undefined;

/** `reportReceivers` of the board, worked out once for each read, however many screens and rows ask. */
export function currentReportReceivers({ allSessions, allOrchestrators }: Rows): ReportReceivers {
	if (latest?.rows.allSessions !== allSessions || latest.rows.allOrchestrators !== allOrchestrators) {
		latest = { rows: { allSessions, allOrchestrators }, receivers: reportReceivers(allSessions, allOrchestrators) };
	}
	return latest.receivers;
}

/** The session that gets this worker's reports, on its own machine, or for a closed worker the one that had them last. */
export function workerReceiver(receivers: ReportReceivers, session: DashboardSession, hostId: string): string | null | undefined {
	const receiver = receivers.get(hostedRowKey(hostId, session.id));
	if (receiver !== undefined) return receiver;
	// A closed worker is not among the receivers.
	return session.managerSessionId || (session.parentHostId ? undefined : session.parentSessionId);
}

/**
 * The orchestrator that gets this worker's reports, on its own machine. None
 * for one the user started, whose reports wait or go to another worker, or on a V1 machine.
 */
export function workerOwner(
	index: ReadonlyMap<string, WorkerOwner>,
	receivers: ReportReceivers,
	session: DashboardSession,
	hostId: string | undefined,
): WorkerOwner | undefined {
	if (!hostId) return undefined;
	const receiver = workerReceiver(receivers, session, hostId);
	return receiver ? index.get(hostedRowKey(hostId, receiver)) : undefined;
}

/** The V2 orchestrator whose own session this is. */
export function orchestratorSession(index: ReadonlyMap<string, WorkerOwner>, hostId: string, sessionId: string | undefined): WorkerOwner | undefined {
	return sessionId ? index.get(hostedRowKey(hostId, sessionId)) : undefined;
}
