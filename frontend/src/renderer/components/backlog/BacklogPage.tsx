import { useNavigate } from "@tanstack/react-router";
import { useState } from "react";
import { useQueries } from "@tanstack/react-query";
import { useTranslation } from "react-i18next";
import { ChevronDown, ChevronRight, ExternalLink, LoaderCircle, Plus } from "@/components/app-icons";
import { BACKLOG_PRIORITIES, backlogLoadFailed, backlogQueryOptions, useBacklog, type BacklogHold, type BacklogPriority } from "../../hooks/useBacklog";
import { useProjectSettingsQuery } from "../../hooks/useProjectSettingsQuery";
import { useProjectTickets } from "../../hooks/useProjectTickets";
import { useQueueProjects, type QueueProject } from "../../hooks/useQueueProjects";
import { clearIgnoredTickets, ignoredTickets, ignoreTicket } from "../../lib/backlog-ignored";
import { namesTicket } from "../../lib/backlog-tickets";
import { formatTimeCompact } from "../../lib/format-time";
import { LOCAL_HOST, refKey } from "../../lib/hosts";
import { useUiStore } from "../../stores/ui-store";
import { PageTopbar, PageTopbarTitle } from "../PageTopbar";
import { Button } from "../ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuRadioGroup, DropdownMenuRadioItem, DropdownMenuTrigger } from "../ui/dropdown-menu";
import { Skeleton } from "../ui/skeleton";
import { AddToQueueDialog, linearTeamKey, ticketPrompt } from "./AddToQueue";
import { unfoldQueuedLane } from "./QueuedLane";
import { BacklogTaskMenu, HoldMark, HoldNotice, LimitStepper, PRIORITY_KEYS, PriorityMark, SlotMeter, backlogHoursLeft, backlogTaskTicket, backlogTaskTitle } from "./BacklogParts";

const MAX_NAME = 100;

function ProjectHeading({ entry, children }: { entry: QueueProject; children?: React.ReactNode }) {
	return (
		<div className="flex min-w-0 flex-wrap items-center gap-2 px-1 text-xs">
			<h2 className="truncate font-medium text-foreground">{entry.workspace.name}</h2>
			{entry.hostLabel ? <span className="shrink-0 rounded-full bg-foreground/8 px-1.5 text-caption text-muted-foreground">{entry.hostLabel}</span> : null}
			{children}
		</div>
	);
}

const NOTE = "rounded-lg bg-card px-3 py-2.5 text-xs text-muted-foreground";

function LoadFailed({ onRetry }: { onRetry: () => void }) {
	const { t } = useTranslation();
	return (
		<div role="alert" className="flex items-center gap-2 rounded-lg bg-card px-3 py-2.5">
			<p className="text-xs text-muted-foreground">{t("backlog.loadFailed")}</p>
			<Button variant="secondary" size="xs" onClick={onRetry}>{t("backlog.retry")}</Button>
		</div>
	);
}

/** One project's queue on its own machine: slots, limit and the waiting tasks. */
function ProjectQueue({ entry }: { entry: QueueProject }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const [adding, setAdding] = useState(false);
	const projectId = entry.workspace.id;
	const backlog = useBacklog(projectId, { hostId: entry.hostId, enabled: !entry.offline });
	const { query } = backlog;
	const data = entry.offline ? undefined : query.data;
	const queued = data?.tasks.filter((task) => task.status === "queued" || task.status === "starting") ?? [];
	const slots = data?.slots;
	// A starting task has left the line, as on the board: only waiting ones are numbered.
	const positions = new Map(queued.filter((task) => task.status === "queued").map((task, index) => [task.id, index + 1]));
	const runningIssues = new Set(entry.workspace.sessions.filter((session) => !session.isTerminated && session.issueId).map((session) => session.issueId!));
	const openBoard = () =>
		void navigate(entry.hostId
			? { to: "/host/$hostId/project/$projectId", params: { hostId: entry.hostId, projectId } }
			: { to: "/projects/$projectId", params: { projectId } });
	const failed = [backlog.bump, backlog.remove, backlog.setLimit, backlog.enqueue].sort((a, b) => b.submittedAt - a.submittedAt)[0].error;

	return (
		<section className="flex flex-col gap-1.5" data-testid="backlog-project-queue">
			<ProjectHeading entry={entry}>
				{slots ? (
					// The board marks which sessions hold the slots, so the count leads there.
					<Button
						variant="link"
						size="xs"
						// oxlint-disable-next-line shadcn/no-restyle -- The slot meter and count form one secondary link with a muted resting value and a 4px underline offset below the meter.
						className="h-auto text-muted-foreground underline-offset-4"
						title={t("backlog.openBoard")}
						onClick={() => {
							unfoldQueuedLane(refKey({ host: entry.hostId ?? LOCAL_HOST, id: projectId }));
							openBoard();
						}}
					>
						<SlotMeter used={slots.used} limit={slots.limit} />
						<span className="tabular-nums">{t("backlog.slots", { used: slots.used, limit: slots.limit })}</span>
						<ChevronRight aria-hidden="true" />
					</Button>
				) : null}
				<span className="ml-auto" />
				{slots ? <LimitStepper limit={slots.limit} disabled={backlog.setLimit.isPending} onChange={(limit) => backlog.setLimit.mutate(limit)} /> : null}
				<Button variant="quiet" size="xs" onClick={openBoard}>
					<ExternalLink aria-hidden="true" />
					{t("backlog.openBoard")}
				</Button>
				{data ? (
					<Button variant="secondary" size="xs" onClick={() => setAdding(true)}>
						<Plus aria-hidden="true" />
						{t("backlog.addTickets")}
					</Button>
				) : null}
			</ProjectHeading>
			{/* A memory hold is the machine's, said once at the top of the page. */}
			{data?.hold?.reason === "account_limit" ? <HoldNotice hold={data.hold} hostId={entry.hostId} /> : null}
			{failed ? <p role="alert" className="px-1 text-xs text-destructive">{failed.message}</p> : null}
			{data?.truncated && queued.length > 0 ? <p className="px-1 text-caption text-muted-foreground">{t("backlog.truncated")}</p> : null}
			{entry.offline ? (
				<p className="rounded-lg bg-card px-3 py-2.5 text-xs text-muted-foreground">{t("backlog.offline", { host: entry.hostLabel })}</p>
			) : backlogLoadFailed(query) ? (
				<LoadFailed onRetry={() => void query.refetch()} />
			) : data === null ? (
				// An older daemon has no backlog at all.
				<p className={NOTE}>{t("backlog.unsupported", { host: entry.hostLabel })}</p>
			) : !data ? (
				<Skeleton className="h-9 w-full rounded-lg" aria-busy="true" />
			) : queued.length === 0 ? (
				// More tasks than one read returns: an empty list proves nothing.
				<p className={NOTE}>{t(data.truncated ? "backlog.truncated" : "backlog.empty")}</p>
			) : (
				<ul className="divide-y divide-border overflow-hidden rounded-lg bg-card">
					{queued.map((task) => {
						const position = positions.get(task.id);
						const hoursLeft = backlogHoursLeft(task);
						return (
							<li key={task.id} className="group flex min-h-9 items-center gap-2 px-3 py-1">
								<span className="w-4 shrink-0 text-right text-caption tabular-nums text-passive">
									{position === undefined ? (
										<LoaderCircle className="inline size-icon-xs animate-spin text-status-working" aria-label={t("backlog.starting")} />
									) : data.hold && position === 1 ? (
										<HoldMark />
									) : (
										position
									)}
								</span>
								<PriorityMark priority={task.priority} />
								<span className="w-20 shrink-0 truncate font-mono text-caption text-muted-foreground">{backlogTaskTicket(task)}</span>
								<span className="min-w-0 flex-1">
									<span className="block truncate text-xs text-foreground">{backlogTaskTitle(task)}</span>
									{task.errorMessage ? <span className="block break-words text-caption text-destructive">{task.errorMessage}</span> : null}
								</span>
								<span className={hoursLeft !== undefined ? "shrink-0 text-caption tabular-nums text-status-in-review" : "shrink-0 text-caption tabular-nums text-passive"}>
									{hoursLeft !== undefined ? t("backlog.expiresIn", { count: hoursLeft }) : formatTimeCompact(task.createdAt)}
								</span>
								<span className="shrink-0 opacity-0 focus-within:opacity-100 group-hover:opacity-100 has-[[data-state=open]]:opacity-100">
									<BacklogTaskMenu task={task} backlog={backlog} />
								</span>
							</li>
						);
					})}
				</ul>
			)}
			<AddToQueueDialog
				open={adding}
				onOpenChange={setAdding}
				backlog={backlog}
				projectId={projectId}
				hostId={entry.hostId}
				runningIssues={runningIssues}
				where={entry.hostLabel ? `${entry.workspace.name} · ${entry.hostLabel}` : entry.workspace.name}
			/>
		</section>
	);
}

/**
 * New tickets for one project: the issues its intake rule would pick up (the
 * assignee and label from the project's settings), and Linear tickets assigned
 * to the person for the team they chose when adding tickets here.
 */
function ProjectInbox({ entry }: { entry: QueueProject }) {
	const { t } = useTranslation();
	const projectId = entry.workspace.id;
	const hostId = entry.hostId;
	const [version, setVersion] = useState(0);
	const [priorities, setPriorities] = useState<Record<string, BacklogPriority>>({});
	const backlog = useBacklog(projectId, { hostId, enabled: !entry.offline });
	const settings = useProjectSettingsQuery(projectId, hostId).query;
	const intake = settings.data?.config?.trackerIntake;
	const assignee = intake?.assignee?.trim() || undefined;
	const team = window.localStorage.getItem(linearTeamKey(hostId, projectId))?.trim() || undefined;
	const watching = !entry.offline && Boolean(assignee || team);
	const issues = useProjectTickets({ projectId, hostId, source: "issues", assignee, label: intake?.label, enabled: watching && Boolean(assignee) });
	const linear = useProjectTickets({ projectId, hostId, source: "linear", team, enabled: watching && Boolean(team) });

	const ignored = ignoredTickets(hostId, projectId);
	const tasks = backlog.query.data?.tasks ?? [];
	const live = new Set(entry.workspace.sessions.filter((session) => !session.isTerminated && session.issueId).map((session) => session.issueId!));
	const all = [...(issues.data ?? []), ...(linear.data ?? [])];
	const isTaken = (ticket: (typeof all)[number]) =>
		tasks.some((task) => namesTicket(ticket, task.issueId)) || [...live].some((issueId) => namesTicket(ticket, issueId));
	const fresh = all.filter((ticket) => !ignored.has(ticket.id) && !isTaken(ticket));
	const ignoredCount = all.filter((ticket) => ignored.has(ticket.id)).length;
	// No repository is not a fault: such a project simply has no issues to list.
	const errors = [issues, linear].filter((source) => source.isError && (source.error?.cause as { code?: string } | undefined)?.code !== "TICKETS_NO_REPOSITORY");
	// A source that failed is settled: only a request still out keeps the skeleton.
	const waiting = (Boolean(assignee) && issues.isPending) || (Boolean(team) && linear.isPending);
	const loading = watching && !issues.data && !linear.data && waiting;

	const queue = (ticket: (typeof all)[number]) =>
		backlog.enqueue.mutate({
			prompt: ticketPrompt(ticket),
			name: [...ticket.title].slice(0, MAX_NAME).join(""),
			issueId: ticket.id,
			priority: priorities[ticket.id] ?? ticket.priority ?? "normal",
		});

	return (
		<section className="flex flex-col gap-1.5" data-testid="backlog-project-inbox">
			<ProjectHeading entry={entry}>
				<span className="ml-auto" />
				{ignoredCount > 0 ? (
					<Button variant="quiet" size="xs" onClick={() => { clearIgnoredTickets(hostId, projectId); setVersion(version + 1); }}>
						{t("backlog.showIgnored", { count: ignoredCount })}
					</Button>
				) : null}
			</ProjectHeading>
			{backlog.enqueue.error ? <p role="alert" className="px-1 text-xs text-destructive">{backlog.enqueue.error.message}</p> : null}
			{!entry.offline && backlogLoadFailed(backlog.query) ? <LoadFailed onRetry={() => void backlog.query.refetch()} /> : null}
			{entry.offline ? (
				<p className="rounded-lg bg-card px-3 py-2.5 text-xs text-muted-foreground">{t("backlog.offline", { host: entry.hostLabel })}</p>
			) : backlog.query.data === null ? (
				<p className={NOTE}>{t("backlog.unsupported", { host: entry.hostLabel })}</p>
			) : !watching ? (
				<div className="flex items-center gap-3 rounded-lg bg-card px-3 py-2.5">
					<p className="min-w-0 flex-1 text-xs leading-row text-muted-foreground">{t("backlog.needsRule")}</p>
					<Button variant="secondary" size="xs" onClick={() => useUiStore.getState().openProjectSettings(projectId, hostId)}>{t("backlog.projectSettings")}</Button>
				</div>
			) : loading ? (
				<Skeleton className="h-11 w-full rounded-lg" aria-busy="true" />
			) : (
				<>
					{errors.map((source, index) => <p key={index} role="alert" className="px-1 text-xs text-destructive">{source.error?.message}</p>)}
					{fresh.length === 0 ? (
						<p className="rounded-lg bg-card px-3 py-2.5 text-xs text-muted-foreground">{t("backlog.noNewTickets")}</p>
					) : (
						<ul className="divide-y divide-border overflow-hidden rounded-lg bg-card">
							{fresh.map((ticket) => {
								const priority = priorities[ticket.id] ?? ticket.priority ?? "normal";
								return (
									<li key={ticket.id} className="flex items-start gap-2 px-3 py-2">
										<span className="min-w-0 flex-1">
											<span className="block break-words text-xs leading-4 text-foreground">{ticket.title}</span>
											<span className="mt-0.5 flex items-center gap-1.5 text-caption text-muted-foreground">
												<span className="shrink-0 font-mono">{ticket.ref}</span>
												{ticket.labels.length > 0 ? <span className="truncate">· {ticket.labels.join(", ")}</span> : null}
											</span>
										</span>
										<DropdownMenu>
											<DropdownMenuTrigger asChild>
												<Button variant="quiet" size="xs" aria-label={`${t("backlog.priority")}: ${t(PRIORITY_KEYS[priority])}`}>
													<PriorityMark priority={priority} />
													<ChevronDown aria-hidden="true" />
												</Button>
											</DropdownMenuTrigger>
											<DropdownMenuContent align="end">
												<DropdownMenuRadioGroup value={priority} onValueChange={(next) => setPriorities({ ...priorities, [ticket.id]: next as BacklogPriority })}>
													{BACKLOG_PRIORITIES.map((band) => <DropdownMenuRadioItem key={band} value={band}>{t(PRIORITY_KEYS[band])}</DropdownMenuRadioItem>)}
												</DropdownMenuRadioGroup>
											</DropdownMenuContent>
										</DropdownMenu>
										<Button variant="secondary" size="xs" disabled={!backlog.query.data || backlog.enqueue.isPending} aria-label={`${t("backlog.queueOne")}: ${ticket.ref}`} onClick={() => queue(ticket)}>
											{t("backlog.queueOne")}
										</Button>
										<Button
											variant="ghost"
											size="xs"
											aria-label={`${t("backlog.ignore")}: ${ticket.ref}`}
											onClick={() => { ignoreTicket(hostId, projectId, ticket.id); setVersion(version + 1); }}
										>
											{t("backlog.ignore")}
										</Button>
									</li>
								);
							})}
						</ul>
					)}
				</>
			)}
		</section>
	);
}

/** One notice for each machine whose queues are held by memory pressure. */
function MemoryHolds({ projects }: { projects: QueueProject[] }) {
	const queries = useQueries({ queries: projects.map((entry) => backlogQueryOptions(entry.workspace.id, entry.hostId, !entry.offline)) });
	const held = new Map<string | undefined, BacklogHold>();
	projects.forEach((entry, index) => {
		const hold = entry.offline ? undefined : queries[index]?.data?.hold;
		if (hold?.reason === "memory_pressure") held.set(entry.hostId, hold);
	});
	return [...held].map(([hostId, hold]) => <HoldNotice key={hostId ?? "local"} hold={hold} hostId={hostId} everyQueue />);
}

/** Every project's queue, and the tickets waiting to be queued, across this computer and saved machines. */
export function BacklogPage() {
	const { t } = useTranslation();
	const [view, setView] = useState<"queues" | "new">("queues");
	const { projects, loading, failed } = useQueueProjects();
	return (
		<div className="relative flex h-full min-h-0 flex-col bg-background text-foreground" data-testid="backlog-page">
			<PageTopbar lead={<PageTopbarTitle>{t("backlog.tab")}</PageTopbarTitle>} />
			<div className="flex gap-1 border-b border-border px-3 py-2" role="group" aria-label={t("backlog.tab")}>
				<Button variant={view === "queues" ? "secondary" : "ghost"} size="sm" aria-pressed={view === "queues"} onClick={() => setView("queues")}>{t("backlog.pageQueues")}</Button>
				<Button variant={view === "new" ? "secondary" : "ghost"} size="sm" aria-pressed={view === "new"} onClick={() => setView("new")}>{t("backlog.pageNew")}</Button>
			</div>
			<div className="min-h-0 flex-1 overflow-y-auto px-4 py-4">
				<div className="mx-auto flex max-w-3xl flex-col gap-5">
					{view === "queues" ? <MemoryHolds projects={projects} /> : null}
					{failed ? <p role="alert" className="text-xs text-destructive">{t("backlog.loadFailed")}</p> : null}
					{loading ? (
						<Skeleton className="h-9 w-full rounded-lg" aria-busy="true" />
					) : projects.length === 0 ? (
						<p className="py-10 text-center text-xs text-muted-foreground">{t("backlog.noQueueProjects")}</p>
					) : (
						projects.map((entry) => (view === "queues" ? <ProjectQueue key={entry.key} entry={entry} /> : <ProjectInbox key={entry.key} entry={entry} />))
					)}
				</div>
			</div>
		</div>
	);
}
