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
		// What the list asked for open swarms alone answers, where a test says.
		open: undefined as { data?: unknown } | undefined,
	},
}));
vi.mock("../../lib/host-clients", () => ({
	clientForSessionHost: () => ({
		GET: async (path: string, options: { params: { query: unknown } }) => {
			reads.push({ path, query: options.params.query });
			const { cursor = "", state } = options.params.query as { cursor?: string; state?: string };
			if (state === "open" && reply.open) return { response: { status: 200 }, ...reply.open };
			const answer = reply.byCursor[cursor] ?? reply.current;
			const data = answer.data as { swarms: { state: string }[] } | undefined;
			const filtered = data && state === "open" ? { data: { ...data, swarms: data.swarms.filter((row) => row.state === state) } } : {};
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
	reply.open = undefined;
});
afterEach(() => vi.useRealTimers());

describe("useChatSwarm", () => {
	it("asks for this chat's swarms in its project and keeps reading while one is open", async () => {
		reply.current = { data: { swarms: [swarm()] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
		expect(reads[0]).toEqual({ path: "/api/v1/swarms", query: { projectId: "storefront", sessionId: "chat", limit: 200, state: "open" } });
		await wait(11_000);
		// Each reading is two: the open swarms, then the newest page.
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

	it("reads the open ones only to a person's swarm, and the whole list to its end", async () => {
		reply.current = { data: { swarms: [commands("sw9")], nextCursor: "two" } };
		reply.byCursor = { two: { data: { swarms: [swarm()], nextCursor: "three" } }, three: { data: { swarms: [] } } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
		expect(reads.map((r) => (r.query as { cursor?: string }).cursor)).toEqual([undefined, "two", undefined, "two", "three"]);
	});

	it("stops after five pages of each read", async () => {
		reply.current = { data: { swarms: [commands("sw9")], nextCursor: "more" } };
		const { result } = read();

		await waitFor(() => expect(result.current.isPending).toBe(false));
		expect(result.current.swarm).toBeUndefined();
		expect(reads).toHaveLength(10);
	});

	it("finds an open swarm of the person's behind more newer goals than it pages through", async () => {
		const newer = swarm({ id: "sw2", state: "done", requestedAt: "2026-12-24T21:00:00Z" });
		reply.current = { data: { swarms: [newer, commands("sw9")], nextCursor: "more" } };
		reply.open = { data: { swarms: [swarm()] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
		// One of the open ones, five of the list.
		expect(reads).toHaveLength(6);
	});

	it("lists a person's older swarm from a later page, behind a newer one on the first", async () => {
		reply.current = { data: { swarms: [swarm({ id: "sw2", state: "done", requestedAt: "2026-12-24T21:00:00Z" })], nextCursor: "two" } };
		reply.byCursor = { two: { data: { swarms: [swarm({ state: "done" })] } } };
		reply.open = { data: { swarms: [] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarms.map((of) => of.id)).toEqual(["sw2", "sw1"]));
	});

	it("shows the newest settled swarm of a chat with none open", async () => {
		const older = swarm({ state: "failed" });
		reply.current = { data: { swarms: [swarm({ id: "sw2", state: "done", requestedAt: "2026-12-24T21:00:00Z" }), older] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw2"));
		expect(reads.map((r) => (r.query as { state?: string }).state)).toEqual(["open", undefined]);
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
