import { describe, expect, it } from "vitest";
import { flattenFleetSessions, fleetState } from "../../product-ui/src/fleet-tree";
import type { DashboardSession, OrchestratorLink } from "./api";
import { buildMobileFleetTree, mobileFleetSearchText } from "./fleet-tree-model";
import type { HostedOrchestrator, HostedProject, HostedSession } from "./hostedRows";

function worker(id: string, hostId: string, projectId: string, over: Partial<DashboardSession> = {}): HostedSession {
	return {
		id,
		projectId,
		hostId,
		hostName: hostId === "mac" ? "Mac" : "Build box",
		status: "working",
		mode: "chat",
		branch: null,
		issueId: null,
		issueTitle: null,
		userPrompt: null,
		displayName: id,
		summary: null,
		createdAt: "2026-11-17T12:00:00Z",
		lastActivityAt: "2026-11-17T12:00:00Z",
		...over,
	};
}

function orchestrator(
	id: string,
	hostId: string,
	projectId: string,
	over: Partial<OrchestratorLink> = {},
): HostedOrchestrator {
	return {
		id,
		projectId,
		projectName: "Project",
		hostId,
		hostName: hostId === "mac" ? "Mac" : "Build box",
		status: "working",
		mode: "chat",
		...over,
	} satisfies OrchestratorLink & { hostId: string; hostName: string };
}

function project(hostId: string): HostedProject {
	return { id: "same", name: "Project", hostId, hostName: hostId === "mac" ? "Mac" : "Build box" };
}

describe("buildMobileFleetTree", () => {
	it("builds host-local project, machine, orchestrator, manager and worker branches", () => {
		const tree = buildMobileFleetTree({
			projects: [project("mac"), project("box")],
			sessions: [
				worker("manager", "mac", "same", { parentSessionId: "orch" }),
				worker("child", "mac", "same", { parentSessionId: "manager", status: "needs_input" }),
				worker("orphan", "box", "same", { parentSessionId: "deleted", status: "future_status" }),
			],
			orchestrators: [orchestrator("orch", "mac", "same")],
			hosts: [
				{ hostId: "mac", name: "Mac", connection: "open" },
				{ hostId: "box", name: "Build box", connection: "closed" },
			],
		});

		expect(tree).toHaveLength(2);
		expect(tree[0]!.key).not.toBe(tree[1]!.key);
		const local = tree.find((item) => item.machines[0]?.machine.id === "mac")!.machines[0]!;
		const remote = tree.find((item) => item.machines[0]?.machine.id === "box")!.machines[0]!;
		expect(local.machine.reachable).toBe(true);
		expect(remote.machine.reachable).toBe(false);
		expect(flattenFleetSessions(local.sessions, new Set()).map(({ node, depth }) => [node.session.id, node.role, depth]))
			.toEqual([
				["orch", "orchestrator", 0],
				["manager", "manager", 1],
				["child", "worker", 2],
			]);
		expect(local.rollup).toMatchObject({ action: 1, working: 2 });
		expect(remote.sessions[0]).toMatchObject({ parentUnavailable: true });
		expect(remote.sessions[0]!.session.status).toBe("unknown");
	});

	it("follows reports within one machine: an orchestrator replaced there moves no other machine's workers", () => {
		const closed = { kind: "orchestrator", status: "terminated", isTerminated: true } as const;
		const hosts = [
			{ hostId: "mac", name: "Mac", connection: "open" },
			{ hostId: "box", name: "Build box", connection: "open" },
		] as const;
		const tree = buildMobileFleetTree({
			projects: [project("mac"), project("box")],
			sessions: ["mac", "box"].flatMap((hostId) => [
				worker("old", hostId, "same", closed),
				worker("task", hostId, "same", { parentSessionId: "old" }),
			]),
			orchestrators: [orchestrator("next", "mac", "same", { createdAt: "2026-11-18T12:00:00Z" })],
			hosts,
		});
		const rows = Object.fromEntries(tree.map(({ machines: [machine] }) => [
			machine!.machine.id,
			flattenFleetSessions(machine!.sessions, new Set()).map(({ node, depth }) => [node.session.id, depth]),
		]));
		expect(rows).toEqual({ mac: [["next", 0], ["task", 1]], box: [["old", 0], ["task", 1]] });
	});

	it("draws a list saved before managers were in it, by who started each session", () => {
		const saved = <T,>(row: T): T => JSON.parse(JSON.stringify(row));
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [worker("lead", "mac", "same", { parentSessionId: "second" }), worker("task", "mac", "same", { parentSessionId: "lead" })].map(saved),
			orchestrators: [orchestrator("first", "mac", "same"), orchestrator("second", "mac", "same")].map(saved),
			hosts: [{ hostId: "mac", name: "Mac", connection: "closed" }],
		});
		expect(flattenFleetSessions(tree[0]!.machines[0]!.sessions, new Set()).map(({ node, depth }) => [node.session.id, depth]))
			.toEqual([["first", 0], ["second", 0], ["lead", 1], ["task", 2]]);
	});

	it("raises folded rollups for failing checks and requested changes", () => {
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [
				worker("failing", "mac", "same", {
					prs: [{ number: 1, url: "u", state: "open", ciStatus: "failing" }],
				}),
				worker("changes", "mac", "same", {
					prs: [{ number: 2, url: "u", state: "open", reviewDecision: "changes_requested" }],
				}),
			],
			orchestrators: [],
			hosts: [{ hostId: "mac", name: "Mac", connection: "open" }],
		});

		expect(tree[0]!.rollup).toMatchObject({ action: 2, working: 0 });
	});

	it("running fix, settled review and absent activity agree", () => {
		const failing: Partial<DashboardSession> = { prs: [{ number: 1, url: "u", state: "open", ciStatus: "failing" }] };
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [
				worker("activeFix", "mac", "same", { ...failing, activity: "active" }),
				worker("missingActivityWithFailingCheck", "mac", "same", failing),
				worker("waitingForInput", "mac", "same", { activity: "waiting_input" }),
				worker("awaitingReview", "mac", "same", { status: "idle", activity: "idle", displayStatus: "Awaiting review" }),
				// The phone tree draws an archived session only above a live one.
				worker("archived", "mac", "same", { status: "terminated", isTerminated: true }),
				worker("idleWithoutWork", "mac", "same", { status: "idle", activity: "idle", parentSessionId: "archived" }),
			],
			orchestrators: [],
			hosts: [{ hostId: "mac", name: "Mac", connection: "open" }],
		});
		const nodes = Object.fromEntries(flattenFleetSessions(tree[0]!.machines[0]!.sessions, new Set())
			.map(({ node }) => [node.session.id, node]));

		expect(Object.fromEntries(Object.entries(nodes).map(([id, node]) => [id, node.zone]))).toEqual({
			activeFix: "working",
			missingActivityWithFailingCheck: "action",
			waitingForInput: "action",
			awaitingReview: "pending",
			idleWithoutWork: "working",
			archived: "done",
		});
		expect(fleetState(nodes.idleWithoutWork!)).toBe("idle");
	});

	it("counts an orchestrator by the same waiting rules as a worker", () => {
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [],
			orchestrators: [orchestrator("orch", "mac", "same", { activity: "waiting_input" })],
			hosts: [{ hostId: "mac", name: "Mac", connection: "open" }],
		});

		expect(tree[0]!.rollup).toMatchObject({ action: 1, working: 0 });
	});

	it("names a lead by its own name, and by its ID when it has none", () => {
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [],
			orchestrators: [
				orchestrator("store-1", "mac", "same", { title: "Storefront lead" }),
				orchestrator("store-2", "mac", "same"),
			],
			hosts: [{ hostId: "mac", name: "Mac", connection: "open" }],
		});

		expect(tree[0]!.machines[0]!.sessions.map(({ session }) => session.title).sort())
			.toEqual(["Storefront lead", "store-2"]);
	});

	it("falls back to the single pull request and ignores closed ones", () => {
		const failing = { number: 1, url: "u", state: "open", ciStatus: "failing" } as const;
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [
				worker("single", "mac", "same", { pr: failing }),
				worker("closed", "mac", "same", { prs: [{ ...failing, state: "closed" }] }),
			],
			orchestrators: [],
			hosts: [{ hostId: "mac", name: "Mac", connection: "open" }],
		});

		expect(tree[0]!.rollup).toMatchObject({ action: 1, working: 1 });
	});

	it("counts by the daemon's source-control status, and by the pull requests when it sends none", () => {
		const stack: DashboardSession["prs"] = [
			{ number: 1, url: "bottom", state: "open", mergeability: { state: "mergeable", mergeable: true } },
			{ number: 2, url: "child", state: "open", reviewDecision: "pending" },
		];
		const settled: Partial<DashboardSession> = { status: "idle", activity: "idle", prs: stack };
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [
				worker("explicit", "mac", "same", { ...settled, scmStatus: "mergeable" }),
				worker("omitted", "mac", "same", settled),
				worker("active", "mac", "same", { activity: "active", scmStatus: "ci_failed" }),
				worker("waiting", "mac", "same", { activity: "waiting_input", scmStatus: "mergeable" }),
			],
			orchestrators: [
				orchestrator("asking", "mac", "same", { displayStatus: "Needs input" }),
				orchestrator("delivering", "mac", "same", { status: "idle", scmStatus: "review_pending" }),
			],
			hosts: [{ hostId: "mac", name: "Mac", connection: "open" }],
		});

		expect(Object.fromEntries(flattenFleetSessions(tree[0]!.machines[0]!.sessions, new Set())
			.map(({ node }) => [node.session.id, node.zone]))).toEqual({
			explicit: "merge",
			omitted: "pending",
			active: "working",
			waiting: "action",
			asking: "action",
			delivering: "pending",
		});
	});

	it("does not join a cross-host parent to a colliding local session", () => {
		const tree = buildMobileFleetTree({
			projects: [project("box")],
			sessions: [
				worker("parent", "box", "same"),
				worker("child", "box", "same", { parentHostId: "mac", parentSessionId: "parent" }),
			],
			orchestrators: [],
			hosts: [{ hostId: "box", name: "Build box", connection: "open" }],
		});

		const rows = flattenFleetSessions(tree[0]!.machines[0]!.sessions, new Set());
		expect(rows.map(({ node, depth }) => [node.session.id, depth])).toEqual([
			["parent", 0],
			["child", 0],
		]);
		expect(rows[1]!.node).toMatchObject({
			parentUnavailable: true,
			parentAddress: { machineId: "mac", sessionId: "parent" },
		});
	});

	it("preserves a cross-host parent address for an orchestrator child", () => {
		const tree = buildMobileFleetTree({
			projects: [project("box")],
			sessions: [worker("parent", "box", "same")],
			orchestrators: [orchestrator("child", "box", "same", {
				parentHostId: "mac",
				parentSessionId: "parent",
			})],
			hosts: [{ hostId: "box", name: "Build box", connection: "open" }],
		});

		const child = flattenFleetSessions(tree[0]!.machines[0]!.sessions, new Set())
			.find(({ node }) => node.session.id === "child")!.node;
		expect(child).toMatchObject({
			parentUnavailable: true,
			parentAddress: { machineId: "mac", sessionId: "parent" },
			role: "orchestrator",
		});
	});

	it("draws a cross-host worker under its parent and drops the emptied branch", () => {
		const tree = buildMobileFleetTree({
			projects: [project("mac"), project("box")],
			sessions: [
				worker("child", "box", "same", { parentHostId: "mac", parentSessionId: "parent" }),
			],
			orchestrators: [orchestrator("parent", "mac", "same")],
			hosts: [
				{ hostId: "mac", name: "Mac", connection: "open" },
				{ hostId: "box", name: "Build box", connection: "open" },
			],
		});

		expect(tree.map((item) => item.machines.map((machine) => machine.machine.id))).toEqual([["mac"]]);
		const rows = flattenFleetSessions(tree[0]!.machines[0]!.sessions, new Set());
		expect(rows.map(({ node, depth }) => [node.session.id, node.machineId, depth])).toEqual([
			["parent", "mac", 0],
			["child", "box", 1],
		]);
	});

	it("reports an offline parent host even when it contributes no cached rows", () => {
		const tree = buildMobileFleetTree({
			projects: [project("box")],
			sessions: [worker("child", "box", "same", { parentHostId: "mac", parentSessionId: "parent" })],
			orchestrators: [],
			hosts: [
				{ hostId: "mac", name: "Mac", connection: "closed" },
				{ hostId: "box", name: "Build box", connection: "open" },
			],
		});

		expect(tree[0]!.machines[0]!.sessions[0]).toMatchObject({
			parentUnavailable: true,
			parentUnavailableReason: "machine-offline",
		});
	});

	it("omits mobile scopes containing only hidden archived sessions", () => {
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [worker("archived", "mac", "same", { status: "terminated", isTerminated: true })],
			orchestrators: [],
			hosts: [{ hostId: "mac", name: "Mac", connection: "open" }],
		});

		expect(tree).toEqual([]);
	});

	it("keeps a disconnected but non-terminal cloud orchestrator live", () => {
		const tree = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [],
			orchestrators: [orchestrator("orch", "mac", "same", { hasRuntime: false, isTerminal: false })],
			hosts: [{ hostId: "mac", name: "Mac", connection: "connecting" }],
		});

		expect(tree[0]!.machines[0]!.sessions[0]!.session).toMatchObject({ id: "orch", isTerminated: false });
		expect(tree[0]!.rollup).toMatchObject({ working: 1, done: 0 });
	});
});

describe("mobileFleetSearchText", () => {
	it("reads a worker's title, ID, project, branch and pull requests, and an orchestrator without them", () => {
		const [tree] = buildMobileFleetTree({
			projects: [project("mac")],
			sessions: [
				worker("store-7", "mac", "same", {
					displayName: "Checkout Fix",
					branch: "Fix/Checkout",
					prs: [{ number: 214, url: "u", state: "open" }, { number: 215, url: "v", state: "merged" }],
				}),
				worker("store-8", "mac", "same", { branch: "placeholder", branchNaming: true, pr: { number: 9, url: "w", state: "open" } }),
			],
			orchestrators: [orchestrator("store-1", "mac", "same", { title: "Storefront lead" })],
			hosts: [{ hostId: "mac", name: "Mac", connection: "open" }],
		});
		const text = Object.fromEntries(tree!.machines[0]!.sessions
			.map((node) => [node.session.id, mobileFleetSearchText(node.session, "Web Store")]));

		for (const word of ["checkout fix", "store-7", "web store", "fix/checkout", "#214", "#215"]) expect(text["store-7"]).toContain(word);
		expect(text["store-8"]).toContain("#9");
		expect(text["store-8"]).not.toContain("placeholder");
		for (const word of ["storefront lead", "orchestrator", "store-1", "web store"]) expect(text["store-1"]).toContain(word);
	});
});
