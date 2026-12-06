import { classifyHostError, hostErrorCode, type HostErrorKind } from "./host-error";
import type { HostId } from "./hosts";

/** What an Automations request failure means for the person looking at it: the shared host kinds, and one of its own. */
export type AutomationErrorKind =
	| HostErrorKind
	/** The automation changed on its host after the form was opened. */
	| "changed";

/** A failed Automations request, with what a caller needs to react to it. */
export type AutomationRequestError = Error & { code?: string; status?: number; hostId?: HostId };

export const automationErrorCode = hostErrorCode;

/** Sorts a failed request the way every host feature does, plus a stale form. */
export function classifyAutomationError(error: unknown): AutomationErrorKind {
	return error instanceof AutomationChangedError ? "changed" : classifyHostError(error);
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
