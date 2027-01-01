import { LoaderCircle } from "@/components/app-icons";
import { useId, useState } from "react";
import { Trans, useTranslation } from "react-i18next";
import type { DecisionAnswerHold } from "../lib/decision-answer-guard";
import { decisionOptionRequiresNote, type DecisionInboxAnswer, type DecisionInboxEntry } from "../lib/decision-inbox";
import { clearDecisionNotes, readDecisionNotes, writeDecisionNote } from "../lib/decision-note-drafts";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";
import { Input } from "./ui/input";
import { MutedLabel } from "./ui/compact-fields";
import { VALUES_AS_TYPED } from "../lib/values-as-typed";

type DecisionInboxProps = {
	entries: DecisionInboxEntry[];
	isLoading: boolean;
	loadFailed: boolean;
	pending?: DecisionInboxAnswer;
	answerError?: Omit<DecisionInboxAnswer, "option"> & { message: string };
	onAnswer: (entry: DecisionInboxEntry, option: number, note?: string) => void;
	onRetry: () => void;
	/** Calls whose durable announcement is unread (or was when the panel opened). */
	unreadCallIds?: ReadonlySet<string>;
	/** `${sourceHostId}:${callId}` → why that call's answer cannot be sent (shared with the Decisions page). */
	held?: ReadonlyMap<string, DecisionAnswerHold>;
	/**
	 * Opens a call's full view. With it, a call this computer can open shows as a short card:
	 * the recommendation, one button that takes it, and Open. Other calls keep every option.
	 */
	onOpen?: (entry: DecisionInboxEntry) => void;
	canOpen?: (entry: DecisionInboxEntry) => boolean;
};

function sameCall(entry: DecisionInboxEntry, target?: { sourceHostId: string; callId: string }): boolean {
	return target?.sourceHostId === entry.sourceHostId && target.callId === entry.call.id;
}

export function DecisionInbox({
	entries,
	isLoading,
	loadFailed,
	pending,
	answerError,
	onAnswer,
	onRetry,
	unreadCallIds,
	held,
	onOpen,
	canOpen,
}: DecisionInboxProps) {
	const { t } = useTranslation();
	// Notes are kept by call: a call can move from a linked machine's list to this computer's
	// while one is being typed, and the text stays with it.
	const [notes, setNotes] = useState<Record<string, string>>({});

	if (entries.length === 0 && !isLoading && !loadFailed) return null;

	return (
		<section aria-label={t("decisionInbox.title")} className="border-b border-border bg-surface" role="group">
			{loadFailed ? (
				<div className="flex items-center justify-between gap-2 px-3 py-2 text-caption text-error" role="alert">
					<span>{t("decisionInbox.loadFailed")}</span>
					<Button onClick={onRetry} size="xs" type="button" variant="link">{t("notify.retry")}</Button>
				</div>
			) : null}
			{isLoading && entries.length === 0 ? (
				<div className="flex items-center gap-2 px-3 py-3 text-caption text-muted-foreground">
					<LoaderCircle className="size-icon-sm animate-spin" aria-hidden="true" />
					{t("decisionInbox.loading")}
				</div>
			) : null}
			{entries.map((entry) => {
				const { call } = entry;
				const noteKey = JSON.stringify([call.id, call.hostId, call.state, call.standingEntryId, call.title, call.context, call.options, call.reference]);
				const savedNote = readDecisionNotes(call, "bell").answer ?? "";
				const currentNote = notes[noteKey] ?? savedNote;
				const callKey = `${entry.sourceHostId}:${call.id}`;
				const callPending = sameCall(entry, pending);
				const error = sameCall(entry, answerError) ? answerError?.message : undefined;
				const unread = unreadCallIds?.has(call.id) ?? false;
				// An answer in flight or possibly recorded unseen holds every choice.
				const hold = held?.get(callKey);
				const disabled = Boolean(pending) || hold !== undefined;
				// A call this computer can open shows short, with Open for the rest.
				// A card that holds unsent text stays full, so the text stays where it was typed; it turns short once empty.
				const openShort = canOpen?.(entry) && !currentNote.trim() ? onOpen : undefined;
				return (
					<article
						className={cn("border-t border-border px-3 py-3 first:border-t-0", unread && "bg-interactive-hover")}
						key={`${entry.sourceHostId}:${call.id}`}
						role="listitem"
					>
						{unread ? <span className="sr-only">{t("decisionInbox.unread")}</span> : null}
						<p className="text-caption font-medium text-status-needs-you">
							{call.projectName ? t("decisionInbox.neededForProject", { project: call.projectName }) : t("decisionInbox.needed")}
						</p>
						{openShort ? (
							<ShortCard entry={entry} disabled={disabled} pendingOption={callPending ? pending?.option : undefined} onAnswer={onAnswer} onOpen={openShort} />
						) : <>
						<h3 className="mt-1 text-control font-medium leading-snug text-foreground">{call.title}</h3>
						<p className="mt-1 whitespace-pre-wrap text-caption leading-relaxed text-muted-foreground">{call.context}</p>
						<p className="mt-1.5 truncate text-caption text-passive">
							{call.ownerSessionName} · {call.machineLabel || entry.sourceHostLabel}
						</p>
						<div className="mt-2.5 grid gap-2">
							{call.options.map((option, index) => {
								const optionNumber = index + 1;
								const isPendingOption = callPending && pending?.option === optionNumber;
								const descriptionId = `decision-${call.id}-option-${optionNumber}`;
								// The recommended option's button also says why it is recommended.
								const reasonId = option.recommended && call.recommendWhy ? `${descriptionId}-reason` : undefined;
								const describedBy = [option.consequence ? descriptionId : undefined, reasonId].filter(Boolean).join(" ") || undefined;
								const noteId = `${descriptionId}-note`;
								const requiresNote = decisionOptionRequiresNote(call, optionNumber);
								const note = currentNote;
								return (
									<div className="min-w-0" key={`${call.id}:${optionNumber}`}>
										{requiresNote ? (
											<form
												onSubmit={(event) => {
													event.preventDefault();
													const trimmedNote = note.trim();
													if (trimmedNote) { clearDecisionNotes(call, "bell"); onAnswer(entry, optionNumber, trimmedNote); }
												}}
											>
												<MutedLabel size="caption" className="mb-1.5" htmlFor={noteId}>{t("workbench.changes")}</MutedLabel>
												<Input
													autoComplete="off"
													disabled={disabled}
													id={noteId}
													onChange={(event) => { writeDecisionNote(call, "bell", "answer", event.target.value); setNotes((current) => ({ ...current, [noteKey]: event.target.value })); }}
													value={note}
												/>
												<Button
													aria-describedby={describedBy}
													className="mt-2 w-full min-w-0 justify-start"
													disabled={disabled || !note.trim()}
													size="sm"
													type="submit"
													variant={option.recommended ? "accent" : "secondary"}
												>
													{isPendingOption ? <LoaderCircle className="size-icon-sm shrink-0 animate-spin" aria-hidden="true" /> : null}
													<span className="truncate">{option.label}</span>
												</Button>
											</form>
										) : (
											<Button
												aria-describedby={describedBy}
												className="w-full min-w-0 justify-start"
												disabled={disabled}
												onClick={() => { clearDecisionNotes(call, "bell"); onAnswer(entry, optionNumber); }}
												size="sm"
												type="button"
												variant={option.recommended ? "accent" : "secondary"}
											>
												{isPendingOption ? <LoaderCircle className="size-icon-sm shrink-0 animate-spin" aria-hidden="true" /> : null}
												<span className="truncate">{option.label}</span>
												{option.recommended ? <span className="ml-auto shrink-0 text-caption opacity-75">{t("decisionInbox.recommended")}</span> : null}
											</Button>
										)}
										{option.consequence ? <p className="mt-1 px-1 text-caption leading-snug text-muted-foreground" id={descriptionId}>{option.consequence}</p> : null}
										{option.recommended && call.recommendWhy ? (
											<p id={reasonId} className="mt-0.5 px-1 text-caption leading-snug text-muted-foreground">{t("decisions.recommendedWithReason", { reason: call.recommendWhy })}</p>
										) : null}
									</div>
								);
							})}
						</div>
						</>}
						{error ? <p className="mt-2 text-caption text-error" role="alert">{error}</p> : null}
						{hold === "unconfirmed" ? (
							<p className="mt-2 flex flex-wrap items-center gap-x-2 text-caption text-status-in-review-text" role="status">
								<span>{t("decisions.answerUnconfirmed")}</span>
								<Button onClick={onRetry} size="xs" type="button" variant="link">{t("decisions.checkAgain")}</Button>
							</p>
						) : null}
					</article>
				);
			})}
		</section>
	);
}

/**
 * A waiting call in short: what is asked, what is recommended, one button that
 * takes the recommendation, and Open for the full view with the other options.
 * The button opens the call instead of sending when the recommendation needs a
 * note, or when the call takes several options.
 */
function ShortCard({ entry, disabled, pendingOption, onAnswer, onOpen }: {
	entry: DecisionInboxEntry;
	disabled: boolean;
	pendingOption?: number;
	onAnswer: (entry: DecisionInboxEntry, option: number, note?: string) => void;
	onOpen: (entry: DecisionInboxEntry) => void;
}) {
	const { t } = useTranslation();
	const { call } = entry;
	const index = call.options.findIndex((option) => option.recommended);
	const recommended = index >= 0 ? call.options[index] : undefined;
	const others = recommended ? call.options.length - 1 : 0;
	const sending = recommended !== undefined && pendingOption === index + 1;
	const recommendationId = useId();
	return (
		<>
			<h3 className="mt-1 text-control font-medium leading-snug text-foreground">
				<Button type="button" variant="link-quiet" onClick={() => onOpen(entry)}>{call.title}</Button>
			</h3>
			{recommended ? (
				<p id={recommendationId} className="mt-1 line-clamp-2 text-caption leading-relaxed text-muted-foreground">
					<Trans {...VALUES_AS_TYPED} i18nKey="decisions.needsYou.recommended" values={{ option: recommended.label }} components={{ option: <span className="font-medium text-foreground" /> }} />
					{call.recommendWhy ? ` · ${call.recommendWhy}` : null}
				</p>
			) : null}
			<p className="mt-1.5 truncate text-caption text-passive">
				{call.ownerSessionName} · {call.machineLabel || entry.sourceHostLabel}
			</p>
			<div className="mt-2.5 flex min-w-0 items-center gap-2">
				{recommended ? (
					<Button
						type="button"
						size="sm"
						variant="accent"
						className="min-w-0 justify-start"
						disabled={disabled}
						aria-busy={sending || undefined}
						// The button names only the option; the line above says it is recommended and why.
						aria-describedby={recommendationId}
						onClick={() => call.choose === "several" || decisionOptionRequiresNote(call, index + 1) ? onOpen(entry) : onAnswer(entry, index + 1)}
					>
						{sending ? <LoaderCircle className="size-icon-sm shrink-0 animate-spin" aria-hidden="true" /> : null}
						<span className="truncate">{recommended.label}</span>
					</Button>
				) : null}
				<Button type="button" size="sm" variant="secondary" className="ml-auto shrink-0" onClick={() => onOpen(entry)}>
					{others > 0 ? t("decisionInbox.openWithOthers", { count: others }) : t("decisionInbox.open")}
				</Button>
			</div>
		</>
	);
}
