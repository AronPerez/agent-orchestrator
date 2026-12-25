import { useEffect, type RefObject } from "react";
import { purgeFileAttachments, type FileAttachmentPayload } from "../../hooks/useFileAttachments";
import { chatDraftScopeKey, readChatSessionDraft, writeChatAttachments, writeChatComposerText, type ChatDraftScope } from "../../lib/chat-drafts";
import { useUiStore } from "../../stores/ui-store";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import type { SwarmBox } from "./SwarmBoxContext";
import { forgetSwarmRequest, swarmKey } from "./swarm-request";
import { useSwarm } from "./useSwarm";

/** A swarm from New task: the Swarm mode of its message box. */
export function useNewTaskSwarm({ enabled, hostId, projectId, preparing, composerRef, draftScope, heldAttachments, stagedFrom }: {
	/** Whether this page's project can take a swarm at all. */
	enabled: boolean;
	hostId?: string;
	projectId: string;
	preparing: boolean;
	composerRef: RefObject<ChatComposerHandle | null>;
	draftScope: ChatDraftScope;
	/** Files the writing box holds that are not staged anywhere yet. */
	heldAttachments: FileAttachmentPayload[];
	/** Where the writing box's staged files are read from. */
	stagedFrom: { origin: string | undefined; sessionId: string | undefined };
}): { box: SwarmBox } {
	const key = swarmKey(hostId, projectId);
	const { box, confirmed } = useSwarm({
		requestKey: key,
		shown: enabled,
		hostId,
		projectId,
		composerRef,
		draftScope,
		heldAttachments,
		stagedFrom,
		preparing,
	});

	// The request is done with, so the next one can be asked straight away. The
	// sent text leaves the box, unless it was changed while the send was out.
	useEffect(() => {
		if (!confirmed) return;
		forgetSwarmRequest(key);
		if (readChatSessionDraft(draftScope).composer.text !== confirmed.draftText) return;
		writeChatComposerText(draftScope, "");
		writeChatAttachments(draftScope, []);
		purgeFileAttachments(chatDraftScopeKey(draftScope));
		useUiStore.setState((current) => ({ newChatDraftRevision: current.newChatDraftRevision + 1 }));
	}, [confirmed, draftScope, key]);

	return { box };
}
