import { useId, useState } from "react";
import { useTranslation } from "react-i18next";
import { ChevronDown, ChevronLeft, ChevronRight, CircleAlert, ListChecks, LoaderCircle, Plus, RotateCcw, Zap } from "@/components/app-icons";
import { BACKLOG_PRIORITIES, backlogLoadFailed, useBacklogHistory, type Backlog, type BacklogPriority, type BacklogTask } from "../../hooks/useBacklog";
import type { MessageKey } from "../../i18n";
import { formatTimeCompact } from "../../lib/format-time";
import { cn } from "../../lib/utils";
import { Button } from "../ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel, DropdownMenuTrigger } from "../ui/dropdown-menu";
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
import { AddToQueueDialog } from "./AddToQueue";

const FOLD_STORAGE_KEY = "ao.board.queued-lane.v1";

function readFolds(): Record<string, boolean> {
	try {
		return JSON.parse(window.localStorage.getItem(FOLD_STORAGE_KEY) ?? "{}") as Record<string, boolean>;
	} catch {
		return {};
	}
}

/** Whether the person last left this board's lane open. */
export const queuedLaneLeftOpen = (scopeKey: string) => readFolds()[scopeKey] === false;

/** Opens a board's lane before navigating to it: the person asked to see the queue. */
export function unfoldQueuedLane(scopeKey: string) {
	window.localStorage.setItem(FOLD_STORAGE_KEY, JSON.stringify({ ...readFolds(), [scopeKey]: false }));
}

/**
 * The lane starts folded only while nothing waits, and the person's own fold is
 * kept per board (the Decisions board's rule).
 */
function useLaneFold(scopeKey: string, nothingWaiting: boolean) {
	const [folds, setFolds] = useState(readFolds);
	const folded = folds[scopeKey] ?? nothingWaiting;
	const setFolded = (next: boolean) => {
		const updated = { ...folds, [scopeKey]: next };
		setFolds(updated);
		window.localStorage.setItem(FOLD_STORAGE_KEY, JSON.stringify(updated));
	};
	return [folded, setFolded] as const;
}

function QueueRow({ task, position, backlog, held }: { task: BacklogTask; position?: number; backlog: Backlog; held?: boolean }) {
	const { t } = useTranslation();
	const addedBy = task.createdBy === "human" ? t("backlog.addedByYou") : task.createdBy;
	const hoursLeft = backlogHoursLeft(task);
	return (
		<li className="group flex items-start gap-2 py-2 pl-2.5 pr-1.5">
			<span className="w-4 shrink-0 pt-px text-right text-caption tabular-nums text-passive">
				{held ? <HoldMark /> : position ?? <LoaderCircle className="inline size-icon-xs animate-spin text-status-working" aria-hidden="true" />}
			</span>
			<span className="min-w-0 flex-1">
				<span className="line-clamp-2 break-words text-xs leading-4 text-foreground">{backlogTaskTitle(task)}</span>
				<span className="mt-0.5 flex items-center gap-1.5 text-caption text-muted-foreground">
					<span className="truncate">{task.status === "starting" ? t("backlog.starting") : (backlogTaskTicket(task) ?? addedBy)}</span>
					<span aria-hidden="true">·</span>
					{hoursLeft !== undefined ? (
						<span className="shrink-0 text-status-in-review-text">{t("backlog.expiresIn", { count: hoursLeft })}</span>
					) : (
						<span className="shrink-0 tabular-nums">{formatTimeCompact(task.createdAt)}</span>
					)}
				</span>
				{task.errorMessage ? <span className="mt-0.5 block break-words text-caption leading-4 text-destructive">{task.errorMessage}</span> : null}
			</span>
			{task.status === "queued" ? (
				<span className="shrink-0 opacity-0 focus-within:opacity-100 group-hover:opacity-100 has-[[data-state=open]]:opacity-100">
					<BacklogTaskMenu task={task} backlog={backlog} />
				</span>
			) : null}
		</li>
	);
}

const RECENT_MS = 7 * 24 * 3_600_000;
const ENDED_KEYS: Partial<Record<BacklogTask["status"], MessageKey>> = {
	finished: "backlog.statusFinished",
	failed: "backlog.statusFailed",
	removed: "backlog.statusRemoved",
	expired: "backlog.statusExpired",
};

/** The week's finished, failed, removed and expired tasks, folded until asked for. */
function EndedTasks({ tasks, truncated, backlog }: { tasks: BacklogTask[]; truncated?: boolean; backlog: Backlog }) {
	const { t } = useTranslation();
	const [open, setOpen] = useState(false);
	return (
		<div className="mt-3">
			<Button variant="quiet" size="xs" className="mb-1" aria-expanded={open} onClick={() => setOpen(!open)}>
				{open ? <ChevronDown aria-hidden="true" /> : <ChevronRight aria-hidden="true" />}
				{t("backlog.ended")}
				<span className="tabular-nums text-passive">{tasks.length}</span>
			</Button>
			{open && truncated ? <p className="mb-1 px-0.5 text-caption text-muted-foreground">{t("backlog.historyTruncated")}</p> : null}
			{open ? (
				<ul className="divide-y divide-border overflow-hidden rounded-md bg-card">
					{tasks.map((task) => (
						<li key={task.id} className="py-2 pl-2.5 pr-1.5">
							<div className="flex items-start gap-2">
								<span className="min-w-0 flex-1">
									<span className="line-clamp-2 break-words text-xs leading-4 text-foreground">{backlogTaskTitle(task)}</span>
									<span className="mt-0.5 flex items-center gap-1.5 text-caption text-muted-foreground">
										<span className={cn("truncate", task.status === "failed" && "text-destructive")}>{t(ENDED_KEYS[task.status]!)}</span>
										<span aria-hidden="true">·</span>
										<span className="shrink-0 tabular-nums">{formatTimeCompact(task.updatedAt)}</span>
									</span>
								</span>
								{task.status !== "finished" ? (
									<Button
										variant="quiet"
										size="xs"
										disabled={backlog.enqueue.isPending}
										aria-label={`${t("backlog.queueAgain")}: ${backlogTaskTitle(task)}`}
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
							</div>
							{task.errorMessage ? <p className="mt-0.5 break-words text-caption leading-4 text-muted-foreground">{task.errorMessage}</p> : null}
						</li>
					))}
				</ul>
			) : null}
		</div>
	);
}

export type QueuedLaneProps = {
	backlog: Backlog;
	projectId: string;
	hostId?: string;
	runningIssues?: ReadonlySet<string>;
	scopeKey: string;
	/** Project, and machine when it is not this one: the add dialog's subtitle. */
	where: string;
	/** Set while the project's machine is not connected: nothing it holds is known. */
	offlineHost?: string;
	intakeOn?: boolean;
	onOpenSession: (sessionId: string) => void;
};

export function QueuedLane({ backlog, projectId, hostId, runningIssues, scopeKey, where, offlineHost, intakeOn, onOpenSession }: QueuedLaneProps) {
	const { t } = useTranslation();
	const [adding, setAdding] = useState(false);
	const slotsId = useId();
	const loadErrorId = useId();
	const { query } = backlog;
	const loadFailed = !offlineHost && backlogLoadFailed(query);
	const data = offlineHost ? undefined : query.data;
	const tasks = data?.tasks ?? [];
	const queued = tasks.filter((task) => task.status === "queued");
	const starting = tasks.filter((task) => task.status === "starting");
	const running = tasks.filter((task) => task.status === "running" && task.sessionId);
	const slots = data?.slots;
	const slotsLabel = slots ? t("backlog.slots", { used: slots.used, limit: slots.limit }) : undefined;
	const nothingWaiting = Boolean(data) && queued.length === 0 && starting.length === 0;
	const [folded, setFolded] = useLaneFold(scopeKey, nothingWaiting);
	const count = data ? queued.length + starting.length : undefined;
	const history = useBacklogHistory(projectId, { hostId, enabled: !folded && Boolean(data) });
	const ended = (history.data?.tasks ?? []).filter((task) => ENDED_KEYS[task.status] && Date.now() - Date.parse(task.updatedAt) < RECENT_MS);
	// Only the latest action speaks: an older failure is stale once something else was done.
	// The add dialog shows its own enqueue errors, so those count only while it is closed.
	const failed = [backlog.bump, backlog.remove, backlog.setLimit, ...(adding ? [] : [backlog.enqueue])].sort((a, b) => b.submittedAt - a.submittedAt)[0].error;
	const positions = new Map(queued.map((task, index) => [task.id, index + 1]));

	const lane = folded ? (
		<section aria-label={t("backlog.laneAria")} className="flex w-10 min-w-0 flex-col items-center gap-1 pt-2" data-testid="board-queued-lane" data-folded="">
			<Pressable aria-label={t("backlog.openLane")} aria-expanded={false} aria-describedby={loadFailed ? loadErrorId : slots?.used ? slotsId : undefined} onClick={() => setFolded(false)} className="flex w-full flex-1 flex-col items-center gap-2 pt-2 text-muted-foreground hover:bg-interactive-hover focus-visible:bg-interactive-hover">
				<span className="size-(--size-swatch) rounded-full bg-muted-foreground" />
				{loadFailed ? (
					<span title={t("backlog.loadFailed")}>
						<CircleAlert className="size-icon-sm text-destructive" aria-hidden="true" />
						<span id={loadErrorId} className="sr-only">{t("backlog.loadFailed")}</span>
					</span>
				) : (
					<span className="text-xs tabular-nums">{count}</span>
				)}
				<span
					// oxlint-disable-next-line shadcn/no-arbitrary-values -- The collapsed lane reads its localized label vertically down the narrow rail without rotating the whole control.
					className="text-xs font-medium [writing-mode:vertical-rl]">{t("backlog.queued")}</span>
				{/* Work started from the queue fills slots while nothing waits. */}
				{slots?.used ? (
					<span className="flex flex-col items-center gap-1 text-caption tabular-nums" title={slotsLabel}>
						<span aria-hidden="true" className="h-1.5 w-2 rounded-full bg-status-working" />
						<span aria-hidden="true">{`${slots.used}/${slots.limit}`}</span>
						<span id={slotsId} className="sr-only">{slotsLabel}</span>
					</span>
				) : null}
			</Pressable>
			{offlineHost ? null : (
				<Button variant="quiet" size="icon-xs" className="mb-2" aria-label={t("backlog.addTask")} onClick={() => setAdding(true)}>
					<Plus aria-hidden="true" />
				</Button>
			)}
		</section>
	) : (
		<section aria-label={t("backlog.laneAria")} className="flex w-64 min-w-0 flex-col overflow-hidden" data-testid="board-queued-lane">
			<div className="flex h-12 shrink-0 items-center gap-2.5 pl-4 pr-2">
				<span className="size-(--size-swatch) rounded-full bg-muted-foreground" />
				<span className="text-xs font-medium text-foreground">{t("backlog.queued")}</span>
				<span className="tabular-nums text-xs leading-none text-passive">{count}</span>
				<span className="ml-auto flex items-center">
					<Button variant="quiet" size="xs" disabled={!data} onClick={() => setAdding(true)}>
						<Plus aria-hidden="true" />
						{t("backlog.add")}
					</Button>
					<Button variant="quiet" size="icon-xs" aria-label={t("backlog.foldLane")} aria-expanded onClick={() => setFolded(true)}>
						<ChevronLeft aria-hidden="true" />
					</Button>
				</span>
			</div>

			{slots ? (
				<div className="flex shrink-0 items-center gap-1.5 pl-3 pr-2 pt-3 text-xs text-muted-foreground">
					<DropdownMenu>
						<DropdownMenuTrigger asChild>
							<Pressable className="flex min-w-0 items-center gap-1.5 rounded-sm focus-visible:ring-2 focus-visible:ring-ring/60">
								<SlotMeter used={slots.used} limit={slots.limit} />
								<span className="truncate tabular-nums">{slotsLabel}</span>
							</Pressable>
						</DropdownMenuTrigger>
						<DropdownMenuContent align="start" className="w-64">
							<DropdownMenuLabel>{t("backlog.slotsTitle")}</DropdownMenuLabel>
							{running.map((task) => (
								<DropdownMenuItem key={task.id} onSelect={() => onOpenSession(task.sessionId!)}>
									<span className="truncate">{backlogTaskTitle(task)}</span>
								</DropdownMenuItem>
							))}
							{running.length === 0 ? <p className="px-2 py-1 text-xs text-muted-foreground">{t("backlog.slotsNone")}</p> : null}
							<p className="px-2 py-1 text-caption leading-4 text-passive">{t("backlog.slotsNote")}</p>
						</DropdownMenuContent>
					</DropdownMenu>
					<span className="ml-auto" />
					<LimitStepper limit={slots.limit} disabled={backlog.setLimit.isPending} onChange={(limit) => backlog.setLimit.mutate(limit)} />
				</div>
			) : null}

			<div className="scrollbar-none min-h-0 flex-1 overflow-y-auto px-3 py-3">
				{data?.hold ? <HoldNotice hold={data.hold} hostId={hostId} className="mb-3" /> : null}
				{failed ? <p role="alert" className="mb-2 break-words text-xs text-destructive">{failed.message}</p> : null}
				{data?.truncated ? <p className="mb-2 text-caption text-muted-foreground">{t("backlog.truncated")}</p> : null}
				{offlineHost ? (
					<p className="text-xs leading-row text-muted-foreground">{t("backlog.offline", { host: offlineHost })}</p>
				) : loadFailed ? (
					<div role="alert" className="flex flex-col items-start gap-2">
						<p className="text-xs text-muted-foreground">{t("backlog.loadFailed")}</p>
						<Button variant="secondary" size="xs" onClick={() => void query.refetch()}>{t("backlog.retry")}</Button>
					</div>
				) : !data ? (
					<div className="flex flex-col gap-2" aria-busy="true">
						{[0, 1, 2].map((row) => <Skeleton key={row} className="h-12 w-full" />)}
					</div>
				) : nothingWaiting ? (
					<div className="flex flex-col items-center gap-2 px-2 py-6 text-center">
						<ListChecks className="size-icon-lg text-muted-foreground" aria-hidden="true" />
						<p className="text-xs font-medium text-foreground">{t("backlog.empty")}</p>
						{slots ? <p className="text-caption leading-4 text-muted-foreground">{t("backlog.emptyHint", { limit: slots.limit })}</p> : null}
						<Button variant="secondary" size="sm" onClick={() => setAdding(true)}>
							<Plus aria-hidden="true" />
							{t("backlog.addTask")}
						</Button>
					</div>
				) : (
					<div className="flex flex-col gap-3">
						{starting.length > 0 ? (
							<ul className="divide-y divide-border overflow-hidden rounded-md bg-card">
								{starting.map((task) => <QueueRow key={task.id} task={task} backlog={backlog} />)}
							</ul>
						) : null}
						{BACKLOG_PRIORITIES.map((priority: BacklogPriority) => {
							const rows = queued.filter((task) => task.priority === priority);
							if (rows.length === 0) return null;
							return (
								<div key={priority}>
									<h3 className="mb-1 flex items-center gap-1.5 px-0.5 text-caption font-medium text-muted-foreground">
										<PriorityMark priority={priority} />
										{t(PRIORITY_KEYS[priority])}
									</h3>
									<ul className="divide-y divide-border overflow-hidden rounded-md bg-card">
										{rows.map((task) => <QueueRow key={task.id} task={task} position={positions.get(task.id)} backlog={backlog} held={Boolean(data.hold) && positions.get(task.id) === 1} />)}
									</ul>
								</div>
							);
						})}
					</div>
				)}
				{data && ended.length > 0 ? <EndedTasks tasks={ended} truncated={history.data?.truncated} backlog={backlog} /> : null}
			</div>

			{intakeOn && data ? (
				<p className="flex shrink-0 items-start gap-1.5 px-3 pb-2 text-caption leading-4 text-passive">
					<Zap className="mt-0.5 size-icon-xs shrink-0" aria-hidden="true" />
					{t("backlog.intakeOn")}
				</p>
			) : null}
		</section>
	);
	// The dialog stays outside the lane: a task arriving unfolds it, and a draft must survive that.
	return (
		<>
			{lane}
			<AddToQueueDialog open={adding} onOpenChange={setAdding} backlog={backlog} projectId={projectId} hostId={hostId} runningIssues={runningIssues} where={where} />
		</>
	);
}
