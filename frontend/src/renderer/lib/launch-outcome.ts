import type { HostId } from "./hosts";
import { clientForSessionHost } from "./host-clients";

/** The session an earlier send started. Only its existence is known when the service would not say more. */
export type StartedTask = { session?: { id: string; projectId?: string; title: string } };

/**
 * What became of a New task send whose answer was lost. "failed" used its request id up; "undecided" is still
 * starting, or cannot be asked right now; "unknown" is a service that will not say.
 */
export type LaunchOutcome = { kind: "started"; task: StartedTask } | { kind: "none" | "failed" | "undecided" | "unknown" };

const LOOKUP_TIMEOUT_MS = 2_000;
/** This computer's access does not cover the lookup, or the service is older than it. */
const WILL_NOT_SAY = new Set([403, 404, 501]);

/** Asks the computer the task was sent to. It only reads. */
export async function askLaunchOutcome(hostId: HostId | undefined, clientRequestId: string): Promise<LaunchOutcome> {
	try {
		const { data, response } = await clientForSessionHost(hostId).GET("/api/v1/session-requests", {
			params: { query: { clientRequestId } },
			signal: AbortSignal.timeout(LOOKUP_TIMEOUT_MS),
		});
		if (!data) return { kind: WILL_NOT_SAY.has(response.status) ? "unknown" : "undecided" };
		if (data.state === "starting") return { kind: "undecided" };
		if (data.state !== "started" || !data.session) return { kind: data.state === "failed" ? "failed" : "none" };
		const { id, projectId, terminalTitle, displayName } = data.session;
		return { kind: "started", task: { session: { id, projectId, title: terminalTitle || displayName || id } } };
	} catch {
		return { kind: "undecided" };
	}
}
