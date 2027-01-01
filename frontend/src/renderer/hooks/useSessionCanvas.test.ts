import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { type SessionCanvas, sessionCanvasQueryKey, storeCanvas, useSessionCanvas } from "./useSessionCanvas";

const { getMock } = vi.hoisted(() => ({ getMock: vi.fn() }));

vi.mock("../lib/api-client", () => ({
	apiClient: { GET: getMock },
	eventStreamBaseUrl: (baseUrl: string) => baseUrl,
	getApiBaseUrl: () => "http://127.0.0.1:8080",
	hasTrustedApiBaseUrl: () => true,
	subscribeApiBaseUrl: () => () => undefined,
}));

const canvas = (revision: number): SessionCanvas => ({ revision, frames: [], comments: [] });

type Deferred<T> = { promise: Promise<T>; resolve: (value: T) => void };
function deferred<T>(): Deferred<T> {
	let resolve!: (value: T) => void;
	const promise = new Promise<T>((res) => {
		resolve = res;
	});
	return { promise, resolve };
}

class FakeEventSource {
	static instances: FakeEventSource[] = [];
	readonly url: string;
	readyState = 1;
	closed = false;
	private listeners = new Map<string, Set<() => void>>();

	constructor(url: string) {
		this.url = url;
		FakeEventSource.instances.push(this);
	}

	addEventListener(type: string, listener: () => void): void {
		const set = this.listeners.get(type) ?? new Set();
		set.add(listener);
		this.listeners.set(type, set);
	}

	emit(type: string): void {
		if (this.closed) return;
		for (const listener of this.listeners.get(type) ?? []) listener();
	}

	close(): void {
		this.closed = true;
		this.readyState = 2;
	}
}

function makeWrapper(client: QueryClient) {
	return ({ children }: { children: ReactNode }) => createElement(QueryClientProvider, { client }, children);
}

describe("storeCanvas", () => {
	it("keeps a newer canvas over a late, older answer", () => {
		const client = new QueryClient();
		const key = sessionCanvasQueryKey("s1");
		storeCanvas(client, "s1", canvas(9));
		storeCanvas(client, "s1", canvas(8));
		expect(client.getQueryData<SessionCanvas>(key)?.revision).toBe(9);
		storeCanvas(client, "s1", canvas(10));
		expect(client.getQueryData<SessionCanvas>(key)?.revision).toBe(10);
	});
});

describe("held canvas comments", () => {
	it("stay held apart from the canvas a reply brings", async () => {
		const { holdCanvasComments, useHeldCanvasComments } = await import("./useSessionCanvas");
		const { result } = renderHook(() => useHeldCanvasComments("held-1"));
		act(() => holdCanvasComments("held-1", ["a", "b"], true));
		expect([...result.current]).toEqual(["a", "b"]);
		storeCanvas(new QueryClient(), "held-1", { revision: 3, frames: [], comments: [] });
		expect(result.current.has("a")).toBe(true);
		act(() => holdCanvasComments("held-1", ["a"], false));
		expect([...result.current]).toEqual(["b"]);
	});
});

describe("useSessionCanvas", () => {
	const originalEventSource = globalThis.EventSource;

	beforeEach(() => {
		getMock.mockReset();
		FakeEventSource.instances = [];
		globalThis.EventSource = FakeEventSource as unknown as typeof EventSource;
	});

	afterEach(() => {
		globalThis.EventSource = originalEventSource;
	});

	it("rereads once after the first read settles when changes arrive while it is still out", async () => {
		const first = deferred<{ data: SessionCanvas }>();
		const second = deferred<{ data: SessionCanvas }>();
		getMock.mockReturnValueOnce(first.promise).mockReturnValueOnce(second.promise);
		const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
		const { result, unmount } = renderHook(() => useSessionCanvas("s1", true), { wrapper: makeWrapper(client) });

		await waitFor(() => expect(getMock).toHaveBeenCalledTimes(1));
		expect(FakeEventSource.instances).toHaveLength(1);
		act(() => {
			FakeEventSource.instances[0].emit("canvas_changed");
			FakeEventSource.instances[0].emit("canvas_changed");
		});
		expect(getMock).toHaveBeenCalledTimes(1);

		await act(async () => {
			first.resolve({ data: canvas(1) });
			await Promise.resolve();
		});
		await waitFor(() => expect(getMock).toHaveBeenCalledTimes(2));

		await act(async () => {
			second.resolve({ data: canvas(2) });
			await Promise.resolve();
		});
		await waitFor(() => expect(result.current.data?.revision).toBe(2));
		expect(getMock).toHaveBeenCalledTimes(2);
		unmount();
		client.clear();
	});

	it("still does its one extra read when a change arrived during a first read that then fails", async () => {
		const firstAttempt = deferred<{ error: { error: { code: string; message: string } } }>();
		const firstRetry = deferred<{ error: { error: { code: string; message: string } } }>();
		const afterChange = deferred<{ data: SessionCanvas }>();
		getMock
			.mockReturnValueOnce(firstAttempt.promise)
			.mockReturnValueOnce(firstRetry.promise)
			.mockReturnValueOnce(afterChange.promise);
		const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
		const { result, unmount } = renderHook(() => useSessionCanvas("s-fail", true), { wrapper: makeWrapper(client) });

		await waitFor(() => expect(getMock).toHaveBeenCalledTimes(1));
		act(() => FakeEventSource.instances[0].emit("canvas_changed"));

		await act(async () => {
			firstAttempt.resolve({ error: { error: { code: "INTERNAL", message: "boom" } } });
			await Promise.resolve();
		});
		await waitFor(() => expect(getMock).toHaveBeenCalledTimes(2));

		await act(async () => {
			firstRetry.resolve({ error: { error: { code: "INTERNAL", message: "boom" } } });
			await Promise.resolve();
		});
		await waitFor(() => expect(getMock).toHaveBeenCalledTimes(3));

		await act(async () => {
			afterChange.resolve({ data: canvas(3) });
			await Promise.resolve();
		});
		await waitFor(() => expect(result.current.data?.revision).toBe(3));
		expect(getMock).toHaveBeenCalledTimes(3);
		unmount();
		client.clear();
	});

	it("keeps pending reads per session when two live sessions are open together", async () => {
		const s1First = deferred<{ data: SessionCanvas }>();
		const s2First = deferred<{ data: SessionCanvas }>();
		const callsBySession: Record<string, number> = {};
		getMock.mockImplementation((_path: string, opts: { params: { path: { sessionId: string } } }) => {
			const id = opts.params.path.sessionId;
			callsBySession[id] = (callsBySession[id] ?? 0) + 1;
			if (id === "s1") return callsBySession[id] === 1 ? s1First.promise : Promise.resolve({ data: canvas(12) });
			return callsBySession[id] === 1 ? s2First.promise : Promise.resolve({ data: canvas(22) });
		});

		const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
		const wrapper = makeWrapper(client);
		const h1 = renderHook(() => useSessionCanvas("s1", true, true), { wrapper });
		const h2 = renderHook(() => useSessionCanvas("s2", true, true), { wrapper });
		await waitFor(() => expect(callsBySession.s1).toBe(1));
		await waitFor(() => expect(callsBySession.s2).toBe(1));

		const s1Stream = FakeEventSource.instances.find((s) => s.url.includes("/s1/"))!;
		act(() => s1Stream.emit("canvas_changed"));

		await act(async () => {
			s1First.resolve({ data: canvas(11) });
			s2First.resolve({ data: canvas(21) });
			await Promise.resolve();
			await Promise.resolve();
		});
		await waitFor(() => expect(h1.result.current.data?.revision).toBe(12));
		await waitFor(() => expect(h2.result.current.data?.revision).toBe(21));
		expect(callsBySession.s1).toBe(2);
		expect(callsBySession.s2).toBe(1);
		h1.unmount();
		h2.unmount();
		client.clear();
	});

	it("keeps pending reads per session and drops them when the session or stream goes", async () => {
		const s1First = deferred<{ data: SessionCanvas }>();
		const s2First = deferred<{ data: SessionCanvas }>();
		const s3First = deferred<{ data: SessionCanvas }>();
		const callsBySession: Record<string, number> = {};
		getMock.mockImplementation((_path: string, opts: { params: { path: { sessionId: string } } }) => {
			const id = opts.params.path.sessionId;
			callsBySession[id] = (callsBySession[id] ?? 0) + 1;
			if (id === "s1") return callsBySession[id] === 1 ? s1First.promise : Promise.resolve({ data: canvas(12) });
			if (id === "s2") return callsBySession[id] === 1 ? s2First.promise : Promise.resolve({ data: canvas(22) });
			return callsBySession[id] === 1 ? s3First.promise : Promise.resolve({ data: canvas(32) });
		});

		const client = new QueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
		const wrapper = makeWrapper(client);

		// Two live sessions: a change for s1 does not trigger an extra read for s2.
		const h1 = renderHook(({ id, live }: { id: string; live: boolean }) => useSessionCanvas(id, true, live), {
			initialProps: { id: "s1", live: true },
			wrapper,
		});
		const h2 = renderHook(() => useSessionCanvas("s2", true, true), { wrapper });
		await waitFor(() => expect(callsBySession.s1).toBe(1));
		await waitFor(() => expect(callsBySession.s2).toBe(1));
		const s1Stream = FakeEventSource.instances.find((s) => s.url.includes("/s1/"))!;
		act(() => s1Stream.emit("canvas_changed"));

		// Switching h1 away from s1 drops s1's pending extra read and closes its stream.
		h1.rerender({ id: "s3", live: true });
		expect(s1Stream.closed).toBe(true);
		await waitFor(() => expect(callsBySession.s3).toBe(1));

		// s1 and s2 first reads finish: neither should run an extra read (s1 left, s2 had no change).
		await act(async () => {
			s1First.resolve({ data: canvas(11) });
			s2First.resolve({ data: canvas(21) });
			await Promise.resolve();
			await Promise.resolve();
		});
		await waitFor(() => expect(h2.result.current.data?.revision).toBe(21));
		expect(callsBySession.s1).toBe(1);
		expect(callsBySession.s2).toBe(1);

		// Stopping live stream on s3 drops s3's pending extra read too.
		const s3Stream = FakeEventSource.instances.find((s) => s.url.includes("/s3/"))!;
		act(() => s3Stream.emit("canvas_changed"));
		h1.rerender({ id: "s3", live: false });
		expect(s3Stream.closed).toBe(true);
		await act(async () => {
			s3First.resolve({ data: canvas(31) });
			await Promise.resolve();
			await Promise.resolve();
		});
		await waitFor(() => expect(h1.result.current.data?.revision).toBe(31));
		expect(callsBySession.s3).toBe(1);

		h1.unmount();
		h2.unmount();
		client.clear();
	});
});
