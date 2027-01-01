import { create } from "zustand";
import { isSupportedImageAttachment, type FileAttachment } from "../../hooks/useFileAttachments";
import { agentLabel } from "../../lib/agent-options";
import { apiErrorCode, apiErrorMessage } from "../../lib/api-client";
import { toWireAttachments, type OutgoingAttachment } from "../../lib/attachment-uploads";
import { rememberAttachmentName } from "../../lib/chat-attachment-names";
import { newChatDraftScope, type ChatDraftAttachment } from "../../lib/chat-drafts";
import { keepHeldFilesOf, pruneHeldFiles } from "../../lib/held-files";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST, sessionUiKey } from "../../lib/hosts";
import { spawnOrchestrator } from "../../lib/spawn-orchestrator";
import { proseBesideImages, withAttachmentReferences } from "../chat/messageAttachments";

// A swarm is one goal message to the project's orchestrator. This module owns
// that message: what it says, that it starts one swarm only, and what is known about it.

/** `suggested` marks a row the service proposed that the person has not touched. */
export type SwarmWorker = { agent: string; task: string; suggested?: true };

/** A file in the message box. `path` is how the goal text names it today. */
export type SwarmFile = { path?: string; mimeType: string; read: () => Promise<OutgoingAttachment> };

export type SwarmStart = {
	hostId?: string;
	projectId: string;
	/** The chat it was asked from; absent on New task. */
	sessionId?: string;
	/** The writing box's text at this press: the goal. */
	draftText: string;
	workers: SwarmWorker[];
	/** What those rows were last suggested for, put back with them. */
	suggestedFor?: string;
	files: SwarmFile[];
	/** The box's own staged files, put back if nothing is sent. */
	boxFiles?: ChatDraftAttachment[];
	/** The box's files that are staged nowhere and have a saved copy, put back the same way. */
	heldFiles?: ChatDraftAttachment[];
	/** Where the staged ones are, to give them up once the goal is there. */
	boxSessionId?: string;
	/** The newest row of the asking chat, after which the goal stands there. */
	afterSequence?: number;
	/** Asked before an orchestrator is started; what it throws stops the send. */
	confirm?: () => Promise<void>;
	/** Empties the box once the request is saved. False leaves everything there and sends nothing. */
	take?: () => boolean;
};

/** A staged file the sent text names. */
export type SwarmStagedFile = { path: string; name: string; mimeType: string };

export type SwarmRequest = {
	projectId: string;
	hostId?: string;
	/** The chat it was asked from; absent on New task. */
	sessionId?: string;
	clientMessageId: string;
	createdAt: string;
	draftText: string;
	workers: SwarmWorker[];
	suggestedFor?: string;
	boxFiles: ChatDraftAttachment[];
	heldFiles?: ChatDraftAttachment[];
	boxSessionId?: string;
	afterSequence?: number;
	/** The recipient and exactly what was sent, set just before the send: without them nothing has left the app. */
	orchestratorId?: string;
	text?: string;
	/** The copies staged for the recipient. */
	files: SwarmStagedFile[];
	/** Images went to the agent too. */
	images?: boolean;
	/** Some of the box's files were only in memory, so a restart loses them. */
	unsavedFiles?: true;
	/** Nothing is out: the text, rows and files go back into the box. */
	back?: { error?: string; /** Never stored: they are in this page's box already, which could not be saved whole. */ inBox?: true };
};

export type SwarmStartResult =
	| { status: "sent" }
	| { status: "unconfirmed" }
	| { status: "ignored" }
	/** It could not be saved, so nothing was taken or sent. */
	| { status: "unsaved" }
	| { status: "refused"; error?: string };

/** Reads a file staged in a chat, or throws with the reason to show. */
export type ReadStagedFile = (sessionId: string, file: SwarmStagedFile) => Promise<OutgoingAttachment>;

/** New task's swarm for one project on one computer, or one chat's. */
export function swarmKey(hostId: string | undefined, projectId: string, sessionId?: string): string {
	const project = `${hostId ?? LOCAL_HOST}:${projectId}`;
	return sessionId ? `${project}:${sessionId}` : project;
}

type SwarmState = {
	/** By swarmKey, the one request not yet known to have arrived, kept across restarts. */
	requests: Record<string, SwarmRequest>;
	/** A press or a Retry on its way. */
	busy: Record<string, "sending" | "checking">;
	/**
	 * A request known not to have arrived, which may be thrown away. `missing` says
	 * so to the person; false where only the chats of an older service say it.
	 */
	looked: Record<string, { clientMessageId: string; missing: boolean }>;
	/** Goals the service has, which their chat keeps showing until the app restarts. */
	sent: Record<string, SwarmRequest[]>;
	/** Thrown away, while that can still be undone. */
	discarded: Record<string, SwarmRequest>;
	/** Message boxes with Swarm on, by their draft's id, kept across restarts with the drafts. */
	on: Record<string, true>;
	/** Each box's requested workers, by its draft's id, kept the same way. */
	workers: Record<string, SwarmWorker[]>;
	/** By draft id, the project and goal its rows were last suggested for, kept the same way. */
	suggestedFor: Record<string, string>;
	/**
	 * By a chat's UI key, the goal started there in this window whose first worker
	 * is still to come, when the panel opens by itself. Never saved.
	 */
	awaited: Record<string, string>;
	/**
	 * By a chat's UI key, the swarm chosen under its goal, which the panel then
	 * shows for as long as it is open. Never saved.
	 */
	chosen: Record<string, string>;
};

const STORAGE_KEY = "ao.newTask.swarm.v1";
const ON_STORAGE_KEY = "ao.swarm.on.v1";
const WORKERS_STORAGE_KEY = "ao.swarm.workers.v1";
const SUGGESTED_FOR_STORAGE_KEY = "ao.swarm.goals.v1";
const DISCARDED_FILES_STORAGE_KEY = "ao.swarm.discardedFiles.v1";
export const SWARM_UNDO_MS = 5000;
const SEND_ANSWER_TIMEOUT_MS = 60_000;
// Images travel inside the request, which takes far longer to upload over a slow link.
const SEND_IMAGES_ANSWER_TIMEOUT_MS = 10 * 60_000;
const MAX_INLINE_IMAGE_BYTES = 10 * 1024 * 1024;
const MAX_INLINE_IMAGES_BYTES = 25 * 1024 * 1024;
/** How far back a chat is searched: about 2,000 messages. */
export const CHECK_PAGE_SIZE = 200;
export const CHECK_MAX_PAGES = 10;
// The goal is no older than the press. Reading back this much further covers two computers' clocks differing.
const CHECK_CLOCK_MARGIN_MS = 10 * 60 * 1000;

function readJson(key: string): unknown {
	try {
		return JSON.parse(window.localStorage.getItem(key) ?? "null");
	} catch {
		return null;
	}
}

/** Saves and reads back, reporting whether it would survive a restart. */
function writeJson(key: string, value: unknown): boolean {
	try {
		const text = JSON.stringify(value);
		window.localStorage.setItem(key, text);
		return window.localStorage.getItem(key) === text;
	} catch {
		return false;
	}
}

/** Puts back what `getItem` gave, or removes it. */
function putStored(key: string, value: string | null) {
	try {
		if (value === null) window.localStorage.removeItem(key);
		else window.localStorage.setItem(key, value);
	} catch {
		// It stays as it is.
	}
}

function storedRequests(): Record<string, SwarmRequest> {
	const stored = readJson(STORAGE_KEY);
	if (!stored || typeof stored !== "object") return {};
	return Object.fromEntries(
		Object.entries(stored as Record<string, Partial<SwarmRequest>>).filter(
			(entry): entry is [string, SwarmRequest] =>
				[entry[1]?.projectId, entry[1]?.clientMessageId, entry[1]?.draftText, entry[1]?.createdAt]
					.every((value) => typeof value === "string") &&
				[entry[1]?.workers, entry[1]?.boxFiles, entry[1]?.files].every(Array.isArray),
		),
	);
}

/** A run that stopped before its send left nothing with the service. */
function loadRequests(): Record<string, SwarmRequest> {
	return Object.fromEntries(
		Object.entries(storedRequests()).map(([key, request]) => [key, isOut(request) ? request : { ...request, back: request.back ?? {} }]),
	);
}

function loadOn(): Record<string, true> {
	const stored = readJson(ON_STORAGE_KEY);
	return Array.isArray(stored) ? Object.fromEntries(stored.map((id) => [String(id), true as const])) : {};
}

function loadWorkers(): Record<string, SwarmWorker[]> {
	const stored = readJson(WORKERS_STORAGE_KEY);
	if (!stored || typeof stored !== "object") return {};
	return Object.fromEntries(Object.entries(stored).filter((entry): entry is [string, SwarmWorker[]] =>
		Array.isArray(entry[1]) && entry[1].every((worker) => typeof worker?.agent === "string" && typeof worker.task === "string")));
}

function loadSuggestedFor(): Record<string, string> {
	const stored = readJson(SUGGESTED_FOR_STORAGE_KEY);
	if (!stored || typeof stored !== "object") return {};
	return Object.fromEntries(Object.entries(stored).filter((entry): entry is [string, string] => typeof entry[1] === "string"));
}

export const useSwarmStore = create<SwarmState>(() => ({
	requests: loadRequests(),
	busy: {},
	looked: {},
	sent: {},
	discarded: {},
	on: loadOn(),
	workers: loadWorkers(),
	suggestedFor: loadSuggestedFor(),
	awaited: {},
	chosen: {},
}));

/** What a send took out of a box, by swarmKey, for as long as this page lives. */
export const takenFiles = new Map<string, FileAttachment[]>();

const boxFileIds = ({ boxFiles, heldFiles = [] }: SwarmRequest) => [...boxFiles, ...heldFiles].map(({ id }) => id);

/** By the goal's message id, the box's files a Discard may still bring back, where every window and a restart see them. */
type DiscardedFiles = Record<string, { hostId?: string; ids: string[]; until: number }>;

function discardedFiles(): DiscardedFiles {
	const stored = readJson(DISCARDED_FILES_STORAGE_KEY);
	if (!stored || typeof stored !== "object") return {};
	return Object.fromEntries(Object.entries(stored as DiscardedFiles).filter(([, files]) => Array.isArray(files?.ids) && typeof files.until === "number"));
}

/** Saves the ones whose Undo is not over. */
function saveDiscardedFiles(files: DiscardedFiles) {
	const undoable = Object.entries(files).filter(([, { until }]) => until > Date.now());
	// Not even an empty record stays: in full storage a goal brought back needs all the room it had.
	if (undoable.length > 0) writeJson(DISCARDED_FILES_STORAGE_KEY, Object.fromEntries(undoable));
	else putStored(DISCARDED_FILES_STORAGE_KEY, null);
}

function noteDiscardedFiles(request: SwarmRequest, until: number) {
	if (!request.sessionId) saveDiscardedFiles({ ...discardedFiles(), [request.clientMessageId]: { hostId: request.hostId, ids: boxFileIds(request), until } });
}

// A goal still out, refused or just discarded may bring its files back; another window's is only in storage.
keepHeldFilesOf(() => {
	const { requests, discarded } = useSwarmStore.getState();
	return [
		...[requests, storedRequests(), discarded].flatMap((goals) => Object.values(goals)).flatMap(boxFileIds),
		...Object.values(discardedFiles()).flatMap(({ ids, until }) => until > Date.now() ? ids : []),
	];
});

// The app was quit, or its window closed, while Undo was offered: nothing else lets go of those files.
for (const { hostId, until } of Object.values(discardedFiles())) {
	window.setTimeout(() => {
		saveDiscardedFiles(discardedFiles());
		void pruneHeldFiles(newChatDraftScope(hostId));
	}, Math.min(SWARM_UNDO_MS, Math.max(0, until - Date.now())));
}

/** The goal will not come back to the box: what the box kept for that goes, also when New task is closed. */
function letGoOfBoxFiles(key: string, request: SwarmRequest) {
	takenFiles.delete(key);
	release(request.hostId, request.boxSessionId, request.boxFiles);
	if (!request.sessionId) void pruneHeldFiles(newChatDraftScope(request.hostId));
}

/** Whether a send of it may have left the app. */
function isOut(request: SwarmRequest | undefined): request is SwarmRequest & { orchestratorId: string; text: string } {
	return Boolean(request?.orchestratorId && request.text !== undefined && !request.back);
}

function setEntry<K extends keyof SwarmState>(field: K, key: string, value: SwarmState[K][string] | undefined) {
	const next = { ...useSwarmStore.getState()[field] };
	if (value === undefined) delete next[key];
	else next[key] = value;
	useSwarmStore.setState({ [field]: next } as Partial<SwarmState>);
}

export function setSwarmOn(draftId: string, value: boolean) {
	if (Boolean(useSwarmStore.getState().on[draftId]) === value) return;
	setEntry("on", draftId, value ? true : undefined);
	// Off again after a restart if this fails, with the text still in the box.
	writeJson(ON_STORAGE_KEY, Object.keys(useSwarmStore.getState().on));
}

export function setSwarmWorkers(draftId: string, workers: SwarmWorker[]) {
	setEntry("workers", draftId, workers.length > 0 ? workers : undefined);
	saveSwarmWorkers();
}

/** Reports whether every box's rows would survive a restart. */
export function saveSwarmWorkers(): boolean {
	return writeJson(WORKERS_STORAGE_KEY, useSwarmStore.getState().workers);
}

export function setSwarmSuggestedFor(draftId: string, key: string | undefined) {
	if (useSwarmStore.getState().suggestedFor[draftId] === key) return;
	setEntry("suggestedFor", draftId, key);
	writeJson(SUGGESTED_FOR_STORAGE_KEY, useSwarmStore.getState().suggestedFor);
}

/** Stores one request over what is stored now, so that another window's stay. Reports whether it would survive a restart. */
function keep(key: string, request: SwarmRequest | undefined): boolean {
	setEntry("requests", key, request);
	const stored = storedRequests();
	if (request) stored[key] = request.back ? { ...request, back: { ...request.back, inBox: undefined } } : request;
	else delete stored[key];
	return writeJson(STORAGE_KEY, stored);
}

function release(hostId: string | undefined, sessionId: string | undefined, files: ReadonlyArray<{ path: string }>) {
	if (!sessionId || files.length === 0) return;
	// Best effort: an unreleased draft lease expires on its own.
	void Promise.resolve()
		.then(() => clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/attachments/leases", {
			params: { path: { sessionId } },
			body: { release: files.map((file) => file.path) },
		}))
		.catch(() => undefined);
}

/** Starts the part of a goal that lists the workers asked for. */
export const REQUESTED_WORKERS_HEADING = "Requested workers (you may change them):";

function requestedWorkers(workers: SwarmWorker[]): string {
	if (workers.length === 0) return "";
	// Read by the orchestrator's agent, not shown as interface text.
	const lines = workers.map((worker, index) =>
		`${index + 1}. ${agentLabel(worker.agent)}: ${worker.task.trim().replace(/\n/g, "\n   ")}`);
	return [REQUESTED_WORKERS_HEADING, ...lines].join("\n");
}

/** The images the orchestrator's agent can also be handed directly, as the chat box does. */
async function inlineImages(hostId: string | undefined, sessionId: string, files: OutgoingAttachment[]) {
	let total = 0;
	const images = files.flatMap(({ mimeType, data }) => {
		const bytes = (data.length * 3) / 4;
		if (!data || !isSupportedImageAttachment(mimeType) || bytes > MAX_INLINE_IMAGE_BYTES || total + bytes > MAX_INLINE_IMAGES_BYTES) return [];
		total += bytes;
		return [{ mimeType, data }];
	});
	if (images.length === 0) return [];
	try {
		const { data } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/conversation", {
			params: { path: { sessionId }, query: { limit: 1 } },
		});
		return data?.capabilities?.includes("images") ? images : [];
	} catch {
		// The goal still names every staged file.
		return [];
	}
}

/** Stages files into a chat for one message, returning their new copies or the service's refusal. */
async function stage(hostId: string | undefined, sessionId: string, files: OutgoingAttachment[]): Promise<{ files: SwarmStagedFile[] } | { error: string }> {
	if (files.length === 0) return { files: [] };
	const { data, error } = await clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/attachments", {
		params: { path: { sessionId } },
		body: { attachments: await toWireAttachments(files, hostId), draft: true },
	});
	if (error) return { error: apiErrorMessage(error) };
	data?.paths?.forEach((path, index) => {
		const name = files[index]?.name;
		if (name) rememberAttachmentName(path, name);
	});
	return {
		files: (data?.paths ?? []).map((path, index) => ({
			path,
			name: files[index]?.name ?? path.slice(path.lastIndexOf("/") + 1),
			mimeType: files[index]?.mimeType ?? "",
		})),
	};
}

const reason = (error: unknown) => (error instanceof Error ? error.message : undefined);

/** Nothing was sent: the box gets it all back, and the staged copies are given up. */
function handBack(key: string, request: SwarmRequest, error?: string): SwarmStartResult {
	if (request.sessionId) forgetAwaitedSwarm(awaitedAt(request, request.sessionId));
	release(request.hostId, request.orchestratorId, request.files);
	const { orchestratorId: _orchestratorId, text: _text, images: _images, ...rest } = request;
	keep(key, { ...rest, files: [], back: error === undefined ? {} : { error } });
	return { status: "refused", error };
}

const awaitedAt = (request: SwarmRequest, sessionId: string) => sessionUiKey(sessionId, request.hostId);

export function chooseSwarm(sessionKey: string, swarmId: string | undefined) {
	if (useSwarmStore.getState().chosen[sessionKey] !== swarmId) setEntry("chosen", sessionKey, swarmId);
}

export function forgetAwaitedSwarm(sessionKey: string) {
	if (useSwarmStore.getState().awaited[sessionKey] !== undefined) setEntry("awaited", sessionKey, undefined);
}

/** The service has the goal: the chat keeps showing it, and the box's own copies are done with. */
function arrived(key: string, request: SwarmRequest): SwarmStartResult {
	keep(key, undefined);
	setEntry("looked", key, undefined);
	setEntry("sent", key, [...(useSwarmStore.getState().sent[key] ?? []), request]);
	// New task's goal has no chat of its own: the panel opens in the orchestrator's.
	if (!request.sessionId && request.orchestratorId) setEntry("awaited", awaitedAt(request, request.orchestratorId), request.clientMessageId);
	letGoOfBoxFiles(key, request);
	return { status: "sent" };
}

async function post(key: string, request: SwarmRequest, images: Array<{ mimeType: string; data: string }>): Promise<SwarmStartResult> {
	// What the last look said is about the send before this one.
	setEntry("looked", key, undefined);
	try {
		const { data, error, response } = await clientForSessionHost(request.hostId).POST("/api/v1/sessions/{sessionId}/conversation/messages", {
			params: { path: { sessionId: request.orchestratorId! } },
			body: {
				text: request.text!,
				clientMessageId: request.clientMessageId,
				// For the service's swarm record: where the person asked.
				...(request.sessionId ? { startedInSessionId: request.sessionId } : { startedFrom: "new_task" }),
				...(images.length > 0 ? { attachments: images } : {}),
			},
			...(images.length > 0 ? { headers: { "X-AO-Attachment-Upload": "1" } } : {}),
			signal: AbortSignal.timeout(images.length > 0 ? SEND_IMAGES_ANSWER_TIMEOUT_MS : SEND_ANSWER_TIMEOUT_MS),
		});
		if (!error && data) return arrived(key, request);
		// The id is taken: an earlier copy of this goal is in the chat.
		if (apiErrorCode(error) === "CHAT_MESSAGE_IDEMPOTENCY_CONFLICT") return arrived(key, request);
		// A 4xx other than a timeout means the daemon did not take the message.
		if (response.status >= 400 && response.status < 500 && response.status !== 408) return handBack(key, request, apiErrorMessage(error));
		return { status: "unconfirmed" };
	} catch {
		return { status: "unconfirmed" };
	}
}

/** What the orchestrator reads: the goal with its files' new paths, the workers, then the files. */
function goalText(draftText: string, boxFiles: SwarmFile[], staged: SwarmStagedFile[], workers: SwarmWorker[]): string {
	let goal = draftText;
	boxFiles.forEach((file, index) => {
		if (file.path && staged[index]) goal = goal.split(file.path).join(staged[index].path);
	});
	const paths = staged.map((file) => file.path);
	// The file list goes last: the chat reads it back off the end of a message.
	return withAttachmentReferences(
		[proseBesideImages(goal.trim(), paths), requestedWorkers(workers)].filter(Boolean).join("\n\n"),
		paths,
	);
}

async function deliver(key: string, request: SwarmRequest, start: SwarmStart): Promise<SwarmStartResult> {
	const { hostId, projectId } = start;
	let next = request;
	let images: Array<{ mimeType: string; data: string }>;
	try {
		await start.confirm?.();
		const orchestratorId = await spawnOrchestrator(projectId, "new_task", false, undefined, undefined, hostId);
		next = { ...next, orchestratorId };
		const files = await Promise.all(start.files.map((file) => file.read()));
		const staged = await stage(hostId, orchestratorId, files);
		if ("error" in staged) return handBack(key, next, staged.error);
		next = { ...next, files: staged.files };
		images = await inlineImages(hostId, orchestratorId, files);
		next = { ...next, text: goalText(start.draftText, start.files, staged.files, start.workers), ...(images.length > 0 ? { images: true } : {}) };
	} catch (error) {
		return handBack(key, next, reason(error));
	}
	// Nothing is sent unless a restart would still know it was.
	if (!keep(key, next)) return handBack(key, next, "");
	return post(key, next, images);
}

/** One press, at most one send: a press while another is out or kept does nothing. */
export async function startSwarm(start: SwarmStart): Promise<SwarmStartResult> {
	const heldFiles = start.heldFiles ?? [];
	const key = swarmKey(start.hostId, start.projectId, start.sessionId);
	const { requests, busy, discarded } = useSwarmStore.getState();
	if (busy[key] || requests[key] || discarded[key]) return { status: "ignored" };
	const request: SwarmRequest = {
		projectId: start.projectId,
		...(start.hostId ? { hostId: start.hostId } : {}),
		...(start.sessionId ? { sessionId: start.sessionId } : {}),
		clientMessageId: `ao-task-${crypto.randomUUID()}`,
		createdAt: new Date().toISOString(),
		draftText: start.draftText,
		workers: start.workers,
		...(start.suggestedFor === undefined ? {} : { suggestedFor: start.suggestedFor }),
		boxFiles: start.boxFiles ?? [],
		...(heldFiles.length > 0 ? { heldFiles } : {}),
		...(start.files.filter((file) => !file.path).length > heldFiles.length ? { unsavedFiles: true as const } : {}),
		...(start.boxSessionId ? { boxSessionId: start.boxSessionId } : {}),
		...(start.afterSequence === undefined ? {} : { afterSequence: start.afterSequence }),
		files: [],
	};
	setEntry("busy", key, "sending");
	try {
		// Nothing leaves the box unless a restart would still have it.
		if (!keep(key, request)) {
			keep(key, undefined);
			return { status: "unsaved" };
		}
		if (start.take && !start.take()) {
			keep(key, undefined);
			return { status: "ignored" };
		}
		if (request.sessionId) setEntry("awaited", awaitedAt(request, request.sessionId), request.clientMessageId);
		return await deliver(key, request, start);
	} finally {
		setEntry("busy", key, undefined);
	}
}

/** The swarm record, written with the goal itself, queued goals too. */
export async function readRecord(request: SwarmRequest): Promise<"found" | "absent" | "unreadable" | "no-route"> {
	try {
		const { data, error, response } = await clientForSessionHost(request.hostId).GET("/api/v1/swarms", {
			params: { query: { projectId: request.projectId, clientMessageId: request.clientMessageId } },
		});
		if (response.status === 501 || apiErrorCode(error) === "ROUTE_NOT_FOUND") return "no-route";
		if (error || !data) return "unreadable";
		return data.swarms.length > 0 ? "found" : "absent";
	} catch {
		return "unreadable";
	}
}

async function findGoal(request: SwarmRequest, sessionId: string): Promise<"found" | "absent" | "unreadable"> {
	const horizon = Date.parse(request.createdAt) - CHECK_CLOCK_MARGIN_MS;
	let beforeSequence: number | undefined;
	try {
		for (let page = 0; page < CHECK_MAX_PAGES; page++) {
			const { data, error } = await clientForSessionHost(request.hostId).GET("/api/v1/sessions/{sessionId}/conversation", {
				params: { path: { sessionId }, query: { limit: CHECK_PAGE_SIZE, ...(beforeSequence === undefined ? {} : { beforeSequence }) } },
			});
			if (error || !data) return "unreadable";
			if (data.messages.some((message) => message.clientMessageId === request.clientMessageId)) return "found";
			// "Send now" steers a queued message into the running turn and leaves only this note of it.
			const steered = data.activities.some(
				(activity) => activity.detail?.event === "steer" && activity.detail.clientMessageId === request.clientMessageId,
			);
			if (steered) return "found";
			if (!data.hasMoreBefore || data.messages.some((message) => Date.parse(message.createdAt) < horizon)) return "absent";
			if (data.oldestSequence === undefined) return "unreadable";
			beforeSequence = data.oldestSequence;
		}
		return "unreadable";
	} catch {
		return "unreadable";
	}
}

/** Whether the orchestrator is gone for good; undefined when that cannot be read. */
async function hasEnded(hostId: string | undefined, sessionId: string): Promise<boolean | undefined> {
	try {
		const { data } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}", {
			params: { path: { sessionId } },
		});
		return data?.session.isTerminated;
	} catch {
		return undefined;
	}
}

type Look = { known: "found" | "missing" | "unknown"; byRecord: boolean };

/**
 * Whether a sent goal arrived, reading only. The record answers for every chat.
 * A service without it is read chat by chat, as far as that can tell.
 */
async function lookUp(request: SwarmRequest & { orchestratorId: string }, current: string | undefined): Promise<Look> {
	const record = await readRecord(request);
	const replaced = current !== request.orchestratorId;
	if (record === "found") return { known: "found", byRecord: true };
	if (record === "unreadable") return { known: "unknown", byRecord: true };
	if (record === "absent") {
		// An orchestrator that lives may yet take a goal handed to another.
		const lost = !replaced || (await hasEnded(request.hostId, request.orchestratorId)) === true;
		return { known: lost ? "missing" : "unknown", byRecord: true };
	}
	const unknown: Look = { known: "unknown", byRecord: false };
	const saved = await findGoal(request, request.orchestratorId);
	let found = saved;
	// A message still queued can pass to the next orchestrator.
	if (found !== "found" && replaced && current) found = await findGoal(request, current);
	if (found === "found") return { known: "found", byRecord: false };
	if (!current || saved !== "absent" || found !== "absent") return unknown;
	return (await hasEnded(request.hostId, request.orchestratorId)) === replaced ? { known: "missing", byRecord: false } : unknown;
}

function note(key: string, request: SwarmRequest & { orchestratorId: string }, current: string | undefined, look: Look) {
	setEntry("looked", key, look.known === "missing"
		? { clientMessageId: request.clientMessageId, missing: look.byRecord || current === request.orchestratorId }
		: undefined);
}

/** Looks, on the app's own account, for a goal whose send got no answer. */
export async function checkSwarm(key: string, current: string | undefined): Promise<void> {
	const { requests, busy } = useSwarmStore.getState();
	const request = requests[key];
	if (!isOut(request) || busy[key]) return;
	const look = await lookUp(request, current);
	const now = useSwarmStore.getState();
	// Dropped, retried or settled while this was being read.
	if (now.busy[key] || now.requests[key] !== request) return;
	if (look.known === "found") arrived(key, request);
	else note(key, request, current, look);
}

/** Sends a goal known not to have arrived, to the orchestrator it is for now. */
async function resend(
	key: string,
	request: SwarmRequest & { orchestratorId: string },
	byRecord: boolean,
	readStaged: ReadStagedFile,
): Promise<SwarmStartResult> {
	const { hostId, projectId } = request;
	let target: string;
	try {
		target = await spawnOrchestrator(projectId, "new_task", false, undefined, undefined, hostId);
	} catch (error) {
		return handBack(key, request, reason(error));
	}
	const moved = target !== request.orchestratorId;
	// Never to another orchestrator on the chats' word alone.
	if (moved && !byRecord) return { status: "unconfirmed" };
	let files: OutgoingAttachment[];
	try {
		files = await Promise.all(request.files.map((file) => readStaged(request.orchestratorId, file)));
	} catch (error) {
		return handBack(key, request, reason(error));
	}
	if (!moved) return post(key, request, request.images ? await inlineImages(hostId, target, files) : []);

	const staged = await stage(hostId, target, files);
	if ("error" in staged) return handBack(key, request, staged.error);
	const images = await inlineImages(hostId, target, files);
	let text = request.text!;
	request.files.forEach((file, index) => {
		if (staged.files[index]) text = text.split(file.path).join(staged.files[index].path);
	});
	const next = { ...request, orchestratorId: target, text, files: staged.files, images: images.length > 0 };
	// A goal queued at an earlier orchestrator can have moved on while this was got ready.
	const record = await readRecord(request);
	if (record !== "absent" || !keep(key, next)) {
		release(hostId, target, staged.files);
		if (record === "found") return arrived(key, request);
		keep(key, request);
		return { status: "unconfirmed" };
	}
	release(hostId, request.orchestratorId, request.files);
	return post(key, next, images);
}

/** The person's Retry. It starts no second swarm: it sends only what is known not to have arrived. */
export async function retrySwarm(key: string, current: string | undefined, readStaged: ReadStagedFile): Promise<SwarmStartResult> {
	const { requests, busy } = useSwarmStore.getState();
	const request = requests[key];
	if (!isOut(request) || busy[key]) return { status: "ignored" };
	setEntry("busy", key, "checking");
	try {
		const look = await lookUp(request, current);
		if (look.known === "found") return arrived(key, request);
		note(key, request, current, look);
		if (look.known === "unknown" || (!look.byRecord && current !== request.orchestratorId)) return { status: "unconfirmed" };
		setEntry("busy", key, "sending");
		return await resend(key, request, look.byRecord, readStaged);
	} catch {
		return { status: "unconfirmed" };
	} finally {
		setEntry("busy", key, undefined);
	}
}

/** Removes a request whose goal is back in the box. */
export function forgetSwarmRequest(key: string) {
	keep(key, undefined);
}

/** Keeps of a goal in the box what a restart would lose: the files left there, and the text and rows until each is saved. */
export function keepSwarmRequest(key: string, request: SwarmRequest, saved: { text: boolean; workers: boolean; attached?: string[] }): SwarmRequest {
	const left = <T extends { id: string }>(files: T[]) => files.filter(({ id }) => saved.attached?.includes(id) ?? true);
	const taken = takenFiles.get(key);
	if (taken) takenFiles.set(key, left(taken));
	const next: SwarmRequest = {
		...request,
		draftText: saved.text ? "" : request.draftText,
		workers: saved.workers ? [] : request.workers,
		boxFiles: left(request.boxFiles),
		...(request.heldFiles ? { heldFiles: left(request.heldFiles) } : {}),
		back: { ...request.back, inBox: true },
	};
	// The same object while nothing changed, or each try would draw the page again.
	const kept = JSON.stringify(next) === JSON.stringify(request) ? request : next;
	keep(key, kept);
	return kept;
}

/**
 * Tries to save the box, and every box's rows, in the room of a goal that is back in it. All of it is saved and the goal
 * forgotten, or storage is left as it was: a part of it could take the room that the goal needs to be kept.
 */
export function saveInsteadOfSwarmRequest(key: string, request: SwarmRequest, saveBox: () => boolean): boolean {
	const keys = [WORKERS_STORAGE_KEY, STORAGE_KEY];
	let before: Array<string | null>;
	try {
		before = keys.map((name) => window.localStorage.getItem(name));
	} catch {
		return false;
	}
	keep(key, undefined);
	if (saveSwarmWorkers() && saveBox()) return true;
	keys.forEach((name, at) => putStored(name, before[at] ?? null));
	setEntry("requests", key, request);
	return false;
}

const discarding = new Map<string, number>();

/** Gives up on a goal the orchestrator did not get. Its files stay until Undo is gone. */
export function dropSwarmRequest(key: string) {
	const { requests, busy } = useSwarmStore.getState();
	const request = requests[key];
	if (!request || busy[key]) return;
	if (request.sessionId) forgetAwaitedSwarm(awaitedAt(request, request.sessionId));
	// In this order, and the other way round on Undo, one takes the other's room in full storage.
	keep(key, undefined);
	noteDiscardedFiles(request, Date.now() + SWARM_UNDO_MS);
	setEntry("looked", key, undefined);
	setEntry("discarded", key, request);
	discarding.set(key, window.setTimeout(() => {
		setEntry("discarded", key, undefined);
		noteDiscardedFiles(request, 0);
		release(request.hostId, request.orchestratorId, request.files);
		letGoOfBoxFiles(key, request);
	}, SWARM_UNDO_MS));
}

export function restoreSwarmRequest(key: string) {
	const request = useSwarmStore.getState().discarded[key];
	if (!request) return;
	window.clearTimeout(discarding.get(key));
	setEntry("discarded", key, undefined);
	noteDiscardedFiles(request, 0);
	keep(key, request);
}
