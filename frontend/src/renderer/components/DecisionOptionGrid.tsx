import { useId } from "react";
import { useTranslation } from "react-i18next";
import { Check, LoaderCircle } from "@/components/app-icons";
import type { DecisionCall } from "../lib/decision-inbox";
import { onFirstClick } from "../lib/first-click";
import { cn } from "../lib/utils";
import { DecisionOptionHeading } from "./DecisionOptionHeading";
import { Button } from "./ui/button";
import { Checkbox } from "./ui/checkbox";

type DecisionOption = DecisionCall["options"][number];

// Columns follow the width of the answer's own column, not the window's: beside
// the board it is narrow and the options stack; with room they sit side by
// side, as they do whenever the request's details have their own column. Four
// fall to two by two before they stack.
const COLUMNS: Record<number, string> = {
	2: "@md/decision-answer:grid-cols-2 decision-wide:grid-cols-2",
	3: "@md/decision-answer:grid-cols-3 decision-wide:grid-cols-3",
	4: "@md/decision-answer:grid-cols-2 decision-wide:grid-cols-2 @2xl/decision-answer:grid-cols-4 decision-wide:@2xl/decision-answer:grid-cols-4",
};

/**
 * A call's options side by side in one surface, so they can be compared at a
 * glance. With `onChoose` each option carries its own button and one click
 * answers. With `onToggle` each carries a box instead, several can be ticked
 * and something else sends them. With neither the options are read only, as
 * for a call that is closed. The recommended option stands out until there is
 * a pick; then the pick does. Among boxes only the ticked ones stand out.
 */
export function DecisionOptionGrid({
	options,
	chosen,
	onChoose,
	onToggle,
	blocked,
	disabled,
	pending,
	standsOut = "recommended",
	recommendWhy,
	recommendWhyShown = true,
	review = false,
	blockedDescriptionId,
}: {
	options: readonly DecisionOption[];
	/** One-based positions of the standing or final picks, or of the ticked boxes. They stay marked while the options can be chosen again. */
	chosen?: number | readonly number[];
	/** Left out, the options are shown without buttons. */
	onChoose?: (option: number) => void;
	/** Given in place of `onChoose`, each option has a box that ticks and unticks it. */
	onToggle?: (option: number) => void;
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
	/** Choosing opens a review step instead of answering, and the buttons say so. */
	review?: boolean;
	blockedDescriptionId?: string;
}) {
	const { t } = useTranslation();
	const id = useId();
	const picks = typeof chosen === "number" ? [chosen] : (chosen ?? []);
	return (
		<ul
			aria-label={t("decisions.options")}
			data-options={options.length}
			className={cn("grid grid-cols-1 gap-px overflow-hidden rounded-lg border border-border bg-border", COLUMNS[options.length])}
		>
			{options.map((option, index) => {
				const position = index + 1;
				const isChosen = picks.includes(position);
				// The other options fade only once the pick is final; while they can still be chosen they stay readable.
				const dimmed = picks.length > 0 && !isChosen && !onChoose && !onToggle;
				const sending = pending === position;
				// The reason is part of what the recommended option's button says, beside what it leads to.
				const reasonId = option.recommended && recommendWhy ? `${id}-reason` : undefined;
				const consequenceId = option.consequence ? `${id}-consequence-${position}` : undefined;
				return (
					<li
						key={`${position}:${option.label}`}
						data-chosen={isChosen || undefined}
						data-dimmed={dimmed || undefined}
						className={cn("flex min-w-0 flex-col gap-1 bg-card p-4", (picks.length === 0 && !onToggle ? option.recommended && standsOut === "recommended" : isChosen) && "bg-interactive-hover")}
					>
						<DecisionOptionHeading
							label={option.label}
							dimmed={dimmed}
							recommended={option.recommended}
							recommendWhy={recommendWhy}
							recommendWhyShown={recommendWhyShown}
							reasonId={reasonId}
						/>
						{option.consequence ? <span id={consequenceId} className="mt-0.5 flex-1 break-words text-control leading-normal text-muted-foreground">{option.consequence}</span> : null}
						{isChosen && !onToggle ? (
							<span className="mt-1 flex items-center gap-1 text-caption font-medium text-foreground">
								<Check aria-hidden="true" className="size-icon-sm" />
								{t("decisions.chosen")}
							</span>
						) : null}
						{onToggle ? (
							<label className="mt-2 flex min-h-control-sm items-center gap-2 self-start text-control font-medium text-foreground">
								<Checkbox
									checked={isChosen}
									disabled={disabled}
									aria-label={t("decisions.chooseOption", { option: option.label })}
									aria-describedby={[consequenceId, reasonId].filter(Boolean).join(" ") || undefined}
									onCheckedChange={() => onToggle(position)}
								/>
								{t(isChosen ? "decisions.chosen" : "decisions.choose")}
							</label>
						) : onChoose ? (
							<Button
								type="button"
								size="sm"
								variant={option.recommended ? "primary" : "secondary"}
								className="mt-2 self-start"
								disabled={disabled || blocked?.has(position)}
								aria-busy={sending || undefined}
								aria-label={t(review ? (option.recommended ? "decisions.reviewOptionRecommended" : "decisions.reviewOption") : "decisions.chooseOption", { option: option.label })}
								// Two options may share a label; what each leads to tells them apart.
								aria-describedby={[consequenceId, reasonId, blocked?.has(position) ? blockedDescriptionId : undefined].filter(Boolean).join(" ") || undefined}
								onClick={onFirstClick(() => onChoose(position))}
							>
								{sending ? <LoaderCircle aria-hidden="true" className="size-icon-sm animate-spin motion-reduce:animate-none" /> : null}
								{t(review ? "decisions.reviewChoice" : "decisions.choose")}
							</Button>
						) : null}
					</li>
				);
			})}
		</ul>
	);
}
