import { useEffect, useId, useLayoutEffect, useRef, type RefObject } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { Check } from "@/components/app-icons";
import { pendingRemoteStatusText } from "../lib/decision-card-text";
import type { DecisionCall } from "../lib/decision-inbox";
import type { DecisionSyncStatus } from "../lib/decision-sync";
import { shortSessionName } from "./DecisionReference";
import { Button } from "./ui/button";
import { Separator } from "./ui/separator";

/** Where a standing answer went, in the words the board's cards use. */
export function answerDeliveryText(call: DecisionCall, t: TFunction): string {
	if (call.delivery === "no_session") return t("decisions.noSession");
	if (call.delivery !== "sent") return t("decisions.notDelivered");
	const session = shortSessionName(call.deliveredToName || call.deliveredTo || "");
	return t(call.deliveredFallback ? "decisions.sentToFallback" : "decisions.sentTo", { session });
}

/** True once a person's answer to this call is saved and still stands. */
export function decisionAnswerStands(call: DecisionCall): boolean {
	return !call.decided && Boolean(call.choice) && (call.state === "in_progress" || call.state === "done");
}

/** Where a saved answer is now. On its way, it says who it is going to and on which machine. */
export function savedDeliveryText(
	call: DecisionCall,
	{ sync, machine, recipientAlive, locale }: { sync: DecisionSyncStatus | undefined; machine: string; recipientAlive: boolean; locale: string },
	t: TFunction,
): string {
	const settled = call.delivery === "sent" || call.delivery === "no_session";
	if (!settled && sync?.hostId && call.hostId && call.hostId !== sync.hostId) return pendingRemoteStatusText(call.hostId, sync, Date.now(), locale, t);
	// Unless the requester is known to be alive the answer may go to someone else, so no line names who will get it.
	if (settled || !recipientAlive) return answerDeliveryText(call, t);
	return t("decisions.saved.deliveryPending", { session: shortSessionName(call.ownerSessionName || call.ownerSessionId), machine });
}

/** What the person answered: the option's name, or their own words when they chose none. */
function answerText(call: DecisionCall, t: TFunction): string {
	if (call.choice === "other") return call.note || t("decisions.somethingElse");
	return call.options[(call.option ?? 0) - 1]?.label ?? call.chosenLabel ?? "";
}

/**
 * A saved answer in one card: what was answered and, in one line, where it is
 * now. The Needs you call view shows it in place of the choices; what can still
 * be done about the answer sits below it.
 */
export function DecisionSavedCard({ call, delivery, takeFocus = false }: {
	call: DecisionCall;
	delivery: string;
	/** The answer was just sent from here: its button is gone, so focus moves to the card unless it is already somewhere else. */
	takeFocus?: boolean;
}) {
	const { t } = useTranslation();
	const id = useId();
	const title = useRef<HTMLHeadingElement>(null);
	useEffect(() => {
		if (takeFocus && (document.activeElement ?? document.body) === document.body) title.current?.focus();
	}, [takeFocus]);
	return (
		<section aria-labelledby={id} className="flex flex-col gap-3 rounded-lg bg-card p-4">
			<h3 ref={title} id={id} tabIndex={-1} className="flex items-center gap-2 text-subtitle font-semibold text-foreground">
				<span aria-hidden="true" className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-success/15 text-success">
					<Check className="size-icon-md" />
				</span>
				{t("decisions.saved.title")}
			</h3>
			<Separator />
			<p className="whitespace-pre-wrap break-words text-sm font-medium text-foreground">{answerText(call, t)}</p>
			{call.note && call.choice !== "other" ? <p className="whitespace-pre-wrap break-words text-control text-foreground">{call.note}</p> : null}
			<p data-decision-receipt="" className="break-words text-xs text-muted-foreground">{delivery}</p>
		</section>
	);
}

export type DecisionContinue = {
	/** Opens the next waiting call. */
	open: () => void;
	/** True while a Continue that had the focus is being replaced: the card is drawn elsewhere once the outcome is recorded. */
	hadFocus: RefObject<boolean>;
};

/** At the right end of the row below a saved answer's card: goes on from a question that was kept open. */
export function DecisionContinueButton({ onward: { open, hadFocus } }: { onward: DecisionContinue }) {
	const { t } = useTranslation();
	const button = useRef<HTMLButtonElement>(null);
	useLayoutEffect(() => {
		const own = button.current;
		if (hadFocus.current) own?.focus();
		return () => { hadFocus.current = own !== null && document.activeElement === own; };
	}, [hadFocus]);
	return (
		<Button ref={button} type="button" variant="secondary" size="sm" className="ml-auto" onClick={(event) => {
			// In a narrow window this appears where Send was: the second click of a double click there is not meant for it.
			if (event.detail < 2) open();
		}}>
			{t("decisions.saved.continue")}
		</Button>
	);
}
