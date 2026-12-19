import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, renderHook } from "@testing-library/react";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("./host-clients", () => ({ clientForSessionHost: vi.fn(), labelForHost: vi.fn() }));
vi.mock("../hooks/useHostConnection", () => ({ useConnectedHosts: () => [] }));
vi.mock("./api-error-exception", () => ({ apiErrorException: vi.fn() }));

import { nextDoneExpiryDelay, useDecisionAction, useDecisionBoard } from "../hooks/useDecisionInbox";
import type { DecisionBoard, DecisionCall } from "./decision-inbox";
import { decisionKeys } from "./decision-inbox";
import { footerParts, type DecisionSyncStatus } from "./decision-sync";
import { clientForSessionHost } from "./host-clients";

afterEach(() => {
	cleanup();
	vi.useRealTimers();
	vi.clearAllMocks();
});

const receivedAt = Date.parse("2026-12-01T12:00:00Z");
const cutoff = Date.parse("2026-11-24T11:00:00Z");
const board = (remaining: number, doneSince = new Date(cutoff).toISOString()): DecisionBoard => ({
	calls: [{ id: "finished", state: "done", retired: false, outcomeAt: new Date(cutoff + remaining).toISOString() } as DecisionCall],
	doneSince, needsYouCount: 0, servingHostId: "local",
});

describe("decision service timing boundaries", () => {
	it("refetches at the same cutoff deadline after the hook is evaluated again", async () => {
		vi.useFakeTimers();
		vi.setSystemTime(receivedAt);
		const get = vi.fn().mockResolvedValue({ data: board(90_000) });
		vi.mocked(clientForSessionHost).mockReturnValue({ GET: get } as never);
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const { result, rerender } = renderHook(() => useDecisionBoard(), { wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider> });
		await act(() => vi.advanceTimersByTimeAsync(0));
		expect(result.current.data).toBeDefined();
		await act(() => vi.advanceTimersByTimeAsync(30_000));
		rerender();
		await act(() => vi.advanceTimersByTimeAsync(60_249));
		expect(get).toHaveBeenCalledTimes(1);
		await act(() => vi.advanceTimersByTimeAsync(1));
		expect(get).toHaveBeenCalledTimes(2);
		client.clear();
	});

	it("keeps the board receipt time when a confirmed action updates cached calls", async () => {
		vi.useFakeTimers();
		vi.setSystemTime(receivedAt);
		const active = { id: "active", state: "needs_you" } as DecisionCall;
		const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
		client.setQueryData(decisionKeys.board(), { ...board(90_000), calls: [...board(90_000).calls, active], needsYouCount: 1 });
		const post = vi.fn().mockResolvedValue({ data: { ...active, state: "dismissed" } });
		vi.mocked(clientForSessionHost).mockReturnValue({ POST: post } as never);
		const { result } = renderHook(() => useDecisionAction(), { wrapper: ({ children }: { children: ReactNode }) => <QueryClientProvider client={client}>{children}</QueryClientProvider> });
		vi.advanceTimersByTime(30_000);
		await act(() => result.current.mutateAsync({ kind: "dismiss", callId: "active" }));
		const state = client.getQueryState<DecisionBoard>(decisionKeys.board());
		expect(state?.data?.calls.map((call) => call.id)).toEqual(["finished"]);
		expect(state?.dataUpdatedAt).toBe(receivedAt);
		expect(nextDoneExpiryDelay(state?.data, Date.now(), state?.dataUpdatedAt)).toBe(60_250);
		client.clear();
	});

	it("anchors Done expiry to the service cutoff and the original receipt time without drifting on reevaluation", () => {
		vi.useFakeTimers();
		vi.setSystemTime(receivedAt);
		const snapshot = board(90_000);
		expect(nextDoneExpiryDelay(snapshot, Date.now(), receivedAt)).toBe(90_250);
		vi.advanceTimersByTime(30_000);
		expect(nextDoneExpiryDelay(snapshot, Date.now(), receivedAt)).toBe(60_250);
		vi.advanceTimersByTime(60_000);
		expect(nextDoneExpiryDelay(snapshot, Date.now(), receivedAt)).toBe(60_000);
	});

	it("keeps the inclusive cutoff, minimum delay, cap and empty legacy cutoff fallback", () => {
		expect(nextDoneExpiryDelay(board(-1), receivedAt, receivedAt)).toBe(60_000);
		expect(nextDoneExpiryDelay(board(0), receivedAt, receivedAt)).toBe(60_000);
		expect(nextDoneExpiryDelay(board(1), receivedAt, receivedAt)).toBe(1_000);
		expect(nextDoneExpiryDelay(board(2 * 86_400_000), receivedAt, receivedAt)).toBe(86_400_000);
		const week = 7 * 86_400_000;
		const legacy = board(0, "");
		legacy.calls[0].outcomeAt = new Date(receivedAt - week + 60_000).toISOString();
		expect(nextDoneExpiryDelay(legacy, receivedAt, receivedAt)).toBe(60_250);
	});

	it.each([0, -1, 1, 300_000, 300_001])("uses the service's filtered clock warning value %i without a second threshold", (clockAheadMs) => {
		const status: DecisionSyncStatus = {
			hostId: "local", machineLabel: "This computer", origins: [], conflicts: [],
			peers: [{ hostId: "peer", label: "Peer", direction: "outbound", state: "linked_in_sync", inSync: true, clockAheadMs, lastSuccessAt: new Date(receivedAt).toISOString() }],
		};
		const parts = footerParts(status, new Date(receivedAt));
		expect(parts.filter((part) => part.kind === "problem")).toEqual(clockAheadMs > 0 ? [{ kind: "problem", machine: "Peer", reason: "clock_ahead", detail: String(clockAheadMs) }] : []);
	});
});
