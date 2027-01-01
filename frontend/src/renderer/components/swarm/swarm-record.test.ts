import { describe, expect, it } from "vitest";
import type { WorkspaceSession } from "../../types/workspace";
import { withAttachmentReferences } from "../chat/messageAttachments";
import {
	chatSwarm,
	isLiveSwarm,
	isPersonsSwarm,
	pendingSwarmQuestions,
	recordedGoal,
	swarmCardState,
	swarmPanelState,
	swarmWorkerRows,
	unreadTurns,
	type Swarm,
	type SwarmWorker,
} from "./swarm-record";

const swarm = (overrides: Partial<Swarm> = {}): Swarm => ({
	id: "sw1",
	projectId: "storefront",
	clientMessageId: "ao-task-1",
	recipientSessionId: "orch",
	sentToSessionId: "orch",
	startedInSessionId: "chat",
	goal: "Add a size filter.",
	turnId: "turn-1",
	requestedAt: "2026-12-24T20:00:00Z",
	state: "open",
	workers: [],
	...overrides,
});

const worker = (overrides: Partial<SwarmWorker> = {}): SwarmWorker => ({
	sessionId: "w1",
	name: "Size filter",
	agent: "codex",
	state: "working",
	...overrides,
});

const session = (id: string, overrides: Partial<WorkspaceSession> = {}): [string, WorkspaceSession] => [
	id,
	{
		id,
		workspaceId: "storefront",
		workspaceName: "Storefront",
		title: id,
		provider: "codex",
		status: "working",
		activity: { state: "active", lastActivityAt: "2026-12-24T20:00:00Z" },
		...overrides,
	} as WorkspaceSession,
];

const sessions = (...entries: [string, WorkspaceSession][]) => new Map(entries);
const idle = { activity: { state: "idle" as const, lastActivityAt: "2026-12-24T20:00:00Z" }, status: "idle" as const };

describe("which swarm a chat shows", () => {
	it("counts only goals a person sent from the app", () => {
		expect(isPersonsSwarm(swarm())).toBe(true);
		expect(isPersonsSwarm(swarm({ startedInSessionId: undefined, startedFrom: "new_task" }))).toBe(true);
		expect(isPersonsSwarm(swarm({ startedInSessionId: undefined, startedFrom: "command" }))).toBe(false);
		expect(isPersonsSwarm(swarm({ startedInSessionId: undefined, askedBySessionId: "w9" }))).toBe(false);
	});

	it("takes the chat it was started in, or the one that holds or first got the goal", () => {
		const started = swarm({ startedInSessionId: "chat" });
		const newTask = swarm({ startedInSessionId: undefined, startedFrom: "new_task", recipientSessionId: "next", sentToSessionId: "orch" });
		expect(chatSwarm([started], "chat")).toBe(started);
		expect(chatSwarm([started], "orch")).toBe(started);
		expect(chatSwarm([newTask], "next")).toBe(newTask);
		expect(chatSwarm([newTask], "orch")).toBe(newTask);
		expect(chatSwarm([started], "other")).toBeUndefined();
		expect(chatSwarm([swarm({ startedInSessionId: undefined, startedFrom: "command", recipientSessionId: "chat" })], "chat")).toBeUndefined();
	});

	it("prefers an open swarm, else the newest", () => {
		const older = swarm({ id: "old", requestedAt: "2026-12-24T19:00:00Z", state: "open" });
		const newer = swarm({ id: "new", requestedAt: "2026-12-24T21:00:00Z", state: "done" });
		const newest = swarm({ id: "newest", requestedAt: "2026-12-24T22:00:00Z", state: "failed" });
		expect(chatSwarm([newer, older], "chat")?.id).toBe("old");
		expect(chatSwarm([newer, newest], "chat")?.id).toBe("newest");
	});

	it("of several open ones takes the newest with workers, else the oldest", () => {
		const working = { workers: [{ sessionId: "w1", name: "Review", agent: "codex", state: "working" as const }] };
		const first = swarm({ id: "first", requestedAt: "2026-12-24T19:00:00Z" });
		const second = swarm({ id: "second", requestedAt: "2026-12-24T20:00:00Z" });
		const third = swarm({ id: "third", requestedAt: "2026-12-24T21:00:00Z" });
		// A goal that waits in the queue is open already, with nobody on it.
		expect(chatSwarm([second, first], "chat")?.id).toBe("first");
		expect(chatSwarm([third, { ...second, ...working }, { ...first, ...working }], "chat")?.id).toBe("second");
		expect(chatSwarm([third, second, { ...first, ...working }], "chat")?.id).toBe("first");
	});

	it("is followed while it is open or a worker still works", () => {
		expect(isLiveSwarm(swarm())).toBe(true);
		expect(isLiveSwarm(swarm({ state: "done" }))).toBe(false);
		expect(isLiveSwarm(swarm({ state: "stopped", workers: [worker()] }))).toBe(true);
	});
});

describe("worker rows", () => {
	const rows = (workers: SwarmWorker[], map = sessions(), paused = new Map<string, string>()) =>
		swarmWorkerRows(swarm({ workers }), map, paused);

	it("shows the latest line of a working worker and marks the ones that do not move", () => {
		const map = sessions(
			session("w1", { latestMessage: "Checking Escape next." }),
			session("w2", { status: "needs_input", activity: { state: "waiting_input", lastActivityAt: "2026-12-24T20:00:00Z" }, latestMessage: "Which order?" }),
			session("w3", { waitingOn: { sessionId: "w1", note: "n", reportId: "r", since: "2026-12-24T20:00:00Z" } }),
		);
		expect(rows([worker(), worker({ sessionId: "w2" }), worker({ sessionId: "w3" })], map).map((row) => [row.state, row.line])).toEqual([
			["needsYou", "Which order?"],
			["working", "Checking Escape next."],
			["waiting", undefined],
		]);
	});

	it("shows until when a usage-limited worker is paused, also one the record already calls failed", () => {
		const map = sessions(session("w1", { ...idle, latestMessage: "old" }));
		const paused = new Map([["w1", "2026-12-24T21:45:00Z"]]);
		for (const value of [worker(), worker({ state: "failed", reason: "Usage limit." })]) {
			const [row] = rows([value], map, paused);
			expect(row).toMatchObject({ state: "waiting", pausedUntil: "2026-12-24T21:45:00Z" });
			expect(row.line).toBeUndefined();
		}
	});

	it("keeps the record's word when the reset time is unknown", () => {
		const paused = new Map([["w1", ""]]);
		expect(rows([worker()], sessions(session("w1", idle)), paused)[0]).toMatchObject({ state: "waiting" });
		expect(rows([worker()], sessions(session("w1", idle)), paused)[0].pausedUntil).toBeUndefined();
		expect(rows([worker({ state: "failed", reason: "Usage limit." })], sessions(), paused)[0]).toMatchObject({ state: "failed", line: "Usage limit." });
	});

	it("shows a failed worker's reason, not its latest message", () => {
		const map = sessions(session("w1", { latestMessage: "Almost there." }));
		expect(rows([worker({ state: "failed", reason: "The build failed." })], map)[0]).toMatchObject({ state: "failed", line: "The build failed." });
		expect(rows([worker({ state: "failed" })], map)[0].line).toBeUndefined();
	});

	it("names never started, deleted, finished and stopped workers", () => {
		const list = rows([
			worker({ sessionId: undefined, state: "failed", reasonCode: "never_started", reason: "No agent." }),
			worker({ sessionId: "w2", state: "stopped", reasonCode: "session_deleted" }),
			worker({ sessionId: "w3", state: "finished" }),
			worker({ sessionId: "w4", state: "stopped" }),
		]);
		expect(list.map((row) => [row.state, row.canOpen])).toEqual([
			["notStarted", false],
			["stopped", true],
			["done", true],
			["deleted", false],
		]);
		expect(list[0].line).toBe("No agent.");
	});

	it("survives a reason code it does not know", () => {
		const code = "brand_new" as SwarmWorker["reasonCode"];
		expect(rows([worker({ state: "failed", reasonCode: code })])[0]).toMatchObject({ state: "failed", line: undefined });
		expect(rows([worker({ state: "failed", reasonCode: code, reason: "Why." })])[0].line).toBe("Why.");
	});

	it("takes a reused worker's state from the session, or none", () => {
		const reused = worker({ reused: true, state: undefined });
		expect(rows([reused], sessions(session("w1")))[0]).toMatchObject({ reused: true, state: "working" });
		expect(rows([reused], sessions(session("w1", { status: "needs_input" })))[0].state).toBe("needsYou");
		expect(rows([reused], sessions(session("w1", idle)))[0].state).toBeUndefined();
		expect(rows([reused])[0].state).toBeUndefined();
	});

	it("orders needs you, working, waiting, trouble, done, deleted", () => {
		const map = sessions(
			session("asks", { status: "needs_input" }),
			session("waits", { waitingOn: { sessionId: "busy", note: "n", reportId: "r", since: "2026-12-24T20:00:00Z" } }),
		);
		const list = rows(
			[
				worker({ sessionId: "gone", reasonCode: "session_deleted", state: "stopped" }),
				worker({ sessionId: "done", state: "finished" }),
				worker({ sessionId: "failed", state: "failed" }),
				worker({ sessionId: "waits" }),
				worker({ sessionId: "busy" }),
				worker({ sessionId: "asks" }),
			],
			map,
		);
		expect(list.map((row) => row.sessionId)).toEqual(["asks", "busy", "waits", "failed", "done", "gone"]);
	});
});

describe("panel state", () => {
	const state = (value: Swarm, { needsYou = false, map = sessions(), paused = new Map<string, string>() } = {}) =>
		swarmPanelState(value, { needsYou, paused, rows: swarmWorkerRows(value, map, paused) });

	it("names how the swarm stands", () => {
		expect(state(swarm())).toBe("inProgress");
		expect(state(swarm({ state: "done" }))).toBe("finished");
		expect(state(swarm({ state: "failed" }))).toBe("failed");
		expect(state(swarm({ state: "stopped" }))).toBe("stopped");
	});

	it("needs you while something is open for the person, also once done", () => {
		expect(state(swarm(), { needsYou: true })).toBe("needsYou");
		expect(state(swarm({ state: "done" }), { needsYou: true })).toBe("needsYou");
		expect(state(swarm({ state: "stopped" }), { needsYou: true })).toBe("stopped");
	});

	it("is paused only when nothing of the swarm can move", () => {
		const two = swarm({ workers: [worker(), worker({ sessionId: "w2" })] });
		const at = "2026-12-24T21:45:00Z";
		expect(state(two, { paused: new Map([["w1", at]]) })).toBe("inProgress");
		expect(state(two, { paused: new Map([["w1", at], ["w2", at]]) })).toBe("paused");
		expect(state(swarm(), { paused: new Map([["orch", at]]) })).toBe("paused");
		expect(state(two, { paused: new Map([["orch", at]]) })).toBe("inProgress");
		expect(state(swarm({ state: "done" }), { paused: new Map([["orch", at]]) })).toBe("finished");
	});
});

describe("needs you against waiting", () => {
	const at = "2026-12-24T20:00:00Z";
	const asking = { status: "needs_input" as const, activity: { state: "waiting_input" as const, lastActivityAt: at } };
	const stands = (overrides: Partial<WorkspaceSession>, value = worker()) => {
		const map = sessions(session("w1", overrides));
		const rows = swarmWorkerRows(swarm({ workers: [value] }), map, new Map());
		return [rows[0].state, swarmPanelState(swarm({ workers: [value] }), { needsYou: false, paused: new Map(), rows })];
	};

	it.each([
		["a chat question", { ...asking, mode: "chat" as const }],
		["a permission question", { status: "needs_input" as const, activity: { state: "blocked" as const, lastActivityAt: at } }],
		["a terminal worker", { ...asking, mode: "tui" as const }],
	])("needs the person for %s of a started worker", (_, overrides) => {
		expect(stands(overrides)).toEqual(["needsYou", "needsYou"]);
	});

	it.each(["working", "finished", "failed", "stopped"] as const)("says so in the row of a %s worker with a waiting question or call", (recorded) => {
		const value = swarm({ workers: [worker({ state: recorded })] });
		const rows = swarmWorkerRows(value, sessions(session("w1", idle)), new Map(), new Set(["w1"]));
		expect(rows[0].state).toBe("needsYou");
		expect(swarmPanelState(value, { needsYou: true, paused: new Map(), rows })).toBe("needsYou");
	});

	it("says so for a finished worker whose session asks again", () => {
		expect(stands(asking, worker({ state: "finished" }))).toEqual(["needsYou", "needsYou"]);
	});

	it("leaves a paused worker paused until it really asks", () => {
		const paused = new Map([["w1", "2026-12-24T21:45:00Z"]]);
		const rows = swarmWorkerRows(swarm({ workers: [worker()] }), sessions(session("w1", asking)), paused);
		expect(rows[0]).toMatchObject({ state: "waiting", pausedUntil: "2026-12-24T21:45:00Z" });
	});

	it("only waits when the worker waits for another session", () => {
		const waitingOn = { sessionId: "orch", note: "n", reportId: "r", since: at };
		expect(stands({ ...idle, waitingOn })).toEqual(["waiting", "inProgress"]);
	});

	it("shows a reused worker's need on its row without changing the swarm's state", () => {
		expect(stands(asking, worker({ reused: true, state: undefined }))).toEqual(["needsYou", "inProgress"]);
	});
});

describe("chat card state", () => {
	const never = worker({ sessionId: undefined, state: "failed", reasonCode: "never_started" });

	it("says started, partly started or paused", () => {
		expect(swarmCardState(swarm({ workers: [worker()] }), "inProgress")).toBe("started");
		expect(swarmCardState(swarm({ workers: [worker(), never] }), "inProgress")).toBe("partly");
		expect(swarmCardState(swarm({ workers: [worker()] }), "paused")).toBe("paused");
		expect(swarmCardState(swarm({ state: "done", workers: [worker({ state: "finished" })] }), "finished")).toBe("started");
	});

	it("says failed or stopped when no worker ever started", () => {
		expect(swarmCardState(swarm({ state: "failed", workers: [never] }), "failed")).toBe("failed");
		expect(swarmCardState(swarm({ state: "stopped" }), "stopped")).toBe("stopped");
		expect(swarmCardState(swarm({ state: "failed", workers: [worker(), never] }), "failed")).toBe("partly");
	});

	it("waits for workers while open with none", () => {
		expect(swarmCardState(swarm(), "inProgress")).toBe("waiting");
	});
});

describe("waiting chat questions", () => {
	const activity = (id: string, turnId: string, overrides: Record<string, unknown> = {}) => ({
		id,
		requestId: id,
		turnId,
		activityKind: "user_input",
		status: "pending",
		summary: "Question",
		detail: {},
		...overrides,
	});
	const turns = [{ id: "turn-1" }, { id: "turn-2", retryOfTurnId: "turn-1" }, { id: "turn-3" }];
	const page = (...activities: unknown[]) => ({ activities, turns, messages: [] }) as never;

	it("takes the goal session's question only from this swarm's turn or a retry of it", () => {
		const found = pendingSwarmQuestions(
			swarm(),
			new Map([["orch", page(activity("a", "turn-1"), activity("b", "turn-2"), activity("c", "turn-3"), activity("d", undefined as never))]]),
		);
		expect(found.map((question) => [question.sessionId, question.activity.id])).toEqual([
			["orch", "a"],
			["orch", "b"],
		]);
	});

	it("counts a question on a typed message that carried the goal, including a retry", () => {
		const snapshot = {
			activities: [activity("first", "turn-1"), activity("retry", "turn-2"), activity("other", "turn-3")],
			turns,
			messages: [{ turnId: "turn-1", origin: "human" }, { turnId: "goal", origin: "human" }],
			batchedDeliveries: [
				{ turnId: "goal", deliveredWithTurnId: "turn-1" },
				{ turnId: "report", deliveredWithTurnId: "turn-1" },
				{ turnId: "steered", deliveredWithTurnId: "turn-1", steerActivityId: "steer-1" },
			],
		};
		const pages = new Map([["orch", snapshot as never]]);
		expect(pendingSwarmQuestions(swarm({ turnId: "steered" }), pages)).toEqual([]);
		expect(pendingSwarmQuestions(swarm({ turnId: "another-goal" }), pages, ["report"])).toEqual([]);
		expect(pendingSwarmQuestions(swarm({ turnId: "goal" }), pages).map(({ activity }) => activity.id)).toEqual(["first", "retry"]);
	});

	it("counts the goal session's question that names no turn for the turn that last started before it", () => {
		const started = [
			{ id: "turn-0", startedAt: "2026-12-24T19:59:00Z" },
			{ id: "turn-1", startedAt: "2026-12-24T20:00:10Z" },
			{ id: "turn-3", startedAt: "2026-12-24T20:05:00Z" },
			{ id: "turn-4", startedAt: null },
		];
		const asked = (id: string, createdAt: string, status = "pending") => activity(id, undefined as never, { createdAt, status });
		const found = pendingSwarmQuestions(
			swarm(),
			new Map([
				[
					"orch",
					{
						activities: [
							asked("before", "2026-12-24T20:00:09Z"),
							asked("same-second-as-its-start", "2026-12-24T20:00:10Z"),
							asked("answered", "2026-12-24T20:01:00Z", "resolved"),
							asked("during", "2026-12-24T20:01:00Z"),
							asked("same-second-as-the-next-start", "2026-12-24T20:05:00Z"),
							asked("later-turn", "2026-12-24T20:05:01Z"),
						],
						turns: started,
						messages: [],
					} as never,
				],
			]),
		);
		expect(found.map((question) => question.activity.id)).toEqual(["during"]);
	});

	it("claims a question from the second a turn started in for no goal when an earlier turn could have asked it", () => {
		const before = { id: "turn-0", startedAt: "2026-12-24T20:00:00Z" };
		const goal = { id: "turn-1", startedAt: "2026-12-24T20:00:10Z" };
		const next = { id: "turn-3", startedAt: "2026-12-24T20:05:00Z" };
		const claimedOn = (hasMoreBefore: boolean, createdAt: string, turnId: string, ...started: unknown[]) =>
			pendingSwarmQuestions(
				swarm({ turnId }),
				new Map([["orch", { activities: [activity("a", undefined as never, { createdAt })], turns: started, messages: [], hasMoreBefore } as never]]),
			).length;
		const claimed = (createdAt: string, turnId: string, ...started: unknown[]) => claimedOn(false, createdAt, turnId, ...started);
		// The goal's question, and the next goal starts within the second.
		expect(claimed(next.startedAt, "turn-1", goal, next)).toBe(0);
		expect(claimed(next.startedAt, "turn-3", goal, next)).toBe(0);
		// Whichever of two that started in one second asked.
		expect(claimed(goal.startedAt, "turn-1", goal, { ...next, startedAt: goal.startedAt })).toBe(0);
		expect(claimed(goal.startedAt, "turn-1", before, goal)).toBe(0);
		// An earlier turn may be on an older page of the chat.
		expect(claimedOn(true, goal.startedAt, "turn-1", goal, next)).toBe(0);
		// No earlier turn could have asked it.
		expect(claimed(goal.startedAt, "turn-1", goal, next)).toBe(1);
	});

	it("counts a question from its turn's first second when the service names that turn", () => {
		const goal = { id: "turn-1", startedAt: "2026-12-24T20:00:10Z" };
		const before = { id: "turn-0", startedAt: "2026-12-24T20:00:00Z" };
		const question = activity("ao-ask-goal", undefined as never, { createdAt: goal.startedAt, detail: { askedInTurnId: goal.id } });
		const waiting = (turns: typeof goal[]) =>
			pendingSwarmQuestions(swarm(), new Map([["orch", { activities: [question], turns, messages: [] } as never]]));
		expect(waiting([before, goal])).toHaveLength(1);
		expect(waiting([goal])).toHaveLength(1);
	});

	describe("when a turn starts in the question's own second", () => {
		const at = "2026-12-24T20:05:00Z";
		const goal = { id: "turn-1", startedAt: "2026-12-24T20:00:10Z" };
		const next = { id: "turn-3", startedAt: at };
		const ask = (detail: Record<string, unknown> = {}) => activity("a", undefined as never, { createdAt: at, detail, sequence: 10 });
		const wrote = (turnId: string, sequence: number, role = "assistant") => ({ turnId, role, sequence });
		const step = (turnId: string, sequence: number, detail = {}) => activity(`step-${sequence}`, turnId, { activityKind: "command", status: "completed", sequence, detail });
		const chat = (question: unknown, rows: { messages?: unknown[]; steps?: unknown[]; turns?: unknown[]; hasMoreBefore?: boolean } = {}) =>
			({ turns: rows.turns ?? [goal, next], messages: rows.messages ?? [], activities: [question, ...(rows.steps ?? [])], hasMoreBefore: rows.hasMoreBefore }) as never;
		const goalsAsked = (page: never) => ["turn-1", "turn-3"].filter((turnId) => pendingSwarmQuestions(swarm({ turnId }), new Map([["orch", page]])).length > 0);

		it("takes the turn the service names, not the other one", () => {
			expect(goalsAsked(chat(ask({ askedInTurnId: "turn-1" })))).toEqual(["turn-1"]);
			expect(goalsAsked(chat(ask({ askedInTurnId: "turn-3" })))).toEqual(["turn-3"]);
			expect(goalsAsked(chat(ask({ askedInTurnId: "turn-1" }), { messages: [wrote("turn-3", 9)] }))).toEqual(["turn-1"]);
		});

		it("does not read that name from a question of the agent's own", () => {
			expect(goalsAsked(chat(ask({ askedInTurnId: "turn-1", inputAsync: true })))).toEqual([]);
		});

		it("does not read it when the times tell the turns apart", () => {
			const later = { ...ask({ askedInTurnId: "turn-1" }), createdAt: "2026-12-24T20:05:01Z" };
			expect(goalsAsked(chat(later))).toEqual(["turn-3"]);
		});

		it("takes the later turn once its agent has written before the question", () => {
			expect(goalsAsked(chat(ask(), { messages: [wrote("turn-3", 9)] }))).toEqual(["turn-3"]);
			expect(goalsAsked(chat(ask(), { steps: [step("turn-3", 9)] }))).toEqual(["turn-3"]);
			expect(goalsAsked(chat(ask(), { messages: [wrote("turn-3", 9)], turns: [next], hasMoreBefore: true }))).toEqual(["turn-3"]);
		});

		it("takes neither when only the person's words, or the agent's later ones, are there", () => {
			expect(goalsAsked(chat(ask(), { messages: [wrote("turn-1", 2), wrote("turn-3", 8, "user")], steps: [step("turn-3", 9, { event: "steer" })] }))).toEqual([]);
			expect(goalsAsked(chat(ask(), { messages: [wrote("turn-1", 2), wrote("turn-3", 11)] }))).toEqual([]);
		});

		it("tells two turns that both started in that second apart by who wrote last", () => {
			const first = { ...goal, startedAt: at };
			// An older page's turns are added behind the newer ones.
			for (const turns of [[first, next], [next, first]]) {
				expect(goalsAsked(chat(ask(), { turns, messages: [wrote("turn-1", 2), wrote("turn-3", 9)] }))).toEqual(["turn-3"]);
				expect(goalsAsked(chat(ask(), { turns, messages: [wrote("turn-1", 2)] }))).toEqual([]);
			}
		});

		it("looks up a turn the service names that is on an older page", () => {
			const page = chat(ask({ askedInTurnId: "turn-0" }), { turns: [next], hasMoreBefore: true });
			expect(unreadTurns(swarm(), page, ["report"])).toEqual(["turn-0"]);
			expect(unreadTurns(swarm({ turnId: "turn-0" }), page, ["report"])).toEqual([]);
			expect(unreadTurns(swarm(), chat(ask(), { turns: [next], hasMoreBefore: true }), ["report"])).toEqual([]);
		});
	});

	it("takes the goal session's permission prompt only from this swarm's turn or a retry of it", () => {
		const approval = (id: string, turnId: string, overrides: Record<string, unknown> = {}) => activity(id, turnId, { activityKind: "approval", ...overrides });
		const found = pendingSwarmQuestions(
			swarm({ workers: [] }),
			new Map([["orch", page(approval("a", "turn-1"), approval("b", "turn-2"), approval("c", "turn-3"), approval("d", "turn-1", { status: "completed" }))]]),
		);
		expect(found.map((question) => question.activity.id)).toEqual(["a", "b"]);
	});

	it("leaves a worker's permission prompt to its row", () => {
		const found = pendingSwarmQuestions(swarm({ workers: [worker()] }), new Map([["w1", page(activity("a", "turn-9", { activityKind: "approval" }))]]));
		expect(found).toEqual([]);
	});

	it("takes any question of a started worker, not of a reused one, and never a decision card", () => {
		const value = swarm({ workers: [worker(), worker({ sessionId: "old", reused: true, state: undefined })] });
		const found = pendingSwarmQuestions(
			value,
			new Map([
				["w1", page(activity("a", "turn-9"), activity("ao-decision:x", "turn-9"), activity("b", "turn-9", { status: "resolved" }))],
				["old", page(activity("c", "turn-9"))],
			]),
		);
		expect(found.map((question) => question.activity.id)).toEqual(["a"]);
	});
});

describe("a recorded goal with pictures", () => {
	const first = ".ao/attachments/attachment-a1.png";
	const second = ".ao/attachments/attachment-b2.jpg";
	const notes = ".ao/attachments/attachment-c3.pdf";
	const asked = "Requested workers (you may change them):\n1. Codex: Check narrow windows";

	it("names a picture where it stood among the words", () => {
		const goal = withAttachmentReferences(`Match ${second} to ${first}.`, [first, second]);
		expect(recordedGoal(goal)).toEqual({ text: "Match [Image 2] to [Image 1].", workers: [] });
	});

	it("names the pictures of a goal that had no words, and no other file", () => {
		const goal = withAttachmentReferences("", [first, notes, second]);
		expect(recordedGoal(goal)).toEqual({ text: "[Image 1] [Image 2]", workers: [] });
	});

	it("names the pictures, not the workers heading, when only workers were asked for beside them", () => {
		const goal = withAttachmentReferences(asked, [first]);
		expect(recordedGoal(goal)).toEqual({ text: "[Image 1]", workers: [{ agent: "codex", task: "Check narrow windows" }] });
	});

	// The chat row and the queued list take the file list off first and name pictures themselves.
	it("leaves a path alone once the file list is off", () => {
		expect(recordedGoal(`Match ${first} exactly.`).text).toBe(`Match ${first} exactly.`);
	});
});
