import { useQueries, useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useEffect, useRef, useState, type ReactNode, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { useDecisionInbox } from "../../hooks/useDecisionInbox";
import { purgeFileAttachments, type FileAttachmentPayload } from "../../hooks/useFileAttachments";
import { useRemoteWorkspaces, useWorkspaceQuery } from "../../hooks/useWorkspaceQuery";
import { getApiBaseUrl } from "../../lib/api-client";
import { INLINE_ATTACHMENT_BYTES, readBlobAsBase64 } from "../../lib/attachment-uploads";
import { chatDraftScopeKey, readChatSessionDraft, writeChatAttachments, writeChatComposerText, type ChatDraftAttachment, type ChatDraftScope } from "../../lib/chat-drafts";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST } from "../../lib/hosts";
import type { AgentInfo } from "../../lib/agent-select-options";
import { sessionNavigateTarget } from "../../lib/navigate-to-session";
import { useUiStore } from "../../stores/ui-store";
import { findProjectOrchestrator } from "../../types/workspace";
import { Users } from "../app-icons";
import type { ChatComposerHandle } from "../chat/ChatComposer";
import { attachmentURL } from "../chat/messageAttachments";
import { Button } from "../ui/button";
import { Dialog, DialogContent } from "../ui/dialog";
import { PlanSwarmContent, type PlanEditor } from "./PlanSwarmContent";
import { shownSwarmGoal, SwarmRequestContent, swarmTitle, type SwarmRequestState } from "./SwarmRequestContent";
import { aWorkerFailed, describeSwarm } from "./swarm-progress";
import { checkSwarm, dropSwarmRequest, forgetSwarmRequest, setSwarmPlan, startSwarm, swarmKey, useSwarmStore, type SwarmCheckResult, type SwarmFile, type SwarmWorker } from "./swarm-request";
import { useSwarmAvailability } from "./useSwarmAvailability";

const PROGRESS_REFRESH_MS = 5_000;
const NO_WORKERS: SwarmWorker[] = [];

/** The task route's reading of one session's turn, or of its latest one. */
async function readTask(hostId: string | undefined, sessionId: string, turn?: string) {
	const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/task", {
		params: { path: { sessionId }, query: { turn } },
	});
	if (error) throw error;
	return data;
}

/**
 * "Plan swarm" on New task. `button` goes on the Goal line, `page` stands in for
 * the writing box while a request is out, and `dialog` holds the plan and then
 * what became of it. Send is not involved.
 */
export function useNewTaskSwarm({ enabled, hostId, projectId, hasText, goalOpen, preparing, composerRef, draftScope, heldAttachments, stagedFrom, agents, defaultAgent, tray }: {
	/** Whether this page's project can take a swarm at all. */
	enabled: boolean;
	hostId?: string;
	projectId: string;
	hasText: boolean;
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
}): { button: ReactNode; page: ReactNode; dialog: ReactNode } {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const key = swarmKey(hostId, projectId);
	const request = useSwarmStore((state) => state.requests[key]);
	const sending = useSwarmStore((state) => state.sending[key]);
	const plan = useSwarmStore((state) => state.plans[key]);
	const local = useWorkspaceQuery({ enabled: !hostId }).data;
	const remote = useRemoteWorkspaces().data;
	const workspaces = (hostId ? remote?.filter((workspace) => workspace.hostId === hostId) : local) ?? [];
	const projectName = workspaces.find((workspace) => workspace.id === projectId)?.name ?? "";
	const orchestrator = findProjectOrchestrator(workspaces, projectId);
	const available = useSwarmAvailability({
		enabled: enabled && hasText && !goalOpen && !request && !sending,
		hostId,
		projectId,
		orchestrator,
	});

	const [view, setView] = useState<"plan" | "request">();
	const [goal, setGoal] = useState("");
	const [editor, setEditor] = useState<PlanEditor>();
	const [checking, setChecking] = useState(false);
	/** What the last check said of a message it did not find. */
	const [checked, setChecked] = useState<{ clientMessageId: string; result: Exclude<SwarmCheckResult, "sent"> }>();
	const planButton = useRef<HTMLButtonElement>(null);
	const cardButton = useRef<HTMLButtonElement>(null);
	const closingFrom = useRef<"plan" | "request">("plan");

	const state: SwarmRequestState = sending ? "sending" : request?.confirmed ? "confirmed" : "unconfirmed";
	const confirmed = enabled && !sending && request?.confirmed ? request : undefined;
	const task = useQuery({
		queryKey: ["swarm-task", key, confirmed?.orchestratorId, confirmed?.turnId],
		enabled: Boolean(confirmed?.turnId),
		refetchInterval: PROGRESS_REFRESH_MS,
		queryFn: () => readTask(hostId, confirmed!.orchestratorId, confirmed!.turnId),
	});
	const calls = useDecisionInbox(Boolean(confirmed)).entries;
	const sessions = workspaces.flatMap((workspace) => workspace.sessions);
	const progress = describeSwarm(
		task.data,
		sessions,
		calls.filter((entry) => entry.sourceHostId === (hostId ?? LOCAL_HOST)).map((entry) => entry.call),
	);
	// The route names only the first worker that failed, so each one is asked for its own reason.
	const asked = confirmed && aWorkerFailed(task.data) ? progress.workers : [];
	const failures = useQueries({
		queries: asked.map((worker) => ({
			queryKey: ["swarm-task", key, worker.id],
			refetchInterval: PROGRESS_REFRESH_MS,
			queryFn: () => readTask(hostId, worker.id),
		})),
	}).flatMap(({ data }, index) =>
		data?.status === "failed" && data.reason ? [{ id: asked[index]!.id, title: asked[index]!.title, reason: data.reason }] : []);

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

	const page = enabled && (sending || request) ? (
		<div className="flex min-h-0 flex-1 flex-col items-center justify-center px-4">
			<div className="w-full max-w-2xl">
				<h1 className="mb-5 text-center text-2xl font-normal tracking-tight text-foreground sm:text-3xl">{t("swarm.request")}</h1>
				<div className="rounded-(--radius-chat-composer) border border-border bg-surface p-4">
					<p className="flex items-center gap-2 text-control text-muted-foreground">
						<Users aria-hidden="true" className="size-icon-md" />
						{swarmTitle(t, state, progress)}
					</p>
					<div className="mt-2 flex items-center gap-3">
						<p className="line-clamp-3 min-w-0 flex-1 break-words text-sm text-foreground">{shownSwarmGoal(t, sending?.goal ?? request.goal)}</p>
						<Button ref={cardButton} variant="secondary" onClick={() => setView("request")}>
							{t(state === "unconfirmed" ? "swarm.viewRequest" : "swarm.view")}
						</Button>
					</div>
				</div>
				<div className="chat-composer-tray flex items-center">{tray}</div>
			</div>
		</div>
	) : null;

	const openPlan = () => {
		// Reading the saved text also writes what is still on its way to it.
		if (composerRef.current?.hasUnsavedText?.()) {
			useUiStore.getState().showGlobalToast(t("chat.draft.saveFailed"), undefined, "error");
			return;
		}
		setGoal(readChatSessionDraft(draftScope).composer.text);
		setEditor(undefined);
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
			goal,
			draftText: draft.text,
			workers: plan?.workers ?? NO_WORKERS,
			files: [
				...draft.attachments.map(stagedFile),
				...heldAttachments.map((held): SwarmFile => ({ mimeType: held.mimeType, read: async () => held })),
			],
		});
		if (result.status === "refused") setView("plan");
	};

	const check = async () => {
		if (!request) return;
		setChecking(true);
		try {
			const result = await checkSwarm(key, orchestrator?.id);
			if (result !== "sent") setChecked({ clientMessageId: request.clientMessageId, result });
		} finally {
			setChecking(false);
		}
	};

	const close = () => setView(undefined);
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
	const shown = view === "request" && !sending && !request ? (plan?.error === undefined ? undefined : "plan") : view;
	if (shown) closingFrom.current = shown;

	const dialog = (
		<Dialog open={shown !== undefined} onOpenChange={(open) => { if (!open) close(); }}>
			{shown === undefined ? null : (
				<DialogContent
					showCloseButton={false}
					className="max-h-full w-dialog-xl! max-w-none overflow-y-auto"
					onEscapeKeyDown={(event) => {
						if (shown !== "plan" || !editor) return;
						event.preventDefault();
						setEditor(undefined);
					}}
					onCloseAutoFocus={(event) => {
						const opener = closingFrom.current === "plan" ? planButton.current : cardButton.current;
						if (!opener) return;
						event.preventDefault();
						opener.focus();
					}}
				>
					{shown === "plan" ? (
						<PlanSwarmContent
							projectName={projectName}
							goal={goal}
							onSaveGoal={saveGoal}
							workers={plan?.workers ?? NO_WORKERS}
							onWorkers={(workers) => setSwarmPlan(key, { workers })}
							editor={editor}
							onEditor={setEditor}
							error={plan?.error}
							agents={agents}
							defaultAgent={defaultAgent}
							hostId={hostId}
							startDisabled={preparing || !goal.trim()}
							onStart={() => void start()}
							onBack={close}
						/>
					) : (
						<SwarmRequestContent
							state={state}
							projectName={projectName}
							goal={sending?.goal ?? request?.goal ?? ""}
							progress={progress}
							failures={failures}
							checkResult={checkResult}
							checking={checking}
							onClose={() => {
								close();
								if (checkResult === "missing") dropSwarmRequest(key);
							}}
							onDiscard={() => {
								close();
								dropSwarmRequest(key);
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

	return {
		button: available ? (
			// The Goal line is inside the message box's form, where a bare button would send it.
			<Button ref={planButton} type="button" variant="ghost" size="xs" onClick={openPlan}>
				<Users aria-hidden="true" />
				{t("swarm.plan")}
			</Button>
		) : null,
		page,
		dialog,
	};
}
