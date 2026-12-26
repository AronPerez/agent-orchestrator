import { fileObjectUrl, isSupportedImageAttachment, type FileAttachment } from "../hooks/useFileAttachments";
import { keepUploadsWith, readBlobAsBase64, rememberUpload, type AttachmentUpload } from "./attachment-uploads";
import { chatDraftScopeKey, loadChatSessionDraft, type ChatDraftScope } from "./chat-drafts";
import { done } from "./remote-chat-cache";

// The bytes of files New task's box shows before a workspace exists to stage them in; its saved draft names them.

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

/** Deletes every copy the saved draft no longer names, in the box or in a send still out. */
export async function pruneHeldFiles(scope: ChatDraftScope): Promise<void> {
	if (typeof indexedDB === "undefined") return;
	const prefix = chatDraftScopeKey(scope);
	try {
		const store = (await openDatabase()).transaction(STORE, "readwrite").objectStore(STORE);
		const keys = (await done(store.getAllKeys(IDBKeyRange.bound([prefix], [prefix, []])))) as [string, string][];
		const loaded = loadChatSessionDraft(scope);
		if (!loaded.ok) return;
		const { attachments, delivery } = loaded.draft.composer;
		const named = new Set([...attachments, ...(delivery?.draft?.attachments ?? [])].map(({ id }) => id));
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
