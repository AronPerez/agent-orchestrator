import { useNavigate, useRouter } from "@tanstack/react-router";
import { useLayoutEffect, useRef, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";
import { swarmEntryKey, useSwarmList, useSwarmSessions, type SwarmEntry, type SwarmFilter } from "../../hooks/useSwarms";
import { ChevronRight, Users } from "../app-icons";
import { PageTopbar } from "../PageTopbar";
import { ToolbarSearch } from "../PageToolbar";
import { useSwarmStatuses } from "../swarm/useSwarmRecords";
import { Button } from "../ui/button";
import { Pressable } from "../ui/pressable";
import { Skeleton } from "../ui/skeleton";
import { swarmGoalText, swarmLead, swarmRowTime, swarmStanding, type SwarmStanding } from "./swarm-history";
import { useSwarmListStore } from "./swarm-list-store";
import { swarmQuestionText } from "./swarm-question";
import { SwarmStandingLabel } from "./SwarmStandingLabel";
import { useSwarmEscape } from "./useSwarmEscape";

const FILTERS = [
	{ filter: "all", label: "swarms.filter.all" },
	{ filter: "active", label: "swarms.filter.active" },
	{ filter: "done", label: "swarm.state.finished" },
	{ filter: "stopped", label: "chat.subagent.state.stopped" },
	{ filter: "failed", label: "chat.subagent.state.failed" },
] as const satisfies readonly { filter: SwarmFilter; label: string }[];

/** How many rows a group shows before "Show all". */
const WAITING_SHOWN = 6;
const PAST_SHOWN = 12;

type Row = { entry: SwarmEntry; standing: SwarmStanding; question?: string };

export function SwarmsView() {
	const { t } = useTranslation();
	const router = useRouter();
	const navigate = useNavigate();
	const { filter, search, allPast, allWaiting } = useSwarmListStore();
	const { sessionsOf, projectName } = useSwarmSessions();
	const list = useSwarmList({ filter, search, everything: allPast, projectName });
	const answering = list.open.filter((entry) => !entry.offline);
	const statuses = useSwarmStatuses(answering, sessionsOf);
	const scroller = useRef<HTMLDivElement>(null);
	const restored = useRef(false);

	const openRows: Row[] = list.open.map((entry) => {
		const status = statuses[answering.indexOf(entry)];
		const standing = swarmStanding(entry.swarm, status?.state, entry.offline);
		const asked = status?.questions[0];
		const question =
			standing !== "needsYou"
				? undefined
				: asked
					? swarmQuestionText(asked, sessionsOf(entry.hostId).get(asked.sessionId)?.provider)
					: status?.calls[0]?.title;
		return { entry, standing, question };
	});
	const waiting = openRows.filter((row) => row.standing === "needsYou");
	const running = openRows.filter((row) => row.standing !== "needsYou");
	const past: Row[] = list.ended.map((entry) => ({ entry, standing: swarmStanding(entry.swarm, undefined, entry.offline) }));

	const shownWaiting = allWaiting ? waiting : waiting.slice(0, WAITING_SHOWN);
	const shownPast = allPast ? past : past.slice(0, PAST_SHOWN);
	const empty = openRows.length === 0 && past.length === 0;

	// Coming back from a swarm's page returns to the same place and row.
	useLayoutEffect(() => {
		if (restored.current || empty) return;
		restored.current = true;
		const { scrollTop, openedKey } = useSwarmListStore.getState();
		if (!openedKey || !scroller.current) return;
		scroller.current.scrollTop = scrollTop;
		const row = [...scroller.current.querySelectorAll<HTMLElement>("[data-swarm]")].find((node) => node.dataset.swarm === openedKey);
		row?.focus({ preventScroll: true });
		useSwarmListStore.setState({ openedKey: undefined });
	}, [empty]);

	useSwarmEscape(() => {
		if (router.history.canGoBack()) router.history.back();
	});

	const openSwarm = ({ swarm, hostId }: SwarmEntry) => {
		useSwarmListStore.setState({ openedKey: swarmEntryKey(swarm.id, hostId), scrollTop: scroller.current?.scrollTop ?? 0 });
		void navigate({ to: "/swarms/$swarmId", params: { swarmId: swarm.id }, search: hostId ? { host: hostId } : {} });
	};

	const moveBetweenRows = (event: KeyboardEvent<HTMLDivElement>) => {
		const rows = [...event.currentTarget.querySelectorAll<HTMLElement>("[data-swarm]")];
		const at = rows.indexOf(event.target as HTMLElement);
		if (at < 0) return;
		const to =
			event.key === "ArrowDown" ? at + 1 : event.key === "ArrowUp" ? at - 1 : event.key === "Home" ? 0 : event.key === "End" ? rows.length - 1 : undefined;
		if (to === undefined) return;
		event.preventDefault();
		rows[Math.max(0, Math.min(rows.length - 1, to))]?.focus();
	};

	const group = (title: string, rows: Row[], more?: { label: string; show: () => void }) =>
		rows.length > 0 ? (
			<section aria-label={title} className="my-4.5">
				<h3 className="px-2 pb-1.5 text-xs font-medium text-muted-foreground @max-[40rem]:px-1.5">{title}</h3>
				{rows.map((row) => (
					<SwarmRow key={swarmEntryKey(row.entry.swarm.id, row.entry.hostId)} project={projectName(row.entry.swarm, row.entry.hostId)} row={row} onOpen={openSwarm} />
				))}
				{more ? (
					<Button className="mt-1" onClick={more.show} size="sm" variant="secondary">
						{more.label}
					</Button>
				) : null}
			</section>
		) : null;

	return (
		<div className="flex min-h-0 flex-1 flex-col bg-background">
			<PageTopbar />
			<div className="@container min-h-0 flex-1 overflow-y-auto" onKeyDown={moveBetweenRows} ref={scroller}>
				<div className="mx-auto w-full max-w-191 px-6 py-7.5 @max-[40rem]:px-3 @max-[40rem]:py-4">
					<div className="flex flex-wrap items-center justify-between gap-3">
						<h1 className="text-subtitle font-medium text-foreground">{t("swarms.title")}</h1>
						<div className="@max-[40rem]:w-full @max-[40rem]:[&>label]:w-full">
							<ToolbarSearch
								label={t("swarms.find")}
								persistent
								query={search}
								onQueryChange={(next) => useSwarmListStore.setState({ search: next, allPast: false, allWaiting: false })}
							/>
						</div>
					</div>
					<div className="mt-4 flex flex-wrap gap-1.5">
						{FILTERS.map((scope) => (
							<Button
								aria-pressed={filter === scope.filter}
								key={scope.filter}
								onClick={() => useSwarmListStore.setState({ filter: scope.filter, allPast: false, allWaiting: false })}
								size="sm"
								variant={filter === scope.filter ? "secondary" : "quiet"}
							>
								{t(scope.label)}
							</Button>
						))}
					</div>
					{empty && list.isPending ? (
						<div aria-label={t("common.loading")} className="my-4.5 flex flex-col gap-3 px-2" role="status">
							<Skeleton className="h-9 w-full" />
							<Skeleton className="h-9 w-full" />
							<Skeleton className="h-9 w-full" />
						</div>
					) : empty && list.failed ? (
						<div className="my-10 flex flex-col items-center gap-3 text-center">
							<p className="text-sm text-muted-foreground" role="alert">
								{t("swarms.loadFailed")}
							</p>
							<Button onClick={list.retry} size="sm" variant="secondary">
								{t("artifacts.hostLoadRetry")}
							</Button>
						</div>
					) : empty ? (
						<div className="my-10 flex flex-col items-center gap-3 text-center">
							{filter === "all" && !search.trim() ? (
								<>
									<Users aria-hidden="true" className="size-icon-lg text-muted-foreground" />
									<p className="text-sm text-muted-foreground">{t("swarms.empty")}</p>
								</>
							) : (
								<>
									<p className="text-sm text-muted-foreground">{t("swarms.noMatches")}</p>
									<Button
										onClick={() => {
											useSwarmListStore.setState({ filter: "all", search: "" });
											scroller.current?.querySelector("input")?.focus();
										}}
										size="sm"
										variant="secondary"
									>
										{t("swarms.clearFilters")}
									</Button>
								</>
							)}
						</div>
					) : (
						<>
							{group(
								t("swarms.group.waiting"),
								shownWaiting,
								waiting.length > shownWaiting.length
									? { label: t("swarms.showAllWaiting", { total: waiting.length }), show: () => useSwarmListStore.setState({ allWaiting: true }) }
									: undefined,
							)}
							{group(t("swarm.state.inProgress"), running)}
							{group(
								t("swarms.group.past"),
								shownPast,
								!allPast && list.endedTotal > shownPast.length
									? { label: t("swarms.showAllPast", { total: list.endedTotal }), show: () => useSwarmListStore.setState({ allPast: true }) }
									: undefined,
							)}
						</>
					)}
				</div>
			</div>
		</div>
	);
}

function SwarmRow({ row, project, onOpen }: { row: Row; project: string; onOpen: (entry: SwarmEntry) => void }) {
	const { t, i18n } = useTranslation();
	const { swarm, hostId } = row.entry;
	const meta = [project, swarmRowTime(swarm.requestedAt, new Date(), i18n.language, t), swarmLead(swarm, row.question, t)].filter(Boolean).join(" · ");
	return (
		<Pressable
			className="flex w-full items-center gap-x-3 rounded-(--radius-control) px-2 py-2.5 text-start hover:bg-interactive-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring @max-[40rem]:flex-wrap @max-[40rem]:px-1.5 @max-[40rem]:py-3"
			data-swarm={swarmEntryKey(swarm.id, hostId)}
			onClick={() => onOpen(row.entry)}
		>
			{/* Narrow, the goal takes the first line, and what follows it shares the second with the state. */}
			<span className="min-w-0 flex-1 @max-[40rem]:contents">
				<span className="line-clamp-2 text-sm font-medium break-words text-foreground @max-[40rem]:basis-full">{swarmGoalText(swarm)}</span>
				<span className="mt-0.75 block min-w-0 truncate text-xs text-muted-foreground @max-[40rem]:flex-1">{meta}</span>
			</span>
			<span className="shrink-0">
				<SwarmStandingLabel standing={row.standing} />
			</span>
			<ChevronRight aria-hidden="true" className="size-icon-sm shrink-0 text-muted-foreground @max-[40rem]:hidden" />
		</Pressable>
	);
}
