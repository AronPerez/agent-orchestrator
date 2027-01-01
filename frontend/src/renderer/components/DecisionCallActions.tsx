import { useCallback, useEffect, useId, useLayoutEffect, useRef, useState, type FormEvent, type ReactNode, type RefObject } from "react";
import { ArrowLeft, Plus, SquareTerminal, TriangleAlert } from "@/components/app-icons";
import { useTranslation } from "react-i18next";
import { decisionActionSeen, isBareNetworkError, useDecisionAction, useDecisionAnswer, useDecisionAnswerHold, useLostDecisionActions } from "../hooks/useDecisionInbox";
import { detailView } from "../lib/decision-answer-guard";
import { apiErrorCode, apiErrorRequestId } from "../lib/api-client";
import { decisionOptionRequiresNote, decisionPickedOptions, type DecisionCall } from "../lib/decision-inbox";
import { clearDecisionNotes, readDecisionNotes, writeDecisionNote } from "../lib/decision-note-drafts";
import { isWebLink } from "../lib/external-link-policy";
import { onFirstClick } from "../lib/first-click";
import { formatTimeCompact } from "../lib/format-time";
import { LOCAL_HOST } from "../lib/hosts";
import { cn } from "../lib/utils";
import { useDecisionDraft } from "./DecisionDraftScope";
import { DecisionOptionGrid } from "./DecisionOptionGrid";
import { DecisionOptionHeading } from "./DecisionOptionHeading";
import { shortSessionName } from "./DecisionReference";
import { answerDeliveryText, DecisionContinueButton, DecisionSavedCard, type DecisionContinue } from "./DecisionSavedCard";
import { decisionStateLabel } from "./DecisionStateLabel";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { Label } from "./ui/label";
import { Separator } from "./ui/separator";
import { Textarea } from "./ui/textarea";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

const OUTCOME_MAX = 300;
const OTHER = "other";
/** The ticked options of a call that takes several, sent together. */
const SEVERAL = "several";
/** How long a fresh receipt is shown before the next waiting call takes its place. */
export const DECISION_RECEIPT_MS = 1000;

/**
 * True when the panel offers an answer form for this call. A decision made
 * for the person is never a question, even once overruled: the daemon refuses
 * an answer to it.
 */
export function decisionAcceptsAnswer(call: DecisionCall): boolean {
	if (call.decided) return false;
	return call.state === "needs_you" || call.state === "in_progress" || call.state === "dismissed";
}

/** A review step is read against these and its result; when any of them changes it closes. */
function reviewFacts(call: DecisionCall, recipientEnded: boolean) {
	return JSON.stringify([call.id, call.state, call.standingEntryId, call.ownerSessionId, call.hostId, call.options, call.recommendWhy, recipientEnded]);
}

/** What the freshness check found out about a result. A check that could not run found nothing. */
function checkedResult(result: DecisionCall["result"]) {
	if (!result || result.freshness === "unknown") return undefined;
	return result.freshness === "outdated" ? JSON.stringify(result.currentRepositories ?? []) : result.freshness;
}

type Review = { callId: string; choice: string; options: DecisionCall["options"]; requesterEnded: boolean; facts: string; result: string | undefined };

/** Whether the result differs from what the review opened with; unchecked then counts as the reviewed head. */
function resultChanged(call: DecisionCall, review: Review) {
	const found = checkedResult(call.result);
	return found !== undefined && found !== (review.result ?? "current");
}

/** The daemon refused to accept a result that is no longer the one the question was raised with. */
function refusedAsOutdated(error: unknown) {
	return error instanceof Error && apiErrorCode(error.cause) === "DECISION_RESULT_OUTDATED";
}

/** A review step that left the page, and whether the keyboard was in it. */
type ClosedReview = Review & { focused: boolean };

/**
 * Where the reviewed choice is now, or "0" for gone. Two options may share a
 * label, so a label alone finds it only while no other option has had it.
 */
function choiceNow(now: DecisionCall["options"], { choice, options }: Review) {
	const reviewed = options[Number(choice) - 1];
	// "Something else" is not one of the options.
	if (!reviewed) return choice;
	const named = (option: typeof reviewed) => option.label === reviewed.label;
	const same = (option: typeof reviewed) => named(option) && option.consequence === reviewed.consequence;
	const own = now[Number(choice) - 1];
	if (own && same(own)) return choice;
	const exact = now.findIndex(same);
	if (exact >= 0) return String(exact + 1);
	const labelStayedUnique = options.filter(named).length === 1 && now.filter(named).length === 1;
	return String(labelStayedUnique ? now.findIndex(named) + 1 : 0);
}

function choiceButton(form: Element | null | undefined, choice: string, somethingElse: string) {
	if (choice === SEVERAL) return form?.querySelector<HTMLButtonElement>("button[data-decision-send-picks]") ?? undefined;
	if (choice === OTHER) return Array.from(form?.querySelectorAll("button") ?? []).find((button) => button.textContent === somethingElse);
	return form?.querySelectorAll<HTMLButtonElement>("ul > li > button")[Number(choice) - 1];
}

/** The pressed choice if it can still be used, else the form's first button that can. */
function answerButton(form: Element | null | undefined, pressed: HTMLButtonElement | null | undefined) {
	return pressed && !pressed.disabled ? pressed : form?.querySelector<HTMLButtonElement>("button:not(:disabled)");
}

/**
 * The person's actions on one call. Answers go through the bell's shared
 * answer mutation; dismiss, outcome and retire through the matching ledger
 * action. One request at a time, nothing changes before the daemon agrees,
 * and every result refetches the call.
 */
export function DecisionCallActions({
	call,
	extraActions,
	onRecheck,
	onAnswered,
	onward,
	navigationKey,
	reviewFirstAnswer = false,
	recipientEnded = false,
	recipientUnverified = false,
	intro,
	machineLabel,
	detailsOpen = false,
	savedDelivery,
	savedHadFocus,
	stoppedOwner,
	resultCurrentId,
	onFocusQuestion,
}: {
	call: DecisionCall;
	extraActions?: ReactNode;
	onRecheck?: () => Promise<boolean>;
	/**
	 * Called a moment after a waiting call's answer is confirmed, once its
	 * receipt has been shown: the place to move on to the next waiting call.
	 * Never called for a changed answer, or after the person starts changing it.
	 */
	onAnswered?: () => void;
	onward?: DecisionContinue;
	navigationKey?: string;
	reviewFirstAnswer?: boolean;
	recipientEnded?: boolean;
	recipientUnverified?: boolean;
	/** Shown above the choices and replaced with them by the review. */
	intro?: ReactNode;
	/** The requesting session's machine, named on the review where the details beside it are folded away. */
	machineLabel?: string;
	/** The request's details are unfolded above, so the review does not name the session and machine again. */
	detailsOpen?: boolean;
	savedDelivery?: string;
	savedHadFocus?: RefObject<string | undefined>;
	stoppedOwner?: boolean;
	resultCurrentId?: string;
	/** Puts the keyboard on the question, when a closed review leaves no choice to go to. */
	onFocusQuestion?: () => void;
}) {
	const { t } = useTranslation();
	const answer = useDecisionAnswer();
	const action = useDecisionAction();
	const [outcomeOpen, setOutcomeOpen] = useState(false);
	const [reviewDraft, setReviewDraft] = useState<string>();
	const tracksWaitingDraft = useRef(reviewFirstAnswer);
	if (reviewFirstAnswer) tracksWaitingDraft.current = true;
	useDecisionDraft(Boolean(reviewDraft?.trim()));
	// The move happens a moment later, so it must use what the owner knows then, not at the click.
	const latestOnAnswered = useRef(onAnswered);
	latestOnAnswered.current = onAnswered;
	const moveOn = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
	// Set when this view sends a waiting call's first answer, until the daemon confirms it.
	const awaitingFirst = useRef(false);
	const stayHere = useCallback(() => {
		awaitingFirst.current = false;
		clearTimeout(moveOn.current);
	}, []);
	useLayoutEffect(() => stayHere, [navigationKey, reviewFirstAnswer, stayHere]);
	// The latest answer from this view was confirmed; what is still pending is only the
	// refresh of the other lists, which must not lock the receipt's own actions.
	const [answerConfirmed, setAnswerConfirmed] = useState(false);
	const [answerFrom, setAnswerFrom] = useState<Pick<DecisionCall, "id" | "state" | "standingEntryId">>();
	useEffect(() => { setAnswerFrom(undefined); }, [call.id, call.state, call.standingEntryId]);
	const busy = (answer.isPending && !answerConfirmed) || action.isPending;
	const waitingForSavedCall = answerConfirmed && answerFrom?.id === call.id && answerFrom.state === call.state && answerFrom.standingEntryId === call.standingEntryId;
	// The daemon may commit an answer whose response is lost. The hold is shared
	// with the bell and outlives this panel: until a read started after the
	// failure succeeds, sending again could deliver the answer twice.
	const view = detailView(call.id);
	const hold = useDecisionAnswerHold(call.id, view);
	const unconfirmed = hold !== undefined;
	// A standing decision is closed by the person without naming an answer: it has none.
	const outcomeFor = call.state === "decided" ? undefined : call.standingEntryId;
	// A form already on screen stays when the session ends meanwhile: one the person opened, or an overruled
	// decision's, which shows from the start. The real outcome still replaces the system's close.
	const showsOutcomeForm = call.state === "in_progress" || call.state === "decided"
		|| (call.outcomeReason === "session_ended" && (outcomeOpen || Boolean(call.decided)));
	const failure = answer.isError ? answer.error : action.isError ? action.error : undefined;
	const lost = useLostDecisionActions(call);
	const seen = decisionActionSeen(call);
	const returnFocus = useRef<{ callId?: string; kind?: string; seen?: string } | undefined>(undefined);
	// A "Check again" notice leaves the page under the keyboard when its check works.
	const checkNotice = useCallback((node: HTMLParagraphElement | null) => {
		if (!node) return undefined;
		// The call as it was when the notice appeared, before any check read it again.
		const shownFor = node.dataset.seen;
		return () => {
			if (node.contains(document.activeElement)) returnFocus.current = { callId: node.dataset.callId, kind: node.dataset.checkKind, seen: shownFor };
		};
	}, []);
	const checkLost = async () => {
		if (await onRecheck?.()) lost.forget();
	};
	useEffect(() => { readDecisionNotes(call, "page"); }, [call]);
	useEffect(() => {
		const discard = (event: Event) => {
			if ((event as CustomEvent<string>).detail === call.id) clearDecisionNotes(call, "page");
		};
		window.addEventListener("decision-discard-notes", discard);
		return () => window.removeEventListener("decision-discard-notes", discard);
	}, [call]);
	const root = useRef<HTMLDivElement>(null);
	const closedReview = useRef<ClosedReview | undefined>(undefined);
	const onReviewClosed = useCallback((closed: ClosedReview) => {
		closedReview.current = closed;
		// The saved card takes the keyboard itself when it replaces the review.
		if (closed.focused && savedHadFocus) savedHadFocus.current = closed.callId;
	}, [savedHadFocus]);
	const facts = reviewFacts(call, recipientEnded);
	const [announced, setAnnounced] = useState({ facts: "", text: "" });
	// The question whose review closed because its result changed. Its line stays through later
	// reads, until a review opens or the question is left or no longer waits.
	const [changedCall, setChangedCall] = useState<string>();
	const changedShown = changedCall === call.id && call.state === "needs_you";
	// Set from the Send of a review until the next review opens.
	const sentReview = useRef<{ closedForResult: boolean } | undefined>(undefined);
	const forgetClosedReview = useCallback(() => {
		sentReview.current = undefined;
		setChangedCall(undefined);
	}, []);
	useEffect(forgetClosedReview, [call.id, call.state, forgetClosedReview]);
	useLayoutEffect(() => {
		const closed = closedReview.current;
		closedReview.current = undefined;
		const changed = closed !== undefined && resultChanged(call, closed);
		// Unchanged facts and result mean the person left the review, as by changing view.
		if (!closed || closed.callId !== call.id || (closed.facts === facts && !changed)) return;
		let text = "";
		if (call.state === "needs_you") {
			if (recipientEnded && !closed.requesterEnded) text = t("decisions.reviewUnavailableWarning");
			else if (changed) {
				const sent = sentReview.current;
				if (sent) {
					// After a Send only the refusal for this change calls for the line; it may still be on its way.
					sent.closedForResult = true;
					if (answer.isError && refusedAsOutdated(answer.error)) setChangedCall(call.id);
				}
				// Not while another surface's answer is out: nothing can be chosen then.
				else if (!unconfirmed) setChangedCall(call.id);
			}
		} else if (savedDelivery === undefined) text = decisionStateLabel(call.state, t);
		// With the keyboard on the saved card, its own title says it.
		else if (!closed.focused) text = t("decisions.saved.title");
		setAnnounced({ facts, text });
		if (!closed.focused || document.activeElement !== document.body) return;
		const form = root.current?.querySelector("[data-decision-answer-form]");
		const same = choiceButton(form, choiceNow(call.options, closed), t("decisions.somethingElse"));
		const target = answerButton(form, same);
		if (target) target.focus();
		else onFocusQuestion?.();
	});
	useLayoutEffect(() => {
		const from = returnFocus.current;
		// A quick check can end while the send is still finishing, with every control disabled.
		if (!from || busy) return;
		returnFocus.current = undefined;
		if (from.callId !== call.id || document.activeElement !== document.body) return;
		const find = (selector: string) => root.current?.querySelector<HTMLElement>(selector);
		// After a check on an answer: the saved answer, or with nothing saved back into the open
		// review, else to the choice that was pressed.
		const afterAnswerCheck = (saved: boolean) => {
			// A finished question draws its saved card beside these controls, not inside them.
			if (saved) return root.current?.closest("[data-decision-detail]")?.querySelector<HTMLElement>("[data-decision-saved-title]");
			const review = find('[data-decision-field="answer"]:not(:disabled)') ?? find("[data-decision-review-title]");
			if (review) return review;
			const form = find("[data-decision-answer-form]");
			const sent = answer.variables?.callId === call.id ? answer.variables : undefined;
			const choice = sent && (sent.choice === "other" ? OTHER : call.choose === "several" ? SEVERAL : String(sent.option));
			// "Something else" is sent by the form's own Send, which takes its button's place.
			const submit = choice === OTHER ? form?.querySelector<HTMLButtonElement>('button[type="submit"]') : undefined;
			return answerButton(form, submit ?? (choice ? choiceButton(form, choice, t("decisions.somethingElse")) : undefined));
		};
		const target = from.kind === "answer" ? afterAnswerCheck(from.seen !== seen) : find(`[data-decision-field="${from.kind}"]:not(:disabled)`);
		if (target) target.focus();
		else onFocusQuestion?.();
	});
	const reset = () => {
		answer.reset();
		action.reset();
	};
	return (
		<div ref={root} className="flex flex-col gap-4">
			{/* One node speaks for a closed review; only the line about a changed result is also drawn. */}
			<p aria-live="polite" className={changedShown ? "text-control text-muted-foreground" : "sr-only"}>
				{changedShown ? t("decisions.reviewResultChanged") : announced.facts === facts ? announced.text : ""}
			</p>
			{decisionAcceptsAnswer(call) ? (
				<AnswerForm
					// Another call, or a changed standing answer or state, starts the form over from the new facts.
					key={`${call.id}:${call.state}:${call.standingEntryId ?? ""}`}
					call={call}
					reviewFirstAnswer={reviewFirstAnswer && call.state === "needs_you" && (!call.standingEntryId || call.delivery === "outdated")}
					resultCurrentId={resultCurrentId}
					recipientEnded={recipientEnded}
					recipientUnverified={recipientUnverified}
					intro={intro}
					machineLabel={machineLabel}
					detailsOpen={detailsOpen}
					savedDelivery={savedDelivery}
					savedHadFocus={savedHadFocus}
					stoppedOwner={stoppedOwner}
					justSaved={answerConfirmed}
					reviewDraft={reviewDraft}
					trackWaitingDraft={tracksWaitingDraft.current}
					onReviewDraftChange={setReviewDraft}
					onReviewClosed={onReviewClosed}
					onReviewOpened={forgetClosedReview}
					busy={busy || waitingForSavedCall}
					saving={hold === "sending"}
					unconfirmed={unconfirmed}
					dismissUnchecked={lost.kinds.has("dismiss")}
					extraActions={extraActions}
					onChange={stayHere}
					onward={onward}
					onAnswer={(choice, note, picks) => {
						reset();
						stayHere();
						// Only a first answer moves on; a changed one was opened on purpose.
						awaitingFirst.current = call.state === "needs_you" && onAnswered !== undefined;
						setAnswerFrom({ id: call.id, state: call.state, standingEntryId: call.standingEntryId });
						setAnswerConfirmed(false);
						sentReview.current = { closedForResult: false };
						answer.mutate({
							view,
							sourceHostId: LOCAL_HOST,
							callId: call.id,
							choice: choice === OTHER ? "other" : choice === SEVERAL ? "several" : "option",
							option: choice === OTHER || choice === SEVERAL ? undefined : Number(choice),
							options: choice === SEVERAL ? picks : undefined,
							note,
							...(call.result ? { seenResultRevision: call.result.workspaceRevision } : {}),
							...(reviewFirstAnswer && call.state === "needs_you" && (!call.standingEntryId || call.delivery === "outdated") ? { onlyWhileNeedsYou: true as const } : {}),
							// Only this attempt's confirmation starts the receipt's clock. A refresh that
							// shows the call answered while the request is still out does not.
							onConfirmed: () => {
								setReviewDraft(undefined);
								setAnswerConfirmed(true);
								if (!awaitingFirst.current) return;
								awaitingFirst.current = false;
								moveOn.current = setTimeout(() => latestOnAnswered.current?.(), DECISION_RECEIPT_MS);
							},
						}, {
							// Runs after the read that follows a failed send has been applied.
							onError: (error) => {
								if (sentReview.current?.closedForResult && refusedAsOutdated(error)) setChangedCall(call.id);
							},
						});
					}}
					onDismiss={(note) => {
						reset();
						action.mutate({ kind: "dismiss", callId: call.id, note, seen }, { onSuccess: () => setReviewDraft(undefined) });
					}}
				/>
			) : call.state === "decided" ? (
				<OverruleForm
					call={call}
					busy={busy}
					unchecked={lost.kinds.has("overrule")}
					extraActions={extraActions}
					onOverrule={(note) => {
						reset();
						action.mutate({ kind: "overrule", callId: call.id, note, seen });
					}}
				/>
			) : extraActions ? <div className="flex flex-wrap items-center gap-2">{extraActions}</div> : null}
			{/* An answered question waits for the session's outcome; the person's own form is one click away. */}
			{call.state === "in_progress" && !call.decided && !outcomeOpen ? (
				<Button type="button" variant="quiet" size="sm" className="self-start" data-decision-field="outcome" disabled={busy} onClick={() => {
					// Recording an outcome means staying on this call.
					stayHere();
					setOutcomeOpen(true);
				}}>
					{t("decisions.receipt.recordOutcome")}
				</Button>
			) : showsOutcomeForm ? (
				<OutcomeForm
					forEntry={outcomeFor}
					busy={busy}
					unchecked={lost.kinds.has("outcome")}
					onRecord={(text, link) => {
						reset();
						action.mutate({ kind: "outcome", callId: call.id, forEntry: outcomeFor, text, link, seen });
					}}
				/>
			) : null}
			{hold === "unconfirmed" && decisionAcceptsAnswer(call) ? (
				<p ref={checkNotice} role="status" data-decision-recheck="" data-call-id={call.id} data-check-kind="answer" data-seen={seen} className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-status-in-review-text">
					<span>{t("decisions.answerUnconfirmed")}</span>
					{onRecheck ? <Button type="button" size="sm" variant="secondary" onClick={() => void onRecheck()}>{t("decisions.checkAgain")}</Button> : null}
				</p>
			) : null}
			{lost.kinds.size > 0 ? (
				<p ref={checkNotice} role="status" data-call-id={call.id} data-check-kind={[...lost.kinds].at(-1)} className="flex flex-wrap items-center gap-x-3 gap-y-1 text-sm text-status-in-review-text">
					<span>{t("decisions.changeUnconfirmed")}</span>
					{onRecheck ? <Button type="button" size="sm" variant="secondary" onClick={() => void checkLost()}>{t("decisions.checkAgain")}</Button> : null}
				</p>
			) : null}
			{call.state === "done" ? <RetireAction call={call} busy={busy} onRetire={(retired) => {
				reset();
				action.mutate({ kind: "retire", callId: call.id, retired, seen });
			}} /> : null}
			{failure && !(isBareNetworkError(failure) && (answer.isError ? hold === "unconfirmed" && decisionAcceptsAnswer(call) : action.variables?.kind !== "retire")) ? <ActionError error={failure} /> : null}
		</div>
	);
}

function ActionError({ error }: { error: unknown }) {
	const { t } = useTranslation();
	const requestId = apiErrorRequestId(error instanceof Error ? error.cause : undefined);
	return (
		<p role="alert" className="flex flex-wrap gap-x-2 text-sm text-destructive">
			<span>{error instanceof Error && apiErrorCode(error.cause) === "DECISION_RESULT_OUTDATED" ? t("settings.project.saveFailed") : error instanceof Error ? error.message : t("decisions.loadFailedOne")}</span>
			{requestId ? <span className="font-mono text-caption text-muted-foreground">{t("decisions.requestId", { id: requestId })}</span> : null}
		</p>
	);
}

type AnswerFormProps = {
	call: DecisionCall;
	resultCurrentId?: string;
	reviewDraft?: string;
	trackWaitingDraft?: boolean;
	onReviewDraftChange?: (note: string | undefined) => void;
	onReviewClosed?: (closed: ClosedReview) => void;
	onReviewOpened?: () => void;
	reviewFirstAnswer?: boolean;
	recipientEnded?: boolean;
	recipientUnverified?: boolean;
	intro?: ReactNode;
	machineLabel?: string;
	detailsOpen?: boolean;
	savedDelivery?: string;
	savedHadFocus?: RefObject<string | undefined>;
	stoppedOwner?: boolean;
	justSaved?: boolean;
	busy: boolean;
	/** An answer to this call is on its way to the daemon. */
	saving: boolean;
	/** An earlier answer may have been recorded; nothing is sent until it is checked. */
	unconfirmed: boolean;
	dismissUnchecked: boolean;
	extraActions?: ReactNode;
	/** `picks` goes with the choice "several". */
	onAnswer: (choice: string, note: string, picks?: number[]) => void;
	onDismiss: (note: string) => void;
	/** The person asked to change a standing answer. */
	onChange?: () => void;
	onward?: DecisionContinue;
};

/** Names a standing answer that is none of the offered options. */
function ChosenSomethingElse() {
	const { t } = useTranslation();
	return <p className="text-sm font-medium text-foreground">{t("decisions.chosenValue", { choice: t("decisions.somethingElse") })}</p>;
}

/** The answer a call already has, as the form's own choice value and note. */
function standingAnswer(call: DecisionCall): { choice: string; note: string } | undefined {
	if (call.state !== "in_progress" || !call.choice) return undefined;
	const choice = call.choice === "other" ? OTHER : call.choice === "several" ? SEVERAL : String(call.option ?? "");
	return { choice, note: call.note ?? "" };
}

/**
 * A waiting or dismissed call offers its options at once. An answered one
 * shows the answer and offers them again only when asked to change it.
 */
function AnswerForm(props: AnswerFormProps) {
	const [changing, setChanging] = useState(() => Boolean(readDecisionNotes(props.call, "page").answer));
	const answered = standingAnswer(props.call) !== undefined;
	if (answered && !changing) {
		return (
			<StandingAnswer
				call={props.call}
				busy={props.busy}
				extraActions={props.extraActions}
				savedDelivery={props.savedDelivery}
				savedHadFocus={props.savedHadFocus}
				stoppedOwner={props.stoppedOwner}
				justSaved={props.justSaved}
				onward={props.onward}
				onChange={() => {
					props.onChange?.();
					setChanging(true);
				}}
			/>
		);
	}
	// Backing out unmounts the choices, and with them anything typed for the change.
	return <AnswerChoices {...props} onKeep={answered ? () => setChanging(false) : undefined} />;
}

function StandingAnswer({ call, busy, extraActions, savedDelivery, savedHadFocus, stoppedOwner, justSaved, onChange, onward }: Pick<AnswerFormProps, "call" | "busy" | "extraActions" | "savedDelivery" | "savedHadFocus" | "stoppedOwner" | "justSaved" | "onward"> & { onChange: () => void }) {
	const { t } = useTranslation();
	return (
		<section aria-label={t("decisions.answerLegend")} className="flex flex-col gap-3">
			{savedDelivery === undefined ? <AnswerAmongOptions call={call} /> : <DecisionSavedCard call={call} delivery={savedDelivery} stoppedOwner={stoppedOwner} takeFocus={justSaved} hadFocus={savedHadFocus} />}
			<div className="flex flex-wrap items-center gap-2">
				<Button type="button" variant="secondary" size="sm" disabled={busy} onClick={onChange}>
					{t("decisions.changeAnswer")}
				</Button>
				{extraActions}
				{savedDelivery !== undefined && onward ? <DecisionContinueButton onward={onward} /> : null}
			</div>
		</section>
	);
}

function AnswerAmongOptions({ call }: { call: DecisionCall }) {
	const { t } = useTranslation();
	return (
		<>
			{call.options.length > 0 ? <DecisionOptionGrid options={call.options} chosen={decisionPickedOptions(call)} recommendWhy={call.recommendWhy} /> : null}
			{call.choice === "other" ? <ChosenSomethingElse /> : null}
			{call.note ? <p className="whitespace-pre-wrap break-words border-l-2 border-border pl-3 text-sm text-muted-foreground">{call.note}</p> : null}
			{/* The receipt: what was sent, to whom and when, and what is still to come. */}
			<div className="flex flex-col gap-0.5 text-sm">
				<p data-decision-receipt="" className="flex flex-wrap items-baseline gap-x-1.5 font-medium text-foreground">
					<span>{answerDeliveryText(call, t)}</span>
					{call.answeredAt ? (
						<>
							<span aria-hidden="true" className="text-muted-foreground">·</span>
							{/* When the answer was given; its delivery may come later, and History has that time. */}
							<time dateTime={call.answeredAt} className="font-normal text-muted-foreground">
								{t("decisions.receipt.answeredAt", { time: formatTimeCompact(call.answeredAt) })}
							</time>
						</>
					) : null}
				</p>
				<p className="text-caption text-muted-foreground">{t("decisions.receipt.outcomePending")}</p>
			</div>
		</>
	);
}

/** Stands in for the session's name until the sentence is split there; no name or option can contain it. */
const NAME_MARK = "\uE000";

/** A translated sentence with the session's name standing out, wherever the language puts it. Nothing in a name or an option is read as markup. */
function NamedSession({ session, sentence }: { session: string; sentence: (name: string) => string }) {
	const [before, after] = sentence(NAME_MARK).split(NAME_MARK);
	return <>{before}<span className="font-medium text-foreground">{session}</span>{after}</>;
}

function AnswerChoices({ call, busy, saving, unconfirmed, dismissUnchecked, extraActions, onAnswer, onDismiss, onKeep, reviewFirstAnswer, recipientEnded = false, recipientUnverified, intro, machineLabel, detailsOpen, reviewDraft, trackWaitingDraft, onReviewDraftChange, onReviewClosed, onReviewOpened, resultCurrentId }: AnswerFormProps & {
	/** Present when the call already has an answer: backs out of changing it. */
	onKeep?: () => void;
}) {
	const { t } = useTranslation();
	const id = useId();
	const standing = standingAnswer(call);
	const [savedNotes] = useState(() => readDecisionNotes(call, "page"));
	const [note, setNote] = useState(reviewDraft ?? savedNotes.answer ?? standing?.note ?? "");
	const [review, setReview] = useState<Review>();
	const facts = reviewFacts(call, recipientEnded);
	const openReview = (choice: string) => {
		onReviewOpened?.();
		setReview({ callId: call.id, choice, options: call.options, requesterEnded: recipientEnded, facts, result: checkedResult(call.result) });
	};
	const stands = review !== undefined && review.facts === facts && !resultChanged(call, review);
	const reviewedChoice = stands ? review.choice : undefined;
	useEffect(() => {
		if (review && !stands) setReview(undefined);
	}, [review, stands]);
	const reviewHeading = useRef<HTMLHeadingElement>(null);
	useEffect(() => {
		if (!reviewFirstAnswer || reviewedChoice === undefined) return;
		// An answer that needs words starts at the note; any other starts at the review's title.
		if (noteField.current?.required) noteField.current.focus();
		else reviewHeading.current?.focus();
	}, [reviewFirstAnswer, reviewedChoice]);
	const formRef = useRef<HTMLFormElement>(null);
	const restoreChoice = useRef<string | undefined>(undefined);
	useEffect(() => {
		if (reviewedChoice !== undefined || !restoreChoice.current) return;
		const choice = restoreChoice.current;
		restoreChoice.current = undefined;
		choiceButton(formRef.current, choice, t("decisions.somethingElse"))?.focus();
	}, [reviewedChoice, call.options, t]);
	// Follows where the person is, so that a review closing under them knows whether they were in it.
	const reviewRef = useCallback((section: HTMLElement | null) => {
		if (!section || !review) return undefined;
		const within = (node: EventTarget | null) => node instanceof Element && (section.contains(node) || node.closest("[data-decision-recheck]") !== null);
		let held = within(document.activeElement);
		const follow = (event: Event) => { held = within(event.target); };
		document.addEventListener("focusin", follow, true);
		document.addEventListener("pointerdown", follow, true);
		return () => {
			document.removeEventListener("focusin", follow, true);
			document.removeEventListener("pointerdown", follow, true);
			// Back to choices restores the keyboard itself.
			if (restoreChoice.current) return;
			// Still on the page here; a control that was disabled has already dropped the keyboard to the body.
			onReviewClosed?.({ ...review, focused: held && (document.activeElement === document.body || within(document.activeElement)) });
		};
	}, [review, onReviewClosed]);
	// A call raised to take several has a box on each option and one button for what is ticked.
	const several = call.choose === "several" && call.options.length > 0;
	const standingPicks = standing ? decisionPickedOptions(call) : [];
	const [ticked, setTicked] = useState(standingPicks);
	const ticking = several && ticked.length > 0;
	const toggle = (position: number) => setTicked((current) => current.includes(position) ? current.filter((other) => other !== position) : [...current, position].sort((a, b) => a - b));
	// "Something else" is an answer of its own: it needs the note and has its own Send.
	const [otherOpen, setOtherOpen] = useState(standing?.choice === OTHER);
	const [noteOpen, setNoteOpen] = useState(Boolean(reviewDraft || savedNotes.answer || standing?.note));
	const [noteMissing, setNoteMissing] = useState<"other" | "changes" | undefined>(undefined);
	const [sent, setSent] = useState<string | undefined>(undefined);
	const [dismissing, setDismissing] = useState(Boolean(savedNotes.dismiss));
	const [dismissNote, setDismissNote] = useState(savedNotes.dismiss ?? "");
	const noteField = useRef<HTMLTextAreaElement>(null);
	// Counts the times the note was asked for, so focus moves to it once it is drawn.
	const [noteAsked, setNoteAsked] = useState(0);
	useEffect(() => {
		if (noteAsked > 0) noteField.current?.focus();
	}, [noteAsked]);
	const addNoteButton = useRef<HTMLButtonElement>(null);
	const [noteHidden, setNoteHidden] = useState(0);
	useEffect(() => {
		if (noteHidden > 0) addNoteButton.current?.focus();
	}, [noteHidden]);
	const noteUnchanged = note.trim() === (standing?.note ?? "").trim();
	// Typed text that has not been sent; a pick alone is quick to make again.
	useDecisionDraft(!noteUnchanged || dismissNote.trim() !== "");
	// With a review step the note belongs to the review, where it is read back before it is sent.
	const noteShown = (!reviewFirstAnswer || Boolean(savedNotes.answer)) && (noteOpen || otherOpen);
	const blockedAll = busy || unconfirmed;
	// Sending the standing answer again would only append and deliver a copy.
	const repeatsStanding = (choice: string) => noteUnchanged && (choice === SEVERAL
		? standingPicks.length === ticked.length && standingPicks.every((position) => ticked.includes(position))
		: standing?.choice === choice);
	const askForNote = () => {
		setNoteOpen(true);
		setNoteAsked((count) => count + 1);
	};
	const send = (choice: string) => {
		if (blockedAll || repeatsStanding(choice)) return;
		if (reviewFirstAnswer && reviewedChoice === undefined) {
			openReview(choice);
			return;
		}
		if (!note.trim() && (choice === OTHER || decisionOptionRequiresNote(call, Number(choice)))) {
			setNoteMissing(choice === OTHER ? "other" : "changes");
			askForNote();
			return;
		}
		setSent(choice);
		clearDecisionNotes(call, "page");
		if (choice !== SEVERAL) onAnswer(choice, note);
		// One ticked box is an ordinary one-option answer.
		else if (ticked.length === 1) onAnswer(String(ticked[0]), note);
		else onAnswer(SEVERAL, note, ticked);
	};
	const noteErrorId = `${id}-note-error`;
	const hintId = `${id}-hint`;
	const hint = standing ? t("decisions.changeHint") : call.state === "dismissed" ? t("decisions.reopenHint") : undefined;

	if (reviewFirstAnswer && reviewedChoice !== undefined) {
		const reviewedPositions = reviewedChoice === SEVERAL ? ticked : reviewedChoice === OTHER ? [] : [Number(reviewedChoice)];
		const picked = reviewedPositions.flatMap((position) => call.options[position - 1] ?? []);
		const onlyRecommended = picked.length === 1 && picked[0]?.recommended;
		const recommended = call.options.find((option) => option.recommended);
		const required = reviewedChoice === OTHER || decisionOptionRequiresNote(call, Number(reviewedChoice));
		const recipient = shortSessionName(call.ownerSessionName || call.ownerSessionId);
		const warningId = recipientEnded ? `${id}-delivery-warning` : undefined;
		const noteLabel = reviewedChoice === OTHER ? t("decisions.reviewOtherLabel") : t(required ? "decisions.noteLabel" : "decisions.reviewNoteLabel");
		// Text already written is sent with the answer, so it is always in sight here.
		const noteDrawn = required || noteOpen || Boolean(note);
		const changesNeeded = required && reviewedChoice !== OTHER;
		const guidanceId = `${id}-review-guidance`;
		return (
			<section ref={reviewRef} aria-labelledby={`${id}-review`} className="flex flex-col gap-3 rounded-lg bg-card p-4">
				<div className="flex items-center gap-2">
					<Tooltip>
						<TooltipTrigger asChild>
							<Button type="button" variant="ghost" size="icon-sm" aria-label={t("decisions.reviewBack")} onClick={() => { restoreChoice.current = reviewedChoice; setReview(undefined); }}>
								<ArrowLeft aria-hidden="true" className="size-icon-md" />
							</Button>
						</TooltipTrigger>
						<TooltipContent>{t("decisions.reviewBack")}</TooltipContent>
					</Tooltip>
					<h3 ref={reviewHeading} id={`${id}-review`} data-decision-review-title="" tabIndex={-1} className="text-subtitle font-semibold text-foreground">{t("decisions.reviewTitle")}</h3>
				</div>
				<Separator />
				<div className="flex flex-col gap-1">
					{detailsOpen ? null : (
						<p className="flex flex-wrap gap-x-3 pb-1 text-xs text-muted-foreground decision-wide:hidden">
							<span>{t("decisions.detailSession")} <span className="font-medium text-foreground">{recipient}</span></span>
							{machineLabel ? <span>{t("decisions.detailMachine")} <span className="font-medium text-foreground">{machineLabel}</span></span> : null}
						</p>
					)}
					{reviewedChoice === OTHER ? <DecisionOptionHeading label={t("decisions.somethingElse")} bylineShown={Boolean(call.recommendWhy)} /> : (
						<ul className="flex flex-col gap-2">
							{picked.map((option, index) => (
								<li key={`${reviewedPositions[index]}:${option.label}`} className="flex flex-col gap-1">
									<DecisionOptionHeading label={option.label} recommended={option.recommended} bylineShown={Boolean(call.recommendWhy)} />
									{option.consequence ? <p className="break-words text-control text-muted-foreground">{option.consequence}</p> : null}
								</li>
							))}
						</ul>
					)}
				</div>
				{call.recommendWhy && recommended ? (
					<>
						<Separator />
						<div className="flex items-start gap-2 text-control">
							<SquareTerminal aria-hidden="true" className="mt-0.5 size-icon-sm shrink-0 text-muted-foreground" />
							<div className="flex min-w-0 flex-col gap-1 break-words">
								<p className="text-muted-foreground"><NamedSession session={recipient} sentence={(session) => onlyRecommended ? t("decisions.reviewRecommendsThis", { session }) : t("decisions.reviewRecommends", { session, option: recommended.label })} /></p>
								<p className="text-foreground">{call.recommendWhy}</p>
							</div>
						</div>
					</>
				) : null}
				{recipientEnded ? (
					<p className="flex items-start gap-2 text-control text-muted-foreground">
						<TriangleAlert aria-hidden="true" className="mt-0.5 size-icon-sm shrink-0 text-status-in-review" />
						<span id={warningId}>{t("decisions.reviewUnavailableWarning")}</span>
					</p>
				) : null}
				{noteDrawn ? (
					<div className="flex flex-col gap-1.5">
						<div className="flex min-h-control-sm items-center justify-between gap-2">
							<Label htmlFor={`${id}-review-note`}>{noteLabel}</Label>
							{required || note ? null : (
								<Button type="button" variant="quiet" size="xs" disabled={busy} onClick={() => { setNoteOpen(false); setNoteHidden((count) => count + 1); }}>{t("decisions.reviewHideNote")}</Button>
							)}
						</div>
						<Textarea
							ref={noteField}
							id={`${id}-review-note`}
							data-decision-field="answer"
							value={note}
							maxLength={1000}
							disabled={busy}
							required={required}
							aria-describedby={changesNeeded ? guidanceId : undefined}
							onChange={(event) => {
								setNote(event.target.value);
								writeDecisionNote(call, "page", "answer", standing && event.target.value.trim() === standing.note.trim() ? "" : event.target.value);
								// Emptying an optional note keeps its field; only Hide note puts it away.
								if (!required) setNoteOpen(true);
								onReviewDraftChange?.(event.target.value.trim() ? event.target.value : undefined);
							}}
						/>
						{changesNeeded ? <p id={guidanceId} className="text-xs text-muted-foreground">{t("decisions.changesRequired")}</p> : null}
					</div>
				) : null}
				<div className="flex flex-wrap items-center gap-2">
					{noteDrawn ? null : (
						<Button ref={addNoteButton} type="button" variant="ghost" size="sm" disabled={busy} onClick={askForNote}>
							<Plus aria-hidden="true" className="size-icon-sm" />
							<span>{t("decisions.addNote")} <span className="text-xs text-muted-foreground">{t("decisions.reviewOptional")}</span></span>
						</Button>
					)}
					<Button type="button" variant="primary" size="sm" className="ml-auto" loading={saving} disabled={blockedAll || (required && !note.trim())} aria-describedby={warningId} aria-label={recipientEnded || recipientUnverified ? undefined : t("decisions.reviewSendTo", { session: recipient })} onClick={onFirstClick(() => send(reviewedChoice))}>
						{t(recipientEnded || recipientUnverified ? "decisions.reviewSendAnswer" : "decisions.reviewSend")}
					</Button>
				</div>
			</section>
		);
	}

	const form = (
		<form
			ref={formRef}
			data-decision-answer-form=""
			noValidate
			aria-label={t("decisions.answerLegend")}
			aria-describedby={hint ? hintId : undefined}
			className="flex flex-col gap-3"
			onSubmit={(event: FormEvent) => {
				event.preventDefault();
				send(OTHER);
			}}
		>
			{call.options.length > 0 ? (
				<DecisionOptionGrid
					options={call.options}
					// The standing pick stays marked, so changing only the note cannot be mistaken for a new pick.
					chosen={several ? ticked : standingPicks}
					// A standing "Something else" is no option's: none of them poses as the current answer.
					standsOut={standing?.choice === OTHER ? "none" : "recommended"}
					onChoose={several ? undefined : (option) => send(String(option))}
					onToggle={several ? toggle : undefined}
					blocked={new Set([...(standing?.choice !== SEVERAL && noteUnchanged ? standingPicks : []), ...(call.result?.freshness === "outdated" ? [1] : [])])}
					blockedDescriptionId={call.result?.freshness === "outdated" ? resultCurrentId : undefined}
					disabled={blockedAll}
					pending={busy && sent !== undefined && sent !== OTHER ? Number(sent) : undefined}
					recommendWhy={call.recommendWhy}
					recommendWhyShown={call.state !== "needs_you" && call.state !== "dismissed"}
					review={reviewFirstAnswer}
				/>
			) : null}
			{hint ? <p id={hintId} className="text-caption text-muted-foreground">{hint}</p> : null}
			{standing?.choice === OTHER ? <ChosenSomethingElse /> : null}
			{noteShown ? (
				<div className="flex flex-col gap-1.5">
					<Label htmlFor={`${id}-note`}>{t("decisions.noteLabel")}</Label>
					<Textarea
						ref={noteField}
						id={`${id}-note`}
						value={note}
						maxLength={1000}
						disabled={busy}
						aria-invalid={noteMissing !== undefined || undefined}
						aria-describedby={noteMissing ? noteErrorId : undefined}
						onChange={(event) => {
							setNote(event.target.value);
							writeDecisionNote(call, "page", "answer", standing && event.target.value.trim() === standing.note.trim() ? "" : event.target.value);
							if (trackWaitingDraft && call.state === "needs_you") onReviewDraftChange?.(event.target.value.trim() ? event.target.value : undefined);
							if (event.target.value.trim()) setNoteMissing(undefined);
						}}
					/>
					{noteMissing ? (
						<p id={noteErrorId} className="text-caption text-destructive">
							{noteMissing === "other" ? t("decisions.noteRequired") : t("decisions.changesRequired")}
						</p>
					) : null}
				</div>
			) : null}
			<div className="flex flex-wrap items-center gap-2">
				{several && (ticking || reviewFirstAnswer || !otherOpen) ? (
					<Button type="button" variant="primary" size="sm" data-decision-send-picks="" disabled={blockedAll || !ticking || repeatsStanding(SEVERAL)} aria-busy={(busy && sent === SEVERAL) || undefined} onClick={onFirstClick(() => send(SEVERAL))}>
						{t(reviewFirstAnswer ? "decisions.reviewChoice" : "decisions.send")}
					</Button>
				) : null}
				{ticking ? null : otherOpen && !reviewFirstAnswer ? (
					<Button type="submit" variant="primary" size="sm" disabled={blockedAll || repeatsStanding(OTHER)} aria-busy={(busy && sent === OTHER) || undefined} onClick={onFirstClick()}>
						{t("decisions.send")}
					</Button>
				) : (
					<Button type="button" variant="quiet" size="sm" disabled={busy} onClick={() => {
						if (reviewFirstAnswer) {
							openReview(OTHER);
						} else {
							setOtherOpen(true);
							setNoteAsked((count) => count + 1);
						}
					}}>
						{t("decisions.somethingElse")}
					</Button>
				)}
				{noteShown || reviewFirstAnswer ? null : (
					<Button type="button" variant="quiet" size="sm" disabled={busy} onClick={askForNote}>
						{t("decisions.addNote")}
					</Button>
				)}
				{onKeep ? (
					<Button type="button" variant="quiet" size="sm" disabled={busy} onClick={() => { clearDecisionNotes(call, "page"); onKeep(); }}>
						{t("decisions.keepAnswer")}
					</Button>
				) : null}
				{extraActions}
				{call.state === "needs_you" && !dismissing ? (
					<Button type="button" variant="quiet" size="sm" data-decision-field="dismiss" disabled={busy} className="ml-auto" onClick={() => setDismissing(true)}>
						{t("decisions.dismiss")}
					</Button>
				) : null}
			</div>
			{call.state === "needs_you" && dismissing ? (
				<div className="flex flex-col gap-2 rounded-lg bg-card px-3 py-2.5">
					<Label htmlFor={`${id}-dismiss-note`}>{t("decisions.dismissNoteLabel")}</Label>
					<Textarea id={`${id}-dismiss-note`} data-decision-field="dismiss" value={dismissNote} maxLength={1000} disabled={busy} className="min-h-12" onChange={(event) => { setDismissNote(event.target.value); writeDecisionNote(call, "page", "dismiss", event.target.value); }} />
					<div className="flex items-center gap-2">
						<Button type="button" variant="secondary" size="sm" disabled={busy || dismissUnchecked} onClick={onFirstClick(() => { clearDecisionNotes(call, "page"); onDismiss(dismissNote); })}>
							{t("decisions.dismissConfirm")}
						</Button>
						<Button type="button" variant="quiet" size="sm" disabled={busy} onClick={() => setDismissing(false)}>
							{t("decisions.cancel")}
						</Button>
					</div>
				</div>
			) : null}
		</form>
	);
	return (
		<>
			{intro}
			{form}
		</>
	);
}

function OutcomeForm({ forEntry, busy, unchecked, onRecord }: { forEntry?: string; busy: boolean; unchecked: boolean; onRecord: (text: string, link: string) => void }) {
	const { t } = useTranslation();
	const id = useId();
	const [text, setText] = useState("");
	const [link, setLink] = useState("");
	const [errors, setErrors] = useState<{ text?: string; link?: string }>({});
	// The answer this draft was written against. If another surface changes the
	// answer meanwhile, the draft stays and the person reviews the new answer
	// before recording, instead of losing what they typed.
	const [draftFor, setDraftFor] = useState(forEntry);
	useDecisionDraft(text.trim() !== "" || link.trim() !== "");
	const answerChanged = Boolean(text.trim() || link.trim()) && draftFor !== forEntry;
	const submit = (event: FormEvent) => {
		event.preventDefault();
		if (busy || unchecked) return;
		if (answerChanged) {
			setDraftFor(forEntry);
			return;
		}
		const next: { text?: string; link?: string } = {};
		const trimmed = text.trim();
		if (!trimmed || /[\r\n]/.test(trimmed)) next.text = t("decisions.outcomeRequired");
		if (link.trim() && !isWebLink(link.trim())) next.link = t("decisions.linkInvalid");
		setErrors(next);
		if (next.text || next.link) return;
		onRecord(trimmed, link.trim());
	};
	return (
		<form noValidate onSubmit={submit} className="flex flex-col gap-2 border-t border-border pt-3">
			<fieldset className="flex flex-col gap-2">
				<legend className="mb-1 text-caption font-medium text-muted-foreground">{t("decisions.outcomeLegend")}</legend>
				<div className="flex flex-col gap-1.5">
					<Label htmlFor={`${id}-text`}>{t("decisions.outcomeText")}</Label>
					<Input
						id={`${id}-text`}
						data-decision-field="outcome"
						value={text}
						maxLength={OUTCOME_MAX}
						disabled={busy}
						aria-invalid={errors.text ? true : undefined}
						aria-describedby={errors.text ? `${id}-text-error` : undefined}
						onChange={(event) => {
							if (!text.trim() && !link.trim()) setDraftFor(forEntry);
							setText(event.target.value);
						}}
					/>
					{errors.text ? <p id={`${id}-text-error`} className="text-caption text-destructive">{errors.text}</p> : null}
				</div>
				<div className="flex flex-col gap-1.5">
					<Label htmlFor={`${id}-link`}>{t("decisions.outcomeLink")}</Label>
					<Input
						id={`${id}-link`}
						type="url"
						inputMode="url"
						value={link}
						disabled={busy}
						aria-invalid={errors.link ? true : undefined}
						aria-describedby={errors.link ? `${id}-link-error` : undefined}
						onChange={(event) => setLink(event.target.value)}
					/>
					{errors.link ? <p id={`${id}-link-error`} className="text-caption text-destructive">{errors.link}</p> : null}
				</div>
			</fieldset>
			{answerChanged ? <p role="status" className="text-caption text-status-in-review-text">{t("decisions.outcomeAnswerChanged")}</p> : null}
			<div>
				<Button type="submit" variant="secondary" size="sm" disabled={busy || unchecked} aria-busy={busy || undefined} onClick={onFirstClick()}>
					{t("decisions.recordOutcome")}
				</Button>
			</div>
		</form>
	);
}

/** Overruling a decision made for the person needs a note saying what to do instead. */
function OverruleForm({ call, busy, unchecked, extraActions, onOverrule }: { call: DecisionCall; busy: boolean; unchecked: boolean; extraActions?: ReactNode; onOverrule: (note: string) => void }) {
	const { t } = useTranslation();
	const id = useId();
	const [note, setNote] = useState(() => readDecisionNotes(call, "page").overrule ?? "");
	const [missing, setMissing] = useState(false);
	useDecisionDraft(note.trim() !== "");
	const submit = (event: FormEvent) => {
		event.preventDefault();
		if (busy || unchecked) return;
		if (!note.trim()) {
			setMissing(true);
			return;
		}
		clearDecisionNotes(call, "page");
		onOverrule(note);
	};
	return (
		<form noValidate onSubmit={submit} className="flex flex-col gap-2">
			<div className="flex flex-col gap-1.5">
				<Label htmlFor={`${id}-note`}>{t("decisions.overruleLabel")}</Label>
				<Textarea
					id={`${id}-note`}
					data-decision-field="overrule"
					value={note}
					maxLength={1000}
					disabled={busy}
					aria-invalid={missing || undefined}
					aria-describedby={missing ? `${id}-error` : undefined}
					onChange={(event) => {
						setNote(event.target.value);
						writeDecisionNote(call, "page", "overrule", event.target.value);
						if (event.target.value.trim()) setMissing(false);
					}}
				/>
				{missing ? <p id={`${id}-error`} className="text-caption text-destructive">{t("decisions.noteRequired")}</p> : null}
			</div>
			<div className="flex flex-wrap items-center gap-2">
				<Button type="submit" variant="primary" size="sm" disabled={busy || unchecked} aria-busy={busy || undefined} onClick={onFirstClick()}>
					{t("decisions.overrule")}
				</Button>
				{extraActions}
			</div>
		</form>
	);
}

function RetireAction({ call, busy, onRetire }: { call: DecisionCall; busy: boolean; onRetire: (retired: boolean) => void }) {
	const { t } = useTranslation();
	return (
		<div className={cn("flex items-center gap-2")}>
			<Button type="button" variant="secondary" size="sm" disabled={busy} aria-busy={busy || undefined} onClick={onFirstClick(() => onRetire(!call.retired))}>
				{call.retired ? t("decisions.unretire") : t("decisions.retire")}
			</Button>
		</div>
	);
}
