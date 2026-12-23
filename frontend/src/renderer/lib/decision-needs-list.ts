/** The dragged width of the Needs you list beside a request, in px. */
export const DECISION_NEEDS_LIST_WIDTH_STORAGE_KEY = "ao.decisions.needs-list-width.v1";
/** Set while the person has hidden the Needs you list beside a request. */
export const DECISION_NEEDS_LIST_HIDDEN_STORAGE_KEY = "ao.decisions.needs-list-hidden.v1";

let unsavedHidden: boolean | undefined;

export function readDecisionNeedsListHidden(): boolean {
	if (unsavedHidden !== undefined) return unsavedHidden;
	try {
		return window.localStorage.getItem(DECISION_NEEDS_LIST_HIDDEN_STORAGE_KEY) === "1";
	} catch {
		return false;
	}
}

export function writeDecisionNeedsListHidden(hidden: boolean): void {
	try {
		if (hidden) window.localStorage.setItem(DECISION_NEEDS_LIST_HIDDEN_STORAGE_KEY, "1");
		else window.localStorage.removeItem(DECISION_NEEDS_LIST_HIDDEN_STORAGE_KEY);
		unsavedHidden = undefined;
	} catch {
		unsavedHidden = hidden;
	}
}
