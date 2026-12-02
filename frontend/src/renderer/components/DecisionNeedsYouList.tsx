import { useId } from "react";
import { Trans, useTranslation } from "react-i18next";
import type { DecisionCall } from "../lib/decision-inbox";
import { waitingCalls } from "../lib/decision-queue";
import { formatTimeCompact } from "../lib/format-time";
import { shortSessionName } from "./DecisionReference";
import { Button } from "./ui/button";

/**
 * Every call that waits on the person, across all projects, the one that has
 * waited longest first: what they came to the page to do, each one click from
 * its full view. With nothing waiting it says so, and how many answered calls
 * are still in progress (not that agents are working on them: some may have no
 * session to deliver to).
 */
export function DecisionNeedsYouList({
	calls,
	onOpen,
	onShowBoard,
}: {
	/** The board's calls; the list keeps the waiting ones. */
	calls: readonly DecisionCall[];
	onOpen: (callId: string) => void;
	onShowBoard: () => void;
}) {
	const { t } = useTranslation();
	const listId = useId();
	const waiting = waitingCalls(calls);
	if (waiting.length === 0) {
		const working = calls.filter((call) => call.state === "in_progress").length;
		return (
			<div className="flex flex-col items-center gap-2 px-6 py-16 text-center">
				<h2 className="text-heading-sm font-medium text-foreground">{t("decisions.nothingNeedsYou")}</h2>
				{working > 0 ? <p className="text-sm text-muted-foreground">{t("decisions.needsYou.working", { count: working })}</p> : null}
				<Button size="sm" variant="secondary" className="mt-2" onClick={onShowBoard}>{t("decisions.needsYou.toBoard")}</Button>
			</div>
		);
	}
	return (
		<ul aria-label={t("decisions.needsYou.listLabel")} className="mx-auto w-full max-w-3xl divide-y divide-border px-(--space-4_5) py-2">
			{waiting.map((call) => {
				const recommended = call.options.find((option) => option.recommended);
				const detailsId = `${listId}-${call.id}`;
				const project = call.projectName || call.projectId;
				const asker = shortSessionName(call.ownerSessionName || call.ownerSessionId);
				const raised = t("decisions.raisedAt", { time: formatTimeCompact(call.raisedAt) });
				return (
					<li key={call.id} data-decision-needs-you={call.id} className="flex items-center gap-4 py-3">
						<div className="flex min-w-0 flex-1 flex-col gap-0.5">
							<p className="text-md font-medium leading-snug text-foreground">{call.title}</p>
							<p className="flex flex-wrap items-baseline gap-x-1.5 text-sm text-muted-foreground">
								<span>{project}</span>
								<span aria-hidden="true">·</span>
								<span>{asker}</span>
								<span aria-hidden="true">·</span>
								<time dateTime={call.raisedAt}>{raised}</time>
							</p>
							{recommended ? (
								<p className="text-sm text-muted-foreground">
									<Trans
										i18nKey="decisions.needsYou.recommended"
										values={{ option: recommended.label }}
										components={{ option: <span className="font-medium text-foreground" /> }}
									/>
									{call.recommendWhy ? ` · ${call.recommendWhy}` : null}
								</p>
							) : null}
						</div>
						{/* Every row has an Open: its name says which call, and its description where and who it came from, to tell same-titled calls apart. */}
						<span id={detailsId} hidden>{[project, asker, raised].join(", ")}</span>
						<Button size="sm" variant="primary" aria-label={t("decisions.needsYou.openCall", { title: call.title })} aria-describedby={detailsId} onClick={() => onOpen(call.id)}>
							{t("decisions.needsYou.open")}
						</Button>
					</li>
				);
			})}
		</ul>
	);
}
