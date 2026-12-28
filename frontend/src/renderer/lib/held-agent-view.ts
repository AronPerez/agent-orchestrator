import { isMobileWidth } from "../hooks/use-mobile";
import { inspectorIsOpen, type InspectorView, useUiStore } from "../stores/ui-store";
import { panelTabId } from "./dock-panels";
import { closePRTab, isPRTabInFront } from "./pr-tabs";

/**
 * In a narrow window an open panel covers the chat, so what an agent opens waits
 * in the closed panel instead. False when the panel should open or switch as usual.
 */
export function heldForNarrowChat(uiSessionId: string, view: InspectorView, files?: string[]): boolean {
	const { holdAgentView, inspectorSessions } = useUiStore.getState();
	if (!isMobileWidth() || inspectorIsOpen(inspectorSessions, uiSessionId)) return false;
	// Docked as a tab beside the chat, it would come forward over the chat, so it
	// goes back into the panel, unless the person is looking at it there.
	const docked = panelTabId(view);
	if (isPRTabInFront(uiSessionId, docked)) return true;
	closePRTab(uiSessionId, docked);
	holdAgentView(uiSessionId, view, files);
	return true;
}
