import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { Trans, useTranslation } from "react-i18next";
import { ArrowLeft, ChevronDown, ShieldAlert, ShieldCheck, TriangleAlert } from "@/components/app-icons";
import { isBareNetworkError, useDecisionAnswerHold, useDecisionBoard, useDecisionDetail, useLostDecisionActions } from "../hooks/useDecisionInbox";
import { useDecisionMachine } from "../hooks/useDecisionSessionTarget";
import { apiErrorRequestId } from "../lib/api-client";
import { detailView } from "../lib/decision-answer-guard";
import { decisionKeys, decisionPickedOptions, type DecisionCall, type DecisionHistoryEntry } from "../lib/decision-inbox";
import { affectedDecisionSessions } from "../lib/decision-affected-sessions";
import { sessionNameAndId } from "../lib/session-name-id";
import { decisionMaterial, decisionTextParts, type DecisionTextPart } from "../lib/decision-references";
import { decisionSessionAlive, decisionSessionTarget, findDecisionSession, type DecisionMachine, type DecisionWorkspaceSource } from "../lib/decision-session-target";
import { decisionSyncKey, fetchDecisionSyncStatus, originFreshness, type DecisionSyncStatus } from "../lib/decision-sync";
import { isWebLink, openLinkInSystemBrowser } from "../lib/external-link-policy";
import { formatTimeCompact } from "../lib/format-time";
import { cn } from "../lib/utils";
import { LOCAL_HOST } from "../lib/hosts";
import { useSessionLinkNavigation } from "../lib/use-session-link-navigation";
import { DecisionCallActions, decisionAcceptsAnswer } from "./DecisionCallActions";
import { DecisionOptionGrid } from "./DecisionOptionGrid";
import { decisionMachineHost, DecisionSessionChip, DecisionText, shortSessionName, useLinkedTitlesLoading } from "./DecisionReference";
import { DecisionRequestDetails } from "./DecisionRequestDetails";
import { decisionAnswerStands, DecisionContinueButton, DecisionSavedCard, savedDeliveryText } from "./DecisionSavedCard";
import { DecisionSupportingMaterial, useLaterDecisions } from "./DecisionSupportingMaterial";
import { DecisionStateDot, decisionStateLabel } from "./DecisionStateLabel";
import { Button } from "./ui/button";
import { CloseButton } from "./ui/close-button";
import { Pressable } from "./ui/pressable";
import { Skeleton } from "./ui/skeleton";
import { VALUES_AS_TYPED } from "../lib/values-as-typed";

export type DecisionCallPanelProps = {
	callId: string;
	/** Closes the panel. Left out where something else closes it, as its tab does for a decision filling the page. */
	onClose?: () => void;
	backToList?: boolean;
	position?: { index: number; count: number };
	/** Controls drawn before the close button, such as Keep open. */
	headerActions?: ReactNode;
	/** "page" lays out a decision that fills the page: a readable column, with what it rests on beside it when there is room. */
	layout?: "panel" | "page";
	/** Called a moment after this call's first answer is confirmed, once its receipt has been shown. */
	onAnswered?: () => void;
	onContinue?: () => void;
	navigationKey?: string;
	showProjectLink?: boolean;
	reviewFirstAnswer?: boolean;
	autoFocusHeading?: boolean;
	onHeadingFocused?: () => void;
};

/** A supporting link: web links open in the system browser; anything else stays text. */
function SafeLink({ url, children }: { url: string; children: ReactNode }) {
	if (!isWebLink(url)) return <span className="text-muted-foreground">{children}</span>;
	return (
		<a
			href={url}
			rel="noreferrer noopener"
			target="_blank"
			className="break-words text-markdown-link underline decoration-markdown-link/45 underline-offset-2 hover:text-markdown-link-hover"
			onClick={(event) => {
				event.preventDefault();
				void openLinkInSystemBrowser(url);
			}}
		>
			{children}
		</a>
	);
}

function useExactTime() {
	const { i18n } = useTranslation();
	const format = new Intl.DateTimeFormat(i18n.language, { dateStyle: "medium", timeStyle: "short" });
	return (iso: string) => {
		const at = new Date(iso);
		return Number.isNaN(at.getTime()) ? iso : format.format(at);
	};
}

/**
 * One call beside the board, in the shell's inspector position: where it
 * belongs, what was asked, and everything that has happened to it. Read-only
 * here; the actions arrive with the actionable panel.
 */
export function DecisionCallPanel({ callId, onClose, backToList, position, headerActions, layout = "panel", onAnswered, onContinue, navigationKey, showProjectLink = false, reviewFirstAnswer = false, autoFocusHeading = false, onHeadingFocused }: DecisionCallPanelProps) {
	const { t } = useTranslation();
	const detail = useDecisionDetail(callId);
	const hold = useDecisionAnswerHold(callId, detailView(callId));
	const lost = useLostDecisionActions(detail.data?.call);
	const queryClient = useQueryClient();
	const recheck = async () => {
		const reads = () => queryClient.getQueryState(decisionKeys.detail(callId))?.dataUpdateCount;
		const before = reads();
		await detail.refetch();
		return reads() !== before;
	};
	const onKeyDown = (event: KeyboardEvent) => {
		if (event.key !== "Escape" || event.defaultPrevented || !onClose) return;
		event.preventDefault();
		onClose();
	};

	let body: ReactNode;
	if (detail.data) {
		body = (
			<>
				{detail.isError && !(isBareNetworkError(detail.error) && (lost.kinds.size > 0 || (hold === "unconfirmed" && detail.data.call.id === callId && decisionAcceptsAnswer(detail.data.call)))) ? <RefreshError error={detail.error} onRetry={() => void detail.refetch()} /> : null}
				<DecisionCallDetail call={detail.data.call} history={detail.data.history} layout={layout} position={position} onRecheck={recheck} onAnswered={onAnswered} onContinue={onContinue} navigationKey={navigationKey} showProjectLink={showProjectLink} reviewFirstAnswer={reviewFirstAnswer} autoFocusHeading={autoFocusHeading} onHeadingFocused={onHeadingFocused} />
			</>
		);
	} else if (detail.data === null) {
		body = <p role="status" className="px-4 py-6 text-sm text-muted-foreground">{t("decisions.unavailableTitle")}</p>;
	} else if (detail.isError) {
		const requestId = apiErrorRequestId(detail.error instanceof Error ? detail.error.cause : undefined);
		body = (
			<div role="alert" className="flex flex-col items-start gap-2 px-4 py-6 text-sm">
				<span className="text-destructive">{detail.error instanceof Error ? detail.error.message : t("decisions.loadFailedOne")}</span>
				{requestId ? <span className="font-mono text-caption text-muted-foreground">{t("decisions.requestId", { id: requestId })}</span> : null}
				<Button size="sm" variant="secondary" onClick={() => void detail.refetch()}>{t("decisions.retry")}</Button>
			</div>
		);
	} else {
		body = (
			<div role="status" aria-label={t("decisions.loadingDecision")} className="space-y-2 px-4 py-4">
				<Skeleton className="h-3 w-40" />
				<Skeleton className="h-5 w-64" />
				<Skeleton className="h-16 w-full" />
			</div>
		);
	}

	return (
		<aside
			aria-label={t("decisions.panelLabel")}
			aria-busy={detail.isFetching && Boolean(detail.data)}
			className="flex h-full min-w-0 flex-col bg-background"
			onKeyDown={onKeyDown}
		>
			{/* A kept tab is closed from its tab, so filling the page it needs no header; a call opened from the Needs you list closes here. */}
			{layout === "page" && !onClose ? null : (
				<div className="flex h-9 shrink-0 items-center justify-end gap-2 border-b border-border px-2">
					{backToList && onClose ? (
						<Button size="sm" variant="quiet" className="mr-auto" onClick={onClose}>
							<ArrowLeft aria-hidden="true" className="size-icon-sm" />
							{t("decisions.list.back")}
						</Button>
					) : null}
					{detail.isFetching && detail.data ? (
						<span role="status" className="mr-auto pl-2 text-caption text-passive">{t("decisions.updating")}</span>
					) : null}
					{headerActions}
					{onClose && !backToList ? <CloseButton aria-label={t("decisions.close")} size="icon-sm" onClick={onClose} /> : null}
				</div>
			)}
			<div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
				{/*
				  One wrapper in both layouts, so the call below keeps its place in the
				  tree: switching between beside the board and filling the page must
				  not rebuild it and lose what was typed. Filling the page, its tab
				  closes it, and the call lays itself out for the width it has.
				*/}
				<div className={layout === "page" ? "w-full py-2" : undefined}>
					{layout === "page" && detail.isFetching && detail.data ? <p role="status" className="mx-auto max-w-3xl px-4 pt-1 text-caption text-passive">{t("decisions.updating")}</p> : null}
					{body}
				</div>
			</div>
		</aside>
	);
}

/** A failed refresh over a call still on screen: the call stays, with a retry. */
function RefreshError({ error, onRetry }: { error: unknown; onRetry: () => void }) {
	const { t } = useTranslation();
	const requestId = apiErrorRequestId(error instanceof Error ? error.cause : undefined);
	return (
		<div role="alert" className="mx-4 mt-3 flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
			<span className="text-destructive">{error instanceof Error ? error.message : t("decisions.loadFailedOne")}</span>
			{requestId ? <span className="font-mono text-caption text-muted-foreground">{t("decisions.requestId", { id: requestId })}</span> : null}
			<Button size="sm" variant="secondary" onClick={onRetry}>{t("decisions.retry")}</Button>
		</div>
	);
}

const NO_WORKSPACES: DecisionWorkspaceSource["workspaces"] = [];

/** A machine's name as this computer knows it; the id only when nothing names it. */
function machineNamer(call: DecisionCall, sync: DecisionSyncStatus | undefined): (hostId: string) => string {
	return (hostId) => {
		if (hostId === call.hostId) return call.machineLabel || hostId;
		if (sync && hostId === sync.hostId) return sync.machineLabel || hostId;
		return originFreshness(hostId, sync, new Date()).machine;
	};
}

/** True when another machine this computer knows carries the same name as the call's. */
function machineNameCollides(call: DecisionCall, sync: DecisionSyncStatus | undefined, machineName: (hostId: string) => string): boolean {
	const name = machineName(call.hostId);
	if (!sync || !call.hostId || name === call.hostId) return false;
	return [sync.hostId, ...sync.peers.map((peer) => peer.hostId), ...sync.origins.map((origin) => origin.hostId)]
		.some((hostId) => hostId !== call.hostId && machineName(hostId) === name);
}

/** The states in which an answer can still have to travel. */
const DECISION_OPEN_STATES = new Set<string>(["needs_you", "in_progress", "decided"]);

/** A context longer than this, or written in paragraphs, starts cut to its first lines so the choices stay in view. */
const LONG_CONTEXT = 280;
const TITLE_WAIT_MS = 1000;

function ResultEvidence({ projectId, sessionId, path }: { projectId: string; sessionId: string; path: string }) {
	const { t } = useTranslation();
	const open = useSessionLinkNavigation(LOCAL_HOST);
	const href = `ao://sessions/${encodeURIComponent(projectId)}/${encodeURIComponent(sessionId)}/artifacts/${path.split("/").map(encodeURIComponent).join("/")}`;
	return <Button type="button" size="sm" variant="secondary" className="ml-auto" onClick={() => open(href)}>{t("verification.viewEvidence")}</Button>;
}

function ResultRows({ call, machine, currentId }: { call: DecisionCall; machine: DecisionMachine; currentId: string }) {
	const { t } = useTranslation();
	const result = call.result!;
	const target = decisionSessionTarget(machine, result.sessionId);
	const evidenceAvailable = target.kind === "open" && target.host === LOCAL_HOST && Boolean(result.evidence);
	const commits = (repositories: typeof result.repositories) => !repositories?.length ? t("activity.unknown") : repositories.map((repo) => (
		<span className="flex min-w-0 items-start gap-1" key={repo.name}>
			{repositories.length > 1 ? <span className="min-w-0 wrap-anywhere">{repo.name === "__root__" ? t("settings.cloudProject.mainRepository") : repo.name}{" "}</span> : null}
			<code className="shrink-0 font-mono">{/^[0-9a-f]{40,64}$/i.test(repo.commit) ? repo.commit.slice(0, 7) : repo.commit}</code>
		</span>
	));
	return <div className="flex flex-col gap-2 rounded-lg border border-border bg-card p-3 text-control">
		<div className="grid grid-cols-3 gap-2"><span className="text-muted-foreground">{t("decisions.detailSession")}</span><span className="col-span-2 min-w-0 wrap-anywhere">{sessionNameAndId(result.sessionName, result.sessionId)}</span></div>
		<div className="grid grid-cols-3 gap-2"><span className="text-muted-foreground">{t("decisions.result.reviewedHead")}</span><span className="col-span-2 min-w-0">{commits(result.repositories)}</span></div>
		{result.freshness !== "current" ? <div id={currentId} className="grid grid-cols-3 gap-2"><span className="text-muted-foreground">{t("decisions.result.current")}</span><span className="col-span-2 flex min-w-0 items-start gap-1"><TriangleAlert aria-hidden="true" className="size-icon-sm shrink-0 text-caution" /><span className="min-w-0">{commits(result.currentRepositories)}</span></span></div> : null}
		{result.verificationState === "passed" ? <><div className="grid grid-cols-3 gap-2"><span className="self-center text-muted-foreground">{t("decisions.result.verification")}</span><span className="col-span-2 flex flex-wrap items-center gap-2"><ShieldCheck aria-hidden="true" className="size-icon-sm text-success" /><span>{t("verification.verified")}</span>{evidenceAvailable && target.kind === "open" && result.evidence ? <ResultEvidence projectId={target.projectId} sessionId={result.sessionId} path={result.evidence} /> : <Button type="button" size="sm" variant="secondary" className="ml-auto" disabled>{t("verification.viewEvidence")}</Button>}</span></div>{!evidenceAvailable ? <span className="text-xs text-muted-foreground">{t("decisions.result.artifactUnavailable")}</span> : null}</> : null}
	</div>;
}

/** The context, cut to three lines when long. Details appears only while lines are really hidden at this width. */
function DecisionContext({ callId, text, parts, machine, open, onOpenChange, waitOver, onWaitOver }: { callId: string; text: string; parts: readonly DecisionTextPart[]; machine: DecisionMachine; open: boolean; onOpenChange: (open: boolean) => void; waitOver: boolean; onWaitOver: (callId: string) => void }) {
	const { t } = useTranslation();
	const id = useId();
	const body = useRef<HTMLDivElement>(null);
	const [cut, setCut] = useState(false);
	const long = text.length > LONG_CONTEXT || text.trim().includes("\n\n");
	// A raw address is longer than its title, so lines are not measured until the titles are in, for at most a second.
	const loading = useLinkedTitlesLoading(parts);
	const waiting = !waitOver && loading && !open;
	useEffect(() => {
		if (waitOver || !loading) return;
		if (open) {
			onWaitOver(callId);
			return;
		}
		const timer = setTimeout(() => onWaitOver(callId), TITLE_WAIT_MS);
		return () => clearTimeout(timer);
	}, [callId, waitOver, loading, open, onWaitOver]);
	useLayoutEffect(() => {
		const element = body.current;
		if (!element || !long || waiting) return;
		const measure = () => {
			// Measured as if closed, so an open context also notices when it would fit.
			element.classList.add("line-clamp-3");
			setCut(element.scrollHeight > element.clientHeight + 1);
			element.classList.toggle("line-clamp-3", !open);
		};
		measure();
		const resized = new ResizeObserver(measure);
		resized.observe(element);
		// A linked title that loads late can add a line without changing the size of the cut box.
		const rewritten = new MutationObserver(measure);
		rewritten.observe(element, { childList: true, characterData: true, subtree: true });
		return () => {
			resized.disconnect();
			rewritten.disconnect();
		};
	}, [text, long, open, waiting]);
	return (
		<div className="flex flex-col items-start gap-1">
			<div ref={body} id={id} className={cn("w-full min-w-0", long && !open && "line-clamp-3")}>
				<DecisionText parts={parts} machine={machine} className="text-sm leading-relaxed text-foreground" />
			</div>
			{long && cut ? (
				<Button type="button" size="sm" variant="quiet" aria-expanded={open} aria-controls={id} onClick={() => onOpenChange(!open)}>
					{t("decisions.details")}
					<ChevronDown aria-hidden="true" className={cn("size-icon-sm transition-transform duration-(--duration-fast) motion-reduce:transition-none", open && "rotate-180")} />
				</Button>
			) : null}
		</div>
	);
}

type DetailProps = Pick<DecisionCallPanelProps, "position" | "onAnswered" | "onContinue" | "navigationKey" | "showProjectLink" | "reviewFirstAnswer" | "autoFocusHeading" | "onHeadingFocused"> & {
	call: DecisionCall;
	history: DecisionHistoryEntry[];
	layout: "panel" | "page";
	onRecheck: () => Promise<boolean>;
};

/**
 * The call itself: the question, its context and its answer, then a closed
 * history. Where it came from and what it rests on sit in a column beside it
 * when the view is wide, and behind one line under the question when it is
 * narrow. Both layouts are the same elements in the same order, so moving
 * between them never rebuilds the answer form and loses what was typed.
 */
function DecisionCallDetail({ call, history, layout, position, onRecheck, onAnswered, onContinue, navigationKey, showProjectLink = false, reviewFirstAnswer = false, autoFocusHeading = false, onHeadingFocused }: DetailProps) {
	const { t, i18n } = useTranslation();
	const headingRef = useRef<HTMLHeadingElement>(null);
	useEffect(() => {
		if (!autoFocusHeading) return;
		headingRef.current?.focus();
		onHeadingFocused?.();
	}, [autoFocusHeading, onHeadingFocused]);
	const historyId = useId();
	const currentResultId = useId();
	const [historyOpen, setHistoryOpen] = useState(false);
	const [detailsOpen, setDetailsOpen] = useState(false);
	// Held here because the review takes the context off the page and Back brings it back.
	const [openContext, setOpenContext] = useState<string>();
	// Held here too, so Back does not start the wait for linked titles again.
	const [waitedContext, setWaitedContext] = useState<string>();
	const exactTime = useExactTime();
	const sync = useQuery({ queryKey: decisionSyncKey(), queryFn: ({ signal }) => fetchDecisionSyncStatus(signal) });
	const syncStatus = Array.isArray(sync.data?.peers) ? sync.data : undefined;
	const servingHostId = useDecisionBoard().data?.servingHostId;
	const machineName = machineNamer(call, syncStatus);
	const syncMachine = syncStatus?.hostId && call.hostId && call.hostId !== syncStatus.hostId && DECISION_OPEN_STATES.has(call.state)
		? originFreshness(call.hostId, syncStatus, new Date()).machine
		: undefined;
	const machine = useDecisionMachine(call);
	const recipient = decisionSessionTarget(machine, call.ownerSessionId);
	const workspaces = machine.kind === "ready" ? machine.workspaces : NO_WORKSPACES;
	const machineHost = machine.kind === "ready" ? machine.host : undefined;
	const affectedSessions = useMemo(() => machineHost ? affectedDecisionSessions({ kind: "ready", host: machineHost, workspaces }, call.ownerSessionId) : undefined, [machineHost, workspaces, call.ownerSessionId]);
	const textContext = useMemo(() => ({
		workspaces,
		projectId: call.projectId,
		ownerSessionId: call.ownerSessionId,
		pullRequestUrls: [...call.links.map((link) => link.url), ...(call.outcomeLink ? [call.outcomeLink] : [])],
	}), [workspaces, call.projectId, call.ownerSessionId, call.links, call.outcomeLink]);
	const contextParts = useMemo(() => decisionTextParts(call.context, textContext), [call.context, textContext]);
	const outcomeParts = useMemo(() => (call.outcome ? decisionTextParts(call.outcome, textContext) : []), [call.outcome, textContext]);
	const material = useMemo(() => {
		// The reference often names the call's main file; only a file it names counts.
		const referenceFiles = call.reference ? decisionTextParts(call.reference, textContext).filter((part) => part.kind === "artifact") : [];
		return decisionMaterial(call, [...contextParts, ...outcomeParts, ...referenceFiles]);
	}, [call, contextParts, outcomeParts, textContext]);
	const later = useLaterDecisions(call);
	const recommended = call.options.find((option) => option.recommended);
	// The recommendation leads only while the question is open; once answered, the pick does.
	const awaitsAnswer = call.state === "needs_you" || call.state === "dismissed";
	const reviewsChoice = reviewFirstAnswer && call.state === "needs_you" && (!call.standingEntryId || call.delivery === "outdated");
	const owner = findDecisionSession(machine, call.ownerSessionId)?.session;
	const recipientEnded = recipient.kind === "missing" || (recipient.kind === "open" && (recipient.terminated || owner?.status === "exited" || owner?.activity?.state === "exited"));
	const savedDelivery = reviewFirstAnswer && decisionAnswerStands(call)
		? savedDeliveryText(call, { sync: syncStatus, servingHostId: servingHostId ?? syncStatus?.hostId, machine: machineName(call.hostId), recipientAlive: decisionSessionAlive(machine, call.ownerSessionId), locale: i18n.language }, t)
		: undefined;
	const stoppedOwner = call.state === "in_progress" && !call.retired && !call.outcome && call.delivery === "pending"
		&& savedDelivery !== undefined && recipient.kind === "open" && recipient.host === LOCAL_HOST && !recipient.terminated
		&& (owner?.status === "exited" || owner?.activity?.state === "exited");
	const showsSaved = savedDelivery !== undefined;
	const continueHadFocus = useRef(false);
	const savedHadFocus = useRef<string | undefined>(undefined);
	useLayoutEffect(() => { continueHadFocus.current = false; });
	useLayoutEffect(() => { savedHadFocus.current = undefined; });
	const onward = onContinue ? { open: onContinue, hadFocus: continueHadFocus } : undefined;
	const contextWithChoices = reviewsChoice || showsSaved;
	const affected = call.state === "needs_you" && !call.standingEntryId ? affectedSessions : undefined;
	const impacted = affected?.some((session) => session.id !== call.ownerSessionId) ? affected : undefined;
	const context = call.context || impacted || call.result || call.delivery === "outdated" ? (
		<div className="relative flex flex-col gap-3">
			{call.context ? <DecisionContext key={call.id} callId={call.id} waitOver={waitedContext === call.id} onWaitOver={setWaitedContext} text={call.context} parts={contextParts} machine={machine} open={openContext === call.id} onOpenChange={(open) => setOpenContext(open ? call.id : undefined)} /> : null}
			{call.delivery === "outdated" ? <p className="border-l-2 border-border pl-3 text-control text-muted-foreground">{t("decisions.result.answered", { choice: call.chosenLabel || call.options[(call.option ?? 0) - 1]?.label || "" })}</p> : null}
			{call.result ? <ResultRows call={call} machine={machine} currentId={currentResultId} /> : null}
			{impacted ? <p className={cn("text-xs whitespace-nowrap text-muted-foreground", call.context && "absolute top-full")}>{t("decisions.sessionsAffected", { count: impacted.length })}</p> : null}
		</div>
	) : null;
	const page = layout === "page";
	const stateShown = showsSaved ? call.state === "done" : !position || call.state !== "needs_you";
	return (
		<div data-decision-detail="" className="@container/decision">
			<div className={cn(
				"mx-auto grid w-full grid-cols-1 gap-x-6 gap-y-4 px-4 py-4",
				// oxlint-disable-next-line shadcn/no-arbitrary-values -- The question takes the room left beside a fluid details column and the history the height left under the answer; Tab follows the question's column first, which Tailwind has no utility for.
				"decision-wide:grid-cols-[minmax(0,1fr)_clamp(13.75rem,28%,16.75rem)] decision-wide:grid-rows-[auto_auto_1fr] decision-wide:[reading-flow:grid-columns]",
				page && "max-w-3xl decision-wide:max-w-272",
			)}>
				<header className="flex min-w-0 flex-col gap-1.5 decision-wide:col-start-1 decision-wide:row-start-1">
					{call.delivery === "outdated" && call.resultOutdatedReason ? <p className="flex items-start gap-1.5 text-control"><TriangleAlert aria-hidden="true" className="size-icon-sm shrink-0 text-caution" />{t(`decisions.result.${call.resultOutdatedReason}`)}</p> : null}
					<div className="flex items-baseline justify-between gap-3">
						<h2 ref={headingRef} tabIndex={-1} className="min-w-0 break-words text-heading-sm font-semibold leading-snug text-foreground decision-wide:text-heading">{call.title}</h2>
						{position ? (
							<span className="shrink-0 text-control text-muted-foreground tabular-nums">
								<span aria-hidden="true">{position.index}/{position.count}</span>
								<span className="sr-only">{t("decisions.overlay.position", position)}</span>
							</span>
						) : null}
					</div>
					{stateShown || call.retired ? (
						<div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-xs">
							{stateShown ? (
								<span className="inline-flex items-center gap-1.5 font-medium text-foreground">
									<DecisionStateDot state={call.state} />
									{decisionStateLabel(call.state, t)}
								</span>
							) : null}
							{call.retired ? <span className="text-muted-foreground">{t("decisions.history.retired")}</span> : null}
						</div>
					) : null}
					{call.changedAfterClose ? (
						<p className="flex items-center gap-1.5 text-xs text-status-in-review-text">
							<TriangleAlert aria-hidden="true" className="size-icon-sm shrink-0 text-status-in-review" />
							{t("decisions.changedAfterClose")}
						</p>
					) : null}
				</header>
				<DecisionRequestDetails
					call={call}
					machine={machine}
					machineLabel={machineName(call.hostId)}
					machineIdShown={machineNameCollides(call, syncStatus, machineName)}
					syncMachine={syncMachine}
					raisedAtExact={exactTime(call.raisedAt)}
					showProjectLink={showProjectLink}
					open={detailsOpen}
					onOpenChange={setDetailsOpen}
					className="decision-wide:col-start-2 decision-wide:row-span-3 decision-wide:row-start-1"
				>
					<DecisionSupportingMaterial material={material} later={later} host={decisionMachineHost(machine)} ownerSessionId={call.ownerSessionId} />
					{impacted ? (
						<ul className="flex min-w-0 flex-col gap-2 border-t border-border pt-3 text-control">
							{impacted.map((session) => (
								<li key={session.id} className="min-w-0 wrap-anywhere">
									<p>{sessionNameAndId(session.title, session.id)}</p>
									{session.id !== call.ownerSessionId && session.waitingOn?.note ? <p className="text-xs text-muted-foreground">{session.waitingOn.note}</p> : null}
								</li>
							))}
						</ul>
					) : null}
				</DecisionRequestDetails>
				<div className="@container/decision-answer flex min-w-0 flex-col gap-4 decision-wide:col-start-1 decision-wide:row-start-2">
					{contextWithChoices ? null : context}
					{call.decided ? <DecidedDetails call={call} exactTime={exactTime} /> : null}
					{recommended && awaitsAnswer && !reviewsChoice ? (
						<p data-decision-recommended="" className="text-sm leading-snug">
							<span className="block text-caption text-muted-foreground">{t("decisionInbox.recommended")}</span>
							<span className="font-medium text-foreground">{recommended.label}</span>
							{/* Only a reason the call carries in its own field; none is guessed from the context. */}
							{call.recommendWhy ? <span className="mt-0.5 block text-muted-foreground">{call.recommendWhy}</span> : null}
						</p>
					) : null}
					{showsSaved && call.state === "done" ? (
						<div className="flex flex-col gap-3">
							<DecisionSavedCard call={call} delivery={savedDelivery} hadFocus={savedHadFocus} />
							{onward ? <div className="flex"><DecisionContinueButton onward={onward} /></div> : null}
						</div>
					) : null}
					{showsSaved && call.state === "done" && call.context ? <DecisionContext key={call.id} callId={call.id} waitOver={waitedContext === call.id} onWaitOver={setWaitedContext} text={call.context} parts={contextParts} machine={machine} open={openContext === call.id} onOpenChange={(open) => setOpenContext(open ? call.id : undefined)} /> : null}
					{showsSaved || decisionAcceptsAnswer(call) || call.options.length === 0 ? null : (
						<DecisionOptionGrid options={call.options} chosen={decisionPickedOptions(call)} recommendWhy={call.recommendWhy} />
					)}
					{call.note && !showsSaved && !decisionAcceptsAnswer(call) ? <p className="whitespace-pre-wrap break-words border-l-2 border-border pl-3 text-sm text-muted-foreground">{call.note}</p> : null}
					{call.outcome ? (
						<section aria-label={t("decisions.outcome")} className="flex flex-col gap-1 text-sm">
							{call.decided ? null : <h3 className="text-caption font-medium text-muted-foreground">{t("decisions.outcome")}</h3>}
							{/* The system's close after the session ended is not an outcome, so it is not drawn as one. */}
							{call.outcomeReason === "session_ended"
								? <p className="text-muted-foreground">{t("decisions.closedBySessionEnd")}</p>
								: <DecisionText parts={outcomeParts} machine={machine} className="font-medium text-foreground" />}
							{call.outcomeLink ? <SafeLink url={call.outcomeLink}>{call.outcomeLink}</SafeLink> : null}
						</section>
					) : null}
					<DecisionCallActions call={call} onRecheck={onRecheck} onAnswered={onAnswered} onward={onward} navigationKey={navigationKey} reviewFirstAnswer={reviewFirstAnswer} intro={contextWithChoices ? context : null} machineLabel={machineName(call.hostId)} detailsOpen={detailsOpen} recipientEnded={recipientEnded} recipientUnverified={recipient.kind === "checking" || recipient.kind === "offline" || recipient.kind === "error"} savedDelivery={savedDelivery} savedHadFocus={savedHadFocus} stoppedOwner={stoppedOwner} resultCurrentId={currentResultId} onFocusQuestion={() => headingRef.current?.focus()} />
				</div>
				<section className="flex min-w-0 flex-col gap-2 border-t border-border pt-2 decision-wide:col-start-1 decision-wide:row-start-3">
					<h3>
						<Pressable
							className="flex h-control-form w-full items-center justify-between gap-2 rounded-(--radius-control) text-left text-control font-medium text-foreground focus-visible:outline-2 focus-visible:outline-ring"
							aria-expanded={historyOpen}
							aria-controls={historyOpen ? historyId : undefined}
							onClick={() => setHistoryOpen((value) => !value)}
						>
							{t("decisions.history")}
							<ChevronDown aria-hidden="true" className={cn("size-icon-sm shrink-0 text-muted-foreground transition-transform duration-(--duration-fast) motion-reduce:transition-none", historyOpen && "rotate-180")} />
						</Pressable>
					</h3>
					{historyOpen ? (
						<ol id={historyId} aria-label={t("decisions.history")} data-history-style={page ? "timeline" : "list"} className={cn("flex flex-col", page ? "ml-1 gap-3 border-l border-border-strong pl-4" : "gap-2.5")}>
							{history.filter((item) => item.kind !== "stream_changed").map((item) => (
								<li
									key={item.id}
									// oxlint-disable-next-line shadcn/no-arbitrary-values -- The history dot uses a fixed 20.5px offset to sit over the one-pixel timeline rail at the original inset.
									className={cn("text-caption", page && "relative before:absolute before:top-1.5 before:-left-[20.5px] before:size-1.75 before:rounded-full before:border before:border-muted-foreground before:bg-background")}
								>
									<p data-slot="history-what" className="text-sm text-foreground"><HistoryWhat item={item} call={call} machine={machine} /></p>
									{item.note ? <p className="whitespace-pre-wrap break-words text-muted-foreground">{item.note}</p> : null}
									{item.kind === "outcome" && item.link ? <SafeLink url={item.link}>{item.link}</SafeLink> : null}
									<p className="flex flex-wrap items-center gap-x-1 gap-y-0.5 text-muted-foreground">
										<HistoryWho item={item} call={call} machine={machine} machineName={machineName} />
										<span aria-hidden="true">·</span>
										<time dateTime={item.writtenAt}>{exactTime(item.writtenAt)}</time>
									</p>
								</li>
							))}
						</ol>
					) : null}
				</section>
			</div>
		</div>
	);
}

/**
 * What a decision made for the person carries: how to undo and check it,
 * whether the session confirmed it acted, and why it was outside policy.
 */
function DecidedDetails({ call, exactTime }: { call: DecisionCall; exactTime: (iso: string) => string }) {
	const { t } = useTranslation();
	const decided = call.decided!;
	const outsidePolicy = decided.outsidePolicy === "autonomy_not_on"
		? t("decisions.outsidePolicy.autonomyNotOn")
		: decided.outsidePolicy === "kind_reserved"
			? t("decisions.outsidePolicy.kindReserved")
			: undefined;
	return (
		<section className="flex flex-col gap-2 text-sm">
			{outsidePolicy ? (
				<p className="flex items-start gap-1.5 text-caption text-status-in-review-text">
					<ShieldAlert aria-hidden="true" className="mt-px size-icon-sm shrink-0 text-status-in-review" />
					{outsidePolicy}
				</p>
			) : null}
			<dl className="flex flex-col gap-2">
				<div>
					<dt className="text-caption text-muted-foreground">{t("decisions.undoLabel")}</dt>
					<dd className="whitespace-pre-wrap break-words text-foreground">{decided.undo}</dd>
				</div>
				{decided.verify ? (
					<div>
						<dt className="text-caption text-muted-foreground">{t("decisions.verifyLabel")}</dt>
						<dd className="whitespace-pre-wrap break-words text-foreground">{decided.verify}</dd>
					</div>
				) : null}
			</dl>
			<p className="text-caption text-muted-foreground">
				{decided.carriedOut
					? <span title={decided.carriedOutAt ? exactTime(decided.carriedOutAt) : undefined}>{t("decisions.carriedOutAt", { time: decided.carriedOutAt ? formatTimeCompact(decided.carriedOutAt) : "" }).trim()}</span>
					: t("decisions.notCarriedOutYet")}
			</p>
		</section>
	);
}


/** What one history entry recorded, in the page's words. Reduction stays in the daemon. */
function HistoryWhat({ item, call, machine }: { item: DecisionHistoryEntry; call: DecisionCall; machine: DecisionMachine }): ReactNode {
	const { t } = useTranslation();
	switch (item.kind) {
		case "raised": return item.authorKind === "session" && item.authorSession
			? t("decisions.history.raisedBy", { session: shortSessionName(item.hostId === call.hostId && item.authorSession === call.ownerSessionId ? call.ownerSessionName || item.authorSession : item.authorSession) })
			: t("decisions.history.raised");
		case "answered": {
			const named = (position: number) => call.options[position - 1]?.label ?? String(position);
			const choice = item.choice === "other"
				? t("decisions.somethingElse")
				: item.options ? item.options.map(named).join("; ") : call.options[(item.option ?? 0) - 1]?.label ?? String(item.option ?? "");
			return t("decisions.history.answered", { choice });
		}
		case "dismissed": return t("decisions.history.dismissed");
		case "delivered": {
			if (item.status === "no_session") return t("decisions.noSession");
			const session = shortSessionName(item.sessionName || item.sessionId || "");
			if (!item.sessionId) return t(item.fallback ? "decisions.sentToFallback" : "decisions.sentTo", { session });
			return (
				<Trans
					{...VALUES_AS_TYPED}
					t={t}
					i18nKey={item.fallback ? "decisions.history.sentToFallback" : "decisions.history.sentTo"}
					values={{ session }}
					components={{ session: <DecisionSessionChip machine={machine} sessionId={item.sessionId} /> }}
				/>
			);
		}
		case "outcome": return item.reason === "session_ended" ? t("decisions.closedBySessionEnd") : t("decisions.history.outcome", { text: item.text ?? "" });
		case "withdrawn": return t("decisions.history.withdrawn");
		case "retired": return t(item.retired ? "decisions.history.retired" : "decisions.history.unretired");
		case "decided": return t("decisions.history.decided", { text: item.text ?? call.title });
		case "overruled": return t("decisions.history.overruled");
		case "carried_out": return t("decisions.history.carriedOut");
		default: return t("decisions.history.unknown", { kind: item.kind });
	}
}

/** Who wrote an entry and on which machine; a session is a link to it. */
function HistoryWho({ item, call, machine, machineName }: { item: DecisionHistoryEntry; call: DecisionCall; machine: DecisionMachine; machineName: (hostId: string) => string }) {
	const { t } = useTranslation();
	const where = machineName(item.hostId);
	if (item.authorKind === "person") {
		const surface = item.authorSurface === "desktop" || item.authorSurface === "cli" || item.authorSurface === "mobile"
			? t(`decisions.surface.${item.authorSurface}`)
			: item.authorSurface;
		return <span>{[t("decisions.author.person"), surface, where].filter(Boolean).join(" · ")}</span>;
	}
	if (item.authorKind === "session" && item.authorSession) {
		if (item.kind === "raised") return <span>{[item.authorSession, where].filter(Boolean).join(" · ")}</span>;
		const name = item.authorSession === call.ownerSessionId ? call.ownerSessionName || call.ownerSessionId : item.authorSession;
		return (
			<>
				<DecisionSessionChip machine={machine} sessionId={item.authorSession}>{shortSessionName(name)}</DecisionSessionChip>
				<span aria-hidden="true">·</span>
				<span>{where}</span>
			</>
		);
	}
	return <span>{[t("decisions.author.system"), where].filter(Boolean).join(" · ")}</span>;
}
