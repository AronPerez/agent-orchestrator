import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import type { components } from "../../../api/schema";
import { AoError } from "../../../../../packages/shared/telemetry/ao-error";
import { apiErrorCode } from "../../lib/api-client";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST, type HostId } from "../../lib/hosts";
import type { Swarm } from "./swarm-record";

export type SwarmFeedEntry = components["schemas"]["SwarmFeedEntry"];
type SwarmFeedPage = components["schemas"]["SwarmFeedResponse"];

/** What has been read of one swarm's feed, newest first. */
type Feed = { entries: SwarmFeedEntry[]; gaps: SwarmFeedPage["gaps"]; olderCursor?: string };

const FEED_POLL_MS = 5_000;
/** The most the service gives in one page. */
const FEED_PAGE_SIZE = 200;
/** How many pages one read follows back to what is already held. A waiting question has no such limit. */
const FEED_CATCH_UP_PAGES = 10;
const NO_ENTRIES: SwarmFeedEntry[] = [];

/** A time's digits below the millisecond, which `Date` drops and the service sorts by. */
const finerThanMs = (at: string) => Number((/\.\d{3}(\d+)/.exec(at)?.[1] ?? "").padEnd(6, "0"));

/** Whether `a` comes before `b`, in the order the service sorts by. */
export function isOlderEntry(a: { at: string; id: string }, b: { at: string; id: string }) {
	const difference = Date.parse(a.at) - Date.parse(b.at) || finerThanMs(a.at) - finerThanMs(b.at);
	return difference < 0 || (difference === 0 && a.id < b.id);
}

/** A permission or choice not answered yet. Its answer changes the entry where it stands. */
export const isWaitingQuestion = (entry: { kind: string; state?: string }) => entry.kind === "question" && entry.state === "pending";

/** Null on a service without the route. */
async function readFeedPage(swarm: Swarm, hostId: HostId | undefined, cursor?: string, limit?: number): Promise<SwarmFeedPage | null> {
	const { data, error, response } = await clientForSessionHost(hostId).GET("/api/v1/swarms/{swarmId}/feed", {
		params: { path: { swarmId: swarm.id }, query: { projectId: swarm.projectId, cursor, limit } },
	});
	if (error || !data?.entries) {
		if (response.status === 501 || apiErrorCode(error) === "ROUTE_NOT_FOUND") return null;
		throw new AoError("SWARM_FEED_UNREADABLE", "swarm feed unreadable");
	}
	return data;
}

/**
 * What the sessions of one swarm said. The newest page is read again every five
 * seconds while `live` and the swarm is open, and once more when it ends. Older
 * pages are read once, unless a question still waiting is held that far back;
 * `all` reads every one of them.
 */
export function useSwarmFeed(swarm: Swarm, { hostId, enabled, live, all }: { hostId?: HostId; enabled: boolean; live: boolean; all: boolean }) {
	const queryClient = useQueryClient();
	const queryKey = ["swarm-feed", hostId ?? LOCAL_HOST, swarm.projectId, swarm.id];
	const open = swarm.state === "open";
	const limit = all ? FEED_PAGE_SIZE : undefined;
	const query = useQuery({
		queryKey,
		enabled,
		retry: false,
		queryFn: async (): Promise<Feed | null> => {
			let page = await readFeedPage(swarm, hostId, undefined, limit);
			if (!page) return null;
			const before = queryClient.getQueryData<Feed | null>(queryKey)?.entries ?? NO_ENTRIES;
			const newestHeld = before[0];
			const fresh = [...page.entries];
			/** Whether the pages read so far stop short of `entry`. */
			const shortOf = (entry?: SwarmFeedEntry) => Boolean(entry && page?.nextCursor && fresh.length && isOlderEntry(entry, fresh[fresh.length - 1]!));
			// The oldest of them, so reaching it reaches the rest.
			const waiting = before.findLast(isWaitingQuestion);
			for (let pages = 1; shortOf(waiting) || (pages < FEED_CATCH_UP_PAGES && shortOf(newestHeld)); pages++) {
				const next: SwarmFeedPage | null = await readFeedPage(swarm, hostId, page.nextCursor, waiting ? FEED_PAGE_SIZE : limit);
				if (!next) break;
				page = next;
				// A page with nothing in it brings the read no nearer.
				if (!page.entries.length) break;
				fresh.push(...page.entries);
			}
			// Read again: an older page may have arrived meanwhile.
			const held = queryClient.getQueryData<Feed | null>(queryKey);
			const last = fresh[fresh.length - 1];
			// The pages read are what there is from their oldest entry on, so only
			// what is older than that is kept. None of it where they never met.
			if (!page.nextCursor || !last) return { entries: fresh, gaps: page.gaps };
			const seen = new Set(fresh.map((entry) => entry.id));
			const kept = shortOf(newestHeld) ? [] : (held?.entries ?? []).filter((entry) => !seen.has(entry.id) && isOlderEntry(entry, last));
			return {
				entries: [...fresh, ...kept],
				gaps: page.gaps,
				olderCursor: kept.length ? held?.olderCursor : page.nextCursor,
			};
		},
		refetchInterval: ({ state }) => (live && open && state.data !== null ? FEED_POLL_MS : false),
	});
	const { data, refetch } = query;

	// Read at once on coming to the list, not at the next turn of the clock.
	const wasLive = useRef(live);
	useEffect(() => {
		if (live && !wasLive.current && enabled) void refetch({ cancelRefetch: false });
		wasLive.current = live;
	}, [live, enabled, refetch]);
	// And once more when the swarm ends, over any read already on its way.
	const wasOpen = useRef(open);
	useEffect(() => {
		if (!open && wasOpen.current && enabled) void refetch();
		wasOpen.current = open;
	}, [open, enabled, refetch]);

	const earlier = useMutation({
		mutationFn: async () => {
			const cursor = queryClient.getQueryData<Feed | null>(queryKey)?.olderCursor;
			if (!cursor) return;
			const page = await readFeedPage(swarm, hostId, cursor, limit);
			if (!page) return;
			queryClient.setQueryData<Feed | null>(queryKey, (held) => {
				if (!held) return held;
				const seen = new Set(held.entries.map((entry) => entry.id));
				return { entries: [...held.entries, ...page.entries.filter((entry) => !seen.has(entry.id))], gaps: page.gaps, olderCursor: page.nextCursor };
			});
		},
	});
	const { mutate: loadEarlier, isPending: loadingEarlier, isError: earlierFailed } = earlier;
	// The cursor, not whether there is one: each page read moves it, so the next
	// is asked for even where the read was too quick to show as pending.
	const olderCursor = data?.olderCursor;
	const hasEarlier = Boolean(olderCursor);
	useEffect(() => {
		if (all && enabled && olderCursor && !loadingEarlier && !earlierFailed) loadEarlier();
	}, [all, enabled, olderCursor, loadingEarlier, earlierFailed, loadEarlier]);

	return {
		/** Undefined while the first read is out; false on a service without the route. */
		supported: data === null ? false : data || query.isError ? true : undefined,
		entries: data?.entries ?? NO_ENTRIES,
		loaded: Boolean(data),
		reportsMissing: Boolean(data && (data.gaps.reportsMayBeMissing || data.gaps.deletedSessions.length > 0)),
		deletedSessions: data?.gaps.deletedSessions,
		hasEarlier,
		loadEarlier: () => loadEarlier(),
		loadingEarlier,
		failed: query.isError || earlierFailed,
		retry: () => {
			if (earlierFailed) loadEarlier();
			if (query.isError) void refetch();
		},
	};
}

export type SwarmFeedState = ReturnType<typeof useSwarmFeed>;
