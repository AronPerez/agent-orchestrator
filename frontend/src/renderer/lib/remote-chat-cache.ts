import type { InfiniteData, QueryClient, QueryKey } from "@tanstack/react-query";
import { useSyncExternalStore } from "react";
import type { ConversationSnapshot } from "../types/conversation";

// What a remote host showed last: its project, session and automation lists and the
// live page of each chat. It shows at once after a restart, also while the host connects or
// is offline, and fresh reads replace it. Renderer IndexedDB is in Electron
// userData, which main.ts pins under ~/.ao/electron.
// ponytail: whole live page per chat, newest MAX_CHATS kept; trim items if pages grow large.

const DB_NAME = "ao-remote-chats";
const STORE = "pages";
const MAX_CHATS = 50;
const WRITE_DELAY_MS = 1_000;

/** An automation edit, which shows in the list before the host has confirmed it. */
export const AUTOMATION_UPDATE_MUTATION_KEY = ["automation-update"] as const;

type Entry = { key: string; hostId: string; queryKey: QueryKey; savedAt: number; data: unknown };

// When each host last answered a read of its project or session list. Local writes to those lists (an optimistic
// change or its rollback) also move a query's dataUpdatedAt, so it cannot say when the host answered.
const ANSWERED_KEY = "ao.remoteHostAnsweredAt";
const answeredAt = readAnsweredAt();
const answerListeners = new Set<() => void>();
let answeredWrite: ReturnType<typeof setTimeout> | undefined;

function answerStorage(): Storage | undefined {
	try {
		return typeof localStorage === "undefined" ? undefined : localStorage;
	} catch {
		return undefined;
	}
}

function readAnsweredAt(): Map<string, number> {
	try {
		const saved: unknown = JSON.parse(answerStorage()?.getItem(ANSWERED_KEY) ?? "{}");
		return new Map(Object.entries(saved as Record<string, unknown>).filter((entry): entry is [string, number] => typeof entry[1] === "number"));
	} catch {
		return new Map();
	}
}

function answersChanged(): void {
	for (const listener of answerListeners) listener();
	const storage = answerStorage();
	if (!storage || answeredWrite) return;
	answeredWrite = setTimeout(() => {
		answeredWrite = undefined;
		try {
			storage.setItem(ANSWERED_KEY, JSON.stringify(Object.fromEntries(answeredAt)));
		} catch {
			// A time that cannot be saved shows again after the host's next answer.
		}
	}, WRITE_DELAY_MS);
}

export function noteRemoteHostAnswered(hostId: string, at = Date.now()): void {
	if ((answeredAt.get(hostId) ?? 0) >= at) return;
	answeredAt.set(hostId, at);
	answersChanged();
}

function forgetRemoteHostAnswer(hostId: string): void {
	if (answeredAt.delete(hostId)) answersChanged();
}

function subscribeAnswers(listener: () => void): () => void {
	answerListeners.add(listener);
	return () => answerListeners.delete(listener);
}

export function useRemoteHostAnsweredAt(hostId: string): number | undefined {
	return useSyncExternalStore(subscribeAnswers, () => answeredAt.get(hostId));
}

let database: Promise<IDBDatabase> | undefined;

function openDatabase(): Promise<IDBDatabase> {
	database ??= new Promise((resolve, reject) => {
		const request = indexedDB.open(DB_NAME, 1);
		request.onupgradeneeded = () => request.result.createObjectStore(STORE, { keyPath: "key" });
		request.onsuccess = () => resolve(request.result);
		request.onerror = () => reject(request.error);
	});
	return database;
}

export function done<T>(request: IDBRequest<T>): Promise<T> {
	return new Promise((resolve, reject) => {
		request.onsuccess = () => resolve(request.result);
		request.onerror = () => reject(request.error);
	});
}

/** The host of a query worth keeping: a chat, or the host's project, session or automation list. */
function cachedHost(key: QueryKey): string | undefined {
	if (typeof key[1] !== "string") return undefined;
	if (key[0] === "remote-automations" && key.length === 2) return key[1];
	if (key.length !== 3) return undefined;
	if (key[0] === "remote-conversation" && typeof key[2] === "string") return key[1];
	if (key[0] === "remote-workspaces" && (key[2] === "projects" || key[2] === "sessions")) return key[1];
	return undefined;
}

const isChat = (key: QueryKey) => key[0] === "remote-conversation";
const isAutomationList = (key: QueryKey) => key[0] === "remote-automations";

// The disk holds what a host said, so an edit it has not answered waits.
function unconfirmed(queryClient: QueryClient, key: QueryKey): boolean {
	return isAutomationList(key) && queryClient.isMutating({
		mutationKey: AUTOMATION_UPDATE_MUTATION_KEY,
		predicate: (mutation) => (mutation.state.variables as { host?: string } | undefined)?.host === key[1],
	}) > 0;
}

// A webhook automation's key starts it with no other credential, so it stays with
// the host that issued it and is read again when the host answers.
function diskCopy(key: QueryKey, data: unknown): unknown {
	return isAutomationList(key) ? (data as { hookKey?: string }[]).map(({ hookKey: _hookKey, ...automation }) => automation) : data;
}

function removeObservedQueries(queryClient: QueryClient, queryKey: QueryKey, exact = false): void {
	const filters = { queryKey, exact };
	// Reset before eviction so mounted observers release history too. Calling
	// resetQueries instead would also refetch active observers during cleanup.
	for (const query of queryClient.getQueryCache().findAll(filters)) query.reset();
	queryClient.removeQueries(filters);
}

// These queries share the host's access lifetime and are dropped from memory with it.
// Of them only the automation list is also written to disk (see cachedHost).
function memoryHost(key: QueryKey): string | undefined {
	if (typeof key[1] !== "string") return undefined;
	if ((key[0] === "project" && key.length === 3) || key[0] === "project-avatar" || key[0] === "remote-automations" || key[0] === "automation-capability" || key[0] === "remote-connectors") return key[1];
	return undefined;
}

// Data read from disk or already written is not written again.
const saved = new WeakSet<object>();

let loaded = false;

/**
 * Keeps the cache to the configured hosts. The first call also shows what the disk
 * holds; a query already in memory keeps its own data.
 */
export async function syncRemoteCache(queryClient: QueryClient, hostIds: string[]): Promise<void> {
	const hosts = new Set(hostIds);
	for (const hostId of [...answeredAt.keys()]) if (!hosts.has(hostId)) forgetRemoteHostAnswer(hostId);
	for (const query of queryClient.getQueryCache().findAll()) {
		const host = cachedHost(query.queryKey) ?? memoryHost(query.queryKey);
		if (host && !hosts.has(host)) {
			if (memoryHost(query.queryKey)) removeObservedQueries(queryClient, query.queryKey, true);
			else queryClient.removeQueries({ queryKey: query.queryKey, exact: true });
		}
	}
	if (typeof indexedDB === "undefined") return;
	try {
		const store = (await openDatabase()).transaction(STORE, "readwrite").objectStore(STORE);
		if (loaded) {
			for (const key of (await done(store.getAllKeys())) as string[]) {
				if (!hosts.has(JSON.parse(key)[1])) store.delete(key);
			}
			return;
		}
		loaded = true;
		const entries = (await done(store.getAll())) as Entry[];
		const oldChats = entries.filter((entry) => isChat(entry.queryKey)).sort((a, b) => b.savedAt - a.savedAt).slice(MAX_CHATS);
		for (const entry of entries) {
			if (!hosts.has(entry.hostId) || oldChats.includes(entry)) {
				store.delete(entry.key);
				continue;
			}
			if (queryClient.getQueryData(entry.queryKey) !== undefined) continue;
			saved.add(entry.data as object);
			const data = isChat(entry.queryKey) ? { pages: [entry.data], pageParams: [undefined] } : entry.data;
			// The sidebar watches the other lists from launch; nothing watches this one until
			// the Automations page opens, so keep it from being collected before then.
			if (isAutomationList(entry.queryKey)) queryClient.getQueryCache().build(queryClient, { queryKey: entry.queryKey, gcTime: Number.POSITIVE_INFINITY });
			queryClient.setQueryData(entry.queryKey, data, { updatedAt: entry.savedAt });
		}
	} catch {
		// A cache that cannot be read only costs the first read of each list and chat.
	}
}

/** Drops everything kept for a host, for one that refused this device's password. */
export async function forgetRemoteHost(queryClient: QueryClient, hostId: string): Promise<void> {
	forgetRemoteHostAnswer(hostId);
	queryClient.removeQueries({ queryKey: ["remote-conversation", hostId] });
	queryClient.removeQueries({ queryKey: ["remote-workspaces", hostId] });
	for (const query of queryClient.getQueryCache().findAll()) {
		if (memoryHost(query.queryKey) === hostId) removeObservedQueries(queryClient, query.queryKey, true);
	}
	if (typeof indexedDB === "undefined") return;
	try {
		const store = (await openDatabase()).transaction(STORE, "readwrite").objectStore(STORE);
		for (const key of (await done(store.getAllKeys())) as string[]) {
			if (JSON.parse(key)[1] === hostId) store.delete(key);
		}
	} catch {
		// Nothing more to drop.
	}
}

/** Saves each kept query shortly after its data changes. Returns the unsubscribe. */
export function persistRemoteCache(queryClient: QueryClient): () => void {
	if (typeof indexedDB === "undefined") return () => {};
	const timers = new Map<string, ReturnType<typeof setTimeout>>();
	const unsubscribe = queryClient.getQueryCache().subscribe((event) => {
		if (event.type !== "updated") return;
		const { queryKey } = event.query;
		const hostId = cachedHost(queryKey);
		if (!hostId) return;
		const key = JSON.stringify(queryKey);
		const write = () => {
			timers.delete(key);
			// Removed since the change that queued this write (its host left): not written back.
			if (queryClient.getQueryCache().get(event.query.queryHash) !== event.query) return;
			if (unconfirmed(queryClient, queryKey)) {
				timers.set(key, setTimeout(write, WRITE_DELAY_MS));
				return;
			}
			const state = event.query.state.data;
			const data = isChat(queryKey) ? (state as InfiniteData<ConversationSnapshot> | undefined)?.pages[0] : state;
			if (!data || saved.has(data as object)) return;
			saved.add(data as object);
			const entry: Entry = { key, hostId, queryKey, savedAt: Date.now(), data: diskCopy(queryKey, data) };
			void openDatabase()
				.then((db) => done(db.transaction(STORE, "readwrite").objectStore(STORE).put(entry)))
				.catch(() => saved.delete(data as object));
		};
		clearTimeout(timers.get(key));
		timers.set(key, setTimeout(write, WRITE_DELAY_MS));
	});
	return () => {
		unsubscribe();
		for (const timer of timers.values()) clearTimeout(timer);
	};
}
