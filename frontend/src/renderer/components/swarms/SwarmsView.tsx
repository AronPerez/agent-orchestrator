import { useNavigate, useRouter } from "@tanstack/react-router";
import { useEffect, useLayoutEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { swarmEntryKey, useSwarmList, useSwarmSessions, type SwarmEntry, type SwarmFilter } from "../../hooks/useSwarms";
import { useUiStore } from "../../stores/ui-store";
import { Users } from "../app-icons";
import { PageTopbar } from "../PageTopbar";
import { ToolbarSearch } from "../PageToolbar";
import { Button } from "../ui/button";
import { Skeleton } from "../ui/skeleton";
import { useSwarmListStore } from "./swarm-list-store";
import { focusSwarmRow, moveBetweenSwarmRows, openSwarmRecord, SwarmRow, useSwarmRows, type SwarmRowData } from "./SwarmRows";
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

export function SwarmsView() {
	const { t } = useTranslation();
	const router = useRouter();
	const navigate = useNavigate();
	const { filter, search, allPast, allWaiting, fromSearch } = useSwarmListStore();
	const { projectName } = useSwarmSessions();
	const list = useSwarmList({ filter, search, everything: allPast, projectName });
	const { waiting, running, past } = useSwarmRows(list);
	const scroller = useRef<HTMLDivElement>(null);
	const restored = useRef(false);

	const shownWaiting = allWaiting ? waiting : waiting.slice(0, WAITING_SHOWN);
	const shownPast = allPast ? past : past.slice(0, PAST_SHOWN);
	const empty = waiting.length + running.length + past.length === 0;

	// Coming back from a swarm's page returns to the same place and row.
	useLayoutEffect(() => {
		if (restored.current || empty) return;
		restored.current = true;
		const { scrollTop, openedKey, openedFrom } = useSwarmListStore.getState();
		if (openedFrom !== "list" || !openedKey || !scroller.current) return;
		scroller.current.scrollTop = scrollTop;
		focusSwarmRow(scroller.current, openedKey);
		useSwarmListStore.setState({ openedKey: undefined });
	}, [empty]);

	// Search holds the keyboard while it is open and hands it back as it closes,
	// so the find box takes it after that.
	const searchOpen = useUiStore((state) => state.isCommandPaletteOpen);
	useEffect(() => {
		if (!fromSearch || searchOpen) return;
		const timer = setTimeout(() => {
			useSwarmListStore.setState({ fromSearch: false });
			if (!scroller.current) return;
			scroller.current.scrollTop = 0;
			scroller.current.querySelector("input")?.focus();
		}, 0);
		return () => clearTimeout(timer);
	}, [fromSearch, searchOpen]);

	useSwarmEscape(() => {
		if (router.history.canGoBack()) router.history.back();
	});

	const openSwarm = (entry: SwarmEntry) => openSwarmRecord(navigate, entry, "list", scroller.current?.scrollTop);

	const group = (title: string, rows: SwarmRowData[], more?: { label: string; show: () => void }) =>
		rows.length > 0 ? (
			<section aria-label={title} className="my-4.5">
				<h3 className="px-2 pb-1.5 text-xs font-medium text-muted-foreground @max-[40rem]:px-1.5">{title}</h3>
				{rows.map((row) => (
					<SwarmRow key={swarmEntryKey(row.entry.swarm.id, row.entry.hostId)} onOpen={openSwarm} row={row} />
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
			<div className="@container min-h-0 flex-1 overflow-y-auto" onKeyDown={moveBetweenSwarmRows} ref={scroller}>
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
