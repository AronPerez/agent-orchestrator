import { useEffect } from "react";
import { isMobileWidth } from "../../hooks/use-mobile";
import { clientForSessionHost } from "../../lib/host-clients";
import { sessionUiKey, type HostId } from "../../lib/hosts";
import { panelTabId } from "../../lib/dock-panels";
import { activatePRTab, isPRTabOpen, usePRTabs } from "../../lib/pr-tabs";
import { requestSessionSearchReveal } from "../../lib/session-search-reveal";
import { inspectorIsOpen, useUiStore } from "../../stores/ui-store";
import { findSwarmAnswer, type Swarm } from "./swarm-record";
import { chooseSwarm, forgetAwaitedSwarm, useSwarmStore } from "./swarm-request";

/** The chat row that holds a swarm's answer, where the chat did not get the goal itself. */
export const swarmResultId = (swarmId: string) => `swarm-result:${swarmId}`;

/** Brings a chat's swarm panel forward, on the swarm named or else the chat's own. It starts nothing. */
export function openSwarmPanel(sessionKey: string, swarmId?: string) {
	// Opened now, so it does not open again by itself.
	forgetAwaitedSwarm(sessionKey);
	chooseSwarm(sessionKey, swarmId);
	const tab = panelTabId("swarm");
	if (isPRTabOpen(sessionKey, tab)) {
		activatePRTab(sessionKey, tab);
		return;
	}
	useUiStore.getState().openInspectorTab(sessionKey, "swarm");
	useUiStore.getState().setInspectorOpen(sessionKey, true);
}

/** The orchestrator's answer to the goal, read back from the newest messages until the chat is older than the goal. */
async function findAnswer(swarm: Swarm, sessionId: string, hostId?: HostId): Promise<string | undefined> {
	const asked = Date.parse(swarm.requestedAt);
	for (let beforeSequence: number | undefined; ; ) {
		const { data } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/conversation", {
			params: { path: { sessionId }, query: { limit: 200, beforeSequence } },
		});
		if (!data) return undefined;
		const answer = findSwarmAnswer(swarm, data.messages);
		if (answer) return answer.id;
		const older = data.oldestSequence;
		// Also stops a chat that would hand out the same page again.
		const further = data.hasMoreBefore && older !== undefined && (beforeSequence === undefined || older < beforeSequence);
		if (!further || data.messages.some((message) => Date.parse(message.createdAt) < asked)) return undefined;
		beforeSequence = older;
	}
}

/** Takes the chat the person is in to the answer of a settled swarm; the panel where the answer cannot be found. */
export async function viewSwarmResult(swarm: Swarm, sessionId: string, hostId?: HostId) {
	const sessionKey = sessionUiKey(sessionId, hostId);
	// The chat that got the goal has the answer as a message of its own.
	const ownMessage = sessionId === swarm.recipientSessionId || sessionId === swarm.sentToSessionId;
	const messageId = ownMessage ? await findAnswer(swarm, sessionId, hostId).catch(() => undefined) : swarmResultId(swarm.id);
	if (messageId) requestSessionSearchReveal(sessionKey, { messageId, text: "" });
	else openSwarmPanel(sessionKey, swarm.id);
}

/**
 * Opens the panel once for a swarm started in this window, when its first worker
 * shows. Leaving the chat first, or opening the panel first, gives that up, and a
 * narrow window never opens it: the panel would cover the chat there. A
 * swarm chosen under a goal stays chosen only while the panel is open.
 */
export function useOpenSwarmPanelOnFirstWorker(swarm: Swarm | undefined, sessionKey: string, showingSwarm: boolean) {
	const awaited = useSwarmStore((state) => state.awaited[sessionKey]);
	const arrived = Boolean(awaited && swarm?.clientMessageId === awaited && swarm.workers.length > 0);
	// Open in the sidebar, whichever tab is in front, or docked beside the chat.
	const listed = useUiStore((state) => inspectorIsOpen(state.inspectorSessions, sessionKey) && Boolean(state.inspectorSessions[sessionKey]?.openTabs?.includes("swarm")));
	const docked = usePRTabs(sessionKey).open.includes(panelTabId("swarm"));
	const open = listed || docked;
	useEffect(() => {
		if (!open) chooseSwarm(sessionKey, undefined);
	}, [open, sessionKey]);
	useEffect(() => {
		// A panel the person opened on a goal is not moved off it.
		if (arrived && !isMobileWidth() && !useSwarmStore.getState().chosen[sessionKey]) openSwarmPanel(sessionKey);
		else if (arrived || showingSwarm) forgetAwaitedSwarm(sessionKey);
	}, [arrived, showingSwarm, sessionKey]);
	useEffect(() => () => forgetAwaitedSwarm(sessionKey), [sessionKey]);
}
