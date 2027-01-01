import { useMutation, useQueryClient } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useContext, useRef, type KeyboardEvent, type ReactNode } from "react";
import { Trans, useTranslation } from "react-i18next";
import { ChevronRight, CircleAlert, CircleCheck, Clock3, Maximize2, Minimize2, Square } from "@/components/app-icons";
import { useIsMobile } from "../../hooks/use-mobile";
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
import { Tooltip, TooltipContent, TooltipTrigger } from "../ui/tooltip";
import { swarmReason, workerReason } from "./swarm-failure";
import { recordedGoal, type Swarm, type SwarmPanelState, type SwarmQuestion, type SwarmWorkerRow, type SwarmWorkerStateWord } from "./swarm-record";
import { entryMessageId, patchSwarmView, swarmViewKey, useSwarmView, type SwarmTab, type SwarmUpdate } from "./swarm-feed";
import { SwarmReplay } from "./SwarmReplay";
import { SwarmUpdates } from "./SwarmUpdates";
import { isWaitingQuestion, useSwarmFeed, type SwarmFeedState } from "./useSwarmFeed";
import { swarmPageKey, useSwarmStatus } from "./useSwarmRecords";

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

type SwarmSurfaceProps = { swarm: Swarm; hostId?: HostId; onViewResult?: () => void };

/** What the panel and the full window share: how the swarm stands and where a click in it goes. */
function useSwarmSurface({ swarm, hostId, onViewResult }: SwarmSurfaceProps, feed: SwarmFeedState, onLeave?: () => void) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const status = useSwarmStatus(swarm, hostId);
	// Opening a chat leaves the full window first, or it would open underneath,
	// and puts away a file or shell selected over it.
	const open = (sessionId: string) => {
		onLeave?.();
		requestSessionChat(sessionUiKey(sessionId, hostId));
		void navigate(sessionNavigateTarget(swarm.projectId, sessionId, hostId ?? LOCAL_HOST));
	};
	const viewResult = onViewResult && (() => {
		onLeave?.();
		onViewResult();
	});
	// What the record shows as deleted, and what only the feed knows was.
	const gone = [...status.rows.filter((row) => row.state === "deleted").map((row) => row.sessionId!), ...(feed.deletedSessions ?? [])];
	/**
	 * Opens an entry's chat at its message; a report has none, so its sender's.
	 * A question still waiting has no row to go to: its card is at the message box.
	 */
	const openEntry = (update: SwarmUpdate) => {
		if (update.kind === "result") return viewResult;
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
	return { ...status, gone, waiting, open, openEntry, viewResult, reason, goal: recordedGoal(swarm.goal).text };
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

function SwarmSizeButton({ maximized, onClick }: { maximized: boolean; onClick: () => void }) {
	const { t } = useTranslation();
	const label = t(maximized ? "common.returnToPanel" : "common.maximize");
	return (
		<Tooltip>
			<TooltipTrigger asChild>
				<Button aria-label={label} className="shrink-0" size="icon-sm" type="button" variant="quiet" onClick={onClick}>
					{maximized ? <Minimize2 aria-hidden="true" className="size-icon-sm" /> : <Maximize2 aria-hidden="true" className="size-icon-sm" />}
				</Button>
			</TooltipTrigger>
			<TooltipContent side="bottom">{label}</TooltipContent>
		</Tooltip>
	);
}

/** A waiting question or call, which stands above whatever the swarm shows. */
function SwarmQuestions({ surface, hostId }: { surface: SwarmSurface; hostId?: HostId }) {
	const { questions, sessions, callers, open } = surface;
	return (
		<>
			{questions.map((question) => (
				<Question key={question.activity.id} question={question} asker={sessions.get(question.sessionId)} hostId={hostId} onOpen={open} />
			))}
			{/* The section pads itself, as it does in session details. */}
			{callers.map((caller) => (
				<div key={caller.id} className="-mx-3">
					<SessionOpenQuestions session={caller} hostId={hostId} />
				</div>
			))}
		</>
	);
}

function SwarmWorkers({ swarm, surface, ruled }: { swarm: Swarm; surface: SwarmSurface; ruled: boolean }) {
	const { t } = useTranslation();
	const { rows, open } = surface;
	if (rows.length > 0) {
		return (
			<ul aria-label={t("swarm.workers")} className={cn("-mx-2 flex flex-col divide-y divide-border", ruled && "border-t border-border")}>
				{rows.map((row) => (
					<WorkerRow key={row.key} swarm={swarm} row={row} onOpen={open} />
				))}
			</ul>
		);
	}
	return swarm.state === "open" ? <p className={cn("text-sm text-muted-foreground", ruled && "border-t border-border pt-3")}>{t("swarm.waitingForWorkers")}</p> : null;
}

function ViewResult({ swarm, surface }: { swarm: Swarm; surface: SwarmSurface }) {
	const { t } = useTranslation();
	if (swarm.state !== "done" || !surface.viewResult) return null;
	return (
		<div className="mt-auto pt-2">
			<Button size="sm" type="button" variant="secondary" onClick={surface.viewResult}>
				{t("swarm.viewResult")}
			</Button>
		</div>
	);
}

const TAB_KEYS = { workers: "swarm.workers", updates: "swarm.tab.updates", fleet: "fleet.tab" } as const satisfies Record<SwarmTab, string>;

/** The right panel's view of one swarm: its goal, how it stands, and its workers, updates and Fleet. */
export function SwarmPanel({ swarm, hostId, onViewResult, maximized = false, onToggleMaximized }: SwarmSurfaceProps & {
	/** The full window holds the views while it is open. */
	maximized?: boolean;
	onToggleMaximized?: (maximized: boolean) => void;
}) {
	const { t } = useTranslation();
	const visible = useContext(InspectorPanelVisibleContext);
	// A narrow window's panel already fills it.
	const narrow = useIsMobile();
	const viewKey = swarmViewKey(hostId, swarm.id);
	const view = useSwarmView(viewKey);
	const feed = useSwarmFeed(swarm, { hostId, enabled: visible && !maximized, live: view.tab !== "workers", all: view.tab === "fleet" });
	const surface = useSwarmSurface({ swarm, hostId, onViewResult }, feed);
	// A service without the feed has the workers alone.
	const tabbed = feed.supported === true;
	const tab = tabbed ? view.tab : "workers";
	const setTab = (next: string) => patchSwarmView(viewKey, { tab: next as SwarmTab, picked: undefined, ...(next === "workers" ? {} : { wideTab: next as "updates" | "fleet" }) });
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
	const { state, goal, reason } = surface;
	return (
		<div className="board-scrollbar h-full min-h-0 overflow-y-auto select-text" data-testid="swarm-panel">
			{/* A full tab is far wider than the panel: keep the rows a readable length. */}
			{/* Updates scrolls its own list, so it takes the height left rather than growing the panel. Fleet fills it, and grows the panel where that is too little. */}
			<div className={cn("mx-auto flex w-full max-w-180 flex-col gap-3 px-3 pb-3", tab === "updates" ? "h-full min-h-120" : "min-h-full")}>
				<header className="flex min-w-0 flex-col gap-3">
					<div className="-mx-3 border-b border-border px-3">
						<div className="flex min-h-control-form items-center justify-between gap-2">
							<SwarmStateLine state={state} />
							{tabbed && onToggleMaximized && !narrow ? <SwarmSizeButton maximized={false} onClick={() => onToggleMaximized(true)} /> : null}
						</div>
						{reason ? <p className="pb-2 text-sm text-muted-foreground wrap-anywhere">{reason}</p> : null}
					</div>
					<p className="line-clamp-4 text-sm font-medium whitespace-pre-line text-foreground wrap-anywhere" title={goal}>
						{goal}
					</p>
				</header>
				{maximized ? null : (
					<>
						<SwarmQuestions surface={surface} hostId={hostId} />
						{tabbed ? (
							<Tabs ref={tabs} value={tab} onValueChange={setTab} onKeyDown={leaveFleet} className={cn("flex min-w-0 flex-col", tab === "updates" && "min-h-0 flex-1", tab === "fleet" && "flex-1")}>
								<TabsList variant="underline" aria-label={t("swarm.views")}>
									{(["workers", "updates", "fleet"] as const).map((id) => (
										<TabsTrigger key={id} value={id} data-tab={id} className="flex-1">
											{t(TAB_KEYS[id])}
										</TabsTrigger>
									))}
								</TabsList>
								<TabsContent value="workers" className="mt-2">
									<SwarmWorkers swarm={swarm} surface={surface} ruled={false} />
								</TabsContent>
								<TabsContent value="updates" className="mt-2 flex min-h-0 flex-col">
									<SwarmUpdates swarm={swarm} feed={feed} viewKey={viewKey} visible={visible} onOpenEntry={surface.openEntry} />
								</TabsContent>
								<TabsContent value="fleet" className="mt-2 flex flex-col">
									<SwarmReplay swarm={swarm} feed={feed} viewKey={viewKey} gone={surface.gone} waiting={surface.waiting} onShowLatest={showLatest} />
								</TabsContent>
							</Tabs>
						) : (
							<SwarmWorkers swarm={swarm} surface={surface} ruled />
						)}
						<ViewResult swarm={swarm} surface={surface} />
					</>
				)}
			</div>
		</div>
	);
}

/** The swarm over the whole window: its workers on the left, updates and Fleet beside them. */
export function SwarmFullView({ swarm, hostId, onViewResult, onClose }: SwarmSurfaceProps & { onClose: () => void }) {
	const { t } = useTranslation();
	const viewKey = swarmViewKey(hostId, swarm.id);
	const view = useSwarmView(viewKey);
	const tab = view.wideTab;
	const feed = useSwarmFeed(swarm, { hostId, enabled: true, live: true, all: tab === "fleet" });
	const surface = useSwarmSurface({ swarm, hostId, onViewResult }, feed, onClose);
	const { state, goal, reason } = surface;
	return (
		<div className="flex min-h-0 min-w-0 flex-col select-text">
			<header className="flex shrink-0 items-center gap-3 border-b border-border py-2 pr-2 pl-5">
				<div className="min-w-0 flex-1">
					<p className="line-clamp-3 text-sm font-medium whitespace-pre-line text-foreground wrap-anywhere" title={goal}>
						{goal}
					</p>
					{reason ? <p className="text-sm text-muted-foreground wrap-anywhere">{reason}</p> : null}
				</div>
				<SwarmStateLine state={state} />
				<SwarmSizeButton maximized onClick={onClose} />
			</header>
			<div className="flex min-h-0 flex-1">
				<div className="board-scrollbar flex w-85 shrink-0 flex-col gap-3 overflow-y-auto border-r border-border p-3">
					<h3 className="border-b border-border pb-2 text-control font-medium text-foreground">{t("swarm.workers")}</h3>
					<SwarmQuestions surface={surface} hostId={hostId} />
					<SwarmWorkers swarm={swarm} surface={surface} ruled={false} />
					<ViewResult swarm={swarm} surface={surface} />
				</div>
				<div className="flex min-h-0 min-w-0 flex-1 flex-col px-6 py-3">
					<Tabs
						value={tab}
						onValueChange={(next) => patchSwarmView(viewKey, { tab: next as SwarmTab, wideTab: next as "updates" | "fleet", picked: undefined })}
						className="flex min-h-0 flex-1 flex-col"
					>
						<TabsList variant="underline" aria-label={t("swarm.views")}>
							<TabsTrigger value="updates">{t("swarm.tab.updates")}</TabsTrigger>
							<TabsTrigger value="fleet">{t("fleet.tab")}</TabsTrigger>
						</TabsList>
						<TabsContent value="updates" className="mt-2 flex min-h-0 flex-col">
							<SwarmUpdates swarm={swarm} feed={feed} viewKey={viewKey} visible onOpenEntry={surface.openEntry} />
						</TabsContent>
						<TabsContent value="fleet" className="mt-2 flex min-h-0 flex-col">
							<div className="board-scrollbar min-h-0 flex-1 overflow-y-auto">
								<div className="mx-auto flex min-h-full w-full max-w-280 flex-col px-2">
									<SwarmReplay
										swarm={swarm}
										feed={feed}
										viewKey={viewKey}
										gone={surface.gone}
										waiting={surface.waiting}
										onShowLatest={() => patchSwarmView(viewKey, { at: undefined, picked: undefined })}
									/>
								</div>
							</div>
						</TabsContent>
					</Tabs>
				</div>
			</div>
		</div>
	);
}
