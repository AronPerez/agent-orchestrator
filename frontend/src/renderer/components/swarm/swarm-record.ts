import type { components } from "../../../api/schema";
import { AGENT_LABELS } from "../../lib/agent-options";
import { isAgentActivityWorking, sessionNeedsInput } from "../../lib/session-presentation";
import type { WorkspaceSession } from "../../types/workspace";
import { IMAGE_ATTACHMENT_PATH, labelInlineImages, stagedAttachmentParts } from "../chat/messageAttachments";
import { REQUESTED_WORKERS_HEADING } from "./swarm-request";

// What the service's swarm record and the app's own session reads say about a
// swarm. The record supplies the goal, the workers and how they ended; whether
// someone is waiting, paused or typing comes from the sessions.

export type Swarm = components["schemas"]["Swarm"];
export type SwarmWorker = components["schemas"]["SwarmWorker"];
type ConversationPage = components["schemas"]["ConversationSnapshotResponse"];
/** What tells where a turn came from. */
export type TurnHistory = Pick<ConversationPage, "turns" | "messages" | "batchedDeliveries">;
type ConversationActivityRow = components["schemas"]["ConversationActivityResponse"];

export type SwarmPanelState = "inProgress" | "needsYou" | "paused" | "finished" | "failed" | "stopped";
export type SwarmWorkerStateWord = "needsYou" | "working" | "waiting" | "done" | "failed" | "stopped" | "notStarted" | "deleted";
export type SwarmCardState = "waiting" | "started" | "partly" | "paused" | "failed" | "stopped";

export type SwarmWorkerRow = {
	key: string;
	sessionId?: string;
	name: string;
	agent?: string;
	/** Absent when nothing says how a reused worker stands. */
	state?: SwarmWorkerStateWord;
	line?: string;
	/** The line is the stored reason of a failure, not a message. */
	lineIsReason?: boolean;
	/** When a usage-limited worker's account resets. */
	pausedUntil?: string;
	reused: boolean;
	canOpen: boolean;
};

export type SwarmQuestion = { sessionId: string; activity: ConversationActivityRow };

/** Decision cards mirror ledger calls, which are counted on their own. */
const DECISION_CARD_PREFIX = "ao-decision:";

/** A goal a person sent from the app, not one a session or the command line sent. */
export function isPersonsSwarm(swarm: Swarm): boolean {
	return Boolean(swarm.startedInSessionId) || swarm.startedFrom === "new_task";
}

/**
 * The chat's own swarm: the newest open one with workers, else the oldest open
 * one (a later goal may only be waiting in the queue), else the newest.
 */
export function chatSwarm(swarms: Swarm[], sessionId: string): Swarm | undefined {
	const own = swarms
		.filter((swarm) => isPersonsSwarm(swarm) && [swarm.startedInSessionId, swarm.recipientSessionId, swarm.sentToSessionId].includes(sessionId))
		.sort((a, b) => Date.parse(b.requestedAt) - Date.parse(a.requestedAt));
	const open = own.filter((swarm) => swarm.state === "open");
	return open.find((swarm) => swarm.workers.length > 0) ?? open.at(-1) ?? own[0];
}

/** Whether the record can still change. */
export function isLiveSwarm(swarm: Swarm): boolean {
	return swarm.state === "open" || swarm.workers.some((worker) => worker.state === "working");
}

const neverStarted = (worker: SwarmWorker) => worker.reasonCode === "never_started";

/** Needing the person is not the same as waiting for another session. */
function liveState(session: WorkspaceSession | undefined): "needsYou" | "working" | "waiting" | undefined {
	if (!session || session.isTerminated) return undefined;
	if (sessionNeedsInput(session)) return "needsYou";
	if (session.waitingOn) return "waiting";
	return isAgentActivityWorking(session.activity) ? "working" : undefined;
}

function workerRow(worker: SwarmWorker, session: WorkspaceSession | undefined, pausedUntil: string | undefined, asked: boolean): Omit<SwarmWorkerRow, "key"> {
	const base = { sessionId: worker.sessionId, name: worker.name, agent: worker.agent, reused: Boolean(worker.reused) };
	const canOpen = Boolean(worker.sessionId);
	if (neverStarted(worker)) return { ...base, state: "notStarted", line: worker.reason, lineIsReason: true, canOpen: false };
	if (worker.reasonCode === "session_deleted") return { ...base, state: "deleted", canOpen: false };
	const live = liveState(session);
	// Needing the person outranks the record's word, finished or not. A paused
	// account alone is not a question.
	if (asked || (pausedUntil === undefined && live === "needsYou")) {
		const said = worker.state === "failed" ? { line: worker.reason, lineIsReason: true } : { line: session?.latestMessage };
		return { ...base, state: "needsYou", ...said, canOpen };
	}
	// The record follows a minute behind, so a pause still ahead outranks its word.
	if (pausedUntil && worker.state !== "finished" && worker.state !== "stopped") return { ...base, state: "waiting", pausedUntil, canOpen };
	if (worker.state === "finished") return { ...base, state: "done", line: session?.latestMessage, canOpen };
	if (worker.state === "failed") return { ...base, state: "failed", line: worker.reason, lineIsReason: true, canOpen };
	if (worker.state === "stopped") return { ...base, state: "stopped", line: session?.latestMessage, canOpen };
	const state = worker.state === "working" ? (pausedUntil !== undefined ? "waiting" : (live ?? "working")) : live;
	return { ...base, state, line: session?.latestMessage, canOpen };
}

const ORDER: Record<SwarmWorkerStateWord | "none", number> = {
	needsYou: 0,
	working: 1,
	waiting: 2,
	failed: 3,
	stopped: 3,
	notStarted: 3,
	none: 4,
	done: 5,
	deleted: 6,
};

/**
 * `paused` holds each usage-limited session and when its limit resets, "" when
 * unknown. `asking` holds the started workers with a waiting question or call.
 */
export function swarmWorkerRows(
	swarm: Swarm,
	sessions: Map<string, WorkspaceSession>,
	paused: Map<string, string>,
	asking: ReadonlySet<string> = new Set(),
): SwarmWorkerRow[] {
	return swarm.workers
		.map((worker, index) => ({
			key: worker.sessionId || `${index}:${worker.name}`,
			...workerRow(
				worker,
				worker.sessionId ? sessions.get(worker.sessionId) : undefined,
				worker.sessionId ? paused.get(worker.sessionId) : undefined,
				!worker.reused && asking.has(worker.sessionId ?? ""),
			),
		}))
		.sort((a, b) => ORDER[a.state ?? "none"] - ORDER[b.state ?? "none"]);
}

export function swarmPanelState(
	swarm: Swarm,
	{ needsYou, paused, rows }: { needsYou: boolean; paused: Map<string, string>; rows: SwarmWorkerRow[] },
): SwarmPanelState {
	if (swarm.state === "failed" || swarm.state === "stopped") return swarm.state;
	// A reused worker may be asking about its other work.
	if (needsYou || rows.some((row) => !row.reused && row.state === "needsYou")) return "needsYou";
	if (swarm.state === "done") return "finished";
	const moving = rows.filter((row) => !row.reused && row.sessionId && (row.state === "working" || row.state === "waiting"));
	const stuck = moving.length > 0 ? moving.every((row) => paused.has(row.sessionId!)) : paused.has(swarm.recipientSessionId);
	return stuck ? "paused" : "inProgress";
}

/** The line under the goal message's card. */
export function swarmCardState(swarm: Swarm, state: SwarmPanelState): SwarmCardState {
	const started = swarm.workers.filter((worker) => !neverStarted(worker));
	if ((swarm.state === "failed" || swarm.state === "stopped") && started.length === 0) return swarm.state;
	if (state === "paused") return "paused";
	if (swarm.state === "open" && swarm.workers.length === 0) return "waiting";
	return started.length < swarm.workers.length ? "partly" : "started";
}

/**
 * The turn and those whose messages went out in it: what waits in the queue is
 * sent as one. What was sent into a running turn is not among them.
 */
const sentAs = (page: TurnHistory, turnId: string) => [
	turnId,
	...(page.batchedDeliveries ?? []).filter((sent) => sent.deliveredWithTurnId === turnId && !sent.steerActivityId).map((sent) => sent.turnId),
];

/** The service's rule for a message of the person's own. A Browser note is one too, though it arrives as automation. */
const isPersonal = (message: ConversationPage["messages"][number]) =>
	message.authoredByUser || (message.origin === "human" && !message.senderSessionId);

/**
 * `turnId`, the turn it is a retry of, and so on back. One is `personal` when it
 * or a later one was sent with a message of the person's, which a retry says
 * itself when the first try is on an older page, and `read` when its own message
 * is among the messages.
 */
function attempts(page: TurnHistory, turnId: string | undefined) {
	const found: { id: string; sent: string[]; personal: boolean; read: boolean }[] = [];
	let personal = false;
	for (let id = turnId; id && !found.some((attempt) => attempt.id === id); ) {
		const turn = page.turns.find((candidate) => candidate.id === id);
		const sent = sentAs(page, id);
		personal ||= Boolean(turn?.hasHumanPrompt) || page.messages.some((message) => isPersonal(message) && sent.includes(message.turnId ?? ""));
		const read = Boolean(turn) && page.messages.some((message) => message.role === "user" && message.turnId === id);
		found.push({ id, sent, personal, read });
		id = turn?.retryOfTurnId;
	}
	return found;
}

/**
 * Whether `turnId` carried the goal's message, took a report, or was a retry of
 * either. A report can go along with a person's message: that turn is theirs, and
 * so is a retry of it.
 */
const fromGoal = (page: TurnHistory, turnId: string | undefined, goalTurnId: string, reportTurnIds: readonly string[]) =>
	attempts(page, turnId).some(({ sent, personal }) => sent.includes(goalTurnId) || (!personal && sent.some((one) => reportTurnIds.includes(one))));

/** A personal turn can carry the goal itself even when it cannot match through a report. */
export const unreadAttempt = (page: TurnHistory, turnId: string | undefined, personalOnly = false): string | undefined =>
	attempts(page, turnId).find(({ personal, read }) => !read && (!personalOnly || personal))?.id;

/** What `page` says about `turnId` and the turns it is a retry of, without the rest. */
export function historyOf(page: TurnHistory, turnId: string): TurnHistory {
	const ids = new Set(attempts(page, turnId).flatMap(({ sent }) => sent));
	return {
		turns: page.turns.filter((turn) => ids.has(turn.id)),
		messages: page.messages.filter((message) => ids.has(message.turnId ?? "")),
		batchedDeliveries: page.batchedDeliveries?.filter((sent) => ids.has(sent.turnId)),
	};
}

export const joinHistory = <T extends TurnHistory>(page: T, older: TurnHistory): T => ({
	...page,
	turns: [...page.turns, ...older.turns],
	messages: [...page.messages, ...older.messages],
	batchedDeliveries: [...(page.batchedDeliveries ?? []), ...(older.batchedDeliveries ?? [])],
});

/**
 * The turn a question was asked in. AO's own ask tool files its question under
 * no turn: it belongs to the turn that last started before it. Times are whole
 * seconds here, so when that turn started in the question's own second and an
 * earlier one, maybe on an older page, could have asked it, it is the turn the
 * service names, else the later one if its agent had written by then. With
 * neither it is no turn's and stays in the chat.
 */
function askedInTurn(page: ConversationPage, activity: ConversationActivityRow): string | undefined {
	if (activity.turnId) return activity.turnId;
	const askedAt = Date.parse(activity.createdAt);
	const started = page.turns
		.map(({ id, startedAt }) => ({ id, at: startedAt ? Date.parse(startedAt) : Number.NaN }))
		.filter(({ at }) => at <= askedAt)
		.sort((a, b) => a.at - b.at);
	const last = started.at(-1);
	const nothingEarlier = started.length === 1 && !page.hasMoreBefore;
	if (!last || last.at < askedAt || nothingEarlier) return last?.id;
	const { askedInTurnId, inputAsync } = activity.detail ?? {};
	if (typeof askedInTurnId === "string" && askedInTurnId && !inputAsync) return askedInTurnId;
	const written = [...page.messages.filter(({ role }) => role !== "user"), ...page.activities.filter(({ detail }) => detail?.event !== "steer")];
	// Older pages are added at the end, so turns of one second go by their agents' first rows.
	const [later] = started
		.filter(({ at }) => at === askedAt)
		.map(({ id }) => ({ id, from: Math.min(...written.filter(({ turnId }) => turnId === id).map(({ sequence }) => sequence)) }))
		.sort((a, b) => b.from - a.from);
	return later && later.from < activity.sequence ? later.id : undefined;
}

/** A question, or a permission prompt, that waits. A decision card's call is counted on its own. */
const waits = (activity: ConversationActivityRow) =>
	(activity.activityKind === "user_input" || activity.activityKind === "approval") &&
	activity.status === "pending" &&
	Boolean(activity.requestId) &&
	!activity.requestId!.startsWith(DECISION_CARD_PREFIX);

/**
 * The turns to look up on older pages of the goal's chat: one where something
 * waits may have carried the goal or a report, but its prompt is not on `page`.
 */
export function unreadTurns(swarm: Swarm, page: ConversationPage, reportTurnIds: readonly string[]): string[] {
	if (!page.hasMoreBefore) return [];
	return page.activities.filter(waits).flatMap((activity) => {
		const turnId = askedInTurn(page, activity);
		return fromGoal(page, turnId, swarm.turnId, reportTurnIds) ? [] : (unreadAttempt(page, turnId, reportTurnIds.length === 0) ?? []);
	});
}

/**
 * What waits for the person in this swarm's chats: any question of a worker it
 * started, and the goal session's questions and permission prompts only from the
 * goal's own turn and `reportTurnIds`, the turns that took its workers' reports,
 * since that session also holds other goals and ordinary chat. A worker's
 * permission prompt is left to its row.
 */
export function pendingSwarmQuestions(swarm: Swarm, pages: Map<string, ConversationPage>, reportTurnIds: readonly string[] = []): SwarmQuestion[] {
	const workers = swarm.workers.filter((worker) => !worker.reused && worker.sessionId).map((worker) => worker.sessionId!);
	return [swarm.recipientSessionId, ...workers].flatMap((sessionId) => {
		const page = pages.get(sessionId);
		if (!page) return [];
		return page.activities
			.filter(
				(activity) =>
					waits(activity) &&
					(sessionId !== swarm.recipientSessionId ? activity.activityKind === "user_input" : fromGoal(page, askedInTurn(page, activity), swarm.turnId, reportTurnIds)),
			)
			.map((activity) => ({ sessionId, activity }));
	});
}

const agentId = (label: string) => Object.entries(AGENT_LABELS).find(([, known]) => known === label)?.[0] ?? label;

/** A recorded goal in its parts: the words as written, the workers asked for, and the files listed under it. */
export function splitRecordedGoal(goal: string): { words: string; workers: { agent: string; task: string }[]; attachments: string[] } {
	const { body: written, attachments } = stagedAttachmentParts(goal);
	// A goal that was only images keeps no words, so its list can start the message.
	const body = `\n\n${written}`;
	const at = body.lastIndexOf(`\n\n${REQUESTED_WORKERS_HEADING}\n`);
	if (at < 0) return { words: written, workers: [], attachments };
	// One numbered line a worker; a task's further lines are indented.
	const list = body.slice(at).trim().slice(REQUESTED_WORKERS_HEADING.length + 1).split(/\n(?=\d+\. )/);
	const workers = list.flatMap((line) => {
		const found = /^\d+\. ([^:]+): ([\s\S]*)$/.exec(line);
		return found ? [{ agent: agentId(found[1]!), task: found[2]!.replace(/\n {3}/g, "\n") }] : [];
	});
	return { words: body.slice(2, at), workers, attachments };
}

/** A recorded goal as the card showed it at Send, and the workers asked for. */
export function recordedGoal(goal: string): { text: string; workers: { agent: string; task: string }[] } {
	const { words, workers, attachments } = splitRecordedGoal(goal);
	// Images read by number; a goal that was only images has no words to hold them.
	const images = attachments.filter((path) => IMAGE_ATTACHMENT_PATH.test(path));
	return { text: labelInlineImages(words.trim() || images.join(" "), images), workers };
}

/** The files a swarm's own workers made. A reused worker's may be from other work. */
export function swarmFiles(swarm: Swarm): { sessionId: string; path: string }[] {
	return swarm.workers.flatMap(({ sessionId, reused, files = [] }) =>
		reused || !sessionId ? [] : files.map((path) => ({ sessionId, path })));
}

/** The message a record's answer was read from: the last reply of the goal, in whichever of its turns. */
export function findSwarmAnswer<T extends { role: string; text: string; createdAt: string }>(swarm: Swarm, messages: readonly T[]): T | undefined {
	if (!swarm.result) return undefined;
	const asked = Date.parse(swarm.requestedAt);
	const ended = swarm.endedAt ? Date.parse(swarm.endedAt) : Infinity;
	return messages.findLast((message) => {
		if (message.role !== "assistant" || message.text !== swarm.result) return false;
		const at = Date.parse(message.createdAt);
		return at >= asked && at <= ended;
	});
}

/** What a settled swarm has to say in the chat. */
export function swarmAnswer(swarm: Swarm): string | undefined {
	if (swarm.state === "done") return swarm.result || undefined;
	return swarm.state === "failed" ? swarm.result || swarm.reason || undefined : undefined;
}
