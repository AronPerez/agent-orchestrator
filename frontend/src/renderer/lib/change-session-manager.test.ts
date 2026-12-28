import { beforeEach, describe, expect, it, vi } from "vitest";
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
		api.PUT.mockResolvedValue(answers("release", null));
		await changeSessionManager(session, toRelease);
		expect(api.PUT).toHaveBeenCalledWith("/api/v1/sessions/{sessionId}/manager", { params: { path: { sessionId: "audit" } }, body: { managerSessionId: "release" } });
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
		queryClient.setQueryData(remoteSessionsQueryKey("box"), [{ id: "audit" }, { id: "tax" }]);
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

	describe("when the connection ends before the answer", () => {
		const stored = (managerSessionId?: string) => ({ data: { session: { id: "audit", managerSessionId } }, response: { status: 200 } });

		it("looks first, and says it moved when it did, with Undo to the manager it had", async () => {
			api.PUT.mockRejectedValueOnce(new TypeError("Failed to fetch")).mockResolvedValueOnce(answers("search", "release"));
			api.GET.mockResolvedValue(stored("release"));
			await changeSessionManager({ ...session, managerSessionId: "search" }, toRelease);
			expect(toasts()).toEqual([expect.objectContaining({ title: "Moved to Checkout release" })]);
			undo();
			await vi.waitFor(() => expect(api.PUT).toHaveBeenLastCalledWith(expect.anything(), expect.objectContaining({ body: { managerSessionId: "search" } })));
		});

		it.each([
			["it did not move", () => Promise.resolve(stored())],
			["nobody can say", () => Promise.reject(new TypeError("Failed to fetch"))],
		])("says it could not when %s", async (_, look) => {
			api.PUT.mockResolvedValue({ error: "<html>Bad gateway</html>", response: { status: 502 } });
			api.GET.mockImplementation(look);
			await changeSessionManager(session, toRelease);
			expect(toasts()).toEqual([expect.objectContaining({ title: "Could not change the manager. Nothing moved." })]);
		});
	});

	it("sends two changes of one session in order, and only the last one can be undone", async () => {
		let answerFirst!: (value: unknown) => void;
		api.PUT.mockImplementationOnce(() => new Promise((resolve) => { answerFirst = resolve; })).mockResolvedValueOnce(answers("search", "release"));
		const first = changeSessionManager(session, toRelease);
		const second = changeSessionManager(session, { managerSessionId: "search", name: "Search team" });
		await vi.waitFor(() => expect(api.PUT).toHaveBeenCalledTimes(1));
		answerFirst(answers("release", null));
		await Promise.all([first, second]);
		expect(listed()[0]).toEqual(["audit", "search"]);
		expect(toasts().map(({ title }) => title)).toEqual(["Moved to Search team"]);
	});
});
