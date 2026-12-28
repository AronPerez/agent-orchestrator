import { describe, expect, it } from "vitest";
import type { DashboardSession } from "../api";
import type { HostedOrchestrator, HostedSession } from "../hostedRows";
import { orchestratorSession, reportReceivers, workerOwner, workerOwnerIndex } from "./workerOwner";

const orchestrator = (over: Partial<HostedOrchestrator>): HostedOrchestrator => ({
	id: "orc-1", projectId: "p-1", projectName: "app", mode: "chat", hostId: "host-a", hostName: "A",
	identity: { name: "QA", nameSet: true, color: "teal.tuner", setUp: true, chatUnsupported: false },
	...over,
});
const worker = (parentSessionId?: string) => ({ id: "w-1", projectId: "p-1", status: null, ...(parentSessionId ? { parentSessionId } : {}) }) as unknown as DashboardSession;
const hosted = (id: string, over: Partial<HostedSession> = {}) => ({ id, projectId: "p-1", hostId: "host-a", hostName: "A", status: "working", ...over }) as HostedSession;
const NONE = new Map<string, string>();
const QA = { sessionId: "orc-1", name: "QA", look: "teal.tuner" };

describe("worker owners", () => {
	it("names the V2 orchestrator of a worker, on the worker's machine", () => {
		const index = workerOwnerIndex([orchestrator({}), orchestrator({ id: "orc-1", hostId: "host-b", identity: undefined })], () => "v2");
		expect(workerOwner(index, NONE, worker("orc-1"), "host-a")).toEqual(QA);
		expect(workerOwner(index, NONE, worker("orc-1"), "host-b")).toBeUndefined();
		expect(workerOwner(index, NONE, worker("orc-1"), undefined)).toBeUndefined();
	});

	it("has none for a worker the user started, or on a V1 machine", () => {
		const index = workerOwnerIndex([orchestrator({})], (hostId) => (hostId === "host-a" ? "v1" : "v2"));
		expect(workerOwner(index, NONE, worker("orc-1"), "host-a")).toBeUndefined();
		expect(workerOwner(workerOwnerIndex([orchestrator({})], () => "v2"), NONE, worker(), "host-a")).toBeUndefined();
	});

	it("knows a V2 orchestrator's own session, as its notifications name it", () => {
		const index = workerOwnerIndex([orchestrator({})], () => "v2");
		expect(orchestratorSession(index, "host-a", "orc-1")).toEqual(QA);
		expect(orchestratorSession(index, "host-a", "w-1")).toBeUndefined();
		expect(orchestratorSession(index, "host-a", undefined)).toBeUndefined();
	});

	it("names who gets a worker's reports now, not who started it", () => {
		const orchestrators = [orchestrator({ createdAt: "2026-12-22T09:00:00Z" }), orchestrator({ projectId: "p-2", id: "orc-2", identity: { name: "Ops", nameSet: true, color: "violet.listener", setUp: true, chatUnsupported: false } })];
		const sessions = [
			hosted("lead", { parentSessionId: "orc-1" }),
			hosted("moved away", { parentSessionId: "orc-1", managerSessionId: "lead" }),
			hosted("moved here", { parentSessionId: "lead", managerSessionId: "orc-1" }),
			hosted("replaced", { parentSessionId: "closed orchestrator" }),
			hosted("own"),
			hosted("replaced", { hostId: "host-b", parentSessionId: "closed orchestrator" }),
		];
		const index = workerOwnerIndex(orchestrators, () => "v2");
		const receivers = reportReceivers(sessions, orchestrators);
		expect(sessions.map((session) => workerOwner(index, receivers, session, session.hostId)?.name)).toEqual(["QA", undefined, "QA", "QA", undefined, undefined]);
	});

	it("names the newest orchestrator of a project that has two open", () => {
		const older = orchestrator({ id: "older", createdAt: "2026-12-21T09:00:00Z" });
		const orchestrators = [{ ...older, otherLive: [orchestrator({ createdAt: "2026-12-22T09:00:00Z" })] }];
		const session = hosted("task", { parentSessionId: "older" });
		expect(workerOwner(workerOwnerIndex(orchestrators, () => "v2"), reportReceivers([session], orchestrators), session, "host-a")).toEqual(QA);
	});

	it("names nobody for an open worker whose orchestrator exited, and still who had a closed one", () => {
		const orchestrators = [orchestrator({ activity: "exited" })];
		const sessions = [hosted("open", { parentSessionId: "orc-1" }), hosted("closed", { parentSessionId: "orc-1", isTerminated: true })];
		const receivers = reportReceivers(sessions, orchestrators);
		const index = workerOwnerIndex(orchestrators, () => "v2");
		expect(sessions.map((session) => workerOwner(index, receivers, session, session.hostId)?.name)).toEqual([undefined, "QA"]);
	});
});
