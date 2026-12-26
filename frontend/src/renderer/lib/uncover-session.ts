import { useCallback } from "react";
import { isMobileWidth } from "../hooks/use-mobile";
import { useUiStore } from "../stores/ui-store";
import { sessionUiKey } from "./hosts";
import { useNavigateToSession } from "./navigate-to-session";

/** Closes a session's side panel where it fills a narrow window, and so would hide what was just opened there. */
export function uncoverSession(uiSessionId: string): void {
	if (isMobileWidth()) useUiStore.getState().setInspectorOpen(uiSessionId, false);
}

/**
 * useNavigateToSession for an alert, a mention or the tray: the session it names
 * shows its chat, also where it is the one on screen or its panel was left open
 * over it.
 */
export function useNavigateToAlertedSession() {
	const navigateToSession = useNavigateToSession();
	return useCallback((...target: Parameters<typeof navigateToSession>) => {
		const [, sessionId, hostId] = target;
		uncoverSession(sessionUiKey(sessionId, hostId));
		navigateToSession(...target);
	}, [navigateToSession]);
}
