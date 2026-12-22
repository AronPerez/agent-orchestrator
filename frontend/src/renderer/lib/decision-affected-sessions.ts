import type { WorkspaceSession } from "../types/workspace";
import { findDecisionSession, type DecisionMachine, type DecisionSourceSession } from "./decision-session-target";

type AffectedSession = DecisionSourceSession & Pick<WorkspaceSession, "waitingOn">;

export function affectedDecisionSessions(machine: DecisionMachine, sessionId: string): AffectedSession[] | undefined {
	const owner = findDecisionSession(machine, sessionId)?.session as AffectedSession | undefined;
	if (machine.kind !== "ready" || !owner) return undefined;
	const sessions = new Map<string, AffectedSession>();
	for (const workspace of machine.workspaces) {
		for (const session of workspace.sessions as readonly AffectedSession[]) {
			if (!sessions.has(session.id)) sessions.set(session.id, session);
		}
	}
	const waiters = new Map<string, AffectedSession[]>();
	for (const session of sessions.values()) {
		const target = session.waitingOn?.sessionId;
		if (!target || session.isTerminated || session.status === "terminated") continue;
		const list = waiters.get(target) ?? [];
		list.push(session);
		waiters.set(target, list);
	}
	const affected = [owner];
	const seen = new Set([owner.id]);
	for (const target of affected) {
		for (const session of waiters.get(target.id) ?? []) {
			if (seen.has(session.id)) continue;
			seen.add(session.id);
			affected.push(session);
		}
	}
	return owner.isTerminated || owner.status === "terminated" ? affected.slice(1) : affected;
}
