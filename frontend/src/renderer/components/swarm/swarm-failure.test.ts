import { describe, expect, it } from "vitest";
import { appI18n } from "../../i18n/instance";
import { swarmReason, workerReason } from "./swarm-failure";
import type { Swarm, SwarmWorker } from "./swarm-record";

const t = appI18n.t;
const HOST = "acp-host:7d41c9e2b8a05f367d41c9e2b8a05f36:1397";
const NAME = "Update the notes tests";

const worker = (overrides: Partial<SwarmWorker> = {}): SwarmWorker => ({ sessionId: "storefront-12", name: NAME, agent: "claude-code", state: "failed", ...overrides });
const never = (reason: string) => worker({ sessionId: undefined, backlogTaskId: "task-9", reasonCode: "never_started", reason });
const swarm = (reason: string | undefined, workers = [worker()], overrides: Partial<Swarm> = {}): Swarm => ({
	id: "sw1",
	projectId: "storefront",
	clientMessageId: "ao-task-1",
	recipientSessionId: "storefront-1",
	sentToSessionId: "storefront-1",
	goal: "Tidy the notes page.",
	turnId: "turn-1",
	requestedAt: "2026-12-24T20:00:00Z",
	state: "failed",
	reason,
	workers,
	...overrides,
});

const STALL = `ACP session/prompt: {"code":-32603,"message":"provider stopped responding: no ACP output for 15m0s; failing the stalled prompt","data":{"ao.persistentEventId":"${HOST}","providerData":{"ao.promptStalled":true}}}`;
const SIGN_IN = `chat driver requires authentication: ACP session/prompt: {"code":-32000,"message":"Authentication required","data":{"ao.persistentEventId":"${HOST}"}} (auth_required)`;
const SIGN_IN_CODEX = "Your access token could not be refreshed because your refresh token has expired. Please log out and sign in again.";
const refused = (setting: string, value: string) =>
	`The agent refused the ${setting} setting "${value}". Choose another one in the chat's settings, then send your message again.\nset ACP session option "${setting}": {"code":-32602,"message":"Invalid params: Unknown config option: ${setting}"}`;
const launch = (cause: string) =>
	`Launch did not complete; not retried, because the worker may already have received its prompt. Re-add the task if it still needs doing. Cause: ${cause}`;

describe("a failed worker's stored reason", () => {
	it.each([
		["a stall", STALL, `${NAME}: stopped responding. Nothing came from it for 15 minutes.`, "Stopped responding: nothing from it for 15 minutes."],
		["another stall limit", STALL.replace("15m0s", "1m0s"), `${NAME}: stopped responding. Nothing came from it for 1 minute.`, "Stopped responding: nothing from it for 1 minute."],
		["a refused sign-in", SIGN_IN, `${NAME}: sign-in refused. Open its chat to log in.`, "Sign-in refused. Open its chat to log in."],
		["a refused sign-in the provider explains", `${SIGN_IN_CODEX} (auth_required)`, `${NAME}: ${SIGN_IN_CODEX}`, SIGN_IN_CODEX],
		["a refused effort", refused("effort", "Max"), `${NAME}: the agent refused the effort setting “Max”.`, "The agent refused the effort setting “Max”. Choose another one in its chat."],
		["a refused model", refused("model", "Big \"2\""), `${NAME}: the agent refused the model setting “Big "2"”.`, "The agent refused the model setting “Big \"2\"”. Choose another one in its chat."],
		["a plain sentence", "The build failed.", `${NAME}: The build failed.`, "The build failed."],
	])("reads %s as a plain message", (_name, stored, long, row) => {
		expect(swarmReason(swarm(`worker storefront-12 failed: ${stored}`), t)).toBe(long);
		expect(workerReason(stored, t)).toBe(row);
	});

	it("reads a worker that never started, with its cause", () => {
		const stored = launch("The agent is installed but the project credential was rejected");
		expect(swarmReason(swarm(`backlog task task-9 failed: ${stored}`, [worker(), never(stored)]), t)).toBe(
			`${NAME}: didn't start. The agent is installed but the project credential was rejected.`,
		);
		expect(workerReason(stored, t)).toBe("The agent is installed but the project credential was rejected. Not retried: it may already have its task.");
		expect(workerReason(launch("No agent."), t)).toBe("No agent. Not retried: it may already have its task.");
	});

	it("names the worker that failed, not the first one", () => {
		const other = worker({ sessionId: "storefront-13", name: "Check the links" });
		expect(swarmReason(swarm("worker storefront-13 failed: The build failed.", [worker(), other]), t)).toBe("Check the links: The build failed.");
	});
});

describe("a reason the plain messages do not cover", () => {
	it.each([
		["another protocol error", 'ACP session/prompt: {"code":-32603,"message":"Internal error"}'],
		["an option refused without its value", 'set ACP session option "effort": {"code":-32602,"message":"Invalid params"}'],
		["the session's id", "session storefront-12 was archived before the task finished"],
	])("stays as it is stored: %s", (_name, stored) => {
		expect(swarmReason(swarm(`worker storefront-12 failed: ${stored}`), t)).toBe(`worker storefront-12 failed: ${stored}`);
		expect(workerReason(stored, t)).toBe(stored);
	});

	it("stays as it is stored when the cause of a refused start holds an id", () => {
		const stored = launch("session storefront-14 ended before its launch was committed");
		expect(swarmReason(swarm(`backlog task task-9 failed: ${stored}`, [never(stored)]), t)).toBe(`backlog task task-9 failed: ${stored}`);
		expect(workerReason(stored, t)).toBe(stored);
	});

	it.each([
		["is not in the record", [] as SwarmWorker[]],
		["has only its id for a name", [worker({ name: "storefront-12" })]],
	])("stays as it is stored when the worker %s", (_name, workers) => {
		expect(swarmReason(swarm(`worker storefront-12 failed: ${STALL}`, workers), t)).toBe(`worker storefront-12 failed: ${STALL}`);
	});

	it("stays as it is stored when the orchestrator's own turn failed", () => {
		expect(swarmReason(swarm(STALL), t)).toBe(STALL);
	});
});

describe("a reason that is already plain", () => {
	it("keeps a swarm's own sentence, without the code after it", () => {
		expect(swarmReason(swarm("The orchestrator stopped."), t)).toBe("The orchestrator stopped.");
		expect(swarmReason(swarm(`${SIGN_IN_CODEX} (auth_required)`), t)).toBe(SIGN_IN_CODEX);
	});

	it("says a deleted goal session, and nothing without a reason", () => {
		expect(swarmReason(swarm(undefined, [], { reasonCode: "goal_session_deleted" }), t)).toBe("Session deleted");
		expect(swarmReason(swarm(undefined), t)).toBeUndefined();
		expect(workerReason(undefined, t)).toBeUndefined();
	});
});
