import type { TFunction } from "i18next";
import { formatTurnFailure } from "../chat/ChatTimelineItems";
import type { Swarm } from "./swarm-record";

// The service stores why a swarm or a worker failed as the command line prints
// it: ids, driver prefixes and protocol errors included. The screens say it
// plainly. A sentence written for a person stays, and so does any text these
// messages do not cover.

/** A worker is named by its session, one that never started by its queued task. */
const WORKER_FAILED = /^(worker|backlog task) (\S+) failed: ([\s\S]+)$/;
const FAILURE_CODE = / \((?:auth_required|provider_key_missing|model_unavailable)\)$/;
const STALLED = /^ACP session\/prompt: \{.*"message":"provider stopped responding: no ACP output for (\d+)m0s(?: and no answer to the cancel)?; failing the stalled prompt"/;
/** A turn's refused sign-in carries the code. A refused start does not, and has no chat to log in from. */
const SIGN_IN_REFUSED = /^chat driver requires authentication\b[\s\S]* \(auth_required\)$/;
const SETTING_REFUSED = /^The agent refused the (effort|model|permission) setting "([^\n]*)"\. Choose another one in the chat's settings,/;
const NEVER_STARTED = /^Launch did not complete; not retried, .* Cause: ([\s\S]+)$/;
const PROTOCOL_ERROR = /^ACP [\w/]+: \{/;
/** Text for a developer, not a person. */
const MACHINE_TEXT = [
	// The service's and the protocol's own words.
	/\bACP\b|\bchat driver requires authentication\b|^session failed to start:/,
	/^(?:Parse error|Invalid (?:request|params)|Method not found)\b/i,
	// JSON.
	/\{\s*"/,
	// The id of a session, a turn or an event.
	/\bsession [\w-]+-\d+\b|\b[\da-f]{8}-[\da-f]{4}-|\b[\da-f]{16,}\b/i,
	// A code: some_code, -32603, status 529.
	/\b[a-z]+_\w+|-32\d{3}\b|\b(?:error|status|code|HTTP):? \d+/i,
];
const isMachineText = (text: string) => MACHINE_TEXT.some((pattern) => pattern.test(text));
/** One line that starts as a sentence does, with more than one word. */
const SENTENCE = /^\p{Lu}\S* [^\n]+$/u;

type Failure =
	| { kind: "stalled"; count: number }
	| { kind: "signIn" }
	| { kind: "setting"; setting: "effort" | "model" | "permission"; value: string }
	| { kind: "neverStarted"; cause: string }
	| { kind: "plain"; text: string };

const ended = (text: string) => (/[.!?…]$/.test(text) ? text : `${text}.`);

/** What a stored failure says, or undefined for machine text no message covers. */
function readFailure(stored: string): Failure | undefined {
	const coded = stored.trim();
	if (SIGN_IN_REFUSED.test(coded)) return { kind: "signIn" };
	const text = coded.replace(FAILURE_CODE, "");
	const stalled = STALLED.exec(text);
	if (stalled) return { kind: "stalled", count: Number(stalled[1]) };
	const setting = SETTING_REFUSED.exec(text);
	if (setting) return { kind: "setting", setting: setting[1] as "effort" | "model" | "permission", value: setting[2]! };
	if (PROTOCOL_ERROR.test(text)) {
		const error = formatTurnFailure(text);
		const said = error.kind === "failed" ? error.summary : undefined;
		return said && SENTENCE.test(said) && !isMachineText(said) ? { kind: "plain", text: said } : undefined;
	}
	if (isMachineText(text)) return undefined;
	const cause = NEVER_STARTED.exec(text)?.[1];
	if (cause) return { kind: "neverStarted", cause: ended(cause) };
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
	if (!failure || !worker) return reason;
	if (!worker.name || worker.name === worker.sessionId) return workerReason(stored, t);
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
			if (source === "worker") return t("swarm.failure.plain", { name, reason: failure.text });
			return SENTENCE.test(failure.text) ? t("swarm.failure.neverStarted", { name, cause: ended(failure.text) }) : reason;
	}
}

/** Text whose punctuation Markdown draws as it stands. */
export const markdownAsTyped = (text: string) => text.replace(/[!-/:-@[-`{-~]/g, (mark) => `&#${mark.charCodeAt(0)};`);
