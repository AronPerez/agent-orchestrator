import type { WorkspaceSession } from "../types/workspace";
import { findDecisionSession, type DecisionMachine, type DecisionSourceSession } from "./decision-session-target";

type AffectedSession = DecisionSourceSession & Pick<WorkspaceSession, "waitingOn">;

export function affectedDecisionSessions(machine: DecisionMachine, sessionId: string): AffectedSession[] | undefined {
	const owner = findDecisionSession(machine, sessionId)?.session as AffectedSession | undefined;
	if (machine.kind !== "ready" || !owner) return undefined;
	const affected = [owner];
	const seen = new Set([owner.id]);
	for (const target of affected) {
		for (const workspace of machine.workspaces) {
			for (const source of workspace.sessions) {
				const session = findDecisionSession(machine, source.id)?.session as AffectedSession | undefined;
				if (!session || seen.has(session.id) || session.isTerminated || session.status === "terminated" || session.waitingOn?.sessionId !== target.id) continue;
				seen.add(session.id);
				affected.push(session);
			}
		}
	}
	return affected;
}
