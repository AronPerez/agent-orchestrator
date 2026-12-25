import { useEffect, type ReactNode, type RefObject } from "react";
import { useAgentReadinessQuery } from "../../hooks/useAgentReadinessQuery";
import { sessionUiKey } from "../../lib/hosts";
import { CLOUD_STANDALONE_WORKSPACE_ID, sessionIsActive, STANDALONE_WORKSPACE_ID, type WorkspaceSession } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { markSwarmBoxCleared, swarmKey } from "./swarm-request";
import { useSwarm } from "./useSwarm";

const BOX_RETRY_MS = 200;

/**
 * A swarm from a session chat: draws its dialog and hands up its + menu row.
 * The chat stays as it is and nothing goes to its agent; the goal is sent to the
 * project's orchestrator.
 *
 * A component of its own, so that following the session list redraws this and
 * not the whole chat screen.
 */
export function ChatSwarm({ session, hostId, unavailable, composerRef, assetBaseUrl, onMenuItem }: {
	session: WorkspaceSession;
	hostId?: string;
	/** The chat takes no new work just now. */
	unavailable: boolean;
	composerRef: RefObject<ChatComposerHandle | null>;
	assetBaseUrl?: string;
	onMenuItem: (row: ReactNode) => void;
}) {
	const eligible = !unavailable && !session.cloud && session.mode !== "tui" && sessionIsActive(session) &&
		session.workspaceId !== STANDALONE_WORKSPACE_ID && session.workspaceId !== CLOUD_STANDALONE_WORKSPACE_ID;
	const key = swarmKey(hostId, session.workspaceId, session.id);
	const uiSessionId = sessionUiKey(session.id, hostId);
	const { menuItem, dialog, confirmed } = useSwarm({
		requestKey: key,
		sourceSessionId: session.id,
		shown: eligible,
		offered: eligible,
		hostId,
		projectId: session.workspaceId,
		composerRef,
		// The chat box's own saved draft.
		draftScope: { sessionId: uiSessionId, incarnation: session.createdAt ?? uiSessionId },
		stagedFrom: { origin: assetBaseUrl, sessionId: session.id },
		agents: useAgentReadinessQuery(eligible, hostId).data?.agents,
		defaultAgent: session.provider,
		forgetOnClose: true,
	});

	// What was sent leaves the box once confirmed. The box may be holding a recalled
	// or queued message just then, and leaves it without drawing this again.
	const toClear = confirmed && !confirmed.boxCleared ? confirmed : undefined;
	useEffect(() => {
		if (!toClear) return;
		const clear = () => {
			if (composerRef.current?.clearSent?.(toClear.draftText, toClear.boxPaths ?? [])) markSwarmBoxCleared(key);
		};
		clear();
		const timer = window.setInterval(clear, BOX_RETRY_MS);
		return () => window.clearInterval(timer);
	}, [composerRef, key, toClear]);

	useEffect(() => onMenuItem(menuItem), [menuItem, onMenuItem]);

	return dialog;
}
