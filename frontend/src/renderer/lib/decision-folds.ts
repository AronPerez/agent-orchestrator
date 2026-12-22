import { limitFleetCollapsePreferences, parseFleetCollapsePreferences, rememberFleetCollapsePreference } from "@aoagents/product-ui";

export type DecisionFoldPreferences = Readonly<Record<string, boolean>>;

export function rememberDecisionFold(preferences: DecisionFoldPreferences, key: string, folded: boolean): DecisionFoldPreferences {
	return rememberFleetCollapsePreference(preferences, key, folded);
}

/** Read saved fold choices from local storage; damaged or missing storage reads as none. */
export function readFoldPreferences(storageKey: string): DecisionFoldPreferences {
	try {
		return parseFleetCollapsePreferences(window.localStorage.getItem(storageKey));
	} catch {
		return {};
	}
}

export function writeFoldPreferences(storageKey: string, preferences: DecisionFoldPreferences): void {
	try {
		window.localStorage.setItem(storageKey, JSON.stringify(limitFleetCollapsePreferences(preferences)));
	} catch {
		// A full or unavailable store must never make the page unusable.
	}
}
