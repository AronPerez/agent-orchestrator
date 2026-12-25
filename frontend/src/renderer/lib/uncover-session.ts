import { isMobileWidth } from "../hooks/use-mobile";
import { useUiStore } from "../stores/ui-store";

/** Closes a session's side panel where it fills a narrow window, and so would hide what was just opened there. */
export function uncoverSession(uiSessionId: string): void {
	if (isMobileWidth()) useUiStore.getState().setInspectorOpen(uiSessionId, false);
}
