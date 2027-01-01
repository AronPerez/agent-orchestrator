import type { Swarm } from "./swarm-record";
import type { SwarmFeedEntry } from "./useSwarmFeed";

export const FEED_PATH = "/api/v1/swarms/{swarmId}/feed";

export const feedSwarm = (overrides: Partial<Swarm> = {}): Swarm => ({
	id: "sw1",
	projectId: "storefront",
	clientMessageId: "ao-task-1",
	recipientSessionId: "orch",
	sentToSessionId: "orch",
	startedInSessionId: "orch",
	goal: "Add a size filter to the wishlist.",
	turnId: "turn-1",
	requestedAt: "2026-06-10T09:00:00Z",
	state: "open",
	workers: [
		{ sessionId: "w1", name: "Size filter", agent: "codex", state: "working" },
		{ sessionId: "w2", name: "Keyboard review", agent: "claude-code", state: "working" },
	],
	...overrides,
});

/** The entry written `minute` minutes into the swarm, from the orchestrator to the first worker. */
export const feedEntry = (minute: number, overrides: Partial<SwarmFeedEntry> = {}): SwarmFeedEntry => ({
	id: `message:m${minute}`,
	at: new Date(Date.UTC(2026, 5, 10, 9, minute)).toISOString(),
	kind: "message",
	from: { sessionId: "orch", name: "Orchestrator" },
	to: { sessionId: "w1", name: "Size filter" },
	text: `Line ${minute}`,
	truncated: false,
	mayBeOtherWork: false,
	chat: { sessionId: "w1", sequence: minute },
	...overrides,
});

type FeedGaps = { deletedSessions: string[]; reportsMayBeMissing: boolean };
type FeedAnswer = { error?: { code: string }; data?: { entries: SwarmFeedEntry[]; nextCursor?: string; gaps: FeedGaps }; response: { status: number } };

/** A stand-in for the feed route: newest first, cut into pages by the last id of the one before. */
export function createFeedService() {
	const service = {
		entries: [] as SwarmFeedEntry[],
		pageSize: 100,
		gaps: { deletedSessions: [], reportsMayBeMissing: false } as FeedGaps,
		/** Set to answer the next reads with that failure. */
		failure: undefined as undefined | { status: number; code: string },
		reads: [] as (string | undefined)[],
		/** The pages, by their cursor, that get no answer until theirs in `waiting` is called. */
		silent: undefined as undefined | ((cursor?: string) => boolean),
		waiting: [] as { cursor?: string; signal?: AbortSignal; answer: () => void }[],
		write(...entries: SwarmFeedEntry[]) {
			service.entries = [...entries, ...service.entries.filter((held) => !entries.some((entry) => entry.id === held.id))].sort((a, b) => Date.parse(b.at) - Date.parse(a.at));
		},
		reset() {
			service.entries = [];
			service.pageSize = 100;
			service.gaps = { deletedSessions: [], reportsMayBeMissing: false };
			service.failure = undefined;
			service.reads = [];
			service.silent = undefined;
			service.waiting = [];
		},
		get({ cursor }: { cursor?: string }, signal?: AbortSignal): FeedAnswer | Promise<FeedAnswer> {
			service.reads.push(cursor);
			if (!service.silent?.(cursor)) return service.page(cursor);
			return new Promise<FeedAnswer>((resolve, reject) => {
				service.waiting.push({ cursor, signal, answer: () => resolve(service.page(cursor)) });
				signal?.addEventListener("abort", () => reject(signal.reason));
			});
		},
		page(cursor?: string): FeedAnswer {
			if (service.failure) return { error: { code: service.failure.code }, response: { status: service.failure.status } };
			const start = cursor ? service.entries.findIndex((entry) => entry.id === cursor) + 1 : 0;
			const entries = service.entries.slice(start, start + service.pageSize);
			const nextCursor = start + service.pageSize < service.entries.length ? entries.at(-1)!.id : undefined;
			return { data: { entries, nextCursor, gaps: service.gaps }, response: { status: 200 } };
		},
	};
	return service;
}
