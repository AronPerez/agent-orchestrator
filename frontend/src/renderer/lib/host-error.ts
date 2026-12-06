import { HOST_UNREACHABLE_CODES } from "./hosts";

/**
 * What a failed request to a connected host means for the person looking at it.
 * Any feature that talks to one host's daemon (automations, connectors, ...)
 * sorts its failures the same way, so a host that is away, one that refused this
 * device and one that runs an older build never read alike.
 */
export type HostErrorKind =
	/** The host answered, but runs a build without this route (an older Orchestrator). */
	| "unsupported"
	/** The host did not answer, or answered for a different machine. */
	| "offline"
	/** The host refused this device's credential. */
	| "unauthorized"
	| "other";

/** The daemon's error code (`ROUTE_NOT_FOUND`, `UPSTREAM_UNAVAILABLE`, ...), when the error carries one. */
export function hostErrorCode(error: unknown): string | undefined {
	const code = (error as { code?: unknown } | null | undefined)?.code;
	return typeof code === "string" && code !== "" ? code : undefined;
}

// 530: Cloudflare answers for a fixed address whose machine is offline.
const UNREACHABLE_STATUSES: ReadonlySet<number | undefined> = new Set([502, 503, 504, 530]);

/**
 * Sorts a failed request. A host older than a route answers `ROUTE_NOT_FOUND`,
 * which is not a feature's own "not found" code (the route exists and the thing
 * asked for does not), so the two never read alike. The error carries `code` and
 * `status` when the request got an answer; one that never did rejects with a
 * TypeError.
 */
export function classifyHostError(error: unknown): HostErrorKind {
	const code = hostErrorCode(error);
	const status = (error as { status?: unknown } | null | undefined)?.status;
	const httpStatus = typeof status === "number" ? status : undefined;
	if (code === "ROUTE_NOT_FOUND") return "unsupported";
	if (HOST_UNREACHABLE_CODES.has(code) || UNREACHABLE_STATUSES.has(httpStatus)) return "offline";
	if (error instanceof TypeError) return "offline";
	// A 403 that names a code is a feature's own refusal (a connector that must be run on that
	// machine, say): the credential is fine and the daemon's message is what to show.
	if (httpStatus === 401 || code === "CREDENTIAL_SCOPE_DENIED" || (httpStatus === 403 && code === undefined)) return "unauthorized";
	return "other";
}
