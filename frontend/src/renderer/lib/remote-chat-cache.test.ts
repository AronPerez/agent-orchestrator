// @vitest-environment node
import { QueryClient } from "@tanstack/react-query";
import { expect, it, vi } from "vitest";
import { forgetRemoteHost, persistRemoteCache, syncRemoteCache } from "./remote-chat-cache";

function seeded() {
	const client = new QueryClient();
	for (const hostId of ["box-a", "box-b"]) {
		client.setQueryData(["remote-conversation", hostId, "session-1"], { pages: [], pageParams: [] });
		client.setQueryData(["remote-workspaces", hostId, "sessions"], []);
		client.setQueryData(["remote-workspaces", hostId, "projects"], []);
		client.setQueryData(["project-avatar", hostId, "session-1"], { events: [], hasMore: false });
		client.setQueryData(["remote-automations", hostId], []);
		client.setQueryData(["remote-automations", hostId, "automation-1", "runs"], []);
		client.setQueryData(["automation-capability", hostId, "run"], false);
		client.setQueryData(["remote-connectors", hostId], []);
		client.setQueryData(["remote-connectors", hostId, "connector-1"], { id: "connector-1" });
		client.setQueryData(["project", hostId, "same"], { repo: `https://github.com/${hostId}/repo` });
		client.setQueryData(["project-avatar", hostId, "same", "https://avatars.githubusercontent.com/u/42"], "data:image/png;base64,cGl4ZWxz");
		client.setQueryData(["project-avatar", hostId, "same", "metadata"], { repo: `https://github.com/${hostId}/repo` });
	}
	client.setQueryData(["project", "same"], { repo: "https://github.com/local/repo" });
	client.setQueryData(["project-avatar", "", "session-1"], { events: [], hasMore: false });
	client.setQueryData(["remote-conversation-refresh-error", "box-b", "session-1"], true);
	return client;
}

// IndexedDB is absent here; the real app proves the disk path.
it("prunes a removed account host while keeping locally paired and local history", async () => {
	const client = seeded();
	await syncRemoteCache(client, ["box-a"]);
	expect(client.getQueryData(["remote-conversation", "box-a", "session-1"])).toBeDefined();
	expect(client.getQueryData(["remote-workspaces", "box-a", "sessions"])).toBeDefined();
	expect(client.getQueryData(["remote-conversation", "box-b", "session-1"])).toBeUndefined();
	expect(client.getQueryData(["remote-workspaces", "box-b", "projects"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-b", "session-1"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-a", "session-1"])).toBeDefined();
	expect(client.getQueryData(["project-avatar", "", "session-1"])).toBeDefined();
	expect(client.getQueryData(["remote-automations", "box-b"])).toBeUndefined();
	expect(client.getQueryData(["remote-automations", "box-b", "automation-1", "runs"])).toBeUndefined();
	expect(client.getQueryData(["automation-capability", "box-b", "run"])).toBeUndefined();
	expect(client.getQueryData(["remote-automations", "box-a"])).toBeDefined();
	expect(client.getQueryData(["remote-connectors", "box-b"])).toBeUndefined();
	expect(client.getQueryData(["remote-connectors", "box-b", "connector-1"])).toBeUndefined();
	expect(client.getQueryData(["remote-connectors", "box-a"])).toBeDefined();
	expect(client.getQueryData(["project", "box-b", "same"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-b", "same", "https://avatars.githubusercontent.com/u/42"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-a", "same", "https://avatars.githubusercontent.com/u/42"])).toBeDefined();
	expect(client.getQueryData(["project-avatar", "box-b", "same", "metadata"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-a", "same", "metadata"])).toBeDefined();
	expect(client.getQueryData(["project", "same"])).toBeDefined();
	// Only kept queries are the cache's to prune.
	expect(client.getQueryData(["remote-conversation-refresh-error", "box-b", "session-1"])).toBe(true);
});

it("drops everything kept for a host that refused this device", async () => {
	const client = seeded();
	await forgetRemoteHost(client, "box-b");
	expect(client.getQueryData(["remote-conversation", "box-b", "session-1"])).toBeUndefined();
	expect(client.getQueryData(["remote-workspaces", "box-b", "sessions"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-b", "session-1"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-a", "session-1"])).toBeDefined();
	expect(client.getQueryData(["remote-conversation", "box-a", "session-1"])).toBeDefined();
	expect(client.getQueryData(["remote-connectors", "box-b"])).toBeUndefined();
	expect(client.getQueryData(["remote-connectors", "box-a"])).toBeDefined();
	expect(client.getQueryData(["project", "box-b", "same"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-b", "same", "https://avatars.githubusercontent.com/u/42"])).toBeUndefined();
	expect(client.getQueryData(["project-avatar", "box-b", "same", "metadata"])).toBeUndefined();
});

it("does not confuse a local project ID with a forgotten host ID", async () => {
	const client = seeded();
	client.setQueryData(["project", "box-b"], { repo: "https://github.com/local/repo" });
	await forgetRemoteHost(client, "box-b");
	expect(client.getQueryData(["project", "box-b"])).toBeDefined();
	client.clear();
});

it("cancels forgotten-host coordination so a late response cannot repopulate it", async () => {
	const client = seeded();
	let finish!: (value: unknown) => void;
	let signal!: AbortSignal;
	const fetch = client.fetchQuery({
		queryKey: ["project-avatar", "box-b", "session-1"],
		queryFn: (context) => {
			signal = context.signal;
			return new Promise((resolve) => { finish = resolve; });
		},
	}).catch(() => undefined);
	await forgetRemoteHost(client, "box-b");
	expect(signal.aborted).toBe(true);
	finish({ events: [{ summary: "Private account history" }], hasMore: false });
	await fetch;
	expect(client.getQueryData(["project-avatar", "box-b", "session-1"])).toBeUndefined();
});

it("does not add coordination or avatar data to the persistent remote cache", async () => {
	vi.useFakeTimers();
	const open = vi.fn();
	vi.stubGlobal("indexedDB", { open });
	const client = new QueryClient();
	const stop = persistRemoteCache(client);
	try {
		client.setQueryData(["project-avatar", "box-a", "session-1"], { events: [], hasMore: false });
		client.setQueryData(["project-avatar", "box-a", "same", "metadata"], { repo: "https://github.com/box-a/repo" });
		client.setQueryData(["project-avatar", "box-a", "same", "https://avatars.githubusercontent.com/u/42"], "data:image/png;base64,cGl4ZWxz");
		await vi.advanceTimersByTimeAsync(1_100);
		expect(open).not.toHaveBeenCalled();
	} finally {
		stop(); client.clear(); vi.unstubAllGlobals(); vi.useRealTimers();
	}
});

/** Just enough IndexedDB for the cache: one object store, kept across module reloads like the disk. */
function diskIndexedDB(rows = new Map<string, { key: string }>()) {
	const request = <T,>(result: T) => {
		const pending = { result } as { result: T; onsuccess?: () => void };
		queueMicrotask(() => pending.onsuccess?.());
		return pending;
	};
	const store = {
		put: (entry: { key: string }) => request(rows.set(entry.key, structuredClone(entry))),
		getAll: () => request([...rows.values()].map((row) => structuredClone(row))),
		getAllKeys: () => request([...rows.keys()]),
		delete: (key: string) => request(rows.delete(key)),
	};
	return { rows, indexedDB: { open: () => request({ transaction: () => ({ objectStore: () => store }) }) } };
}

it("shows a host's automations after a restart, without the webhook key, and not its run history", async () => {
	vi.useFakeTimers();
	const disk = diskIndexedDB();
	vi.stubGlobal("indexedDB", disk.indexedDB);
	const before = new QueryClient();
	const after = new QueryClient();
	const hooked = { id: "automation-1", displayName: "On push", trigger: "call", hookKey: "secret-hook-key", prompt: "Review" };
	try {
		vi.resetModules();
		const first = await import("./remote-chat-cache");
		const stop = first.persistRemoteCache(before);
		before.setQueryData(["remote-automations", "box-a"], [hooked]);
		before.setQueryData(["remote-automations", "box-a", "automation-1", "runs"], [{ id: "run-1" }]);
		await vi.advanceTimersByTimeAsync(1_100);
		stop();
		expect(JSON.stringify([...disk.rows.values()])).not.toContain("secret-hook-key");
		// The running app keeps the key it read: only the copy on disk is without it.
		expect(before.getQueryData(["remote-automations", "box-a"])).toEqual([hooked]);

		vi.resetModules();
		const second = await import("./remote-chat-cache");
		await second.syncRemoteCache(after, ["box-a"]);
		const { hookKey: _hookKey, ...kept } = hooked;
		expect(after.getQueryData(["remote-automations", "box-a"])).toEqual([kept]);
		expect(after.getQueryData(["remote-automations", "box-a", "automation-1", "runs"])).toBeUndefined();
		// No page is open at launch; the list must still be there when one opens later.
		await vi.advanceTimersByTimeAsync(60 * 60_000);
		expect(after.getQueryData(["remote-automations", "box-a"])).toEqual([kept]);

		await second.forgetRemoteHost(after, "box-a");
		expect(disk.rows.size).toBe(0);
	} finally {
		before.clear(); after.clear(); vi.unstubAllGlobals(); vi.useRealTimers(); vi.resetModules();
	}
});

it("keeps an unconfirmed automation edit off the disk until the host answers", async () => {
	vi.useFakeTimers();
	const disk = diskIndexedDB();
	vi.stubGlobal("indexedDB", disk.indexedDB);
	const client = new QueryClient();
	const onDisk = () => (disk.rows.get(JSON.stringify(["remote-automations", "box-a"])) as { data?: { enabled: boolean }[] } | undefined)?.data?.[0]?.enabled;
	try {
		vi.resetModules();
		const cache = await import("./remote-chat-cache");
		const stop = cache.persistRemoteCache(client);
		client.setQueryData(["remote-automations", "box-a"], [{ id: "automation-1", enabled: true }]);
		await vi.advanceTimersByTimeAsync(1_100);
		expect(onDisk()).toBe(true);

		let answer!: () => void;
		const write = client.getMutationCache().build(client, {
			mutationKey: cache.AUTOMATION_UPDATE_MUTATION_KEY,
			mutationFn: (_variables: { host: string }) => new Promise<void>((resolve) => { answer = resolve; }),
		}).execute({ host: "box-a" });
		// The optimistic copy the page shows while the host has not answered.
		client.setQueryData(["remote-automations", "box-a"], [{ id: "automation-1", enabled: false }]);
		await vi.advanceTimersByTimeAsync(10_000);
		expect(onDisk()).toBe(true);

		answer();
		await write;
		await vi.advanceTimersByTimeAsync(1_100);
		expect(onDisk()).toBe(false);
		stop();
	} finally {
		client.clear(); vi.unstubAllGlobals(); vi.useRealTimers(); vi.resetModules();
	}
});

it("does not write a removed host back when a write was still waiting", async () => {
	vi.useFakeTimers();
	const disk = diskIndexedDB();
	vi.stubGlobal("indexedDB", disk.indexedDB);
	const client = new QueryClient();
	try {
		vi.resetModules();
		const cache = await import("./remote-chat-cache");
		const stop = cache.persistRemoteCache(client);
		client.setQueryData(["remote-workspaces", "box-a", "projects"], [{ id: "project-1" }]);
		// The host is removed within the write delay.
		await cache.syncRemoteCache(client, []);
		await vi.advanceTimersByTimeAsync(5_000);
		expect([...disk.rows.keys()]).toEqual([]);
		stop();
	} finally {
		client.clear(); vi.unstubAllGlobals(); vi.useRealTimers(); vi.resetModules();
	}
});
