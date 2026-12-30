import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { originalAttachmentName } from "../../lib/chat-attachment-names";
import { resetSwarmDaemon, swarmSends, type SwarmDaemon, type SwarmSendBehaviour } from "../../test/swarm-daemon";
import type { SwarmRequest } from "./swarm-request";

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
	draftText: "Add a print view to the reading list.",
	workers: [] as Array<{ agent: string; task: string }>,
	files: [],
};
const sends = () => swarmSends(daemon);
const releases = () => daemon.calls.filter((call) => call.path.endsWith("/attachments/leases"));
const released = () => releases().map((call) => [call.sessionId, (call.body as { release: string[] }).release]);
const stagings = () => daemon.calls.filter((call) => call.path === "/api/v1/sessions/{sessionId}/attachments");
const saved = () => JSON.parse(window.localStorage.getItem("ao.newTask.swarm.v1") ?? "{}");
const image = { path: ".ao/attachments/old-1.png", mimeType: "image/png", read: async () => ({ mimeType: "image/png", data: "aW1n" }) };
const boxImage = { id: "file-1", path: image.path, name: "mockup.png", mimeType: "image/png", bytes: 3 };
const withImage = { ...start, draftText: "Match this mockup .ao/attachments/old-1.png exactly.", files: [image], boxFiles: [boxImage], boxSessionId: "worker-1" };
const readStaged = async (_sessionId: string, file: { mimeType: string; name: string }) => ({ mimeType: file.mimeType, name: file.name, data: "aW1n" });

beforeEach(() => {
	window.localStorage.clear();
	resetSwarmDaemon(daemon);
	vi.restoreAllMocks();
	vi.resetModules();
});

describe("starting a swarm", () => {
	const held = { id: "held-1", name: "notes.md", mimeType: "text/markdown", bytes: 7, data: "IyBOb3Rlcw==" };
	/** As the box does: it hands over its files and empties. */
	const taking = (swarm: Awaited<ReturnType<typeof load>>) => () => {
		swarm.takenFiles.set(KEY, [held]);
		return true;
	};

	it("records that files held only in memory were part of the goal, for after a restart", async () => {
		const first = await load();
		// The app closes while this one is still being read.
		void first.startSwarm({ ...start, files: [{ mimeType: "text/markdown", read: () => new Promise<never>(() => {}) }] });
		await vi.waitFor(() => expect(saved()[KEY]).toBeDefined());

		vi.resetModules();
		const second = await load();

		expect(second.useSwarmStore.getState().requests[KEY]).toMatchObject({ unsavedFiles: true, back: {} });
	});

	it("records no such thing for files that have a saved copy", async () => {
		const swarm = await load();
		let savedAtSend: unknown;
		daemon.onSend = () => { savedAtSend = saved()[KEY]; };

		await swarm.startSwarm(withImage);

		expect(savedAtSend).toBeDefined();
		expect(savedAtSend).not.toHaveProperty("unsavedFiles");
	});

	it("lets go of the files taken from the box once the goal arrives", async () => {
		const swarm = await load();

		await expect(swarm.startSwarm({ ...start, take: taking(swarm) })).resolves.toEqual({ status: "sent" });

		expect(swarm.takenFiles.has(KEY)).toBe(false);
	});

	it("holds on to them while nothing was sent, for the box to take back", async () => {
		const swarm = await load();
		daemon.send = { status: 400, code: "BAD_REQUEST", message: "no" };

		await expect(swarm.startSwarm({ ...start, take: taking(swarm) })).resolves.toMatchObject({ status: "refused" });

		expect(swarm.takenFiles.get(KEY)).toEqual([held]);
	});

	it("saves the request before sending it, then keeps the goal for its chat only", async () => {
		const swarm = await load();
		let savedAtSend: unknown;
		daemon.onSend = () => { savedAtSend = saved()[KEY]; };

		await expect(swarm.startSwarm({ ...start, sessionId: "worker-1", afterSequence: 7 })).resolves.toEqual({ status: "sent" });

		const key = swarm.swarmKey(undefined, "proj-1", "worker-1");
		expect(sends()).toHaveLength(1);
		const body = sends()[0].body!;
		expect(sends()[0].sessionId).toBe("orch-1");
		expect(body.clientMessageId).toMatch(/^ao-task-/);
		expect(body.text).toBe(start.draftText);
		expect(body).not.toHaveProperty("approvalMode");
		expect(savedAtSend).toBeUndefined();
		expect(saved()[key]).toBeUndefined();
		expect(swarm.useSwarmStore.getState().requests[key]).toBeUndefined();
		expect(swarm.useSwarmStore.getState().sent[key]).toMatchObject([{ clientMessageId: body.clientMessageId, draftText: start.draftText, afterSequence: 7 }]);
		expect(daemon.calls[0]).toMatchObject({ path: "/api/v1/orchestrators", body: { projectId: "proj-1", clean: false } });
		expect(daemon.calls[0].body).not.toHaveProperty("approvalMode");
	});

	it("has the request on disk, with what was sent, when it sends", async () => {
		const swarm = await load();
		let savedAtSend: unknown;
		daemon.onSend = () => { savedAtSend = saved()[KEY]; };

		await swarm.startSwarm(start);

		expect(savedAtSend).toMatchObject({ orchestratorId: "orch-1", clientMessageId: sends()[0].body!.clientMessageId, text: start.draftText });
	});

	it("empties the box only once the request is on disk, before anything is asked of the service", async () => {
		const swarm = await load();
		let atTake: unknown;
		let callsAtTake = -1;

		await swarm.startSwarm({ ...start, take: () => { atTake = saved()[KEY]; callsAtTake = daemon.calls.length; return true; } });

		expect(atTake).toMatchObject({ draftText: start.draftText });
		expect(callsAtTake).toBe(0);
	});

	it("sends nothing while the box cannot be emptied", async () => {
		const swarm = await load();

		await expect(swarm.startSwarm({ ...start, take: () => false })).resolves.toEqual({ status: "ignored" });

		expect(daemon.calls).toEqual([]);
		expect(saved()[KEY]).toBeUndefined();
		expect(swarm.useSwarmStore.getState().busy).toEqual({});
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

	it("sends once however many times Send is pressed", async () => {
		const swarm = await load();
		daemon.send = "lose-reply";

		const results = await Promise.all([swarm.startSwarm(start), swarm.startSwarm(start)]);
		const again = await swarm.startSwarm(start);

		expect(results.map((result) => result.status).sort()).toEqual(["ignored", "unconfirmed"]);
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

	it("keeps what another window saved when it saves its own", async () => {
		const swarm = await load();
		const other = { projectId: "proj-9", clientMessageId: "ao-task-other", createdAt: new Date().toISOString(), draftText: "Elsewhere.", workers: [], boxFiles: [], files: [], orchestratorId: "orch-9", text: "Elsewhere." };
		window.localStorage.setItem("ao.newTask.swarm.v1", JSON.stringify({ "local:proj-9": other }));
		daemon.send = "lose-reply";

		await swarm.startSwarm(start);

		expect(Object.keys(saved()).sort()).toEqual([KEY, "local:proj-9"]);
	});

	it("shows the request as sending before the service has answered anything", async () => {
		const swarm = await load();

		const pending = swarm.startSwarm(start);
		expect(swarm.useSwarmStore.getState().busy[KEY]).toBe("sending");
		expect(swarm.useSwarmStore.getState().requests[KEY]).toMatchObject({ draftText: start.draftText });
		await pending;

		expect(swarm.useSwarmStore.getState().busy[KEY]).toBeUndefined();
	});

	it.each([
		["the orchestrator cannot be started", { spawnFails: true }, "Sign in to the agent first"],
		["the service refuses the message", { send: { status: 409, code: "CHAT_CONTROLLER_NOT_READY", message: "the agent controller is not running" } as const }, "the agent controller is not running"],
	])("hands the goal back to the box with the reason when %s", async (_name, setup, reason) => {
		const swarm = await load();
		Object.assign(daemon, setup);

		await expect(swarm.startSwarm({ ...start, workers: [{ agent: "codex", task: "Lay it out." }] })).resolves.toMatchObject({ status: "refused" });

		const request = swarm.useSwarmStore.getState().requests[KEY];
		expect(request.back?.error).toContain(reason);
		expect(request).not.toHaveProperty("orchestratorId", "orch-1");
		expect(saved()[KEY].back).toEqual(request.back);
		swarm.forgetSwarmRequest(KEY);
		expect(saved()[KEY]).toBeUndefined();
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
		expect(saved()[KEY]).not.toHaveProperty("back");
	});

	it("sends nothing and takes nothing when the request cannot be saved", async () => {
		const swarm = await load();
		const take = vi.fn(() => true);
		vi.spyOn(window.localStorage, "setItem").mockImplementation(() => { throw new DOMException("full", "QuotaExceededError"); });

		await expect(swarm.startSwarm({ ...start, take })).resolves.toEqual({ status: "unsaved" });

		expect(take).not.toHaveBeenCalled();
		expect(sends()).toHaveLength(0);
		expect(swarm.useSwarmStore.getState().requests[KEY]).toBeUndefined();
	});

	it("hands back a goal the app closed on before it was sent", async () => {
		const first = await load();
		daemon.holdSpawn = true;
		void first.startSwarm({ ...start, take: () => true });
		vi.resetModules();

		const reloaded = await load();

		expect(reloaded.useSwarmStore.getState().requests[KEY]).toMatchObject({ draftText: start.draftText, back: {} });
		expect(reloaded.useSwarmStore.getState().busy).toEqual({});
	});
});

describe("files sent with a swarm", () => {
	it("stages each file into the orchestrator and names it in the goal", async () => {
		const swarm = await load();

		await swarm.startSwarm(withImage);

		expect(stagings()).toHaveLength(1);
		expect(stagings()[0]).toMatchObject({ sessionId: "orch-1", body: { attachments: [{ mimeType: "image/png", data: "aW1n" }], draft: true } });
		expect(sends()[0].body!.text).toBe("Match this mockup .ao/attachments/new-1.png exactly.\n\nAttached files (read these files in the workspace):\n- .ao/attachments/new-1.png");
		expect(sends()[0].body).not.toHaveProperty("attachments");
		// The staged copy belongs to the message now; the box's own is given up.
		expect(released()).toEqual([["worker-1", [image.path]]]);
	});

	it("keeps the file's own name for its new copy", async () => {
		const swarm = await load();

		await swarm.startSwarm({ ...withImage, files: [{ ...image, read: async () => ({ mimeType: "image/png", data: "aW1n", name: "mockup.png" }) }] });

		expect(originalAttachmentName(".ao/attachments/new-1.png", "orch-1")).toBe("mockup.png");
	});

	// A connection can stall without closing, and the person must still get Retry.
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
		expect(releases()).toHaveLength(0);
	}, 2_000);

	it("also sends images themselves when the orchestrator's agent reads them", async () => {
		const swarm = await load();
		daemon.capabilities = ["images"];

		await swarm.startSwarm(withImage);

		expect(sends()[0].body!.attachments).toEqual([{ mimeType: "image/png", data: "aW1n" }]);
	});

	it("releases the staged copies and keeps the box's own when the message is refused", async () => {
		const swarm = await load();
		daemon.send = { status: 400, code: "validation", message: "no" };

		await swarm.startSwarm(withImage);

		expect(released()).toEqual([["orch-1", [".ao/attachments/new-1.png"]]]);
		expect(swarm.useSwarmStore.getState().requests[KEY]).toMatchObject({ boxFiles: [boxImage], files: [], back: { error: "no" } });
	});

	it("sends nothing when a file cannot be staged", async () => {
		const swarm = await load();
		daemon.stageFails = true;

		await expect(swarm.startSwarm(withImage)).resolves.toEqual({ status: "refused", error: "Too large" });

		expect(sends()).toHaveLength(0);
		expect(swarm.useSwarmStore.getState().requests[KEY]).toMatchObject({ back: { error: "Too large" } });
	});
});

/** A swarm whose send got no answer, with the call list cleared. */
async function lose(behaviour: SwarmSendBehaviour, request: Record<string, unknown> = start) {
	const swarm = await load();
	daemon.send = behaviour;
	await swarm.startSwarm(request as typeof start);
	daemon.calls = [];
	daemon.send = "accept";
	return swarm;
}

type Swarm = Awaited<ReturnType<typeof load>>;
const sentTo = () => sends().map((call) => call.sessionId);
const looked = (swarm: Swarm) => swarm.useSwarmStore.getState().looked[KEY];
const arrived = (swarm: Swarm) => swarm.useSwarmStore.getState().requests[KEY] === undefined && saved()[KEY] === undefined;
/** The recipient ended and the project has another. */
const replace = (ended: string[] = ["orch-1"], current = "orch-2") => {
	daemon.terminated = ended;
	daemon.orchestratorId = current;
};

describe("looking for an unanswered swarm", () => {
	it("takes the record's word that the goal arrived, whatever chat holds it", async () => {
		const swarm = await lose("lose-request");
		daemon.records[saved()[KEY].clientMessageId] = "orch-0";

		await swarm.checkSwarm(KEY, "orch-2");

		expect(arrived(swarm)).toBe(true);
		expect(sends()).toHaveLength(0);
		expect(daemon.calls.map((call) => call.path)).toEqual(["/api/v1/swarms"]);
	});

	it("knows a goal the record lacks did not arrive while its orchestrator is still the project's", async () => {
		const swarm = await lose("lose-request");

		await swarm.checkSwarm(KEY, "orch-1");

		expect(looked(swarm)).toMatchObject({ missing: true });
		expect(daemon.calls.every((call) => call.method === "GET" && !call.path.endsWith("/conversation"))).toBe(true);
	});

	it("knows it for a replaced orchestrator only once that one has ended", async () => {
		const swarm = await lose("lose-request");
		await swarm.checkSwarm(KEY, "orch-2");
		expect(looked(swarm)).toBeUndefined();

		replace();
		await swarm.checkSwarm(KEY, "orch-2");

		expect(looked(swarm)).toMatchObject({ missing: true });
	});

	it("keeps quiet about what it does not know when the record cannot be read", async () => {
		const swarm = await lose("lose-request");
		daemon.recordRoute = "unreadable";

		await swarm.checkSwarm(KEY, "orch-1");

		expect(looked(swarm)).toBeUndefined();
		expect(daemon.calls.filter((call) => call.path.endsWith("/conversation"))).toHaveLength(0);
	});

	it("reads nothing while the send is still on the way", async () => {
		const swarm = await load();
		let during: Promise<unknown> | undefined;
		daemon.send = "lose-request";
		daemon.onSend = () => { during = swarm.checkSwarm(KEY, "orch-1"); };

		await swarm.startSwarm(start);
		await during;

		expect(daemon.calls.filter((call) => call.method === "GET")).toHaveLength(0);
	});

	describe("on a service without the record", () => {
		const older = async (behaviour: SwarmSendBehaviour = "lose-request") => {
			const swarm = await lose(behaviour);
			daemon.recordRoute = "gone";
			return swarm;
		};

		it("finds a goal in the chat", async () => {
			const swarm = await older("lose-reply");

			await swarm.checkSwarm(KEY, "orch-1");

			expect(arrived(swarm)).toBe(true);
			expect(sends()).toHaveLength(0);
		});

		// "Send now" moves a queued goal into the running turn and leaves only a note of it.
		it("counts a goal steered into a running turn as received", async () => {
			const swarm = await older();
			daemon.activities["orch-1"] = [{ turnId: "turn-running", detail: { event: "steer", clientMessageId: saved()[KEY].clientMessageId } }];

			await swarm.checkSwarm(KEY, "orch-1");

			expect(arrived(swarm)).toBe(true);
		});

		it("finds a goal that moved to a replacement orchestrator", async () => {
			const swarm = await older("lose-reply");
			daemon.chats = { "orch-2": daemon.chats["orch-1"] };

			await swarm.checkSwarm(KEY, "orch-2");

			expect(arrived(swarm)).toBe(true);
		});

		// The goal cannot be older than the press, so a busy chat is not read far back.
		it.each([
			[5, false, 10],
			[20, true, 1],
		])("reads back %i minutes into a chat with more history", async (minutes, known, reads) => {
			const swarm = await older();
			daemon.endless = true;
			daemon.chats["orch-1"] = [{ clientMessageId: "other", createdAt: new Date(Date.now() - minutes * 60_000).toISOString() }];

			await swarm.checkSwarm(KEY, "orch-1");

			expect(Boolean(looked(swarm))).toBe(known);
			expect(daemon.calls.filter((call) => call.path.endsWith("/conversation"))).toHaveLength(reads);
		});

		it("can drop, but not call undelivered, a goal both a replaced and an ended chat lack", async () => {
			const swarm = await older();
			replace();

			await swarm.checkSwarm(KEY, "orch-2");

			expect(looked(swarm)).toMatchObject({ missing: false });
		});

		it.each(["chat:orch-1", "chat:orch-2", "session:orch-1"])("knows nothing when the read of %s fails", async (read) => {
			const swarm = await older();
			replace();
			daemon.unreadable = [read];

			await swarm.checkSwarm(KEY, "orch-2");

			expect(looked(swarm)).toBeUndefined();
		});

		it("never sends to another orchestrator on the chats' word", async () => {
			const swarm = await older();
			replace();

			await swarm.retrySwarm(KEY, "orch-2", readStaged);

			expect(sends()).toHaveLength(0);
			expect(saved()[KEY]).toBeDefined();
			expect(looked(swarm)).toMatchObject({ missing: false });
		});

		it("sends again to the same orchestrator once its chat was read without the goal", async () => {
			const swarm = await older();

			await expect(swarm.retrySwarm(KEY, "orch-1", readStaged)).resolves.toEqual({ status: "sent" });

			expect(sentTo()).toEqual(["orch-1"]);
		});

		it("sends nothing again while that chat cannot be read", async () => {
			const swarm = await older();
			daemon.unreadable = ["chat:orch-1"];

			await expect(swarm.retrySwarm(KEY, "orch-1", readStaged)).resolves.toEqual({ status: "unconfirmed" });

			expect(sends()).toHaveLength(0);
		});
	});
});

describe("Retry", () => {
	it("sends the kept request again: same id, text, files and origin", async () => {
		daemon.capabilities = ["images"];
		const swarm = await lose("lose-request", { ...withImage, sessionId: "worker-1" });
		const key = swarm.swarmKey(undefined, "proj-1", "worker-1");
		const kept = saved()[key];

		await expect(swarm.retrySwarm(key, "orch-1", readStaged)).resolves.toEqual({ status: "sent" });

		expect(sends()).toHaveLength(1);
		expect(sends()[0]).toMatchObject({
			sessionId: "orch-1",
			body: { clientMessageId: kept.clientMessageId, text: kept.text, startedInSessionId: "worker-1", attachments: [{ mimeType: "image/png", data: "aW1n" }] },
		});
		expect(stagings()).toHaveLength(0);
		expect(swarm.useSwarmStore.getState().sent[key]).toHaveLength(1);
	});

	it("sends nothing when the record has the goal, under another recipient too", async () => {
		const swarm = await lose("lose-request");
		daemon.records[saved()[KEY].clientMessageId] = "orch-0";
		replace();

		await expect(swarm.retrySwarm(KEY, "orch-2", readStaged)).resolves.toEqual({ status: "sent" });

		expect(sends()).toHaveLength(0);
		expect(arrived(swarm)).toBe(true);
	});

	// Replaced twice: a goal queued at the first can have moved to the second.
	it("sends nothing when the goal reached an orchestrator between the first and today's", async () => {
		const swarm = await lose("lose-request");
		daemon.records[saved()[KEY].clientMessageId] = "orch-2";
		replace(["orch-1", "orch-2"], "orch-3");

		await swarm.retrySwarm(KEY, "orch-3", readStaged);

		expect(sends()).toHaveLength(0);
	});

	it("only looks while the record cannot be read", async () => {
		const swarm = await lose("lose-request");
		daemon.recordRoute = "unreadable";

		await expect(swarm.retrySwarm(KEY, "orch-1", readStaged)).resolves.toEqual({ status: "unconfirmed" });

		expect(sends()).toHaveLength(0);
		expect(looked(swarm)).toBeUndefined();
	});

	it("sends a goal the ended orchestrator never got to the current one, with the same id", async () => {
		const swarm = await lose("lose-request");
		const { clientMessageId } = saved()[KEY];
		replace();

		await expect(swarm.retrySwarm(KEY, "orch-2", readStaged)).resolves.toEqual({ status: "sent" });

		expect(sends()).toHaveLength(1);
		expect(sends()[0]).toMatchObject({ sessionId: "orch-2", body: { clientMessageId, text: start.draftText, startedFrom: "new_task" } });
		expect(daemon.calls.filter((call) => call.path === "/api/v1/swarms")).toHaveLength(2);
	});

	it("does not send it when the record has it at the second look", async () => {
		const swarm = await lose("lose-request");
		const { clientMessageId } = saved()[KEY];
		replace();
		let reads = 0;
		daemon.onRecordRead = () => { if (++reads === 2) daemon.records[clientMessageId] = "orch-2"; };

		await expect(swarm.retrySwarm(KEY, "orch-2", readStaged)).resolves.toEqual({ status: "sent" });

		expect(sends()).toHaveLength(0);
		expect(arrived(swarm)).toBe(true);
	});

	it("sends nothing while the replaced orchestrator has not ended", async () => {
		const swarm = await lose("lose-request");
		daemon.orchestratorId = "orch-2";

		await expect(swarm.retrySwarm(KEY, "orch-2", readStaged)).resolves.toEqual({ status: "unconfirmed" });

		expect(sends()).toHaveLength(0);
	});

	it("stages the files again for a new orchestrator and names the new copies", async () => {
		daemon.capabilities = ["images"];
		const swarm = await lose("lose-request", withImage);
		replace();
		const read = vi.fn(readStaged);

		await swarm.retrySwarm(KEY, "orch-2", read);

		expect(read).toHaveBeenCalledWith("orch-1", expect.objectContaining({ path: ".ao/attachments/new-1.png" }));
		expect(stagings()).toMatchObject([{ sessionId: "orch-2" }]);
		expect(sends()[0].body).toMatchObject({
			text: "Match this mockup .ao/attachments/new-2.png exactly.\n\nAttached files (read these files in the workspace):\n- .ao/attachments/new-2.png",
			attachments: [{ mimeType: "image/png", data: "aW1n" }],
		});
		expect(released()).toContainEqual(["orch-1", [".ao/attachments/new-1.png"]]);
	});

	it("sends nothing and hands everything back when the files cannot be read any more", async () => {
		const swarm = await lose("lose-request", withImage);
		replace();

		await expect(swarm.retrySwarm(KEY, "orch-2", async () => { throw new Error("This file could not be read."); })).resolves.toMatchObject({ status: "refused" });

		expect(sends()).toHaveLength(0);
		expect(swarm.useSwarmStore.getState().requests[KEY]).toMatchObject({ draftText: withImage.draftText, boxFiles: [boxImage], back: { error: "This file could not be read." } });
	});

	// The old orchestrator ended, but its queued goal was handed to the new one after all.
	it("makes no second goal when the old queued message turns up in the new chat", async () => {
		const swarm = await lose("lose-request");
		const { clientMessageId } = saved()[KEY];
		replace();
		daemon.onSend = () => { daemon.chats["orch-2"] = [{ clientMessageId, turnId: "turn-queued", createdAt: new Date().toISOString() }]; };

		await expect(swarm.retrySwarm(KEY, "orch-2", readStaged)).resolves.toEqual({ status: "sent" });

		expect(daemon.chats["orch-2"]).toHaveLength(1);
	});

	it("treats a used delivery id as the goal having arrived", async () => {
		const swarm = await lose("lose-request");
		daemon.send = { status: 409, code: "CHAT_MESSAGE_IDEMPOTENCY_CONFLICT", message: "clientMessageId belongs to a different message" };

		await expect(swarm.retrySwarm(KEY, "orch-1", readStaged)).resolves.toEqual({ status: "sent" });
	});

	it("shows itself as checking, and ignores a second press", async () => {
		const swarm = await lose("lose-request");

		const first = swarm.retrySwarm(KEY, "orch-1", readStaged);
		expect(swarm.useSwarmStore.getState().busy[KEY]).toBe("checking");
		await expect(swarm.retrySwarm(KEY, "orch-1", readStaged)).resolves.toEqual({ status: "ignored" });
		await first;

		expect(sends()).toHaveLength(1);
		expect(swarm.useSwarmStore.getState().busy[KEY]).toBeUndefined();
	});

	it("comes back after a reload and sends nothing on its own", async () => {
		await lose("lose-reply");
		vi.resetModules();

		const reloaded = await load();

		expect(reloaded.useSwarmStore.getState().requests[KEY]).toMatchObject({ orchestratorId: "orch-1", text: start.draftText });
		expect(reloaded.useSwarmStore.getState().busy).toEqual({});
		expect(daemon.calls).toEqual([]);
		await expect(reloaded.startSwarm(start)).resolves.toEqual({ status: "ignored" });
		expect(sends()).toHaveLength(0);
	});
});

/** Storage takes no more than it holds now, and this many characters. */
function fillStorage(spare: number) {
	const store = window.localStorage;
	const setItem = store.setItem.bind(store);
	const used = () => Array.from({ length: store.length }, (_, at) => store.key(at)!).reduce((sum, key) => sum + key.length + store.getItem(key)!.length, 0);
	const room = used() + spare;
	return vi.spyOn(store, "setItem").mockImplementation((key, value) => {
		const before = store.getItem(key);
		setItem(key, value);
		if (used() <= room) return;
		if (before === null) store.removeItem(key);
		else setItem(key, before);
		throw new DOMException("full", "QuotaExceededError");
	});
}

it("stores a goal whose box cannot be saved again in the room it had", async () => {
	const swarm = await lose("lose-request", withImage);
	const { orchestratorId: _orchestratorId, text: _text, ...request } = swarm.useSwarmStore.getState().requests[KEY]!;
	const back: SwarmRequest = { ...request, back: { error: "The goal was refused" } };
	window.localStorage.setItem("ao.newTask.swarm.v1", JSON.stringify({ [KEY]: back }));
	const full = fillStorage(0);
	try {
		swarm.forgetSwarmRequest(KEY);
		expect(saved()[KEY]).toBeUndefined();
		swarm.keepSwarmRequest(KEY, back, { text: false, workers: false });
		expect(saved()[KEY]).toEqual(back);
		expect(swarm.useSwarmStore.getState().requests[KEY]?.back?.inBox).toBe(true);
	} finally {
		full.mockRestore();
	}
});

it("leaves storage as it was when not all of the box fits in a goal's room", async () => {
	const swarm = await lose("lose-request", withImage);
	const { orchestratorId: _orchestratorId, text: _text, ...stored } = swarm.useSwarmStore.getState().requests[KEY]!;
	// That it was refused did not fit any more.
	const back: SwarmRequest = { ...stored, back: { error: "The goal was refused" } };
	window.localStorage.setItem("ao.newTask.swarm.v1", JSON.stringify({ [KEY]: stored }));
	swarm.useSwarmStore.setState({ workers: { "new-chat:local": [{ agent: "codex", task: "Write the tests" }] } });
	const full = fillStorage(0);
	try {
		expect(swarm.saveInsteadOfSwarmRequest(KEY, back, () => false)).toBe(false);
		expect(saved()[KEY]).toEqual(stored);
		expect(swarm.useSwarmStore.getState().requests[KEY]).toBe(back);
		expect(window.localStorage.getItem("ao.swarm.workers.v1")).toBeNull();
		expect(swarm.saveInsteadOfSwarmRequest(KEY, back, () => true)).toBe(true);
		expect(saved()[KEY]).toBeUndefined();
		expect(window.localStorage.getItem("ao.swarm.workers.v1")).toContain("Write the tests");
	} finally {
		full.mockRestore();
	}
});

describe("throwing a kept goal away", () => {
	const dropped = async () => {
		const swarm = await lose("lose-request", withImage);
		vi.useFakeTimers();
		swarm.dropSwarmRequest(KEY);
		return swarm;
	};
	afterEach(() => vi.useRealTimers());

	it("can be undone", async () => {
		const swarm = await dropped();
		expect(saved()[KEY]).toBeUndefined();
		expect(swarm.useSwarmStore.getState().discarded[KEY]).toBeDefined();

		swarm.restoreSwarmRequest(KEY);
		await vi.advanceTimersByTimeAsync(10_000);

		expect(saved()[KEY]).toMatchObject({ draftText: withImage.draftText });
		expect(swarm.useSwarmStore.getState().discarded[KEY]).toBeUndefined();
		expect(releases()).toHaveLength(0);
	});

	it("names its box's files in storage until it is brought back, also with no more room there", async () => {
		const swarm = await lose("lose-request", withImage);
		const noted = () => Object.values(JSON.parse(window.localStorage.getItem("ao.swarm.discardedFiles.v1") ?? "{}") as Record<string, { ids: string[] }>).map(({ ids }) => ids);
		const full = fillStorage(0);
		try {
			swarm.dropSwarmRequest(KEY);
			expect(noted()).toEqual([[boxImage.id]]);
			swarm.restoreSwarmRequest(KEY);
			expect(noted()).toEqual([]);
			expect(saved()[KEY]).toMatchObject({ draftText: withImage.draftText });
		} finally {
			full.mockRestore();
		}
	});

	it("keeps another project's thrown away files named when one goal is brought back", async () => {
		const swarm = await lose("lose-request", withImage);
		const other = "local:proj-2";
		const goal = swarm.useSwarmStore.getState().requests[KEY]!;
		swarm.useSwarmStore.setState({ requests: { [KEY]: goal, [other]: { ...goal, projectId: "proj-2", clientMessageId: "ao-task-other", boxFiles: [{ ...boxImage, id: "file-2" }] } } });
		const noted = () => window.localStorage.getItem("ao.swarm.discardedFiles.v1");
		swarm.dropSwarmRequest(KEY);
		swarm.dropSwarmRequest(other);
		swarm.restoreSwarmRequest(KEY);
		expect(Object.keys(JSON.parse(noted()!))).toEqual(["ao-task-other"]);
		expect(saved()[KEY]).toBeDefined();
		swarm.restoreSwarmRequest(other);
		expect(noted()).toBeNull();
		expect(Object.keys(saved()).sort()).toEqual([KEY, other].sort());
	});

	it("releases every staged file once Undo is gone", async () => {
		const swarm = await dropped();

		await vi.advanceTimersByTimeAsync(10_000);

		expect(swarm.useSwarmStore.getState().discarded[KEY]).toBeUndefined();
		expect(released()).toEqual([["orch-1", [".ao/attachments/new-1.png"]], ["worker-1", [image.path]]]);
	});

	it("lets go of the files taken from the box only once Undo is gone", async () => {
		const swarm = await dropped();
		swarm.takenFiles.set(KEY, []);

		expect(swarm.takenFiles.has(KEY)).toBe(true);
		await vi.advanceTimersByTimeAsync(10_000);

		expect(swarm.takenFiles.has(KEY)).toBe(false);
	});

	it("holds off a new swarm while Undo is there", async () => {
		const swarm = await dropped();

		await expect(swarm.startSwarm(start)).resolves.toEqual({ status: "ignored" });
	});
});

describe("Swarm on or off, and the workers, for a message box", () => {
	it("are kept across a restart", async () => {
		const first = await load();
		first.setSwarmOn("worker-1", true);
		first.setSwarmOn("new-chat:local", true);
		first.setSwarmOn("new-chat:local", false);
		first.setSwarmWorkers("worker-1", [{ agent: "codex", task: "Write the tests." }]);
		first.setSwarmWorkers("worker-2", [{ agent: "codex", task: "" }]);
		first.setSwarmWorkers("worker-2", []);
		vi.resetModules();

		const { useSwarmStore } = await load();

		expect(useSwarmStore.getState().on).toEqual({ "worker-1": true });
		expect(useSwarmStore.getState().workers).toEqual({ "worker-1": [{ agent: "codex", task: "Write the tests." }] });
	});

	it("read as off and empty where the saved lists cannot be read", async () => {
		window.localStorage.setItem("ao.swarm.on.v1", "{broken");
		window.localStorage.setItem("ao.swarm.workers.v1", "{broken");

		const { useSwarmStore } = await load();

		expect(useSwarmStore.getState().on).toEqual({});
		expect(useSwarmStore.getState().workers).toEqual({});
	});
});
