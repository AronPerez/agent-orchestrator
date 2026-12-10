import { getBoardSessionStatusLabel } from "@aoagents/product-ui";
import { useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { ArrowUp, ChevronDown, ChevronRight, GitPullRequest, LoaderCircle, PanelRight, RotateCcw, Zap } from "@/components/app-icons";
import { BACKLOG_PRIORITIES, backlogLoadFailed, useBacklogHistory, type Backlog, type BacklogTask } from "../../hooks/useBacklog";
import type { MessageKey } from "../../i18n";
import { formatTimeCompact } from "../../lib/format-time";
import { cn } from "../../lib/utils";
import { trackerIssueLink, type WorkspaceSession } from "../../types/workspace";
import { toBoardSessionPresentation } from "../SessionsBoardAdapters";
import { Button } from "../ui/button";
import { Pressable } from "../ui/pressable";
import { Skeleton } from "../ui/skeleton";
import {
	BacklogTaskMenu,
	HoldMark,
	HoldNotice,
	LimitStepper,
	PRIORITY_KEYS,
	PriorityMark,
	SlotMeter,
	backlogHoursLeft,
	backlogTaskTicket,
	backlogTaskTitle,
} from "./BacklogParts";
import { AddToQueue } from "./AddToQueue";

const RECENT_MS = 7 * 24 * 3_600_000;
const ENDED_KEYS: Partial<Record<BacklogTask["status"], MessageKey>> = {
	finished: "backlog.statusFinished",
	failed: "backlog.statusFailed",
	removed: "backlog.statusRemoved",
	expired: "backlog.statusExpired",
};
const LIST = "divide-y divide-border overflow-hidden rounded-lg bg-card";

function Section({ title, count, aside, children }: { title: ReactNode; count?: number; aside?: ReactNode; children?: ReactNode }) {
	return (
		<section className="flex flex-col gap-1.5">
			<div className="flex min-w-0 items-center gap-2 px-1">
				<h2 className="text-xs font-medium text-foreground">{title}</h2>
				{count !== undefined ? <span className="text-xs tabular-nums text-passive">{count}</span> : null}
				{aside ? <span className="ml-auto truncate text-caption text-passive">{aside}</span> : null}
			</div>
			{children}
		</section>
	);
}

/** A session the queue or intake started: what it is, and where it stands. */
function SessionRow({ session, title, ticket, onOpen }: { session?: WorkspaceSession; title: string; ticket?: string; onOpen: (session: WorkspaceSession) => void }) {
	const { t } = useTranslation();
	const presentation = session ? toBoardSessionPresentation(session) : undefined;
	const status = presentation ? getBoardSessionStatusLabel(presentation, (key, values) => t(key as MessageKey, values)) : t("backlog.starting");
	const hasPullRequest = Boolean(session?.prs?.length);
	return (
		<li className="flex min-h-9 items-center gap-2 px-3 py-1">
			{hasPullRequest ? (
				<GitPullRequest className="size-icon-sm shrink-0 text-muted-foreground" aria-hidden="true" />
			) : (
				<LoaderCircle className={cn("size-icon-sm shrink-0 text-muted-foreground", session?.status === "working" && "animate-spin text-status-working")} aria-hidden="true" />
			)}
			<span className="w-20 shrink-0 truncate font-mono text-caption text-muted-foreground">{ticket}</span>
			<Pressable className="min-w-0 flex-1 truncate text-xs text-foreground enabled:hover:underline" disabled={!session} onClick={() => session && onOpen(session)}>
				{title}
			</Pressable>
			<span className="shrink-0 text-caption text-muted-foreground">{status}</span>
		</li>
	);
}

export type BacklogViewProps = {
	backlog: Backlog;
	projectId: string;
	hostId?: string;
	offlineHost?: string;
	intakeOn?: boolean;
	sessions: WorkspaceSession[];
	onOpenSession: (session: WorkspaceSession) => void;
};

/** One project's queue in full: what is running, what waits, and what ended. */
export function BacklogView({ backlog, projectId, hostId, offlineHost, intakeOn, sessions, onOpenSession }: BacklogViewProps) {
	const { t } = useTranslation();
	const [adding, setAdding] = useState(false);
	const runningIssues = new Set(sessions.filter((session) => !session.isTerminated && session.issueId).map((session) => session.issueId!));
	const [showEnded, setShowEnded] = useState(false);
	const history = useBacklogHistory(projectId, { hostId, enabled: !offlineHost });
	const { query } = backlog;
	const data = offlineHost ? undefined : query.data;
	const tasks = data?.tasks ?? [];
	const queued = tasks.filter((task) => task.status === "queued");
	const running = tasks.filter((task) => task.status === "running" || task.status === "starting");
	const slots = data?.slots;
	const byId = new Map(sessions.map((session) => [session.id, session]));
	// Intake and the queue both write full ticket ids; a session no task points to came from intake.
	const queueSessions = new Set([...tasks, ...(history.data?.tasks ?? [])].map((task) => task.sessionId));
	const fromIntake = intakeOn
		? sessions.filter((session) => !session.isTerminated && !queueSessions.has(session.id) && trackerIssueLink(session.issueId)?.intake)
		: [];
	const ended = (history.data?.tasks ?? []).filter((task) => ENDED_KEYS[task.status] && Date.now() - Date.parse(task.updatedAt) < RECENT_MS);
	const failed = [backlog.bump, backlog.remove, backlog.setLimit, backlog.enqueue].sort((a, b) => b.submittedAt - a.submittedAt)[0].error;
	const positions = new Map(queued.map((task, index) => [task.id, index + 1]));

	return (
		<div className="flex min-h-0 flex-1" data-testid="backlog-view">
		<div className="@container min-h-0 min-w-0 flex-1 overflow-y-auto px-4 py-4">
			<div className="mx-auto flex max-w-4xl flex-col gap-5">
				{offlineHost ? <p className="text-xs text-muted-foreground">{t("backlog.offline", { host: offlineHost })}</p> : null}
				{failed && !adding ? <p role="alert" className="break-words text-xs text-destructive">{failed.message}</p> : null}
				{!offlineHost && backlogLoadFailed(query) ? (
					<div role="alert" className="flex items-center gap-2">
						<p className="text-xs text-muted-foreground">{t("backlog.loadFailed")}</p>
						<Button variant="secondary" size="xs" onClick={() => void query.refetch()}>{t("backlog.retry")}</Button>
					</div>
				) : !offlineHost && !data ? (
					<div className="flex flex-col gap-3" aria-busy="true">
						{[0, 1, 2, 3].map((row) => <Skeleton key={row} className="h-9 w-full rounded-lg" />)}
					</div>
				) : null}

				{data ? (
					<>
						<div className="flex flex-wrap items-center gap-x-3 gap-y-2 rounded-lg bg-card px-3 py-2 text-xs text-muted-foreground">
							{slots ? (
								<>
									<SlotMeter used={slots.used} limit={slots.limit} />
									<span className="tabular-nums text-foreground">{t("backlog.slots", { used: slots.used, limit: slots.limit })}</span>
								</>
							) : null}
							<span className="ml-auto" />
							{slots ? <LimitStepper limit={slots.limit} disabled={backlog.setLimit.isPending} onChange={(limit) => backlog.setLimit.mutate(limit)} /> : null}
							<Button variant="secondary" size="sm" aria-pressed={adding} onClick={() => setAdding(!adding)}>
								<PanelRight aria-hidden="true" />
								{t("backlog.addTickets")}
							</Button>
						</div>

						{data.hold ? <HoldNotice hold={data.hold} hostId={hostId} /> : null}

						{running.length > 0 ? (
							<Section title={t("backlog.running")} count={running.length} aside={t("backlog.slotsNote")}>
								<ul className={LIST}>
									{running.map((task) => (
										<SessionRow
											key={task.id}
											session={task.sessionId ? byId.get(task.sessionId) : undefined}
											title={backlogTaskTitle(task)}
											ticket={backlogTaskTicket(task)}
											onOpen={onOpenSession}
										/>
									))}
								</ul>
							</Section>
						) : null}

						<Section title={t("backlog.waiting")} count={queued.length} aside={queued.length > 0 ? t("backlog.startOrder") : undefined}>
							{data.truncated ? <p className="px-1 text-caption text-muted-foreground">{t("backlog.truncated")}</p> : null}
							{queued.length === 0 ? (
								<p className="rounded-lg bg-card px-3 py-2.5 text-xs text-muted-foreground">
									{slots ? t("backlog.emptyHint", { limit: slots.limit }) : t("backlog.empty")}
								</p>
							) : (
								<div className="overflow-hidden rounded-lg bg-card">
									{BACKLOG_PRIORITIES.map((priority) => {
										const rows = queued.filter((task) => task.priority === priority);
										if (rows.length === 0) return null;
										return (
											<div key={priority} className="border-b border-border last:border-b-0">
												<h3 className="flex h-7 items-center gap-1.5 border-b border-border bg-foreground/4 px-3 text-caption font-medium text-muted-foreground">
													<PriorityMark priority={priority} />
													{t(PRIORITY_KEYS[priority])}
												</h3>
												<ul className="divide-y divide-border">
													{rows.map((task) => {
														const hoursLeft = backlogHoursLeft(task);
														return (
															<li key={task.id} className="group flex min-h-9 items-center gap-2 px-3 py-1">
																<span className="w-5 shrink-0 text-right text-caption tabular-nums text-passive">{data.hold && positions.get(task.id) === 1 ? <HoldMark /> : positions.get(task.id)}</span>
																<span className="w-20 shrink-0 truncate font-mono text-caption text-muted-foreground">{backlogTaskTicket(task)}</span>
																<span className="min-w-0 flex-1">
																	<span className="block truncate text-xs text-foreground">{backlogTaskTitle(task)}</span>
																	{task.errorMessage ? <span className="block break-words text-caption text-destructive">{task.errorMessage}</span> : null}
																</span>
																<span className="w-24 shrink-0 truncate text-caption text-muted-foreground @max-2xl:hidden">
																	{task.createdBy === "human" ? t("backlog.addedByYou") : task.createdBy}
																</span>
																<span className={cn("shrink-0 text-right text-caption tabular-nums", hoursLeft !== undefined ? "text-status-in-review" : "w-16 text-muted-foreground")}>
																	{hoursLeft !== undefined ? t("backlog.expiresIn", { count: hoursLeft }) : formatTimeCompact(task.createdAt)}
																</span>
																<span className="flex shrink-0 opacity-0 focus-within:opacity-100 group-hover:opacity-100 has-[[data-state=open]]:opacity-100">
																	<Button variant="quiet" size="icon-xs" aria-label={`${t("backlog.moveToFront")}: ${backlogTaskTitle(task)}`} onClick={() => backlog.bump.mutate({ taskId: task.id })}>
																		<ArrowUp aria-hidden="true" />
																	</Button>
																	<BacklogTaskMenu task={task} backlog={backlog} />
																</span>
															</li>
														);
													})}
												</ul>
											</div>
										);
									})}
								</div>
							)}
						</Section>

						{fromIntake.length > 0 ? (
							<Section
								title={<span className="flex items-center gap-1.5"><Zap className="size-icon-xs" aria-hidden="true" />{t("backlog.intakeSection")}</span>}
								count={fromIntake.length}
								aside={t("backlog.countedApart")}
							>
								<ul className={LIST}>
									{fromIntake.map((session) => (
										<SessionRow key={session.id} session={session} title={session.title} ticket={`#${trackerIssueLink(session.issueId)?.number}`} onOpen={onOpenSession} />
									))}
								</ul>
							</Section>
						) : null}

						{ended.length > 0 ? (
							<Section
								title={
									<Button variant="quiet" size="xs" aria-expanded={showEnded} onClick={() => setShowEnded(!showEnded)}>
										{showEnded ? <ChevronDown aria-hidden="true" /> : <ChevronRight aria-hidden="true" />}
										{t("backlog.ended")}
									</Button>
								}
								count={ended.length}
							>
								{showEnded && history.data?.truncated ? <p className="px-1 text-caption text-muted-foreground">{t("backlog.historyTruncated")}</p> : null}
								{showEnded ? (
									<ul className={LIST}>
										{ended.map((task) => (
											<li key={task.id} className="flex min-h-9 items-center gap-2 px-3 py-1">
												<span className={cn("w-20 shrink-0 text-caption", task.status === "failed" ? "text-destructive" : "text-muted-foreground")}>{t(ENDED_KEYS[task.status]!)}</span>
												<span className="min-w-0 flex-1">
													<span className="block truncate text-xs text-foreground">{backlogTaskTitle(task)}</span>
													{task.errorMessage ? <span className="block break-words text-caption text-muted-foreground">{task.errorMessage}</span> : null}
												</span>
												<span className="shrink-0 text-caption tabular-nums text-passive">{formatTimeCompact(task.updatedAt)}</span>
												{task.status !== "finished" ? (
													<Button
														variant="quiet"
														size="xs"
														disabled={backlog.enqueue.isPending}
														onClick={() => backlog.enqueue.mutate({
															prompt: task.prompt,
															priority: task.priority,
															name: task.name || undefined,
															issueId: task.issueId || undefined,
															harness: task.harness || undefined,
															model: task.model || undefined,
															effort: task.effort || undefined,
														})}
													>
														<RotateCcw aria-hidden="true" />
														{t("backlog.queueAgain")}
													</Button>
												) : null}
											</li>
										))}
									</ul>
								) : null}
							</Section>
						) : null}
					</>
				) : null}
			</div>
		</div>
		{adding && !offlineHost ? (
			<aside aria-label={t("backlog.addTickets")} className="flex w-80 shrink-0 flex-col border-l border-border p-3">
				<AddToQueue backlog={backlog} projectId={projectId} hostId={hostId} runningIssues={runningIssues} mode="panel" />
			</aside>
		) : null}
		</div>
	);
}
