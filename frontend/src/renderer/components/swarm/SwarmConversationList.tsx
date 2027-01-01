import { useLayoutEffect, useRef, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { ArrowLeftRight } from "@/components/app-icons";
import { AgentAvatar } from "../AgentAvatar";
import { Pressable } from "../ui/pressable";
import type { SwarmConversation } from "./swarm-feed";
import type { useSwarmEntryWords } from "./SwarmEntryParts";

/** Where the list was left: the rows on screen, each with its distance from the top of the list. */
export type SwarmListPlace = { atTop: boolean; rows: { key: string; top: number; newestId: string }[] };

/** One row for each conversation, the newest first. Rows may change places, but not under someone reading or typing. */
export function SwarmConversationList({ conversations, words, isNew, agentOf, place, returnTo, onOpen }: {
	conversations: SwarmConversation[];
	words: ReturnType<typeof useSwarmEntryWords>;
	isNew: (conversation: SwarmConversation) => boolean;
	agentOf: (sessionId: string) => string | undefined;
	/** Kept by the parent, so that it outlasts an open conversation. */
	place: RefObject<SwarmListPlace | undefined>;
	/** The row to put the keyboard on, coming back from its conversation. */
	returnTo: RefObject<string | undefined>;
	onOpen: (key: string) => void;
}) {
	const { t } = useTranslation();
	const list = useRef<HTMLDivElement>(null);
	const rowsDrawn = () => [...list.current!.querySelectorAll<HTMLElement>("[data-conversation]")];
	const topOf = (row: HTMLElement) => row.getBoundingClientRect().top - list.current!.getBoundingClientRect().top;
	const look = () => {
		const element = list.current!;
		place.current = {
			atTop: element.scrollTop <= 0,
			rows: rowsDrawn()
				.filter((row) => topOf(row) + row.offsetHeight > 0 && topOf(row) < element.clientHeight)
				.map((row) => ({ key: row.dataset.conversation!, top: topOf(row), newestId: row.dataset.newest! })),
		};
	};
	useLayoutEffect(() => {
		const rows = rowsDrawn();
		const held = place.current;
		if (held) {
			const now = (key: string) => rows.find((row) => row.dataset.conversation === key);
			// The row in use, or else one on screen that has not itself moved up.
			const focused = held.rows.find((row) => now(row.key)?.contains(document.activeElement));
			const kept = focused ?? (held.atTop ? undefined : held.rows.find((row) => now(row.key)?.dataset.newest === row.newestId));
			if (kept) list.current!.scrollTop += topOf(now(kept.key)!) - kept.top;
		}
		if (returnTo.current) {
			const row = rows.find((candidate) => candidate.dataset.conversation === returnTo.current);
			returnTo.current = undefined;
			row?.querySelector("button")?.focus({ preventScroll: true });
			row?.scrollIntoView({ block: "nearest" });
		}
		look();
	});
	return (
		<div ref={list} onScroll={look} className="board-scrollbar scroll-anchor-none min-h-0 flex-1 overflow-y-auto overscroll-contain" data-testid="swarm-conversations">
			<ul aria-label={t("swarm.feed.conversations")} className="flex flex-col divide-y divide-border">
				{conversations.map((conversation) => {
					const last = conversation.updates.at(-1)!;
					const [first, second] = words.sides(conversation);
					const state = conversation.waiting ? t("decisions.state.needsYou") : isNew(conversation) ? t("swarm.feed.new") : undefined;
					return (
						<li key={conversation.key} data-conversation={conversation.key} data-newest={last.id}>
							<Pressable
								aria-label={[first, second, state, words.text(last), words.time(last)].filter(Boolean).join(", ")}
								className="flex w-full flex-col gap-1 rounded-md px-1.5 py-3 hover:bg-interactive-hover focus-visible:bg-interactive-hover"
								onClick={() => onOpen(conversation.key)}
							>
								<span className="flex min-w-0 items-start gap-2">
									<AgentAvatar decorative provider={agentOf(last.from.sessionId) ?? ""} className="mt-0.5 size-icon-md shrink-0" />
									<span className="min-w-0 flex-1 text-control font-medium text-foreground wrap-anywhere">
										{first}
										{second ? (
											<>
												<ArrowLeftRight aria-hidden="true" className="mx-1 inline size-icon-xs text-muted-foreground" />
												{second}
											</>
										) : null}
									</span>
									<time className="shrink-0 text-xs whitespace-nowrap text-muted-foreground tabular-nums" dateTime={last.at}>
										{words.time(last)}
									</time>
								</span>
								<span className="ml-6 line-clamp-2 text-sm text-muted-foreground wrap-anywhere">
									{state ? <span className={conversation.waiting ? "text-status-in-review-text" : "text-status-working"}>{state}</span> : null}
									{state ? " · " : null}
									{words.text(last)}
								</span>
							</Pressable>
						</li>
					);
				})}
			</ul>
		</div>
	);
}
