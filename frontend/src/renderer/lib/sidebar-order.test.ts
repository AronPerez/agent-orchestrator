// @vitest-environment node
import { describe, expect, it } from "vitest";
import { STANDALONE_WORKSPACE_ID, type WorkspaceSession, type WorkspaceSummary } from "../types/workspace";
import { sessionUiKey } from "./hosts";
import { buildSidebarSessionOrder, EMPTY_GROUP_ORDER, FLAT_SESSION_ORDER_KEY, hiddenProjectKey, mergeListedOrder, orderGroupSessions, pinnedFirst, pruneGroupOrder, reconcileHiddenProjectKeys, splitGroupOrder } from "./sidebar-order";

function row(id: string, pinnedAt?: string, kind: WorkspaceSession["kind"] = "worker"): WorkspaceSession {
	return {
		id, workspaceId: "p", workspaceName: "P", title: id, provider: "codex", kind, branch: "", status: "working",
		updatedAt: "2026-06-30T00:00:00Z", prs: [], ...(pinnedAt ? { isPinned: true, pinnedAt } : {}),
	};
}

describe("orderGroupSessions", () => {
	const sessions = [row("a"), row("old-pin", "2026-06-30T01:00:00Z"), row("b"), row("new-pin", "2026-06-30T02:00:00Z")];

	it("puts pins first, newest pin on top, and keeps the rest in incoming order", () => {
		expect(orderGroupSessions(sessions, EMPTY_GROUP_ORDER).map((s) => s.id)).toEqual(["new-pin", "old-pin", "a", "b"]);
	});

	it("applies a drag order within each part but never across the pin boundary", () => {
		const order = ["b", "old-pin", "a", "new-pin"];
		expect(orderGroupSessions(sessions, splitGroupOrder(order, sessions)).map((s) => s.id)).toEqual(["old-pin", "new-pin", "b", "a"]);
	});

	it("puts a row pinned after a drag above the pins the drag ordered", () => {
		// Dragged while "b" was unpinned: its slot belongs to the unpinned part.
		const saved = splitGroupOrder(["old-pin", "new-pin", "b", "a"], sessions);
		const pinnedLater = sessions.map((s) => (s.id === "b" ? row("b", "2026-06-30T03:00:00Z") : s));
		expect(orderGroupSessions(pinnedLater, saved).map((s) => s.id)).toEqual(["b", "old-pin", "new-pin", "a"]);
	});

	it("forgets a slot in the part a session left, so a repin sorts by pin time", () => {
		const saved = splitGroupOrder(["old-pin", "new-pin", "b", "a"], sessions);
		// "new-pin" is unpinned: it leaves the saved pinned part; the rest keep theirs.
		const unpinned = sessions.map((s) => (s.id === "new-pin" ? row("new-pin") : s));
		const pruned = pruneGroupOrder(saved, unpinned);
		expect(pruned).toEqual({ pinned: ["old-pin"], rest: ["b", "a"] });
		expect(pruneGroupOrder(pruned, unpinned)).toBe(pruned);
		// Pinned again, newest: it leads instead of returning to its old slot.
		const repinned = sessions.map((s) => (s.id === "new-pin" ? row("new-pin", "2026-06-30T04:00:00Z") : s));
		expect(orderGroupSessions(repinned, pruneGroupOrder(pruned, repinned)).map((s) => s.id)).toEqual(["new-pin", "old-pin", "b", "a"]);
	});

	it("never treats a pinned orchestrator as a pinned row", () => {
		const orchestrator = row("orc", "2026-06-30T03:00:00Z", "orchestrator");
		expect(orderGroupSessions([orchestrator, ...sessions], EMPTY_GROUP_ORDER).map((s) => s.id)).toEqual(["new-pin", "old-pin", "orc", "a", "b"]);
	});

	it("sorts only the unpinned part with arrangeRest", () => {
		expect(orderGroupSessions(sessions, EMPTY_GROUP_ORDER, (rest) => [...rest].reverse()).map((s) => s.id)).toEqual(["new-pin", "old-pin", "b", "a"]);
	});
});

describe("buildSidebarSessionOrder with pins", () => {
	it("walks each group's pins at the top of that group, not in a global pinned block first", () => {
		const project = (id: string, sessions: WorkspaceSession[]): WorkspaceSummary => ({ id, name: id, path: `/${id}`, sessions });
		const order = buildSidebarSessionOrder({
			workspaces: [
				project("alpha", [row("alpha-1"), row("alpha-pin", "2026-06-30T01:00:00Z")]),
				project("bravo", [row("bravo-1"), row("bravo-pin", "2026-06-30T05:00:00Z")]),
			],
			projectOrder: ["alpha", "bravo"],
		});
		expect(order.map((entry) => entry.sessionId)).toEqual(["alpha-pin", "alpha-1", "bravo-pin", "bravo-1"]);
	});

	it("walks the flat or folder view's published order and skips rows it hides", () => {
		const project = (id: string, sessions: WorkspaceSession[]): WorkspaceSummary => ({ id, name: id, path: `/${id}`, sessions });
		const order = buildSidebarSessionOrder({
			workspaces: [project("alpha", [row("alpha-1"), row("alpha-2")]), project("bravo", [row("bravo-1")])],
			projectOrder: ["alpha", "bravo"],
			// "alpha-2" sits in a collapsed folder, so the view does not list it.
			sessionOrders: { [FLAT_SESSION_ORDER_KEY]: ["bravo-1", "alpha-1"] },
		});
		expect(order.map((entry) => [entry.sessionId, entry.projectId])).toEqual([["bravo-1", "bravo"], ["alpha-1", "alpha"]]);
	});

	it("adds the rows a flat or folder view hides after the shown ones when asked, for the attention jumps", () => {
		const project = (id: string, sessions: WorkspaceSession[]): WorkspaceSummary => ({ id, name: id, path: `/${id}`, sessions });
		const order = buildSidebarSessionOrder({
			workspaces: [project("alpha", [row("alpha-1"), row("alpha-2")]), project("bravo", [row("bravo-1")])],
			projectOrder: ["alpha", "bravo"],
			sessionOrders: { [FLAT_SESSION_ORDER_KEY]: ["bravo-1", "alpha-1"] },
			includeHidden: true,
		});
		expect(order.map((entry) => entry.sessionId)).toEqual(["bravo-1", "alpha-1", "alpha-2"]);
	});
});

describe("buildSidebarSessionOrder with hidden projects", () => {
	it("skips a hidden project's sessions on that machine only", () => {
		const project = (id: string, sessions: WorkspaceSession[], hostId?: string): WorkspaceSummary => ({ id, name: id, path: `/${id}`, sessions, hostId });
		const order = buildSidebarSessionOrder({
			workspaces: [project("web", [row("local-1")]), project("api", [row("api-1")])],
			remoteWorkspaces: [project("web", [row("m4-1")], "m4"), project("web", [row("m6-1")], "m6")],
			projectOrder: ["web", "api"],
			hiddenProjectKeys: ["api", sessionUiKey("web", "m4")],
		});
		expect(order.map((entry) => entry.sessionId)).toEqual(["local-1", "m6-1"]);
	});
});

describe("pinnedFirst", () => {
	it("moves pinned items to the front and keeps each group's order", () => {
		expect(pinnedFirst(["a", "b", "c", "d"], (id) => id, ["d", "b"])).toEqual(["b", "d", "a", "c"]);
	});

	it("ignores pins for items that are not listed", () => {
		expect(pinnedFirst(["a", "b"], (id) => id, ["gone"])).toEqual(["a", "b"]);
	});
});

describe("hiddenProjectKey", () => {
	it("keys a Cloud project apart from a local project with the same id", () => {
		const local = hiddenProjectKey({ id: "web" });
		const cloud = hiddenProjectKey({ id: "web", kind: "cloud", cloudOrgId: "org-1" });
		expect(local).toBe("web");
		expect(cloud).not.toBe(local);
		expect(hiddenProjectKey({ id: "web", kind: "cloud", cloudOrgId: "org-2" })).not.toBe(cloud);
		expect(hiddenProjectKey({ id: "web", hostId: "m4" })).toBe(sessionUiKey("web", "m4"));
	});

	it("skips a hidden Cloud project's sessions but not a local project's with the same id", () => {
		const local: WorkspaceSummary = { id: "web", name: "web", path: "/web", sessions: [row("local-1")] };
		const cloud: WorkspaceSummary = { id: "web", name: "web", path: "", kind: "cloud", cloudOrgId: "org-1", sessions: [row("cloud-1")] };
		const order = buildSidebarSessionOrder({ workspaces: [local, cloud], hiddenProjectKeys: [hiddenProjectKey(cloud)] });
		expect(order.map((entry) => entry.sessionId)).toEqual(["local-1"]);
	});
});

describe("mergeListedOrder", () => {
	it("keeps a project that is not listed in its saved place", () => {
		// B is hidden while C is dragged before A.
		expect(mergeListedOrder(["A", "B", "C"], ["C", "A"])).toEqual(["C", "B", "A"]);
		expect(mergeListedOrder(["A", "B", "C", "D"], ["A", "D", "C"])).toEqual(["A", "B", "D", "C"]);
	});

	it("appends a listed project the saved order has not seen", () => {
		expect(mergeListedOrder(["A", "B"], ["N", "A"])).toEqual(["N", "B", "A"]);
	});
});

describe("reconcileHiddenProjectKeys", () => {
	const local = (id: string): WorkspaceSummary => ({ id, name: id, path: `/${id}`, sessions: [] });
	const cloud = (id: string): WorkspaceSummary => ({ id, name: id, path: "", kind: "cloud", cloudOrgId: "org-1", sessions: [] });

	it("forgets a local project removed outside the app, once the lists are confirmed", () => {
		const keys = ["alpha", "gone"];
		expect(reconcileHiddenProjectKeys(keys, { remote: new Map() })).toEqual(keys);
		expect(reconcileHiddenProjectKeys(keys, { projects: [local("alpha")], remote: new Map() })).toEqual(["alpha"]);
	});

	it("forgets a remote project only on a host whose list was read", () => {
		const m4 = hiddenProjectKey({ id: "web", hostId: "m4" });
		const m6 = hiddenProjectKey({ id: "web", hostId: "m6" });
		const m4Sessions = hiddenProjectKey({ id: STANDALONE_WORKSPACE_ID, hostId: "m4" });
		const next = reconcileHiddenProjectKeys([m4, m6, m4Sessions], { remote: new Map([["m4", ["api"]]]) });
		// m6 was not read; a remote Sessions row exists only while it has sessions.
		expect(next).toEqual([m6, m4Sessions]);
	});

	it("moves a hide saved under a bare id to the Cloud project it named", () => {
		const cloudWeb = cloud("web");
		expect(reconcileHiddenProjectKeys(["web"], { projects: [cloudWeb], remote: new Map() })).toEqual([hiddenProjectKey(cloudWeb)]);
		// With a local project of that id too, the bare key stays the local one's.
		expect(reconcileHiddenProjectKeys(["web"], { projects: [local("web"), cloudWeb], remote: new Map() })).toEqual(["web"]);
		// A Cloud key is not pruned here: the Cloud lists can lag a deletion made elsewhere.
		const other = hiddenProjectKey(cloud("other"));
		expect(reconcileHiddenProjectKeys([other], { projects: [], remote: new Map() })).toEqual([other]);
	});
});

describe("buildSidebarSessionOrder with an Object property name as a project id", () => {
	it("reads no inherited session order", () => {
		const project: WorkspaceSummary = { id: "constructor", name: "constructor", path: "/constructor", sessions: [row("c-1")] };
		expect(buildSidebarSessionOrder({ workspaces: [project], sessionOrders: {} }).map((entry) => entry.sessionId)).toEqual(["c-1"]);
	});
});
