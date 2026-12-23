import { Fragment, useId, useLayoutEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import type { DecisionCall } from "../lib/decision-inbox";
import { waitingCalls } from "../lib/decision-queue";
import { formatTimeCompact } from "../lib/format-time";
import { cn } from "../lib/utils";
import { shortSessionName } from "./DecisionReference";
import { Button } from "./ui/button";

/**
 * Keeps the open call's row in view, and puts the list back where it was once
 * the call closes. An open call takes width from the list, so rows wrap and the
 * open one can be pushed far out of sight. It is brought back at every new row
 * width or pane height, the first included, but not on other changes, so
 * scrolling away from it is left alone.
 */
function useOpenRowInView(openId: string | undefined, openRowShown: boolean) {
	const list = useRef<HTMLUListElement>(null);
	const placeBefore = useRef<number | undefined>(undefined);
	useLayoutEffect(() => {
		const rows = list.current;
		// The pane around the list is what scrolls.
		const pane = rows?.parentElement;
		const needed = openId ? openRowShown : placeBefore.current !== undefined;
		if (!rows || !pane || !needed) return undefined;
		const reveal = (selector: string) => rows.querySelector(selector)?.closest("li")?.scrollIntoView({ block: "nearest" });
		let width = 0;
		let height = 0;
		// Observing runs this after layout and after the page has moved focus, but before paint.
		const observer = new ResizeObserver(() => {
			if (rows.clientWidth === width && pane.clientHeight === height) return;
			width = rows.clientWidth;
			height = pane.clientHeight;
			// A list hidden behind the open call has no width, and no place to keep.
			if (width === 0) return;
			if (openId) {
				placeBefore.current ??= pane.scrollTop;
				reveal("[aria-current]");
				return;
			}
			observer.disconnect();
			pane.scrollTop = placeBefore.current ?? pane.scrollTop;
			placeBefore.current = undefined;
			// Focus returns to the call that closed, which may not be the one opened from this place.
			reveal(":focus");
		});
		observer.observe(rows);
		observer.observe(pane);
		return () => observer.disconnect();
	}, [openId, openRowShown]);
	return list;
}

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
	onShowList,
}: {
	/** Calls from the shared collection. */
	calls: readonly DecisionCall[];
	selectedId?: string;
	onOpen: (callId: string) => void;
	onShowList: () => void;
}) {
	const { t } = useTranslation();
	const listId = useId();
	const waiting = waitingCalls(calls);
	const list = useOpenRowInView(selectedId, waiting.some((call) => call.id === selectedId));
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
				<h2 tabIndex={-1} data-decision-nothing-waiting className="text-heading-sm font-medium text-foreground">{t("decisions.nothingNeedsYou")}</h2>
				{working > 0 ? <p className="text-sm text-muted-foreground">{t("decisions.needsYou.working", { count: working })}</p> : null}
				<Button size="sm" variant="secondary" className="mt-2" data-decision-needs-list onClick={onShowList}>{t("decisions.tabs.list")}</Button>
			</div>
		);
	}
	return (
		<ul ref={list} aria-label={t("decisions.needsYou.listLabel")} className="mx-auto w-full max-w-3xl divide-y divide-border px-(--space-4_5) py-2">
			{waiting.map((call) => {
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
				const open = selectedId === call.id;
				return (
					<li key={call.id} data-decision-needs-you={call.id} className="py-1">
						{/* The open call's row is outlined inside the dividers. */}
						<div className={cn("-mx-3 flex items-center gap-4 rounded-md px-3 py-2", open && "bg-interactive-active outline outline-border-strong -outline-offset-1")}>
							<div className="flex min-w-0 flex-1 flex-col gap-0.5">
								<p className="break-words text-sm font-medium leading-snug text-foreground">{call.title}</p>
								<p className="flex flex-wrap items-baseline gap-x-1.5 break-words text-sm text-muted-foreground">
									{details.map((detail, index) => (
										<Fragment key={index}>
											{index > 0 ? <span aria-hidden="true">·</span> : null}
											{index === raisedIndex ? <time className="max-w-full" dateTime={call.raisedAt}>{detail}</time> : <span className="max-w-full">{detail}</span>}
										</Fragment>
									))}
								</p>
							</div>
							{/* Every row has an Open: its name says which call, and its description where and who it came from, to tell same-titled calls apart. */}
							<span id={detailsId} hidden>{details.join(", ")}</span>
							<Button size="sm" variant="primary" aria-label={t("decisions.needsYou.openCall", { title: call.title })} aria-describedby={detailsId} aria-current={open ? "true" : undefined} onClick={() => onOpen(call.id)}>
								{t("decisions.needsYou.open")}
							</Button>
						</div>
					</li>
				);
			})}
		</ul>
	);
}
