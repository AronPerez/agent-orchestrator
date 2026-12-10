import type { BacklogTask } from "../hooks/useBacklog";
import type { WorkspaceSession } from "../types/workspace";

// The daemon's launch grace: a new session reads idle until its first turn.
const LAUNCH_GRACE_MS = 2 * 60_000;
const MID_TASK = new Set(["active", "waiting_input", "blocked"]);

/**
 * The sessions holding one of a project's backlog slots, by the daemon's own
 * rule (CountActiveBacklogSessions): a running task whose session is live and
 * here, and mid-task or just launched. Worked out here so an older daemon needs
 * nothing new. A hibernated session is always idle, so it needs no check.
 */
export function slotHolders(tasks: readonly BacklogTask[], sessions: readonly WorkspaceSession[], now: number): Set<string> {
	const byId = new Map(sessions.map((session) => [session.id, session]));
	const holders = new Set<string>();
	for (const task of tasks) {
		const session = task.status === "running" && task.sessionId ? byId.get(task.sessionId) : undefined;
		if (!session || session.isTerminated || session.movedTo) continue;
		const justLaunched = Boolean(task.startedAt) && now - Date.parse(task.startedAt!) < LAUNCH_GRACE_MS;
		if (justLaunched || MID_TASK.has(session.activity?.state ?? "")) holders.add(session.id);
	}
	return holders;
}
