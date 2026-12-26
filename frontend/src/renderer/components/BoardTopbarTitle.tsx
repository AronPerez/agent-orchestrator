import { useState } from "react";
import { useTruncatedText } from "../hooks/useTruncatedText";
import { cn } from "../lib/utils";
import { PageTopbarTitle } from "./PageTopbar";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

/** Only the machine's name may shorten; the tooltip then gives the title in full. */
export function BoardTopbarTitle({ label, hostLabel = "" }: { label: string; hostLabel?: string }) {
	const { ref, isTruncated } = useTruncatedText<HTMLSpanElement>(hostLabel);
	const [hinted, setHinted] = useState(false);
	return (
		<Tooltip open={hinted && isTruncated} onOpenChange={setHinted}>
			<TooltipTrigger asChild>
				<PageTopbarTitle as="h1" className="outline-offset-2" data-testid="board-topbar-label" tabIndex={isTruncated ? 0 : -1}>
					{/* oxlint-disable-next-line shadcn/no-arbitrary-values -- The bar drags the macOS window and hover never reaches a drag area; Tailwind has no utility for the drag region. */}
					<span className={cn("flex", isTruncated && "[-webkit-app-region:no-drag]")}>
						<span className="shrink-0">{label}</span>
						{hostLabel ? <span className="truncate text-muted-foreground" ref={ref}>· {hostLabel}</span> : null}
					</span>
				</PageTopbarTitle>
			</TooltipTrigger>
			<TooltipContent side="bottom">{label} · {hostLabel}</TooltipContent>
		</Tooltip>
	);
}
