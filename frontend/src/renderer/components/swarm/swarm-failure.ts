import type { TFunction } from "i18next";
import type { Swarm } from "./swarm-record";

// The service stores why a swarm or a worker failed as the command line prints
// it: ids, driver prefixes and protocol errors included. The screens say it
// plainly. A sentence written for a person stays, and so does any text these
// messages do not cover.

/** A worker is named by its session, one that never started by its queued task. */
const WORKER_FAILED = /^(worker|backlog task) (\S+) failed: ([\s\S]+)$/;
const FAILURE_CODE = / \((?:auth_required|provider_key_missing|model_unavailable)\)$/;
const STALLED = /^ACP session\/prompt: \{.*"message":"provider stopped responding: no ACP output for (\d+)m0s; failing the stalled prompt"/;
const SIGN_IN_REFUSED = /^chat driver requires authentication\b/;
const SETTING_REFUSED = /^The agent refused the (effort|model|permission) setting "([^\n]*)"\. Choose another one in the chat's settings,/;
const NEVER_STARTED = /^Launch did not complete; not retried, .* Cause: ([\s\S]+)$/;
/** A protocol error, or the id of a session or event. */
const MACHINE_TEXT = /\bACP\b|\{\s*"|\bsession [\w-]+-\d+\b|\b[\da-f]{8}-[\da-f]{4}-/;

type Failure =
	| { kind: "stalled"; count: number }
	| { kind: "signIn" }
	| { kind: "setting"; setting: "effort" | "model" | "permission"; value: string }
	| { kind: "neverStarted"; cause: string }
	| { kind: "plain"; text: string };

/** What a stored failure says, or undefined for machine text no message covers. */
function readFailure(stored: string): Failure | undefined {
	const text = stored.trim().replace(FAILURE_CODE, "");
	const stalled = STALLED.exec(text);
	if (stalled) return { kind: "stalled", count: Number(stalled[1]) };
	if (SIGN_IN_REFUSED.test(text)) return { kind: "signIn" };
	const setting = SETTING_REFUSED.exec(text);
	if (setting) return { kind: "setting", setting: setting[1] as "effort" | "model" | "permission", value: setting[2]! };
	if (MACHINE_TEXT.test(text)) return undefined;
	const cause = NEVER_STARTED.exec(text)?.[1];
	if (cause) return { kind: "neverStarted", cause: /[.!?…]$/.test(cause) ? cause : `${cause}.` };
	return { kind: "plain", text };
}

/** A worker's failure as its own row says it, under its name. */
export function workerReason(reason: string | undefined, t: TFunction): string | undefined {
	const failure = reason ? readFailure(reason) : undefined;
	switch (failure?.kind) {
		case "stalled":
			return t("swarm.failure.stalledRow", { count: failure.count });
		case "signIn":
			return t("swarm.failure.signInRow");
		case "setting":
			return t("swarm.failure.settingRow", { setting: t(`swarm.failure.${failure.setting}`), value: failure.value });
		case "neverStarted":
			return t("swarm.failure.neverStartedRow", { cause: failure.cause });
		case "plain":
			return failure.text;
		default:
			return reason || undefined;
	}
}

/**
 * Why a swarm stands as it does, naming the worker that failed. `asTyped` guards
 * a name or value a person typed where the text is read as Markdown.
 */
export function swarmReason(swarm: Swarm, t: TFunction, asTyped = (text: string) => text): string | undefined {
	if (swarm.reasonCode === "goal_session_deleted") return t("swarm.worker.sessionDeleted");
	const { reason } = swarm;
	if (!reason) return undefined;
	const [, source, id, stored = reason] = WORKER_FAILED.exec(reason) ?? [];
	const failure = readFailure(stored);
	if (!source) return failure?.kind === "plain" ? failure.text : reason;

	const worker = swarm.workers.find((one) => (source === "worker" ? one.sessionId : one.backlogTaskId) === id);
	// The service names a worker by its id when it has no better name.
	if (!failure || !worker?.name || worker.name === worker.sessionId) return reason;
	const name = asTyped(worker.name);
	switch (failure.kind) {
		case "stalled":
			return t("swarm.failure.stalled", { name, count: failure.count });
		case "signIn":
			return t("swarm.failure.signIn", { name });
		case "setting":
			return t("swarm.failure.setting", { name, setting: t(`swarm.failure.${failure.setting}`), value: asTyped(failure.value) });
		case "neverStarted":
			return t("swarm.failure.neverStarted", { name, cause: failure.cause });
		case "plain":
			return source === "worker" ? t("swarm.failure.plain", { name, reason: failure.text }) : reason;
	}
}

/** Text whose punctuation Markdown draws as it stands. */
export const markdownAsTyped = (text: string) => text.replace(/[!-/:-@[-`{-~]/g, (mark) => `&#${mark.charCodeAt(0)};`);
