import { useCallback, useMemo } from "react";
import type { DashboardSession } from "../api";
import { useExperiment } from "../experiments/store";
import { sessionHostId, type HostedOrchestrator, type HostedSession } from "../hostedRows";
import { useOrchestratorModes } from "../orchestratorMode";
import { useAppSelector } from "../store";
import { ORCHESTRATOR_V2_EXPERIMENT } from "./useOrchestratorPresentation";
import { orchestratorSession, reportReceivers, workerOwner, workerOwnerIndex, type WorkerOwner } from "./workerOwner";

const NO_OWNERS: ReadonlyMap<string, WorkerOwner> = new Map();
const NO_RECEIVERS: ReadonlyMap<string, string> = new Map();

type Rows = { allSessions: readonly HostedSession[]; allOrchestrators: readonly HostedOrchestrator[] };
let latest: { rows: Rows; receivers: ReadonlyMap<string, string> } | undefined;

/** Worked out once for each read, however many screens and rows ask. */
function selectReceivers({ allSessions, allOrchestrators }: Rows): ReadonlyMap<string, string> {
	if (latest?.rows.allSessions !== allSessions || latest.rows.allOrchestrators !== allOrchestrators) {
		latest = { rows: { allSessions, allOrchestrators }, receivers: reportReceivers(allSessions, allOrchestrators) };
	}
	return latest.receivers;
}

const sameReceivers = (a: ReadonlyMap<string, string>, b: ReadonlyMap<string, string>): boolean =>
	a === b || (a.size === b.size && [...a].every(([key, receiver]) => b.get(key) === receiver));

/** Every V2 orchestrator's session by machine; empty with the Orchestrator V2 experiment off. */
function useOrchestratorIndex(): ReadonlyMap<string, WorkerOwner> {
	const on = useExperiment(ORCHESTRATOR_V2_EXPERIMENT);
	const orchestrators = useAppSelector((state) => state.allOrchestrators);
	const modeOf = useOrchestratorModes();
	return useMemo(() => (on ? workerOwnerIndex(orchestrators, modeOf) : NO_OWNERS), [on, orchestrators, modeOf]);
}

/** Looks up the V2 orchestrator that gets a worker's reports now. */
export function useWorkerOwners(fallbackHostId: string | null | undefined): (session: DashboardSession) => WorkerOwner | undefined {
	const index = useOrchestratorIndex();
	// The same map while nobody's receiver changes, so a chat is not drawn again on every read.
	const receivers = useAppSelector((state) => (index.size ? selectReceivers(state) : NO_RECEIVERS), sameReceivers);
	return useCallback(
		(session: DashboardSession) => workerOwner(index, receivers, session, sessionHostId(session) ?? fallbackHostId ?? undefined),
		[index, receivers, fallbackHostId],
	);
}

/** Looks up the V2 orchestrator whose own session this is, as a notification names it. */
export function useOrchestratorSessions(): (hostId: string, sessionId: string | undefined) => WorkerOwner | undefined {
	const index = useOrchestratorIndex();
	return useCallback((hostId: string, sessionId: string | undefined) => orchestratorSession(index, hostId, sessionId), [index]);
}
