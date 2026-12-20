import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";
import { useMinuteClock } from "@aoagents/product-ui";
import { ChevronsDownUp, ChevronsUpDown, FolderTree, ListChecks } from "@/components/app-icons";
import { useDecisionFolds } from "../hooks/useDecisionFolds";
import { useDecisionBoard, useDecisionSearch } from "../hooks/useDecisionInbox";
import { apiErrorRequestId } from "../lib/api-client";
import { decisionArchiveEntries, type DecisionArchiveScope } from "../lib/decision-archive";
import { buildDecisionBoard, DECISION_LANES } from "../lib/decision-board";
import { decisionRowFoldKey } from "../lib/decision-folds";
import { nextWaitingCall, waitingCalls } from "../lib/decision-queue";
import { closeDecisionTab, DECISION_TABS_MAX, holdDecisionTab, keepDecisionTab, readDecisionTabs, writeDecisionTabs } from "../lib/decision-tabs";
import { decisionScopeTree, readDecisionListHidden, resolveDecisionScope, scopeDecisionBoard, writeDecisionListHidden, type DecisionScope } from "../lib/decision-scope";
import { cn } from "../lib/utils";
import { DecisionArchiveModal } from "./DecisionArchiveModal";
import { DecisionCallPanel } from "./DecisionCallPanel";
import { DecisionNeedsYouList } from "./DecisionNeedsYouList";
import { DecisionDraftScope, DiscardDraftDialog } from "./DecisionDraftScope";
import { DecisionPanelSlot, useDecisionPanelHosts } from "./DecisionPanelHosts";
import { DecisionTabStrip } from "./DecisionTabStrip";
import { DecisionScopeList } from "./DecisionScopeList";
import { DecisionSearchResults } from "./DecisionSearchResults";
import { DecisionSyncFooter } from "./DecisionSyncFooter";
import { decisionSyncKey, fetchDecisionSyncStatus } from "../lib/decision-sync";
import { DECISION_GRID_CLASS, DecisionsBoard } from "./DecisionsBoard";
import { FilterChip, ToolbarSearch } from "./PageToolbar";
import { PageTopbar, PageTopbarTitle } from "./PageTopbar";
import { Button } from "./ui/button";
import { ResizableHandle, ResizablePanel, ResizablePanelGroup } from "./ui/resizable";
import { Skeleton } from "./ui/skeleton";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

export type DecisionsViewProps = {
	/** `?view=needs`: the calls that wait on the person, in place of the board. `auto` picks one once the board has loaded. */
	view?: "needs" | "auto";
	/** The selected call from `?call=`. */
	callId?: string;
	/** Search words from `?q=`. */
	query?: string;
	/** The project chosen in the list beside the board, from `?project=`. */
	project?: string;
	/** The stream of that project chosen in the list, from `?stream=`. */
	stream?: string;
	/** The kept-open decision filling the page, from `?tab=`. */
	tab?: string;
};

/** The Decisions page: this computer's ledger as a live swimlane board. */
const SEARCH_DEBOUNCE_MS = 250;

/** One failed read, with the daemon's request id and a retry in place. */
/** A failed refresh shown over the content it could not update, which stays. */
const REFRESH_ERROR_CLASS = "mx-(--space-4_5) my-2 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm";

function LoadError({ error, fallback, onRetry, className }: { error: unknown; fallback: string; onRetry: () => void; className?: string }) {
	const { t } = useTranslation();
	const requestId = apiErrorRequestId(error instanceof Error ? error.cause : undefined);
	return (
		<div role="alert" className={className ?? "mx-(--space-4_5) mt-4 flex flex-wrap items-center gap-x-3 gap-y-1 text-sm"}>
			<span className="text-destructive">{error instanceof Error ? error.message : fallback}</span>
			{requestId ? <span className="font-mono text-caption text-muted-foreground">{t("decisions.requestId", { id: requestId })}</span> : null}
			<Button size="sm" variant="secondary" onClick={onRetry}>{t("decisions.retry")}</Button>
		</div>
	);
}

function TopbarIconButton({ label, onClick, children }: { label: string; onClick: () => void; children: ReactNode }) {
	return (
		<Tooltip>
			<TooltipTrigger asChild>
				<Button type="button" size="icon-sm" variant="quiet" aria-label={label} onClick={onClick}>{children}</Button>
			</TooltipTrigger>
			<TooltipContent side="bottom">{label}</TooltipContent>
		</Tooltip>
	);
}

export function DecisionsView({ view, callId, query, project, stream, tab }: DecisionsViewProps) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const board = useDecisionBoard();
	const now = useMinuteClock();
	const model = useMemo(() => buildDecisionBoard(board.data?.calls ?? [], board.data?.servingHostId), [board.data]);
	const folds = useDecisionFolds(model, callId);
	// The list beside the board narrows it. The URL keeps what was chosen; the
	// board honours as much of it as is still there.
	const scope = useMemo(() => resolveDecisionScope(model, { project, stream }), [model, project, stream]);
	const scopedModel = useMemo(() => scopeDecisionBoard(model, scope), [model, scope]);
	const scopeTree = useMemo(() => decisionScopeTree(model), [model]);
	const [listHidden, setListHidden] = useState(readDecisionListHidden);
	const toggleList = () => setListHidden((hidden) => {
		writeDecisionListHidden(!hidden);
		return !hidden;
	});
	// Every navigation on this page carries the scope along.
	const scopeSearch = useMemo(() => ({ ...(project ? { project } : {}), ...(project && stream ? { stream } : {}) }), [project, stream]);

	// Decisions kept open as tabs. The list is saved on this computer; the URL
	// says only which one fills the page, and names nothing that is not kept.
	const [kept, setKept] = useState(readDecisionTabs);
	const loadedKept = useRef(kept);
	useEffect(() => {
		if (kept !== loadedKept.current) writeDecisionTabs(kept);
	}, [kept]);
	const keptIds = useMemo(() => new Set(kept), [kept]);
	const activeTab = tab !== undefined && keptIds.has(tab) ? tab : undefined;
	const keepOpen = useCallback((id: string) => setKept((current) => keepDecisionTab(current, id)), []);
	// Which open decisions hold text that has not been sent. It is a ref: it changes the moment a
	// form reports, so a key pressed right after typing, or the next render, sees it.
	const draftsNow = useRef<ReadonlySet<string>>(new Set());
	const [hasDrafts, setHasDrafts] = useState(false);
	const markDraft = useCallback((id: string, dirty: boolean) => {
		const current = draftsNow.current;
		if (current.has(id) === dirty) return;
		const next = new Set(current);
		if (dirty) next.add(id);
		else next.delete(id);
		draftsNow.current = next;
		setHasDrafts(next.size > 0);
	}, []);
	// A call another one replaces while it holds unsent text (a decision link from elsewhere, the bell's
	// Open on Decisions page, another card on the board) stays open as a tab, even past the usual number,
	// so its text is not lost. It is kept in the same render, before its form could unmount. Closing it on
	// purpose ("Close and discard") lets it go.
	const letGo = useRef<string | undefined>(undefined);
	const [shownCallId, setShownCallId] = useState(callId);
	if (shownCallId !== callId) {
		setShownCallId(callId);
		const replaced = shownCallId;
		if (replaced !== undefined && replaced !== letGo.current && !keptIds.has(replaced) && draftsNow.current.has(replaced)) {
			setKept((current) => holdDecisionTab(current, replaced));
		}
	}
	useEffect(() => { letGo.current = undefined; }, [callId]);
	// One live view per open decision: every kept one, and the one beside the board.
	const panelIds = useMemo(() => (callId && !keptIds.has(callId) ? [...kept, callId] : kept), [callId, kept, keptIds]);
	const hosts = useDecisionPanelHosts(panelIds);
	const [closing, setClosing] = useState<string | undefined>(undefined);
	// The archive of done decisions, opened from a stream's Done cell. Each
	// request has its own number, so it starts from its own stream and an empty search.
	const [archive, setArchive] = useState<{ request: number; scope: DecisionArchiveScope; open: boolean } | undefined>(undefined);
	const archiveEntries = useMemo(() => decisionArchiveEntries(model), [model]);
	// What opened the archive, and what was chosen in it, for where focus goes when it closes.
	const archiveOpener = useRef<HTMLElement | null>(null);
	const archiveChosen = useRef<string | undefined>(undefined);
	const showDone = useCallback((next: DecisionArchiveScope) => {
		archiveOpener.current = document.activeElement instanceof HTMLElement ? document.activeElement : null;
		archiveChosen.current = undefined;
		setArchive((current) => ({ request: (current?.request ?? 0) + 1, scope: next, open: true }));
	}, []);
	// The tab the discard prompt was raised for, and whether it closed, for where focus goes afterwards.
	const prompted = useRef<{ id: string; discarded: boolean } | undefined>(undefined);
	const searchField = useRef<HTMLInputElement>(null);
	const sync = useQuery({ queryKey: decisionSyncKey(), queryFn: ({ signal }) => fetchDecisionSyncStatus(signal) });
	const words = query?.trim() ?? "";
	// The Needs you list shows in the board's place; a kept tab or a search takes its place in turn.
	const needsShown = view === "needs" && !activeTab && !words;
	const needsContainer = useRef<HTMLDivElement>(null);
	const needsList = useRef<HTMLElement>(null);
	const [needsCompact, setNeedsCompact] = useState(false);
	const selectedIndex = useRef(0);
	const returnToNeeds = useRef<string | undefined>(undefined);
	const focusNeedsPanel = useRef(false);
	const focusNextHeading = useRef<string | undefined>(undefined);
	const waiting = useMemo(() => waitingCalls(board.data?.calls ?? []), [board.data]);
	const index = waiting.findIndex((call) => call.id === callId);
	if (index >= 0) selectedIndex.current = index;
	useLayoutEffect(() => {
		const element = needsContainer.current;
		if (!element || typeof ResizeObserver === "undefined") return;
		const observer = new ResizeObserver(([entry]) => {
			if (!entry) return;
			const compact = entry.contentRect.width <= 760;
			if (compact && needsList.current?.contains(document.activeElement)) focusNeedsPanel.current = true;
			setNeedsCompact(compact);
		});
		observer.observe(element);
		return () => observer.disconnect();
	}, [needsShown]);
	useLayoutEffect(() => {
		if (!needsShown || callId || !returnToNeeds.current) return;
		const own = CSS.escape(returnToNeeds.current);
		const rows = needsList.current?.querySelectorAll<HTMLElement>("[data-decision-needs-you] button");
		const target = needsList.current?.querySelector<HTMLElement>(`[data-decision-needs-you="${own}"] button`)
			?? rows?.[Math.min(selectedIndex.current, rows.length - 1)]
			?? needsList.current?.querySelector<HTMLElement>("[data-decision-needs-board]")
			?? needsList.current?.querySelector<HTMLElement>("[role=alert] button");
		returnToNeeds.current = undefined;
		target?.focus();
	}, [board.data, callId, needsShown]);
	useLayoutEffect(() => {
		if (!needsShown || !needsCompact || !callId || focusNextHeading.current === callId) return;
		if (focusNeedsPanel.current || document.activeElement === document.body) {
			focusNeedsPanel.current = false;
			requestAnimationFrame(() => document.querySelector<HTMLElement>(`[data-decision-panel-host="${CSS.escape(callId)}"] button`)?.focus());
		}
	}, [callId, needsCompact, needsShown]);
	// Searching, or opening a result, keeps the Needs you view, so clearing the search returns to the list.
	const viewSearch = useMemo(() => (view === "needs" ? { view } : {}), [view]);
	// Opened before the count was known (`view=auto`): once the board has loaded, open on what
	// needs the person when anything does, otherwise on the board. A failed load shows the board,
	// which says so.
	useEffect(() => {
		if (view !== "auto" || (!board.data && !board.isError)) return;
		const waiting = (board.data?.needsYouCount ?? 0) > 0;
		void navigate({ to: "/decisions", search: { ...(waiting ? { view: "needs" } : {}), ...(callId ? { call: callId } : {}), ...scopeSearch }, replace: true });
	}, [board.data, board.isError, callId, navigate, scopeSearch, view]);
	const search = useDecisionSearch(words);
	// The URL owns the search: the field shows what the person is typing and
	// writes it back after a pause, replacing the entry so history holds one
	// step per search, not one per key.
	const [draft, setDraft] = useState(words);
	useEffect(() => {
		setDraft((current) => (current.trim() === words ? current : words));
	}, [words]);
	useEffect(() => {
		const next = draft.trim();
		if (next === words) return;
		const timer = setTimeout(() => {
			// Search results show in place of the board, so a search started from a decision's tab goes back to it.
			void navigate({ to: "/decisions", search: { ...viewSearch, ...(callId ? { call: callId } : {}), ...(next ? { q: next } : activeTab ? { tab: activeTab } : {}), ...scopeSearch }, replace: true });
		}, SEARCH_DEBOUNCE_MS);
		return () => clearTimeout(timer);
	}, [activeTab, callId, draft, navigate, scopeSearch, viewSearch, words]);
	const clearSearch = useCallback(() => {
		setDraft("");
		void navigate({ to: "/decisions", search: { ...viewSearch, ...(callId ? { call: callId } : {}), ...scopeSearch }, replace: true });
	}, [callId, navigate, scopeSearch, viewSearch]);

	const selectCall = useCallback((id: string) => {
		focusNextHeading.current = undefined;
		void navigate({ to: "/decisions", search: { ...viewSearch, call: id, ...(words ? { q: words } : {}), ...scopeSearch } });
	}, [navigate, scopeSearch, viewSearch, words]);
	// A decision chosen in the archive opens beside the board. The archive can be widened past
	// the stream it opened at, so the choice may lie outside what the board is narrowed to; the
	// board then shows every project, so the chosen card is on it.
	const openFromArchive = useCallback((id: string) => {
		archiveChosen.current = id;
		const at = model.cardById.get(id);
		const inScope = !at || scope.project === undefined || (at.bandKey === scope.project && (scope.stream === undefined || at.rowKey === scope.stream));
		if (inScope) selectCall(id);
		else void navigate({ to: "/decisions", search: { call: id, ...(words ? { q: words } : {}) } });
	}, [model, navigate, scope.project, scope.stream, selectCall, words]);
	const chooseScope = useCallback((next: DecisionScope) => {
		// Choosing a stream shows its cards, even if its row was folded.
		if (next.project !== undefined && next.stream !== undefined) folds.open(decisionRowFoldKey(next.project, next.stream));
		void navigate({
			to: "/decisions",
			search: { ...(callId ? { call: callId } : {}), ...(next.project !== undefined ? { project: next.project } : {}), ...(next.stream !== undefined ? { stream: next.stream } : {}) },
		});
	}, [callId, folds, navigate]);
	// A moment after the call beside the board is answered, the longest-waiting call the board
	// still shows takes its place. This is decided when the moment comes, not at the click:
	// nothing moves unless that call is still the one showing beside a visible board (no tab
	// fills the page, no search replaces the board), it is not kept open as a tab, it holds no
	// text that was not sent, and another call is waiting.
	const waitingOnBoard = useMemo(
		() => scopedModel.bands.flatMap((band) => band.rows.flatMap((row) => row.lanes.needs_you.map((card) => card.call))),
		[scopedModel],
	);
	const moveOnFrom = useCallback((answeredId: string) => {
		const stillShowing = callId === answeredId && activeTab === undefined && words === "";
		const heldHere = keptIds.has(answeredId) || draftsNow.current.has(answeredId);
		if (!stillShowing || heldHere) return;
		if (view === "needs") {
			// From the Needs you list: every project's waiting calls, as the list shows them.
			// After the last one the list comes back, saying nothing needs the person.
			const next = nextWaitingCall(board.data?.calls ?? [], answeredId);
			focusNextHeading.current = next?.id;
			focusNeedsPanel.current = false;
			void navigate({ to: "/decisions", search: { view: "needs", ...(next ? { call: next.id } : {}), ...scopeSearch } });
			return;
		}
		const next = nextWaitingCall(waitingOnBoard, answeredId);
		if (next) selectCall(next.id);
	}, [activeTab, board.data, callId, keptIds, navigate, scopeSearch, selectCall, view, waitingOnBoard, words]);
	const closeCallNow = useCallback(() => {
		const closing = callId;
		letGo.current = closing;
		// A call opened from the Needs you list closes back to the list.
		void navigate({ to: "/decisions", search: { ...viewSearch, ...(words ? { q: words } : {}), ...scopeSearch } });
		// Return focus to where the call was opened from, when it is still there.
		if (closing && view === "needs" && !words) returnToNeeds.current = closing;
		else if (closing) {
			requestAnimationFrame(() => {
				const own = CSS.escape(closing);
				document.querySelector<HTMLElement>(`[data-decision-card="${own}"], [data-decision-result="${own}"], [data-decision-needs-you="${own}"] button`)?.focus();
			});
		}
	}, [callId, navigate, scopeSearch, view, viewSearch, words]);
	// Closing a call that holds text which was not sent asks first, as closing its tab would. A
	// kept call keeps its text in its tab, so it closes from beside the board without asking.
	const [closingCall, setClosingCall] = useState<string | undefined>(undefined);
	const closeCall = useCallback(() => {
		if (callId && !keptIds.has(callId) && draftsNow.current.has(callId)) setClosingCall(callId);
		else closeCallNow();
	}, [callId, closeCallNow, keptIds]);
	// The board's narrowing rides along, so the Board tab comes back to it. A call with text
	// that was not sent comes along too, filling the page, rather than being dropped with it.
	const showNeedsYou = useCallback(() => {
		const keepCall = callId !== undefined && !keptIds.has(callId) && draftsNow.current.has(callId);
		void navigate({ to: "/decisions", search: { view: "needs", ...(keepCall ? { call: callId } : {}), ...scopeSearch } });
	}, [callId, keptIds, navigate, scopeSearch]);
	const openFromNeedsYou = useCallback((id: string) => {
		focusNextHeading.current = undefined;
		focusNeedsPanel.current = needsCompact;
		void navigate({ to: "/decisions", search: { view: "needs", call: id, ...scopeSearch } });
	}, [navigate, needsCompact, scopeSearch]);
	const showBoard = useCallback(() => void navigate({ to: "/decisions", search: { ...scopeSearch } }), [navigate, scopeSearch]);

	const selectTab = useCallback((id: string | undefined) => {
		void navigate({ to: "/decisions", search: { ...(callId ? { call: callId } : {}), ...(words ? { q: words } : {}), ...scopeSearch, ...(id ? { tab: id } : {}) } });
	}, [callId, navigate, scopeSearch, words]);
	// When the last kept tab closes, focus returns to that decision where the page shows it:
	// its card on the board, or its row in a search. Failing that, to the board's tab stop,
	// the first search result, or the search field, so it never falls off the page.
	const refocusCard = useRef<string | undefined>(undefined);
	const focusDecision = useCallback((id: string) => {
		const own = CSS.escape(id);
		(document.querySelector<HTMLElement>(`[data-decision-card="${own}"], [data-decision-result="${own}"]`)
			?? document.querySelector<HTMLElement>("[data-decision-card][tabindex='0'], [data-decision-result]")
			?? searchField.current)?.focus();
	}, []);
	const closeTab = useCallback((id: string) => {
		setClosing(undefined);
		setKept((current) => closeDecisionTab(current, id));
		refocusCard.current = id;
		// Unsent text is discarded with the tab. When the same decision is also
		// beside the board, that panel is the one holding the text, so it closes too.
		const dropPanel = id === callId && draftsNow.current.has(id);
		// Discarded on purpose: when the route catches up, the call is not kept again for its text.
		if (dropPanel) letGo.current = id;
		if (id === activeTab || dropPanel) {
			void navigate({ to: "/decisions", search: { ...(callId && !dropPanel ? { call: callId } : {}), ...(words ? { q: words } : {}), ...scopeSearch } });
		}
	}, [activeTab, callId, navigate, scopeSearch, words]);
	useEffect(() => {
		const id = refocusCard.current;
		if (id === undefined) return;
		// Tabs remain: the strip kept focus. None remain: wait for the board to be showing again.
		if (kept.length > 0) refocusCard.current = undefined;
		else if (!activeTab) {
			refocusCard.current = undefined;
			focusDecision(id);
		}
	}, [activeTab, focusDecision, kept]);
	const requestCloseTab = useCallback((id: string) => {
		if (draftsNow.current.has(id)) {
			prompted.current = { id, discarded: false };
			setClosing(id);
		} else closeTab(id);
	}, [closeTab]);
	// The chosen scope in words, for the chip that stands in for the list while it is not showing.
	const scopeLabel = useMemo(() => {
		const chosen = scopeTree.projects.find((item) => item.key === scope.project);
		if (!chosen) return undefined;
		const projectName = chosen.name ?? t("decisions.noProject");
		const chosenStream = chosen.streams.find((item) => item.key === scope.stream);
		if (!chosenStream) return { project: projectName, stream: undefined, text: projectName };
		const streamName = chosenStream.projectWide ? t("decisions.projectWide") : [chosenStream.name ?? "", chosenStream.machine].filter(Boolean).join(" · ");
		return { project: projectName, stream: streamName, text: `${projectName}: ${streamName}` };
	}, [scope.project, scope.stream, scopeTree.projects, t]);

	const boardShown = !words && !activeTab && !needsShown && Boolean(board.data && board.data.calls.length > 0);
	let body;
	if (words) {
		if (search.data && search.data.length > 0) {
			body = (
				<div aria-busy={search.isPlaceholderData || undefined}>
					{search.isError ? (
						// The last results stay; say that they could not be refreshed.
						<LoadError error={search.error} fallback={t("decisionInbox.loadFailed")} onRetry={() => void search.refetch()} className={REFRESH_ERROR_CLASS} />
					) : null}
					{search.isPlaceholderData ? <p role="status" className="px-(--space-4_5) pt-2 text-caption text-passive">{t("decisions.updating")}</p> : null}
					<DecisionSearchResults calls={search.data} selectedId={callId} onSelect={selectCall} />
				</div>
			);
		} else if (search.data && !search.isError) {
			body = (
				<div className="flex flex-col items-center gap-3 px-6 py-16 text-center">
					<p className="text-sm text-muted-foreground">{t("decisions.noMatches", { query: words })}</p>
					<Button size="sm" variant="secondary" onClick={clearSearch}>{t("decisions.clearSearch")}</Button>
				</div>
			);
		} else if (search.isError) {
			body = <LoadError error={search.error} fallback={t("decisionInbox.loadFailed")} onRetry={() => void search.refetch()} />;
		} else {
			body = <p role="status" aria-label={t("decisions.loading")} className="px-(--space-4_5) py-4 text-sm text-muted-foreground">{t("decisions.loading")}</p>;
		}
	} else if (board.data && board.data.calls.length > 0) {
		body = (
			<>
				{board.isError ? (
					// The last board stays; say that it could not be refreshed.
					<LoadError error={board.error} fallback={t("decisionInbox.loadFailed")} onRetry={() => void board.refetch()} className={REFRESH_ERROR_CLASS} />
				) : null}
				{board.data.needsYouCount === 0 ? (
					<p role="status" aria-label={t("decisions.nothingNeedsYou")} className="px-(--space-4_5) pt-3 pb-2 text-caption text-muted-foreground">
						{t("decisions.nothingNeedsYou")}
					</p>
				) : null}
				<DecisionsBoard model={scopedModel} soloBand={scope.project !== undefined} keptIds={keptIds} onKeep={keepOpen} onShowDone={showDone} selectedId={callId} onSelect={selectCall} now={now} sync={Array.isArray(sync.data?.peers) ? sync.data : undefined} folds={folds} />
			</>
		);
	} else if (board.data && !board.isError) {
		body = (
			<div className="flex flex-col items-center px-6 py-16 text-center">
				<h2 className="text-heading-sm font-medium text-foreground">{t("decisions.emptyTitle")}</h2>
				<p className="mt-1.5 text-sm text-muted-foreground">{t("decisions.emptyHint")}</p>
			</div>
		);
	} else if (board.isError) {
		body = <LoadError error={board.error} fallback={t("decisionInbox.loadFailed")} onRetry={() => void board.refetch()} />;
	} else {
		body = <DecisionsBoardSkeleton label={t("decisions.loading")} />;
	}

	let needsYouBody;
	if (board.data) {
		needsYouBody = (
			<>
				{board.isError ? (
					// The last list stays; say that it could not be refreshed.
					<LoadError error={board.error} fallback={t("decisionInbox.loadFailed")} onRetry={() => void board.refetch()} className={REFRESH_ERROR_CLASS} />
				) : null}
				<DecisionNeedsYouList calls={board.data.calls} selectedId={needsShown ? callId : undefined} onOpen={openFromNeedsYou} onShowBoard={showBoard} />
			</>
		);
	}
	else if (board.isError) needsYouBody = <LoadError error={board.error} fallback={t("decisionInbox.loadFailed")} onRetry={() => void board.refetch()} />;
	else needsYouBody = <p role="status" aria-label={t("decisions.loading")} className="px-(--space-4_5) py-4 text-sm text-muted-foreground">{t("decisions.loading")}</p>;

	return (
		<div
			className="flex min-h-0 flex-1 flex-col bg-background"
			onKeyDown={(event) => {
				// Escape closes the open call from anywhere on the page, a focused card included.
				if (event.key !== "Escape" || event.defaultPrevented || !callId || activeTab) return;
				event.preventDefault();
				closeCall();
			}}
		>
			<p aria-live="polite" className="sr-only">
				{board.data ? t("decisions.navNeedsYou", { count: board.data.needsYouCount }) : ""}
			</p>
			<PageTopbar
				lead={<PageTopbarTitle as="h1" icon={<ListChecks className="size-icon-sm" aria-hidden="true" />}>{t("decisions.title")}</PageTopbarTitle>}
				actions={(
					<>
						{/* The list and folding apply to the board, so their controls leave with it during a search. */}
						{boardShown ? (
							<>
								<TopbarIconButton label={t(listHidden ? "decisions.scope.showList" : "decisions.scope.hideList")} onClick={toggleList}><FolderTree aria-hidden="true" className="size-icon-sm" /></TopbarIconButton>
								<TopbarIconButton label={t("decisions.expandAll")} onClick={() => folds.setAll(false)}><ChevronsUpDown aria-hidden="true" className="size-icon-sm" /></TopbarIconButton>
								<TopbarIconButton label={t("decisions.collapseAll")} onClick={() => folds.setAll(true)}><ChevronsDownUp aria-hidden="true" className="size-icon-sm" /></TopbarIconButton>
							</>
						) : null}
						<ToolbarSearch label={t("decisions.search")} query={draft} onQueryChange={setDraft} inputRef={searchField} />
					</>
				)}
			/>
			<DecisionTabStrip
				ids={kept}
				activeId={activeTab}
				needsYou={{ count: board.data?.needsYouCount ?? 0, active: needsShown }}
				onSelectNeedsYou={showNeedsYou}
				onSelect={selectTab}
				onClose={requestCloseTab}
				fallback={(id) => model.cardById.get(id)?.card.call}
			/>
			{/* A decision's tab fills the page. The board stays mounted underneath, so it comes back as it was left. */}
			{activeTab ? <DecisionPanelSlot host={hosts.get(activeTab)} className="min-h-0 min-w-0 flex-1" /> : null}
			{needsShown ? (
				<div ref={needsContainer} data-decision-needs-container className="flex min-h-0 min-w-0 flex-1">
					<main ref={needsList} hidden={needsCompact && Boolean(callId)} className={cn("min-h-0 min-w-0 overflow-auto overscroll-contain", callId && !needsCompact ? "w-2/5 border-r border-border" : "flex-1")}>{needsYouBody}</main>
					{callId ? (
						<div className="flex min-h-0 min-w-0 flex-1 flex-col">
							{needsCompact && board.isError ? <LoadError error={board.error} fallback={t("decisionInbox.loadFailed")} onRetry={() => void board.refetch()} className={REFRESH_ERROR_CLASS} /> : null}
							<DecisionPanelSlot host={hosts.get(callId)} className="min-h-0 min-w-0 flex-1 break-words" />
						</div>
					) : null}
				</div>
			) : null}
			<div hidden={Boolean(activeTab) || needsShown} className="flex min-h-0 min-w-0 flex-1">
				<ResizablePanelGroup className="min-h-0 flex-1">
					<ResizablePanel id="decisions-board" minSize="30%">
						<div className="@container/decisions flex h-full min-w-0">
							{/* Beside the board while there is room for both; a narrow pane keeps the board. */}
							{boardShown && !listHidden ? <DecisionScopeList tree={scopeTree} scope={scope} onChoose={chooseScope} className="hidden @2xl/decisions:flex" /> : null}
							<div className="flex h-full min-w-0 flex-1 flex-col">
								{/*
								  While the list is not showing (hidden by its button, or given up to a
								  narrow pane), the board still says what it is narrowed to and offers
								  the way back. Where the list has room, the list says it.
								*/}
								{boardShown && scopeLabel ? (
									<div className={cn("flex shrink-0 items-center border-b border-border px-(--space-4_5) py-1.5", !listHidden && "@2xl/decisions:hidden")}>
										<FilterChip
											label={scopeLabel.project}
											value={scopeLabel.stream}
											removeLabel={t("decisions.scope.clear", { scope: scopeLabel.text })}
											onRemove={() => chooseScope({})}
										/>
									</div>
								) : null}
								<main className="min-h-0 flex-1 overflow-auto overscroll-contain">{body}</main>
								{/* Whose ledger this is, and how fresh each linked machine is. */}
								<footer className="shrink-0 border-t border-border px-(--space-4_5) py-1.5 text-caption text-muted-foreground">
									<DecisionSyncFooter now={now} />
								</footer>
							</div>
						</div>
					</ResizablePanel>
					{callId ? (
						<>
							<ResizableHandle />
							{/* The shell's inspector position: beside the board, never a modal. */}
							<ResizablePanel id="decision-call" defaultSize="420px" minSize="360px" maxSize="55%">
								<DecisionPanelSlot host={activeTab || needsShown ? undefined : hosts.get(callId)} className="h-full min-w-0" />
							</ResizablePanel>
						</>
					) : null}
				</ResizablePanelGroup>
			</div>
			{panelIds.map((id) => {
				const host = hosts.get(id);
				if (!host) return null;
				// A kept tab fills the page, and so does a call opened from the Needs you list.
				const inTab = id === activeTab;
				const fromNeedsYou = needsShown && id === callId;
				return createPortal(
					<DecisionDraftScope onDraftChange={(dirty) => markDraft(id, dirty)}>
						<DecisionCallPanel
							callId={id}
							layout={inTab || fromNeedsYou ? "page" : "panel"}
							showProjectLink={fromNeedsYou && !hasDrafts}
							reviewFirstAnswer={fromNeedsYou && !inTab}
							autoFocusHeading={fromNeedsYou && focusNextHeading.current === id}
							onHeadingFocused={() => { focusNextHeading.current = undefined; }}
							onClose={inTab ? undefined : closeCall}
							// A decision kept open as a tab was pinned on purpose: it stays on its receipt.
							onAnswered={inTab ? undefined : () => moveOnFrom(id)}
							headerActions={keptIds.has(id)
								? <span className="px-1.5 text-caption text-passive">{t("decisions.tabs.kept")}</span>
								: kept.length >= DECISION_TABS_MAX
									? <span className="px-1.5 text-caption text-passive">{t("decisions.tabs.full")}</span>
									: <Button size="xs" variant="quiet" onClick={() => keepOpen(id)}>{t("decisions.tabs.keep")}</Button>}
						/>
					</DecisionDraftScope>,
					host,
					id,
				);
			})}
			{archive ? (
				<DecisionArchiveModal
					key={archive.request}
					open={archive.open}
					entries={archiveEntries}
					scope={archive.scope}
					onOpen={openFromArchive}
					onOpenChange={(open) => setArchive((current) => (current ? { ...current, open } : current))}
					// The dialog has no trigger of its own to return to. Focus goes back to the button
					// that opened it, or to the chosen decision's card when that button is gone, as it is
					// when the chosen card is the one that was out of sight.
					onCloseAutoFocus={(event) => {
						event.preventDefault();
						const opener = archiveOpener.current;
						if (opener?.isConnected) opener.focus();
						else focusDecision(archiveChosen.current ?? callId ?? "");
					}}
				/>
			) : null}
			<DiscardDraftDialog
				open={closing !== undefined}
				onConfirm={() => {
					if (!closing) return;
					if (prompted.current) prompted.current.discarded = true;
					closeTab(closing);
				}}
				onOpenChange={(open) => { if (!open) setClosing(undefined); }}
				// The dialog has no trigger of its own to return to, so focus is placed by hand. Kept:
				// back on the tab that was asked about. Discarded: that tab is gone, so on the strip
				// if other decisions are still kept open, else on the decision where the page shows it.
				onCloseAutoFocus={(event) => {
					const asked = prompted.current;
					if (!asked) return;
					prompted.current = undefined;
					event.preventDefault();
					const othersKept = document.querySelector("[role='tablist'] [data-decision-tab]") !== null;
					const stripTab = asked.discarded
						? othersKept ? document.querySelector<HTMLElement>("[role='tablist'] [role='tab'][tabindex='0']") : null
						: document.querySelector<HTMLElement>(`[role='tablist'] [data-decision-tab="${CSS.escape(asked.id)}"]`);
					if (stripTab) stripTab.focus();
					else focusDecision(asked.id);
				}}
			/>
			<DiscardDraftDialog
				open={closingCall !== undefined}
				onConfirm={closeCallNow}
				onOpenChange={(open) => { if (!open) setClosingCall(undefined); }}
			/>
		</div>
	);
}

// The skeleton draws the three lanes every board has.
const SKELETON_LANES = DECISION_LANES.filter((lane) => lane !== "decided");

/** Placeholder cells on the board's own grid, so loading does not reflow. */
function DecisionsBoardSkeleton({ label }: { label: string }) {
	return (
		<div role="status" aria-label={label} className="@container">
			<div className={DECISION_GRID_CLASS[3]}>
				<div className="hidden border-b border-border @3xl:block" />
				{SKELETON_LANES.map((lane) => (
					<div key={lane} className="border-b border-l border-border px-2.5 py-2"><Skeleton className="h-3 w-20" /></div>
				))}
				{[0, 1].map((row) => (
					<div key={row} className="contents">
						<div className="hidden border-b border-border px-3 py-2 @3xl:block"><Skeleton className="h-3 w-16" /></div>
						{SKELETON_LANES.map((lane) => (
							<div key={lane} className="min-h-10 border-b border-l border-border p-1.5">
								{row === 0 ? <Skeleton className="h-6 w-full rounded-md" /> : null}
							</div>
						))}
					</div>
				))}
			</div>
		</div>
	);
}
