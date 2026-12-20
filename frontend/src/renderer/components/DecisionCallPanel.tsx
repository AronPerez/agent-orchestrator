import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useEffect, useMemo, useRef, type KeyboardEvent, type ReactNode } from "react";
import { Trans, useTranslation } from "react-i18next";
import type { TFunction } from "i18next";
import { ArrowLeft, ShieldAlert, TriangleAlert } from "@/components/app-icons";
import { useDecisionDetail } from "../hooks/useDecisionInbox";
import { useDecisionMachine } from "../hooks/useDecisionSessionTarget";
import { apiErrorRequestId } from "../lib/api-client";
import type { DecisionCall, DecisionHistoryEntry } from "../lib/decision-inbox";
import { useDecisionLeave } from "../lib/decision-leave";
import { decisionMaterial, decisionTextParts } from "../lib/decision-references";
import { decisionSessionChain, decisionSessionTarget, findDecisionSession, type DecisionMachine, type DecisionSessionTarget, type DecisionWorkspaceSource } from "../lib/decision-session-target";
import { decisionSyncKey, fetchDecisionSyncStatus, originFreshness, type DecisionSyncStatus } from "../lib/decision-sync";
import { isWebLink, openLinkInSystemBrowser } from "../lib/external-link-policy";
import { formatTimeCompact } from "../lib/format-time";
import { projectNavigateTarget } from "../lib/navigate-to-session";
import { getSessionStatusView } from "../lib/session-presentation";
import { cn } from "../lib/utils";
import { CLOUD_STANDALONE_WORKSPACE_ID, STANDALONE_WORKSPACE_ID, toSessionStatus } from "../types/workspace";
import { DecisionCallActions, decisionAcceptsAnswer } from "./DecisionCallActions";
import { DecisionOptionGrid } from "./DecisionOptionGrid";
import { decisionMachineHost, DecisionSessionChip, DecisionText, shortSessionName } from "./DecisionReference";
import { DecisionSupportingMaterial, hasDecisionMaterial, useLaterDecisions } from "./DecisionSupportingMaterial";
import { DecisionStateDot, decisionStateLabel } from "./DecisionStateLabel";
import { Button } from "./ui/button";
import { CloseButton } from "./ui/close-button";
import { Skeleton } from "./ui/skeleton";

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
export function DecisionCallPanel({ callId, onClose, backToList, position, headerActions, layout = "panel", onAnswered, navigationKey, showProjectLink = false, reviewFirstAnswer = false, autoFocusHeading = false, onHeadingFocused }: DecisionCallPanelProps) {
	const { t } = useTranslation();
	const detail = useDecisionDetail(callId);
	const onKeyDown = (event: KeyboardEvent) => {
		if (event.key !== "Escape" || event.defaultPrevented || !onClose) return;
		event.preventDefault();
		onClose();
	};

	let body: ReactNode;
	if (detail.data) {
		body = (
			<>
				{detail.isError ? <RefreshError error={detail.error} onRetry={() => void detail.refetch()} /> : null}
				<DecisionCallDetail call={detail.data.call} history={detail.data.history} layout={layout} position={position} onRecheck={() => void detail.refetch()} onAnswered={onAnswered} navigationKey={navigationKey} showProjectLink={showProjectLink} reviewFirstAnswer={reviewFirstAnswer} autoFocusHeading={autoFocusHeading} onHeadingFocused={onHeadingFocused} />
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

/** States in which an answer or overrule still has to reach the owning machine. */
const DECISION_OPEN_STATES = new Set<string>(["needs_you", "in_progress", "decided"]);
const NO_WORKSPACES: DecisionWorkspaceSource["workspaces"] = [];

/** A machine's name as this computer knows it; the id only when nothing names it. */
function machineNamer(call: DecisionCall, sync: DecisionSyncStatus | undefined): (hostId: string) => string {
	return (hostId) => {
		if (hostId === call.hostId) return call.machineLabel || hostId;
		if (sync && hostId === sync.hostId) return sync.machineLabel || hostId;
		return originFreshness(hostId, sync, new Date()).machine;
	};
}

type DetailProps = Pick<DecisionCallPanelProps, "position" | "onAnswered" | "navigationKey" | "showProjectLink" | "reviewFirstAnswer" | "autoFocusHeading" | "onHeadingFocused"> & {
	call: DecisionCall;
	history: DecisionHistoryEntry[];
	layout: "panel" | "page";
	onRecheck: () => void;
};

/**
 * The call itself. Beside the board it is one column: the question and its
 * answer, then what it rests on, then its history. Filling the page, what it
 * rests on moves to a column of its own when there is room, and the history
 * becomes a timeline. Both are the same elements in the same order, so moving
 * between them never rebuilds the answer form and loses what was typed.
 */
function DecisionCallDetail({ call, history, layout, position, onRecheck, onAnswered, navigationKey, showProjectLink = false, reviewFirstAnswer = false, autoFocusHeading = false, onHeadingFocused }: DetailProps) {
	const { t } = useTranslation();
	const headingRef = useRef<HTMLHeadingElement>(null);
	useEffect(() => {
		if (!autoFocusHeading) return;
		headingRef.current?.focus();
		onHeadingFocused?.();
	}, [autoFocusHeading, onHeadingFocused]);
	const exactTime = useExactTime();
	const sync = useQuery({ queryKey: decisionSyncKey(), queryFn: ({ signal }) => fetchDecisionSyncStatus(signal) });
	const syncStatus = Array.isArray(sync.data?.peers) ? sync.data : undefined;
	const servingHostId = syncStatus?.hostId;
	const remoteMachine = servingHostId && call.hostId && call.hostId !== servingHostId && DECISION_OPEN_STATES.has(call.state)
		? originFreshness(call.hostId, syncStatus, new Date()).machine
		: undefined;
	const machineName = machineNamer(call, syncStatus);
	const machine = useDecisionMachine(call);
	const recipient = decisionSessionTarget(machine, call.ownerSessionId);
	const workspaces = machine.kind === "ready" ? machine.workspaces : NO_WORKSPACES;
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
	const reviewsChoice = reviewFirstAnswer && call.state === "needs_you" && !call.standingEntryId;
	const details = call.context ? <DecisionText parts={contextParts} machine={machine} className="text-sm leading-relaxed text-foreground" /> : null;
	const page = layout === "page";
	const wide = page && (hasDecisionMaterial(material) || later.length > 0);
	return (
		<div className="@container/decision">
			<div className={cn(
				"mx-auto grid w-full grid-cols-1 items-start gap-4 px-4 py-3",
				page && "max-w-3xl",
				// oxlint-disable-next-line shadcn/no-arbitrary-values -- The wide reader keeps an 18rem material rail beside the question and history with an automatic first row and a flexible second row.
				wide && "@4xl/decision:max-w-272 @4xl/decision:grid-cols-[minmax(0,1fr)_18rem] @4xl/decision:grid-rows-[auto_1fr] @4xl/decision:gap-x-8",
			)}>
				<div className={cn("flex min-w-0 flex-col gap-4", wide && "@4xl/decision:col-start-1 @4xl/decision:row-start-1")}>
					<header className="flex flex-col gap-1">
						<p className="flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 text-caption text-muted-foreground">
							<span className="truncate">{call.projectName || call.projectId}</span>
							{call.streamSessionId ? (
								<>
									<span aria-hidden="true">·</span>
									<DecisionSessionChip machine={machine} sessionId={call.streamSessionId}>{shortSessionName(call.streamName || call.streamSessionId)}</DecisionSessionChip>
								</>
							) : null}
						</p>
						<div className="mt-1 flex items-baseline justify-between gap-3">
							<h2 ref={headingRef} tabIndex={-1} className="min-w-0 break-words text-subtitle font-semibold leading-snug text-foreground">{call.title}</h2>
							{position ? (
								<span className="shrink-0 text-xs text-muted-foreground tabular-nums">
									<span aria-hidden="true">{position.index}/{position.count}</span>
									<span className="sr-only">{t("decisions.overlay.position", position)}</span>
								</span>
							) : null}
						</div>
						{remoteMachine ? (
							<p className="text-caption text-muted-foreground" data-decision-origin-line="">{t("decisions.panel.onMachine", { machine: remoteMachine })}</p>
						) : null}
						<div className="flex flex-wrap items-center gap-x-2 gap-y-1 text-caption">
							<span className="inline-flex items-center gap-1.5 font-medium text-foreground">
								<DecisionStateDot state={call.state} />
								{decisionStateLabel(call.state, t)}
							</span>
							<span className="text-muted-foreground" title={exactTime(call.raisedAt)}>
								{t("decisions.raisedAt", { time: formatTimeCompact(call.raisedAt) })}
							</span>
							{call.retired ? <span className="text-muted-foreground">{t("decisions.history.retired")}</span> : null}
						</div>
						<RaisedBy call={call} machine={machine} machineName={machineName} showProjectLink={showProjectLink} />
						{call.changedAfterClose ? (
							<p className="mt-1 flex items-center gap-1.5 text-caption text-status-in-review">
								<TriangleAlert aria-hidden="true" className="size-icon-sm shrink-0" />
								{t("decisions.changedAfterClose")}
							</p>
						) : null}
					</header>
					{/* A decision made for the person reads as a record: what was done, then how to undo it. */}
					{call.decided ? details : null}
					{call.decided ? <DecidedDetails call={call} exactTime={exactTime} /> : null}
					{recommended && awaitsAnswer && !reviewsChoice ? (
						<p data-decision-recommended="" className="text-sm leading-snug">
							<span className="block text-caption text-muted-foreground">{t("decisionInbox.recommended")}</span>
							<span className="font-medium text-foreground">{recommended.label}</span>
							{/* Only a reason the call carries in its own field; none is guessed from the context. */}
							{call.recommendWhy ? <span className="mt-0.5 block text-muted-foreground">{call.recommendWhy}</span> : null}
						</p>
					) : null}
					{decisionAcceptsAnswer(call) || call.options.length === 0 ? null : (
						<DecisionOptionGrid options={call.options} chosen={call.choice === "option" ? call.option ?? undefined : undefined} recommendWhy={call.recommendWhy} />
					)}
					{call.note && !decisionAcceptsAnswer(call) ? <p className="whitespace-pre-wrap break-words border-l-2 border-border pl-3 text-sm text-muted-foreground">{call.note}</p> : null}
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
					<DecisionCallActions call={call} onRecheck={onRecheck} onAnswered={onAnswered} navigationKey={navigationKey} reviewFirstAnswer={reviewFirstAnswer} recipientEnded={recipient.kind === "missing" || (recipient.kind === "open" && recipient.terminated)} />
					{/* A question leads with what to pick; what it rests on follows. */}
					{call.decided || !details ? null : (
						<section aria-label={t("decisions.details")} className="flex flex-col gap-1">
							<h3 className="text-caption font-medium text-muted-foreground">{t("decisions.details")}</h3>
							{details}
						</section>
					)}
				</div>
				<div className={cn("min-w-0 empty:hidden", wide && "@4xl/decision:col-start-2 @4xl/decision:row-span-2 @4xl/decision:row-start-1")}>
					<DecisionSupportingMaterial material={material} later={later} host={decisionMachineHost(machine)} />
				</div>
				<section className={cn("flex min-w-0 flex-col gap-2", wide && "@4xl/decision:col-start-1 @4xl/decision:row-start-2")}>
					<h3 className="text-caption font-medium text-muted-foreground">{t("decisions.history")}</h3>
					<ol aria-label={t("decisions.history")} data-history-style={page ? "timeline" : "list"} className={cn("flex flex-col", page ? "ml-1 gap-3 border-l border-border-strong pl-4" : "gap-2.5")}>
						{history.map((item) => (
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
				</section>
			</div>
		</div>
	);
}

/** The raising session's state in a word, or why it cannot be opened; nothing while that is still being checked. */
function ownerStatusText(target: DecisionSessionTarget, status: string | undefined, t: TFunction): string | undefined {
	switch (target.kind) {
		case "open":
			if (target.terminated) return t("decisions.sessionEnded");
			return status ? getSessionStatusView(toSessionStatus(status), t).label : undefined;
		case "offline": return t("decisions.sessionOffline", { machine: target.machine });
		case "missing": return t("decisions.sessionMissing");
		case "error": return t("decisions.sessionCheckFailed");
		case "checking": return undefined;
	}
}

/**
 * Who raised the call, as a link to that session with its state in a word,
 * and the managers above it. It replaces a separate Open session button.
 */
function RaisedBy({ call, machine, machineName, showProjectLink = false }: { call: DecisionCall; machine: DecisionMachine; machineName: (hostId: string) => string; showProjectLink?: boolean }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const leave = useDecisionLeave();
	const target = decisionSessionTarget(machine, call.ownerSessionId);
	const owner = findDecisionSession(machine, call.ownerSessionId)?.session;
	const chain = decisionSessionChain(machine, call.ownerSessionId);
	const status = ownerStatusText(target, owner?.status, t);
	const name = shortSessionName(call.ownerSessionName || call.ownerSessionId);
	const hostName = machineName(call.hostId);
	const canOpenProject = showProjectLink && target.kind === "open" && Boolean(call.projectId) && target.projectId === call.projectId && target.projectId !== STANDALONE_WORKSPACE_ID && target.projectId !== CLOUD_STANDALONE_WORKSPACE_ID;
	return (
		<>
			<p data-decision-raised-by="" className="mt-1 flex min-w-0 flex-wrap items-center gap-x-1.5 gap-y-1 text-caption text-muted-foreground">
				<span>{t("decisions.raisedBy")}</span>
				<DecisionSessionChip machine={machine} sessionId={call.ownerSessionId}>{name}</DecisionSessionChip>
				{status ? <span>{status}</span> : null}
				<span aria-hidden="true">·</span>
				<span>{hostName}</span>
				{name !== call.ownerSessionId ? <span className="break-all">{call.ownerSessionId}</span> : null}
				{call.hostId && hostName !== call.hostId ? <span className="break-all">{call.hostId}</span> : null}
			</p>
			{canOpenProject && target.kind === "open" ? <div><Button size="xs" variant="quiet" onClick={() => leave(() => { void navigate(projectNavigateTarget(target.projectId, target.host)); })}>{t("shell.openProjectDashboard", { name: call.projectName || target.projectId })}</Button></div> : null}
			{chain.length > 0 ? (
				<p className="flex min-w-0 flex-wrap items-center gap-x-1 gap-y-1 text-caption text-muted-foreground">
					<span>{t("decisions.under")}</span>
					{chain.map((session, index) => (
						<span key={session.id} className="inline-flex min-w-0 items-center gap-1">
							{index > 0 ? <span aria-hidden="true" className="text-passive">›</span> : null}
							<DecisionSessionChip machine={machine} sessionId={session.id}>
								{session.kind === "orchestrator" ? t("shell.orchestrator") : shortSessionName(session.title || session.id)}
							</DecisionSessionChip>
						</span>
					))}
				</p>
			) : null}
		</>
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
				<p className="flex items-start gap-1.5 text-caption text-status-in-review">
					<ShieldAlert aria-hidden="true" className="mt-px size-icon-sm shrink-0" />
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
		case "raised": return t("decisions.history.raised");
		case "answered": {
			const choice = item.choice === "other"
				? t("decisions.somethingElse")
				: call.options[(item.option ?? 0) - 1]?.label ?? String(item.option ?? "");
			return t("decisions.history.answered", { choice });
		}
		case "dismissed": return t("decisions.history.dismissed");
		case "delivered": {
			if (item.status === "no_session") return t("decisions.noSession");
			const session = shortSessionName(item.sessionName || item.sessionId || "");
			if (!item.sessionId) return t(item.fallback ? "decisions.sentToFallback" : "decisions.sentTo", { session });
			return (
				<Trans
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
