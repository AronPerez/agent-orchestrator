import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { useDecisionInbox } from "../../hooks/useDecisionInbox";
import type { FileAttachmentPayload } from "../../hooks/useFileAttachments";
import { useRemoteWorkspaces, useWorkspaceQuery } from "../../hooks/useWorkspaceQuery";
import { getApiBaseUrl } from "../../lib/api-client";
import { INLINE_ATTACHMENT_BYTES, readBlobAsBase64 } from "../../lib/attachment-uploads";
import { readChatSessionDraft, type ChatDraftAttachment, type ChatDraftScope } from "../../lib/chat-drafts";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST } from "../../lib/hosts";
import type { AgentInfo } from "../../lib/agent-select-options";
import { sessionNavigateTarget } from "../../lib/navigate-to-session";
import { useUiStore } from "../../stores/ui-store";
import { findProjectOrchestrator } from "../../types/workspace";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { attachmentURL } from "../chat/messageAttachments";
import { Dialog, DialogContent } from "../ui/dialog";
import { PlanSwarmContent, type PlanEditor } from "./PlanSwarmContent";
import { StartSwarmMenuItem } from "./StartSwarmMenuItem";
import { SwarmRequestContent, type SwarmRequestState } from "./SwarmRequestContent";
import { describeSwarm, failedWorker } from "./swarm-progress";
import { checkSwarm, dropSwarmRequest, followSwarm, forgetSwarmRequest, setSwarmPlan, startSwarm, useSwarmStore, type SwarmCheckResult, type SwarmFile, type SwarmWorker } from "./swarm-request";
import { useSwarmAvailability } from "./useSwarmAvailability";

const PROGRESS_REFRESH_MS = 5_000;
const PENDING_FILES_REFRESH_MS = 200;
const NO_WORKERS: SwarmWorker[] = [];

/**
 * One message box's swarm: the + menu row, the review, and then what became of
 * it. Send is not involved.
 */
export function useSwarm({ requestKey, sourceSessionId, shown, offered, hostId, projectId, composerRef, draftScope, heldAttachments, stagedFrom, agents, defaultAgent, preparing, returnFocus, followClosed, forgetOnClose }: {
	requestKey: string;
	/** The chat asking; absent on New task. */
	sourceSessionId?: string;
	/** Whether this screen takes swarms at all. */
	shown: boolean;
	/** Whether a new one may be started here now. */
	offered: boolean;
	hostId?: string;
	projectId: string;
	composerRef: RefObject<ChatComposerHandle | null>;
	draftScope: ChatDraftScope;
	/** Files the box holds that are not staged anywhere yet. */
	heldAttachments?: FileAttachmentPayload[];
	/** Where the box's staged files are read from. */
	stagedFrom: { origin: string | undefined; sessionId: string | undefined };
	agents?: AgentInfo[];
	defaultAgent: string;
	preparing?: boolean;
	/** Takes the focus back in place of the + button, while it is on screen. */
	returnFocus?: RefObject<HTMLElement | null>;
	/** Follow progress with the dialog shut, for a screen that shows it. */
	followClosed?: boolean;
	/** A swarm that is over is forgotten once its dialog is shut and its text has left the box. */
	forgetOnClose?: boolean;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const request = useSwarmStore((state) => state.requests[requestKey]);
	const sending = useSwarmStore((state) => state.sending[requestKey]);
	const plan = useSwarmStore((state) => state.plans[requestKey]);
	const local = useWorkspaceQuery({ enabled: !hostId }).data;
	const remote = useRemoteWorkspaces().data;
	const workspaces = (hostId ? remote?.filter((workspace) => workspace.hostId === hostId) : local) ?? [];
	const projectName = workspaces.find((workspace) => workspace.id === projectId)?.name ?? "";
	const orchestrator = findProjectOrchestrator(workspaces, projectId);
	const available = useSwarmAvailability({
		enabled: offered && !request && !sending,
		hostId,
		projectId,
		orchestrator,
	});

	// Held with the box it was opened for: a chat surface can move on to another.
	const [opened, setOpened] = useState<{ key: string; view: "plan" | "request" }>();
	const view = opened?.key === requestKey ? opened.view : undefined;
	const setView = (next: "plan" | "request" | undefined) => setOpened(next ? { key: requestKey, view: next } : undefined);
	const [goal, setGoal] = useState("");
	const [editor, setEditor] = useState<PlanEditor>();
	const [checking, setChecking] = useState(false);
	/** What the last check said of a message it did not find. */
	const [checked, setChecked] = useState<{ clientMessageId: string; result: Exclude<SwarmCheckResult, "sent"> }>();

	const state: SwarmRequestState = sending ? "sending" : request?.confirmed ? "confirmed" : "unconfirmed";
	const confirmed = shown && !sending && request?.confirmed ? request : undefined;
	const following = followClosed || view === "request";
	const task = useQuery({
		queryKey: ["swarm-task", requestKey, confirmed?.orchestratorId, confirmed?.turnId],
		enabled: following && Boolean(confirmed?.turnId),
		refetchInterval: PROGRESS_REFRESH_MS,
		queryFn: async () => {
			const { data, error, response } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/task", {
				params: { path: { sessionId: confirmed!.orchestratorId }, query: { turn: confirmed!.turnId! } },
			});
			// The orchestrator is gone: there is nothing left to follow.
			if (response.status === 404) return null;
			if (error) throw error;
			return data;
		},
	});
	const calls = useDecisionInbox(following && Boolean(confirmed)).entries;
	const sessions = workspaces.flatMap((workspace) => workspace.sessions);
	const progress = describeSwarm(
		task.data ?? undefined,
		sessions,
		calls.filter((entry) => entry.sourceHostId === (hostId ?? LOCAL_HOST)).map((entry) => entry.call),
	);
	// From the route's own reason, so no worker is asked: a terminal one could not answer.
	const failed = confirmed ? failedWorker(task.data ?? undefined) : undefined;
	const name = sessions.find((session) => session.id === failed?.id)?.title;
	// The task reply can name a worker before the session list has it; the reason does not wait.
	const workerFailure = failed?.reason ? [name, failed.reason].filter(Boolean).join(": ") : undefined;
	// Over: it cannot be followed, or it ended and nothing is still at work.
	const ended = task.data?.status === "done" || task.data?.status === "failed";
	const over = Boolean(confirmed) && (!confirmed!.turnId || task.data === null || (ended && progress.working === 0 && progress.phase !== "waiting"));

	// Either answer can mean the turn was steered away, not that the swarm failed or waits.
	const taskStatus = task.data?.status;
	useEffect(() => {
		if (taskStatus === "failed" || taskStatus === "starting") void followSwarm(requestKey);
	}, [requestKey, taskStatus, view]);

	// Files still being read join the box without drawing this again, so they are asked after.
	const [filesPending, setFilesPending] = useState(false);
	useEffect(() => {
		if (view !== "plan") return;
		const read = () => setFilesPending(Boolean(composerRef.current?.hasPendingAttachments?.()));
		read();
		const timer = window.setInterval(read, PENDING_FILES_REFRESH_MS);
		return () => window.clearInterval(timer);
	}, [composerRef, view]);

	const openPlan = () => {
		// Reading the saved text also writes what is still on its way to it.
		if (composerRef.current?.hasUnsavedText?.()) {
			useUiStore.getState().showGlobalToast(t("chat.draft.saveFailed"), undefined, "error");
			return;
		}
		const text = readChatSessionDraft(draftScope).composer.text;
		setGoal(text);
		// Nothing to review yet: the goal is asked for first.
		setEditor(text.trim() ? undefined : { kind: "goal", value: "" });
		setView("plan");
	};

	const saveGoal = (next: string) => {
		composerRef.current?.setDraft(next);
		if (composerRef.current?.hasUnsavedText?.()) useUiStore.getState().showGlobalToast(t("chat.draft.saveFailed"), undefined, "error");
		setGoal(next);
	};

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

	const start = async () => {
		if (composerRef.current?.hasPendingAttachments?.()) return;
		const draft = readChatSessionDraft(draftScope).composer;
		setView("request");
		const result = await startSwarm({
			hostId,
			projectId,
			sessionId: sourceSessionId,
			goal,
			draftText: draft.text,
			workers: plan?.workers ?? NO_WORKERS,
			files: [
				...draft.attachments.map(stagedFile),
				...(heldAttachments ?? []).map((held): SwarmFile => ({ mimeType: held.mimeType, read: async () => held })),
			],
		});
		if (result.status === "refused") setView("plan");
	};

	const check = async () => {
		if (!request) return;
		setChecking(true);
		try {
			const result = await checkSwarm(requestKey, orchestrator?.id);
			if (result !== "sent") setChecked({ clientMessageId: request.clientMessageId, result });
		} finally {
			setChecking(false);
		}
	};

	const close = () => {
		if (forgetOnClose && view === "request" && over && request?.boxCleared) forgetSwarmRequest(requestKey);
		setView(undefined);
	};
	const openSession = (sessionId: string) => {
		close();
		void navigate(sessionNavigateTarget(projectId, sessionId, hostId ?? LOCAL_HOST));
	};
	const checkResult = request && checked?.clientMessageId === request.clientMessageId ? checked.result : undefined;
	// Once confirmed, the task names the session holding the goal. Until then it is the chat
	// the message was sent to, or the project's current one once that is gone.
	const orchestratorChat = state === "confirmed"
		? task.data?.sessionIds[0] ?? request!.orchestratorId
		: sessions.some((session) => session.id === request?.orchestratorId) ? request?.orchestratorId : orchestrator?.id;
	// A refused start leaves no request: the plan and its reason are what there is to show.
	const dialogView = view === "request" && !sending && !request ? (plan?.error === undefined ? undefined : "plan") : view;

	const dialog: ReactNode = (
		<Dialog open={dialogView !== undefined} onOpenChange={(open) => { if (!open) close(); }}>
			{dialogView === undefined ? null : (
				<DialogContent
					showCloseButton={false}
					className="max-h-full w-dialog-xl! max-w-none overflow-y-auto"
					onOpenAutoFocus={(event) => {
						// On the dialog itself: a first button would look pressed after a plain click.
						event.preventDefault();
						(event.currentTarget as HTMLElement).focus();
					}}
					onEscapeKeyDown={(event) => {
						// Escape shuts an open field first; an empty goal has nothing to go back to.
						if (dialogView !== "plan" || !editor || (editor.kind === "goal" && !goal.trim())) return;
						event.preventDefault();
						setEditor(undefined);
					}}
					onCloseAutoFocus={(event) => {
						event.preventDefault();
						if (returnFocus?.current) returnFocus.current.focus();
						else composerRef.current?.focusAddMenu?.();
					}}
				>
					{dialogView === "plan" ? (
						<PlanSwarmContent
							projectName={projectName}
							goal={goal}
							onSaveGoal={saveGoal}
							workers={plan?.workers ?? NO_WORKERS}
							onWorkers={(workers) => setSwarmPlan(requestKey, { workers })}
							editor={editor}
							onEditor={setEditor}
							error={plan?.error}
							agents={agents}
							defaultAgent={defaultAgent}
							hostId={hostId}
							startDisabled={preparing || filesPending || !goal.trim()}
							onStart={() => void start()}
							onBack={close}
						/>
					) : (
						<SwarmRequestContent
							state={state}
							projectName={projectName}
							goal={sending?.goal ?? request?.goal ?? ""}
							progress={progress}
							workerFailure={workerFailure}
							checkResult={checkResult}
							checking={checking}
							onClose={() => {
								close();
								if (checkResult === "missing") dropSwarmRequest(requestKey);
							}}
							onDiscard={() => {
								close();
								dropSwarmRequest(requestKey);
							}}
							onCheck={() => void check()}
							onOpenSession={openSession}
							onOpenFleet={() => {
								close();
								void navigate({ to: "/fleet" });
							}}
							onOpenOrchestrator={orchestratorChat ? () => openSession(orchestratorChat) : undefined}
							onOpenDecision={(call) => {
								close();
								void navigate({ to: "/decisions", search: { call } });
							}}
						/>
					)}
				</DialogContent>
			)}
		</Dialog>
	);

	const running = shown && Boolean(sending || request);
	// The row keeps one handler, so the memoised composer is not redrawn by each render here.
	const select = useRef(() => {});
	select.current = running ? () => setView("request") : openPlan;
	const onSelect = useCallback(() => select.current(), []);
	const offerRow = running || available;
	const menuItem = useMemo(
		() => (offerRow ? <StartSwarmMenuItem running={running} onSelect={onSelect} /> : undefined),
		[offerRow, running, onSelect],
	);

	return {
		menuItem,
		dialog,
		request: shown ? request : undefined,
		sending: shown ? sending : undefined,
		confirmed,
		state,
		progress,
		openRequest: () => setView("request"),
	};
}
