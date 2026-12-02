import type { DecisionCall } from "./decision-inbox";

/**
 * The order calls are answered in: the one that has waited longest first.
 * Every surface that moves from one waiting call to the next uses this order,
 * so "next" means the same thing in the bell, on the page and beside the board.
 */
function byLongestWaiting(a: DecisionCall, b: DecisionCall): number {
	const raised = Date.parse(a.raisedAt) - Date.parse(b.raisedAt);
	if (Number.isFinite(raised) && raised !== 0) return raised;
	return a.id < b.id ? -1 : a.id > b.id ? 1 : 0;
}

/** Calls waiting on the person, longest-waiting first. */
export function waitingCalls(calls: readonly DecisionCall[]): DecisionCall[] {
	return calls.filter((call) => call.state === "needs_you").sort(byLongestWaiting);
}

/**
 * The waiting call to show once `answeredId` has been answered, or nothing
 * when no other call waits. The answered call is skipped by id, because a
 * list read before the answer landed may still show it waiting.
 */
export function nextWaitingCall(calls: readonly DecisionCall[], answeredId: string): DecisionCall | undefined {
	return waitingCalls(calls).find((call) => call.id !== answeredId);
}
