import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Swarm } from "./swarm-record";

const { reads, reply } = vi.hoisted(() => ({
	reads: [] as { path: string; query: unknown }[],
	reply: {
		current: {} as { data?: unknown; error?: unknown; response?: { status: number } },
		byCursor: {} as Record<string, { data?: unknown }>,
		// What the list asked for active swarms alone answers, where a test says.
		active: undefined as { data?: unknown } | undefined,
		// Stands in for the service, where a test pages a list of its own.
		serve: undefined as ((query: Record<string, string | undefined>) => unknown) | undefined,
	},
}));
vi.mock("../../lib/host-clients", () => ({
	clientForSessionHost: () => ({
		GET: async (path: string, options: { params: { query: unknown } }) => {
			reads.push({ path, query: options.params.query });
			const query = options.params.query as Record<string, string | undefined>;
			if (reply.serve) {
				const data = reply.serve(query);
				return data ? { response: { status: 200 }, data } : { response: { status: 500 }, error: { code: "INTERNAL" } };
			}
			const { cursor = "", state } = query;
			if (state === "active" && reply.active) return { response: { status: 200 }, ...reply.active };
			const answer = reply.byCursor[cursor] ?? reply.current;
			const data = answer.data as { swarms: { state: string }[] } | undefined;
			const filtered = data && state === "active" ? { data: { ...data, swarms: data.swarms.filter((row) => row.state === "open") } } : {};
			return { response: { status: 200 }, ...answer, ...filtered };
		},
	}),
}));

import { useChatSwarm } from "./useSwarmRecords";

const swarm = (overrides: Partial<Swarm> = {}): Swarm => ({
	id: "sw1",
	projectId: "storefront",
	clientMessageId: "ao-task-1",
	recipientSessionId: "orch",
	sentToSessionId: "orch",
	startedInSessionId: "chat",
	goal: "Add a size filter to the wishlist.",
	turnId: "turn-1",
	requestedAt: "2026-12-24T20:00:00Z",
	state: "open",
	workers: [],
	...overrides,
});

const read = () => {
	const client = new QueryClient();
	return renderHook(() => useChatSwarm({ projectId: "storefront", sessionId: "chat", enabled: true }), {
		wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider>,
	});
};
const wait = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

beforeEach(() => {
	vi.useFakeTimers({ shouldAdvanceTime: true });
	reads.length = 0;
	reply.byCursor = {};
	reply.active = undefined;
	reply.serve = undefined;
});
afterEach(() => vi.useRealTimers());

describe("useChatSwarm", () => {
	it("asks for this chat's swarms in its project and keeps reading while one is open", async () => {
		reply.current = { data: { swarms: [swarm()] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
		expect(reads[0]).toEqual({ path: "/api/v1/swarms", query: { projectId: "storefront", sessionId: "chat", limit: 200, state: "active" } });
		await wait(11_000);
		// Each reading is two: the active swarms, then the newest page.
		expect(reads).toHaveLength(6);
	});

	it("reads a chat with no live swarm again every half minute, so a new or retried goal shows", async () => {
		reply.current = { data: { swarms: [swarm({ state: "failed" })] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.state).toBe("failed"));
		await wait(20_000);
		expect(reads).toHaveLength(2);
		reply.current = { data: { swarms: [swarm()] } };
		await wait(11_000);
		await waitFor(() => expect(result.current.swarm?.state).toBe("open"));
	});

	// Goals sent by a command or a session land in the orchestrator's chat too.
	const commands = (id: string) => swarm({ id, startedInSessionId: undefined, startedFrom: "command", recipientSessionId: "chat" });

	/** `count` finished command goals, each a minute newer than the one before. */
	const finished = (count: number, from = 0) =>
		Array.from({ length: count }, (_, index) => ({
			...commands(`goal${from + index}`),
			clientMessageId: `message${from + index}`,
			state: "done" as const,
			requestedAt: new Date(Date.UTC(2026, 11, 24, 21, from + index)).toISOString(),
		}));

	/** Filters and pages a list as the service does, two records a page. */
	const serveList = (records: () => Swarm[]) => {
		reply.serve = ({ state, clientMessageId, cursor }) => {
			const found = records()
				.filter((row) => !state || (state === "active" ? row.state === "open" || row.workers.some((worker) => worker.state === "working") : row.state === state))
				.filter((row) => !clientMessageId || row.clientMessageId === clientMessageId)
				.sort((a, b) => Date.parse(b.requestedAt) - Date.parse(a.requestedAt));
			const from = Number(cursor ?? 0);
			return { swarms: found.slice(from, from + 2), nextCursor: found.length > from + 2 ? String(from + 2) : undefined };
		};
	};
	const asked = () =>
		reads.map(({ query }) => {
			const { state, cursor, clientMessageId } = query as Record<string, string | undefined>;
			return clientMessageId ?? state ?? `page ${cursor ?? 0}`;
		});

	it("reads the whole list to its end, however long, so an old goal of the person's is drawn", async () => {
		const all = [swarm({ state: "done" }), ...finished(13)];
		serveList(() => all);
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
		expect(result.current.swarms).toHaveLength(14);
	});

	it("after that reads only the active ones and the newest page, however long the chat", async () => {
		const all = [swarm({ state: "done" }), ...finished(5)];
		serveList(() => all);
		const { result } = read();
		await waitFor(() => expect(result.current.swarms).toHaveLength(6));

		reads.length = 0;
		await wait(31_000);
		expect(asked()).toEqual(["active", "page 0"]);
		expect(result.current.swarms).toHaveLength(6);
	});

	it("reads back to what it has when more goals arrived than one page holds", async () => {
		let all = [swarm({ state: "done" }), ...finished(3)];
		serveList(() => all);
		const { result } = read();
		await waitFor(() => expect(result.current.swarms).toHaveLength(4));

		all = [...all, ...finished(3, 10)];
		reads.length = 0;
		await wait(31_000);
		await waitFor(() => expect(result.current.swarms).toHaveLength(7));
		expect(asked()).toEqual(["active", "page 0", "page 2"]);
	});

	const worker = (state: "working" | "finished") => ({ name: "Filter", agent: "codex", task: "Filter.", state });

	it.each<[string, Partial<Swarm>, Partial<Swarm>]>([
		["its swarm ends", { state: "done" }, { state: "open" }],
		["its last worker stops", { state: "done", workers: [worker("finished")] }, { state: "done", workers: [worker("working")] }],
	])("reads an old goal once more when %s behind the newest page", async (_name, after, before) => {
		let old = swarm(before);
		serveList(() => [old, ...finished(4)]);
		const { result } = read();
		await waitFor(() => expect(result.current.swarms).toHaveLength(5));

		old = swarm(after);
		reads.length = 0;
		await wait(31_000);
		await waitFor(() => expect(result.current.swarms.at(-1)).toMatchObject(after));
		expect(asked()).toEqual(["active", "page 0", "ao-task-1"]);

		reads.length = 0;
		await wait(31_000);
		expect(asked()).toEqual(["active", "page 0"]);
	});

	it("follows the whole list again after a first read that failed part way", async () => {
		const all = [swarm({ state: "done" }), ...finished(5)];
		serveList(() => all);
		const list = reply.serve!;
		reply.serve = (query) => (query.cursor === "2" ? undefined : list(query));
		const { result } = read();
		await waitFor(() => expect(result.current.isPending).toBe(false));
		expect(result.current.swarms).toHaveLength(0);

		reply.serve = list;
		reads.length = 0;
		await wait(31_000);
		await waitFor(() => expect(result.current.swarms).toHaveLength(6));
		expect(asked()).toEqual(["active", "page 0", "page 2", "page 4"]);
	});

	it("stops following a cursor that does not advance, and shows what it read", async () => {
		// Ends by itself in the end, so a read that follows it cannot hang the test.
		reply.serve = () => ({ swarms: [swarm()], nextCursor: reads.length < 20 ? "same" : undefined });
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
		expect(asked()).toEqual(["active", "active", "page 0", "page same"]);
	});

	it("takes a failed goal behind the newest page as open again once a retry reopens it", async () => {
		let old = swarm({ state: "failed" });
		serveList(() => [old, ...finished(4)]);
		const { result } = read();
		await waitFor(() => expect(result.current.swarms).toHaveLength(5));

		old = swarm();
		await wait(31_000);
		await waitFor(() => expect(result.current.swarm).toMatchObject({ id: "sw1", state: "open" }));
		expect(result.current.swarms).toHaveLength(5);
	});

	it.each(["failed", "stopped"] as const)("takes a %s goal behind the newest page as a retry ended it between two reads", async (state) => {
		let old = swarm({ state });
		serveList(() => [old, ...finished(4)]);
		const { result } = read();
		await waitFor(() => expect(result.current.swarms).toHaveLength(5));

		old = swarm({ state: "done", result: "Added on the second try." });
		reads.length = 0;
		await wait(31_000);
		await waitFor(() => expect(result.current.swarm).toMatchObject({ state: "done", result: "Added on the second try." }));
		expect(asked()).toEqual(["active", "page 0", "failed", "stopped", "ao-task-1"]);
	});

	it("asks for the old failed ones as a list, not one read each", async () => {
		const failed = [0, 1, 2].map((index) => swarm({ id: `old${index}`, clientMessageId: `old-message${index}`, state: "failed" }));
		serveList(() => [...failed, ...finished(4)]);
		const { result } = read();
		await waitFor(() => expect(result.current.swarms).toHaveLength(7));

		reads.length = 0;
		await wait(31_000);
		// Two pages of the three failed ones, one of the stopped.
		expect(asked()).toEqual(["active", "page 0", "failed", "failed", "stopped"]);
		expect(result.current.swarms).toHaveLength(7);
	});

	it("lists a goal sent and ended between two reads", async () => {
		let all: Swarm[] = finished(3);
		serveList(() => all);
		const { result } = read();
		await waitFor(() => expect(result.current.swarms).toHaveLength(3));

		all = [...all, swarm({ state: "done", requestedAt: "2026-12-24T23:00:00Z" })];
		await wait(31_000);
		await waitFor(() => expect(result.current.swarm).toMatchObject({ id: "sw1", state: "done" }));
	});

	it("finds an open swarm of the person's behind more newer goals than one page holds", async () => {
		serveList(() => [swarm(), ...finished(30)]);
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
	});

	it("lists a person's older swarm from a later page, behind a newer one on the first", async () => {
		reply.current = { data: { swarms: [swarm({ id: "sw2", state: "done", requestedAt: "2026-12-24T21:00:00Z" })], nextCursor: "two" } };
		reply.byCursor = { two: { data: { swarms: [swarm({ state: "done" })] } } };
		reply.active = { data: { swarms: [] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarms.map((of) => of.id)).toEqual(["sw2", "sw1"]));
	});

	it("shows the newest settled swarm of a chat with none open", async () => {
		const older = swarm({ state: "failed" });
		reply.current = { data: { swarms: [swarm({ id: "sw2", state: "done", requestedAt: "2026-12-24T21:00:00Z" }), older] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw2"));
		expect(reads.map((r) => (r.query as { state?: string }).state)).toEqual(["active", undefined]);
	});

	it.each([
		["answers that it has no such route", { error: { code: "ROUTE_NOT_FOUND" }, response: { status: 404 } }],
		["does not implement it", { error: { code: "NOT_IMPLEMENTED" }, response: { status: 501 } }],
	])("asks once of a service that %s", async (_name, answer) => {
		reply.current = answer;
		const { result } = read();

		await waitFor(() => expect(result.current.isPending).toBe(false));
		expect(result.current.swarm).toBeUndefined();
		await wait(61_000);
		expect(reads).toHaveLength(1);
	});

	it("reads again after a first read that failed for a moment", async () => {
		reply.current = { error: { code: "INTERNAL" }, response: { status: 500 } };
		const { result } = read();

		await waitFor(() => expect(result.current.isPending).toBe(false));
		reply.current = { data: { swarms: [swarm()] } };
		await wait(31_000);
		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
	});
});
