import { create } from "zustand";
import { LOCAL_HOST, type HostId } from "../../lib/hosts";
import type { Swarm } from "./swarm-record";
import type { SwarmFeedEntry } from "./useSwarmFeed";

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

/** Whether a session held the goal: any that is no worker and did not send it. */
export function isSwarmOrchestrator(swarm: Swarm, sessionId: string) {
	if (sessionId === swarm.recipientSessionId || sessionId === swarm.sentToSessionId) return true;
	return sessionId !== swarm.askedBySessionId && !swarm.workers.some((worker) => worker.sessionId === sessionId);
}

/** The chat row an entry is: its id without the name of the table it is from. */
export const entryMessageId = (id: string) => id.slice(id.indexOf(":") + 1);

export type SwarmTab = "workers" | "updates" | "fleet";

/** How a person left one swarm's views. Held for this window, not stored. */
export type SwarmViewState = {
	tab: SwarmTab;
	wideTab: Exclude<SwarmTab, "workers">;
	/** The worker Updates shows, or every one. */
	filter?: string;
	/** The entry Fleet stands on; absent follows the newest. */
	at?: string;
	/** The newest entry seen in Updates. */
	seen?: { at: string; id: string };
	/** Whose latest message Fleet shows in place of a step. */
	picked?: string;
};

const START: SwarmViewState = { tab: "workers", wideTab: "updates" };

const useStore = create<{ views: Record<string, SwarmViewState> }>(() => ({ views: {} }));

export const swarmViewKey = (hostId: HostId | undefined, swarmId: string) => `${hostId ?? LOCAL_HOST}:${swarmId}`;

export const patchSwarmView = (key: string, patch: Partial<SwarmViewState>) =>
	useStore.setState(({ views }) => ({ views: { ...views, [key]: { ...(views[key] ?? START), ...patch } } }));

export const readSwarmView = (key: string) => useStore.getState().views[key] ?? START;

export const useSwarmView = (key: string) => useStore((state) => state.views[key] ?? START);

/** Tests use it to isolate cases. */
export const resetSwarmViews = () => useStore.setState({ views: {} });
