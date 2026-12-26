import { memo, useRef } from "react";
import { useTranslation } from "react-i18next";
import { Trash2, X } from "@/components/app-icons";
import { useSwipeToDismiss } from "../../hooks/useSwipeToDismiss";
import type { NotificationDTO } from "../../lib/notifications";
import { cn } from "../../lib/utils";
import { Button } from "../ui/button";
import { SwarmStandingLabel } from "./SwarmStandingLabel";
import { swarmClock, swarmDay } from "./swarm-history";

/** `stock` is what the service titles a goal with no words, which the label already says. */
const ENDINGS = {
	done: { standing: "finished", stock: "Finished" },
	failed: { standing: "failed", stock: "Failed" },
	stopped: { standing: "stopped", stock: "Stopped" },
} as const;

/**
 * A swarm's ending in the bell, in both its styles: how it ended, where and
 * when, the goal, and one line about it. The whole row opens the swarm's page.
 */
export const SwarmNotificationRow = memo(function SwarmNotificationRow({
	highlighted,
	notification,
	onOpen,
	onClear,
	clearing,
	clearDisabled,
	hostLabel,
	projectName,
	revamp,
}: {
	highlighted: boolean;
	notification: NotificationDTO;
	onOpen: () => void;
	onClear: () => Promise<boolean>;
	clearing: boolean;
	clearDisabled: boolean;
	hostLabel?: string;
	projectName?: string;
	/** The Notifications preview's rows: a trash button and an unread dot. */
	revamp: boolean;
}) {
	const { t, i18n } = useTranslation();
	const rowRef = useRef<HTMLDivElement>(null);
	useSwipeToDismiss(rowRef, onClear, !clearDisabled, { fade: !revamp });

	const { standing, stock } = ENDINGS[notification.swarmState ?? "done"];
	const goal = notification.title === stock ? "" : notification.title;
	// The body is the state's word, then the line this row shows.
	const said = notification.body.split("\n")[1] ?? "";
	const line = said === "Session deleted" ? t("swarm.worker.sessionDeleted") : said;
	const at = notification.createdAt;
	const where = [hostLabel, projectName, swarmDay(at, new Date(), i18n.language, t), swarmClock(at, i18n.language)].filter(Boolean).join(" · ");
	const ClearIcon = revamp ? Trash2 : X;

	return (
		<div ref={rowRef} className={cn("@container touch-pan-y select-none", !revamp && "border-b border-border last:border-b-0")} role="listitem">
			<div
				className={cn(
					"group/session-row relative flex min-w-0 flex-col gap-1.5 py-2.5 text-left hover:bg-interactive-hover focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring/60",
					revamp ? "rounded-lg px-2" : "px-3.5",
					highlighted && !revamp && "bg-interactive-hover",
				)}
				onClick={onOpen}
				onKeyDown={(event) => {
					if (event.target !== event.currentTarget || (event.key !== "Enter" && event.key !== " ")) return;
					event.preventDefault();
					onOpen();
				}}
				role="button"
				tabIndex={0}
			>
				<span className="flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
					<SwarmStandingLabel standing={standing} />
					<span
						className={cn(
							"peer absolute right-1 top-1.5",
							!clearing && "pointer-events-none opacity-0 group-hover/session-row:pointer-events-auto group-hover/session-row:opacity-100 focus-within:pointer-events-auto focus-within:opacity-100 [@media(hover:none)]:pointer-events-auto [@media(hover:none)]:opacity-100",
						)}
					>
						<Button
							loading={clearing}
							aria-label={t("notify.clearOne", { title: hostLabel ? `${hostLabel}: ${notification.title}` : notification.title })}
							title=""
							disabled={clearDisabled}
							onClick={(event) => {
								event.stopPropagation();
								void onClear();
							}}
							onKeyDown={(event) => event.stopPropagation()}
							size="icon-xs"
							type="button"
							variant="quiet"
						>
							<ClearIcon aria-hidden="true" className="size-icon-sm" />
						</Button>
					</span>
					{/* In a narrow list, where and when takes its own line, so the time is not cut off.
					    Beside the standing it gives its corner to Clear, as the other rows' time does. */}
					<span
						className={cn(
							"flex min-w-0 items-center gap-1.5 @max-xs:basis-full",
							clearing ? "@xs:invisible" : "@xs:peer-focus-within:invisible @xs:group-hover/session-row:invisible @xs:[@media(hover:none)]:invisible",
						)}
					>
						<span className="truncate text-xs text-muted-foreground">{where}</span>
						{revamp && highlighted ? <span aria-hidden="true" className="size-1.5 shrink-0 rounded-full bg-status-working" data-unread-dot="" /> : null}
					</span>
				</span>
				{goal ? <span className={cn("break-words text-sm text-foreground", highlighted && "font-medium")}>{goal}</span> : null}
				{line ? <p className="line-clamp-2 break-words text-xs text-muted-foreground">{line}</p> : null}
			</div>
		</div>
	);
});
