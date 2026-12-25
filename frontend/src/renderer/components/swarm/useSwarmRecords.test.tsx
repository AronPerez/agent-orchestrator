import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Swarm } from "./swarm-record";

const { reads, reply } = vi.hoisted(() => ({
	reads: [] as { path: string; query: unknown }[],
	reply: { current: {} as { data?: unknown; error?: unknown } },
}));
vi.mock("../../lib/host-clients", () => ({
	clientForSessionHost: () => ({
		GET: async (path: string, options: { params: { query: unknown } }) => {
			reads.push({ path, query: options.params.query });
			return reply.current;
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
});
afterEach(() => vi.useRealTimers());

describe("useChatSwarm", () => {
	it("asks for this chat's swarms in its project and keeps reading while one is open", async () => {
		reply.current = { data: { swarms: [swarm()] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
		expect(reads[0]).toEqual({ path: "/api/v1/swarms", query: { projectId: "storefront", sessionId: "chat" } });
		await wait(11_000);
		expect(reads).toHaveLength(3);
	});

	it("reads a finished swarm once", async () => {
		reply.current = { data: { swarms: [swarm({ state: "done" })] } };
		const { result } = read();

		await waitFor(() => expect(result.current.swarm?.id).toBe("sw1"));
		await wait(30_000);
		expect(reads).toHaveLength(1);
	});

	it("shows nothing on a service that keeps no swarm record", async () => {
		reply.current = { error: { code: "NOT_FOUND" } };
		const { result } = read();

		await waitFor(() => expect(result.current.isPending).toBe(false));
		expect(result.current.swarm).toBeUndefined();
		await wait(30_000);
		expect(reads).toHaveLength(1);
	});
});
