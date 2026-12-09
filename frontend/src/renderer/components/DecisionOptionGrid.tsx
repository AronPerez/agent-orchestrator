import { useId } from "react";
import { useTranslation } from "react-i18next";
import { Check, LoaderCircle } from "@/components/app-icons";
import type { DecisionCall } from "../lib/decision-inbox";
import { cn } from "../lib/utils";
import { Button } from "./ui/button";

type DecisionOption = DecisionCall["options"][number];

// Columns follow the decision view's own width, not the window's: beside the
// board the view is narrow and the options stack; filling the page they sit
// side by side. Four fall to two by two before they stack.
const COLUMNS: Record<number, string> = {
	2: "@md/decision:grid-cols-2",
	3: "@md/decision:grid-cols-3",
	4: "@md/decision:grid-cols-2 @2xl/decision:grid-cols-4",
};

/**
 * A call's options side by side in one surface, so they can be compared at a
 * glance. With `onChoose` each option carries its own button and one click
 * answers; without it the options are read only, as for a call that is closed.
 * The recommended option stands out until there is a pick; then the pick does.
 */
export function DecisionOptionGrid({
	options,
	chosen,
	onChoose,
	blocked,
	disabled,
	pending,
	standsOut = "recommended",
	recommendWhy,
	recommendWhyShown = true,
}: {
	options: readonly DecisionOption[];
	/** One-based position of the standing or final pick. It stays marked while the options can be chosen again. */
	chosen?: number;
	/** Left out, the options are shown without buttons. */
	onChoose?: (option: number) => void;
	/** One-based positions that cannot be chosen, such as a standing pick that would only be sent again. */
	blocked?: ReadonlySet<number>;
	disabled?: boolean;
	/** One-based position of the option being sent. */
	pending?: number;
	/** Which option stands out before there is a pick: the recommended one, or none when the standing answer is not an option. */
	standsOut?: "recommended" | "none";
	/** Why the recommended option is recommended. Its button is always described by it. */
	recommendWhy?: string;
	/** False where another line on the page already shows the reason: it is then kept out of sight, for the description only. */
	recommendWhyShown?: boolean;
}) {
	const { t } = useTranslation();
	const id = useId();
	return (
		<ul
			aria-label={t("decisions.options")}
			data-options={options.length}
			className={cn("grid grid-cols-1 gap-px overflow-hidden rounded-lg border border-border bg-border", COLUMNS[options.length])}
		>
			{options.map((option, index) => {
				const position = index + 1;
				const isChosen = chosen === position;
				// The other options fade only once the pick is final; while they can still be chosen they stay readable.
				const dimmed = chosen !== undefined && !isChosen && !onChoose;
				const sending = pending === position;
				// The reason is part of what the recommended option's button says, beside what it leads to.
				const reasonId = option.recommended && recommendWhy ? `${id}-reason` : undefined;
				const consequenceId = option.consequence ? `${id}-consequence-${position}` : undefined;
				return (
					<li
						key={`${position}:${option.label}`}
						data-chosen={isChosen || undefined}
						data-dimmed={dimmed || undefined}
						className={cn("flex min-w-0 flex-col gap-1 bg-card px-3 py-2.5", (chosen === undefined ? option.recommended && standsOut === "recommended" : isChosen) && "bg-interactive-hover")}
					>
						<span className={cn("break-words text-sm font-medium leading-snug text-foreground", dimmed && "text-muted-foreground")}>{option.label}</span>
						{option.recommended ? (
							<span id={recommendWhyShown ? reasonId : undefined} className="break-words text-caption text-muted-foreground">
								{recommendWhy && recommendWhyShown ? t("decisions.recommendedWithReason", { reason: recommendWhy }) : t("decisionInbox.recommended")}
							</span>
						) : null}
						{reasonId && !recommendWhyShown ? <span id={reasonId} hidden>{t("decisions.recommendedWithReason", { reason: recommendWhy })}</span> : null}
						{option.consequence ? <span id={consequenceId} className="flex-1 break-words text-caption leading-relaxed text-muted-foreground">{option.consequence}</span> : null}
						{isChosen ? (
							<span className="mt-1 flex items-center gap-1 text-caption font-medium text-foreground">
								<Check aria-hidden="true" className="size-icon-sm" />
								{t("decisions.chosen")}
							</span>
						) : null}
						{onChoose ? (
							<Button
								type="button"
								size="sm"
								variant={option.recommended ? "primary" : "secondary"}
								className="mt-1.5 self-start"
								disabled={disabled || blocked?.has(position)}
								aria-busy={sending || undefined}
								aria-label={t("decisions.chooseOption", { option: option.label })}
								// Two options may share a label; what each leads to tells them apart.
								aria-describedby={[consequenceId, reasonId].filter(Boolean).join(" ") || undefined}
								onClick={() => onChoose(position)}
							>
								{sending ? <LoaderCircle aria-hidden="true" className="size-icon-sm animate-spin motion-reduce:animate-none" /> : null}
								{t("decisions.choose")}
							</Button>
						) : null}
					</li>
				);
			})}
		</ul>
	);
}
