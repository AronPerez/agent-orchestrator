import { useEffect, useRef, type ReactNode, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { purgeFileAttachments, type FileAttachmentPayload } from "../../hooks/useFileAttachments";
import { chatDraftScopeKey, readChatSessionDraft, writeChatAttachments, writeChatComposerText, type ChatDraftScope } from "../../lib/chat-drafts";
import type { AgentInfo } from "../../lib/agent-select-options";
import { useUiStore } from "../../stores/ui-store";
import { Users } from "../app-icons";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { Button } from "../ui/button";
import { shownSwarmGoal, swarmTitle } from "./SwarmRequestContent";
import { forgetSwarmRequest, swarmKey, useSwarmStore } from "./swarm-request";
import { useSwarm } from "./useSwarm";

/**
 * A swarm from New task. `menuItem` goes in the message box's + menu, `page`
 * stands in for the box while a request is out, and `dialog` holds the review
 * and then what became of it.
 */
export function useNewTaskSwarm({ enabled, hostId, projectId, goalOpen, preparing, composerRef, draftScope, heldAttachments, stagedFrom, agents, defaultAgent, tray }: {
	/** Whether this page's project can take a swarm at all. */
	enabled: boolean;
	hostId?: string;
	projectId: string;
	goalOpen: boolean;
	preparing: boolean;
	composerRef: RefObject<ChatComposerHandle | null>;
	draftScope: ChatDraftScope;
	/** Files the writing box holds that are not staged anywhere yet. */
	heldAttachments: FileAttachmentPayload[];
	/** Where the writing box's staged files are read from. */
	stagedFrom: { origin: string | undefined; sessionId: string | undefined };
	agents?: AgentInfo[];
	defaultAgent: string;
	/** The project line under the card. */
	tray: ReactNode;
}): { menuItem: ReactNode; page: ReactNode; dialog: ReactNode } {
	const { t } = useTranslation();
	const key = swarmKey(hostId, projectId);
	const cardButton = useRef<HTMLButtonElement>(null);
	const { menuItem, dialog, request, sending, confirmed, state, progress, openRequest } = useSwarm({
		requestKey: key,
		shown: enabled,
		offered: enabled && !goalOpen,
		hostId,
		projectId,
		composerRef,
		draftScope,
		heldAttachments,
		stagedFrom,
		agents,
		defaultAgent,
		preparing,
		returnFocus: cardButton,
		followClosed: true,
	});

	// The sent text leaves the box, unless it was changed while the send was out.
	useEffect(() => {
		if (!confirmed) return;
		if (readChatSessionDraft(draftScope).composer.text !== confirmed.draftText) return;
		writeChatComposerText(draftScope, "");
		writeChatAttachments(draftScope, []);
		purgeFileAttachments(chatDraftScopeKey(draftScope));
		useUiStore.setState((current) => ({ newChatDraftRevision: current.newChatDraftRevision + 1 }));
	}, [confirmed?.clientMessageId, draftScope]);
	// A confirmed request is shown until New task is opened afresh.
	const resetNonce = useUiStore((current) => current.newChatResetNonce);
	useEffect(() => {
		if (useSwarmStore.getState().requests[key]?.confirmed) forgetSwarmRequest(key);
	}, [key, resetNonce]);

	const page = sending || request ? (
		<div className="flex min-h-0 flex-1 flex-col items-center justify-center px-4">
			<div className="w-full max-w-2xl">
				<h1 className="mb-5 text-center text-2xl font-normal tracking-tight text-foreground sm:text-3xl">{t("swarm.request")}</h1>
				<div className="rounded-(--radius-chat-composer) border border-border bg-surface p-4">
					<p className="flex items-center gap-2 text-control text-muted-foreground">
						<Users aria-hidden="true" className="size-icon-md" />
						{swarmTitle(t, state, progress)}
					</p>
					<div className="mt-2 flex items-center gap-3">
						<p className="line-clamp-3 min-w-0 flex-1 break-words text-sm text-foreground">{shownSwarmGoal(t, sending?.goal ?? request!.goal)}</p>
						<Button ref={cardButton} variant="secondary" onClick={openRequest}>
							{t(state === "unconfirmed" ? "swarm.viewRequest" : "swarm.view")}
						</Button>
					</div>
				</div>
				<div className="chat-composer-tray flex items-center">{tray}</div>
			</div>
		</div>
	) : null;

	return { menuItem, page, dialog };
}
