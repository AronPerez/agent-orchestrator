import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { AoError } from "../../../../../packages/shared/telemetry/ao-error";
import { useNavigate } from "@tanstack/react-router";
import { useContext, useEffect, useRef, type ReactNode, type KeyboardEvent } from "react";
import { Trans, useTranslation } from "react-i18next";
import { Check, ChevronRight, CircleAlert, CircleCheck, Clock3, Square } from "@/components/app-icons";
import { conversationQueryKey } from "../../hooks/useConversation";
import { agentLabel } from "../../lib/agent-options";
import { apiErrorCode } from "../../lib/api-client";
import { clientForSessionHost } from "../../lib/host-clients";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { LOCAL_HOST, sessionUiKey, type HostId } from "../../lib/hosts";
import { sessionNavigateTarget } from "../../lib/navigate-to-session";
import { requestSessionChat, requestSessionSearchReveal } from "../../lib/session-search-reveal";
import { cn } from "../../lib/utils";
import { formatResetTime } from "../../lib/usage-limits";
import type { ConversationActivity } from "../../types/conversation";
import type { WorkspaceSession } from "../../types/workspace";
import { AgentAvatar } from "../AgentAvatar";
import { cardQuestions } from "../chat/BotQuestionCard";
import { approvalWording } from "../chat/ChatTimelineItems";
import { InspectorPanelVisibleContext } from "../InspectorPanelVisibleContext";
import { SessionMarkerIcon } from "../SessionMarkerGlyph";
import { SessionOpenQuestions } from "../SessionOpenQuestions";
import { Button } from "../ui/button";
import { Pressable } from "../ui/pressable";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "../ui/tabs";
import { swarmReason, workerReason } from "./swarm-failure";
import { type Swarm, type SwarmPanelState, type SwarmQuestion, type SwarmWorkerRow, type SwarmWorkerStateWord } from "./swarm-record";
import { entryMessageId, leaveOtherSwarms, patchSwarmView, refreshSwarmFeeds, swarmViewKey, useSwarmView, type SwarmTab, type SwarmUpdate } from "./swarm-feed";
import { SwarmReplay } from "./SwarmReplay";
import { SwarmUpdates } from "./SwarmUpdates";
import { isWaitingQuestion, useSwarmFeed, type SwarmFeedState } from "./useSwarmFeed";
import { SWARM_POLL_MS, swarmPageKey, useSwarmStatus } from "./useSwarmRecords";

const STATE_KEYS = {
	inProgress: "swarm.state.inProgress",
	needsYou: "decisions.state.needsYou",
	paused: "swarm.state.paused",
	finished: "swarm.state.finished",
	failed: "chat.subagent.state.failed",
	stopped: "chat.subagent.state.stopped",
} as const satisfies Record<SwarmPanelState, string>;

const STATE_TONES: Partial<Record<SwarmPanelState, string>> = { needsYou: "text-status-in-review-text", finished: "text-success" };

const WORKER_STATES = {
	needsYou: { label: "decisions.state.needsYou", icon: <SessionMarkerIcon aria-hidden="true" marker="input" />, tone: "text-status-in-review-text" },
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

function WorkerRow({ swarm, row, onOpen }: { swarm: Swarm; row: SwarmWorkerRow; onOpen: (sessionId: string) => void }) {
	const { t, i18n } = useTranslation();
	if (row.state === "deleted") {
		return <li className="px-2 py-3 text-sm text-muted-foreground wrap-anywhere">{t("swarm.worker.deletedName", { ...VALUES_AS_TYPED, name: row.name })}</li>;
	}
	const resets = row.pausedUntil ? formatResetTime(row.pausedUntil, new Date(), i18n.language) : null;
	const line = resets ? t("swarm.worker.pausedUntil", { ...VALUES_AS_TYPED, time: resets }) : row.lineIsReason ? workerReason(swarm, row, t) : row.line;
	const content = (
		<>
			<AgentAvatar decorative provider={row.agent ?? ""} className="mt-0.5 size-icon-md shrink-0" />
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

function ConversationQuestion({ update, asker, hostId, onOpen }: { update: SwarmUpdate; asker?: WorkspaceSession; hostId?: HostId; onOpen: (sessionId: string) => void }) {
	const { t } = useTranslation();
	const sessionId = update.from.sessionId;
	const page = useQuery({
		queryKey: swarmPageKey(hostId, sessionId),
		queryFn: async () => {
			const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/conversation", { params: { path: { sessionId }, query: { limit: 100 } } });
			if (error || !data) throw new AoError("SWARM_CONVERSATION_UNREADABLE", "conversation unreadable");
			return data;
		},
		refetchInterval: ({ state }) => {
			const saved = state.data?.activities.find((item) => `question:${item.id}` === update.id);
			return saved?.status === "pending" || (!saved && update.state !== "resolved") ? SWARM_POLL_MS : false;
		},
		retry: false,
	});
	const activity = page.data?.activities.find((item) => `question:${item.id}` === update.id);
	return activity ? <Question question={{ sessionId, activity }} asker={asker} hostId={hostId} onOpen={onOpen} inline /> : !page.isPending && update.state === "resolved" ? <p role="status" className="text-sm text-muted-foreground">{t("swarm.feed.answered")}</p> : null;
}

function Question({ question, asker, hostId, onOpen, inline = false }: { question: SwarmQuestion; asker?: WorkspaceSession; hostId?: HostId; onOpen: (sessionId: string) => void; inline?: boolean }) {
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
	const check = useMutation({
		mutationFn: async () => {
			const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/conversation", {
				params: { path: { sessionId }, query: { limit: 100 } },
			});
			if (error || !data) return { state: "unconfirmed" as const };
			const saved = data.activities.find((item) => item.id === question.activity.id && item.requestId === activity.requestId);
			if (!saved) return { state: "unconfirmed" as const };
			const detail = saved.detail as Record<string, unknown> | undefined;
			if (saved.status === "pending") return { state: "pending" as const };
			if (saved.status === "resolved" && detail?.action === "accept") {
				const content = detail.content as Record<string, unknown> | undefined;
				const value = card && content?.[card.name];
				return { state: "answered" as const, choice: typeof value === "string" ? card?.options.find((option) => option.value === value)?.label ?? value : undefined };
			}
			if (saved.status === "resolved" && detail?.action === "decline") return { state: "skipped" as const };
			if (saved.status === "cancelled" || saved.status === "failed" || (saved.status === "resolved" && (detail?.action === "cancel" || detail?.resolvedBy === "provider"))) return { state: "withdrawn" as const };
			return { state: "unconfirmed" as const };
		},
	});
	const answer = useMutation({
		mutationFn: async (value: string) => {
			try {
				const { error } = await clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/conversation/inputs/{requestId}/resolve", {
					params: { path: { sessionId, requestId: activity.requestId! } },
					body: { action: "accept", content: { [card!.name]: value } },
				});
				if (!error) return "answered" as const;
				const code = apiErrorCode(error);
				if (code === "CHAT_REQUEST_NOT_PENDING") return "closed" as const;
				if (code === "CHAT_REPLY_UNDELIVERED" || code === "CHAT_REPLY_UNCONFIRMED") return "delivery" as const;
				return code ? "refused" as const : "unconfirmed" as const;
			} catch {
				return "unconfirmed" as const;
			}
		},
		onSuccess: (result) => {
			if (result === "closed") { check.mutate(); return; }
			if (result !== "answered") return;
			refreshSwarmFeeds(queryClient);
			return Promise.all([
				queryClient.invalidateQueries({ queryKey: swarmPageKey(hostId, sessionId) }),
				queryClient.invalidateQueries({ queryKey: conversationQueryKey(sessionId, hostId) }),
			]);
		},
	});
	const stored = question.activity.detail as Record<string, unknown> | undefined;
	const savedChoice = card && (stored?.content as Record<string, unknown> | undefined)?.[card.name];
	const choice = check.data?.choice ?? (typeof savedChoice === "string" ? card?.options.find((option) => option.value === savedChoice)?.label ?? savedChoice : undefined);
	const historical = question.activity.status === "resolved" && stored?.action === "accept" ? "answered" : question.activity.status === "resolved" && stored?.action === "decline" ? "skipped" : question.activity.status === "cancelled" || question.activity.status === "failed" || (question.activity.status === "resolved" && (stored?.action === "cancel" || stored?.resolvedBy === "provider")) ? "withdrawn" : undefined;
	const hardUnconfirmed = answer.data === "delivery";
	const status = hardUnconfirmed ? "unconfirmed" : check.data?.state ?? (!answer.data ? historical : undefined);
	const canAnswer = question.activity.status === "pending" && !answer.isPending && !check.isPending && (!answer.data || answer.data === "refused" || (answer.data === "unconfirmed" && status === "pending"));
	const name = asker?.kind === "orchestrator" ? t("swarm.orchestrator") : (asker?.title ?? sessionId);
	return (
		<div className={inline ? "flex min-w-0 flex-col items-start gap-2" : "flex min-w-0 flex-col items-start gap-2 rounded-lg border border-border p-3"} role="group" aria-label={card?.prompt ?? message}>
			{!inline ? <p className="w-full text-sm font-medium text-foreground wrap-anywhere">{card?.prompt ?? message}</p> : null}
			{inline && card?.asked.context ? <p className="text-sm whitespace-pre-wrap text-muted-foreground wrap-anywhere">{card.asked.context}</p> : null}
			{/* A plan is too long to repeat here; its title already names it. */}
			{approval && approval.plan === undefined ? (
				<p className="line-clamp-4 w-full font-mono text-xs whitespace-pre-wrap text-muted-foreground wrap-anywhere" title={approval.subject}>
					{approval.subject}
				</p>
			) : null}
			{!inline ? <p className="text-sm text-muted-foreground">
				<Trans
					{...VALUES_AS_TYPED}
					t={t}
					i18nKey="swarm.askedBy"
					values={{ name }}
					components={{ session: <Pressable className="rounded-xs underline underline-offset-2 hover:text-foreground focus-visible:text-foreground" onClick={() => onOpen(sessionId)} /> }}
				/>
			</p> : null}
			{answer.isPending ? <p role="status" className="text-sm text-muted-foreground">{t("chat.login.status.sending")}</p> : null}
			{check.isPending ? <p role="status" className="text-sm text-muted-foreground">{t("session.statusChecking")}</p> : null}
			{answer.isSuccess && answer.data === "answered" ? <p role="status" className="flex items-center gap-1 text-sm text-success"><Check aria-hidden="true" className="size-icon-sm shrink-0" /><span className="wrap-anywhere">{t("swarm.question.answered", { ...VALUES_AS_TYPED, choice: card?.options.find((option) => option.value === answer.variables)?.label ?? answer.variables })}</span></p> : null}
			{status === "answered" ? choice ? <p role="status" className="flex items-center gap-1 text-sm text-success"><Check aria-hidden="true" className="size-icon-sm shrink-0" /><span className="wrap-anywhere">{t("swarm.question.answered", { ...VALUES_AS_TYPED, choice })}</span></p> : <p role="status" className="text-sm text-muted-foreground">{t("swarm.feed.answered")}</p> : null}
			{status === "withdrawn" ? <p role="status" className="text-sm text-muted-foreground">{t("swarm.question.withdrawn")}</p> : null}
			{status === "skipped" ? <p role="status" className="text-sm text-muted-foreground">{t("bots.question.skipped")}</p> : null}
			{card && canAnswer ? (
				<div className="flex flex-wrap gap-2">
					{card.options.map((option) => (
						<Button key={option.value} className="max-md:min-h-11" size="sm" type="button" variant="secondary" disabled={answer.isPending || check.isPending} onClick={() => answer.mutate(option.value)}>
							{option.label}
						</Button>
					))}
				</div>
			) : null}
			{answer.data === "refused" ? <p role="alert" className="text-sm text-destructive">{t("bots.question.sendFailed")}</p> : null}
			{(answer.data === "unconfirmed" || answer.data === "delivery" || answer.data === "closed") && !check.isPending && (!status || status === "unconfirmed" || (status === "pending" && answer.data !== "unconfirmed")) ? (
				<div role="alert" className="flex flex-col items-start gap-2 text-sm text-muted-foreground">
					<p>{t("swarm.question.unconfirmed", { ...VALUES_AS_TYPED, choice: card?.options.find((option) => option.value === answer.variables)?.label ?? answer.variables ?? "" })}</p>
					<Button size="sm" type="button" className="max-md:min-h-11" onClick={() => check.mutate()}>{t("swarm.question.checkStatus")}</Button>
				</div>
			) : null}
		</div>
	);
}

type SwarmSurfaceProps = { swarm: Swarm; hostId?: HostId; onViewResult?: () => void };

/** How the swarm stands and where a click in it goes. */
function useSwarmSurface({ swarm, hostId, onViewResult }: SwarmSurfaceProps, feed: SwarmFeedState) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const status = useSwarmStatus(swarm, hostId);
	// Opening a chat puts away a file or shell selected over it.
	const open = (sessionId: string) => {
		requestSessionChat(sessionUiKey(sessionId, hostId));
		void navigate(sessionNavigateTarget(swarm.projectId, sessionId, hostId ?? LOCAL_HOST));
	};
	// What the record shows as deleted, and what only the feed knows was.
	const gone = [...status.rows.filter((row) => row.state === "deleted").map((row) => row.sessionId!), ...(feed.deletedSessions ?? [])];
	/**
	 * Opens an entry's chat at its message; a report has none, so its sender's.
	 * A question still waiting has no row to go to: its card is at the message box.
	 */
	const openEntry = (update: SwarmUpdate) => {
		if (update.kind === "result") return onViewResult;
		const sessionId = update.chat?.sessionId ?? update.from.sessionId;
		if (gone.includes(sessionId)) return undefined;
		return () => {
			open(sessionId);
			// After opening, so the row to go to replaces the plain request for the chat.
			if (update.chat && !isWaitingQuestion(update)) requestSessionSearchReveal(sessionUiKey(sessionId, hostId), { messageId: entryMessageId(update.id), text: "" });
		};
	};
	// Who a question or call waits for, as the Workers tab marks them, and the orchestrator with its own.
	const waiting = new Set([...status.rows.flatMap((row) => (row.state === "needsYou" && row.sessionId ? [row.sessionId] : [])), ...status.questions.map((question) => question.sessionId)]);
	const failure = status.state === "failed" || status.state === "stopped";
	const reason = failure ? swarmReason(swarm, t) : undefined;
	return { ...status, gone, waiting, open, openEntry, viewResult: onViewResult, reason };
}

type SwarmSurface = ReturnType<typeof useSwarmSurface>;

function SwarmStateLine({ state }: { state: SwarmPanelState }) {
	const { t } = useTranslation();
	return (
		<p role="status" className={cn("flex shrink-0 items-center gap-1.5 text-xs", STATE_TONES[state] ?? "text-muted-foreground")}>
			{state === "needsYou" ? <SessionMarkerIcon aria-hidden="true" marker="input" /> : null}
			{t(STATE_KEYS[state])}
		</p>
	);
}

/** A waiting question or call, which stands above whatever the swarm shows. */
function SwarmQuestions({ surface, hostId, showQuestions }: { surface: SwarmSurface; hostId?: HostId; showQuestions: boolean }) {
	const { callers, questions, sessions, open } = surface;
	if (callers.length === 0 && (!showQuestions || questions.length === 0)) return null;
	return (
		<div className="flex flex-col gap-3 py-3">
			{showQuestions ? questions.map((question) => <Question key={question.activity.id} question={question} asker={sessions.get(question.sessionId)} hostId={hostId} onOpen={open} />) : null}
			{/* The section pads itself, as it does in session details. */}
			{callers.map((caller) => (
				<div key={caller.id} className="-mx-3">
					<SessionOpenQuestions session={caller} hostId={hostId} />
				</div>
			))}
		</div>
	);
}

function SwarmWorkers({ swarm, surface, onOpen }: { swarm: Swarm; surface: SwarmSurface; onOpen: (sessionId: string) => void }) {
	const { t } = useTranslation();
	const { rows } = surface;
	if (rows.length > 0) {
		return (
			<ul aria-label={t("swarm.workers")} className="-mx-2 flex flex-col divide-y divide-border">
				{rows.map((row) => (
					<WorkerRow key={row.key} swarm={swarm} row={row} onOpen={onOpen} />
				))}
			</ul>
		);
	}
	return swarm.state === "open" ? <p className="text-sm text-muted-foreground">{t("swarm.waitingForWorkers")}</p> : null;
}

function ViewResult({ swarm, surface }: { swarm: Swarm; surface: SwarmSurface }) {
	const { t } = useTranslation();
	if (swarm.state !== "done" || !surface.viewResult) return null;
	return (
		<div className="mt-auto pt-5">
			<Button className="max-md:min-h-11" size="sm" type="button" variant="secondary" onClick={surface.viewResult}>
				{t("swarm.viewResult")}
			</Button>
		</div>
	);
}

const TAB_KEYS = { workers: "swarm.workers", updates: "swarm.tab.updates", fleet: "fleet.tab" } as const satisfies Record<SwarmTab, string>;

/** The right panel's view of one swarm: how it stands, and its workers, updates and Fleet. */
export function SwarmPanel({ swarm, hostId, onViewResult }: SwarmSurfaceProps) {
	const { t } = useTranslation();
	const visible = useContext(InspectorPanelVisibleContext);
	const viewKey = swarmViewKey(hostId, swarm.id);
	const view = useSwarmView(viewKey);
	const feed = useSwarmFeed(swarm, { hostId, enabled: visible, live: view.tab !== "workers", all: view.tab !== "workers" });
	const surface = useSwarmSurface({ swarm, hostId, onViewResult }, feed);
	// A service without the feed has the workers alone. Until it answers, the tabs stand.
	const tabbed = feed.supported !== false;
	const tab = tabbed ? view.tab : "workers";
	const setTab = (next: string) => patchSwarmView(viewKey, { tab: next as SwarmTab, picked: undefined });
	const tabs = useRef<HTMLDivElement>(null);
	const focusTab = (id: SwarmTab) => tabs.current?.querySelector<HTMLElement>(`[data-tab=${id}]`)?.focus();
	// Both take away what had the keyboard, so it goes to the tab.
	const showLatest = () => {
		patchSwarmView(viewKey, { at: undefined, picked: undefined });
		focusTab("fleet");
	};
	/** Escape in Fleet undoes one thing at a time: the picked worker, then Fleet itself. */
	const leaveFleet = (event: KeyboardEvent) => {
		if (tab !== "fleet" || event.key !== "Escape" || event.defaultPrevented) return;
		event.preventDefault();
		if (view.picked) return showLatest();
		setTab("updates");
		focusTab("updates");
	};
	// A worker's row opens what it said. Without the feed there is only its chat.
	const takeFocus = useRef(false);
	const showWorker = (sessionId: string) => {
		takeFocus.current = true;
		patchSwarmView(viewKey, { tab: "updates", picked: undefined, filter: sessionId, open: undefined });
	};
	useEffect(() => {
		if (visible) leaveOtherSwarms(viewKey);
	}, [visible, viewKey]);
	const { state, reason } = surface;
	return (
		<div className="board-scrollbar h-full min-h-0 overflow-y-auto select-text" data-testid="swarm-panel">
			{/* A full tab is far wider than the panel: keep the rows a readable length. */}
			{/* Updates scrolls its own list, so it takes the height left rather than growing the panel. Fleet fills it, and grows the panel where that is too little. */}
			<div className={cn("mx-auto flex w-full max-w-180 flex-col px-3 pb-3", tab === "updates" ? "h-full min-h-120" : "min-h-full")}>
				<header className="-mx-3 border-b border-border px-3">
					<div className="flex min-h-9 items-center max-md:min-h-11">
						<SwarmStateLine state={state} />
					</div>
					{reason ? <p className="pb-2 text-sm text-muted-foreground wrap-anywhere">{reason}</p> : null}
				</header>
				<SwarmQuestions surface={surface} hostId={hostId} showQuestions={feed.supported === false} />
				{tabbed ? (
					<Tabs ref={tabs} value={tab} onValueChange={setTab} onKeyDown={leaveFleet} className={cn("flex min-w-0 flex-col", tab === "updates" && "min-h-0 flex-1", tab === "fleet" && "flex-1")}>
						<TabsList variant="underline" aria-label={t("swarm.views")}>
							{(["workers", "updates", "fleet"] as const).map((id) => (
								<TabsTrigger key={id} value={id} data-tab={id} className="flex-1 max-md:h-11">
									{t(TAB_KEYS[id])}
								</TabsTrigger>
							))}
						</TabsList>
						<TabsContent value="workers" className="mt-2">
							<SwarmWorkers swarm={swarm} surface={surface} onOpen={showWorker} />
						</TabsContent>
						<TabsContent value="updates" className="mt-2 flex min-h-0 flex-col">
							<SwarmUpdates
								key={viewKey}
								swarm={swarm}
								feed={feed}
								viewKey={viewKey}
								visible={visible}
								orchestratorAgent={surface.sessions.get(swarm.recipientSessionId)?.provider}
								takeFocus={takeFocus}
								onOpenEntry={surface.openEntry}
								questions={surface.questions}
								renderQuestion={(update) => {
									return <ConversationQuestion update={update} asker={surface.sessions.get(update.from.sessionId)} hostId={hostId} onOpen={surface.open} />;
								}}
							/>
						</TabsContent>
						<TabsContent value="fleet" className="mt-2 flex flex-col">
							<SwarmReplay swarm={swarm} feed={feed} viewKey={viewKey} gone={surface.gone} waiting={surface.waiting} onShowLatest={showLatest} />
						</TabsContent>
					</Tabs>
				) : (
					<div className="mt-2">
						<SwarmWorkers swarm={swarm} surface={surface} onOpen={surface.open} />
					</div>
				)}
				<ViewResult swarm={swarm} surface={surface} />
			</div>
		</div>
	);
}
