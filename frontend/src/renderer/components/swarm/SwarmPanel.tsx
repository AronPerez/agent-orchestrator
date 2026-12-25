import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import type { ReactNode } from "react";
import { Trans, useTranslation } from "react-i18next";
import { ChevronRight, CircleAlert, CircleCheck, Clock3, Square } from "@/components/app-icons";
import { conversationQueryKey } from "../../hooks/useConversation";
import { agentLabel } from "../../lib/agent-options";
import { apiErrorCode } from "../../lib/api-client";
import { clientForSessionHost } from "../../lib/host-clients";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { LOCAL_HOST, type HostId } from "../../lib/hosts";
import { sessionNavigateTarget } from "../../lib/navigate-to-session";
import { cn } from "../../lib/utils";
import { formatResetTime } from "../../lib/usage-limits";
import type { ConversationActivity } from "../../types/conversation";
import type { WorkspaceSession } from "../../types/workspace";
import { AgentAvatar } from "../AgentAvatar";
import { cardQuestions } from "../chat/BotQuestionCard";
import { approvalWording } from "../chat/ChatTimelineItems";
import { stagedAttachmentParts } from "../chat/messageAttachments";
import { SessionMarkerIcon } from "../SessionMarkerGlyph";
import { SessionOpenQuestions } from "../SessionOpenQuestions";
import { Button } from "../ui/button";
import { Pressable } from "../ui/pressable";
import type { Swarm, SwarmPanelState, SwarmQuestion, SwarmWorkerRow, SwarmWorkerStateWord } from "./swarm-record";
import { swarmPageKey, useSwarmStatus } from "./useSwarmRecords";

// What the app appends to a goal for the orchestrator's agent. It is not part of the person's goal.
const REQUESTED_WORKERS = "\n\nRequested workers (you may change them):";

const goalText = (goal: string) => {
	const body = stagedAttachmentParts(goal).body;
	const at = body.indexOf(REQUESTED_WORKERS);
	return (at < 0 ? body : body.slice(0, at)).trim();
};

const STATE_KEYS = {
	inProgress: "swarm.state.inProgress",
	needsYou: "decisions.state.needsYou",
	paused: "swarm.state.paused",
	finished: "swarm.state.finished",
	failed: "chat.subagent.state.failed",
	stopped: "chat.subagent.state.stopped",
} as const satisfies Record<SwarmPanelState, string>;

const STATE_TONES: Partial<Record<SwarmPanelState, string>> = { needsYou: "text-status-in-review", finished: "text-success" };

const WORKER_STATES = {
	needsYou: { label: "decisions.state.needsYou", icon: <SessionMarkerIcon aria-hidden="true" marker="input" />, tone: "text-status-in-review" },
	working: { label: "chat.subagent.state.working", icon: <span aria-hidden="true" className="size-1.5 rounded-full bg-status-working" />, tone: "text-muted-foreground" },
	waiting: { label: "swarm.worker.waiting", icon: <Clock3 aria-hidden="true" className="size-icon-xs" />, tone: "text-muted-foreground" },
	done: { label: "chat.subagent.state.done", icon: <CircleCheck aria-hidden="true" className="size-icon-xs text-success" />, tone: "text-muted-foreground" },
	notStarted: { label: "swarm.worker.notStarted", icon: <CircleAlert aria-hidden="true" className="size-icon-xs" />, tone: "text-warning" },
	failed: { label: "chat.subagent.state.failed", icon: null, tone: "text-destructive" },
	stopped: { label: "chat.subagent.state.stopped", icon: <Square aria-hidden="true" className="size-icon-xs" />, tone: "text-passive" },
} as const satisfies Record<Exclude<SwarmWorkerStateWord, "deleted">, { label: string; icon: ReactNode; tone: string }>;

function WorkerState({ state }: { state: keyof typeof WORKER_STATES }) {
	const { t } = useTranslation();
	const { icon, label, tone } = WORKER_STATES[state];
	return (
		<span className={cn("flex shrink-0 items-center gap-1.5 text-xs", tone)}>
			{icon}
			{t(label)}
		</span>
	);
}

function WorkerRow({ row, onOpen }: { row: SwarmWorkerRow; onOpen: (sessionId: string) => void }) {
	const { t, i18n } = useTranslation();
	if (row.state === "deleted") {
		return <li className="px-2 py-3 text-sm text-muted-foreground wrap-anywhere">{t("swarm.worker.deletedName", { ...VALUES_AS_TYPED, name: row.name })}</li>;
	}
	const resets = row.pausedUntil ? formatResetTime(row.pausedUntil, new Date(), i18n.language) : null;
	const line = resets ? t("swarm.worker.pausedUntil", { ...VALUES_AS_TYPED, time: resets }) : row.line;
	const content = (
		<>
			<AgentAvatar decorative provider={row.agent ?? "claude-code"} className="mt-0.5 size-icon-md shrink-0" />
			<span className="flex min-w-0 flex-1 flex-col gap-0.5">
				{/* In a narrow panel the agent and state move down before the name is cut. */}
				<span className="flex min-w-0 flex-wrap items-center gap-x-2">
					<span className="max-w-full min-w-0 truncate text-sm font-medium text-foreground">{row.name}</span>
					{row.agent ? <span className="shrink-0 text-xs text-passive">{agentLabel(row.agent)}</span> : null}
					{row.state ? (
						<span className="ml-auto flex">
							<WorkerState state={row.state} />
						</span>
					) : null}
				</span>
				{line ? <span className="line-clamp-2 text-sm text-muted-foreground wrap-anywhere">{line}</span> : null}
				{row.reused ? <span className="text-caption text-passive">{t("swarm.worker.otherWork")}</span> : null}
			</span>
		</>
	);
	return (
		<li>
			{row.canOpen ? (
				<Pressable className="group flex w-full items-start gap-2 rounded-md px-2 py-3 hover:bg-interactive-hover focus-visible:bg-interactive-hover" onClick={() => onOpen(row.sessionId!)}>
					{content}
					<ChevronRight aria-hidden="true" className="size-icon-sm shrink-0 self-center text-passive group-hover:text-foreground" />
				</Pressable>
			) : (
				<div className="flex w-full items-start gap-2 px-2 py-3">{content}</div>
			)}
		</li>
	);
}

function Question({ question, asker, hostId, onOpen }: { question: SwarmQuestion; asker?: WorkspaceSession; hostId?: HostId; onOpen: (sessionId: string) => void }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const { sessionId } = question;
	const activity = question.activity as unknown as ConversationActivity;
	// Buttons answer one single choice; anything else is answered in its chat,
	// and a permission is never given from here.
	const approval = activity.activityKind === "approval" ? approvalWording(activity) : undefined;
	const cards = approval ? undefined : cardQuestions(activity, asker?.provider);
	const card = cards?.length === 1 && !cards[0]!.multi ? cards[0] : undefined;
	const message = approval?.question ?? (typeof activity.detail?.message === "string" ? activity.detail.message : activity.summary);
	const answer = useMutation({
		mutationFn: async (value: string) => {
			const { error } = await clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/conversation/inputs/{requestId}/resolve", {
				params: { path: { sessionId, requestId: activity.requestId! } },
				body: { action: "accept", content: { [card!.name]: value } },
			});
			if (error && apiErrorCode(error) !== "CHAT_REQUEST_NOT_PENDING") throw error;
		},
		onSuccess: () =>
			Promise.all([
				queryClient.invalidateQueries({ queryKey: swarmPageKey(hostId, sessionId) }),
				queryClient.invalidateQueries({ queryKey: conversationQueryKey(sessionId, hostId) }),
			]),
	});
	const name = asker?.kind === "orchestrator" ? t("swarm.orchestrator") : (asker?.title ?? sessionId);
	return (
		<div className="flex min-w-0 flex-col items-start gap-2 rounded-lg border border-border p-3" role="group" aria-label={card?.prompt ?? message}>
			<p className="w-full text-sm font-medium text-foreground wrap-anywhere">{card?.prompt ?? message}</p>
			{/* A plan is too long to repeat here; its title already names it. */}
			{approval && approval.plan === undefined ? (
				<p className="line-clamp-4 w-full font-mono text-xs whitespace-pre-wrap text-muted-foreground wrap-anywhere" title={approval.subject}>
					{approval.subject}
				</p>
			) : null}
			<p className="text-sm text-muted-foreground">
				<Trans
					{...VALUES_AS_TYPED}
					t={t}
					i18nKey="swarm.askedBy"
					values={{ name }}
					components={{ session: <Pressable className="rounded-xs underline underline-offset-2 hover:text-foreground focus-visible:text-foreground" onClick={() => onOpen(sessionId)} /> }}
				/>
			</p>
			{card ? (
				<div className="flex flex-wrap gap-2">
					{card.options.map((option) => (
						<Button key={option.value} size="sm" type="button" variant="secondary" disabled={answer.isPending || answer.isSuccess} onClick={() => answer.mutate(option.value)}>
							{option.label}
						</Button>
					))}
				</div>
			) : null}
			{answer.isError ? (
				<p role="alert" className="text-sm text-destructive">
					{t("bots.question.sendFailed")}
				</p>
			) : null}
		</div>
	);
}

/** The right panel's view of one swarm: its goal, how it stands and its workers. */
export function SwarmPanel({ swarm, hostId, onViewResult }: { swarm: Swarm; hostId?: HostId; onViewResult?: () => void }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const { sessions, rows, state, questions, callers } = useSwarmStatus(swarm, hostId);
	const open = (sessionId: string) => void navigate(sessionNavigateTarget(swarm.projectId, sessionId, hostId ?? LOCAL_HOST));
	const goal = goalText(swarm.goal);
	const failure = state === "failed" || state === "stopped";
	const reason = !failure ? undefined : swarm.reasonCode === "goal_session_deleted" ? t("swarm.worker.sessionDeleted") : swarm.reason;
	return (
		<div className="board-scrollbar h-full min-h-0 overflow-y-auto select-text" data-testid="swarm-panel">
			{/* A full tab is far wider than the panel: keep the rows a readable length. */}
			<div className="mx-auto flex min-h-full w-full max-w-180 flex-col gap-3 px-3 pb-3">
				<header className="flex min-w-0 flex-col gap-3">
					<div className="-mx-3 border-b border-border px-3">
						{/* The line's right end is kept free for the panel's own actions. */}
						<div className="flex min-h-control-form items-center justify-between gap-2">
							<p role="status" className={cn("flex items-center gap-1.5 text-xs", STATE_TONES[state] ?? "text-muted-foreground")}>
								{state === "needsYou" ? <SessionMarkerIcon aria-hidden="true" marker="input" /> : null}
								{t(STATE_KEYS[state])}
							</p>
						</div>
						{reason ? <p className="pb-2 text-sm text-muted-foreground wrap-anywhere">{reason}</p> : null}
					</div>
					<p className="line-clamp-4 text-sm font-medium whitespace-pre-line text-foreground wrap-anywhere" title={goal}>
						{goal}
					</p>
				</header>
				{questions.map((question) => (
					<Question key={question.activity.id} question={question} asker={sessions.get(question.sessionId)} hostId={hostId} onOpen={open} />
				))}
				{/* The section pads itself, as it does in session details. */}
				{callers.map((caller) => (
					<div key={caller.id} className="-mx-3">
						<SessionOpenQuestions session={caller} hostId={hostId} />
					</div>
				))}
				{rows.length > 0 ? (
					<ul aria-label={t("swarm.workers")} className="-mx-2 flex flex-col divide-y divide-border border-t border-border">
						{rows.map((row) => (
							<WorkerRow key={row.key} row={row} onOpen={open} />
						))}
					</ul>
				) : swarm.state === "open" ? (
					<p className="border-t border-border pt-3 text-sm text-muted-foreground">{t("swarm.waitingForWorkers")}</p>
				) : null}
				{swarm.state === "done" && onViewResult ? (
					<div className="mt-auto pt-2">
						<Button size="sm" type="button" variant="secondary" onClick={onViewResult}>
							{t("swarm.viewResult")}
						</Button>
					</div>
				) : null}
			</div>
		</div>
	);
}
