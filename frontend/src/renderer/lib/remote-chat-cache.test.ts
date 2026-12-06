import { QueryClient } from "@tanstack/react-query";
import { expect, it, vi } from "vitest";
import { forgetRemoteHost, persistRemoteCache, syncRemoteCache } from "./remote-chat-cache";

function seeded() {
	const client = new QueryClient();
	for (const hostId of ["box-a", "box-b"]) {
		client.setQueryData(["remote-conversation", hostId, "session-1"], { pages: [], pageParams: [] });
		client.setQueryData(["remote-workspaces", hostId, "sessions"], []);
		client.setQueryData(["remote-workspaces", hostId, "projects"], []);
		client.setQueryData(["session-coordination", hostId, "session-1"], { events: [], hasMore: false });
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
	client.setQueryData(["session-coordination", "", "session-1"], { events: [], hasMore: false });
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
	expect(client.getQueryData(["session-coordination", "box-b", "session-1"])).toBeUndefined();
	expect(client.getQueryData(["session-coordination", "box-a", "session-1"])).toBeDefined();
	expect(client.getQueryData(["session-coordination", "", "session-1"])).toBeDefined();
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
	expect(client.getQueryData(["session-coordination", "box-b", "session-1"])).toBeUndefined();
	expect(client.getQueryData(["session-coordination", "box-a", "session-1"])).toBeDefined();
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
		queryKey: ["session-coordination", "box-b", "session-1"],
		queryFn: (context) => {
			signal = context.signal;
			return new Promise((resolve) => { finish = resolve; });
		},
	}).catch(() => undefined);
	await forgetRemoteHost(client, "box-b");
	expect(signal.aborted).toBe(true);
	finish({ events: [{ summary: "Private account history" }], hasMore: false });
	await fetch;
	expect(client.getQueryData(["session-coordination", "box-b", "session-1"])).toBeUndefined();
});

it("does not add coordination or avatar data to the persistent remote cache", async () => {
	vi.useFakeTimers();
	const open = vi.fn();
	vi.stubGlobal("indexedDB", { open });
	const client = new QueryClient();
	const stop = persistRemoteCache(client);
	try {
		client.setQueryData(["session-coordination", "box-a", "session-1"], { events: [], hasMore: false });
		client.setQueryData(["project-avatar", "box-a", "same", "metadata"], { repo: "https://github.com/box-a/repo" });
		client.setQueryData(["project-avatar", "box-a", "same", "https://avatars.githubusercontent.com/u/42"], "data:image/png;base64,cGl4ZWxz");
		await vi.advanceTimersByTimeAsync(1_100);
		expect(open).not.toHaveBeenCalled();
	} finally {
		stop(); client.clear(); vi.unstubAllGlobals(); vi.useRealTimers();
	}
});
