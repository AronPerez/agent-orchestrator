import { useEffect, type RefObject } from "react";
import { sessionUiKey } from "../../lib/hosts";
import { CLOUD_STANDALONE_WORKSPACE_ID, sessionIsActive, STANDALONE_WORKSPACE_ID, type WorkspaceSession } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import type { SwarmBox } from "./SwarmBoxContext";
import { swarmKey } from "./swarm-request";
import { useRecordedSwarms } from "./useRecordedSwarms";
import { useSwarm } from "./useSwarm";

/**
 * A swarm from a session chat: hands up the box's Swarm mode. It draws nothing
 * of its own. The chat stays as it is and nothing goes to its agent; the goal
 * is sent to the project's orchestrator.
 *
 * A component of its own, so that following the session list redraws this and
 * not the whole chat screen.
 */
export function ChatSwarm({ session, hostId, unavailable, composerRef, assetBaseUrl, latestSequence, onBox }: {
	session: WorkspaceSession;
	hostId?: string;
	/** The chat takes no new work just now. */
	unavailable: boolean;
	composerRef: RefObject<ChatComposerHandle | null>;
	assetBaseUrl?: string;
	/** The chat's newest row. */
	latestSequence?: number;
	onBox: (box: SwarmBox) => void;
}) {
	const eligible = !session.cloud && session.mode !== "tui" && sessionIsActive(session) &&
		session.workspaceId !== STANDALONE_WORKSPACE_ID && session.workspaceId !== CLOUD_STANDALONE_WORKSPACE_ID;
	const key = swarmKey(hostId, session.workspaceId, session.id);
	const uiSessionId = sessionUiKey(session.id, hostId);
	const { box } = useSwarm({
		requestKey: key,
		sourceSessionId: session.id,
		shown: eligible,
		paused: unavailable || session.provisionState === "provisioning",
		hostId,
		projectId: session.workspaceId,
		composerRef,
		// The chat box's own saved draft.
		draftScope: { sessionId: uiSessionId, incarnation: session.createdAt ?? uiSessionId },
		stagedFrom: { origin: assetBaseUrl, sessionId: session.id },
		latestSequence,
		defaultAgent: session.provider,
	});

	const withRecord = useRecordedSwarms(box, session, hostId);
	useEffect(() => onBox(withRecord), [withRecord, onBox]);

	return null;
}
