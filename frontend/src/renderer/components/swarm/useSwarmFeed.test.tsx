import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { createFeedService, feedEntry, feedSwarm, FEED_PATH } from "./swarm-feed-service.fixtures";

type FeedQuery = { cursor?: string; limit?: number };
const { fake } = vi.hoisted(() => ({ fake: {} as { get: (path: string, query: FeedQuery, signal?: AbortSignal) => unknown } }));
vi.mock("../../lib/host-clients", () => ({
	clientForSessionHost: () => ({
		GET: async (path: string, options: { params: { query: FeedQuery }; signal?: AbortSignal }) => fake.get(path, options.params.query, options.signal),
	}),
}));

import { FEED_ANSWER_MS, useSwarmFeed } from "./useSwarmFeed";

const service = createFeedService();
/** The page size each read asked for. */
let limits: (number | undefined)[] = [];
const serve = (path: string, query: FeedQuery, signal?: AbortSignal) => {
	expect(path).toBe(FEED_PATH);
	limits.push(query.limit);
	return service.get(query, signal);
};

type Props = { id?: string; state?: "open" | "done"; enabled?: boolean; live?: boolean; all?: boolean };

function read(initialProps: Props = {}) {
	const client = new QueryClient();
	return renderHook(({ id = "sw1", state = "open", enabled = true, live = true, all = false }: Props) => useSwarmFeed(feedSwarm({ id, state }), { enabled, live, all }), {
		initialProps,
		wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
	});
}

/** Lets `ms` pass, and the update a read then hands over. */
const pass = async (ms = 0) => {
	await act(() => vi.advanceTimersByTimeAsync(ms));
	await act(() => vi.advanceTimersByTimeAsync(1));
};
const lines = (view: ReturnType<typeof read>) => view.result.current.entries.map((entry) => entry.text);

beforeEach(() => {
	service.reset();
	fake.get = serve;
	limits = [];
	vi.useFakeTimers();
});
afterEach(() => vi.useRealTimers());

describe("useSwarmFeed", () => {
	it("reads the newest page again every five seconds, and a known entry replaces the old one", async () => {
		service.write(feedEntry(1), feedEntry(2, { id: "question:q1", kind: "question", to: undefined, state: "pending" }));
		const view = read();
		await pass();
		expect(view.result.current.supported).toBe(true);
		expect(lines(view)).toEqual(["Line 2", "Line 1"]);

		service.write(feedEntry(2, { id: "question:q1", kind: "question", to: undefined, state: "resolved" }), feedEntry(3));
		await pass(5_000);
		expect(lines(view)).toEqual(["Line 3", "Line 2", "Line 1"]);
		expect(view.result.current.entries[1]!.state).toBe("resolved");
		expect(service.reads).toEqual([undefined, undefined]);
	});

	it("reads once while only the workers show, and at once on coming to the list", async () => {
		service.write(feedEntry(1));
		const view = read({ live: false });
		await pass();
		await pass(20_000);
		expect(service.reads).toHaveLength(1);

		view.rerender({ live: true });
		await pass();
		expect(service.reads).toHaveLength(2);
	});

	it("reads once more when the swarm ends, and no more", async () => {
		service.write(feedEntry(1));
		const view = read();
		await pass();

		service.write(feedEntry(2));
		view.rerender({ state: "done" });
		await pass();
		expect(lines(view)).toEqual(["Line 2", "Line 1"]);
		await pass(20_000);
		expect(service.reads).toHaveLength(2);
	});

	it("reads an older page once, on asking, and keeps it through later reads", async () => {
		service.pageSize = 2;
		service.write(feedEntry(1), feedEntry(2), feedEntry(3), feedEntry(4));
		const view = read();
		await pass();
		expect(lines(view)).toEqual(["Line 4", "Line 3"]);
		expect(view.result.current.hasEarlier).toBe(true);

		await act(async () => view.result.current.loadEarlier());
		await pass();
		expect(lines(view)).toEqual(["Line 4", "Line 3", "Line 2", "Line 1"]);
		expect(view.result.current.hasEarlier).toBe(false);

		service.reads = [];
		await pass(5_000);
		expect(service.reads).toEqual([undefined]);
		expect(lines(view)).toHaveLength(4);
		expect(view.result.current.hasEarlier).toBe(false);
	});

	it("orders times finer than a millisecond, so a later read drops nothing at a page's edge", async () => {
		service.pageSize = 2;
		const at = (fraction: string) => `2026-06-10T09:02:00.000${fraction}Z`;
		// Newest first, as the service sorts them: the two differ only past the millisecond, against their ids.
		service.write(
			feedEntry(3),
			feedEntry(2, { id: "message:a", at: at("9"), text: "Later" }),
			feedEntry(2, { id: "message:z", at: at("1"), text: "Earlier" }),
			feedEntry(1),
			feedEntry(0),
		);
		const view = read();
		await pass();
		act(() => view.result.current.loadEarlier());
		await pass();
		expect(lines(view)).toEqual(["Line 3", "Later", "Earlier", "Line 1"]);

		await pass(5_000);
		expect(lines(view)).toEqual(["Line 3", "Later", "Earlier", "Line 1"]);
	});

	it("follows the pages back to what it holds when more than one page arrived", async () => {
		service.pageSize = 2;
		service.write(feedEntry(1), feedEntry(2));
		const view = read();
		await pass();

		service.write(feedEntry(3), feedEntry(4), feedEntry(5), feedEntry(6), feedEntry(7));
		await pass(5_000);
		expect(lines(view)).toEqual(["Line 7", "Line 6", "Line 5", "Line 4", "Line 3", "Line 2", "Line 1"]);
	});

	const question = (state: string) => feedEntry(1, { id: "question:q1", kind: "question", to: undefined, state });
	const later = (count: number) => Array.from({ length: count }, (_, index) => feedEntry(index + 2));
	const stateOf = (view: ReturnType<typeof read>) => view.result.current.entries.find((entry) => entry.id === "question:q1")?.state;
	/** A held question still waiting, with `count` entries newer than it. */
	async function waitingBehind(count: number, pageSize: number) {
		service.pageSize = pageSize;
		service.write(question("pending"));
		const view = read();
		await pass();
		service.write(...later(count));
		await pass(5_000);
		service.reads = [];
		return view;
	}

	it("reads back to a waiting question behind the newest page, until it is answered", async () => {
		const view = await waitingBehind(5, 2);
		service.write(question("resolved"));
		await pass(5_000);
		expect(stateOf(view)).toBe("resolved");
		expect(service.reads).toHaveLength(3);
		expect(lines(view)).toHaveLength(6);

		service.reads = [];
		await pass(5_000);
		expect(service.reads).toEqual([undefined]);
		expect(lines(view)).toHaveLength(6);
	});

	it("reads back to a waiting question once more when the swarm ends", async () => {
		const view = await waitingBehind(5, 2);
		service.write(question("resolved"));
		view.rerender({ state: "done" });
		await pass();
		expect(stateOf(view)).toBe("resolved");
	});

	it("reads three pages at most in one refresh behind a waiting question, and still shows its answer", async () => {
		// The service's own page sizes: 100 for the newest, and what is asked for after it.
		fake.get = (path, query) => {
			service.pageSize = query.limit ?? 100;
			return serve(path, query);
		};
		service.write(question("pending"));
		const view = read();
		await pass();
		for (let batch = 0; batch < 5; batch++) {
			service.write(...Array.from({ length: 1_000 }, (_, index) => feedEntry(batch * 1_000 + index + 2)));
			await pass(5_000);
		}
		expect(lines(view)).toHaveLength(5_001);

		service.reads = [];
		limits = [];
		await pass(5_000);
		expect(limits).toEqual([undefined, 200, 200]);
		service.write(question("resolved"));
		// 4,901 entries behind the newest page, 400 of them a refresh.
		for (let refresh = 0; refresh < 13 && stateOf(view) === "pending"; refresh++) {
			service.reads = [];
			await pass(5_000);
			expect(service.reads.length).toBeLessThanOrEqual(3);
		}
		expect(stateOf(view)).toBe("resolved");
		expect(lines(view)).toHaveLength(5_001);

		service.reads = [];
		await pass(5_000);
		expect(service.reads).toEqual([undefined]);
	});

	it("carries on at the next refresh from where the last one stopped, and then starts over", async () => {
		await waitingBehind(12, 1);
		const readAt = async () => {
			service.reads = [];
			await pass(5_000);
			return service.reads.slice(1);
		};
		const first = await readAt();
		const places = [first];
		for (let refresh = 1; refresh < 6; refresh++) places.push(await readAt());
		expect(places.flat()).toEqual(Array.from({ length: 12 }, (_, index) => `message:m${13 - index}`));
		expect(await readAt()).toEqual(first);
	});

	it("keeps its place behind a waiting question when an older page is asked for", async () => {
		service.pageSize = 2;
		service.write(feedEntry(1), feedEntry(2), feedEntry(3), feedEntry(4, { id: "question:q1", kind: "question", to: undefined, state: "pending" }));
		const view = read();
		await pass();
		service.write(...[5, 6, 7, 8, 9, 10, 11, 12].map((minute) => feedEntry(minute)));
		// One read to catch up, one that gets part of the way back.
		await pass(5_000);
		await pass(5_000);
		await act(async () => view.result.current.loadEarlier());
		await pass();
		expect(lines(view)).toHaveLength(12);

		service.reads = [];
		await pass(5_000);
		expect(service.reads).toEqual([undefined, "message:m7", "message:m5"]);
		expect(lines(view)).toHaveLength(12);
		expect(view.result.current.hasEarlier).toBe(false);
	});

	it("reads all the way to a waiting question when the swarm ends part of the way there", async () => {
		const view = await waitingBehind(12, 1);
		await pass(5_000);
		service.write(question("resolved"), feedEntry(12, { text: "Changed" }));
		view.rerender({ state: "done" });
		await pass();
		expect(stateOf(view)).toBe("resolved");
		expect(lines(view)).toContain("Changed");
		expect(lines(view)).toHaveLength(13);
	});

	it("drops a waiting question the service no longer has, and stops reading back", async () => {
		const view = await waitingBehind(6, 1);
		service.entries = service.entries.filter((entry) => entry.id !== "question:q1");
		for (let refresh = 0; refresh < 3; refresh++) await pass(5_000);
		expect(stateOf(view)).toBeUndefined();
		expect(view.result.current.hasEarlier).toBe(false);
		service.reads = [];
		await pass(5_000);
		expect(service.reads).toEqual([undefined]);
	});

	it("reads back no more than ten pages to catch up where nothing waits", async () => {
		service.pageSize = 1;
		service.write(feedEntry(1));
		const view = read();
		await pass();
		service.write(...later(12));
		service.reads = [];
		await pass(5_000);
		expect(service.reads).toHaveLength(10);
		expect(lines(view)).toHaveLength(10);
		expect(view.result.current.hasEarlier).toBe(true);
	});

	it("stops reading back at a page with no entries", async () => {
		await waitingBehind(5, 2);
		let reads = 0;
		fake.get = (path, query) => {
			reads++;
			return query.cursor ? { data: { entries: [], nextCursor: query.cursor, gaps: service.gaps }, response: { status: 200 } } : serve(path, query);
		};
		await pass(5_000);
		expect(reads).toBe(2);
	});

	it("reads every page when all of them are wanted", async () => {
		service.pageSize = 2;
		service.write(...[1, 2, 3, 4, 5].map((minute) => feedEntry(minute)));
		const view = read({ all: true });
		for (let turn = 0; turn < 5; turn++) await pass();
		expect(lines(view)).toHaveLength(5);
		expect(view.result.current.hasEarlier).toBe(false);
	});

	it("says a service without the route has no feed, and stops asking", async () => {
		service.failure = { status: 404, code: "ROUTE_NOT_FOUND" };
		const view = read();
		await pass();
		await pass(20_000);
		expect(view.result.current.supported).toBe(false);
		expect(view.result.current.failed).toBe(false);
		expect(service.reads).toHaveLength(1);
	});

	it("keeps what was read when a read fails, and reads again on retry", async () => {
		service.write(feedEntry(1));
		const view = read();
		await pass();

		service.failure = { status: 500, code: "INTERNAL" };
		await pass(5_000);
		expect(view.result.current.failed).toBe(true);
		expect(lines(view)).toEqual(["Line 1"]);

		service.failure = undefined;
		service.write(feedEntry(2));
		await act(async () => view.result.current.retry());
		await pass();
		expect(view.result.current.failed).toBe(false);
		expect(lines(view)).toEqual(["Line 2", "Line 1"]);
	});

	it("gives up on a first read without an answer, and still takes a late one", async () => {
		service.write(feedEntry(1));
		service.silent = () => true;
		const view = read();
		await pass(FEED_ANSWER_MS - 100);
		expect(view.result.current).toMatchObject({ supported: undefined, failed: false });
		await pass(100);
		expect(view.result.current).toMatchObject({ supported: true, failed: true, loaded: false });
		// Nothing was sent after it, not even by the clock.
		expect(service.waiting).toHaveLength(1);

		service.waiting[0]!.answer();
		await pass();
		expect(view.result.current).toMatchObject({ failed: false, loaded: true });
	});

	it("takes a late word that the service has no feed", async () => {
		service.silent = () => true;
		const view = read();
		await pass(FEED_ANSWER_MS);
		service.failure = { status: 404, code: "ROUTE_NOT_FOUND" };
		service.waiting[0]!.answer();
		await pass();
		expect(view.result.current).toMatchObject({ supported: false, failed: false });
	});

	it("calls a silent first read off before it asks again", async () => {
		service.write(feedEntry(1));
		service.silent = () => true;
		const view = read();
		await pass(FEED_ANSWER_MS);
		await act(async () => view.result.current.retry());
		await pass();
		expect(service.waiting.map(({ signal }) => signal!.aborted)).toEqual([true, false]);
		expect(view.result.current).toMatchObject({ supported: true, failed: false, loaded: false });
		await pass(FEED_ANSWER_MS);
		expect(view.result.current.failed).toBe(true);
	});

	it("stays failed while it asks again by itself", async () => {
		service.failure = { status: 500, code: "INTERNAL" };
		const view = read();
		await pass();
		expect(view.result.current).toMatchObject({ supported: true, failed: true });
		service.silent = () => true;
		await pass(5_000);
		expect(service.waiting).toHaveLength(1);
		expect(view.result.current).toMatchObject({ supported: true, failed: true });
	});

	it.each([
		["fails", { status: 500, code: "INTERNAL" }],
		["is not known to the service any more", { status: 404, code: "ROUTE_NOT_FOUND" }],
	])("asks no more for an older page that %s, until Retry", async (_, failure) => {
		service.pageSize = 1;
		service.write(feedEntry(1), feedEntry(2));
		const failing = async (path: string, query: FeedQuery) => {
			// As long as an answer takes: one at once would hide a loop.
			await new Promise((resolve) => setTimeout(resolve, 10));
			service.failure = query.cursor ? failure : undefined;
			return serve(path, query);
		};
		fake.get = failing;
		const view = read({ all: true });
		const older = () => service.reads.filter((cursor) => cursor !== undefined);
		await pass(20_000);
		expect(older()).toHaveLength(1);
		expect(view.result.current).toMatchObject({ supported: true, earlierStopped: true });

		await act(async () => view.result.current.retry());
		await pass(20_000);
		expect(older()).toHaveLength(2);
		expect(lines(view)).toEqual(["Line 2"]);

		fake.get = serve;
		service.failure = undefined;
		await act(async () => view.result.current.retry());
		await pass();
		expect(lines(view)).toEqual(["Line 2", "Line 1"]);
	});

	it("does not take one swarm's stopped history for another's", async () => {
		service.pageSize = 1;
		service.write(feedEntry(1), feedEntry(2));
		service.silent = (cursor) => cursor !== undefined;
		const view = read({ all: true });
		await pass(FEED_ANSWER_MS);
		expect(view.result.current).toMatchObject({ earlierStopped: true, failed: false });

		service.entries = [];
		service.silent = undefined;
		service.write(feedEntry(3), feedEntry(4));
		view.rerender({ id: "sw2", all: true });
		for (let turn = 0; turn < 3; turn++) await pass();
		expect(view.result.current.earlierStopped).toBe(false);
		expect(lines(view)).toEqual(["Line 4", "Line 3"]);
	});

	it("drops an older page that no longer follows the list", async () => {
		service.pageSize = 1;
		service.write(feedEntry(1), feedEntry(2));
		const view = read();
		await pass();
		service.silent = (cursor) => cursor === "message:m2";
		act(() => view.result.current.loadEarlier());
		await pass();
		// More came than one refresh follows back, so the list starts over.
		service.write(...later(14).slice(1));
		await pass(5_000);
		const fresh = lines(view);
		expect(fresh).toHaveLength(10);
		service.waiting[0]!.answer();
		await pass();
		expect(lines(view)).toEqual(fresh);
		expect(view.result.current.hasEarlier).toBe(true);
	});

	it("says reports may be missing for a deleted session", async () => {
		service.gaps = { deletedSessions: ["w2"], reportsMayBeMissing: false };
		const view = read();
		await pass();
		expect(view.result.current.reportsMissing).toBe(true);
		expect(view.result.current.deletedSessions).toEqual(["w2"]);
	});
});
