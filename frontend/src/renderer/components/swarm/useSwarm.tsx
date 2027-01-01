import { useNavigate } from "@tanstack/react-router";
import { useEffect, useMemo, useRef, useState, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { attachmentPayload, isSupportedImageAttachment, type FileAttachment, type FileAttachmentPayload } from "../../hooks/useFileAttachments";
import { useLatestCallback } from "../../hooks/useStable";
import { useRemoteWorkspaces, useWorkspaceQuery } from "../../hooks/useWorkspaceQuery";
import { agentLabel } from "../../lib/agent-options";
import { apiErrorCode, getApiBaseUrl } from "../../lib/api-client";
import { INLINE_ATTACHMENT_BYTES, readBlobAsBase64, type OutgoingAttachment } from "../../lib/attachment-uploads";
import { readChatSessionDraft, type ChatDraftAttachment, type ChatDraftScope } from "../../lib/chat-drafts";
import { heldFileSaved, readHeldFiles } from "../../lib/held-files";
import { LOCAL_HOST } from "../../lib/hosts";
import { sessionNavigateTarget } from "../../lib/navigate-to-session";
import { useUiStore } from "../../stores/ui-store";
import { findProjectOrchestrator } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { attachmentURL, labelInlineImages, withAttachmentReferences } from "../chat/messageAttachments";
import { UnsentMessageStrip } from "../chat/UnsentMessageStrip";
import { StartSwarmMenuItem } from "./StartSwarmMenuItem";
import type { SwarmBox, SwarmCardView } from "./SwarmBoxContext";
import { SwarmSuggestionNotice, SwarmUsageLimit } from "./SwarmStrips";
import { SwarmWorkerRows } from "./SwarmWorkerRows";
import {
	checkSwarm, dropSwarmRequest, forgetSwarmRequest, keepSwarmRequest, readRecord, restoreSwarmRequest, retrySwarm, saveInsteadOfSwarmRequest, saveSwarmWorkers, setSwarmOn, setSwarmSuggestedFor, setSwarmWorkers, startSwarm, takenFiles, useSwarmStore,
	type SwarmFile, type SwarmRequest, type SwarmStagedFile, type SwarmWorker,
} from "./swarm-request";
import { useOrchestratorLimit } from "./useOrchestratorLimit";
import { useSwarmAvailability } from "./useSwarmAvailability";
import { armSuggestions, dismissSuggestionFailure, dropSuggestionRun, endSuggestions, useSuggestionStore } from "./worker-suggestions";

const NO_WORKERS: SwarmWorker[] = [];
const NO_SENT: SwarmRequest[] = [];
const BOX_RETRY_MS = 200;

const restoredFile = ({ id, path, name, mimeType, bytes }: ChatDraftAttachment): FileAttachment => ({ id, name, mimeType, bytes, stagedPath: path || undefined });

/** The goal as the card and the strip show it, with images named rather than pathed. */
function shownGoal(request: SwarmRequest): string {
	const images = request.boxFiles.filter((file) => isSupportedImageAttachment(file.mimeType)).map((file) => file.path);
	return labelInlineImages(request.draftText, images);
}

/** One message box's swarm: its Swarm mode, the send, and what is known of it. */
export function useSwarm({ requestKey, sourceSessionId, shown, hostId, projectId, composerRef, draftScope, heldAttachments, stagedFrom, preparing, paused, latestSequence, defaultAgent, holds }: {
	/** By swarmKey. */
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
	/** The newest row of the asking chat, after which a sent goal stands. */
	latestSequence?: number;
	/** The agent a new worker row starts with. */
	defaultAgent?: string;
	/** Given the goal about to be sent, true keeps it in the box and sends nothing. */
	holds?: (goal: string) => boolean | Promise<boolean>;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const request = useSwarmStore((state) => state.requests[requestKey]);
	const busy = useSwarmStore((state) => state.busy[requestKey]);
	const looked = useSwarmStore((state) => state.looked[requestKey]);
	const sent = useSwarmStore((state) => state.sent[requestKey]) ?? NO_SENT;
	const discarded = useSwarmStore((state) => state.discarded[requestKey]);
	const local = useWorkspaceQuery({ enabled: !hostId }).data;
	const remote = useRemoteWorkspaces().data;
	const workspaces = (hostId ? remote?.filter((workspace) => workspace.hostId === hostId) : local) ?? [];
	const orchestrator = findProjectOrchestrator(workspaces, projectId);
	const sendsHere = sourceSessionId !== undefined && sourceSessionId === orchestrator?.id;
	const draftId = draftScope.sessionId;
	const workers = useSwarmStore((state) => state.workers[draftId]) ?? NO_WORKERS;
	const saved = useSwarmStore((state) => Boolean(state.on[draftId]));
	const on = saved && shown;
	const { availability, terminal, confirm } = useSwarmAvailability({
		enabled: shown,
		hostId,
		projectId,
		orchestrator,
	});
	/** Why the last send was refused; empty when no reason was given. */
	const [error, setError] = useState<string>();
	const suggestionFailure = useSuggestionStore((state) => state.failures[draftId]);
	// A turn-on belongs to the box; a run, and what it said, also to the project asked.
	useEffect(() => () => endSuggestions(draftId), [draftId]);
	useEffect(() => () => dropSuggestionRun(draftId), [draftId, hostId, projectId]);

	/** A file read from the chat it is staged in. */
	const readStaged = async (sessionId: string, { path, name, mimeType }: SwarmStagedFile, draftFile?: ChatDraftAttachment): Promise<OutgoingAttachment> => {
		const origin = hostId ? stagedFrom.origin : stagedFrom.origin ?? getApiBaseUrl();
		const unreadable = new Error(t("chat.draft.readAttachmentFailed"));
		if (origin === undefined) throw unreadable;
		// Raw, or the service answers for a Markdown file with a page made from it.
		const response = await fetch(`${attachmentURL(origin, sessionId, path)}?raw=true`).catch(() => undefined);
		if (draftFile && response?.status === 404 && apiErrorCode(await response.json().catch(() => undefined)) === "SESSION_NOT_FOUND") {
			const [copy] = await readHeldFiles(draftScope, [draftFile]);
			if (copy?.dataUrl?.startsWith("blob:")) URL.revokeObjectURL(copy.dataUrl);
			const payload = copy && attachmentPayload(copy)[0];
			if (payload) return payload;
		}
		if (!response?.ok) throw unreadable;
		const blob = await response.blob();
		const file: Omit<OutgoingAttachment, "data"> = { mimeType, name };
		// As the message box does: a large file is uploaded, not put in the request.
		return blob.size > INLINE_ATTACHMENT_BYTES ? { ...file, data: "", file: blob } : { ...file, data: await readBlobAsBase64(blob) };
	};

	const stagedFile = (attachment: ChatDraftAttachment): SwarmFile => ({
		path: attachment.path,
		mimeType: attachment.mimeType,
		read: async () => {
			if (!stagedFrom.sessionId) throw new Error(t("chat.draft.readAttachmentFailed"));
			return readStaged(stagedFrom.sessionId, attachment, sourceSessionId === undefined ? attachment : undefined);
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
		// A file held before there is a workspace has no path to name yet.
		const staged = draft.attachments.filter(({ path }) => path);
		const held = holds?.(withAttachmentReferences(draft.text, staged.map(({ path }) => path)));
		// Only a check that has to read is waited for.
		if (held === true || (held && (await held))) return;
		endSuggestions(draftId);
		setError(undefined);
		const result = await startSwarm({
			hostId,
			projectId,
			sessionId: sourceSessionId,
			confirm,
			draftText: draft.text,
			workers: useSwarmStore.getState().workers[draftId] ?? NO_WORKERS,
			suggestedFor: useSwarmStore.getState().suggestedFor[draftId],
			files: [
				...staged.map(stagedFile),
				...(heldAttachments ?? []).map((held): SwarmFile => ({ mimeType: held.mimeType, read: async () => held })),
			],
			boxFiles: staged,
			heldFiles: draft.attachments.filter(({ id, path }) => !path && heldFileSaved(draftScope, id)),
			boxSessionId: stagedFrom.sessionId,
			afterSequence: latestSequence,
			take: () => {
				const files = composerRef.current?.takeSent?.(draftId, draft.text);
				if (!files) return false;
				takenFiles.set(requestKey, files);
				// The box is an ordinary one again.
				setSwarmOn(draftId, false);
				setSwarmWorkers(draftId, []);
				// The next swarm starts with no earlier suggestion.
				setSwarmSuggestedFor(draftId, undefined);
				return true;
			},
		});
		if (result.status === "unsaved") useUiStore.getState().showGlobalToast(t("chat.draft.saveFailed"), undefined, "error");
	});

	// Nothing was sent: the text, rows and files go back. The box may be holding a
	// recalled or queued message just then, and leaves it without drawing this again.
	const back = request?.back ? request : undefined;
	const inBox = useRef<SwarmRequest>(undefined);
	useEffect(() => {
		if (!back) return;
		const put = () => {
			if (useSwarmStore.getState().requests[requestKey] !== back) return;
			if (inBox.current === back) return letGo();
			const held = takenFiles.get(requestKey);
			// Opened again, this page still has the text and rows as they were left; only the files may be missing.
			const again = back.back?.inBox;
			if (!composerRef.current?.putBack?.(draftId, again ? "" : back.draftText, held ?? [...back.boxFiles, ...(back.heldFiles ?? [])].map(restoredFile))) return;
			if (!again) {
				setSwarmWorkers(draftId, [...back.workers, ...(useSwarmStore.getState().workers[draftId] ?? NO_WORKERS)]);
				setSwarmSuggestedFor(draftId, back.suggestedFor);
				setSwarmOn(draftId, true);
				// A restart lost the files that had no saved copy.
				const lost = back.unsavedFiles && !held;
				setError(lost ? [back.back?.error, t("newTask.backgroundFilesNotRestored")].filter(Boolean).join(" ") : back.back?.error);
			}
			inBox.current = back;
			letGo();
		};
		// Until the draft is saved, only the goal names its files after a restart.
		const letGo = () => {
			const save = () => composerRef.current?.saveDraft?.(draftId);
			const workers = saveSwarmWorkers();
			const box = save();
			if (workers && box?.text && box.files) forgetSwarmRequest(requestKey);
			else {
				const kept = keepSwarmRequest(requestKey, back, { workers, text: Boolean(box?.text), attached: box?.attached });
				inBox.current = kept;
				// The goal itself may be what fills the storage.
				const saved = saveInsteadOfSwarmRequest(requestKey, kept, () => {
					const retried = save();
					return Boolean(retried?.text && retried.files);
				});
				if (!saved) return;
			}
			takenFiles.delete(requestKey);
		};
		put();
		const timer = window.setInterval(put, BOX_RETRY_MS);
		return () => window.clearInterval(timer);
	}, [back, composerRef, draftId, requestKey, t]);

	// A send that got no answer is looked for, with no press from anyone.
	const unanswered = request && !request.back && !busy && request.orchestratorId && request.text !== undefined ? request : undefined;
	useEffect(() => {
		if (unanswered) void checkSwarm(requestKey, orchestrator?.id);
	}, [unanswered, requestKey, orchestrator?.id]);

	// New task has no chat to show the swarm in: once the record has the goal, the
	// app goes to the orchestrator's, where the panel opens. A service with no
	// record keeps the person here.
	useEffect(() => {
		if (sourceSessionId) return;
		let left = false;
		const unsubscribe = useSwarmStore.subscribe((state, previous) => {
			const goal = state.sent[requestKey]?.at(-1);
			if (!goal?.orchestratorId || goal === previous.sent[requestKey]?.at(-1)) return;
			void readRecord(goal).then((record) => {
				if (!left && record === "found") void navigate(sessionNavigateTarget(projectId, goal.orchestratorId!, hostId ?? LOCAL_HOST));
			});
		});
		return () => {
			left = true;
			unsubscribe();
		};
	}, [sourceSessionId, requestKey, projectId, hostId, navigate]);

	const turnOff = useLatestCallback(() => {
		setSwarmOn(draftId, false);
		endSuggestions(draftId);
		// A refusal belongs to the press that was turned down.
		setError(undefined);
	});
	const toggle = useLatestCallback(() => {
		if (on) return turnOff();
		setSwarmOn(draftId, true);
		armSuggestions(draftId);
	});
	const dismissError = useLatestCallback(() => setError(undefined));
	const retry = useLatestCallback(() => void retrySwarm(requestKey, orchestrator?.id, readStaged));
	const discard = useLatestCallback(() => dropSwarmRequest(requestKey));
	const undo = useLatestCallback(() => restoreSwarmRequest(requestKey));
	const openOrchestrator = useLatestCallback(() => {
		// The chat the goal was sent to, or the project's current one once that is gone.
		const sentTo = request?.orchestratorId;
		const target = workspaces.some((workspace) => workspace.sessions.some((session) => session.id === sentTo)) ? sentTo : orchestrator?.id;
		if (target) void navigate(sessionNavigateTarget(projectId, target, hostId ?? LOCAL_HOST));
	});
	const focusGoal = useLatestCallback(() => composerRef.current?.focus());

	// Out, unanswered, or still able to be brought back: one goal at a time.
	const pending = Boolean(busy || request || discarded);
	const toggleRow = on || (shown && (availability !== "never" || terminal));
	const waiting = Boolean(paused || pending || availability === "loading" || (terminal && !on));
	const terminalReason = terminal ? t("swarm.terminalOrchestrator") : undefined;
	const menuItem = useMemo(
		() => (toggleRow ? <StartSwarmMenuItem on={on} disabled={waiting} reason={on ? undefined : terminalReason} onSelect={toggle} /> : undefined),
		[toggleRow, on, waiting, terminalReason, toggle],
	);
	const { limited, resetsAt } = useOrchestratorLimit(
		on && orchestrator?.lastTurnFailure?.usageLimited ? orchestrator.id : undefined,
		orchestrator?.lastTurnFailure?.turnId,
		hostId,
	);
	const rows = useMemo(
		() => <SwarmWorkerRows draftId={draftId} hostId={hostId} projectId={projectId} limited={limited} defaultAgent={defaultAgent || "codex"} onDone={focusGoal} />,
		[draftId, hostId, projectId, limited, defaultAgent, focusGoal],
	);

	const unfinished = discarded ?? (request && !request.back ? request : undefined);
	const lost = unfinished && looked?.clientMessageId === unfinished.clientMessageId ? looked : undefined;
	const status: SwarmCardView["status"] = discarded ? "discarded"
		: busy || !unanswered ? "sending"
		: lost?.missing ? "notDelivered" : "noReply";
	const droppable = !discarded && Boolean(lost);
	const cards = useMemo(() => {
		// New task has no chat of its own to show a card in.
		if (!sourceSessionId) return [];
		const view = (of: SwarmRequest, state: SwarmCardView["status"], canDrop = false): SwarmCardView => ({
			id: of.clientMessageId, status: state, droppable: canDrop, goal: shownGoal(of),
			workers: of.workers, createdAt: of.createdAt, afterSequence: of.afterSequence,
		});
		const delivered = sent.map((of) => view(of, "sent"));
		return unfinished ? [...delivered, view(unfinished, status, droppable)] : delivered;
	}, [sourceSessionId, sent, unfinished, status, droppable]);

	const stripRequest = sourceSessionId ? undefined : unfinished;
	const limit = useMemo(() => (limited ? <SwarmUsageLimit resetsAt={resetsAt} /> : null), [limited, resetsAt]);
	// The orchestrator's own limit says more, with its reset time.
	const underLimit = on && limited && suggestionFailure?.code === "CHAT_USAGE_LIMITED";
	// Suggestions run on Claude Code. An orchestrator on it is at the same limit, so
	// the refusal ends with that one instead of coming back with no time.
	const sameLimit = underLimit && orchestrator?.provider === "claude-code";
	useEffect(() => { if (sameLimit) dismissSuggestionFailure(draftId); }, [sameLimit, draftId]);
	const failureShown = on && !underLimit ? suggestionFailure : undefined;
	const suggestionNotice = useMemo(
		() => failureShown ? <SwarmSuggestionNotice failure={failureShown} hostId={hostId} onDismiss={() => dismissSuggestionFailure(draftId)} /> : null,
		[failureShown, hostId, draftId],
	);
	const strip = useMemo(() => {
		if (!stripRequest) return null;
		if (status === "discarded") return <UnsentMessageStrip discarded onUndo={undo} />;
		return (
			<UnsentMessageStrip
				text={[shownGoal(stripRequest), ...stripRequest.workers.map((worker) => `${agentLabel(worker.agent)} · ${worker.task}`)].join("\n")}
				attachmentCount={stripRequest.boxFiles.length}
				sending={status === "sending"}
				retryDisabled={false}
				onRetry={retry}
				onDiscard={droppable ? discard : undefined}
				label={status === "noReply" ? t("swarm.noReply") : undefined}
			/>
		);
	}, [stripRequest, status, droppable, retry, discard, undo, t]);

	const unwritten = workers.some((worker) => !worker.task.trim());
	const sendTitle = terminalReason ?? (unwritten ? t("swarm.describeTasks")
		: workers.length > 0 ? t("swarm.sendAndStartWith", { count: workers.length }) : t("swarm.sendAndStart"));
	const sendOff = on && (terminal || unwritten);
	// A Swarm mode saved on a draft may no longer be usable here, or not be known to be yet.
	const blocked = Boolean(preparing || paused || pending || availability !== "ready");
	const refusal = on && error !== undefined ? error || t("chat.draft.prepareFailed") : undefined;
	// A saved mode this box does not show, as in an ended chat. An ordinary send
	// that takes the draft turns it off, or it would return over an empty box.
	const dropUnshown = useMemo(() => (saved && !shown ? () => {
		setSwarmOn(draftId, false);
		endSuggestions(draftId);
	} : undefined), [saved, shown, draftId]);
	const box = useMemo<SwarmBox>(
		() => ({ draftSessionId: draftId, on, sendsHere, blocked, send, turnOff, menuItem, rows, strip, limit, suggestionNotice, error: refusal, dismissError, sendTitle, sendOff, cards, retry, discard, undo, openOrchestrator, dropUnshown }),
		[draftId, on, sendsHere, blocked, send, turnOff, menuItem, rows, strip, limit, suggestionNotice, refusal, dismissError, sendTitle, sendOff, cards, retry, discard, undo, openOrchestrator, dropUnshown],
	);

	return { box };
}
