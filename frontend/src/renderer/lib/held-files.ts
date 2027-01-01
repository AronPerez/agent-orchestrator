import { fileObjectUrl, forgetStagedPaths, isSupportedImageAttachment, type FileAttachment } from "../hooks/useFileAttachments";
import { keepUploadsWith, readBlobAsBase64, rememberUpload, type AttachmentUpload } from "./attachment-uploads";
import { removeInlineImagePath, splitInlineImagePaths } from "../components/chat/messageAttachments";
import { chatDraftScopeKey, heldPictureKey, loadChatSessionDraft, newTaskBoxText, writeChatAttachments, writeChatComposerText, type ChatDraftScope } from "./chat-drafts";
import { isCloudAttachmentReference } from "./cloud-attachment-reference";
import { done } from "./remote-chat-cache";

// The bytes of the files in New task's box; its saved draft names them. A file attached before a workspace exists is
// sent from here, and one staged in a workspace comes back from here once that workspace is gone.

type HeldFile = {
	scope: string;
	id: string;
	file: File;
	/** Its bytes travel inside the request; a retry must send them the same way. */
	inline: boolean;
	upload?: AttachmentUpload;
};

const STORE = "files";
let database: Promise<IDBDatabase> | undefined;

function openDatabase(): Promise<IDBDatabase> {
	database ??= new Promise<IDBDatabase>((resolve, reject) => {
		const request = indexedDB.open("ao-new-task-files", 1);
		request.onupgradeneeded = () => request.result.createObjectStore(STORE, { keyPath: ["scope", "id"] });
		request.onsuccess = () => {
			request.result.onclose = () => { database = undefined; };
			resolve(request.result);
		};
		request.onerror = () => reject(request.error);
	}).catch((error) => {
		database = undefined;
		throw error;
	});
	return database;
}

function committed(transaction: IDBTransaction): Promise<void> {
	return new Promise((resolve, reject) => {
		transaction.oncomplete = () => resolve();
		transaction.onabort = () => reject(transaction.error);
	});
}

const keyOf = (scope: ChatDraftScope, id: string) => JSON.stringify([chatDraftScopeKey(scope), id]);
const saved = new Set<string>();
const saving = new Set<string>();
const heldAs = new WeakMap<Blob, [scope: string, id: string]>();
// By file id, the prepared workspace it was staged in. A reload forgets it, and starts another workspace.
const stagedIn = new Map<string, string>();
// The files of messages kept outside the drafts, which may still come back to a box.
let keptElsewhere: () => string[] = () => [];
// By scope, which prepared workspaces the box on screen can use.
const usableIn = new Map<string, (preparation: string) => boolean>();

keepUploadsWith(async (file, upload) => {
	const key = heldAs.get(file);
	if (!key) return;
	try {
		const transaction = (await openDatabase()).transaction(STORE, "readwrite");
		const store = transaction.objectStore(STORE);
		await Promise.all([committed(transaction), done(store.get(key)).then((held?: HeldFile) => held && store.put({ ...held, upload }))]);
	} catch {
		// A retry after a reload then uploads the file again.
	}
});

/** Has the copies of these files kept too. */
export function keepHeldFilesOf(ids: () => string[]): void {
	keptElsewhere = ids;
}

function fileOf({ file, data, name, mimeType }: FileAttachment): File | undefined {
	if (file) return file;
	return data ? new File([Uint8Array.from(atob(data), (char) => char.charCodeAt(0))], name, { type: mimeType }) : undefined;
}

/** Copies files into the store, all or none. Reports whether a reload would still have them. */
export async function saveHeldFiles(scope: ChatDraftScope, files: readonly FileAttachment[]): Promise<boolean> {
	if (typeof indexedDB === "undefined") return true;
	const keys = files.map((file) => keyOf(scope, file.id));
	for (const key of keys) saving.add(key);
	try {
		const transaction = (await openDatabase()).transaction(STORE, "readwrite");
		const complete = committed(transaction);
		for (const attachment of files) {
			const file = fileOf(attachment);
			if (!file) continue;
			heldAs.set(file, [chatDraftScopeKey(scope), attachment.id]);
			transaction.objectStore(STORE).put({ scope: chatDraftScopeKey(scope), id: attachment.id, file, inline: Boolean(attachment.data) } satisfies HeldFile);
		}
		await complete;
		for (const key of keys) saved.add(key);
		return true;
	} catch {
		return false;
	} finally {
		for (const key of keys) saving.delete(key);
	}
}

export function heldFileSaved(scope: ChatDraftScope, id: string): boolean {
	return typeof indexedDB === "undefined" || saved.has(keyOf(scope, id));
}

/** Gives named files their bytes back. A file whose copy is missing is left out. */
export async function readHeldFiles(scope: ChatDraftScope, files: readonly FileAttachment[]): Promise<FileAttachment[]> {
	if (typeof indexedDB === "undefined") return [];
	try {
		const store = (await openDatabase()).transaction(STORE).objectStore(STORE);
		const stored = await Promise.all(files.map((file) => done(store.get([chatDraftScopeKey(scope), file.id])) as Promise<HeldFile | undefined>));
		const read = await Promise.all(files.map(async (attachment, index): Promise<FileAttachment[]> => {
			const held = stored[index];
			if (!held || held.file.size !== attachment.bytes) return [];
			const { file } = held;
			const data = held.inline ? await readBlobAsBase64(file).catch(() => undefined) : undefined;
			if (held.inline && !data) return [];
			heldAs.set(file, [held.scope, held.id]);
			if (held.upload) rememberUpload(file, held.upload);
			saved.add(keyOf(scope, attachment.id));
			const dataUrl = !isSupportedImageAttachment(attachment.mimeType) ? undefined
				: data ? `data:${attachment.mimeType};base64,${data}` : fileObjectUrl(file);
			return [{ ...attachment, file, data, dataUrl }];
		}));
		return read.flat();
	} catch {
		return [];
	}
}

export function noteStagedIn(preparation: string, files: readonly FileAttachment[]): void {
	for (const { id } of files) stagedIn.set(id, preparation);
}

/** Whether the box can use this prepared workspace. It may have moved to another project while a file was copied there. */
export function canUseStagedIn(scope: ChatDraftScope, preparation: string): boolean {
	return usableIn.get(chatDraftScopeKey(scope))?.(preparation) ?? true;
}

const isLost = (id: string, path: string | undefined, isAlive: (preparation: string) => boolean) =>
	Boolean(path) && !isCloudAttachmentReference(path) && !isAlive(stagedIn.get(id) ?? "");

/**
 * Turns the draft's files whose prepared workspace is gone, or is another project's, into held ones, before a box shows
 * them: the box reads them back from their copies. A picture written into the text keeps its place in the box. A send
 * still out is left as it went.
 */
export function releaseLostStagedFiles(scope: ChatDraftScope, isAlive: (preparation: string) => boolean): void {
	usableIn.set(chatDraftScopeKey(scope), isAlive);
	const loaded = loadChatSessionDraft(scope);
	if (!loaded.ok || loaded.draft.composer.delivery) return;
	const { attachments } = loaded.draft.composer;
	const lost = attachments.filter(({ id, path }) => isLost(id, path, isAlive));
	if (lost.length === 0) return;
	if (!writeChatAttachments(scope, attachments.map((file) => lost.includes(file) ? { ...file, path: "" } : file)).ok) return;
	forgetStagedPaths(chatDraftScopeKey(scope), new Set(lost.map(({ id }) => id)));
	writeChatComposerText(scope, lost.reduce((rest, { id, path }) =>
		splitInlineImagePaths(rest, (candidate) => candidate === path).map((part) => part.text ?? heldPictureKey(id)).join(""), newTaskBoxText(loaded.draft.composer)));
}

/** Does the same to a message on its way back into a box already open: its workspace may have gone while it was out. */
export function releaseLostReturn(scope: ChatDraftScope, text: string, files: readonly FileAttachment[]): { text: string; files: FileAttachment[] } {
	const isAlive = usableIn.get(chatDraftScopeKey(scope)) ?? (() => true);
	let rest = text;
	const released = files.map((file) => {
		if (!isLost(file.id, file.stagedPath, isAlive)) return file;
		rest = removeInlineImagePath(rest, file.stagedPath!);
		return { ...file, stagedPath: undefined };
	});
	return { text: rest, files: released };
}

/**
 * Deletes every copy that neither the saved draft names, in the box or in a send still out or unanswered, nor a message
 * kept elsewhere that can still come back.
 */
export async function pruneHeldFiles(scope: ChatDraftScope): Promise<void> {
	if (typeof indexedDB === "undefined") return;
	const prefix = chatDraftScopeKey(scope);
	try {
		const store = (await openDatabase()).transaction(STORE, "readwrite").objectStore(STORE);
		const keys = (await done(store.getAllKeys(IDBKeyRange.bound([prefix], [prefix, []])))) as [string, string][];
		const loaded = loadChatSessionDraft(scope);
		if (!loaded.ok) return;
		const { unsent, composer: { attachments, delivery } } = loaded.draft;
		const drafted = [...attachments, ...(delivery?.draft?.attachments ?? []), ...(unsent?.draft?.attachments ?? [])].map(({ id }) => id);
		const named = new Set([...drafted, ...keptElsewhere()]);
		for (const key of keys) {
			const held = keyOf(scope, key[1]);
			if (named.has(key[1]) || saving.has(held)) continue;
			store.delete(key);
			saved.delete(held);
		}
	} catch {
		// The next change to the box, or the next visit, deletes them.
	}
}
