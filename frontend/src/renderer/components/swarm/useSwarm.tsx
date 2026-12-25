import { useNavigate } from "@tanstack/react-router";
import { useEffect, useMemo, useState, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import type { FileAttachmentPayload } from "../../hooks/useFileAttachments";
import { useLatestCallback } from "../../hooks/useStable";
import { useRemoteWorkspaces, useWorkspaceQuery } from "../../hooks/useWorkspaceQuery";
import { getApiBaseUrl } from "../../lib/api-client";
import { INLINE_ATTACHMENT_BYTES, readBlobAsBase64 } from "../../lib/attachment-uploads";
import { readChatSessionDraft, type ChatDraftAttachment, type ChatDraftScope } from "../../lib/chat-drafts";
import { LOCAL_HOST } from "../../lib/hosts";
import { sessionNavigateTarget } from "../../lib/navigate-to-session";
import { useUiStore } from "../../stores/ui-store";
import { findProjectOrchestrator } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { attachmentURL } from "../chat/messageAttachments";
import { StartSwarmMenuItem } from "./StartSwarmMenuItem";
import type { SwarmBox } from "./SwarmBoxContext";
import { SwarmNotice } from "./SwarmNotice";
import { checkSwarm, dropSwarmRequest, forgetSwarmRequest, setSwarmOn, setSwarmPlan, startSwarm, useSwarmStore, type SwarmCheckResult, type SwarmFile, type SwarmWorker } from "./swarm-request";
import { useSwarmAvailability } from "./useSwarmAvailability";

const NO_WORKERS: SwarmWorker[] = [];
const BOX_RETRY_MS = 200;

/** One message box's swarm: its Swarm mode and the send. */
export function useSwarm({ requestKey, sourceSessionId, shown, hostId, projectId, composerRef, draftScope, heldAttachments, stagedFrom, preparing, paused }: {
	requestKey: string;
	/** The chat asking; absent on New task. */
	sourceSessionId?: string;
	/** Whether this box can ever take a swarm. */
	shown: boolean;
	/** It cannot just now: Start swarm stays, disabled, and Send does nothing with Swarm on. */
	paused?: boolean;
	hostId?: string;
	projectId: string;
	composerRef: RefObject<ChatComposerHandle | null>;
	draftScope: ChatDraftScope;
	/** Files the box holds that are not staged anywhere yet. */
	heldAttachments?: FileAttachmentPayload[];
	/** Where the box's staged files are read from. */
	stagedFrom: { origin: string | undefined; sessionId: string | undefined };
	/** Files are still on their way into the box. */
	preparing?: boolean;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const request = useSwarmStore((state) => state.requests[requestKey]);
	const sending = useSwarmStore((state) => state.sending[requestKey]);
	const plan = useSwarmStore((state) => state.plans[requestKey]);
	const local = useWorkspaceQuery({ enabled: !hostId }).data;
	const remote = useRemoteWorkspaces().data;
	const workspaces = (hostId ? remote?.filter((workspace) => workspace.hostId === hostId) : local) ?? [];
	const orchestrator = findProjectOrchestrator(workspaces, projectId);
	const draftId = draftScope.sessionId;
	const saved = useSwarmStore((state) => Boolean(state.on[draftId]));
	const on = saved && shown;
	const { availability, terminal, confirm } = useSwarmAvailability({
		enabled: shown,
		hostId,
		projectId,
		orchestrator,
	});

	const [checking, setChecking] = useState(false);
	/** What the last check said of a message it did not find. */
	const [checked, setChecked] = useState<{ clientMessageId: string; result: Exclude<SwarmCheckResult, "sent"> }>();

	const confirmed = shown && !sending && request?.confirmed ? request : undefined;
	const unanswered = shown && !sending && request && !request.confirmed ? request : undefined;
	const checkResult = unanswered && checked?.clientMessageId === unanswered.clientMessageId ? checked.result : undefined;
	// The orchestrator has the goal: the box is an ordinary one again.
	const confirmedId = confirmed?.clientMessageId;
	useEffect(() => {
		if (confirmedId) setSwarmOn(draftId, false);
	}, [confirmedId, draftId]);

	// What was sent leaves the box, and the request is done with. The box may be
	// holding a recalled or queued message just then, and leaves it without drawing
	// this again.
	useEffect(() => {
		if (!confirmed) return;
		const clear = () => {
			if (composerRef.current?.clearSent?.(confirmed.draftText, confirmed.boxFileIds ?? [])) forgetSwarmRequest(requestKey);
		};
		clear();
		const timer = window.setInterval(clear, BOX_RETRY_MS);
		return () => window.clearInterval(timer);
	}, [composerRef, confirmed, requestKey]);

	const stagedFile = (attachment: ChatDraftAttachment): SwarmFile => ({
		path: attachment.path,
		mimeType: attachment.mimeType,
		read: async () => {
			const origin = hostId ? stagedFrom.origin : stagedFrom.origin ?? getApiBaseUrl();
			const unreadable = new Error(t("chat.draft.readAttachmentFailed"));
			if (origin === undefined || !stagedFrom.sessionId) throw unreadable;
			// Raw, or the service answers for a Markdown file with a page made from it.
			const response = await fetch(`${attachmentURL(origin, stagedFrom.sessionId, attachment.path)}?raw=true`).catch(() => undefined);
			if (!response?.ok) throw unreadable;
			const blob = await response.blob();
			const file = { mimeType: attachment.mimeType, name: attachment.name };
			// As the message box does: a large file is uploaded, not put in the request.
			return blob.size > INLINE_ATTACHMENT_BYTES ? { ...file, data: "", file: blob } : { ...file, data: await readBlobAsBase64(blob) };
		},
	});

	// Stable, so that a render here does not redraw the memoised composer.
	const send = useLatestCallback(async () => {
		if (composerRef.current?.hasPendingAttachments?.()) return;
		// Reading the saved text also writes what is still on its way to it.
		if (composerRef.current?.hasUnsavedText?.()) {
			useUiStore.getState().showGlobalToast(t("chat.draft.saveFailed"), undefined, "error");
			return;
		}
		const draft = readChatSessionDraft(draftScope).composer;
		if (!draft.text.trim()) return;
		// The check found no sign of the last one, so this press takes its place.
		if (checkResult === "missing") dropSwarmRequest(requestKey);
		await startSwarm({
			hostId,
			projectId,
			sessionId: sourceSessionId,
			confirm,
			goal: draft.text,
			draftText: draft.text,
			boxFileIds: [...draft.attachments.map(({ id }) => id), ...(composerRef.current?.fileIds?.() ?? [])],
			workers: useSwarmStore.getState().plans[requestKey]?.workers ?? NO_WORKERS,
			files: [
				...draft.attachments.map(stagedFile),
				...(heldAttachments ?? []).map((held): SwarmFile => ({ mimeType: held.mimeType, read: async () => held })),
			],
		});
	});

	const turnOff = useLatestCallback(() => {
		setSwarmOn(draftId, false);
		// A failure belongs to the press that was turned down.
		const held = useSwarmStore.getState().plans[requestKey];
		if (held?.error !== undefined) setSwarmPlan(requestKey, { workers: held.workers });
	});
	const toggle = useLatestCallback(() => (on ? turnOff() : setSwarmOn(draftId, true)));

	const check = useLatestCallback(async () => {
		if (!unanswered) return;
		setChecking(true);
		try {
			const result = await checkSwarm(requestKey, orchestrator?.id);
			if (result !== "sent") setChecked({ clientMessageId: unanswered.clientMessageId, result });
		} finally {
			setChecking(false);
		}
	});

	const goToSession = useLatestCallback((sessionId: string) => void navigate(sessionNavigateTarget(projectId, sessionId, hostId ?? LOCAL_HOST)));
	// The chat the message was sent to, or the project's current one once that is gone.
	const orchestratorChat = workspaces.some((workspace) => workspace.sessions.some((session) => session.id === unanswered?.orchestratorId))
		? unanswered?.orchestratorId
		: orchestrator?.id;

	// Out, or unanswered and not known to be lost.
	const pending = Boolean(sending || (request && checkResult !== "missing"));
	const toggleRow = on || (shown && availability !== "never");
	const waiting = Boolean(paused || pending || availability === "loading");
	const menuItem = useMemo(
		() => (toggleRow ? <StartSwarmMenuItem on={on} disabled={waiting} onSelect={toggle} /> : undefined),
		[toggleRow, on, waiting, toggle],
	);

	// With nothing out, the box says what stands in the way.
	const idle = on && !sending && !request;
	const error = idle ? plan?.error : undefined;
	const inTerminal = idle && terminal;
	const sendingNow = shown && Boolean(sending);
	const openable = checkResult === "unknown" ? orchestratorChat : undefined;
	const unansweredId = unanswered?.clientMessageId;
	const notice = useMemo(
		() => (sendingNow || unansweredId || inTerminal || error !== undefined ? (
			<SwarmNotice
				sending={sendingNow}
				terminal={inTerminal}
				unanswered={Boolean(unansweredId)}
				error={error}
				checkResult={checkResult}
				checking={checking}
				onCheck={check}
				onDiscard={() => dropSwarmRequest(requestKey)}
				onOpenOrchestrator={openable ? () => goToSession(openable) : undefined}
			/>
		) : null),
		[sendingNow, unansweredId, inTerminal, error, checkResult, checking, openable, requestKey, check, goToSession],
	);

	// A Swarm mode saved on a draft may no longer be usable here, or not be known to be yet.
	const blocked = Boolean(preparing || paused || pending || availability !== "ready");
	// A saved mode this box does not show, as in an ended chat. An ordinary send
	// that takes the draft turns it off, or it would return over an empty box.
	const dropUnshown = useMemo(() => (saved && !shown ? () => setSwarmOn(draftId, false) : undefined), [saved, shown, draftId]);
	const box = useMemo<SwarmBox>(
		() => ({ draftSessionId: draftId, on, blocked, send, turnOff, menuItem, notice, dropUnshown }),
		[draftId, on, blocked, send, turnOff, menuItem, notice, dropUnshown],
	);

	return { box };
}
