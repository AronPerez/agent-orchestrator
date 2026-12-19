import { Fragment, useId } from "react";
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
	selectedId,
	onOpen,
	onShowBoard,
}: {
	/** The board's calls; the list keeps the waiting ones. */
	calls: readonly DecisionCall[];
	selectedId?: string;
	onOpen: (callId: string) => void;
	onShowBoard: () => void;
}) {
	const { t } = useTranslation();
	const listId = useId();
	const waiting = waitingCalls(calls);
	const hostsBySource = new Map<string, Set<string>>();
	for (const call of waiting) {
		const key = JSON.stringify([call.machineLabel || call.hostId, call.ownerSessionId]);
		const hosts = hostsBySource.get(key) ?? new Set<string>();
		if (call.hostId) hosts.add(call.hostId);
		hostsBySource.set(key, hosts);
	}
	if (waiting.length === 0) {
		const working = calls.filter((call) => call.state === "in_progress").length;
		return (
			<div className="flex flex-col items-center gap-2 px-6 py-16 text-center">
				<h2 className="text-heading-sm font-medium text-foreground">{t("decisions.nothingNeedsYou")}</h2>
				{working > 0 ? <p className="text-sm text-muted-foreground">{t("decisions.needsYou.working", { count: working })}</p> : null}
				<Button size="sm" variant="secondary" className="mt-2" data-decision-needs-board onClick={onShowBoard}>{t("decisions.needsYou.toBoard")}</Button>
			</div>
		);
	}
	return (
		<ul aria-label={t("decisions.needsYou.listLabel")} className="mx-auto w-full max-w-3xl divide-y divide-border px-(--space-4_5) py-2">
			{waiting.map((call) => {
				const recommended = call.options.find((option) => option.recommended);
				const detailsId = `${listId}-${call.id}`;
				const project = call.projectName || call.projectId;
				const asker = call.ownerSessionName && call.ownerSessionName !== call.ownerSessionId
					? shortSessionName(call.ownerSessionName)
					: call.ownerSessionId;
				const raised = t("decisions.raisedAt", { time: formatTimeCompact(call.raisedAt) });
				const machine = call.machineLabel || call.hostId;
				const collision = (hostsBySource.get(JSON.stringify([machine, call.ownerSessionId]))?.size ?? 0) > 1;
				const details = [project, asker, raised, machine, collision && call.hostId !== machine ? call.hostId : "", asker !== call.ownerSessionId ? call.ownerSessionId : ""].filter(Boolean);
				const raisedIndex = [project, asker].filter(Boolean).length;
				return (
					<li key={call.id} data-decision-needs-you={call.id} className="flex items-center gap-4 py-3">
						<div className="flex min-w-0 flex-1 flex-col gap-0.5">
							<p className="break-all text-sm font-medium leading-snug text-foreground">{call.title}</p>
							<p className="flex flex-wrap items-baseline gap-x-1.5 break-all text-sm text-muted-foreground">
								{details.map((detail, index) => (
									<Fragment key={index}>
										{index > 0 ? <span aria-hidden="true">·</span> : null}
										{index === raisedIndex ? <time dateTime={call.raisedAt}>{detail}</time> : <span>{detail}</span>}
									</Fragment>
								))}
							</p>
							{recommended ? (
								<p className="break-all text-sm text-muted-foreground">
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
						<span id={detailsId} hidden>{details.join(", ")}</span>
						<Button size="sm" variant="primary" aria-label={t("decisions.needsYou.openCall", { title: call.title })} aria-describedby={detailsId} aria-current={selectedId === call.id ? "true" : undefined} onClick={() => onOpen(call.id)}>
							{t("decisions.needsYou.open")}
						</Button>
					</li>
				);
			})}
		</ul>
	);
}
