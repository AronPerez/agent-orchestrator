import { isMobileWidth } from "../hooks/use-mobile";
import { inspectorIsOpen, type InspectorView, useUiStore } from "../stores/ui-store";
import { panelTabId } from "./dock-panels";
import { closePRTab, isPRTabInFront, isPRTabOpen, openPRTabBehind } from "./pr-tabs";

/**
 * In a narrow window an open panel covers the chat, so what an agent opens waits
 * in the closed panel instead. False when the panel should open or switch as usual.
 * `tabsShown` is false on a page that draws no tabs beside its chat.
 */
export function heldForNarrowChat(uiSessionId: string, view: InspectorView, { files, tabsShown = true }: { files?: string[]; tabsShown?: boolean } = {}): boolean {
	const { holdAgentView, inspectorSessions } = useUiStore.getState();
	if (!isMobileWidth() || inspectorIsOpen(inspectorSessions, uiSessionId)) return false;
	// Docked as a tab beside the chat, it would come forward over the chat, so it
	// goes back into the panel, unless the person is looking at it there.
	const tab = panelTabId(view);
	if (tabsShown && isPRTabInFront(uiSessionId, tab)) return true;
	// Going back to a view that is docked would bring its tab forward too.
	const current = inspectorSessions[uiSessionId]?.view;
	const leftOn = current && isPRTabOpen(uiSessionId, panelTabId(current)) ? "summary" : current;
	holdAgentView(uiSessionId, view, { files, docked: isPRTabOpen(uiSessionId, tab), leftOn });
	closePRTab(uiSessionId, tab);
	return true;
}

/** The agent took back something that waits: a tab it came from goes back behind the chat. */
export function releaseHeldView(uiSessionId: string, view: InspectorView): void {
	const { inspectorSessions, releaseAgentView } = useUiStore.getState();
	const docked = inspectorSessions[uiSessionId]?.agentViewsWaiting?.docked.includes(view);
	releaseAgentView(uiSessionId, view);
	if (docked) openPRTabBehind(uiSessionId, panelTabId(view));
}
