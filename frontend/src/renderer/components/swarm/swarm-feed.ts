import type { QueryClient } from "@tanstack/react-query";
import { create } from "zustand";
import { LOCAL_HOST, type HostId } from "../../lib/hosts";
import type { Swarm } from "./swarm-record";
import { isOlderEntry, isWaitingQuestion, type SwarmFeedEntry } from "./useSwarmFeed";

/** The most of a text the service sends; the result is cut the same way. */
const TEXT_LIMIT = 600;

/** One line of Updates and one step of Fleet. */
export type SwarmUpdate = Omit<SwarmFeedEntry, "kind" | "mayBeOtherWork"> & {
	/** An entry's kind, or the swarm's result. */
	kind: SwarmFeedEntry["kind"] | "result";
};

/** What was said, oldest first, ending with the answer of a swarm that is done. */
export function swarmUpdates(swarm: Swarm, entries: SwarmFeedEntry[]): SwarmUpdate[] {
	const updates: SwarmUpdate[] = entries.toReversed();
	if (swarm.state !== "done" || !swarm.result || !swarm.endedAt) return updates;
	updates.push({
		id: "result",
		at: swarm.endedAt,
		kind: "result",
		from: { sessionId: swarm.recipientSessionId },
		text: swarm.result.slice(0, TEXT_LIMIT),
		truncated: swarm.result.length > TEXT_LIMIT,
	});
	return updates;
}

/** An accepted answer changes its question's entry: read the feeds on screen again, those of ended swarms too. */
export const refreshSwarmFeeds = (queryClient: QueryClient) => void queryClient.invalidateQueries({ queryKey: ["swarm-feed"] });

/** Whether a session held the goal: any that is no worker and did not send it. */
export function isSwarmOrchestrator(swarm: Swarm, sessionId: string) {
	if (sessionId === swarm.recipientSessionId || sessionId === swarm.sentToSessionId) return true;
	return sessionId !== swarm.askedBySessionId && !swarm.workers.some((worker) => worker.sessionId === sessionId);
}

/** Everything two sides said to each other, oldest first. */
export type SwarmConversation = {
	key: string;
	sides: string[];
	updates: SwarmUpdate[];
	/** One of its questions still waits for the person. */
	waiting: boolean;
};

const PERSON = "you";
const NOBODY = "reports";
const workerSide = (sessionId: string) => `session:${sessionId}`;

/** `updates` by who spoke with whom, the one with the newest line first. Each update is in exactly one. */
export function swarmConversations(swarm: Swarm, updates: SwarmUpdate[]): SwarmConversation[] {
	// The goal can move between orchestrator sessions; to the person they are one.
	const side = (sessionId: string) => (isSwarmOrchestrator(swarm, sessionId) ? "orchestrator" : workerSide(sessionId));
	const found = new Map<string, SwarmConversation>();
	for (const update of updates) {
		const to = update.to ? side(update.to.sessionId) : update.kind === "question" ? PERSON : NOBODY;
		const sides = [side(update.from.sessionId), to].sort();
		const key = sides.join(" ");
		const conversation = found.get(key) ?? { key, sides, updates: [], waiting: false };
		conversation.updates.push(update);
		conversation.waiting ||= isWaitingQuestion(update);
		// Put back at the end, so the one spoken in last ends up last.
		found.delete(key);
		found.set(key, conversation);
	}
	return [...found.values()].reverse();
}

export const isConversationOf = (conversation: SwarmConversation, sessionId: string) => conversation.sides.includes(workerSide(sessionId));

/** The chat row an entry is: its id without the name of the table it is from. */
export const entryMessageId = (id: string) => id.slice(id.indexOf(":") + 1);

export type SwarmTab = "workers" | "updates" | "fleet";

/** How far someone has read. */
export type SwarmFeedMark = { at: string; id: string };

export const laterMark = (a: SwarmFeedMark | undefined, b: SwarmFeedMark | undefined) => (a && b ? (isOlderEntry(a, b) ? b : a) : (a ?? b));

/** How a person left one swarm's views. Held for this window, not stored. */
export type SwarmViewState = {
	tab: SwarmTab;
	/** The worker whose conversations Updates shows, or every one. */
	filter?: string;
	/** The conversation open in Updates. */
	open?: string;
	anchor?: string;
	speed?: 1 | 2 | 4 | 8;
	/** The entry Fleet stands on; absent follows the newest. */
	at?: string;
	/** The newest entry when the list of conversations was last looked at. */
	seen?: SwarmFeedMark;
	/** The newest entry read in each conversation. */
	read?: Record<string, SwarmFeedMark>;
	/** Whose latest message Fleet shows in place of a step. */
	picked?: string;
};

const START: SwarmViewState = { tab: "workers" };

const useStore = create<{ views: Record<string, SwarmViewState> }>(() => ({ views: {} }));

export const swarmViewKey = (hostId: HostId | undefined, swarmId: string) => `${hostId ?? LOCAL_HOST}:${swarmId}`;

export const patchSwarmView = (key: string, patch: Partial<SwarmViewState>) =>
	useStore.setState(({ views }) => ({ views: { ...views, [key]: { ...(views[key] ?? START), ...patch } } }));

/** Showing one swarm puts the others' Updates back to every conversation. */
export const leaveOtherSwarms = (key: string) =>
	useStore.setState(({ views }) => ({
		views: Object.fromEntries(Object.entries(views).map(([of, view]) => [of, of === key ? view : { ...view, filter: undefined, open: undefined, anchor: undefined }])),
	}));

export const readSwarmView = (key: string) => useStore.getState().views[key] ?? START;

export const useSwarmView = (key: string) => useStore((state) => state.views[key] ?? START);

/** Tests use it to isolate cases. */
export const resetSwarmViews = () => useStore.setState({ views: {} });
