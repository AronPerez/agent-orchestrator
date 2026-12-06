import { HOST_UNREACHABLE_CODES, type HostId } from "./hosts";

/** What an Automations request failure means for the person looking at it. */
export type AutomationErrorKind =
	/** The host answered, but runs a build without this route (an older Orchestrator). */
	| "unsupported"
	/** The host did not answer, or answered for a different machine. */
	| "offline"
	/** The host refused this device's credential. */
	| "unauthorized"
	/** The automation changed on its host after the form was opened. */
	| "changed"
	| "other";

/** A failed Automations request, with what a caller needs to react to it. */
export type AutomationRequestError = Error & { code?: string; status?: number; hostId?: HostId };

export function automationErrorCode(error: unknown): string | undefined {
	const code = (error as { code?: unknown } | null | undefined)?.code;
	return typeof code === "string" && code !== "" ? code : undefined;
}

// 530: Cloudflare answers for a fixed address whose machine is offline.
const UNREACHABLE_STATUSES: ReadonlySet<number | undefined> = new Set([502, 503, 504, 530]);

/**
 * Sorts a failed request. A host older than the automation routes answers
 * `ROUTE_NOT_FOUND`, which is not `AUTOMATION_NOT_FOUND` (the route exists and
 * the automation does not), so the two never read alike.
 */
export function classifyAutomationError(error: unknown): AutomationErrorKind {
	if (error instanceof AutomationChangedError) return "changed";
	const code = automationErrorCode(error);
	const status = (error as { status?: unknown } | null | undefined)?.status;
	const httpStatus = typeof status === "number" ? status : undefined;
	if (code === "ROUTE_NOT_FOUND") return "unsupported";
	if (HOST_UNREACHABLE_CODES.has(code) || UNREACHABLE_STATUSES.has(httpStatus)) return "offline";
	// A fetch that never got an answer rejects with a TypeError.
	if (error instanceof TypeError) return "offline";
	if (httpStatus === 401 || httpStatus === 403 || code === "CREDENTIAL_SCOPE_DENIED") return "unauthorized";
	return "other";
}

/**
 * Raised before an update is sent when the automation's `updatedAt` on its host
 * is not the one the form was opened with, so a stale form cannot overwrite a
 * change made from another desktop or `ao automation update`. `current` is what
 * the host holds now.
 */
export class AutomationChangedError<T = unknown> extends Error {
	constructor(readonly hostId: HostId | undefined, readonly current: T) {
		super("This automation changed on its host since you opened it");
		this.name = "AutomationChangedError";
	}
}
