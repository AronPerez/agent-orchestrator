import { useEffect, useId, useLayoutEffect, useRef, type RefObject } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { Check } from "@/components/app-icons";
import { pendingRemoteStatusText } from "../lib/decision-card-text";
import type { DecisionCall } from "../lib/decision-inbox";
import type { DecisionSyncStatus } from "../lib/decision-sync";
import { onFirstClick } from "../lib/first-click";
import { shortSessionName } from "./DecisionReference";
import { Button } from "./ui/button";
import { Separator } from "./ui/separator";

export function answerDeliveryText(call: DecisionCall, t: TFunction): string {
	if (call.delivery === "no_session") return t("decisions.noSession");
	if (call.delivery !== "sent") return t("decisions.notDelivered");
	const session = shortSessionName(call.deliveredToName || call.deliveredTo || "");
	return t(call.deliveredFallback ? "decisions.sentToFallback" : "decisions.sentTo", { session });
}

export function decisionAnswerStands(call: DecisionCall): boolean {
	return !call.decided && Boolean(call.choice) && (call.state === "in_progress" || call.state === "done");
}

export function savedDeliveryText(
	call: DecisionCall,
	{ sync, servingHostId, machine, recipientAlive, locale }: { sync: DecisionSyncStatus | undefined; servingHostId: string | undefined; machine: string; recipientAlive: boolean; locale: string },
	t: TFunction,
): string {
	const settled = call.delivery === "sent" || call.delivery === "no_session";
	// A finished question's answer is not sent any more, so the card has no delivery line. Empty, not
	// undefined: the card itself stays.
	if (!settled && call.state === "done") return "";
	if (!settled && servingHostId && call.hostId && call.hostId !== servingHostId) return sync ? pendingRemoteStatusText(call.hostId, sync, Date.now(), locale, t) : t("decisions.card.notDeliveredWaiting", { machine });
	if (settled || !recipientAlive) return answerDeliveryText(call, t);
	return t("decisions.saved.deliveryPending", { session: shortSessionName(call.ownerSessionName || call.ownerSessionId), machine });
}

/** The labels of a several-option answer, in the call's order; none for any other answer. */
function severalLabels(call: DecisionCall): string[] {
	return call.choice === "several" ? (call.chosenOptions ?? []).map((position) => call.options[position - 1]?.label ?? String(position)) : [];
}

function answerText(call: DecisionCall, t: TFunction): string {
	if (call.choice === "other") return call.note || t("decisions.somethingElse");
	return call.options[(call.option ?? 0) - 1]?.label ?? call.chosenLabel ?? "";
}

export function DecisionSavedCard({ call, delivery, stoppedOwner = false, takeFocus = false, hadFocus }: {
	call: DecisionCall;
	delivery: string;
	stoppedOwner?: boolean;
	takeFocus?: boolean;
	hadFocus?: RefObject<string | undefined>;
}) {
	const { t } = useTranslation();
	const id = useId();
	const title = useRef<HTMLHeadingElement>(null);
	const several = severalLabels(call);
	useLayoutEffect(() => {
		const own = title.current;
		if (hadFocus?.current === call.id && document.activeElement === document.body) own?.focus();
		return () => { if (hadFocus) hadFocus.current = own !== null && document.activeElement === own ? call.id : undefined; };
	}, [call.id, hadFocus]);
	useEffect(() => {
		if (takeFocus && (document.activeElement ?? document.body) === document.body) title.current?.focus();
	}, [takeFocus]);
	return (
		<section aria-labelledby={id} className="flex flex-col gap-3 rounded-lg bg-card p-4">
			<h3 ref={title} id={id} data-decision-saved-title="" tabIndex={-1} className="flex items-center gap-2 text-subtitle font-semibold text-foreground">
				<span aria-hidden="true" className="inline-flex size-5 shrink-0 items-center justify-center rounded-full bg-success/15 text-success">
					<Check className="size-icon-md" />
				</span>
				{t("decisions.saved.title")}
			</h3>
			<Separator />
			{several.length > 0 ? (
				<ul className="flex flex-col gap-1">
					{several.map((label, index) => (
						<li key={`${index}:${label}`} className="flex items-start gap-2 text-sm font-medium text-foreground">
							<Check aria-hidden="true" className="mt-0.5 size-icon-sm shrink-0" />
							<span className="min-w-0 break-words">{label}</span>
						</li>
					))}
				</ul>
			) : <p className="whitespace-pre-wrap break-words text-sm font-medium text-foreground">{answerText(call, t)}</p>}
			{call.note && call.choice !== "other" ? <p className="whitespace-pre-wrap break-words text-control text-foreground">{call.note}</p> : null}
			{delivery ? <p data-decision-receipt="" className="break-words text-xs text-muted-foreground">{delivery}</p> : null}
			{stoppedOwner ? <p className="break-words text-xs text-muted-foreground">{t("moveSession.notResumed")}</p> : null}
		</section>
	);
}

export type DecisionContinue = {
	open: () => void;
	hadFocus: RefObject<boolean>;
};

export function DecisionContinueButton({ onward: { open, hadFocus } }: { onward: DecisionContinue }) {
	const { t } = useTranslation();
	const button = useRef<HTMLButtonElement>(null);
	useLayoutEffect(() => {
		const own = button.current;
		if (hadFocus.current) own?.focus();
		return () => { hadFocus.current = own !== null && document.activeElement === own; };
	}, [hadFocus]);
	return (
		<Button ref={button} type="button" variant="secondary" size="sm" className="ml-auto" onClick={onFirstClick(open)}>
			{t("decisions.saved.continue")}
		</Button>
	);
}
