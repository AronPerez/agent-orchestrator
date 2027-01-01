import { useEffect, useLayoutEffect, useRef, useState, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { ArrowDown, ChevronLeft, RotateCcw } from "@/components/app-icons";
import { VALUES_AS_TYPED } from "../../lib/values-as-typed";
import { AgentAvatar } from "../AgentAvatar";
import { Button } from "../ui/button";
import { Pressable } from "../ui/pressable";
import type { SwarmConversation as Conversation, SwarmFeedMark, SwarmUpdate } from "./swarm-feed";
import { SwarmRoute, type useSwarmEntryWords } from "./SwarmEntryParts";
import { isOlderEntry } from "./useSwarmFeed";

/** This close to the end counts as reading the newest. */
const BOTTOM_SLACK_PX = 16;

/** What two sides said, oldest at the top. A new line arrives at the bottom without moving someone who scrolled up. */
export function SwarmConversation({ conversation, words, visible, readUpTo, agentOf, takeFocus, onRead, onBack, onOpenEntry, anchor, onReplay, onClearAnchor }: {
	conversation: Conversation;
	anchor?: string;
	onReplay: (id: string) => void;
	onClearAnchor: () => void;
	words: ReturnType<typeof useSwarmEntryWords>;
	/** On screen: a panel held hidden has not been looked at. */
	visible: boolean;
	readUpTo?: SwarmFeedMark;
	agentOf: (sessionId: string) => string | undefined;
	/** Set by what opened it, which brings the keyboard along. */
	takeFocus: RefObject<boolean>;
	onRead: (mark: SwarmFeedMark) => void;
	onBack: () => void;
	/** Undefined for an entry that opens nothing. */
	onOpenEntry: (update: SwarmUpdate) => (() => void) | undefined;
}) {
	const { t } = useTranslation();
	const { updates } = conversation;
	// The divider stands above what came since it was last read, and stays there while it is read.
	const [since, setSince] = useState(readUpTo);
	const wasVisible = useRef(visible);
	useEffect(() => {
		if (visible && !wasVisible.current) setSince(readUpTo);
		wasVisible.current = visible;
	}, [visible, readUpTo]);
	const firstNew = since ? updates.find((update) => isOlderEntry(since, update))?.id : undefined;

	const back = useRef<HTMLButtonElement>(null);
	useEffect(() => {
		if (takeFocus.current || anchor) back.current?.focus();
		takeFocus.current = false;
	}, [takeFocus, anchor]);

	const list = useRef<HTMLDivElement>(null);
	const atBottom = useRef(true);
	const fromBottom = useRef(0);
	const firstId = useRef<string>(undefined);
	const scrolledAnchor = useRef<string>(undefined);
	const [away, setAway] = useState(false);
	const measure = () => {
		const element = list.current!;
		fromBottom.current = element.scrollHeight - element.scrollTop;
		atBottom.current = fromBottom.current - element.clientHeight < BOTTOM_SLACK_PX;
		setAway(!atBottom.current);
	};
	const toBottom = () => {
		onClearAnchor();
		const element = list.current!;
		element.scrollTop = element.scrollHeight;
		atBottom.current = true;
		setAway(false);
	};
	useLayoutEffect(() => {
		const element = list.current!;
		const target = anchor ? Array.from(element.querySelectorAll<HTMLElement>("[data-entry-id]")).find((item) => item.dataset.entryId === anchor) : null;
		if (!anchor) scrolledAnchor.current = undefined;
		if (target && scrolledAnchor.current !== anchor) {
			target.scrollIntoView?.({ block: "center" });
			scrolledAnchor.current = anchor;
			atBottom.current = false;
		} else if (atBottom.current) element.scrollTop = element.scrollHeight;
		// Older ones arrived above: keep what was being read where it was.
		else if (updates[0]?.id !== firstId.current) element.scrollTop = element.scrollHeight - fromBottom.current;
		fromBottom.current = element.scrollHeight - element.scrollTop;
		firstId.current = updates[0]?.id;
	});
	// A question arriving above, or a resized panel, leaves someone at the end there.
	useEffect(() => {
		const observer = new ResizeObserver(() => {
			if (atBottom.current && list.current) list.current.scrollTop = list.current.scrollHeight;
		});
		observer.observe(list.current!);
		return () => observer.disconnect();
	}, []);
	const { at: newestAt, id: newestId } = updates.at(-1)!;
	useEffect(() => {
		if (visible && !away) onRead({ at: newestAt, id: newestId });
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [visible, away, newestAt, newestId]);
	const unseen = away && readUpTo ? updates.filter((update) => isOlderEntry(readUpTo, update)).length : 0;

	return (
		<div
			className="flex min-h-0 flex-1 flex-col gap-2"
			onKeyDown={(event) => {
				if (event.key !== "Escape" || event.defaultPrevented) return;
				event.preventDefault();
				event.stopPropagation();
				onBack();
			}}
		>
			<div className="flex min-w-0 items-center justify-between gap-2">
				<Button ref={back} className="max-md:min-h-11" size="sm" type="button" variant="quiet" onClick={onBack}>
					<ChevronLeft aria-hidden="true" className="size-icon-sm" />
					{t("swarm.feed.conversations")}
				</Button>
				<span className="text-xs text-muted-foreground">{t("swarm.feed.count", { ...VALUES_AS_TYPED, count: updates.length })}</span>
			</div>
			{unseen > 0 ? (
				<Button size="sm" type="button" variant="quiet" className="self-center max-md:min-h-11" onClick={toBottom}>
					{t("swarm.feed.newCount", { ...VALUES_AS_TYPED, count: unseen })}
					<ArrowDown aria-hidden="true" className="size-icon-sm" />
				</Button>
			) : null}
			{/* Focusable, so that the keyboard can scroll it and Escape works after a click on its text. */}
			<div
				ref={list}
				role="region"
				aria-label={words.sides(conversation).filter(Boolean).join(", ")}
				tabIndex={0}
				onScroll={measure}
				className="board-scrollbar min-h-0 flex-1 overflow-y-auto overscroll-contain outline-none focus-visible:ring-2 focus-visible:ring-ring focus-visible:ring-inset"
				data-testid="swarm-updates"
			>
				<ul aria-label={t("swarm.feed.list")} className="flex flex-col divide-y divide-border">
					{updates.map((update) => {
						const open = onOpenEntry(update);
						const content = (
							<>
								<AgentAvatar decorative provider={agentOf(update.from.sessionId) ?? ""} className="mt-0.5 size-icon-md shrink-0" />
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
							<li key={update.id} data-entry-id={update.id} className={update.id === anchor ? "bg-interactive-hover" : undefined}>
								{update.id === firstNew ? (
									<p className="flex items-center gap-2 py-1 text-xs text-status-working before:h-px before:flex-1 before:bg-border after:h-px after:flex-1 after:bg-border">
										{t("swarm.feed.new")}
									</p>
								) : null}
								<div className="flex items-start">
									{open ? (
										<Pressable className={`${row} min-w-0 hover:bg-interactive-hover focus-visible:bg-interactive-hover`} onClick={open}>
											{content}
										</Pressable>
									) : (
										<div className={`${row} min-w-0`}>{content}</div>
									)}
									{update.kind !== "question" || update.state === "resolved" ? (
										<Button className="shrink-0 max-md:min-h-11 max-md:min-w-11" size="icon-sm" type="button" variant="quiet" aria-label={`${t("swarm.replay.fromHere")}, ${words.time(update)}`} title={`${t("swarm.replay.fromHere")}, ${words.time(update)}`} onClick={() => onReplay(update.id)}>
											<RotateCcw aria-hidden="true" className="size-icon-sm" />
										</Button>
									) : null}
								</div>
							</li>
						);
					})}
				</ul>
			</div>
		</div>
	);
}
