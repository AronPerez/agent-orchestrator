import { useTranslation } from "react-i18next";
import { WandSparkles } from "@/components/app-icons";
import { cn } from "../lib/utils";
import { useDecisionAppearance } from "../stores/decision-appearance-store";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

type DecisionOptionHeadingProps = {
	label: string;
	recommended?: boolean;
	dimmed?: boolean;
	recommendWhy?: string;
	recommendWhyShown?: boolean;
	reasonId?: string;
	bylineShown?: boolean;
};

export function DecisionOptionHeading({
	label,
	recommended,
	dimmed,
	recommendWhy,
	recommendWhyShown = true,
	reasonId,
	bylineShown,
}: DecisionOptionHeadingProps) {
	const { t } = useTranslation();
	const sparkle = useDecisionAppearance((state) => state.sparkle);
	const marker = t("decisionInbox.recommended");
	const description = recommendWhy ? t("decisions.recommendedWithReason", { reason: recommendWhy }) : marker;
	const showIcon = recommended && sparkle;
	const visibleReason = recommendWhyShown ? recommendWhy : undefined;
	const caption = showIcon ? visibleReason : visibleReason ? description : marker;
	const captionDescribesChoice = !showIcon && !!visibleReason;

	return (
		<>
			<span className={cn("flex min-w-0 items-start gap-1.5 text-sm font-medium leading-snug", dimmed ? "text-muted-foreground" : "text-foreground")}>
				{showIcon ? (
					<span className="mt-0.5 inline-flex shrink-0 rounded-xs has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-ring">
						<Tooltip>
							<TooltipTrigger asChild>
								<span role="img" aria-label={marker} tabIndex={0}>
									<WandSparkles aria-hidden="true" className="size-icon-sm" />
								</span>
							</TooltipTrigger>
							<TooltipContent passEscape>{marker}</TooltipContent>
						</Tooltip>
					</span>
				) : null}
				<span className="min-w-0 break-words">{label}</span>
			</span>
			{recommended && !bylineShown && caption ? (
				<span id={captionDescribesChoice ? reasonId : undefined} className="break-words text-caption text-muted-foreground">
					{caption}
				</span>
			) : null}
			{recommended && reasonId && !captionDescribesChoice ? <span id={reasonId} hidden>{description}</span> : null}
		</>
	);
}
