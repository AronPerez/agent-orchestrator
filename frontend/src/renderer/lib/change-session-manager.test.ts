import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { remoteSessionsQueryKey, remoteWorkspaceQueryKey, workspaceQueryKey } from "../hooks/useWorkspaceQuery";
import { useUiStore } from "../stores/ui-store";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import { changeSessionManager, useManagerChange } from "./change-session-manager";
import { queryClient } from "./query-client";

const api = vi.hoisted(() => ({ PUT: vi.fn(), GET: vi.fn(), hosts: [] as (string | undefined)[] }));
vi.mock("./host-clients", async (original) => ({
	...await original<typeof import("./host-clients")>(),
	clientForSessionHost: (hostId?: string) => {
		api.hosts.push(hostId);
		return api;
	},
}));

const session = { id: "audit", title: "Audit the footer", managerSessionId: undefined } as WorkspaceSession;
const workspace = (managerSessionId?: string): WorkspaceSummary =>
	({ id: "store", name: "Storefront", path: "/code/store", sessions: [{ ...session, managerSessionId }, { ...session, id: "tax" }] });
const answers = (managerSessionId: string | null, previousManagerSessionId: string | null) =>
	({ data: { managerSessionId, previousManagerSessionId }, response: { status: 200 } });
const refuses = { error: { code: "MANAGER_CLOSED", message: "Session release is closed. Name an open manager." }, response: { status: 409 } };
const toasts = () => useUiStore.getState().globalToasts;
const undo = () => toasts().at(-1)!.action!.run();
const listed = (key: readonly unknown[] = workspaceQueryKey) =>
	queryClient.getQueryData<WorkspaceSummary[]>(key)![0]!.sessions.map(({ id, managerSessionId }) => [id, managerSessionId]);
const failed = expect.objectContaining({ title: "Could not change the manager. Nothing moved." });
const unconfirmed = expect.objectContaining({ title: "Could not confirm the new manager. Check the map before you try again.", body: undefined, tone: "error" });
const toRelease = { managerSessionId: "release", name: "Checkout release" };

describe("changeSessionManager", () => {
	beforeEach(() => {
		vi.clearAllMocks();
		api.hosts = [];
		queryClient.clear();
		useUiStore.setState({ globalToasts: [] });
		useManagerChange.setState({ change: undefined });
		queryClient.setQueryData(workspaceQueryKey, [workspace()]);
	});

	it("sends the manager, draws the answer at once and says who it moved to, with Undo for 8 seconds", async () => {
		const cached = workspace();
		cached.sessions[0]!.reportsTo = { sessionId: "old" };
		queryClient.setQueryData(workspaceQueryKey, [cached]);
		api.PUT.mockResolvedValue(answers("release", null));
		await changeSessionManager(session, toRelease);
		expect(queryClient.getQueryData<WorkspaceSummary[]>(workspaceQueryKey)![0]!.sessions[0]!.reportsTo).toBeUndefined();
		expect(api.PUT).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/manager", { params: { path: { sessionId: "audit" } }, body: { managerSessionId: "release" }, signal: expect.any(AbortSignal) });
		expect(listed()).toEqual([["audit", "release"], ["tax", undefined]]);
		expect(toasts()).toEqual([expect.objectContaining({ title: "Moved to Checkout release", body: undefined, durationMs: 8_000, action: expect.objectContaining({ label: "Undo" }) })]);
		expect(useManagerChange.getState().change).toEqual({ sessionId: "audit", hostId: undefined, managerSessionId: "release" });
	});

	it("takes nothing from a list read that began before the answer, and follows the next one", async () => {
		const reads: ((value: WorkspaceSummary[]) => void)[] = [];
		const read = () => queryClient.fetchQuery({ queryKey: workspaceQueryKey, staleTime: 0, queryFn: () => new Promise<WorkspaceSummary[]>((resolve) => reads.push(resolve)) }).catch(() => undefined);
		void read();
		api.PUT.mockResolvedValue(answers("release", null));
		await changeSessionManager(session, toRelease);
		reads[0]!([workspace()]);
		await Promise.resolve();
		expect(listed()[0]).toEqual(["audit", "release"]);
		const next = read();
		reads.at(-1)!([workspace("search")]);
		await next;
		expect(listed()[0]).toEqual(["audit", "search"]);
	});

	it("draws it on the computer the session runs on, in both of its lists", async () => {
		queryClient.setQueryData(remoteWorkspaceQueryKey("box"), [workspace()]);
		queryClient.setQueryData(remoteSessionsQueryKey("box"), [{ id: "audit", reportsTo: { sessionId: "old" } }, { id: "tax" }]);
		api.PUT.mockResolvedValue(answers("release", null));
		await changeSessionManager({ ...session, hostId: "box" }, toRelease);
		expect(api.hosts).toEqual(["box"]);
		expect(listed(remoteWorkspaceQueryKey("box"))[0]).toEqual(["audit", "release"]);
		expect(queryClient.getQueryData(remoteSessionsQueryKey("box"))).toEqual([{ id: "audit", managerSessionId: "release" }, { id: "tax" }]);
		expect(listed()[0]).toEqual(["audit", undefined]);
	});

	it.each([
		["the manager it was given before", "search"],
		["who started it, when it never had another", null],
	])("sends back %s on Undo, and says nothing more", async (_, previous) => {
		api.PUT.mockResolvedValueOnce(answers("release", previous)).mockResolvedValueOnce(answers(previous, "release"));
		await changeSessionManager(session, toRelease);
		undo();
		await vi.waitFor(() => expect(listed()[0]).toEqual(["audit", previous ?? undefined]));
		expect(api.PUT).toHaveBeenLastCalledWith(expect.anything(), expect.objectContaining({ body: { managerSessionId: previous } }));
		expect(toasts()).toHaveLength(1);
		expect(useManagerChange.getState().change?.managerSessionId).toBe(previous ?? undefined);
	});

	it("says one plain sentence when it is refused, never the service's own, and reads the list again", async () => {
		const reread = vi.spyOn(queryClient, "invalidateQueries");
		api.PUT.mockResolvedValue(refuses);
		await changeSessionManager(session, toRelease);
		expect(listed()[0]).toEqual(["audit", undefined]);
		expect(toasts()).toEqual([expect.objectContaining({ title: "Could not change the manager. Nothing moved.", body: undefined, tone: "error" })]);
		expect(api.GET).not.toHaveBeenCalled();
		expect(reread).toHaveBeenCalledWith({ queryKey: workspaceQueryKey });
		expect(useManagerChange.getState().change).toBeUndefined();
	});

	it("says the same when Undo is refused, as after the old manager has closed", async () => {
		api.PUT.mockResolvedValueOnce(answers("release", "search")).mockResolvedValueOnce(refuses);
		await changeSessionManager(session, toRelease);
		undo();
		await vi.waitFor(() => expect(toasts().at(-1)!.title).toBe("Could not change the manager. Nothing moved."));
		expect(listed()[0]).toEqual(["audit", "release"]);
	});

	it("takes any 4xx for a refusal, also without a code, and does not ask again", async () => {
		api.PUT.mockResolvedValue({ error: "<html>Not found</html>", response: { status: 404 } });
		await changeSessionManager(session, toRelease);
		expect(toasts()).toEqual([failed]);
		expect(api.GET).not.toHaveBeenCalled();
	});

	describe.each([{ hostId: undefined }, { hostId: "box" }])("when the service stops answering ($hostId)", ({ hostId }) => {
		const stall = (_: string, { signal }: { signal?: AbortSignal }) =>
			new Promise((_, reject) => signal?.addEventListener("abort", () => reject(signal.reason)));

		beforeEach(() => {
			vi.useFakeTimers();
			vi.spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
				const controller = new AbortController();
				setTimeout(() => controller.abort(), ms);
				return controller.signal;
			});
		});
		afterEach(() => {
			vi.restoreAllMocks();
			vi.useRealTimers();
			api.PUT.mockReset();
			api.GET.mockReset();
		});

		it.each(["release", "search"])("checks after 15 seconds and finds %s", async (managerSessionId) => {
			api.PUT.mockImplementationOnce(stall);
			api.GET.mockResolvedValueOnce({ data: { session: { managerSessionId } } });
			const change = changeSessionManager({ id: managerSessionId + "-worker", hostId }, toRelease);
			await vi.advanceTimersByTimeAsync(14_999);
			expect(api.GET).not.toHaveBeenCalled();
			await vi.advanceTimersByTimeAsync(1);
			expect(api.GET).toHaveBeenCalledOnce();
			expect(api.hosts).toEqual([hostId, hostId]);
			expect(toasts()).toEqual([managerSessionId === "release"
				? expect.objectContaining({ title: "Moved to Checkout release", action: expect.objectContaining({ label: "Undo" }) })
				: unconfirmed]);
			await change;
			expect(useManagerChange.getState().changing.size).toBe(0);
		});

		it("gives a stalled read its own 15 seconds, then releases the next change", async () => {
			const worker = { ...session, hostId };
			api.PUT.mockImplementationOnce(stall).mockResolvedValueOnce(answers("search", null));
			api.GET.mockImplementationOnce(stall);
			const first = changeSessionManager(worker, toRelease);
			const second = changeSessionManager(worker, { managerSessionId: "search" });
			await vi.advanceTimersByTimeAsync(29_999);
			expect(api.GET).toHaveBeenCalledOnce();
			expect(api.PUT).toHaveBeenCalledOnce();
			expect(toasts()).toEqual([]);
			await vi.advanceTimersByTimeAsync(1);
			expect(toasts()).toEqual([unconfirmed]);
			expect(api.PUT).toHaveBeenCalledTimes(2);
			await Promise.all([first, second]);
			expect(useManagerChange.getState().changing.size).toBe(0);
		});

		it("also stops waiting when only the headers arrive", async () => {
			api.PUT.mockImplementationOnce((_, { signal }) => new Response(new ReadableStream({
				start(controller) { signal?.addEventListener("abort", () => controller.error(signal.reason)); },
			})).json());
			api.GET.mockResolvedValueOnce({ data: { session: {} } });
			const change = changeSessionManager({ id: "headers", hostId }, toRelease);
			await vi.advanceTimersByTimeAsync(14_999);
			expect(toasts()).toEqual([]);
			await vi.advanceTimersByTimeAsync(1);
			expect(toasts()).toEqual([unconfirmed]);
			await change;
		});
	});

	describe.each([
		["no answer comes", () => Promise.reject(new TypeError("Failed to fetch"))],
		["the service fails", () => Promise.resolve({ error: { code: "INTERNAL_ERROR", message: "Internal words" }, response: { status: 500 } })],
		["a gateway answers", () => Promise.resolve({ error: "<html>Bad gateway</html>", response: { status: 502 } })],
		["the answer cannot be read", () => Promise.reject(new SyntaxError("Unexpected token '<'"))],
		["the answer says nothing", () => Promise.resolve({ data: {}, response: { status: 200 } })],
	])("when %s", (_, lose) => {
		const stored = (managerSessionId?: string) => ({ data: { session: { id: "audit", managerSessionId } }, response: { status: 200 } });

		it("asks the session, says nothing until it knows, and cannot be used meanwhile", async () => {
			let answer!: (value: unknown) => void;
			api.PUT.mockImplementationOnce(lose).mockResolvedValueOnce(answers("search", "release"));
			api.GET.mockImplementation(() => new Promise((resolve) => { answer = resolve; }));
			const change = changeSessionManager({ ...session, managerSessionId: "search" }, toRelease);
			await vi.waitFor(() => expect(api.GET).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}", { params: { path: { sessionId: "audit" } }, signal: expect.any(AbortSignal) }));
			expect(toasts()).toEqual([]);
			expect([...useManagerChange.getState().changing]).toEqual(["audit"]);
			answer(stored("release"));
			await change;
			expect([...useManagerChange.getState().changing]).toEqual([]);
			expect(listed()[0]).toEqual(["audit", "release"]);
			expect(toasts()).toEqual([expect.objectContaining({ title: "Moved to Checkout release" })]);
			undo();
			await vi.waitFor(() => expect(api.PUT).toHaveBeenLastCalledWith(expect.anything(), expect.objectContaining({ body: { managerSessionId: "search" } })));
		});

		it("never says that nothing moved while the session shows the old manager: the change can still arrive", async () => {
			api.PUT.mockImplementation(lose);
			api.GET.mockResolvedValue(stored());
			await changeSessionManager(session, toRelease);
			expect(toasts()).toEqual([unconfirmed]);
			expect([...useManagerChange.getState().changing]).toEqual([]);
			expect(listed()[0]).toEqual(["audit", undefined]);
			await queryClient.fetchQuery({ queryKey: workspaceQueryKey, staleTime: 0, queryFn: () => [workspace("release")] });
			expect(listed()[0]).toEqual(["audit", "release"]);
			expect(toasts()).toEqual([unconfirmed]);
		});

		it.each([
			["cannot be reached", () => Promise.reject(new TypeError("Failed to fetch"))],
			["is answered with an error", () => Promise.resolve({ error: "<html>Bad gateway</html>", response: { status: 502 } })],
		])("says that it is not known when the session %s either, also for Undo", async (_, look) => {
			api.PUT.mockImplementationOnce(lose).mockResolvedValueOnce(answers("release", null)).mockImplementationOnce(lose);
			api.GET.mockImplementation(look);
			await changeSessionManager(session, toRelease);
			expect(toasts()).toEqual([unconfirmed]);
			expect(listed()[0]).toEqual(["audit", undefined]);
			expect([...useManagerChange.getState().changing]).toEqual([]);

			useUiStore.setState({ globalToasts: [] });
			await changeSessionManager(session, toRelease);
			undo();
			await vi.waitFor(() => expect(toasts().at(-1)).toEqual(unconfirmed));
			expect(listed()[0]).toEqual(["audit", "release"]);
		});

		it("does the same for Undo", async () => {
			api.PUT.mockResolvedValueOnce(answers("release", null)).mockImplementationOnce(lose);
			api.GET.mockResolvedValue(stored());
			await changeSessionManager(session, toRelease);
			undo();
			await vi.waitFor(() => expect(listed()[0]).toEqual(["audit", undefined]));
			expect(toasts().map(({ title }) => title)).not.toContain("Could not change the manager. Nothing moved.");
		});

		it("says the same when the session does not show Undo", async () => {
			api.PUT.mockResolvedValueOnce(answers("release", null)).mockImplementationOnce(lose);
			api.GET.mockResolvedValue(stored("release"));
			await changeSessionManager(session, toRelease);
			undo();
			await vi.waitFor(() => expect(toasts().at(-1)).toEqual(unconfirmed));
			expect(listed()[0]).toEqual(["audit", "release"]);
		});
	});

	it("ignores an old Undo while the next change is waiting for its answer", async () => {
		let finish!: (answer: unknown) => void;
		api.PUT.mockResolvedValueOnce(answers("release", null))
			.mockImplementationOnce(() => new Promise((resolve) => { finish = resolve; }))
			.mockResolvedValue(answers(null, "search"));
		await changeSessionManager(session, toRelease);
		const previous = toasts().at(-1)!.action!;
		const next = changeSessionManager(session, { managerSessionId: "search", name: "Search team" });
		await vi.waitFor(() => expect(api.PUT).toHaveBeenCalledTimes(2));
		expect.soft(toasts()).toEqual([]);
		previous.run();
		finish(answers("search", "release"));
		await next;
		await vi.waitFor(() => expect(useManagerChange.getState().changing.size).toBe(0));
		expect(api.PUT).toHaveBeenCalledTimes(2);
		expect(listed()[0]).toEqual(["audit", "search"]);
	});

	it("retires only the matching Undo even if the new move is refused", async () => {
		api.PUT.mockResolvedValue(answers("release", null));
		await changeSessionManager({ ...session, hostId: "box" }, toRelease);
		const remote = toasts()[0];
		await changeSessionManager(session, toRelease);
		api.PUT.mockResolvedValueOnce(refuses);
		await changeSessionManager(session, { managerSessionId: "search", name: "Search team" });
		expect(toasts()).toEqual([remote, failed]);
	});

	it("sends two changes of one session in order, and only the last one can be undone", async () => {
		let answerFirst!: (value: unknown) => void;
		let answerSecond!: (value: unknown) => void;
		api.PUT.mockImplementationOnce(() => new Promise((resolve) => { answerFirst = resolve; }))
			.mockImplementationOnce(() => new Promise((resolve) => { answerSecond = resolve; }));
		const first = changeSessionManager(session, toRelease);
		const second = changeSessionManager(session, { managerSessionId: "search", name: "Search team" });
		await vi.waitFor(() => expect(api.PUT).toHaveBeenCalledTimes(1));
		answerFirst(answers("release", null));
		await first;
		await vi.waitFor(() => expect(api.PUT).toHaveBeenCalledTimes(2));
		expect.soft(toasts()).toEqual([]);
		answerSecond(answers("search", "release"));
		await second;
		expect(listed()[0]).toEqual(["audit", "search"]);
		expect(toasts().map(({ title }) => title)).toEqual(["Moved to Search team"]);
	});
});
