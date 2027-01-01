import { useEffect, useRef, type ReactNode, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { ChevronLeft } from "@/components/app-icons";
import { Button } from "../ui/button";
import { Spinner } from "../ui/spinner";
import { isConversationOf, laterMark, patchSwarmView, readSwarmView, swarmConversations, swarmUpdates, useSwarmView, type SwarmConversation as Conversation, type SwarmUpdate } from "./swarm-feed";
import { SwarmConversation } from "./SwarmConversation";
import { SwarmConversationList, type SwarmListPlace } from "./SwarmConversationList";
import { SwarmFeedError, useSwarmEntryWords } from "./SwarmEntryParts";
import type { Swarm, SwarmQuestion } from "./swarm-record";
import { isOlderEntry, type SwarmFeedState } from "./useSwarmFeed";

const NOTHING_SEEN = { at: new Date(0).toISOString(), id: "" };

/** What was said, by who spoke with whom: the conversations, or the one that is open. */
export function SwarmUpdates({ swarm, feed, viewKey, visible, orchestratorAgent, takeFocus, onOpenEntry, renderQuestion, questions }: {
	swarm: Swarm;
	feed: SwarmFeedState;
	viewKey: string;
	/** On screen: a panel held hidden has not been looked at. */
	visible: boolean;
	orchestratorAgent?: string;
	/** Set by what leads here or to a conversation, which brings the keyboard along. */
	takeFocus: RefObject<boolean>;
	/** Undefined for an entry that opens nothing. */
	onOpenEntry: (update: SwarmUpdate) => (() => void) | undefined;
	renderQuestion: (update: SwarmUpdate) => ReactNode;
	questions: SwarmQuestion[];
}) {
	const { t } = useTranslation();
	const words = useSwarmEntryWords(swarm);
	const { filter, open, read, seen } = useSwarmView(viewKey);
	const all = swarmUpdates(swarm, feed.entries);
	const held = useRef<{ key: string; updates: SwarmUpdate[] }>(undefined);
	const synthetic: SwarmUpdate[] = [];
	for (const { sessionId, activity } of questions) {
		const id = `question:${activity.id}`;
		if (all.some((entry) => entry.id === id)) continue;
		synthetic.push({ id, at: activity.createdAt || swarm.requestedAt, kind: "question", from: { sessionId }, text: typeof activity.detail?.message === "string" ? activity.detail.message : activity.summary, state: "pending", truncated: false });
	}
	all.push(...synthetic);
	if (open && held.current?.key === open) {
		for (const update of held.current.updates) {
			if (!all.some((entry) => entry.id === update.id)) all.push(update);
		}
	}
	useEffect(() => {
		if (!open) {
			held.current = undefined;
			return;
		}
		const previous = held.current?.key === open ? held.current.updates : [];
		const candidates = [...synthetic, ...previous.filter((entry) => !synthetic.some(({ id }) => id === entry.id) && !feed.entries.some(({ id }) => id === entry.id))];
		held.current = { key: open, updates: swarmConversations(swarm, candidates).find(({ key }) => key === open)?.updates ?? [] };
	});
	all.sort((a, b) => isOlderEntry(a, b) ? -1 : isOlderEntry(b, a) ? 1 : 0);
	const conversations = swarmConversations(swarm, all).filter((conversation) => !filter || isConversationOf(conversation, filter));
	const selected = conversations.find(({ key }) => key === open);

	const readUpTo = (key: string) => laterMark(read?.[key], seen);
	const isNew = ({ key, updates }: Conversation) => {
		const mark = readUpTo(key);
		return Boolean(mark && isOlderEntry(mark, updates.at(-1)!));
	};
	const newest = all.at(-1);
	// A list looked at while empty has seen nothing, so all that follows is new.
	const newestAt = feed.loaded ? (newest?.at ?? NOTHING_SEEN.at) : undefined;
	const newestId = newest?.id ?? NOTHING_SEEN.id;
	useEffect(() => {
		if (visible && !seen && newestAt) patchSwarmView(viewKey, { seen: { at: newestAt, id: newestId } });
	}, [visible, seen, newestAt, newestId, viewKey]);

	const place = useRef<SwarmListPlace>(undefined);
	const returnTo = useRef<string>(undefined);
	const clear = useRef<HTMLButtonElement>(null);
	const view = useRef<HTMLDivElement>(null);
	useEffect(() => {
		if (takeFocus.current) clear.current?.focus();
		takeFocus.current = false;
	}, [takeFocus]);
	const showAll = () => {
		place.current = undefined;
		patchSwarmView(viewKey, { filter: undefined });
		view.current?.focus({ preventScroll: true });
	};
	const agentOf = (sessionId: string) => swarm.workers.find((worker) => worker.sessionId === sessionId)?.agent ?? (words.isOrchestrator(sessionId) ? orchestratorAgent : undefined);

	const readingEarlier = feed.loaded && feed.hasEarlier && !feed.failed && !feed.earlierStopped;
	const body = () => {
		if (selected) {
			return (
				<SwarmConversation
					key={selected.key}
					conversation={selected}
					words={words}
					visible={visible && feed.loaded}
					readUpTo={readUpTo(selected.key)}
					agentOf={agentOf}
					takeFocus={takeFocus}
					onRead={(mark) => {
						if (feed.loaded) patchSwarmView(viewKey, { read: { ...readSwarmView(viewKey).read, [selected.key]: mark } });
					}}
					onBack={() => {
						returnTo.current = selected.key;
						patchSwarmView(viewKey, { open: undefined });
					}}
					onOpenEntry={onOpenEntry}
					renderQuestion={renderQuestion}
				/>
			);
		}
		if (conversations.length > 0) {
			return (
				<SwarmConversationList
					conversations={conversations}
					words={words}
					isNew={isNew}
					agentOf={agentOf}
					place={place}
					returnTo={returnTo}
					onOpen={(key) => {
						takeFocus.current = true;
						patchSwarmView(viewKey, { open: key });
					}}
				/>
			);
		}
		if (!feed.loaded) {
			if (!feed.failed) return <SwarmBlank role="status" busy title={t("swarm.feed.loading")} />;
			return (
				<SwarmBlank role="alert" title={t("swarm.feed.failed")} line={t("swarm.feed.failedLine")}>
					<Button className="max-md:min-h-11" size="sm" type="button" variant="secondary" onClick={feed.retry}>
						{t("decisions.retry")}
					</Button>
				</SwarmBlank>
			);
		}
		// Older pages may still bring one.
		if (feed.hasEarlier) return null;
		if (!filter) return <SwarmBlank role="status" title={t("swarm.feed.noneYet")} line={t("swarm.feed.noneYetLine")} />;
		return (
			<SwarmBlank role="status" title={t("swarm.feed.noMatch")}>
				<Button className="max-md:min-h-11" size="sm" type="button" variant="secondary" onClick={showAll}>
					{t("swarm.feed.showAll")}
				</Button>
			</SwarmBlank>
		);
	};
	return (
		<div ref={view} tabIndex={-1} className="flex min-h-0 flex-1 flex-col gap-2 outline-none">
			{filter && !selected ? (
				<div className="flex min-w-0 items-center justify-between gap-2">
					<Button ref={clear} className="shrink-0 max-md:min-h-11" size="sm" type="button" variant="quiet" onClick={showAll}>
						<ChevronLeft aria-hidden="true" className="size-icon-sm" />
						{t("swarm.feed.allUpdates")}
					</Button>
					<span className="min-w-0 text-right text-xs text-muted-foreground wrap-anywhere">{words.name({ sessionId: filter })}</span>
				</div>
			) : null}
			{!feed.earlierStopped && (feed.loaded || selected || conversations.length > 0) ? <SwarmFeedError feed={feed} /> : null}
			{!feed.loaded && !feed.failed && (selected || conversations.length > 0) ? (
				<p role="status" className="flex items-center justify-center gap-2 text-sm text-muted-foreground">
					<Spinner />
					{t("swarm.feed.loading")}
				</p>
			) : null}
			{feed.earlierStopped ? (
				<div role="alert" className="flex items-center justify-center gap-2 text-sm text-muted-foreground">
					{t("swarm.replay.stopped")}
					<Button className="max-md:min-h-11" size="sm" type="button" variant="secondary" onClick={feed.retry}>
						{t("decisions.retry")}
					</Button>
				</div>
			) : null}
			{readingEarlier ? (
				<p role="status" className="flex items-center justify-center gap-2 text-sm text-muted-foreground">
					<Spinner />
					{t("swarm.feed.loadingEarlier")}
				</p>
			) : null}
			{feed.reportsMissing ? <p className="text-xs text-muted-foreground">{t("swarm.feed.gaps")}</p> : null}
			{body()}
		</div>
	);
}

/** What stands where the conversations would. */
function SwarmBlank({ role, title, line, busy, children }: { role: "status" | "alert"; title: string; line?: string; busy?: boolean; children?: ReactNode }) {
	return (
		<div role={role} className="m-auto flex flex-col items-center gap-1 px-3 py-6 text-center text-sm text-muted-foreground">
			{busy ? (
				<p className="flex items-center gap-2">
					<Spinner />
					{title}
				</p>
			) : (
				<p className="text-subtitle font-medium text-foreground">{title}</p>
			)}
			{line ? <p>{line}</p> : null}
			{children ? <div className="mt-2">{children}</div> : null}
		</div>
	);
}
