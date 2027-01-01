import { AoError } from "../../../../packages/shared/telemetry/ao-error";
import type { ConversationLocalEcho } from "../hooks/useConversation";
import type { DelegateTaskBody, LaunchReplay } from "../components/TaskComposer";
import type { LaunchSettings } from "../components/chat/LaunchSettingsBar";
import { loadChatSessionDraft } from "./chat-drafts";
import { done } from "./remote-chat-cache";

export type PendingLaunch = {
	clientMessageId: string;
	projectId: string;
	replay: LaunchReplay;
	settings: LaunchSettings;
	terminal?: 1;
	/** It went to Cloud, which this computer's service knows nothing about. */
	cloud?: 1;
	opening?: ConversationLocalEcho;
};

type DraftOwner = { sessionId: string; incarnation: string };
/** What a task first asked the service for, by request id, and whether a later try under that id asked for something else. */
type SentRequests = Record<string, { request: string; changed?: true }>;
const sentRequestsKey = (hostKey: string) => `ao.newTask.sentRequests.v1:${hostKey}`;

/** Only those the draft can still send again: a used up id takes its request along. */
export function readSentRequests(hostKey: string, owner: DraftOwner): SentRequests {
	try {
		const { ok, draft: { composer, unsent } } = loadChatSessionDraft(owner);
		const ids = [composer.delivery?.clientMessageId, composer.requestId, unsent?.clientMessageId];
		const all = Object.entries(JSON.parse(window.localStorage.getItem(sentRequestsKey(hostKey)) ?? "{}") as SentRequests);
		return Object.fromEntries(all.filter(([id]) => !ok || ids.includes(id)));
	} catch {
		return {};
	}
}

/** Lets go of used up ones, and notes a send as it leaves. The draft itself compares text and files, so they are left out. */
export function keepSentRequests(hostKey: string, owner: DraftOwner, id?: string, body?: object): void {
	const sent = readSentRequests(hostKey, owner);
	if (id) {
		// A try that differs only in Chat or Terminal is a repeat here, while the service counts the mode and refuses it.
		const apart = ["clientRequestId", "taskPreparation", "attachments", "brief", "prompt", "displayName", "mode"];
		// The service reads an empty value as none, except for effort.
		const request = JSON.stringify(body, (key, value: unknown) => apart.includes(key) || value === false || value === "" && key !== "effort" ? undefined : value);
		const first = sent[id] ?? { request };
		sent[id] = first.request === request ? first : { ...first, changed: true };
	}
	try {
		window.localStorage.setItem(sentRequestsKey(hostKey), JSON.stringify(sent));
	} catch {
		// Without it, a try with another goal or setting counts as a repeat.
	}
}

export type TerminalLaunchRequest = {
	version: 1;
	hostKey: string;
	owner: DraftOwner;
	clientMessageId: string;
	projectId: string;
	launch: PendingLaunch;
	body: DelegateTaskBody;
};

const STORE = "requests";
let database: Promise<IDBDatabase> | undefined;

function openDatabase(): Promise<IDBDatabase> {
	database ??= new Promise<IDBDatabase>((resolve, reject) => {
		const request = indexedDB.open("ao-new-task-terminal-requests", 1);
		request.onupgradeneeded = () => request.result.createObjectStore(STORE, { keyPath: ["hostKey", "clientMessageId"] });
		request.onsuccess = () => {
			request.result.onversionchange = () => {
				request.result.close();
				database = undefined;
			};
			resolve(request.result);
		};
		request.onerror = () => {
			database = undefined;
			reject(request.error);
		};
	}).catch((error) => {
		database = undefined;
		throw error;
	});
	return database;
}

function committed(transaction: IDBTransaction): Promise<void> {
	return new Promise((resolve, reject) => {
		transaction.oncomplete = () => resolve();
		transaction.onabort = transaction.onerror = () => reject(transaction.error ?? new AoError("TERMINAL_REQUEST_TRANSACTION_FAILED", "Terminal request transaction failed"));
	});
}

function object(value: unknown): value is Record<string, unknown> {
	return value !== null && typeof value === "object" && !Array.isArray(value);
}

export function isTerminalLaunch(value: unknown): value is PendingLaunch {
	return object(value) && value.terminal === 1 && typeof value.clientMessageId === "string" && Boolean(value.clientMessageId) &&
		typeof value.projectId === "string" && Boolean(value.projectId) && object(value.replay) && value.replay.mode === "tui" &&
		"branch" in value.replay && (value.replay.branch === null || typeof value.replay.branch === "string") &&
		object(value.settings) && typeof value.settings.harness === "string" && typeof value.settings.projectId === "string" &&
		object(value.settings.settings) && Array.isArray(value.settings.models) && object(value.opening) &&
		value.opening.clientMessageId === value.clientMessageId && typeof value.opening.text === "string" && typeof value.opening.createdAt === "string";
}

function validRequest(value: unknown, hostKey: string, owner: DraftOwner, id: string): value is TerminalLaunchRequest {
	if (!object(value) || value.version !== 1 || value.hostKey !== hostKey || value.clientMessageId !== id ||
		!object(value.owner) || value.owner.sessionId !== owner.sessionId || value.owner.incarnation !== owner.incarnation ||
		typeof value.projectId !== "string" || !value.projectId || !isTerminalLaunch(value.launch) || !object(value.body)) return false;
	const { launch, body } = value;
	if (launch.clientMessageId !== id || launch.projectId !== value.projectId || (launch.settings.hostId ?? "local") !== hostKey ||
		body.clientRequestId !== id || body.projectId !== value.projectId ||
		body.mode !== "tui" || typeof body.brief !== "string") return false;
	const strings = ["clientRequestId", "projectId", "brief", "branch", "agent", "model", "effort", "mode", "approvalMode", "accountId", "taskPreparation", "autoCompactWindow", "goal", "managerSessionId", "folder"];
	if (Object.keys(body).some((key) => !strings.includes(key) && !["fastMode", "timeboxSeconds", "attachments"].includes(key)) ||
		strings.some((key) => body[key] !== undefined && typeof body[key] !== "string") ||
		(body.fastMode !== undefined && typeof body.fastMode !== "boolean") ||
		(body.approvalMode !== undefined && !["default", "accept-edits", "auto", "bypass-permissions"].includes(body.approvalMode as string)) ||
		(body.autoCompactWindow !== undefined && !["200k", "500k", "1m", "off"].includes(body.autoCompactWindow as string)) ||
		(body.goal === undefined) !== (body.timeboxSeconds === undefined) ||
		(body.timeboxSeconds !== undefined && (!Number.isSafeInteger(body.timeboxSeconds) || (body.timeboxSeconds as number) <= 0))) return false;
	for (const key of ["agent", "effort", "approvalMode", "goal", "timeboxSeconds", "folder"]) {
		if (body[key] !== (launch.replay as Record<string, unknown>)[key]) return false;
	}
	for (const key of ["model", "accountId", "fastMode", "autoCompactWindow", "managerSessionId"]) {
		if (body[key] !== ((launch.replay as Record<string, unknown>)[key] || undefined)) return false;
	}
	if (body.branch !== (launch.replay.branch ?? undefined)) return false;
	return body.attachments === undefined || Array.isArray(body.attachments) && body.attachments.every((attachment) =>
		object(attachment) && Object.keys(attachment).every((key) => ["mimeType", "data", "uploadId"].includes(key)) &&
		typeof attachment.mimeType === "string" && Boolean(attachment.mimeType) &&
		((typeof attachment.data === "string" && Boolean(attachment.data) && attachment.uploadId === undefined) ||
			(typeof attachment.uploadId === "string" && Boolean(attachment.uploadId) && attachment.data === undefined)));
}

export async function readTerminalLaunchRequest(hostKey: string, owner: DraftOwner, id: string): Promise<TerminalLaunchRequest | undefined> {
	const transaction = (await openDatabase()).transaction(STORE);
	const complete = committed(transaction);
	const [value] = await Promise.all([done(transaction.objectStore(STORE).get([hostKey, id])), complete]);
	if (value === undefined) return undefined;
	if (!validRequest(value, hostKey, owner, id)) throw new AoError("TERMINAL_REQUEST_SAVED_INVALID", "Invalid saved Terminal request");
	return value;
}

export async function writeTerminalLaunchRequest(request: TerminalLaunchRequest): Promise<void> {
	if (!validRequest(request, request.hostKey, request.owner, request.clientMessageId)) throw new AoError("TERMINAL_REQUEST_INVALID", "Invalid Terminal request");
	const transaction = (await openDatabase()).transaction(STORE, "readwrite");
	const complete = committed(transaction);
	try {
		transaction.objectStore(STORE).put(request);
	} catch (error) {
		transaction.abort();
		await complete.catch(() => undefined);
		throw error;
	}
	await complete;
	const saved = await readTerminalLaunchRequest(request.hostKey, request.owner, request.clientMessageId);
	if (JSON.stringify(saved) !== JSON.stringify(request)) throw new AoError("TERMINAL_REQUEST_SAVE_FAILED", "Terminal request was not saved");
}

export async function pruneTerminalLaunchRequests(hostKey: string, protectedIds: () => readonly string[] | undefined): Promise<void> {
	const transaction = (await openDatabase()).transaction(STORE, "readwrite");
	const complete = committed(transaction);
	const cursor = transaction.objectStore(STORE).openKeyCursor(IDBKeyRange.bound([hostKey], [hostKey, []]));
	cursor.onsuccess = () => {
		const entry = cursor.result;
		if (!entry) return;
		const keep = protectedIds();
		if (!keep) {
			transaction.abort();
			return;
		}
		const [, id] = entry.primaryKey as [string, string];
		if (!keep.includes(id)) transaction.objectStore(STORE).delete(entry.primaryKey);
		entry.continue();
	};
	await complete;
}
