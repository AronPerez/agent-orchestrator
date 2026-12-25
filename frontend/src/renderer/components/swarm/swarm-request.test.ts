import { beforeEach, describe, expect, it, vi } from "vitest";
import { resetSwarmDaemon, swarmSends, type SwarmDaemon, type SwarmSendBehaviour } from "../../test/swarm-daemon";

// The mock factory runs before this file's imports, so it loads the helper itself.
const daemon = vi.hoisted(() => ({}) as SwarmDaemon);

vi.mock("../../lib/host-clients", async () => {
	const { swarmClient } = await import("../../test/swarm-daemon");
	return { clientForSessionHost: () => swarmClient(daemon) };
});
vi.mock("../../lib/telemetry", () => ({ captureRendererEvent: vi.fn(async () => undefined) }));

async function load() {
	return import("./swarm-request");
}

const KEY = "local:proj-1";
const start = {
	projectId: "proj-1",
	goal: "Add a print view to the reading list.",
	draftText: "Add a print view to the reading list.",
	workers: [] as Array<{ agent: string; task: string }>,
	files: [],
};
const sends = () => swarmSends(daemon);
const releases = () => daemon.calls.filter((call) => call.path.endsWith("/attachments/leases"));
const saved = () => JSON.parse(window.localStorage.getItem("ao.newTask.swarm.v1") ?? "{}");

beforeEach(() => {
	window.localStorage.clear();
	resetSwarmDaemon(daemon);
	vi.restoreAllMocks();
	vi.resetModules();
});

describe("starting a swarm", () => {
	it("saves the request before sending it, then keeps it as confirmed", async () => {
		const swarm = await load();
		let savedAtSend: unknown;
		daemon.onSend = () => { savedAtSend = saved()[KEY]; };

		await expect(swarm.startSwarm(start)).resolves.toEqual({ status: "sent" });

		expect(sends()).toHaveLength(1);
		const body = sends()[0].body!;
		expect(sends()[0].sessionId).toBe("orch-1");
		expect(body.clientMessageId).toMatch(/^ao-task-/);
		expect(body.text).toBe(start.goal);
		expect(body).not.toHaveProperty("approvalMode");
		expect(savedAtSend).toMatchObject({ orchestratorId: "orch-1", clientMessageId: body.clientMessageId, text: body.text });
		expect(saved()[KEY]).toMatchObject({ confirmed: true });
		expect(daemon.calls[0]).toMatchObject({ path: "/api/v1/orchestrators", body: { projectId: "proj-1", clean: false } });
		expect(daemon.calls[0].body).not.toHaveProperty("approvalMode");
	});

	it("writes the requested workers into the goal with their agent and task", async () => {
		const swarm = await load();

		await swarm.startSwarm({
			...start,
			workers: [
				{ agent: "codex", task: "Lay out the printed page." },
				{ agent: "claude-code", task: "Check long titles.\nAlso empty lists." },
				{ agent: "codex", task: "Write the tests." },
			],
		});

		expect(sends()[0].body!.text).toBe([
			"Add a print view to the reading list.",
			"",
			"Requested workers (you may change them):",
			"1. Codex: Lay out the printed page.",
			"2. Claude Code: Check long titles.",
			"   Also empty lists.",
			"3. Codex: Write the tests.",
		].join("\n"));
	});

	it("sends once however many times Start is pressed", async () => {
		const swarm = await load();

		const results = await Promise.all([swarm.startSwarm(start), swarm.startSwarm(start)]);
		const again = await swarm.startSwarm(start);

		expect(results.map((result) => result.status).sort()).toEqual(["ignored", "sent"]);
		expect(again.status).toBe("ignored");
		expect(sends()).toHaveLength(1);
	});

	it("keeps one project's unanswered request from stopping another project's swarm", async () => {
		const swarm = await load();
		daemon.send = "lose-reply";
		await swarm.startSwarm(start);
		daemon.send = "accept";

		await expect(swarm.startSwarm({ ...start, projectId: "proj-2" })).resolves.toEqual({ status: "sent" });

		expect(swarm.useSwarmStore.getState().requests[swarm.swarmKey(undefined, "proj-1")]).toMatchObject({ projectId: "proj-1" });
		expect(sends()).toHaveLength(2);
	});

	it("shows the request as sending before anything is saved", async () => {
		const swarm = await load();

		const pending = swarm.startSwarm(start);
		expect(swarm.useSwarmStore.getState().sending[KEY]).toBe(true);
		await pending;

		expect(swarm.useSwarmStore.getState().sending[KEY]).toBeUndefined();
	});

	it("keeps nothing when the orchestrator cannot be started", async () => {
		const swarm = await load();
		daemon.spawnFails = true;

		await expect(swarm.startSwarm(start)).resolves.toEqual({ status: "refused", error: "Sign in to the agent first" });

		expect(sends()).toHaveLength(0);
		expect(saved()[KEY]).toBeUndefined();
		expect(swarm.useSwarmStore.getState().requests[KEY]).toBeUndefined();
	});

	it("keeps nothing when the daemon refuses the message", async () => {
		const swarm = await load();
		daemon.send = { status: 409, code: "CHAT_CONTROLLER_NOT_READY", message: "the agent controller for this session is not running" };

		await expect(swarm.startSwarm(start)).resolves.toMatchObject({ status: "refused" });

		expect(saved()[KEY]).toBeUndefined();
		expect(swarm.useSwarmStore.getState().requests[KEY]).toBeUndefined();
	});

	it.each([
		["the server fails", { status: 500, code: "INTERNAL", message: "boom" } as const],
		["the server times out", { status: 408, code: "TIMEOUT", message: "slow" } as const],
		["no reply arrives", "lose-reply" as const],
	])("keeps the request when %s", async (_name, behaviour) => {
		const swarm = await load();
		daemon.send = behaviour;

		await expect(swarm.startSwarm(start)).resolves.toEqual({ status: "unconfirmed" });

		expect(saved()[KEY]).toMatchObject({ orchestratorId: "orch-1" });
		expect(saved()[KEY]).not.toHaveProperty("confirmed");
	});

	it("sends nothing when the request cannot be saved", async () => {
		const swarm = await load();
		vi.spyOn(window.localStorage, "setItem").mockImplementation(() => { throw new DOMException("full", "QuotaExceededError"); });

		await expect(swarm.startSwarm(start)).resolves.toMatchObject({ status: "refused" });

		expect(sends()).toHaveLength(0);
	});
});

describe("the plan behind a swarm", () => {
	const workers = [{ agent: "codex", task: "Lay out the printed page." }];
	const planned = { ...start, workers };

	it("keeps the workers and the daemon's reason when the start is refused", async () => {
		const swarm = await load();
		daemon.spawnFails = true;

		await swarm.startSwarm(planned);

		expect(swarm.useSwarmStore.getState().plans[KEY]).toEqual({ workers, error: "Sign in to the agent first" });
	});

	it("forgets the workers once the goal is confirmed", async () => {
		const swarm = await load();

		await swarm.startSwarm(planned);

		expect(swarm.useSwarmStore.getState().plans[KEY]).toBeUndefined();
	});

	it("gives the workers back when a request is dropped after a restart", async () => {
		const first = await load();
		daemon.send = "lose-request";
		await first.startSwarm(planned);
		vi.resetModules();
		const reloaded = await load();

		reloaded.dropSwarmRequest(KEY);

		expect(reloaded.useSwarmStore.getState().plans[KEY]).toEqual({ workers });
	});
});

describe("files sent with a swarm", () => {
	const image = { path: ".ao/attachments/old-1.png", mimeType: "image/png", read: async () => ({ mimeType: "image/png", data: "aW1n" }) };
	const withImage = { ...start, goal: "Match this mockup .ao/attachments/old-1.png exactly.", files: [image] };

	it("stages each file into the orchestrator and names it in the goal", async () => {
		const swarm = await load();

		await swarm.startSwarm(withImage);

		const stage = daemon.calls.filter((call) => call.path === "/api/v1/sessions/{sessionId}/attachments");
		expect(stage).toHaveLength(1);
		expect(stage[0]).toMatchObject({ sessionId: "orch-1", body: { attachments: [{ mimeType: "image/png", data: "aW1n" }], draft: true } });
		expect(sends()[0].body!.text).toBe("Match this mockup .ao/attachments/new-1.png exactly.\n\nAttached files (read these files in the workspace):\n- .ao/attachments/new-1.png");
		expect(sends()[0].body).not.toHaveProperty("attachments");
		expect(saved()[KEY].text).toBe(sends()[0].body!.text);
		expect(releases()).toHaveLength(0);
	});

	// A connection can stall without closing, and the person must still get Check status.
	it.each([
		["text", start, 60_000],
		["an image", withImage, 600_000],
	])("stops waiting for a reply to %s in the end, keeping the request", async (_name, request, wait) => {
		const swarm = await load();
		daemon.capabilities = ["images"];
		daemon.send = "hold";
		const giveUp = new AbortController();
		const timeout = vi.spyOn(AbortSignal, "timeout").mockReturnValue(giveUp.signal);

		const sent = swarm.startSwarm(request);
		await vi.waitFor(() => expect(daemon.answer).toBeDefined());
		giveUp.abort(new DOMException("The operation timed out.", "TimeoutError"));

		await expect(sent).resolves.toEqual({ status: "unconfirmed" });
		expect(timeout).toHaveBeenCalledWith(wait);
		expect(saved()[KEY]).not.toHaveProperty("confirmed");
		expect(releases()).toHaveLength(0);
	}, 2_000);

	it("also sends images themselves when the orchestrator's agent reads them", async () => {
		const swarm = await load();
		daemon.capabilities = ["images"];

		await swarm.startSwarm(withImage);

		expect(sends()[0].body!.attachments).toEqual([{ mimeType: "image/png", data: "aW1n" }]);
	});

	it("releases the staged files when the message is refused", async () => {
		const swarm = await load();
		daemon.send = { status: 400, code: "validation", message: "no" };

		await swarm.startSwarm(withImage);

		expect(releases()).toEqual([expect.objectContaining({ sessionId: "orch-1", body: { release: [".ao/attachments/new-1.png"] } })]);
	});

	it("sends nothing when a file cannot be staged", async () => {
		const swarm = await load();
		daemon.stageFails = true;

		await expect(swarm.startSwarm(withImage)).resolves.toEqual({ status: "refused", error: "Too large" });

		expect(sends()).toHaveLength(0);
		expect(saved()[KEY]).toBeUndefined();
	});
});

describe("checking whether a swarm started", () => {
	async function lose(behaviour: SwarmSendBehaviour) {
		const swarm = await load();
		daemon.send = behaviour;
		await swarm.startSwarm(start);
		daemon.calls = [];
		return swarm;
	}

	it("confirms a goal that arrived, without sending again", async () => {
		const swarm = await lose("lose-reply");

		await expect(swarm.checkSwarm(KEY, "orch-1")).resolves.toBe("sent");

		expect(saved()[KEY]).toMatchObject({ confirmed: true });
		expect(daemon.calls.every((call) => call.method === "GET")).toBe(true);
	});

	/** The request was lost and its orchestrator has since ended and been replaced. */
	async function loseAndReplace() {
		const swarm = await lose("lose-request");
		daemon.terminated = ["orch-1"];
		return swarm;
	}

	it("says the goal never arrived once the ended orchestrator and its replacement both lack it", async () => {
		const swarm = await loseAndReplace();

		await expect(swarm.checkSwarm(KEY, "orch-2")).resolves.toBe("missing");

		expect(saved()[KEY]).toBeDefined();
		expect(daemon.calls.filter((call) => call.path.endsWith("/conversation")).map((call) => call.sessionId)).toEqual(["orch-1", "orch-2"]);
		expect(daemon.calls.every((call) => call.method === "GET")).toBe(true);
	});

	it.each(["orch-1", "orch-2"])("keeps a goal still queued in the chat of %s", async (holder) => {
		const swarm = await loseAndReplace();
		const { clientMessageId } = saved()[KEY];
		daemon.chats[holder] = [{ clientMessageId, turnId: "turn-queued", createdAt: new Date().toISOString() }];

		await expect(swarm.checkSwarm(KEY, "orch-2")).resolves.toBe("sent");

		expect(saved()[KEY]).toMatchObject({ confirmed: true });
	});

	// "Send now" moves a queued goal into the running turn: the chat stops listing
	// the message and keeps only a note that it was steered.
	it.each(["orch-1", "orch-2"])("counts a goal steered into the running turn of %s as received", async (holder) => {
		const swarm = await loseAndReplace();
		const { clientMessageId } = saved()[KEY];
		daemon.activities[holder] = [{ turnId: "turn-running", activityKind: "system", detail: { event: "steer", clientMessageId } }];

		await expect(swarm.checkSwarm(KEY, "orch-2")).resolves.toBe("sent");

		expect(saved()[KEY]).toMatchObject({ confirmed: true });
		expect(daemon.calls.every((call) => call.method === "GET")).toBe(true);
	});

	// The goal cannot be older than the press, so a busy chat is not read far back.
	// A few minutes are allowed for two computers' clocks to differ.
	it.each([
		[5, "unknown", 10],
		[20, "missing", 1],
	])("answers %i minutes back into a chat with more history with %s", async (minutes, result, reads) => {
		const swarm = await lose("lose-request");
		daemon.endless = true;
		daemon.chats["orch-1"] = [{ clientMessageId: "other", createdAt: new Date(Date.now() - minutes * 60_000).toISOString() }];

		await expect(swarm.checkSwarm(KEY, "orch-1")).resolves.toBe(result);

		expect(daemon.calls.filter((call) => call.path.endsWith("/conversation"))).toHaveLength(reads);
	});

	it.each(["chat:orch-1", "chat:orch-2", "session:orch-1"])("keeps the request when the read of %s fails", async (read) => {
		const swarm = await loseAndReplace();
		daemon.unreadable = [read];

		await expect(swarm.checkSwarm(KEY, "orch-2")).resolves.toBe("unknown");

		expect(saved()[KEY]).toBeDefined();
	});

	it("says the goal never arrived while its orchestrator is still the project's one", async () => {
		const swarm = await lose("lose-request");

		await expect(swarm.checkSwarm(KEY, "orch-1")).resolves.toBe("missing");

		expect(saved()[KEY]).toBeDefined();
		expect(daemon.calls.every((call) => call.method === "GET")).toBe(true);
	});

	it.each([
		["its orchestrator was replaced but has not ended", [], "orch-2"],
		["its orchestrator ended and none has replaced it", ["orch-1"], undefined],
		["no orchestrator is listed for the project", [], undefined],
		["its orchestrator has ended though it is still listed", ["orch-1"], "orch-1"],
	])("keeps the request while %s", async (_name, terminated, current) => {
		const swarm = await lose("lose-request");
		daemon.terminated = terminated;

		await expect(swarm.checkSwarm(KEY, current)).resolves.toBe("unknown");

		expect(saved()[KEY]).toBeDefined();
		expect(sends()).toHaveLength(0);
	});

	it("keeps the request and reads nothing while its send is still on the way", async () => {
		const swarm = await load();
		let during: Promise<unknown> | undefined;
		daemon.send = "lose-request";
		daemon.onSend = () => { during = swarm.checkSwarm(KEY, "orch-1"); };

		await swarm.startSwarm(start);

		await expect(during).resolves.toBe("unknown");
		expect(daemon.calls.filter((call) => call.method === "GET")).toHaveLength(0);
	});

	it("finds a goal that moved to a replacement orchestrator", async () => {
		const swarm = await lose("lose-reply");
		daemon.chats = { "orch-2": daemon.chats["orch-1"] };

		await expect(swarm.checkSwarm(KEY, "orch-2")).resolves.toBe("sent");

		expect(sends()).toHaveLength(0);
	});

	it("comes back after the app is reloaded and sends nothing on its own", async () => {
		await lose("lose-reply");
		vi.resetModules();

		const reloaded = await load();

		expect(reloaded.useSwarmStore.getState().requests[KEY]).toMatchObject({ projectId: "proj-1", orchestratorId: "orch-1", text: start.goal });
		expect(reloaded.useSwarmStore.getState().sending).toEqual({});
		expect(daemon.calls).toEqual([]);
		await expect(reloaded.startSwarm(start)).resolves.toEqual({ status: "ignored" });
		expect(sends()).toHaveLength(0);
	});

	it("releases the staged files when a request is dropped", async () => {
		const swarm = await load();
		daemon.send = "lose-request";
		await swarm.startSwarm({ ...start, files: [{ mimeType: "text/plain", read: async () => ({ mimeType: "text/plain", data: "aGk=" }) }] });
		daemon.calls = [];

		swarm.dropSwarmRequest(KEY);

		await vi.waitFor(() => expect(releases()).toEqual([expect.objectContaining({ sessionId: "orch-1", body: { release: [".ao/attachments/new-1.png"] } })]));
		expect(saved()[KEY]).toBeUndefined();
		expect(swarm.useSwarmStore.getState().requests[KEY]).toBeUndefined();
	});
});

describe("a swarm asked from a chat", () => {
	const fromChat = { ...start, sessionId: "worker-1", goal: "Fix long titles.", draftText: "Fix long titles." };

	it("is kept beside New task's and another chat's, and all of them survive a restart", async () => {
		daemon.send = "lose-reply";
		const swarm = await load();

		await swarm.startSwarm(start);
		await swarm.startSwarm(fromChat);
		await swarm.startSwarm({ ...fromChat, sessionId: "worker-2" });

		expect(sends()).toHaveLength(3);
		vi.resetModules();
		const reopened = await load();
		const kept = reopened.useSwarmStore.getState().requests;
		expect(Object.keys(kept).sort()).toEqual(["local:proj-1", "local:proj-1:worker-1", "local:proj-1:worker-2"]);
		expect(kept[reopened.swarmKey(undefined, "proj-1", "worker-1")]).toMatchObject({ sessionId: "worker-1", orchestratorId: "orch-1" });
		expect(kept[KEY]).not.toHaveProperty("sessionId");
	});

	it("remembers which of the box's files went with it", async () => {
		const swarm = await load();
		const file = { path: ".ao/attachments/a.png", mimeType: "image/png", read: async () => ({ mimeType: "image/png", data: "AA==" }) };

		await swarm.startSwarm({ ...fromChat, files: [file], boxFileIds: ["file-1"] });

		const key = swarm.swarmKey(undefined, "proj-1", "worker-1");
		expect(saved()[key]).toMatchObject({ boxFileIds: ["file-1"] });
	});
});

describe("Swarm on or off for a message box", () => {
	it("is kept across a restart", async () => {
		const first = await load();
		first.setSwarmOn("worker-1", true);
		first.setSwarmOn("new-chat:local", true);
		first.setSwarmOn("new-chat:local", false);
		vi.resetModules();

		const { useSwarmStore } = await load();

		expect(useSwarmStore.getState().on).toEqual({ "worker-1": true });
	});

	it("reads as off where the saved list cannot be read", async () => {
		window.localStorage.setItem("ao.swarm.on.v1", "{broken");

		const { useSwarmStore } = await load();

		expect(useSwarmStore.getState().on).toEqual({});
	});
});
