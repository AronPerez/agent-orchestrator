import type { RefObject } from "react";
import type { FileAttachmentPayload } from "../../hooks/useFileAttachments";
import type { ChatDraftScope } from "../../lib/chat-drafts";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import type { SwarmBox } from "./SwarmBoxContext";
import { swarmKey } from "./swarm-request";
import { useSwarm } from "./useSwarm";

/** A swarm from New task: the Swarm mode of its message box. */
export function useNewTaskSwarm({ enabled, hostId, projectId, preparing, paused, composerRef, draftScope, heldAttachments, stagedFrom, defaultAgent, holds }: {
	/** Whether this page's project can take a swarm at all. */
	enabled: boolean;
	hostId?: string;
	projectId: string;
	preparing: boolean;
	/** A start of the page's own is on its way. */
	paused: boolean;
	composerRef: RefObject<ChatComposerHandle | null>;
	draftScope: ChatDraftScope;
	/** Files the writing box holds that are not staged anywhere yet. */
	heldAttachments: FileAttachmentPayload[];
	/** Where the writing box's staged files are read from. */
	stagedFrom: { origin: string | undefined; sessionId: string | undefined };
	/** The agent a new worker row starts with. */
	defaultAgent?: string;
	/** Given the goal about to be sent, true keeps it in the box and sends nothing. */
	holds?: (goal: string) => boolean | Promise<boolean>;
}): { box: SwarmBox } {
	return useSwarm({
		requestKey: swarmKey(hostId, projectId),
		shown: enabled,
		hostId,
		projectId,
		composerRef,
		draftScope,
		heldAttachments,
		stagedFrom,
		preparing,
		paused,
		defaultAgent,
		holds,
	});
}
