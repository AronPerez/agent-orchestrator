import { create } from "zustand";
import { isSupportedImageAttachment } from "../../hooks/useFileAttachments";
import { agentLabel } from "../../lib/agent-options";
import { apiErrorMessage } from "../../lib/api-client";
import { toWireAttachments, type OutgoingAttachment } from "../../lib/attachment-uploads";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST } from "../../lib/hosts";
import { spawnOrchestrator } from "../../lib/spawn-orchestrator";
import { proseBesideImages, withAttachmentReferences } from "../chat/messageAttachments";

// A swarm is one goal message to the project's orchestrator. This module owns
// that message: what it says, that it is sent once, and what is known about it.

export type SwarmWorker = { agent: string; task: string };

/** A file in the message box. `path` is how the goal text names it today. */
export type SwarmFile = { path?: string; mimeType: string; read: () => Promise<OutgoingAttachment> };

export type SwarmStart = {
	hostId?: string;
	projectId: string;
	/** The chat it was asked from; absent on New task. */
	sessionId?: string;
	goal: string;
	/** The writing box's text at this press, so only that text is cleared. */
	draftText: string;
	/** The files the box holds at this press, so only those are cleared. */
	boxFileIds?: string[];
	workers: SwarmWorker[];
	files: SwarmFile[];
	/** Asked before an orchestrator is started; what it throws stops the send. */
	confirm?: () => Promise<void>;
};

export type SwarmRequest = {
	projectId: string;
	hostId?: string;
	/** The chat it was asked from; absent on New task. */
	sessionId?: string;
	/** The recipient, which in the orchestrator's own chat is `sessionId` too. */
	orchestratorId: string;
	clientMessageId: string;
	/** Exactly what was sent. */
	text: string;
	draftText: string;
	workers: SwarmWorker[];
	/** Files staged for this message, released if it is refused or dropped. */
	paths: string[];
	/** The message box's own files that went with it, to take out of the box once confirmed. */
	boxFileIds?: string[];
	createdAt: string;
	confirmed?: boolean;
};

export type SwarmStartResult =
	| { status: "sent" }
	| { status: "unconfirmed" }
	| { status: "ignored" }
	| { status: "refused"; error?: string };

export type SwarmCheckResult = "sent" | "missing" | "unknown";

/** What the person asked for, kept until the orchestrator has the goal. */
export type SwarmPlan = { workers: SwarmWorker[]; error?: string };

/** New task's swarm for one project on one computer, or one chat's. */
export function swarmKey(hostId: string | undefined, projectId: string, sessionId?: string): string {
	const project = `${hostId ?? LOCAL_HOST}:${projectId}`;
	return sessionId ? `${project}:${sessionId}` : project;
}

type SwarmState = {
	/** By swarmKey, one request each, kept across restarts. */
	requests: Record<string, SwarmRequest>;
	/** Presses still on their way, from before anything is saved. */
	sending: Record<string, true>;
	/** For this run of the app. */
	plans: Record<string, SwarmPlan>;
	/** Message boxes with Swarm on, by their draft's id, kept across restarts with the drafts. */
	on: Record<string, true>;
};

const STORAGE_KEY = "ao.newTask.swarm.v1";
const ON_STORAGE_KEY = "ao.swarm.on.v1";
const SEND_ANSWER_TIMEOUT_MS = 60_000;
// Images travel inside the request, which takes far longer to upload over a slow link.
const SEND_IMAGES_ANSWER_TIMEOUT_MS = 10 * 60_000;
const MAX_INLINE_IMAGE_BYTES = 10 * 1024 * 1024;
const MAX_INLINE_IMAGES_BYTES = 25 * 1024 * 1024;
const CHECK_PAGE_SIZE = 200;
const CHECK_MAX_PAGES = 10;
// The goal is no older than the press. Reading back this much further covers two computers' clocks differing.
const CHECK_CLOCK_MARGIN_MS = 10 * 60 * 1000;

function load(): Record<string, SwarmRequest> {
	try {
		const stored: unknown = JSON.parse(window.localStorage.getItem(STORAGE_KEY) ?? "{}");
		if (!stored || typeof stored !== "object") return {};
		return Object.fromEntries(
			Object.entries(stored as Record<string, Partial<SwarmRequest>>).filter(
				(entry): entry is [string, SwarmRequest] =>
					[entry[1]?.projectId, entry[1]?.orchestratorId, entry[1]?.clientMessageId, entry[1]?.text, entry[1]?.createdAt]
						.every((value) => typeof value === "string") && Array.isArray(entry[1]?.paths),
			),
		);
	} catch {
		return {};
	}
}

function loadOn(): Record<string, true> {
	try {
		const stored: unknown = JSON.parse(window.localStorage.getItem(ON_STORAGE_KEY) ?? "[]");
		return Array.isArray(stored) ? Object.fromEntries(stored.map((id) => [String(id), true as const])) : {};
	} catch {
		return {};
	}
}

export const useSwarmStore = create<SwarmState>(() => ({ requests: load(), sending: {}, plans: {}, on: loadOn() }));

export function setSwarmOn(draftId: string, value: boolean) {
	if (Boolean(useSwarmStore.getState().on[draftId]) === value) return;
	const on = { ...useSwarmStore.getState().on };
	if (value) on[draftId] = true;
	else delete on[draftId];
	useSwarmStore.setState({ on });
	try {
		window.localStorage.setItem(ON_STORAGE_KEY, JSON.stringify(Object.keys(on)));
	} catch {
		// Off again after a restart, with the text still in the box.
	}
}

/** Stores the request, reporting whether it would survive a restart. */
function keep(key: string, request: SwarmRequest | undefined): boolean {
	const requests = { ...useSwarmStore.getState().requests };
	if (request) requests[key] = request;
	else delete requests[key];
	useSwarmStore.setState({ requests });
	try {
		const value = JSON.stringify(requests);
		window.localStorage.setItem(STORAGE_KEY, value);
		return window.localStorage.getItem(STORAGE_KEY) === value;
	} catch {
		return false;
	}
}

function setEntry<K extends "sending" | "plans">(field: K, key: string, value: SwarmState[K][string] | undefined) {
	const next = { ...useSwarmStore.getState()[field] };
	if (value) next[key] = value;
	else delete next[key];
	useSwarmStore.setState({ [field]: next } as Partial<SwarmState>);
}

export function setSwarmPlan(key: string, plan: SwarmPlan | undefined) {
	setEntry("plans", key, plan);
}

function release(hostId: string | undefined, sessionId: string, paths: string[]) {
	if (paths.length === 0) return;
	// Best effort: an unreleased draft lease expires on its own.
	void Promise.resolve()
		.then(() => clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/attachments/leases", {
			params: { path: { sessionId } },
			body: { release: paths },
		}))
		.catch(() => undefined);
}

function requestedWorkers(workers: SwarmWorker[]): string {
	if (workers.length === 0) return "";
	// Read by the orchestrator's agent, not shown as interface text.
	const lines = workers.map((worker, index) =>
		`${index + 1}. ${agentLabel(worker.agent)}: ${worker.task.trim().replace(/\n/g, "\n   ")}`);
	return ["Requested workers (you may change them):", ...lines].join("\n");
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

const refused = (error: unknown): SwarmStartResult => ({
	status: "refused",
	error: error instanceof Error ? error.message : undefined,
});

async function deliver(key: string, start: SwarmStart): Promise<SwarmStartResult> {
	const { hostId, projectId } = start;
	let orchestratorId = "";
	let paths: string[] = [];
	let text: string;
	let images: Awaited<ReturnType<typeof inlineImages>>;
	try {
		await start.confirm?.();
		orchestratorId = await spawnOrchestrator(projectId, "new_task", false, undefined, undefined, hostId);
		const files = await Promise.all(start.files.map((file) => file.read()));
		if (files.length > 0) {
			const { data, error } = await clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/attachments", {
				params: { path: { sessionId: orchestratorId } },
				body: { attachments: await toWireAttachments(files, hostId), draft: true },
			});
			if (error) return { status: "refused", error: apiErrorMessage(error) };
			paths = data?.paths ?? [];
		}
		images = await inlineImages(hostId, orchestratorId, files);
		let goal = start.goal;
		start.files.forEach((file, index) => {
			if (file.path && paths[index]) goal = goal.split(file.path).join(paths[index]);
		});
		// The file list goes last: the chat reads it back off the end of a message.
		text = withAttachmentReferences(
			[proseBesideImages(goal.trim(), paths), requestedWorkers(start.workers)].filter(Boolean).join("\n\n"),
			paths,
		);
	} catch (error) {
		release(hostId, orchestratorId, paths);
		return refused(error);
	}

	const request: SwarmRequest = {
		projectId,
		...(hostId ? { hostId } : {}),
		...(start.sessionId ? { sessionId: start.sessionId } : {}),
		...(start.boxFileIds?.length ? { boxFileIds: start.boxFileIds } : {}),
		orchestratorId,
		clientMessageId: `ao-task-${crypto.randomUUID()}`,
		text,
		draftText: start.draftText,
		workers: start.workers,
		paths,
		createdAt: new Date().toISOString(),
	};
	// Nothing is sent unless a restart would still know it was.
	if (!keep(key, request)) {
		keep(key, undefined);
		release(hostId, orchestratorId, paths);
		return { status: "refused" };
	}
	try {
		const { data, error, response } = await clientForSessionHost(hostId).POST("/api/v1/sessions/{sessionId}/conversation/messages", {
			params: { path: { sessionId: orchestratorId } },
			body: {
				text,
				clientMessageId: request.clientMessageId,
				// For the service's swarm record: where the person asked.
				...(start.sessionId ? { startedInSessionId: start.sessionId } : { startedFrom: "new_task" }),
				...(images.length > 0 ? { attachments: images } : {}),
			},
			...(images.length > 0 ? { headers: { "X-AO-Attachment-Upload": "1" } } : {}),
			signal: AbortSignal.timeout(images.length > 0 ? SEND_IMAGES_ANSWER_TIMEOUT_MS : SEND_ANSWER_TIMEOUT_MS),
		});
		if (!error && data) {
			keep(key, { ...request, confirmed: true });
			return { status: "sent" };
		}
		// A 4xx other than a timeout means the daemon did not take the message.
		if (response.status >= 400 && response.status < 500 && response.status !== 408) {
			keep(key, undefined);
			release(hostId, orchestratorId, paths);
			return { status: "refused", error: apiErrorMessage(error) };
		}
		return { status: "unconfirmed" };
	} catch {
		return { status: "unconfirmed" };
	}
}

/** One press, at most one send: a press while another is pending or kept does nothing. */
export async function startSwarm(start: SwarmStart): Promise<SwarmStartResult> {
	const key = swarmKey(start.hostId, start.projectId, start.sessionId);
	const { requests, sending } = useSwarmStore.getState();
	if (sending[key] || requests[key]) return { status: "ignored" };
	setEntry("sending", key, true);
	setSwarmPlan(key, { workers: start.workers });
	try {
		const result = await deliver(key, start);
		if (result.status === "sent") setSwarmPlan(key, undefined);
		if (result.status === "refused") setSwarmPlan(key, { workers: start.workers, error: result.error ?? "" });
		return result;
	} finally {
		setEntry("sending", key, undefined);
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
async function hasEnded(request: SwarmRequest): Promise<boolean | undefined> {
	try {
		const { data } = await clientForSessionHost(request.hostId).GET("/api/v1/sessions/{sessionId}", {
			params: { path: { sessionId: request.orchestratorId } },
		});
		return data?.session.isTerminated;
	} catch {
		return undefined;
	}
}

/**
 * Looks for the kept message in the orchestrator's chat, where a queued message
 * is listed too. Reads only.
 *
 * "missing" is the one answer that lets the person drop the request. It needs
 * the whole chat read without the message, and either the same orchestrator
 * still holding the project, or an ended one whose replacement's chat was read
 * as well: a message still queued can pass to the next orchestrator.
 */
export async function checkSwarm(key: string, currentOrchestratorId?: string): Promise<SwarmCheckResult> {
	const { requests, sending } = useSwarmStore.getState();
	const request = requests[key];
	if (!request || sending[key]) return "unknown";
	const replaced = Boolean(currentOrchestratorId && currentOrchestratorId !== request.orchestratorId);
	const saved = await findGoal(request, request.orchestratorId);
	let found = saved;
	if (found !== "found" && replaced) found = await findGoal(request, currentOrchestratorId!);
	// The request may have been dropped while the chat was being read.
	if (useSwarmStore.getState().requests[key]?.clientMessageId !== request.clientMessageId) return "unknown";
	if (found === "found") {
		keep(key, { ...request, confirmed: true });
		setSwarmPlan(key, undefined);
		return "sent";
	}
	if (!currentOrchestratorId || saved !== "absent" || found !== "absent") return "unknown";
	return (await hasEnded(request)) === replaced ? "missing" : "unknown";
}

/** Removes a confirmed request; its files belong to the sent message. */
export function forgetSwarmRequest(key: string) {
	keep(key, undefined);
}

/** Gives up on a request the orchestrator did not get, freeing its staged files. */
export function dropSwarmRequest(key: string) {
	const request = useSwarmStore.getState().requests[key];
	if (!request) return;
	keep(key, undefined);
	setSwarmPlan(key, { workers: request.workers ?? [] });
	release(request.hostId, request.orchestratorId, request.paths);
}
