import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { ArrowDown } from "@/components/app-icons";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { Button } from "../ui/button";
import { Pressable } from "../ui/pressable";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "../ui/select";
import { patchSwarmView, readSwarmView, swarmUpdates, useSwarmView, type SwarmUpdate } from "./swarm-feed";
import { SwarmFeedError, SwarmRoute, useSwarmEntryWords } from "./SwarmEntryParts";
import type { Swarm } from "./swarm-record";
import { isOlderEntry, type SwarmFeedState } from "./useSwarmFeed";

const EVERY_WORKER = "all";
/** This close to the end counts as reading the newest. */
const BOTTOM_SLACK_PX = 16;
const NOTHING_SEEN = { at: new Date(0).toISOString(), id: "" };

/** What was said, oldest at the top. A new line arrives at the bottom without moving someone who scrolled up. */
export function SwarmUpdates({ swarm, feed, viewKey, visible, onOpenEntry }: {
	swarm: Swarm;
	feed: SwarmFeedState;
	viewKey: string;
	/** On screen: a panel held hidden has not been looked at. */
	visible: boolean;
	/** Undefined for an entry that opens nothing. */
	onOpenEntry: (update: SwarmUpdate) => (() => void) | undefined;
}) {
	const { t } = useTranslation();
	const words = useSwarmEntryWords(swarm);
	const { filter } = useSwarmView(viewKey);
	const all = swarmUpdates(swarm, feed.entries);
	const shown = filter ? all.filter((update) => update.from.sessionId === filter || update.to?.sessionId === filter) : all;

	// What was newest when the person last looked: the divider stands above what came since.
	const [since, setSince] = useState(() => readSwarmView(viewKey).seen);
	const wasVisible = useRef(visible);
	useEffect(() => {
		if (visible && !wasVisible.current) setSince(readSwarmView(viewKey).seen);
		wasVisible.current = visible;
	}, [visible, viewKey]);
	const firstNew = since ? shown.find((update) => isOlderEntry(since, update))?.id : undefined;

	const list = useRef<HTMLDivElement>(null);
	const atBottom = useRef(true);
	const fromBottom = useRef(0);
	const firstId = useRef<string>(undefined);
	const [away, setAway] = useState(false);
	const measure = () => {
		const element = list.current!;
		fromBottom.current = element.scrollHeight - element.scrollTop;
		atBottom.current = fromBottom.current - element.clientHeight < BOTTOM_SLACK_PX;
		setAway(!atBottom.current);
	};
	const toBottom = () => {
		const element = list.current!;
		element.scrollTop = element.scrollHeight;
		atBottom.current = true;
		setAway(false);
	};
	const newest = all.at(-1);
	useLayoutEffect(() => {
		const element = list.current!;
		if (atBottom.current) element.scrollTop = element.scrollHeight;
		// Older ones arrived above: keep what was being read where it was.
		else if (shown[0]?.id !== firstId.current) element.scrollTop = element.scrollHeight - fromBottom.current;
		fromBottom.current = element.scrollHeight - element.scrollTop;
		firstId.current = shown[0]?.id;
	});
	// A question arriving above, or a resized panel, leaves someone at the end there.
	useEffect(() => {
		const observer = new ResizeObserver(() => {
			if (atBottom.current && list.current) list.current.scrollTop = list.current.scrollHeight;
		});
		observer.observe(list.current!);
		return () => observer.disconnect();
	}, []);
	// A list looked at while empty has seen nothing, so all that follows is new.
	const newestAt = newest?.at ?? (feed.loaded ? NOTHING_SEEN.at : undefined);
	const newestId = newest?.id ?? NOTHING_SEEN.id;
	useEffect(() => {
		if (visible && !away && newestAt) patchSwarmView(viewKey, { seen: { at: newestAt, id: newestId } });
	}, [visible, away, newestAt, newestId, viewKey]);
	const seen = useSwarmView(viewKey).seen;
	const unseen = away && seen ? shown.filter((update) => isOlderEntry(seen, update)).length : 0;

	const workers = swarm.workers.filter((worker) => worker.sessionId);
	return (
		<div className="flex min-h-0 flex-1 flex-col gap-2">
			<div className="flex min-w-0 items-center justify-between gap-2">
				<Select
					value={filter ?? EVERY_WORKER}
					onValueChange={(value) => {
						atBottom.current = true;
						setAway(false);
						patchSwarmView(viewKey, { filter: value === EVERY_WORKER ? undefined : value });
					}}
				>
					<SelectTrigger size="sm" className="min-w-0 max-w-full" aria-label={t("swarm.feed.filter")}>
						<SelectValue />
					</SelectTrigger>
					<SelectContent>
						<SelectItem value={EVERY_WORKER}>{t("swarm.feed.allWorkers")}</SelectItem>
						{workers.map((worker) => (
							<SelectItem key={worker.sessionId} value={worker.sessionId!}>
								{worker.name}
							</SelectItem>
						))}
					</SelectContent>
				</Select>
				{feed.hasEarlier ? (
					<Button size="sm" type="button" variant="quiet" className="shrink-0" disabled={feed.loadingEarlier} onClick={feed.loadEarlier}>
						{t("swarm.feed.loadEarlier")}
					</Button>
				) : null}
			</div>
			<SwarmFeedError feed={feed} />
			{unseen > 0 ? (
				<Button size="sm" type="button" variant="quiet" className="self-center" onClick={toBottom}>
					{t("swarm.feed.newCount", { ...VALUES_AS_TYPED, count: unseen })}
					<ArrowDown aria-hidden="true" className="size-icon-sm" />
				</Button>
			) : null}
			<div ref={list} onScroll={measure} className="board-scrollbar min-h-0 flex-1 overflow-y-auto overscroll-contain" data-testid="swarm-updates">
				{feed.reportsMissing ? <p className="border-t border-border py-1.5 text-xs text-muted-foreground">{t("swarm.feed.gaps")}</p> : null}
				<ul aria-label={t("swarm.feed.list")} className="flex flex-col">
					{shown.map((update) => {
						const open = onOpenEntry(update);
						const content = (
							<>
								<span className="flex min-w-0 flex-1 flex-col gap-1">
									<SwarmRoute from={words.name(update.from)} to={update.to && words.name(update.to)} />
									<span className="text-sm whitespace-pre-wrap text-foreground wrap-anywhere">{words.text(update)}</span>
								</span>
								<span className="flex shrink-0 flex-col items-end gap-1 text-xs text-muted-foreground">
									<time className="whitespace-nowrap tabular-nums" dateTime={update.at}>
										{words.time(update)}
									</time>
									<span className="text-right">{words.kind(update)}</span>
								</span>
							</>
						);
						const row = "flex w-full items-start gap-x-2 rounded-md px-1.5 py-2.5";
						return (
							<li key={update.id}>
								{update.id === firstNew ? (
									<p className="flex items-center gap-2 py-1 text-xs text-foreground before:h-px before:flex-1 before:bg-border after:h-px after:flex-1 after:bg-border">
										{t("swarm.feed.new")}
									</p>
								) : null}
								{open ? (
									<Pressable className={`${row} hover:bg-interactive-hover focus-visible:bg-interactive-hover`} onClick={open}>
										{content}
									</Pressable>
								) : (
									<div className={row}>{content}</div>
								)}
							</li>
						);
					})}
				</ul>
			</div>
		</div>
	);
}
