import type { components } from "../../../api/schema";
import type { DecisionCall } from "../../lib/decision-inbox";
import type { WorkspaceSession } from "../../types/workspace";

// What the dialog may say about a confirmed swarm: only what the task route,
// the sessions it names and their open decisions show.

export type SwarmTaskStatus = Pick<components["schemas"]["TaskStatusResponse"], "status" | "reason" | "sessionIds">;

export type SwarmProgress = {
	phase: "inProgress" | "partly" | "waiting" | "answered" | "failed";
	/** The route's own words, only for a failed turn. */
	reason?: string;
	workers: WorkspaceSession[];
	working: number;
	couldNotStart: number;
	decision?: { id: string; title: string; worker: string };
};

/**
 * The worker the route fails a swarm for, as its reason names it: the first of the
 * current attempt that failed. Absent when the orchestrator's own turn failed.
 */
export function failedWorker(task: SwarmTaskStatus | undefined): { id: string; reason: string } | undefined {
	const named = task?.status === "failed" ? /^worker (\S+) failed: (.*)$/s.exec(task.reason) : null;
	return named ? { id: named[1]!, reason: named[2]! } : undefined;
}

export function describeSwarm(
	task: SwarmTaskStatus | undefined,
	sessions: readonly WorkspaceSession[],
	calls: readonly DecisionCall[],
): SwarmProgress {
	// The first session holds the goal; the rest are the workers it started.
	const known = new Map(sessions.map((session) => [session.id, session]));
	const named = (task?.sessionIds.slice(1) ?? []).flatMap((id) => known.get(id) ?? []);
	const workers = named.filter((session) => session.provisionState !== "failed");
	const facts = {
		workers,
		working: workers.filter((session) => session.status === "working").length,
		couldNotStart: named.length - workers.length,
	};

	// A call that can wait does not stop its worker, so the swarm is not waiting on it.
	const call = calls.find((entry) => entry.urgency === "blocking" && workers.some((worker) => worker.id === entry.ownerSessionId));
	if (call) {
		const worker = known.get(call.ownerSessionId)!.title;
		return { ...facts, phase: "waiting", decision: { id: call.id, title: call.title, worker } };
	}
	if (task?.status === "failed" && !failedWorker(task)) return { ...facts, phase: "failed", reason: task.reason };
	if (facts.couldNotStart > 0 && workers.length > 0) return { ...facts, phase: "partly" };
	if (task?.status === "done" || task?.status === "failed") return { ...facts, phase: "answered" };
	return { ...facts, phase: "inProgress" };
}
