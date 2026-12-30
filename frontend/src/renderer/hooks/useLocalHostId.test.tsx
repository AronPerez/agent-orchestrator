import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { renderHook } from "@testing-library/react";
import { act, type PropsWithChildren } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DaemonStatus } from "../../shared/daemon-status";

const mocks = vi.hoisted(() => ({
	get: vi.fn(),
	getStatus: vi.fn(),
	pushStatus: undefined as ((status: DaemonStatus) => void) | undefined,
}));

vi.mock("../lib/api-client", async (importOriginal) => ({
	...(await importOriginal<typeof import("../lib/api-client")>()),
	apiClient: { GET: mocks.get },
}));
vi.mock("../lib/bridge", () => ({
	aoBridge: {
		daemon: {
			getStatus: mocks.getStatus,
			onStatus: (listener: (status: DaemonStatus) => void) => {
				mocks.pushStatus = listener;
				return () => undefined;
			},
		},
	},
}));
vi.mock("../lib/event-transport", () => ({ createEventTransport: () => ({ connect: () => () => undefined }) }));

import { applyDaemonStatus } from "../lib/daemon-status";
import { getApiBaseUrl } from "../lib/api-client";
import { ShellProvider, type ShellContextValue } from "../lib/shell-context";
import { useDaemonStatus } from "./useDaemonStatus";
import { useLocalHostId } from "./useLocalHostId";

const answer = (hostId: string) => ({ data: { hostId } });
const failure = { error: { message: "unavailable" } };
const TEN_MINUTES = 10 * 60_000;

let client: QueryClient;

function wrapper({ children }: PropsWithChildren) {
	return <QueryClientProvider client={client}>{children}</QueryClientProvider>;
}

/** Runs timers, and the reads they start, inside act. */
async function advance(ms: number) {
	await act(async () => {
		await vi.advanceTimersByTimeAsync(ms);
	});
}

/** One turn of answers; React Query's queued updates need 1 ms on the fake clock. */
const settle = () => advance(1);

beforeEach(() => {
	applyDaemonStatus({ state: "stopped" });
	vi.useFakeTimers();
	client = new QueryClient({ defaultOptions: { queries: { gcTime: Infinity } } });
	mocks.get.mockReset();
	mocks.getStatus.mockReset();
	mocks.pushStatus = undefined;
});

afterEach(() => {
	vi.restoreAllMocks();
	client.clear();
	vi.useRealTimers();
});

describe("useLocalHostId", () => {
	it("reads the id again after failed reads, well inside a waiting link's 15 seconds", async () => {
		mocks.get.mockResolvedValueOnce(failure).mockResolvedValueOnce(failure).mockResolvedValue(answer("h_local"));
		const { result } = renderHook(() => useLocalHostId(), { wrapper });
		await settle();
		expect(mocks.get).toHaveBeenCalledTimes(1);
		expect(result.current).toBeUndefined();

		await advance(12_000);
		expect(result.current).toBe("h_local");
		expect(mocks.get).toHaveBeenCalledTimes(3);

		await advance(TEN_MINUTES);
		expect(mocks.get).toHaveBeenCalledTimes(3);
		expect(vi.getTimerCount()).toBe(0);
	});

	it("reads a healthy daemon once and leaves no timer running", async () => {
		mocks.get.mockResolvedValue(answer("h_local"));
		const { result } = renderHook(() => useLocalHostId(), { wrapper });
		await advance(TEN_MINUTES);
		expect(result.current).toBe("h_local");
		expect(mocks.get).toHaveBeenCalledTimes(1);
		expect(vi.getTimerCount()).toBe(0);
	});

	it("keeps a good id when a later read of the same daemon fails", async () => {
		mocks.get.mockResolvedValueOnce(answer("h_local")).mockResolvedValueOnce(failure).mockResolvedValue(answer("h_local"));
		const seen: Array<string | undefined> = [];
		renderHook(() => { seen.push(useLocalHostId()); }, { wrapper });
		await settle();
		expect(seen.at(-1)).toBe("h_local");
		const loaded = seen.length;

		await act(async () => { await client.invalidateQueries({ queryKey: ["local-host-identity"] }); });
		await advance(TEN_MINUTES);
		expect(mocks.get).toHaveBeenCalledTimes(3);
		expect(seen.slice(loaded).every((id) => id === "h_local")).toBe(true);
		expect(vi.getTimerCount()).toBe(0);
	});

	it("asks less and less often, up to a minute apart, and quickly again for a new outage", async () => {
		let reply: unknown = failure;
		const askedAt: number[] = [];
		mocks.get.mockImplementation(async () => {
			askedAt.push(Date.now());
			return reply;
		});
		const gaps = () => askedAt.slice(1).map((at, index) => Math.round((at - askedAt[index]) / 1000));
		renderHook(() => useLocalHostId(), { wrapper });
		await advance(TEN_MINUTES);
		expect(gaps().slice(0, 6)).toEqual([5, 5, 10, 20, 40, 60]);
		expect(Math.max(...gaps())).toBe(60);

		reply = answer("h_local");
		await advance(60_000);
		askedAt.length = 0;
		reply = failure;
		await act(async () => { await client.invalidateQueries({ queryKey: ["local-host-identity"] }); });
		await advance(21_000);
		expect(gaps()).toEqual([5, 5, 10]);
	});

	it("does not ask while the window is hidden, and asks again once it is shown", async () => {
		mocks.get.mockResolvedValue(failure);
		const visibility = vi.spyOn(document, "visibilityState", "get").mockReturnValue("visible");
		renderHook(() => useLocalHostId(), { wrapper });
		await settle();

		visibility.mockReturnValue("hidden");
		await advance(TEN_MINUTES);
		expect(mocks.get).toHaveBeenCalledTimes(1);

		visibility.mockReturnValue("visible");
		await advance(5_000);
		expect(mocks.get).toHaveBeenCalledTimes(2);
	});

	it("requests nothing while disabled, and stops retrying once disabled", async () => {
		mocks.get.mockResolvedValue(failure);
		const { rerender } = renderHook(({ enabled }) => useLocalHostId(enabled), { initialProps: { enabled: false }, wrapper });
		await advance(TEN_MINUTES);
		expect(mocks.get).not.toHaveBeenCalled();

		rerender({ enabled: true });
		await settle();
		expect(mocks.get).toHaveBeenCalledTimes(1);
		rerender({ enabled: false });
		await advance(TEN_MINUTES);
		expect(mocks.get).toHaveBeenCalledTimes(1);
		expect(vi.getTimerCount()).toBe(0);
	});

	it("stops retrying on unmount", async () => {
		mocks.get.mockResolvedValue(failure);
		const { unmount } = renderHook(() => useLocalHostId(), { wrapper });
		await settle();
		unmount();
		await advance(TEN_MINUTES);
		expect(mocks.get).toHaveBeenCalledTimes(1);
		expect(vi.getTimerCount()).toBe(0);
	});

	it("waits for the shell's daemon to be ready before a page inside the shell reads the id", async () => {
		mocks.get.mockResolvedValue(answer("h_local"));
		let daemonStatus: DaemonStatus = { state: "stopped" };
		const { result, rerender } = renderHook(() => useLocalHostId(), {
			wrapper: ({ children }) => wrapper({ children: <ShellProvider value={{ daemonStatus } as ShellContextValue}>{children}</ShellProvider> }),
		});
		await advance(TEN_MINUTES);
		expect(mocks.get).not.toHaveBeenCalled();

		daemonStatus = { state: "ready", port: 4555, pid: 101 };
		rerender();
		await settle();
		expect(result.current).toBe("h_local");
	});

	describe("when the daemon changes", () => {
		let unmountShell: () => void;
		// The shell's own wiring: the real daemon status decides when the id is read.
		async function renderWithDaemon(first: DaemonStatus) {
			mocks.getStatus.mockResolvedValue(first);
			const seen: Array<{ pid?: number; port?: number; id?: string }> = [];
			({ unmount: unmountShell } = renderHook(() => {
				const { state, pid, port } = useDaemonStatus(client);
				seen.push({ pid, port, id: useLocalHostId(state === "ready") });
			}, { wrapper }));
			// One turn for the status to arrive, one for the read it enables.
			await settle();
			await settle();
			return seen;
		}
		const push = async (status: DaemonStatus) => {
			mocks.getStatus.mockResolvedValue(status);
			await act(async () => {
				mocks.pushStatus!(status);
				await vi.advanceTimersByTimeAsync(1);
			});
		};
		const identityReads = () => mocks.get.mock.calls.filter(([path]) => path === "/api/v1/identity").length;

		it.each([
			["process", { state: "ready", port: 4555, pid: 102 }],
			["port", { state: "ready", port: 4556, pid: 101 }],
		] as Array<[string, DaemonStatus]>)("never shows the old id for a new %s, then gives the new one", async (_change, next) => {
			let answerNew!: (value: unknown) => void;
			mocks.get.mockResolvedValueOnce(answer("h_old")).mockImplementationOnce(() => new Promise((resolve) => { answerNew = resolve; }));
			const seen = await renderWithDaemon({ state: "ready", port: 4555, pid: 101 });
			expect(seen.at(-1)).toEqual({ port: 4555, pid: 101, id: "h_old" });

			await push(next);
			const ofNewDaemon = () => seen.filter(({ pid, port }) => pid === next.pid && port === next.port);
			expect(ofNewDaemon().length).toBeGreaterThan(0);
			expect(ofNewDaemon().every(({ id }) => id === undefined)).toBe(true);

			await act(async () => {
				answerNew(answer("h_new"));
				await vi.advanceTimersByTimeAsync(1);
			});
			expect(seen.at(-1)).toEqual({ port: next.port, pid: next.pid, id: "h_new" });
			expect(ofNewDaemon().some(({ id }) => id === "h_old")).toBe(false);
		});

		it("gives every mounted reader the new id, read from the new port, even one that does not re-render itself", async () => {
			const askedAt: Array<string | null> = [];
			mocks.get.mockImplementation(async () => {
				askedAt.push(getApiBaseUrl());
				return answer(askedAt.length === 1 ? "h_old" : "h_new");
			});
			const shell = await renderWithDaemon({ state: "ready", port: 4555, pid: 101 });
			const page: Array<string | undefined> = [];
			renderHook(() => { page.push(useLocalHostId()); }, { wrapper });
			await settle();
			expect(page).toEqual(["h_old"]);

			await push({ state: "ready", port: 4556, pid: 102 });
			await settle();
			expect(shell.at(-1)?.id).toBe("h_new");
			expect(shell.filter(({ pid }) => pid === 102).some(({ id }) => id === "h_old")).toBe(false);
			expect(page.at(-1)).toBe("h_new");
			expect(page.slice(1)).not.toContain("h_old");
			expect(askedAt).toEqual(["http://127.0.0.1:4555", "http://127.0.0.1:4556"]);
		});

		it("ignores the old daemon's answer when it arrives after the change", async () => {
			let answerOld!: (value: unknown) => void;
			mocks.get.mockImplementationOnce(() => new Promise((resolve) => { answerOld = resolve; })).mockResolvedValue(answer("h_new"));
			const seen = await renderWithDaemon({ state: "ready", port: 4555, pid: 101 });
			await push({ state: "ready", port: 4555, pid: 102 });
			await act(async () => {
				answerOld(answer("h_old"));
				await vi.advanceTimersByTimeAsync(1);
			});
			await advance(TEN_MINUTES);
			expect(seen.at(-1)?.id).toBe("h_new");
			expect(seen.some(({ id }) => id === "h_old")).toBe(false);
			expect(identityReads()).toBe(2);
		});

		it("gives the new id after a restart that passes through stopped", async () => {
			mocks.get.mockResolvedValueOnce(answer("h_old")).mockResolvedValue(answer("h_new"));
			const seen = await renderWithDaemon({ state: "ready", port: 4555, pid: 101 });
			await push({ state: "stopped" });
			expect(identityReads()).toBe(1);
			await push({ state: "ready", port: 4555, pid: 102 });
			await settle();
			expect(seen.at(-1)?.id).toBe("h_new");
			expect(identityReads()).toBe(2);
			expect(seen.filter(({ pid }) => pid === 102).some(({ id }) => id === "h_old")).toBe(false);
		});

		it("drops the old id when the shell remounts while the daemon is being replaced", async () => {
			mocks.get.mockResolvedValueOnce(answer("h_old")).mockResolvedValue(answer("h_new"));
			await renderWithDaemon({ state: "ready", port: 4555, pid: 101 });
			unmountShell();
			const seen = await renderWithDaemon({ state: "ready", port: 4555, pid: 102 });
			expect(seen.at(-1)?.id).toBe("h_new");
			expect(seen.filter(({ pid }) => pid === 102).some(({ id }) => id === "h_old")).toBe(false);
			expect(identityReads()).toBe(2);
		});

		it("keeps the id, without a new read, when the same daemon comes back", async () => {
			mocks.get.mockResolvedValue(answer("h_local"));
			const seen = await renderWithDaemon({ state: "ready", port: 4555, pid: 101 });
			await push({ state: "stopped" });
			await push({ state: "ready", port: 4555, pid: 101 });
			expect(seen.at(-1)).toEqual({ port: 4555, pid: 101, id: "h_local" });
			expect(identityReads()).toBe(1);
		});
	});
});
