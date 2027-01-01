import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef, useState } from "react";
import type { components } from "../../../api/schema";
import { AoError } from "../../../../../packages/shared/telemetry/ao-error";
import { apiErrorCode } from "../../lib/api-client";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST, type HostId } from "../../lib/hosts";
import type { Swarm } from "./swarm-record";

export type SwarmFeedEntry = components["schemas"]["SwarmFeedEntry"];
type SwarmFeedPage = components["schemas"]["SwarmFeedResponse"];

/** What has been read of one swarm's feed, newest first. */
type Feed = {
	entries: SwarmFeedEntry[];
	gaps: SwarmFeedPage["gaps"];
	olderCursor?: string;
	/** Where the way back to a waiting question goes on at the next read. */
	resume?: { cursor: string; after: SwarmFeedEntry };
};

const FEED_POLL_MS = 5_000;
/** How long a page of the history may go unanswered before the feed says so. It is still waited for. */
export const FEED_ANSWER_MS = 15_000;
/** The most the service gives in one page. */
const FEED_PAGE_SIZE = 200;
/** How many pages one read follows back to what is already held. With a question waiting there is no limit. */
const FEED_CATCH_UP_PAGES = 10;
/** How many older pages one read of an open swarm reads again for a waiting question. */
const FEED_REREAD_PAGES = 2;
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
async function readFeedPage(swarm: Swarm, hostId: HostId | undefined, cursor?: string, limit?: number, signal?: AbortSignal): Promise<SwarmFeedPage | null> {
	const { data, error, response } = await clientForSessionHost(hostId).GET("/api/v1/swarms/{swarmId}/feed", {
		params: { path: { swarmId: swarm.id }, query: { projectId: swarm.projectId, cursor, limit } },
		signal,
	});
	if (error || !data?.entries) {
		if (response.status === 501 || apiErrorCode(error) === "ROUTE_NOT_FOUND") return null;
		throw new AoError("SWARM_FEED_UNREADABLE", "swarm feed unreadable");
	}
	return data;
}

/** Whether `page` has more after it and stops short of `entry`. */
function stopsShortOf(page: SwarmFeedPage, entry?: SwarmFeedEntry) {
	const last = page.entries[page.entries.length - 1];
	return Boolean(entry && page.nextCursor && last && isOlderEntry(entry, last));
}

/** `page` with those after it, while it stops short of `entry`, at most `pages` more. */
async function readOn(swarm: Swarm, hostId: HostId | undefined, page: SwarmFeedPage, entry: SwarmFeedEntry | undefined, pages: number, limit?: number) {
	for (let read = 0; read < pages && stopsShortOf(page, entry); read++) {
		const next = await readFeedPage(swarm, hostId, page.nextCursor, limit);
		if (!next) break;
		page = { ...next, entries: [...page.entries, ...next.entries] };
		// A page with nothing in it brings the read no nearer.
		if (!next.entries.length) break;
	}
	return page;
}

/**
 * At most `pages` older pages behind `page`, on the way back to `waiting`: from
 * `saved`, where the last read got to, or else from the end of `page`. `after`
 * is the entry they start after.
 */
async function readAgain(swarm: Swarm, hostId: HostId | undefined, page: SwarmFeedPage, waiting: SwarmFeedEntry, saved: Feed["resume"], pages: number) {
	const last = page.entries[page.entries.length - 1]!;
	const usable = saved && isOlderEntry(saved.after, last) && isOlderEntry(waiting, saved.after);
	const from = usable ? saved : { cursor: page.nextCursor, after: last };
	const first = await readFeedPage(swarm, hostId, from.cursor, FEED_PAGE_SIZE);
	return first && { after: from.after, page: await readOn(swarm, hostId, first, waiting, pages - 1, FEED_PAGE_SIZE) };
}

/**
 * What the sessions of one swarm said. The newest page is read again every five
 * seconds while `live` and the swarm is open, and once more when it ends. Older
 * pages are read once; behind a question still waiting they are read again, a
 * few at each read until it is reached. `all` reads every one of them.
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
		queryFn: async ({ signal }): Promise<Feed | null> => {
			const newest = await readFeedPage(swarm, hostId, undefined, limit, signal);
			if (!newest) return null;
			const before = queryClient.getQueryData<Feed | null>(queryKey);
			const newestHeld = before?.entries[0];
			// The oldest of them, so reaching it reaches the rest.
			const waiting = before?.entries.findLast(isWaitingQuestion);
			// Back to what is held. A waiting question would leave the list if this stopped before.
			const page = await readOn(swarm, hostId, newest, newestHeld, waiting ? Infinity : FEED_CATCH_UP_PAGES - 1, waiting ? FEED_PAGE_SIZE : limit);
			const fresh = page.entries;
			const last = fresh[fresh.length - 1];
			// A waiting question further back is read again a few pages at a time. A
			// swarm that has ended is read once more and no more, so all the way.
			const again =
				waiting && stopsShortOf(page, waiting) && !stopsShortOf(page, newestHeld)
					? await readAgain(swarm, hostId, page, waiting, open ? before?.resume : undefined, open ? FEED_REREAD_PAGES : Infinity)
					: null;
			// Read again: an older page may have arrived meanwhile.
			const held = queryClient.getQueryData<Feed | null>(queryKey);
			// The pages read are what there is from their oldest entry on, so only
			// what is older than that is kept. None of it where they never met.
			if (!page.nextCursor || !last) return { entries: fresh, gaps: page.gaps };
			const seen = new Set(fresh.map((entry) => entry.id));
			let kept = stopsShortOf(page, newestHeld) ? [] : (held?.entries ?? []).filter((entry) => !seen.has(entry.id) && isOlderEntry(entry, last));
			let olderCursor = kept.length ? held?.olderCursor : page.nextCursor;
			let resume: Feed["resume"];
			if (again) {
				const { entries, nextCursor } = again.page;
				const end = entries[entries.length - 1];
				// Likewise between where this one started and where it got.
				if (end || !nextCursor) {
					const beyond = nextCursor ? kept.filter((entry) => isOlderEntry(entry, end!)) : [];
					kept = [...kept.filter((entry) => !isOlderEntry(entry, again.after)), ...entries, ...beyond];
					if (!beyond.length) olderCursor = nextCursor;
					if (stopsShortOf(again.page, waiting)) resume = { cursor: nextCursor!, after: end! };
				}
			}
			return { entries: [...fresh, ...kept], gaps: page.gaps, olderCursor, resume };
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

	// The cursor, not whether there is one: each page read moves it, so the next
	// is asked for even where the read was too quick to show as pending.
	const olderCursor = data?.olderCursor;
	const hasEarlier = Boolean(olderCursor);
	const olderRead = useRef<AbortController>(undefined);
	const earlier = useMutation({
		mutationFn: async (cursor: string) => {
			olderRead.current = new AbortController();
			const page = await readFeedPage(swarm, hostId, cursor, limit, olderRead.current.signal);
			// Failed, or the page would be asked for again without end.
			if (!page) throw new AoError("SWARM_FEED_UNREADABLE", "swarm feed unreadable");
			queryClient.setQueryData<Feed | null>(queryKey, (held) => {
				// A refresh may have started the list over since: this page no longer follows it.
				if (held?.olderCursor !== cursor) return held;
				const seen = new Set(held.entries.map((entry) => entry.id));
				return { ...held, entries: [...held.entries, ...page.entries.filter((entry) => !seen.has(entry.id))], gaps: page.gaps, olderCursor: page.nextCursor };
			});
		},
	});
	const { mutate: loadEarlier } = earlier;
	// Of the page that is next now, not of one before it or of another swarm.
	const ofNext = hasEarlier && earlier.variables === olderCursor;
	const loadingEarlier = ofNext && earlier.isPending;
	const earlierFailed = ofNext && earlier.isError;
	useEffect(() => {
		if (all && enabled && olderCursor && !loadingEarlier && !earlierFailed) loadEarlier(olderCursor);
	}, [all, enabled, olderCursor, loadingEarlier, earlierFailed, loadEarlier]);

	// Counted, as the query forgets a failed first read each time it asks again by itself.
	const [retried, setRetried] = useState<{ swarmId: string; errors: number }>();
	const errorsAtRetry = retried?.swarmId === swarm.id ? retried.errors : undefined;
	const firstFailed = data === undefined && query.errorUpdateCount > (errorsAtRetry ?? 0);
	const firstOut = data === undefined && query.isFetching;
	const unanswered = loadingEarlier ? olderCursor : firstOut ? swarm.id : undefined;
	const [silent, setSilent] = useState(false);
	useEffect(() => {
		if (!unanswered) return;
		const timer = setTimeout(() => setSilent(true), FEED_ANSWER_MS);
		return () => {
			clearTimeout(timer);
			setSilent(false);
		};
	}, [unanswered, retried]);
	const earlierStopped = earlierFailed || (silent && loadingEarlier);
	const firstStopped = firstFailed || (silent && firstOut);

	return {
		/** Undefined until the first read is answered or given up on; false on a service without the route. */
		supported: data === null ? false : data || firstStopped || errorsAtRetry !== undefined ? true : undefined,
		entries: data?.entries ?? NO_ENTRIES,
		loaded: Boolean(data),
		reportsMissing: Boolean(data && (data.gaps.reportsMayBeMissing || data.gaps.deletedSessions.length > 0)),
		deletedSessions: data?.gaps.deletedSessions,
		hasEarlier,
		loadEarlier: () => {
			if (olderCursor) loadEarlier(olderCursor);
		},
		loadingEarlier,
		/** An older page failed, or has gone unanswered too long. */
		earlierStopped,
		failed: firstStopped || query.isError || earlierFailed,
		retry: () => {
			setRetried({ swarmId: swarm.id, errors: query.errorUpdateCount });
			// A read still out is called off first, so that no page is read twice at once.
			if (earlierStopped && olderCursor) {
				olderRead.current?.abort();
				loadEarlier(olderCursor);
			}
			if (data === undefined) void queryClient.cancelQueries({ queryKey, exact: true }).then(() => refetch());
			else if (query.isError) void refetch();
		},
	};
}

export type SwarmFeedState = ReturnType<typeof useSwarmFeed>;
