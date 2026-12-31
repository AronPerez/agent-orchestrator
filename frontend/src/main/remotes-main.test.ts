// @vitest-environment node
import { AoError } from "../../../packages/shared/telemetry/ao-error";
import { describe, expect, it, vi } from "vitest";
import { createHash } from "node:crypto";
import { chmod, mkdtemp, readFile, writeFile } from "node:fs/promises";
import { createServer } from "node:http";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import { LocalIdentityUnavailableError, registerRemotesIpc, remotesDaemonEnvironment, remotesFilePath, type RemotesIpcDeps } from "./remotes-main";
import { RemoteRegistry } from "./remote-registry";
import { setPasswordCipher } from "./remotes-store";
import { createLocalHostIdentity, IncompatibleRemoteVersionError, type RemoteHealth } from "./remote-request";
import { ExpectedIpcError, installIpcErrorCapture, resetMainErrorCaptureForTests, setMainErrorSink } from "./main-error-capture";

type Handler = (event: unknown, ...args: unknown[]) => Promise<unknown>;

// ipcMain stand-in: records what was registered and lets a test invoke it.
function fakeIpc() {
	const handlers = new Map<string, Handler>();
	return {
		ipcMain: { handle: (channel: string, handler: Handler) => void handlers.set(channel, handler) },
		invoke: (channel: string, ...args: unknown[]) => {
			const handler = handlers.get(channel);
			if (!handler) throw new Error(`no handler for ${channel}`);
			return handler({}, ...args);
		},
		channels: () => [...handlers.keys()].sort(),
	};
}

const TEST_ACCOUNT = "test-account";
const signedIn = async () => {};

function registerRemotes(
	ipcMain: Parameters<typeof registerRemotesIpc>[0],
	deps: Omit<RemotesIpcDeps, "getAccountId" | "localIdentity" | "cloudRequest"> & Partial<Pick<RemotesIpcDeps, "getAccountId" | "localIdentity" | "cloudRequest">>,
): ReturnType<typeof registerRemotesIpc> {
	return registerRemotesIpc(ipcMain, {
		localIdentity: async () => "h_this_mac",
		cloudRequest: async () => ({ status: 200, body: '{"hosts":[]}' }),
		pair: async () => ({ kind: "unsupported" }),
		issueCoordination: async () => ({ kind: "unsupported" }),
		revokeCoordination: async () => "retired",
		probeCoordination: async () => "valid",
		authErrorCode: async () => undefined,
		deviceName: async () => "Test Mac",
		scheduleCleanupRetry: () => {},
		...deps,
		getAccountId: deps.getAccountId ?? (async () => TEST_ACCOUNT),
	});
}

// AO Cloud's host directory, as the main process reads it.
function cloudListing(...hosts: Array<{ hostId: string; label: string; url: string }>): RemotesIpcDeps["cloudRequest"] {
	return async () => ({ status: 200, body: JSON.stringify({ hosts: hosts.map((host) => ({ ...host, token: "a".repeat(64) })) }) });
}

async function tempFile(): Promise<string> {
	const dir = await mkdtemp(join(tmpdir(), "ao-remotes-main-"));
	const path = join(dir, "remotes.json");
	await writeFile(path, `{"remotes":[{"hostId":"h_workbox","label":"workbox","url":"http://192.0.2.1:1","password":"old","accountUserId":"${TEST_ACCOUNT}"}]}`, "utf8");
	await chmod(path, 0o600);
	return path;
}

describe("remotesFilePath", () => {
	it("keeps an isolated AO_DATA_DIR out of the real home credentials", () => {
		vi.stubEnv("AO_DATA_DIR", "/tmp/ao-remote-proof");
		try {
			expect(remotesFilePath()).toBe("/tmp/ao-remote-proof/remotes.json");
		} finally {
			vi.unstubAllEnvs();
		}
	});

	it("carries the desktop store path into normal and isolated daemons", () => {
		expect(remotesDaemonEnvironment({}, "/Users/tester")).toEqual({
			AO_REMOTES_FILE: "/Users/tester/.ao/remotes.json",
			AO_CLOUD_ACCOUNT_FILE: "/Users/tester/.ao/cloud_active_user",
		});
		expect(remotesDaemonEnvironment({ AO_DATA_DIR: "/tmp/ao-lab" }, "/Users/tester")).toEqual({
			AO_REMOTES_FILE: "/tmp/ao-lab/remotes.json",
			AO_CLOUD_ACCOUNT_FILE: "/tmp/ao-lab/cloud_active_user",
		});
	});

	it("carries the development desktop marker separately from the shared host store", () => {
		expect(remotesDaemonEnvironment({}, "/Users/tester", "/opt/orchestrator", "/Users/tester/.ao/dev")).toEqual({
			AO_REMOTES_FILE: "/Users/tester/.ao/remotes.json",
			AO_CLOUD_ACCOUNT_FILE: "/Users/tester/.ao/dev/cloud_active_user",
		});
	});

	it("exports an absolute path when AO_DATA_DIR is relative", () => {
		expect(remotesFilePath({ AO_DATA_DIR: "ao-lab" }, "/Users/tester", "/opt/orchestrator")).toBe("/opt/orchestrator/ao-lab/remotes.json");
		expect(remotesDaemonEnvironment({ AO_DATA_DIR: "ao-lab" }, "/Users/tester", "/opt/orchestrator")).toEqual({
			AO_REMOTES_FILE: "/opt/orchestrator/ao-lab/remotes.json",
			AO_CLOUD_ACCOUNT_FILE: "/opt/orchestrator/ao-lab/cloud_active_user",
		});
	});
});

describe("registerRemotesIpc", () => {
	// This fork pairs hosts without a Cloud sign-in, so remotes:connect has no
	// account gate to classify; the signed-out and account-gate cases do not apply.
	it.each(["offline", "unauthorized", "unexpected"])("classifies %s IPC rejection without changing it", async (state) => {
		resetMainErrorCaptureForTests();
		try {
			const ipc = fakeIpc();
			installIpcErrorCapture(ipc.ipcMain as never);
			const capture = vi.fn();
			setMainErrorSink(capture);
			const unexpected = new TypeError("unexpected probe failure");
			registerRemotes(ipc.ipcMain, {
				file: await tempFile(),
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				requireAccount: async () => {},
				identity: async () => "h_workbox",
				probe: async () => {
					if (state === "unexpected") throw unexpected;
					return state === "unauthorized" ? "unauthorized" : "offline";
				},
			});
			const result = ipc.invoke("remotes:connect", "http://192.0.2.1:1", "h_workbox");
			if (state === "unexpected") {
				await expect(result).rejects.toBe(unexpected);
				expect(capture).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ category: "ipc", reason: "handler", error: unexpected }));
			} else {
				await expect(result).rejects.toThrow(`is ${state}`);
				expect(capture).not.toHaveBeenCalled();
			}
		} finally { resetMainErrorCaptureForTests(); }
	});

	it("preserves the code on a remotes:list failure requested by the renderer", async () => {
		resetMainErrorCaptureForTests();
		try {
			const ipc = fakeIpc();
			const capture = vi.fn();
			setMainErrorSink(capture);
			const error = new AoError("REMOTES_READ_FAILED", "Could not read remote hosts");
			registerRemotes(ipc.ipcMain, {
				file: await tempFile(),
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				requireAccount: signedIn,
				localIdentity: async () => { throw error; },
			});
			await expect(ipc.invoke("remotes:list", true)).resolves.toEqual({ code: error.code, message: error.toString() });
			expect(capture).toHaveBeenCalledExactlyOnceWith({ category: "ipc", reason: "handler", error, detail: "channel:remotes:list" });
			await expect(ipc.invoke("remotes:list")).rejects.toBe(error);
		} finally { resetMainErrorCaptureForTests(); }
	});

	it("hides this installation without deleting its account record or original password", async () => {
		const file = await tempFile();
		const original = await readFile(file, "utf8");
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, localIdentity: async () => "h_workbox",
			cloudRequest: cloudListing({ hostId: "h_workbox", label: "New name", url: "https://rotated.example" }),
		});
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
		expect(await readFile(file, "utf8")).toBe(original);
		await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toEqual([
			{ hostId: "h_workbox", label: "New name", url: "https://rotated.example", password: "old", accountUserId: TEST_ACCOUNT },
		]);
	});

	it.each(["remotes:add", "remotes:update", "remotes:connect", "remotes:linkAccountHost", "remotes:previewUrl", "remotes:previewUrls", "remotes:resolvePreviewUrl", "remotes:externalUrl", "remotes:hostUpdate", "remotes:startHostUpdate"])("rejects direct self access through %s before credentials or proxies", async (channel) => {
		const file = await tempFile();
		const original = await readFile(file, "utf8");
		const probe = vi.fn(async () => "online" as const);
		const start = vi.fn(async () => { throw new Error("proxy must not start"); });
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, localIdentity: async () => "h_workbox", identity: async () => "h_workbox", probe });
		const args = channel === "remotes:add" ? [{ label: "self", url: "https://self.example", password: "new" }]
			: channel === "remotes:update" ? ["http://192.0.2.1:1", { password: "new" }]
			: channel.includes("Preview") || channel === "remotes:previewUrl" ? ["h_workbox", "s_1", "http://localhost:3000"]
			: channel === "remotes:previewUrls" ? ["h_workbox", [{ sessionId: "s_1", sourceUrl: "http://localhost:3000" }]]
			: channel === "remotes:externalUrl" ? ["h_workbox", "https://ao-preview-0123456789abcdef0123456789abcdef.localhost:41000/"]
			: ["http://192.0.2.1:1"];
		await expect(ipc.invoke(channel, ...args)).rejects.toThrow(/itself/);
		expect(probe).not.toHaveBeenCalled();
		expect(start).not.toHaveBeenCalled();
		expect(await readFile(file, "utf8")).toBe(original);
	});

	it("reads and starts a host update with the saved credential, even across API versions", async () => {
		const file = await tempFile();
		const read = vi.fn(async () => ({ version: "0.14.10", supported: true, state: "idle" as const }));
		const start = vi.fn(async (_entry: unknown, _version?: string) => ({ version: "0.14.10", supported: true, state: "updating" as const }));
		const check = vi.fn(async () => "0.15.0");
		let identity: (entry: unknown) => Promise<string> = async () => "h_workbox";
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, identity: (entry) => identity(entry), hostUpdate: { read, start, check } });
		await expect(ipc.invoke("remotes:hostUpdate", "http://192.0.2.1:1")).resolves.toMatchObject({ version: "0.14.10" });
		expect(read).toHaveBeenCalledWith(expect.objectContaining({ hostId: "h_workbox", password: "old" }));

		identity = async () => { throw new IncompatibleRemoteVersionError("h_workbox"); };
		await expect(ipc.invoke("remotes:startHostUpdate", "http://192.0.2.1:1")).resolves.toMatchObject({ state: "updating" });
		expect(start).toHaveBeenCalledOnce();
		expect(start).toHaveBeenLastCalledWith(expect.objectContaining({ hostId: "h_workbox" }), undefined);
		await expect(ipc.invoke("remotes:checkHostUpdate", "http://192.0.2.1:1")).resolves.toBe("0.15.0");
		expect(check).toHaveBeenCalledWith(expect.objectContaining({ hostId: "h_workbox", password: "old" }));
		await ipc.invoke("remotes:startHostUpdate", "http://192.0.2.1:1", "0.15.0");
		expect(start).toHaveBeenLastCalledWith(expect.objectContaining({ hostId: "h_workbox" }), "0.15.0");

		identity = async () => { throw new IncompatibleRemoteVersionError("h_imposter"); };
		await expect(ipc.invoke("remotes:startHostUpdate", "http://192.0.2.1:1")).rejects.toThrow(/identity changed/);
		identity = async () => { throw new Error("offline"); };
		await expect(ipc.invoke("remotes:hostUpdate", "http://192.0.2.1:1")).resolves.toBeNull();
		await expect(ipc.invoke("remotes:hostUpdate", "http://192.0.2.9:1")).rejects.toThrow(/does not belong/);
		await expect(ipc.invoke("remotes:checkHostUpdate", "http://192.0.2.1:1")).rejects.toThrow(/offline/);
		expect(start).toHaveBeenCalledTimes(2);
		expect(check).toHaveBeenCalledOnce();
	});

	// A fork build has no Cloud sign-in: requireAccount always rejects and there is
	// no account ID, while hosts are paired by hand.
	const signedOut = {
		requireAccount: async () => { throw new Error("Sign in to Orchestrator Cloud to use remote hosts."); },
		getAccountId: async () => "",
	};

	it("updates a hand-paired host with no Cloud account", async () => {
		const file = await tempFile();
		await writeFile(file, '{"remotes":[{"hostId":"h_workbox","label":"workbox","url":"http://192.0.2.1:1","password":"old"}]}', "utf8");
		const read = vi.fn(async () => ({ version: "0.15.3-fork.2", supported: true, state: "idle" as const }));
		const start = vi.fn(async () => ({ version: "0.15.3-fork.2", supported: true, state: "updating" as const }));
		const check = vi.fn(async () => "0.15.10-fork.1");
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), ...signedOut, identity: async () => "h_workbox", hostUpdate: { read, start, check } });
		await expect(ipc.invoke("remotes:hostUpdate", "http://192.0.2.1:1")).resolves.toMatchObject({ version: "0.15.3-fork.2" });
		await expect(ipc.invoke("remotes:checkHostUpdate", "http://192.0.2.1:1")).resolves.toBe("0.15.10-fork.1");
		await expect(ipc.invoke("remotes:startHostUpdate", "http://192.0.2.1:1")).resolves.toMatchObject({ state: "updating" });
	});

	it("does not update an account's host while signed out", async () => {
		const read = vi.fn(async () => null);
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file: await tempFile(), registry: new RemoteRegistry(async () => { throw new Error("unused"); }), ...signedOut, identity: async () => "h_workbox", hostUpdate: { read, start: vi.fn(), check: vi.fn() } });
		await expect(ipc.invoke("remotes:hostUpdate", "http://192.0.2.1:1")).rejects.toThrow(/does not belong/);
		expect(read).not.toHaveBeenCalled();
	});

	it("reports a hand-paired host's localhost reach with no Cloud account", async () => {
		const file = await tempFile();
		await writeFile(file, '{"remotes":[{"hostId":"h_workbox","label":"workbox","url":"http://192.0.2.1:1","password":"old"}]}', "utf8");
		const loopbackReach = vi.fn(async () => true);
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: { loopbackReach } as unknown as RemoteRegistry, ...signedOut });
		await expect(ipc.invoke("remotes:loopbackReach", "h_workbox")).resolves.toBe(true);
		expect(loopbackReach).toHaveBeenCalledWith("h_workbox");
	});

	it("does not probe an account's host for localhost reach while signed out", async () => {
		const loopbackReach = vi.fn(async () => true);
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file: await tempFile(), registry: { loopbackReach } as unknown as RemoteRegistry, ...signedOut });
		await expect(ipc.invoke("remotes:loopbackReach", "h_workbox")).rejects.toThrow(/does not belong/);
		expect(loopbackReach).not.toHaveBeenCalled();
	});

	it("refuses an address that resolves to self under another saved host ID before authentication", async () => {
		const file = await tempFile();
		const probe = vi.fn(async () => "online" as const);
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, identity: async () => "h_this_mac", probe });
		await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { url: "https://self.example" })).rejects.toThrow(/itself/);
		await expect(ipc.invoke("remotes:linkAccountHost", "http://192.0.2.1:1")).rejects.toThrow(/itself/);
		expect(probe).not.toHaveBeenCalled();
	});

	it("defers new connections while identity is unknown, then recovers without changing the password", async () => {
		const file = await tempFile();
		const identity = vi.fn(async () => "h_workbox");
		const probe = vi.fn(async () => "online" as const);
		let localHostId: string | null = null;
		const start = vi.fn(async () => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId: string, sourceUrl: string) => sourceUrl, resolvePreviewUrl: (_sessionId: string, viewedUrl: string) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close: async () => {} }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, identity, probe, localIdentity: async () => localHostId });
		await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(1);
		await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).rejects.toThrow(/this computer is not ready/);
		expect(identity).not.toHaveBeenCalled();
		expect(probe).not.toHaveBeenCalled();
		expect(start).not.toHaveBeenCalled();
		localHostId = "h_this_mac";
		await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
		expect(start).toHaveBeenCalledWith(expect.objectContaining({ password: "old" }), expect.any(Function));
		localHostId = null;
		await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
		expect(start).toHaveBeenCalledOnce();
		expect(probe).toHaveBeenCalledOnce();
	});

	it.each(["remotes:add", "remotes:update", "remotes:linkAccountHost"])("defers %s without presenting a credential when local identity is unknown", async (channel) => {
		const file = await tempFile();
		const original = await readFile(file, "utf8");
		const identity = vi.fn(async () => "h_workbox");
		const probe = vi.fn(async () => "online" as const);
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, localIdentity: async () => null, identity, probe });
		const args = channel === "remotes:add" ? [{ label: "Other", url: "https://other.example", password: "new" }]
			: channel === "remotes:update" ? ["http://192.0.2.1:1", { password: "new" }] : ["http://192.0.2.1:1"];
		await expect(ipc.invoke(channel, ...args)).rejects.toThrow(/this computer is not ready/);
		expect(identity).not.toHaveBeenCalled();
		expect(probe).not.toHaveBeenCalled();
		expect(await readFile(file, "utf8")).toBe(original);
	});

	it.each(["http://192.0.2.1:3011", "https://other.trycloudflare.com:443"])("preserves another host's pairing through %s", async (url) => {
		const file = await tempFile();
		await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_workbox", label: "Other", url, password: "original", accountUserId: TEST_ACCOUNT }] }));
		const original = await readFile(file, "utf8");
		const probe = vi.fn(async () => "online" as const);
		const start = vi.fn(async () => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId: string, sourceUrl: string) => sourceUrl, resolvePreviewUrl: (_sessionId: string, viewedUrl: string) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close: async () => {} }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, identity: async () => "h_workbox", probe });
		await expect(ipc.invoke("remotes:connect", url)).resolves.toMatchObject({ hostId: "h_workbox", url });
		expect(probe).toHaveBeenCalledWith(expect.objectContaining({ url, password: "original" }));
		expect(start).toHaveBeenCalledWith(expect.objectContaining({ url, password: "original" }), expect.any(Function));
		expect(await readFile(file, "utf8")).toBe(original);
	});

	it("retains an existing verified remote if local identity becomes unavailable during its probe", async () => {
		const file = await tempFile();
		const close = vi.fn(async () => {});
		const registry = new RemoteRegistry(async () => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId, sourceUrl) => sourceUrl, resolvePreviewUrl: (_sessionId, viewedUrl) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close }));
		await registry.connect({ hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old", accountUserId: TEST_ACCOUNT });
		let localHostId: string | null = "h_this_mac";
		const probe = vi.fn(async () => { localHostId = null; return "online" as const; });
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry, requireAccount: signedIn, identity: async () => "h_workbox", localIdentity: async () => localHostId, probe });
		await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
		expect(close).not.toHaveBeenCalled();
	});

	it("keeps a connected host through failed checks until it has been silent for 15 s, but not after a refusal", async () => {
		const file = await tempFile();
		let now = Date.now();
		const clock = vi.spyOn(Date, "now").mockImplementation(() => now);
		try {
			const start = vi.fn(async (_entry: unknown, _onHeard: () => void) => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId: string, sourceUrl: string) => sourceUrl, resolvePreviewUrl: (_sessionId: string, viewedUrl: string) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close: async () => {} }));
			let health: "online" | "offline" | "unauthorized" = "online";
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => health });
			const check = () => ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			await check();
			now += 60_000;
			await check();
			health = "offline";
			now += 14_000;
			await expect(check()).resolves.toMatchObject({ hostId: "h_workbox", missedCheck: true });
			start.mock.calls[0][1]();
			now += 14_000;
			await expect(check()).resolves.toMatchObject({ hostId: "h_workbox" });
			now += 1_000;
			await expect(check()).rejects.toThrow(/ is offline$/);
			health = "online";
			await expect(check()).resolves.not.toHaveProperty("missedCheck");
			health = "unauthorized";
			await expect(check()).rejects.toThrow(/ is unauthorized$/);
		} finally { clock.mockRestore(); }
	});

	it("invalidates identity on a same-port restart before allowing another remote connection", async () => {
		const file = await tempFile();
		let generation = 1;
		const localProbe = vi.fn().mockResolvedValueOnce("h_this_mac").mockRejectedValueOnce(new Error("starting")).mockResolvedValueOnce("h_workbox");
		const localIdentity = createLocalHostIdentity(() => ({ port: 4011, generation }), localProbe);
		const start = vi.fn(async () => { throw new Error("unused"); });
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, localIdentity });
		await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(1);
		generation++;
		await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).rejects.toThrow(/this computer is not ready/);
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
		await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).rejects.toThrow(/itself/);
		expect(start).not.toHaveBeenCalled();
	});

	it.each(["account", "local identity"])("does not authenticate after %s changes while identity is pending", async (changed) => {
		const file = await tempFile();
		let account = TEST_ACCOUNT;
		let localHostId = "h_this_mac";
		const probe = vi.fn(async () => "online" as const);
		const start = vi.fn(async () => { throw new Error("proxy must not start"); });
		let finish!: (hostId: string) => void;
		const identity = vi.fn(() => new Promise<string>((resolve) => { finish = resolve; }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, getAccountId: async () => account, localIdentity: async () => localHostId, identity, probe });
		const pending = ipc.invoke("remotes:connect", "http://192.0.2.1:1");
		await vi.waitFor(() => expect(identity).toHaveBeenCalled());
		if (changed === "account") account = "another-account";
		else localHostId = "h_workbox";
		finish("h_workbox");
		await expect(pending).rejects.toThrow(/changed/);
		expect(probe).not.toHaveBeenCalled();
		expect(start).not.toHaveBeenCalled();
	});

	it("lists the current account rather than an account that signed out while local identity was pending", async () => {
		const file = await tempFile();
		let account = TEST_ACCOUNT;
		let finish!: (hostId: string) => void;
		const localIdentity = vi.fn(() => new Promise<string>((resolve) => { finish = resolve; }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, getAccountId: async () => account, localIdentity });
		const pending = ipc.invoke("remotes:list");
		await vi.waitFor(() => expect(localIdentity).toHaveBeenCalled());
		account = "another-account";
		finish("h_this_mac");
		await expect(pending).resolves.toEqual([]);
	});

	it("does not start a proxy after the account changes during the initial local identity request", async () => {
		const file = await tempFile();
		let account = TEST_ACCOUNT;
		let finish!: (hostId: string) => void;
		const localIdentity = vi.fn().mockImplementationOnce(() => new Promise<string>((resolve) => { finish = resolve; })).mockResolvedValue("h_this_mac");
		const probe = vi.fn(async () => "online" as const);
		const start = vi.fn(async () => { throw new Error("proxy must not start"); });
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, getAccountId: async () => account, localIdentity, identity: async () => "h_workbox", probe });
		const pending = ipc.invoke("remotes:connect", "http://192.0.2.1:1");
		await vi.waitFor(() => expect(localIdentity).toHaveBeenCalled());
		account = "another-account";
		finish("h_this_mac");
		await expect(pending).rejects.toThrow(/Account changed/);
		expect(probe).not.toHaveBeenCalled();
		expect(start).not.toHaveBeenCalled();
	});

	it.each(["", TEST_ACCOUNT])("manages local password pairings without requiring Cloud auth (account %s)", async (account) => {
		const file = await tempFile();
		const close = vi.fn(async () => {});
		const registry = new RemoteRegistry(async () => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId, sourceUrl) => sourceUrl, resolvePreviewUrl: (_sessionId, viewedUrl) => viewedUrl, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close }));
		const ipc = fakeIpc();
		const requireAccount = vi.fn(async () => { throw new Error("Sign in to AO Cloud to use remote hosts."); });
		const remotes = registerRemotes(ipc.ipcMain, { file, registry, requireAccount, getAccountId: async () => account, identity: async () => "h_local", probe: async () => "online" });
		const input = { label: "Local pairing", url: "http://192.0.2.9:3011", password: "local-password" };
		await expect(ipc.invoke("remotes:add", input)).resolves.toBe("online");
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toContainEqual({ ...input, hostId: "h_local" });
		await expect(ipc.invoke("remotes:list")).resolves.toContainEqual({ hostId: "h_local", label: input.label, url: input.url });
		await expect(ipc.invoke("remotes:update", input.url, { label: "Renamed" })).resolves.toBe("online");
		await expect(ipc.invoke("remotes:connect", input.url, "h_local")).resolves.toMatchObject({ hostId: "h_local", label: "Renamed" });
		await expect(ipc.invoke("remotes:previewUrl", "h_local", "s_1", "http://localhost:3000")).resolves.toBe("http://localhost:3000");
		await expect(ipc.invoke("remotes:previewUrls", "h_local", [{ sessionId: "s_1", sourceUrl: "http://localhost:3000" }])).resolves.toEqual(["http://localhost:3000"]);
		await expect(ipc.invoke("remotes:resolvePreviewUrl", "h_local", "s_1", "http://localhost:3000")).resolves.toBe("http://localhost:3000");
		await remotes.setLend("h_local", "browser", true);
		expect(await remotes.lendHosts()).toContainEqual(expect.objectContaining({ hostId: "h_local", lend: { browser: true } }));
		await ipc.invoke("remotes:disconnect", input.url);
		expect(close).toHaveBeenCalledOnce();
		await ipc.invoke("remotes:remove", input.url);
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toHaveLength(1);
		expect(JSON.parse(await readFile(file, "utf8")).revoking).toContainEqual(expect.objectContaining({ hostId: "h_local", lend: { pendingOff: true } }));
		await remotes.lendRevoked("h_local");
		expect(JSON.parse(await readFile(file, "utf8")).revoking).toBeUndefined();
		expect(requireAccount).not.toHaveBeenCalled();
	});

	it("pairs and connects a host signed out, hides account hosts and never calls Orchestrator Cloud", async () => {
		const file = await tempFile();
		const registry = new RemoteRegistry(async () => ({ base: "http://127.0.0.1:41000", close: async () => {} }) as never);
		const ipc = fakeIpc();
		const cloudRequest = vi.fn();
		let account = "";
		registerRemotes(ipc.ipcMain, {
			file, registry, cloudRequest, getAccountId: async () => account, identity: async () => "h_mini", probe: async () => "online",
			requireAccount: async () => { throw new ExpectedIpcError("Sign in to Orchestrator Cloud to use remote hosts."); },
		});
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
		await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).rejects.toThrow(/does not belong/);
		await expect(ipc.invoke("remotes:add", { label: "mini", url: "https://mini.example.ts.net", password: "code" })).resolves.toBe("online");
		await expect(ipc.invoke("remotes:connect", "https://mini.example.ts.net", "h_mini")).resolves.toMatchObject({ hostId: "h_mini" });
		await expect(ipc.invoke("remotes:rename", "https://mini.example.ts.net", "Mac mini")).resolves.toBe(false);
		await expect(ipc.invoke("remotes:syncAccountHosts", "")).rejects.toThrow(/Sign in/);
		await expect(ipc.invoke("remotes:linkAccountHost", "https://mini.example.ts.net")).rejects.toThrow(/Sign in/);
		expect(cloudRequest).not.toHaveBeenCalled();
		account = TEST_ACCOUNT;
		await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(2);
	});

	it("hides account-owned credentials and rejects their use while signed out", async () => {
		const file = await tempFile();
		const original = await readFile(file, "utf8");
		const probe = vi.fn(async () => "online" as const);
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, getAccountId: async () => "", probe });
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
		await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).rejects.toThrow(/does not belong/);
		await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { password: "new" })).rejects.toThrow(/does not belong/);
		await expect(ipc.invoke("remotes:remove", "http://192.0.2.1:1")).rejects.toThrow(/does not belong/);
		await expect(ipc.invoke("remotes:previewUrl", "h_workbox", "s_1", "http://localhost:3000")).rejects.toThrow(/does not belong/);
		await expect(ipc.invoke("remotes:previewUrls", "h_workbox", [{ sessionId: "s_1", sourceUrl: "http://localhost:3000" }])).rejects.toThrow(/does not belong/);
		await expect(ipc.invoke("remotes:resolvePreviewUrl", "h_workbox", "s_1", "http://localhost:3000")).rejects.toThrow(/does not belong/);
		expect(probe).not.toHaveBeenCalled();
		expect(await readFile(file, "utf8")).toBe(original);
	});

	it("requires sign-in for account host synchronization", async () => {
		const file = await tempFile();
		const original = await readFile(file, "utf8");
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, getAccountId: async () => "" });
		await expect(ipc.invoke("remotes:syncAccountHosts", "")).rejects.toThrow(/Sign in/);
		expect(await readFile(file, "utf8")).toBe(original);
	});

	it("maps a list of preview addresses for an owned host in one call, in order", async () => {
		const file = await tempFile();
		const registry = new RemoteRegistry(async () => { throw new Error("unused"); });
		const previewUrl = vi.spyOn(registry, "previewUrl").mockImplementation((_hostId, sessionId, sourceUrl) => `http://127.0.0.1:41000/${sessionId}?u=${encodeURIComponent(sourceUrl)}`);
		const requireAccount = vi.fn(signedIn);
		const getAccountId = vi.fn(async () => TEST_ACCOUNT);
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry, requireAccount, getAccountId, localIdentity: async () => "h_self" });
		const requests = [
			{ sessionId: "s_1", sourceUrl: "http://localhost:3000/a.html" },
			{ sessionId: "s_2", sourceUrl: "http://localhost:3000/b.png" },
			{ sessionId: "s_1", sourceUrl: "http://localhost:3000/c.md" },
		];
		await expect(ipc.invoke("remotes:previewUrls", "h_workbox", requests)).resolves.toEqual(requests.map(({ sessionId, sourceUrl }) => `http://127.0.0.1:41000/${sessionId}?u=${encodeURIComponent(sourceUrl)}`));
		expect(previewUrl).toHaveBeenCalledTimes(3);
		expect(requireAccount).not.toHaveBeenCalled();
		await expect(ipc.invoke("remotes:previewUrls", "h_workbox", [{ sessionId: "s_1" }])).rejects.toThrow(/session and a source URL/);
		await expect(ipc.invoke("remotes:previewUrls", "h_workbox", "not a list")).rejects.toThrow(/must be a list/);
	});

	it("saves the observed host ID and authenticates only after the identity probe", async () => {
		const requests: Array<{ path: string; authorization: string | undefined }> = [];
		const server = createServer((request, response) => {
			requests.push({ path: request.url ?? "", authorization: request.headers.authorization });
			response.setHeader("content-type", "application/json");
			response.end(JSON.stringify(request.url === "/api/v1/identity"
				? { hostId: "h_new", apiVersion: 1 }
				: { status: "ok", service: "agent-orchestrator-daemon", pid: 1234 }));
		});
		await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
		try {
			const address = server.address();
			if (!address || typeof address === "string") throw new Error("missing test port");
			const url = `http://127.0.0.1:${address.port}`;
			const file = await tempFile();
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file,
				requireAccount: signedIn,
				registry: new RemoteRegistry(async () => { throw new Error("unused"); }),
			});
			await expect(ipc.invoke("remotes:add", { label: "mini", url, password: "secret" })).resolves.toBe("online");
			const saved = JSON.parse(await readFile(file, "utf8")).remotes as Array<{ url: string; hostId: string }>;
			expect(saved.find((entry) => entry.url === url)?.hostId).toBe("h_new");
			expect(requests[0]).toEqual({ path: "/api/v1/identity", authorization: undefined });
			expect(requests.filter((request) => request.authorization)).toEqual([
				{ path: "/healthz", authorization: "Bearer secret" },
			]);
		} finally {
			await new Promise<void>((resolve) => server.close(() => resolve()));
		}
	});

	it("refuses a changed host before sending the saved password", async () => {
		let authenticated = false;
		const server = createServer((request, response) => {
			if (request.headers.authorization) authenticated = true;
			response.setHeader("content-type", "application/json");
			response.end(JSON.stringify(request.url === "/api/v1/identity"
				? { hostId: "h_other", apiVersion: 1 }
				: { status: "ok", service: "agent-orchestrator-daemon", pid: 1234 }));
		});
		await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
		try {
			const address = server.address();
			if (!address || typeof address === "string") throw new Error("missing test port");
			const url = `http://127.0.0.1:${address.port}`;
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ label: "workbox", url, password: "secret", hostId: "h_expected", accountUserId: TEST_ACCOUNT }] }));
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file,
				requireAccount: signedIn,
				registry: new RemoteRegistry(async () => { throw new Error("proxy must not start"); }),
			});
			await expect(ipc.invoke("remotes:connect", url)).rejects.toThrow(/identity|host/i);
			expect(authenticated).toBe(false);
		} finally {
			await new Promise<void>((resolve) => server.close(() => resolve()));
		}
	});

	it("reports an incompatible host before sending or saving its credential", async () => {
		let authenticated = false;
		const server = createServer((request, response) => {
			if (request.headers.authorization) authenticated = true;
			response.setHeader("content-type", "application/json");
			response.end(JSON.stringify({ hostId: "h_new", apiVersion: 2 }));
		});
		await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
		try {
			const address = server.address();
			if (!address || typeof address === "string") throw new Error("missing test port");
			const url = `http://127.0.0.1:${address.port}`;
			const file = await tempFile();
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file,
				requireAccount: signedIn,
				registry: new RemoteRegistry(async () => { throw new Error("proxy must not start"); }),
			});
			await expect(ipc.invoke("remotes:add", { label: "new", url, password: "secret" })).resolves.toBe("incompatible");
			expect(authenticated).toBe(false);
			expect((JSON.parse(await readFile(file, "utf8")).remotes as Array<{ url: string }>).some((host) => host.url === url)).toBe(false);
		} finally {
			await new Promise<void>((resolve) => server.close(() => resolve()));
		}
	});

	it("keeps the real host connected when another saved host points at its URL", async () => {
		const file = await tempFile();
		const url = "http://127.0.0.1:9123";
		await writeFile(file, JSON.stringify({ remotes: [
			{ hostId: "h_a", label: "A", url, password: "a", accountUserId: TEST_ACCOUNT },
			{ hostId: "h_b", label: "B", url, password: "b", accountUserId: TEST_ACCOUNT },
		] }));
		const closed = vi.fn().mockResolvedValue(undefined);
		const registry = new RemoteRegistry(async () => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId, sourceUrl) => sourceUrl, resolvePreviewUrl: (_sessionId, viewedUrl) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close: closed }));
		await registry.connect({ hostId: "h_b", label: "B", url, password: "b", accountUserId: TEST_ACCOUNT });
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry, requireAccount: signedIn, identity: async () => "h_b", probe: async () => "online" });

		await expect(ipc.invoke("remotes:connect", url, "h_a")).rejects.toThrow(/identity changed/);
		await expect(ipc.invoke("remotes:connect", url, "h_b")).resolves.toMatchObject({ hostId: "h_b" });
		expect(closed).not.toHaveBeenCalled();
	});

	it("connects, syncs, lists, edits and removes hosts while another host's probe hangs", async () => {
		const file = await tempFile();
		const dead = "http://192.0.2.9:1";
		const live = "http://192.0.2.1:1";
		await writeFile(file, JSON.stringify({ remotes: [
			{ hostId: "h_dead", label: "Dead", url: dead, password: "d", accountUserId: TEST_ACCOUNT },
			{ hostId: "h_workbox", label: "workbox", url: live, password: "old", accountUserId: TEST_ACCOUNT },
		] }));
		let answerDead: (hostId: string) => void = () => undefined;
		const deadAnswered = new Promise<string>((resolve) => { answerDead = resolve; });
		const identity = vi.fn(async (entry: { url: string }) => entry.url === dead ? deadAnswered : "h_workbox");
		const start = vi.fn(async () => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId: string, sourceUrl: string) => sourceUrl, resolvePreviewUrl: (_sessionId: string, viewedUrl: string) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close: async () => {} }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, identity, probe: async () => "online" });

		const deadConnect = ipc.invoke("remotes:connect", dead, "h_dead");
		await vi.waitFor(() => expect(identity).toHaveBeenCalledWith(expect.objectContaining({ url: dead })));
		await expect(ipc.invoke("remotes:connect", live, "h_workbox")).resolves.toMatchObject({ hostId: "h_workbox" });
		await expect(ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT)).resolves.toBeUndefined();
		await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(2);
		await expect(ipc.invoke("remotes:update", live, { label: "Renamed" })).resolves.toBe("online");
		await expect(ipc.invoke("remotes:connect", live, "h_workbox")).resolves.toMatchObject({ label: "Renamed" });
		// Removing the silent host does not wait for its check, and the late answer does not bring it back.
		await ipc.invoke("remotes:remove", dead);
		start.mockClear();
		answerDead("h_dead");
		await expect(deadConnect).rejects.toThrow(/edited or removed/);
		expect(start).not.toHaveBeenCalled();
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([{ accountUserId: TEST_ACCOUNT, hostId: "h_workbox", label: "Renamed", url: live }]);
	});

	it("applies an edit made during the same host's check after it, and never connects with the old password again", async () => {
		const file = await tempFile();
		const url = "http://192.0.2.1:1";
		let answer: (hostId: string) => void = () => undefined;
		const identity = vi.fn(async () => "h_workbox").mockImplementationOnce(() => new Promise<string>((resolve) => { answer = resolve; }));
		const close = vi.fn(async () => {});
		const start = vi.fn(async (_entry: { password: string }) => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId: string, sourceUrl: string) => sourceUrl, resolvePreviewUrl: (_sessionId: string, viewedUrl: string) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (value: string) => value, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, identity, probe: async () => "online" });
		const checking = ipc.invoke("remotes:connect", url, "h_workbox");
		await vi.waitFor(() => expect(identity).toHaveBeenCalledOnce());
		const edit = ipc.invoke("remotes:update", url, { password: "new" });
		const again = ipc.invoke("remotes:connect", url, "h_workbox");
		answer("h_workbox");
		await checking;
		await expect(edit).resolves.toBe("online");
		await again;
		expect(close).toHaveBeenCalledOnce();
		expect(start.mock.calls.map(([entry]) => entry.password)).toEqual(["old", "new"]);
	});

	it("returns an expected failure as a value and logs each new reason once, without an address or password", async () => {
		const log = vi.spyOn(console, "log").mockImplementation(() => undefined);
		try {
			const ipc = fakeIpc();
			let answer: Awaited<ReturnType<NonNullable<RemotesIpcDeps["probe"]>>> = { health: "offline", code: "timeout" };
			registerRemotes(ipc.ipcMain, {
				file: await tempFile(), registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }), requireAccount: signedIn,
				identity: async () => "h_workbox", probe: async () => answer,
			});
			const check = () => ipc.invoke("remotes:connect", "http://192.0.2.1:1", "h_workbox", true);
			await expect(check()).resolves.toEqual({ failure: "host http://192.0.2.1:1 is offline" });
			await check();
			await check();
			answer = "unauthorized";
			await check();
			const lines = log.mock.calls.map(([line]) => String(line));
			expect(lines).toEqual([
				expect.stringMatching(/^\[remotes\] host=h_workbox check failed code=timeout attempt=1 durationMs=\d+$/),
				expect.stringMatching(/^\[remotes\] host=h_workbox check failed code=unauthorized attempt=4 durationMs=\d+$/),
			]);
		} finally { log.mockRestore(); }
	});

	it.each(["is checked", "waits behind another check"])("does not save a removed host again when it is removed while its new add %s", async (stage) => {
		const file = await tempFile();
		const url = "http://192.0.2.1:1";
		const queued = stage !== "is checked";
		const answers: (() => void)[] = [];
		const probe = vi.fn(() => new Promise<RemoteHealth>((resolve) => { answers.push(() => resolve("online")); }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }), requireAccount: signedIn,
			identity: async () => "h_workbox", probe, pair: async () => ({ kind: "unsupported" }),
		});
		const checking = queued ? ipc.invoke("remotes:connect", url).catch(() => undefined) : undefined;
		if (queued) await vi.waitFor(() => expect(answers).toHaveLength(1));
		const adding = ipc.invoke("remotes:add", { label: "workbox", url, password: "again" });
		const refused = expect(adding).rejects.toThrow(/removed before it was saved/);
		if (!queued) await vi.waitFor(() => expect(answers).toHaveLength(1));
		await ipc.invoke("remotes:remove", url);
		answers[0]();
		await checking;
		if (queued) {
			await vi.waitFor(() => expect(answers).toHaveLength(2));
			answers[1]();
		}
		await refused;
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toEqual([]);
	});

	it("reports an unreachable new address as offline without changing the saved host", async () => {
		const file = await tempFile();
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file,
			requireAccount: signedIn,
			registry: new RemoteRegistry(async () => { throw new Error("proxy must not start"); }),
			identity: async () => { throw new TypeError("fetch failed"); },
		});

		await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { url: "https://new.trycloudflare.com" })).resolves.toBe("offline");
		expect((JSON.parse(await readFile(file, "utf8")).remotes as Array<{ url: string }>)[0].url).toBe("http://192.0.2.1:1");
	});

	it("lists hosts without their passwords", async () => {
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file: await tempFile(), registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn });
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([{ hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", accountUserId: TEST_ACCOUNT }]);
	});

	it("saves a new host only after it answers as a daemon", async () => {
		const ipc = fakeIpc();
		const file = await tempFile();
		const probe = vi.fn().mockResolvedValueOnce("offline" as const).mockResolvedValueOnce("online" as const);
		registerRemotes(ipc.ipcMain, {
			file,
			requireAccount: signedIn,
			registry: new RemoteRegistry(async () => { throw new Error("unused"); }),
			probe,
			identity: async () => "h_mini",
		});
		const mini = { label: "mini", url: "http://192.0.2.9:9", password: "m" };

		await expect(ipc.invoke("remotes:add", mini)).resolves.toBe("offline");
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toHaveLength(1);

		await expect(ipc.invoke("remotes:add", mini)).resolves.toBe("online");
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toHaveLength(2);
		expect(JSON.parse(await readFile(file, "utf8")).remotes[1].hostId).toBe("h_mini");
	});

	it("drops the proxy of a removed host", async () => {
		const ipc = fakeIpc();
		const closed = vi.fn().mockResolvedValue(undefined);
		const registry = new RemoteRegistry(async () => ({ base: "http://127.0.0.1:7654/token", previewUrl: (_sessionId, sourceUrl) => sourceUrl, resolvePreviewUrl: (_sessionId, viewedUrl) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close: closed }));
		await registry.connect({ hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old" });
		registerRemotes(ipc.ipcMain, { file: await tempFile(), registry, requireAccount: signedIn });
		await ipc.invoke("remotes:remove", "http://192.0.2.1:1");
		expect(closed).toHaveBeenCalledOnce();
	});

	it("keeps a pruned import until its decision sync stops", async () => {
		const file = await tempFile();
		await writeFile(file, JSON.stringify({ remotes: [] }));
		let listing = cloudListing({ hostId: "h_cloud", label: "Cloud", url: "https://cloud.example" });
		let daemonStatus = 500;
		const deletes: string[] = [];
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }),
			requireAccount: signedIn, getAccountId: async () => "user-a",
			cloudRequest: (...args) => listing(...args),
			localDaemonRequest: async (method, path) => {
				if (method === "DELETE") deletes.push(path);
				return { status: daemonStatus, body: "{}" };
			},
		});
		await ipc.invoke("remotes:syncAccountHosts", "user-a");
		listing = cloudListing();
		await ipc.invoke("remotes:syncAccountHosts", "user-a");
		expect((await ipc.invoke("remotes:list") as { hostId: string }[]).map((host) => host.hostId)).toEqual(["h_cloud"]);
		daemonStatus = 204;
		await ipc.invoke("remotes:syncAccountHosts", "user-a");
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
		expect(deletes).toEqual(["/api/v1/decision-peers/h_cloud", "/api/v1/decision-peers/h_cloud"]);
	});

	it("imports only the signed-in account's hosts and prunes removed imports", async () => {
		const file = await tempFile();
		await writeFile(file, JSON.stringify({ remotes: [
			{ hostId: "h_manual", label: "Manual", url: "https://manual.example", password: "password", accountUserId: "user-a" },
			{ hostId: "h_other", label: "Other", url: "https://other.example", password: "password", accountUserId: "user-b" },
		] }));
		let account = "user-a";
		let listing = cloudListing({ hostId: "h_cloud", label: "Cloud", url: "https://cloud.example" });
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }),
			requireAccount: signedIn, getAccountId: async () => account,
			cloudRequest: (...args) => listing(...args),
		});
		await ipc.invoke("remotes:syncAccountHosts", "user-a");
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([
			{ hostId: "h_manual", label: "Manual", url: "https://manual.example", accountUserId: "user-a" },
			{ hostId: "h_cloud", label: "Cloud", url: "https://cloud.example", accountUserId: "user-a" },
		]);
		listing = cloudListing();
		await ipc.invoke("remotes:syncAccountHosts", "user-a");
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([
			{ hostId: "h_manual", label: "Manual", url: "https://manual.example", accountUserId: "user-a" },
		]);
		account = "user-b";
		listing = cloudListing({ hostId: "h_leak", label: "Leak", url: "https://leak.example" });
		await expect(ipc.invoke("remotes:syncAccountHosts", "user-a")).rejects.toThrow(/Account changed/);
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([
			{ hostId: "h_other", label: "Other", url: "https://other.example", accountUserId: "user-b" },
		]);
	});

	it.each(["pairing-password", "b".repeat(64)])("preserves a local pairing through account import and pruning (%s)", async (password) => {
		const file = await tempFile();
		await writeFile(file, JSON.stringify({ remotes: [
			{ hostId: "h_legacy", label: "Old", url: "https://old.example", password },
		] }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }),
			requireAccount: signedIn, getAccountId: async () => "user-a",
			cloudRequest: cloudListing({ hostId: "h_legacy", label: "Discovered", url: "https://new.example" }),
		});

		await ipc.invoke("remotes:syncAccountHosts", "user-a");
		await expect(ipc.invoke("remotes:list")).resolves.toEqual([
			{ hostId: "h_legacy", label: "Discovered", url: "https://new.example" },
		]);
		const saved = JSON.parse(await readFile(file, "utf8")) as { remotes: Array<{ password: string }> };
		expect(saved.remotes[0]?.password).toBe(password);
	});

	it("links a paired host to the account without returning its token", async () => {
		const token = "b".repeat(64);
		const server = createServer((req, res) => {
			res.setHeader("Content-Type", "application/json");
			res.end(JSON.stringify(req.url === "/api/v1/remote-host/account-token" && req.headers.authorization === "Bearer old"
				? { hostId: "h_workbox", token, hostKey: "k".repeat(43) } : {}));
		});
		await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
		try {
			const url = `http://127.0.0.1:${(server.address() as { port: number }).port}`;
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_workbox", label: "workbox", url, password: "old", accountUserId: TEST_ACCOUNT }] }));
			const requests: Array<{ method: string; path: string; body?: unknown; deadline: boolean }> = [];
			let finishRegistration = () => {};
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, identity: async () => "h_workbox",
				cloudRequest: async (method, path, options) => {
					requests.push({ method, path, body: options?.body, deadline: options?.signal !== undefined });
					if (method === "PUT") await new Promise<void>((resolve) => { finishRegistration = resolve; });
					return { status: 200, body: method === "GET" ? '{"hosts":[],"hostKeys":true}' : "" };
				},
			});
			const linked = ipc.invoke("remotes:linkAccountHost", url);
			await vi.waitFor(() => expect(requests).toHaveLength(2));
			// AO Cloud may take more than a minute to register; other handlers do not wait for it.
			await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(1);
			finishRegistration();
			await expect(linked).resolves.toBeUndefined();
			expect(requests).toEqual([
				{ method: "GET", path: "/api/cloud/v1/me/hosts", body: undefined, deadline: true },
				{ method: "PUT", path: "/api/cloud/v1/me/hosts/h_workbox", body: { label: "workbox", url, token, hostKey: "k".repeat(43) }, deadline: false },
			]);
		} finally {
			server.close();
		}
	});

	it.each(["moved by a sync", "removed"])("links a host that was %s while it issued its token only if it is still saved", async (change) => {
		const token = "b".repeat(64);
		let issue = () => {};
		const server = createServer((_req, res) => { issue = () => { res.setHeader("Content-Type", "application/json"); res.end(JSON.stringify({ hostId: "h_workbox", token })); }; });
		await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
		try {
			const url = `http://127.0.0.1:${(server.address() as { port: number }).port}`;
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_workbox", label: "workbox", url, password: "old", accountUserId: TEST_ACCOUNT }] }));
			const puts: unknown[] = [];
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, identity: async () => "h_workbox",
				cloudRequest: async (method, _path, options) => {
					if (method === "PUT") puts.push(options?.body);
					return { status: 200, body: JSON.stringify({ hosts: [{ hostId: "h_workbox", label: "workbox", url: "https://before.example", token }] }) };
				},
			});
			const linked = ipc.invoke("remotes:linkAccountHost", url).then(() => "linked", (error: Error) => error.message);
			const idle = issue;
			await vi.waitFor(() => expect(issue).not.toBe(idle));
			if (change === "removed") await ipc.invoke("remotes:remove", url);
			else await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			issue();
			expect(await linked).toMatch(change === "removed" ? /removed before this was saved/ : /^linked$/);
			expect(puts).toHaveLength(change === "removed" ? 0 : 1);
		} finally {
			server.close();
		}
	});

	it("asks a host for no account token once it was removed", async () => {
		const requests: string[] = [];
		const server = createServer((req, res) => { requests.push(req.url ?? ""); res.end("{}"); });
		await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
		try {
			const url = `http://127.0.0.1:${(server.address() as { port: number }).port}`;
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_workbox", label: "workbox", url, password: "old", accountUserId: TEST_ACCOUNT }] }));
			let answer = (_hostId: string) => {};
			const identity = vi.fn(() => new Promise<string>((resolve) => { answer = resolve; }));
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, identity,
				cloudRequest: async () => ({ status: 200, body: '{"hosts":[]}' }),
			});
			const linked = ipc.invoke("remotes:linkAccountHost", url).then(() => "linked", (error: Error) => error.message);
			await vi.waitFor(() => expect(identity).toHaveBeenCalledOnce());
			await ipc.invoke("remotes:remove", url);
			answer("h_workbox");
			expect(await linked).toMatch(/removed before this was saved/);
			expect(requests).toEqual([]);
		} finally {
			server.close();
		}
	});

	it.each([
		["linked", "stays removed"], ["renamed", "stays removed"],
		["linked", "stays removed after a sync brought it back"], ["linked", "stays removed when the answer is lost"], ["linked", "stays listed once paired again"],
	])("a host removed while AO Cloud registers it as %s %s", async (action, outcome) => {
		const token = "b".repeat(64);
		const server = createServer((_req, res) => { res.setHeader("Content-Type", "application/json"); res.end(JSON.stringify({ hostId: "h_workbox", token })); });
		await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
		try {
			const url = `http://127.0.0.1:${(server.address() as { port: number }).port}`;
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_workbox", label: "workbox", url, password: "old", accountUserId: TEST_ACCOUNT }] }));
			const host = { hostId: "h_workbox", label: "workbox", url, token };
			let listed = action === "renamed" ? [host] : [];
			let finishRegistration: (() => void) | undefined;
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online",
				cloudRequest: async (method) => {
					if (method === "PUT") {
						listed = [host];
						await new Promise<void>((resolve) => { finishRegistration = resolve; });
						if (outcome.includes("lost")) throw new TypeError("fetch failed");
					}
					if (method === "DELETE") listed = [];
					return { status: 200, body: method === "GET" ? JSON.stringify({ hosts: listed }) : "" };
				},
			});
			const published = (action === "renamed" ? ipc.invoke("remotes:rename", url, "Office") : ipc.invoke("remotes:linkAccountHost", url)).then(() => "saved", (error: Error) => error.message);
			await vi.waitFor(() => expect(finishRegistration).toBeDefined());
			await ipc.invoke("remotes:remove", url);
			if (outcome.includes("sync")) await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			if (outcome.includes("paired")) await ipc.invoke("remotes:add", { label: "workbox", url, password: "new" });
			finishRegistration?.();
			expect(await published).toMatch(action === "renamed" || outcome.includes("paired") ? /^saved$/ : /removed before this was saved/);
			await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(outcome.includes("paired") ? 1 : 0);
			expect(listed).toHaveLength(outcome.includes("paired") ? 1 : 0);
		} finally {
			server.close();
		}
	});

	it("does not save an edit onto a credential a sync brought in while the edit was checked", async () => {
		const file = await tempFile();
		const url = "https://old.example";
		await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_cloud", label: "Cloud", url, password: "a".repeat(64), accountUserId: TEST_ACCOUNT }] }));
		let finishProbe: ((health: "online") => void) | undefined;
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, identity: async () => "h_cloud",
			probe: () => new Promise((resolve) => { finishProbe = resolve; }),
			cloudRequest: async () => ({ status: 200, body: JSON.stringify({ hosts: [{ hostId: "h_cloud", label: "Cloud", url, token: "b".repeat(64) }] }) }),
		});
		const edited = ipc.invoke("remotes:update", url, { label: "Cloud", url: "https://new.example" }).then(() => "saved", (error: Error) => error.message);
		await vi.waitFor(() => expect(finishProbe).toBeDefined());
		await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
		finishProbe?.("online");
		expect(await edited).toMatch(/changed or removed before this edit was saved/);
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toEqual([expect.objectContaining({ url, password: "b".repeat(64) })]);
	});

	it("keeps a host paired and linked again while an older removal is still being taken off the account", async () => {
		const token = "b".repeat(64);
		let accountReads = 0;
		let readsWhenIssued = 0;
		const server = createServer((_req, res) => { readsWhenIssued = accountReads; res.setHeader("Content-Type", "application/json"); res.end(JSON.stringify({ hostId: "h_workbox", token })); });
		await new Promise<void>((resolve) => server.listen(0, "127.0.0.1", resolve));
		try {
			const url = `http://127.0.0.1:${(server.address() as { port: number }).port}`;
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_workbox", label: "workbox", url, password: "old", accountUserId: TEST_ACCOUNT }] }));
			const calls: string[] = [];
			const waiting: Record<string, () => void> = {};
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online",
				getAccountId: async () => { accountReads += 1; return TEST_ACCOUNT; },
				cloudRequest: async (method) => {
					if (method === "GET") return { status: 200, body: '{"hosts":[]}' };
					calls.push(method);
					if (!waiting[method]) await new Promise<void>((resolve) => { waiting[method] = resolve; });
					calls.push(`${method} done`);
					return { status: 200, body: "" };
				},
			});
			const older = ipc.invoke("remotes:linkAccountHost", url).catch(() => undefined);
			await vi.waitFor(() => expect(waiting.PUT).toBeDefined());
			await ipc.invoke("remotes:remove", url);
			waiting.PUT();
			await vi.waitFor(() => expect(waiting.DELETE).toBeDefined());
			await ipc.invoke("remotes:add", { label: "workbox", url, password: "new" });
			readsWhenIssued = Infinity;
			const newer = ipc.invoke("remotes:linkAccountHost", url);
			// The account is read once more between the issued token and the registration.
			await vi.waitFor(() => expect(accountReads).toBeGreaterThan(readsWhenIssued));
			for (let read = 0; read < 3; read += 1) await ipc.invoke("remotes:list");
			waiting.DELETE();
			await Promise.all([older, newer]);
			expect(calls).toEqual(["PUT", "PUT done", "DELETE", "DELETE done", "PUT", "PUT done"]);
		} finally {
			server.close();
		}
	});

	it("keeps a host on the account when another host at its old address is removed during a rename", async () => {
		const file = await tempFile();
		const url = "https://old.example";
		const renamed = { hostId: "h_renamed", label: "Renamed", url, token: "b".repeat(64) };
		await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_renamed", label: "Renamed", url, password: renamed.token, accountUserId: TEST_ACCOUNT }] }));
		let listed = [renamed];
		const methods: string[] = [];
		let finishRegistration: (() => void) | undefined;
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn,
			cloudRequest: async (method) => {
				methods.push(method);
				if (method === "PUT") await new Promise<void>((resolve) => { finishRegistration = resolve; });
				return { status: 200, body: method === "GET" ? JSON.stringify({ hosts: listed }) : "" };
			},
		});
		const rename = ipc.invoke("remotes:rename", url, "Office");
		await vi.waitFor(() => expect(finishRegistration).toBeDefined());
		listed = [{ ...renamed, url: "https://moved.example" }, { hostId: "h_other", label: "Other", url, token: "c".repeat(64) }];
		await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
		await ipc.invoke("remotes:remove", url);
		finishRegistration?.();
		await rename;
		expect(methods).not.toContain("DELETE");
	});

	it("renames an offline host on the account without contacting it or changing its address, token or saved password", async () => {
		const file = await tempFile();
		const url = "https://old.example";
		await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_workbox", label: "workbox", url, password: "pairing-password", accountUserId: TEST_ACCOUNT }] }));
		let listed = [{ hostId: "h_workbox", label: "workbox", url: "https://moved.example", token: "b".repeat(64) }];
		const puts: unknown[] = [];
		let account = TEST_ACCOUNT;
		let switchTo = "";
		const offline = vi.fn(async () => { throw new Error("offline"); });
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, getAccountId: async () => account, identity: offline, probe: offline,
			cloudRequest: async (method, path, options) => {
				if (method === "GET") return { status: 200, body: JSON.stringify({ hosts: listed }) };
				puts.push([path, options?.body, options?.account]);
				account = switchTo || account;
				return { status: 204, body: "" };
			},
		});
		await expect(ipc.invoke("remotes:rename", url, ` ${"日".repeat(30)} `)).resolves.toBe(true);
		const label = "日".repeat(21);
		expect(puts).toEqual([["/api/cloud/v1/me/hosts/h_workbox", { label, url: "https://moved.example", token: "b".repeat(64) }, TEST_ACCOUNT]]);
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toEqual([expect.objectContaining({ label, url, password: "pairing-password" })]);
		expect(offline).not.toHaveBeenCalled();
		listed = [];
		await expect(ipc.invoke("remotes:rename", url, "Office")).resolves.toBe(false);
		expect(puts).toHaveLength(1);

		const unowned = { hostId: "h_workbox", label: "workbox", url, password: "pairing-password" };
		await writeFile(file, JSON.stringify({ remotes: [unowned] }));
		listed = [{ hostId: "h_workbox", label: "workbox", url, token: "b".repeat(64) }];
		switchTo = "other-account";
		await ipc.invoke("remotes:rename", url, "Office");
		expect(puts).toHaveLength(2);
		expect(JSON.parse(await readFile(file, "utf8")).remotes).toEqual([unowned]);
	});

	it("lists saved hosts while AO Cloud is slow to list the account's machines", async () => {
		let answer: (response: { status: number; body: string }) => void = () => {};
		const cloudRequest = vi.fn<RemotesIpcDeps["cloudRequest"]>(() => new Promise((resolve) => { answer = resolve; }));
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, { file: await tempFile(), registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn, cloudRequest });
		const synced = ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
		await vi.waitFor(() => expect(cloudRequest).toHaveBeenCalledOnce());
		expect(cloudRequest.mock.calls[0][2]?.signal).toBeInstanceOf(AbortSignal);
		await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(1);
		answer({ status: 200, body: JSON.stringify({ hosts: [{ hostId: "h_cloud", label: "Cloud", url: "https://cloud.example", token: "a".repeat(64) }] }) });
		await synced;
		await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(2);
	});

	// The Cloud proxy rejects an unreachable Cloud as an expected IPC error
	// carrying fetch's own "fetch failed". Host sync still shows its own message,
	// while an expected error that is not a dropped connection passes through.
	it.each([
		["unreachable", new ExpectedIpcError("fetch failed", { cause: Object.assign(new TypeError("fetch failed"), { cause: { code: "ECONNREFUSED" } }) }), "Orchestrator Cloud did not answer the host sync."],
		["expected", new ExpectedIpcError("Sign in to Orchestrator Cloud to use remote hosts."), "Sign in to Orchestrator Cloud to use remote hosts."],
	])("explains a host sync the Cloud proxy rejected as %s", async (_name, rejection, message) => {
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file: await tempFile(), registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn,
			cloudRequest: () => Promise.reject(rejection),
		});
		for (const channel of ["remotes:syncAccountHosts", "remotes:linkAccountHost"]) {
			const error = await ipc.invoke(channel, channel.endsWith("Hosts") ? TEST_ACCOUNT : "http://192.0.2.1:1").then(() => null, (cause: unknown) => cause);
			expect(error).toBeInstanceOf(ExpectedIpcError);
			expect((error as Error).message).toBe(message);
		}
	});

	it.each(["silent", "unreachable"])("gives up on an AO Cloud that is %s without holding other handlers", async (state) => {
		let signal: AbortSignal | undefined;
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file: await tempFile(), registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn,
			accountDirectoryTimeoutMs: 20,
			cloudRequest: (_method, _path, options) => {
				signal = options?.signal;
				return state === "silent" ? new Promise(() => {}) : Promise.reject(new TypeError("fetch failed"));
			},
		});
		for (const channel of ["remotes:syncAccountHosts", "remotes:linkAccountHost"]) {
			await expect(ipc.invoke(channel, channel.endsWith("Hosts") ? TEST_ACCOUNT : "http://192.0.2.1:1")).rejects.toBeInstanceOf(ExpectedIpcError);
			if (state === "silent") expect(signal?.aborted).toBe(true);
		}
		await expect(ipc.invoke("remotes:list")).resolves.toHaveLength(1);
	});

	it("applies only the newest of two overlapping syncs", async () => {
		const answers: Array<(response: { status: number; body: string }) => void> = [];
		const listing = (label: string) => ({ status: 200, body: JSON.stringify({ hosts: [{ hostId: "h_cloud", label, url: "https://cloud.example", token: "a".repeat(64) }] }) });
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file: await tempFile(), registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn,
			cloudRequest: () => new Promise((resolve) => { answers.push(resolve); }),
		});
		const older = ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
		const newer = ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
		await vi.waitFor(() => expect(answers).toHaveLength(2));
		answers[1](listing("Newer"));
		await newer;
		answers[0](listing("Older"));
		await older;
		await expect(ipc.invoke("remotes:list")).resolves.toContainEqual({ hostId: "h_cloud", label: "Newer", url: "https://cloud.example", accountUserId: "test-account" });
	});

	it.each([
		["a keychain that cannot decrypt them", { encrypt: (text: string) => `sealed:${text}`, decrypt: (): string => { throw new Error("another keychain"); } }],
		["no keychain", null],
	])("syncs over saved passwords it cannot read with %s", async (_name, cipher) => {
		setPasswordCipher(() => cipher);
		try {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [
				{ hostId: "h_paired", label: "Paired", url: "https://paired.example", sealedPassword: "sealed-pairing", accountUserId: TEST_ACCOUNT },
				{ hostId: "h_token", label: "Token", url: "https://token.example", sealedPassword: "sealed-token", accountToken: true, accountUserId: TEST_ACCOUNT,
					coordinationToken: "aoc_saved", coordinationDeviceId: "dev_saved", coordinationParentHash: createHash("sha256").update("a".repeat(64)).digest("hex") },
				{ hostId: "h_gone", label: "Gone", url: "https://gone.example", sealedPassword: "sealed-gone", accountToken: true, accountUserId: TEST_ACCOUNT },
			] }));
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(async () => { throw new Error("unused"); }), requireAccount: signedIn,
				cloudRequest: cloudListing(
					{ hostId: "h_paired", label: "Renamed", url: "https://moved.example" },
					{ hostId: "h_token", label: "Token", url: "https://token.example" },
				),
			});
			await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			// Neither password is replaced by the account token, and the host the account dropped goes.
			expect(JSON.parse(await readFile(file, "utf8")).remotes).toEqual([
				{ hostId: "h_paired", label: "Renamed", url: "https://moved.example", sealedPassword: "sealed-pairing", accountUserId: TEST_ACCOUNT },
				{ hostId: "h_token", label: "Token", url: "https://token.example", sealedPassword: "sealed-token", accountToken: true, accountUserId: TEST_ACCOUNT,
					coordinationToken: "aoc_saved", coordinationDeviceId: "dev_saved", coordinationParentHash: createHash("sha256").update("a".repeat(64)).digest("hex") },
			]);
		} finally {
			setPasswordCipher(() => null);
		}
	});

	describe("agent coordination credentials", () => {
		const coordinationToken = "aoc_" + "d".repeat(64);
		const coordinationDeviceId = "dev_coordination";
		const parentHash = (password: string) => createHash("sha256").update(password).digest("hex");
		const proxy = () => vi.fn(async () => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId: string, sourceUrl: string) => sourceUrl, resolvePreviewUrl: (_sessionId: string, viewedUrl: string) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close: async () => {} }));
		const saved = async (file: string) => (JSON.parse(await readFile(file, "utf8")) as { remotes: Array<Record<string, unknown>> }).remotes;

		it("issues and saves a coordination credential after the full connection is verified", async () => {
			const file = await tempFile();
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => ({ kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId }));
			const start = proxy();
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(start), requireAccount: signedIn,
				identity: async () => "h_workbox", probe: async () => "online", issueCoordination,
			});
			await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
			expect(issueCoordination).toHaveBeenCalledExactlyOnceWith(
				expect.objectContaining({ hostId: "h_workbox", password: "old" }),
				{ name: "Test Mac", platform: process.platform, clientId: "h_this_mac" },
			);
			expect((await saved(file))[0]).toMatchObject({
				coordinationToken, coordinationDeviceId, coordinationParentHash: parentHash("old"),
			});
		});

		it("retries a lost issuance response with the same stable client id", async () => {
			const file = await tempFile();
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => ({ kind: "offline" }))
				.mockResolvedValueOnce({ kind: "offline" })
				.mockResolvedValueOnce({ kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId });
			const registry = new RemoteRegistry(proxy());
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry, requireAccount: signedIn,
				identity: async () => "h_workbox", probe: async () => "online", issueCoordination,
			});

			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			await registry.disconnect("http://192.0.2.1:1");
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(issueCoordination).toHaveBeenCalledTimes(2);
			for (const call of issueCoordination.mock.calls) {
				expect(call[1]).toMatchObject({ clientId: "h_this_mac" });
			}
			expect((await saved(file))[0]).toMatchObject({ coordinationToken, coordinationDeviceId });
		});

		it("reuses a valid coordination credential and refreshes a refused one", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old",
				coordinationToken: "aoc_old", coordinationDeviceId: "dev_old",
				coordinationParentHash: parentHash("old"), accountUserId: TEST_ACCOUNT,
			}] }));
			const probeCoordination = vi.fn<NonNullable<RemotesIpcDeps["probeCoordination"]>>()
				.mockResolvedValueOnce("valid")
				.mockResolvedValueOnce("invalid");
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => ({ kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId }));
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => "retired");
			const registry = new RemoteRegistry(proxy());
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry, requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online",
				probeCoordination, issueCoordination, revokeCoordination,
			});
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(issueCoordination).not.toHaveBeenCalled();
			expect((await saved(file))[0]).toMatchObject({ coordinationToken: "aoc_old" });
			await registry.disconnect("http://192.0.2.1:1");
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(issueCoordination).toHaveBeenCalledOnce();
			expect(revokeCoordination).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ coordinationDeviceId: "dev_old" }), "dev_old");
			expect((await saved(file))[0]).toMatchObject({ coordinationToken });
		});

		it("retires a child whose saved parent fingerprint does not match the full credential", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "new-parent",
				coordinationToken: "aoc_old", coordinationDeviceId: "dev_old",
				coordinationParentHash: parentHash("old-parent"), accountUserId: TEST_ACCOUNT,
			}] }));
			const calls: string[] = [];
			const probeCoordination = vi.fn<NonNullable<RemotesIpcDeps["probeCoordination"]>>(async () => "valid");
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => { calls.push("revoke"); return "retired"; });
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => {
				calls.push("issue");
				return { kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId };
			});
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				identity: async () => "h_workbox", probe: async () => "online",
				probeCoordination, revokeCoordination, issueCoordination,
			});

			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(calls).toEqual(["revoke", "issue"]);
			expect(probeCoordination).not.toHaveBeenCalledWith(expect.objectContaining({ coordinationToken: "aoc_old" }));
			expect((await saved(file))[0]).toMatchObject({
				coordinationToken, coordinationDeviceId, coordinationParentHash: parentHash("new-parent"),
			});
		});

		it("rechecks host identity before every pending-child revoke during reconnect", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old",
				accountUserId: TEST_ACCOUNT, pendingCoordinationDeviceIds: ["dev_one", "dev_two"],
			}] }));
			const identity = vi.fn<NonNullable<RemotesIpcDeps["identity"]>>()
				.mockResolvedValueOnce("h_workbox")
				.mockResolvedValueOnce("h_workbox")
				.mockResolvedValueOnce("h_reassigned");
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => "retired");
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => ({
				kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId,
			}));
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				identity, probe: async () => "online", revokeCoordination, issueCoordination,
			});

			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");

			expect(revokeCoordination).toHaveBeenCalledExactlyOnceWith(expect.anything(), "dev_one");
			expect(issueCoordination).not.toHaveBeenCalled();
			expect((await saved(file))[0]).toMatchObject({ pendingCoordinationDeviceIds: ["dev_two"] });
		});

		it("preserves an account host credential across repeated sync and connect cycles", async () => {
			const file = await tempFile();
			const accountToken = "a".repeat(64);
			let account = TEST_ACCOUNT;
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: accountToken,
				accountUserId: TEST_ACCOUNT, coordinationToken: "aoc_old",
			}] }));
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => ({ kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId }));
			const registry = new RemoteRegistry(proxy());
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry, requireAccount: signedIn, getAccountId: async () => account,
				identity: async () => "h_workbox", probe: async () => "online",
				cloudRequest: cloudListing({ hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1" }),
				probeCoordination: async () => "valid", issueCoordination,
			});

			for (let cycle = 0; cycle < 2; cycle++) {
				await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
				await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
				expect((await saved(file))[0]).toMatchObject({ coordinationToken: "aoc_old" });
				await registry.disconnect("http://192.0.2.1:1");
			}
			expect(issueCoordination).not.toHaveBeenCalled();

			account = "other-account";
			await ipc.invoke("remotes:syncAccountHosts", account);
			expect((await saved(file))[0]).not.toHaveProperty("coordinationToken");
		});

		it("preserves an explicitly revoked child instead of silently replacing it", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old",
				coordinationToken: "aoc_revoked", coordinationDeviceId: "dev_revoked",
				coordinationParentHash: parentHash("old"), accountUserId: TEST_ACCOUNT,
			}] }));
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => {
				throw new Error("revoked coordination credential must not be replaced");
			});
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				identity: async () => "h_workbox", probe: async () => "online",
				probeCoordination: async () => "revoked", issueCoordination,
			});

			await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
			expect(issueCoordination).not.toHaveBeenCalled();
			expect((await saved(file))[0]).toMatchObject({ coordinationToken: "aoc_revoked", coordinationDeviceId: "dev_revoked" });
		});

		it("retires the old child before issuing under a rotated account credential", async () => {
			const file = await tempFile();
			const oldAccountToken = "a".repeat(64);
			const newAccountToken = "b".repeat(64);
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: oldAccountToken,
				accountUserId: TEST_ACCOUNT, coordinationToken: "aoc_old", coordinationDeviceId: "dev_old",
				coordinationParentHash: parentHash(oldAccountToken),
			}] }));
			const calls: string[] = [];
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => { calls.push("revoke"); return "retired"; });
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => {
				calls.push("issue");
				return { kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId };
			});
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				identity: async () => "h_workbox", probe: async () => "online",
				cloudRequest: async () => ({ status: 200, body: JSON.stringify({ hosts: [{
					hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", token: newAccountToken,
				}] }) }),
				revokeCoordination, issueCoordination,
			});

			await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			expect((await saved(file))[0]).toMatchObject({ password: newAccountToken, pendingCoordinationDeviceIds: ["dev_old"] });
			expect((await saved(file))[0]).not.toHaveProperty("coordinationToken");
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(calls).toEqual(["revoke", "issue"]);
			expect(revokeCoordination).toHaveBeenCalledWith(expect.objectContaining({ password: newAccountToken }), "dev_old");
			expect((await saved(file))[0]).toMatchObject({
				coordinationToken, coordinationDeviceId, coordinationParentHash: parentHash(newAccountToken),
			});
			expect((await saved(file))[0]).not.toHaveProperty("pendingCoordinationDeviceIds");
		});

		it("keeps the desktop usable and reuses one child when persistence and cleanup both fail", async () => {
			const file = await tempFile();
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => ({
				kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId,
			}));
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => "offline");
			const probeCoordination = vi.fn<NonNullable<RemotesIpcDeps["probeCoordination"]>>(async (entry) => entry.coordinationToken === coordinationToken ? "valid" : "invalid");
			const registry = new RemoteRegistry(proxy());
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry, requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online",
				issueCoordination, revokeCoordination, probeCoordination,
			});
			await chmod(dirname(file), 0o500);
			try {
				await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
				await registry.disconnect("http://192.0.2.1:1");
				await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
				expect(issueCoordination).toHaveBeenCalledOnce();
				expect(revokeCoordination).toHaveBeenCalledOnce();
			} finally {
				await chmod(dirname(file), 0o700);
			}
		});

		it("persists an explicitly revoked unsaved child instead of minting another", async () => {
			const file = await tempFile();
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => ({
				kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId,
			}));
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => "offline");
			const registry = new RemoteRegistry(proxy());
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry, requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online",
				issueCoordination, revokeCoordination, probeCoordination: async () => "revoked",
			});
			await chmod(dirname(file), 0o500);
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			await registry.disconnect("http://192.0.2.1:1");
			await chmod(dirname(file), 0o700);

			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(issueCoordination).toHaveBeenCalledOnce();
			expect((await saved(file))[0]).toMatchObject({ coordinationToken, coordinationDeviceId });
		});

		it("retires an unsaved child before issuing under a changed parent", async () => {
			const file = await tempFile();
			let generation = 0;
			const calls: string[] = [];
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => {
				generation++;
				calls.push(`issue-${generation}`);
				return { kind: "issued", token: `aoc_${String(generation).repeat(64)}`, deviceId: `dev_${generation}` };
			});
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async (_entry, id) => {
				calls.push(`revoke-${id}`);
				return calls.filter((call) => call.startsWith("revoke-")).length === 1 ? "offline" : "retired";
			});
			const registry = new RemoteRegistry(proxy());
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry, requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online",
				issueCoordination, revokeCoordination,
			});
			await chmod(dirname(file), 0o500);
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			await registry.disconnect("http://192.0.2.1:1");
			await chmod(dirname(file), 0o700);
			await ipc.invoke("remotes:update", "http://192.0.2.1:1", { password: "new-parent" });

			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(calls).toEqual(["issue-1", "revoke-dev_1", "revoke-dev_1", "issue-2"]);
			expect((await saved(file))[0]).toMatchObject({
				coordinationDeviceId: "dev_2", coordinationParentHash: parentHash("new-parent"),
			});
		});

		it("hides an offline host immediately and retries its durable child cleanup", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old", accountUserId: TEST_ACCOUNT,
				coordinationToken: "aoc_old", coordinationDeviceId: "dev_active", pendingCoordinationDeviceIds: ["dev_pending"],
			}] }));
			let available = false;
			const identity = vi.fn(async () => "h_workbox");
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => available ? "retired" : "offline");
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				identity, revokeCoordination,
			});

			await expect(ipc.invoke("remotes:remove", "http://192.0.2.1:1")).resolves.toBeUndefined();
			await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
			expect(await saved(file)).toEqual([expect.objectContaining({
				cleanupOnly: true,
				pendingCoordinationDeviceIds: ["dev_pending", "dev_active"],
			})]);
			available = true;
			await ipc.invoke("remotes:remove", "http://192.0.2.1:1");
			expect(await saved(file)).toHaveLength(0);
			expect(identity).toHaveBeenCalledTimes(3);
		});

		it("retries local tombstone cleanup while signed out", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old",
				coordinationToken: "aoc_old", coordinationDeviceId: "dev_active",
			}] }));
			let online = false;
			let retry: (() => Promise<void>) | undefined;
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				getAccountId: async () => "", identity: async () => "h_workbox",
				revokeCoordination: async () => online ? "retired" : "offline",
				scheduleCleanupRetry: (callback) => { retry = callback; },
			});

			await ipc.invoke("remotes:remove", "http://192.0.2.1:1");
			expect(await saved(file)).toEqual([expect.objectContaining({ cleanupOnly: true })]);
			online = true;
			expect(retry).toBeTypeOf("function");
			await retry!();
			expect(await saved(file)).toHaveLength(0);
		});

		it("hides an account-pruned host while retaining retryable child cleanup", async () => {
			const file = await tempFile();
			const accountToken = "a".repeat(64);
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: accountToken, accountUserId: TEST_ACCOUNT,
				coordinationToken: "aoc_old", coordinationDeviceId: "dev_active",
			}] }));
			let available = false;
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				cloudRequest: cloudListing(), identity: async () => "h_workbox",
				revokeCoordination: async () => available ? "retired" : "offline",
			});

			await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
			expect(await saved(file)).toEqual([expect.objectContaining({ cleanupOnly: true })]);
			available = true;
			await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			expect(await saved(file)).toHaveLength(0);
		});

		it("never sends a cleanup credential after the saved address changes identity", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{
				hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old", accountUserId: TEST_ACCOUNT,
				coordinationToken: "aoc_old", coordinationDeviceId: "dev_active",
			}] }));
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => "retired");
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				identity: async () => "h_reassigned", revokeCoordination,
			});

			await expect(ipc.invoke("remotes:remove", "http://192.0.2.1:1")).resolves.toBeUndefined();
			expect(revokeCoordination).not.toHaveBeenCalled();
			await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
			expect(await saved(file)).toEqual([expect.objectContaining({ cleanupOnly: true, hostId: "h_workbox" })]);
		});

		it("includes a child known only in memory when a host is removed", async () => {
			const file = await tempFile();
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => ({
				kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId,
			}));
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async () => "offline");
			const registry = new RemoteRegistry(proxy());
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry, requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online",
				issueCoordination, revokeCoordination,
			});
			await chmod(dirname(file), 0o500);
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			await registry.disconnect("http://192.0.2.1:1");
			await chmod(dirname(file), 0o700);

			await expect(ipc.invoke("remotes:remove", "http://192.0.2.1:1")).resolves.toBeUndefined();
			expect(await saved(file)).toEqual([expect.objectContaining({
				cleanupOnly: true,
				pendingCoordinationDeviceIds: [coordinationDeviceId],
			})]);
		});

		it("saves the cleanup of a child issued while its host was being removed", async () => {
			const file = await tempFile();
			let issue: () => void = () => {};
			const issued = new Promise<void>((resolve) => { issue = resolve; });
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => {
				await issued;
				return { kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId };
			});
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, identity: async () => "h_workbox",
				probe: async () => "online", issueCoordination, revokeCoordination: async () => "offline",
			});
			const connecting = ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			await vi.waitFor(() => expect(issueCoordination).toHaveBeenCalledOnce());
			await ipc.invoke("remotes:remove", "http://192.0.2.1:1");
			issue();

			await expect(connecting).rejects.toThrow();
			await expect(ipc.invoke("remotes:list")).resolves.toEqual([]);
			expect(await saved(file)).toEqual([expect.objectContaining({
				cleanupOnly: true, hostId: "h_workbox", pendingCoordinationDeviceIds: [coordinationDeviceId],
			})]);
		});

		it("keeps a child queued while an older cleanup of the same host finishes", async () => {
			const file = await tempFile();
			const row = { hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: "old", accountUserId: TEST_ACCOUNT };
			await writeFile(file, JSON.stringify({ remotes: [row, { ...row, cleanupOnly: true, pendingCoordinationDeviceIds: ["dev_old"] }] }));
			let issue: () => void = () => {};
			const issued = new Promise<void>((resolve) => { issue = resolve; });
			let retireOld: () => void = () => {};
			const oldRetired = new Promise<void>((resolve) => { retireOld = resolve; });
			const issueCoordination = vi.fn<NonNullable<RemotesIpcDeps["issueCoordination"]>>(async () => {
				await issued;
				return { kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId };
			});
			let online = false;
			let retry: () => Promise<void> = async () => {};
			const revokeCoordination = vi.fn<NonNullable<RemotesIpcDeps["revokeCoordination"]>>(async (_entry, id) => {
				if (id !== "dev_old") return online ? "retired" : "offline";
				await oldRetired;
				return "retired";
			});
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, identity: async () => "h_workbox",
				probe: async () => "online", issueCoordination, revokeCoordination,
				scheduleCleanupRetry: (callback) => { retry = callback; },
			});
			const connecting = ipc.invoke("remotes:connect", row.url);
			await vi.waitFor(() => expect(issueCoordination).toHaveBeenCalledOnce());
			await ipc.invoke("remotes:remove", row.url);
			const cleaning = ipc.invoke("remotes:remove", row.url);
			await vi.waitFor(() => expect(revokeCoordination).toHaveBeenCalledWith(expect.anything(), "dev_old"));
			issue();
			await expect(connecting).rejects.toThrow();
			retireOld();
			await cleaning;

			expect(await saved(file)).toEqual([expect.objectContaining({
				cleanupOnly: true, hostId: "h_workbox", pendingCoordinationDeviceIds: [coordinationDeviceId],
			})]);
			online = true;
			await retry();
			expect(revokeCoordination).toHaveBeenLastCalledWith(expect.anything(), coordinationDeviceId);
			expect(await saved(file)).toHaveLength(0);
		});

		it("keeps desktop connections working when the remote release has no issuer", async () => {
			const file = await tempFile();
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn,
				identity: async () => "h_workbox", probe: async () => "online",
				issueCoordination: async () => ({ kind: "unsupported" }),
			});
			await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
			expect((await saved(file))[0]).not.toHaveProperty("coordinationToken");
		});

		it("does not save or connect if the account changes while issuing", async () => {
			const file = await tempFile();
			let account = TEST_ACCOUNT;
			const start = proxy();
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(start), requireAccount: signedIn, getAccountId: async () => account,
				identity: async () => "h_workbox", probe: async () => "online",
				issueCoordination: async () => {
					account = "another-account";
					return { kind: "issued", token: coordinationToken, deviceId: coordinationDeviceId };
				},
			});
			await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).rejects.toThrow(/Account changed/);
			expect(start).not.toHaveBeenCalled();
			expect((await saved(file))[0]).not.toHaveProperty("coordinationToken");
		});
	});

	describe("device tokens", () => {
		const token = "aod_" + "c".repeat(64);
		const proxy = () => vi.fn(async () => ({ base: "http://127.0.0.1:5000/token", previewUrl: (_sessionId: string, sourceUrl: string) => sourceUrl, resolvePreviewUrl: (_sessionId: string, viewedUrl: string) => viewedUrl, agentBrowserUrl: async () => "", isAgentBrowserUrl: () => false, isRenderUrl: () => false, externalUrl: (url: string) => url, openLoopbackTunnel: async () => { throw new Error("no tunnel"); }, loopbackReach: async () => false, close: async () => {} }));
		const saved = async (file: string) => (JSON.parse(await readFile(file, "utf8")) as { remotes: Array<Record<string, unknown>> }).remotes;
		type Pair = NonNullable<RemotesIpcDeps["pair"]>;

		it.each([
			["a one-time code", "pairing-code" as const, undefined],
			["the pairing password", "password" as const, "typed-secret"],
		])("adds a host with %s and saves this device's own token", async (_name, credential, fallbackPassword) => {
			const file = await tempFile();
			const pair = vi.fn<Pair>(async () => ({ kind: "paired", token, credential }));
			const probe = vi.fn(async () => "online" as const);
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, identity: async () => "h_new", probe, pair });
			await expect(ipc.invoke("remotes:add", { label: "New", url: "https://new.example", password: "typed-secret" })).resolves.toBe("online");
			expect(pair).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ url: "https://new.example", hostId: "h_new" }), "typed-secret", { name: "Test Mac", platform: process.platform });
			expect(probe).toHaveBeenCalledWith(expect.objectContaining({ password: token }));
			expect((await saved(file)).find((entry) => entry.hostId === "h_new")).toEqual({
				hostId: "h_new", label: "New", url: "https://new.example", password: token, ...(fallbackPassword ? { fallbackPassword } : {}),
			});
		});

		it("adds a host without device tokens with the typed password, and saves nothing for a refused one", async () => {
			const file = await tempFile();
			const outcomes: Array<Awaited<ReturnType<Pair>>> = [{ kind: "unsupported" }, { kind: "unauthorized" }];
			const probe = vi.fn(async () => "online" as const);
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, identity: async () => "h_new", probe, pair: async () => outcomes.shift()! });
			await expect(ipc.invoke("remotes:add", { label: "New", url: "https://new.example", password: "typed-secret" })).resolves.toBe("online");
			expect((await saved(file)).find((entry) => entry.hostId === "h_new")).toMatchObject({ password: "typed-secret" });
			probe.mockClear();
			await expect(ipc.invoke("remotes:add", { label: "Other", url: "https://other.example", password: "wrong" }, "https://new.example")).resolves.toBe("unauthorized");
			expect(probe).not.toHaveBeenCalled();
			expect(await saved(file)).toHaveLength(2);
		});

		it("swaps a saved pairing password for this device's own token on connect, keeping the password", async () => {
			const file = await tempFile();
			const pair = vi.fn<Pair>(async () => ({ kind: "paired", token, credential: "password" }));
			const start = proxy();
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(start), requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online", pair });
			await expect(ipc.invoke("remotes:connect", "http://192.0.2.1:1")).resolves.toMatchObject({ hostId: "h_workbox" });
			expect(pair).toHaveBeenCalledExactlyOnceWith(expect.anything(), "old", expect.anything());
			expect(start).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ password: token }), expect.any(Function));
			expect(await saved(file)).toEqual([{ hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: token, fallbackPassword: "old", accountUserId: TEST_ACCOUNT }]);
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(pair).toHaveBeenCalledOnce();
			expect(start).toHaveBeenCalledOnce();
		});

		it("asks a host without device tokens once, and never swaps under a live connection", async () => {
			const file = await tempFile();
			const outcomes: Array<Awaited<ReturnType<Pair>>> = [{ kind: "offline" }, { kind: "unsupported" }];
			const pair = vi.fn<Pair>(async () => outcomes.shift() ?? { kind: "paired", token, credential: "password" });
			const start = proxy();
			const registry = new RemoteRegistry(start);
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, { file, registry, requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online", pair });
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(pair).toHaveBeenCalledTimes(1);
			// Connected: the new credential would restart the proxy, so no swap.
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(pair).toHaveBeenCalledTimes(1);
			await registry.disconnect("http://192.0.2.1:1");
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			await registry.disconnect("http://192.0.2.1:1");
			await ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			expect(pair).toHaveBeenCalledTimes(2);
			expect(await saved(file)).toMatchObject([{ password: "old" }]);
		});

		it.each([
			["a host that went back to a release without device tokens", "BAD_PASSWORD", "old"],
			["a host that removed this device", "DEVICE_REVOKED", token],
			["a host whose answer could not be read", undefined, token],
		])("handles a refused token from %s", async (_name, code, expectedPassword) => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: token, fallbackPassword: "old", accountUserId: TEST_ACCOUNT }] }));
			const start = proxy();
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(start), requireAccount: signedIn, identity: async () => "h_workbox",
				probe: async (entry) => entry.password === "old" ? "online" : "unauthorized",
				authErrorCode: async () => code,
			});
			const connected = ipc.invoke("remotes:connect", "http://192.0.2.1:1");
			if (code !== "BAD_PASSWORD") {
				// Removed on purpose: the kept password must not bring the device back.
				await expect(connected).rejects.toThrow(/is unauthorized$/);
				expect(start).not.toHaveBeenCalled();
				expect(await saved(file)).toMatchObject([{ password: token, fallbackPassword: "old" }]);
			} else {
				await expect(connected).resolves.toMatchObject({ hostId: "h_workbox" });
				expect(start).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ password: "old" }), expect.any(Function));
				expect(await saved(file)).toEqual([{ hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: expectedPassword, accountUserId: TEST_ACCOUNT }]);
			}
		});

		it("reuses an issued token when the probe after pairing failed, and saves only an online host", async () => {
			const file = await tempFile();
			const pair = vi.fn<Pair>(async () => ({ kind: "paired", token, credential: "pairing-code" }));
			const answers: RemoteHealth[] = ["offline", "online", "offline", "online"];
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, identity: async (entry) => entry.url === "https://new.example" ? "h_new" : "h_workbox",
				probe: async () => answers.shift()!, pair,
			});
			await expect(ipc.invoke("remotes:add", { label: "New", url: "https://new.example", password: "Code1234" })).resolves.toBe("offline");
			expect((await saved(file)).find((entry) => entry.hostId === "h_new")).toBeUndefined();
			// The retry sends the spent code again; the token issued for it is used instead.
			await expect(ipc.invoke("remotes:add", { label: "New", url: "https://new.example", password: "Code1234" })).resolves.toBe("online");
			expect((await saved(file)).find((entry) => entry.hostId === "h_new")).toMatchObject({ password: token });
			expect(pair).toHaveBeenCalledOnce();
			await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { password: "Code5678" })).resolves.toBe("offline");
			expect((await saved(file)).find((entry) => entry.hostId === "h_workbox")).toMatchObject({ password: "old" });
			await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { password: "Code5678" })).resolves.toBe("online");
			expect((await saved(file)).find((entry) => entry.hostId === "h_workbox")).toMatchObject({ password: token });
			expect(pair).toHaveBeenCalledTimes(2);
		});

		it("keeps an issued token when the host is removed before the edit is saved, so the spent code still works", async () => {
			const file = await tempFile();
			const url = "http://192.0.2.1:1";
			const pair = vi.fn<Pair>(async () => ({ kind: "paired", token, credential: "pairing-code" }));
			let answer: (health: RemoteHealth) => void = () => undefined;
			const probe = vi.fn(async (): Promise<RemoteHealth> => "online").mockImplementationOnce(() => new Promise((resolve) => { answer = resolve; }));
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, identity: async () => "h_workbox", probe, pair });
			const refused = expect(ipc.invoke("remotes:update", url, { password: "Code1234" })).rejects.toThrow(/changed or removed/);
			await vi.waitFor(() => expect(probe).toHaveBeenCalledOnce());
			await ipc.invoke("remotes:remove", url);
			answer("online");
			await refused;
			await expect(ipc.invoke("remotes:add", { label: "workbox", url, password: "Code1234" })).resolves.toBe("online");
			expect(pair).toHaveBeenCalledOnce();
			expect(await saved(file)).toMatchObject([{ hostId: "h_workbox", password: token }]);
		});

		it("pairs a newly typed code instead of reusing an earlier attempt's token", async () => {
			const file = await tempFile();
			const pair = vi.fn<Pair>(async () => ({ kind: "paired", token, credential: "pairing-code" }));
			const answers: RemoteHealth[] = ["offline", "online"];
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, identity: async () => "h_new", probe: async () => answers.shift()!, pair });
			await expect(ipc.invoke("remotes:add", { label: "New", url: "https://new.example", password: "Code1234" })).resolves.toBe("offline");
			await expect(ipc.invoke("remotes:add", { label: "New", url: "https://new.example", password: "Code5678" })).resolves.toBe("online");
			expect(pair).toHaveBeenLastCalledWith(expect.anything(), "Code5678", expect.anything());
			expect(pair).toHaveBeenCalledTimes(2);
		});

		it("never reuses another account's unsaved token", async () => {
			const file = await tempFile();
			let account = TEST_ACCOUNT;
			const pair = vi.fn<Pair>(async () => ({ kind: "paired", token, credential: "pairing-code" }));
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, getAccountId: async () => account,
				identity: async () => "h_new", probe: async () => "offline", pair,
			});
			await expect(ipc.invoke("remotes:add", { label: "New", url: "https://new.example", password: "Code1234" })).resolves.toBe("offline");
			account = "other-account";
			pair.mockResolvedValueOnce({ kind: "unauthorized" });
			await expect(ipc.invoke("remotes:add", { label: "New", url: "https://new.example", password: "wrong" })).resolves.toBe("unauthorized");
			expect(pair).toHaveBeenCalledTimes(2);
			expect((await saved(file)).find((entry) => entry.hostId === "h_new")).toBeUndefined();
		});

		it("swaps a newly typed code when a saved host is edited", async () => {
			const file = await tempFile();
			const pair = vi.fn<Pair>(async () => ({ kind: "paired", token, credential: "pairing-code" }));
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, { file, registry: new RemoteRegistry(proxy()), requireAccount: signedIn, identity: async () => "h_workbox", probe: async () => "online", pair });
			await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { password: "Code1234" })).resolves.toBe("online");
			expect(pair).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ hostId: "h_workbox" }), "Code1234", expect.anything());
			expect(await saved(file)).toEqual([{ hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", password: token, accountUserId: TEST_ACCOUNT }]);
			await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { label: "renamed" })).resolves.toBe("online");
			expect(pair).toHaveBeenCalledOnce();
		});
	});

	describe("lending this Mac", () => {
		const saved = async (file: string) => (JSON.parse(await readFile(file, "utf8")) as { remotes: Array<Record<string, unknown>> }).remotes;
		const registered = async () => {
			const file = await tempFile();
			const ipc = fakeIpc();
			const onLendChange = vi.fn();
			const remotes = registerRemotes(ipc.ipcMain, {
				file,
				requireAccount: signedIn,
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				onLendChange,
			});
			return { file, ipc, remotes, onLendChange };
		};

		it("saves each row with the host and lists the hosts with a row on", async () => {
			const { file, ipc, remotes, onLendChange } = await registered();
			expect(await remotes.lendHosts()).toEqual([]);
			await ipc.invoke("remotes:setLend", "h_workbox", "browser", true);
			await remotes.setLend("h_workbox", "screen", true);
			expect((await saved(file))[0]).toMatchObject({ hostId: "h_workbox", lend: { browser: true, screen: true } });
			expect((await remotes.lendHosts()).map((entry) => entry.hostId)).toEqual(["h_workbox"]);
			await remotes.setLend("h_workbox", "browser", false);
			expect((await saved(file))[0].lend).toEqual({ screen: true });
			expect(onLendChange).toHaveBeenCalledTimes(3);
			await expect(remotes.setLend("h_unknown", "browser", true)).rejects.toThrow(/not one of your remote hosts/);
			await expect(ipc.invoke("remotes:setLend", "h_workbox", "disk", true)).rejects.toThrow();
		});

		it("forgets a removed host but delivers its turn-off after a restart", async () => {
			const { file, ipc, remotes, onLendChange } = await registered();
			await remotes.setLend("h_workbox", "browser", true);
			const [{ url }] = await remotes.lendHosts();
			await ipc.invoke("remotes:remove", url);
			expect(await ipc.invoke("remotes:list")).toEqual([]);
			const restarted = registerRemotes(fakeIpc().ipcMain, {
				file, requireAccount: signedIn, registry: new RemoteRegistry(async () => { throw new Error("unexpected connection"); }),
			});
			expect(await restarted.lendHosts()).toMatchObject([{ hostId: "h_workbox", url, lend: { pendingOff: true } }]);
			await restarted.lendRevoked("h_workbox");
			expect(await restarted.lendHosts()).toEqual([]);
			expect(await readFile(file, "utf8")).not.toContain("old");
			expect(onLendChange).toHaveBeenCalledTimes(2);
		});

		it("keeps the last row's turn-off until the lent links deliver it", async () => {
			const { file, remotes } = await registered();
			await remotes.setLend("h_workbox", "browser", true);
			expect(remotes.lendTurnedOn("h_workbox")).toBe(true);
			await remotes.setLend("h_workbox", "browser", false);
			expect((await remotes.lendHosts()).map((entry) => entry.lend)).toEqual([{ pendingOff: true }]);
			await remotes.lendRevoked("h_workbox");
			expect(await remotes.lendHosts()).toEqual([]);
			expect((await saved(file))[0].lend).toEqual({});
		});

		it("tells the lent links when a lent host's address is edited", async () => {
			const ipc = fakeIpc();
			const onLendChange = vi.fn();
			const remotes = registerRemotes(ipc.ipcMain, {
				file: await tempFile(), requireAccount: signedIn, onLendChange, probe: async () => "online", identity: async () => "h_workbox",
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
			});
			await remotes.setLend("h_workbox", "browser", true);
			onLendChange.mockClear();
			await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { url: "https://moved.example" })).resolves.toBe("online");
			expect(onLendChange).toHaveBeenCalledTimes(1);
		});

		it("keeps a host's rows when it is paired again through Add, and tells the lent links", async () => {
			const file = await tempFile();
			const ipc = fakeIpc();
			const onLendChange = vi.fn();
			const remotes = registerRemotes(ipc.ipcMain, {
				file, requireAccount: signedIn, onLendChange, probe: async () => "online", identity: async () => "h_workbox",
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
			});
			await remotes.setLend("h_workbox", "browser", true);
			onLendChange.mockClear();
			await expect(ipc.invoke("remotes:add", { label: "workbox", url: "http://192.0.2.1:1/", password: "again" })).resolves.toBe("online");
			expect((await saved(file)).find((entry) => entry.hostId === "h_workbox")).toMatchObject({ password: "again", lend: { browser: true } });
			expect(onLendChange).toHaveBeenCalledTimes(1);
		});

		it("asks before a paired host moves to another address, spends no code until then, and stops lending on the move", async () => {
			const file = await tempFile();
			const ipc = fakeIpc();
			const probe = vi.fn(async () => "online" as const);
			const remotes = registerRemotes(ipc.ipcMain, {
				file, requireAccount: signedIn, probe, identity: async () => "h_workbox",
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
			});
			await remotes.setLend("h_workbox", "browser", true);
			const before = await saved(file);
			const moved = { label: "workbox", url: "https://moved.example", password: "again" };
			const asks = { savedElsewhere: { label: "workbox", url: "http://192.0.2.1:1", lent: true } };
			await expect(ipc.invoke("remotes:add", moved)).resolves.toEqual(asks);
			await expect(ipc.invoke("remotes:add", moved, "https://stale.example")).resolves.toEqual(asks);
			expect(probe).not.toHaveBeenCalled();
			expect(await saved(file)).toEqual(before);
			await expect(ipc.invoke("remotes:add", moved, "http://192.0.2.1:1")).resolves.toBe("online");
			const entry = (await saved(file)).filter((candidate) => candidate.hostId === "h_workbox");
			expect(entry).toHaveLength(1);
			expect(entry[0]).toMatchObject({ url: "https://moved.example", lend: { pendingOff: true } });
			expect(entry[0].lend).not.toHaveProperty("browser");
		});

		it("tells the lent links when the account sync moves a host paired here", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_box", label: "box", url: "http://192.0.2.9:1", password: "pairing-password", accountUserId: TEST_ACCOUNT, lend: { browser: true } }] }), "utf8");
			const ipc = fakeIpc();
			const onLendChange = vi.fn();
			registerRemotes(ipc.ipcMain, {
				file, requireAccount: signedIn, onLendChange,
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				cloudRequest: cloudListing({ hostId: "h_box", label: "box", url: "https://moved.example" }),
			});
			await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			expect((await saved(file))[0]).toMatchObject({ url: "https://moved.example", password: "pairing-password", lend: { browser: true } });
			expect(onLendChange).toHaveBeenCalled();
		});

		it("keeps an account host's rows when the account sync refreshes it, and tells the lent links", async () => {
			const file = await tempFile();
			await writeFile(file, JSON.stringify({ remotes: [{ hostId: "h_box", label: "box", url: "http://192.0.2.9:1", password: "a".repeat(64), accountUserId: TEST_ACCOUNT, lend: { browser: true } }] }), "utf8");
			const ipc = fakeIpc();
			const onLendChange = vi.fn();
			registerRemotes(ipc.ipcMain, {
				file, requireAccount: signedIn, onLendChange,
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				cloudRequest: cloudListing({ hostId: "h_box", label: "box", url: "https://moved.example" }),
			});
			await ipc.invoke("remotes:syncAccountHosts", TEST_ACCOUNT);
			expect((await saved(file))[0]).toMatchObject({ url: "https://moved.example", lend: { browser: true } });
			expect(onLendChange).toHaveBeenCalled();
		});

		it("records a move to another Mac with both rows off, and clears it when a row is turned on again", async () => {
			const { file, remotes } = await registered();
			await remotes.setLend("h_workbox", "browser", true);
			await remotes.lendMoved("h_workbox", { name: "Studio Mac", at: "2026-12-07T10:00:00.000Z" });
			expect((await saved(file))[0].lend).toEqual({ movedTo: { name: "Studio Mac", at: "2026-12-07T10:00:00.000Z" } });
			expect(await remotes.lendHosts()).toEqual([]);
			await remotes.setLend("h_workbox", "screen", true);
			expect((await saved(file))[0].lend).toEqual({ screen: true });
		});

		it("retries an interrupted takeover after restart even if the host was removed", async () => {
			const { file, ipc, remotes } = await registered();
			await remotes.setLend("h_workbox", "screen", true);
			await remotes.lendMoved("h_workbox", { name: "Studio Mac", at: "2026-12-07T10:00:00.000Z" });
			await ipc.invoke("remotes:remove", "http://192.0.2.1:1");
			let on = true;
			let another = true;
			let fail = true;
			const restarted = registerRemotes(fakeIpc().ipcMain, {
				file, requireAccount: signedIn, registry: new RemoteRegistry(async () => { throw new Error("unexpected connection"); }),
				localDaemonBase: () => "http://localhost:3587",
				daemonFetch: async (url, init) => {
					if (init?.method === "PUT") {
						if (String(url).endsWith("/another")) another = JSON.parse(String(init.body)).on;
						else if (fail) return new Response(null, { status: 503 });
						else on = JSON.parse(String(init.body)).on;
					}
					return Response.json({ devices: [{ deviceId: "paired", hostId: "h_workbox", on }, { deviceId: "another", hostId: "h_workbox", on: another }] });
				},
			});
			await restarted.syncComputerUseTarget();
			expect(on).toBe(true);
			expect(another).toBe(false);
			fail = false;
			await restarted.syncComputerUseTarget();
			expect(on).toBe(false);
			on = true;
			await restarted.syncComputerUseTarget();
			expect(on).toBe(true);
		});

		it("turns off a row turned on again when the host moves again during the first cleanup", async () => {
			const file = await tempFile();
			const answers: Array<() => void> = [];
			const rows = [{ deviceId: "first", hostId: "h_workbox", on: true }];
			const remotes = registerRemotes(fakeIpc().ipcMain, {
				file, requireAccount: signedIn, registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				localDaemonBase: () => "http://127.0.0.1:3001",
				daemonFetch: (async (url: string | URL | Request, init?: RequestInit) => {
					const row = rows.find((device) => String(url).endsWith(`/${device.deviceId}`));
					if (init?.method === "PUT" && row) row.on = false;
					const body = JSON.stringify({ devices: rows });
					if (init?.method !== "PUT" && answers.length === 0) await new Promise<void>((resolve) => { answers.push(resolve); });
					return new Response(body, { status: 200 });
				}) as typeof fetch,
			});
			const to = { name: "Studio Mac", at: "2026-12-07T10:00:00.000Z" };
			const first = remotes.lendMoved("h_workbox", to);
			await vi.waitFor(() => expect(answers).toHaveLength(1));
			await remotes.setLend("h_workbox", "screen", true);
			rows.push({ deviceId: "second", hostId: "h_workbox", on: true });
			const second = remotes.lendMoved("h_workbox", to);
			await vi.waitFor(async () => expect((await saved(file))[0].lend).toEqual({ movedTo: to }));
			answers[0]();
			await Promise.all([first, second]);
			expect(rows.map((row) => row.on)).toEqual([false, false]);
		});

		it("turns off this Mac's matching paired-device rows when another Mac takes the host over", async () => {
			const calls: Array<{ url: string; init: RequestInit }> = [];
			const file = await tempFile();
			const remotes = registerRemotes(fakeIpc().ipcMain, {
				file, requireAccount: signedIn,
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				localDaemonBase: () => "http://127.0.0.1:3001",
				daemonFetch: (async (url: string | URL | Request, init?: RequestInit) => {
					calls.push({ url: String(url), init: init ?? {} });
					return new Response(JSON.stringify({ devices: [
						{ deviceId: "d_on", name: "workbox", hostId: "h_workbox", on: true },
						{ deviceId: "d_off", name: "workbox", hostId: "h_workbox", on: false },
						{ deviceId: "d_other", name: "other", hostId: "h_other", on: true },
					] }), { status: 200, headers: { "content-type": "application/json" } });
				}) as typeof fetch,
			});
			await remotes.setLend("h_workbox", "screen", true);
			await remotes.lendMoved("h_workbox", { name: "Studio Mac", at: "2026-12-07T10:00:00.000Z" });
			const puts = calls.filter((call) => call.init.method === "PUT");
			expect(puts.map((call) => call.url)).toEqual(["http://127.0.0.1:3001/api/v1/computer-use/remote/devices/d_on"]);
			expect(JSON.parse(String(puts[0]?.init.body))).toEqual({ on: false });
		});
	});

	it("gives the local daemon the saved credential to move a session there, and returns only what the daemon says", async () => {
		const calls: Array<{ url: string; init: RequestInit }> = [];
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file: await tempFile(),
			requireAccount: signedIn,
			registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
			identity: async () => "h_workbox",
			localDaemonBase: () => "http://127.0.0.1:3001",
			daemonFetch: (async (url: string | URL | Request, init?: RequestInit) => {
				calls.push({ url: String(url), init: init ?? {} });
				return Response.json({ move: { state: "moving", step: "prepare" } }, { status: 202 });
			}) as typeof fetch,
		});
		const result = await ipc.invoke("remotes:startMove", "h_workbox", "web-3", { projectId: "web", stopTurn: true });
		expect(calls).toHaveLength(1);
		expect(calls[0].url).toBe("http://127.0.0.1:3001/api/v1/sessions/web-3/move");
		expect(JSON.parse(String(calls[0].init.body))).toEqual({ destination: { hostId: "h_workbox", label: "workbox", url: "http://192.0.2.1:1", token: "old" }, projectId: "web", stopTurn: true });
		expect(result).toEqual({ ok: true, status: 202, body: { move: { state: "moving", step: "prepare" } } });
		await expect(ipc.invoke("remotes:startMove", "h_unknown", "web-3", { projectId: "web" })).rejects.toThrow(/not one of your remote hosts/);
		expect(calls).toHaveLength(1);
	});

	describe("a carried-over computer-use target", () => {
		const daemonWithTarget = (calls: Array<{ url: string; init: RequestInit }>, hostId: string) =>
			(async (url: string | URL | Request, init?: RequestInit) => {
				calls.push({ url: String(url), init: init ?? {} });
				return new Response(JSON.stringify({ target: { hostId, label: "workbox", url: "http://192.0.2.1:1" }, activity: [] }), { status: 200, headers: { "content-type": "application/json" } });
			}) as typeof fetch;
		const deletes = (calls: Array<{ url: string; init: RequestInit }>) => calls.filter((call) => call.init.method === "DELETE").map((call) => call.url);
		const TARGET = "http://127.0.0.1:3001/api/v1/computer-use/remote/target";

		it("is cleared when its host is removed, and another saved host's is left", async () => {
			for (const [target, cleared] of [["h_workbox", true], ["h_other", false]] as const) {
				const calls: Array<{ url: string; init: RequestInit }> = [];
				const ipc = fakeIpc();
				const file = await tempFile();
				const other = { hostId: "h_other", label: "other", url: "http://192.0.2.2:1", password: "other", accountUserId: TEST_ACCOUNT };
				await writeFile(file, JSON.stringify({ remotes: [...(JSON.parse(await readFile(file, "utf8")) as { remotes: unknown[] }).remotes, other] }), "utf8");
				registerRemotes(ipc.ipcMain, {
					file,
					requireAccount: signedIn,
					registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
					localDaemonBase: () => "http://127.0.0.1:3001",
					daemonFetch: daemonWithTarget(calls, target),
				});
				await ipc.invoke("remotes:remove", "http://192.0.2.1:1");
				expect(deletes(calls)).toEqual(cleared ? [TARGET] : []);
			}
		});

		it("takes its host's new address and credential after an edit", async () => {
			const calls: Array<{ url: string; init: RequestInit }> = [];
			const ipc = fakeIpc();
			registerRemotes(ipc.ipcMain, {
				file: await tempFile(), requireAccount: signedIn, probe: async () => "online", identity: async () => "h_workbox",
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				localDaemonBase: () => "http://127.0.0.1:3001",
				daemonFetch: daemonWithTarget(calls, "h_workbox"),
			});
			await expect(ipc.invoke("remotes:update", "http://192.0.2.1:1", { url: "192.0.2.9:8080" })).resolves.toBe("online");
			const patch = calls.find((call) => call.init.method === "PATCH");
			expect(patch?.url).toBe(TARGET);
			expect(JSON.parse(String(patch?.init.body))).toMatchObject({ hostId: "h_workbox", url: "http://192.0.2.9:8080" });
			expect(deletes(calls)).toEqual([]);
		});

		it("is cleared once no one signed in has its host", async () => {
			const calls: Array<{ url: string; init: RequestInit }> = [];
			let account = TEST_ACCOUNT;
			const remotes = registerRemotes(fakeIpc().ipcMain, {
				file: await tempFile(),
				requireAccount: signedIn,
				getAccountId: async () => account,
				registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
				localDaemonBase: () => "http://127.0.0.1:3001",
				daemonFetch: daemonWithTarget(calls, "h_workbox"),
			});
			await remotes.reconcileComputerUseTarget();
			expect(deletes(calls)).toEqual([]);
			account = "someone-else";
			await remotes.reconcileComputerUseTarget();
			expect(deletes(calls)).toEqual([TARGET]);
		});

		it("is cleared when the daemon comes back after its host was removed or the account signed out", async () => {
			for (const change of ["removed", "signed out"] as const) {
				const calls: Array<{ url: string; init: RequestInit }> = [];
				let daemonUp = false;
				let signedInNow = true;
				const ipc = fakeIpc();
				const remotes = registerRemotes(ipc.ipcMain, {
					file: await tempFile(),
					requireAccount: async () => { if (!signedInNow) throw new ExpectedIpcError("Sign in to Orchestrator Cloud to use remote hosts."); },
					// Signed out, there is no account, so the account's hosts are not this app's to use.
					getAccountId: async () => (signedInNow ? TEST_ACCOUNT : ""),
					registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
					localDaemonBase: () => (daemonUp ? "http://127.0.0.1:3001" : null),
					daemonFetch: daemonWithTarget(calls, "h_workbox"),
				});
				if (change === "removed") await ipc.invoke("remotes:remove", "http://192.0.2.1:1");
				else {
					signedInNow = false;
					await remotes.reconcileComputerUseTarget();
				}
				expect(calls).toEqual([]);
				daemonUp = true;
				await remotes.syncComputerUseTarget();
				expect(deletes(calls)).toEqual([TARGET]);
			}
		});
	});
});

describe("remotes:setDecisionSync", () => {
	type Call = { method: string; path: string; body?: unknown };
	const setup = async (stored: string, daemon: (call: Call) => { status: number; body: string }) => {
		const dir = await mkdtemp(join(tmpdir(), "ao-remotes-sync-"));
		const file = join(dir, "remotes.json");
		await writeFile(file, stored, "utf8");
		await chmod(file, 0o600);
		const calls: Call[] = [];
		const ipc = fakeIpc();
		registerRemotes(ipc.ipcMain, {
			file, requireAccount: signedIn,
			registry: new RemoteRegistry(async () => { throw new Error("proxy must not start"); }),
			localDaemonRequest: async (method, path, body) => {
				calls.push({ method, path, body });
				return daemon({ method, path, body });
			},
		});
		return { ipc, calls };
	};

	it("setDecisionSync sends the saved credential only to the local daemon", async () => {
		const { ipc, calls } = await setup(
			`{"remotes":[{"hostId":"h_mini","label":"mac-mini","url":"http://192.0.2.7:3011","password":"saved-secret-1"}]}`,
			() => ({ status: 200, body: JSON.stringify({ peer: { hostId: "h_mini" }, warnings: [{ callId: "dec_1", field: "context" }] }) }),
		);
		const result = await ipc.invoke("remotes:setDecisionSync", "http://192.0.2.7:3011", true);
		expect(calls).toEqual([{
			method: "POST", path: "/api/v1/decision-peers",
			body: { url: "http://192.0.2.7:3011", expectedHostId: "h_mini", label: "mac-mini", credential: "saved-secret-1" },
		}]);
		expect(result).toEqual({ ok: true, warnings: [{ callId: "dec_1", field: "context" }] });
	});

	it("setDecisionSync never returns the credential", async () => {
		const { ipc } = await setup(
			`{"remotes":[{"hostId":"h_mini","label":"mac-mini","url":"http://192.0.2.7:3011","password":"saved-secret-2"}]}`,
			({ method }) => method === "DELETE"
				? { status: 204, body: "" }
				: { status: 400, body: JSON.stringify({ code: "DECISION_SYNC_LINK_REFUSED", message: "echo saved-secret-2 aoc_token" }) },
		);
		const result = await ipc.invoke("remotes:setDecisionSync", "http://192.0.2.7:3011", true);
		expect(result).toEqual({ ok: false, code: "DECISION_SYNC_LINK_REFUSED" });
		expect(JSON.stringify(result)).not.toContain("saved-secret-2");
		const off = await ipc.invoke("remotes:setDecisionSync", "http://192.0.2.7:3011", false);
		expect(off).toEqual({ ok: true, warnings: [] });
	});

	it("remove stops decision sync with the host before forgetting it", async () => {
		const { ipc, calls } = await setup(
			`{"remotes":[{"hostId":"h_mini","label":"mac-mini","url":"http://192.0.2.7:3011","password":"saved-secret-3"}]}`,
			() => ({ status: 204, body: "" }),
		);
		await ipc.invoke("remotes:remove", "http://192.0.2.7:3011");
		expect(calls).toEqual([{ method: "DELETE", path: "/api/v1/decision-peers/h_mini", body: undefined }]);
		expect(await ipc.invoke("remotes:list")).toEqual([]);
	});

	it("remove goes ahead when decision sync was never on", async () => {
		const { ipc } = await setup(
			`{"remotes":[{"hostId":"h_mini","label":"mac-mini","url":"http://192.0.2.7:3011","password":"saved-secret-4"}]}`,
			() => ({ status: 404, body: "{}" }),
		);
		await ipc.invoke("remotes:remove", "http://192.0.2.7:3011");
		expect(await ipc.invoke("remotes:list")).toEqual([]);
	});

	it("remove keeps a host that still syncs decisions with this computer by its own link", async () => {
		const { ipc } = await setup(
			`{"remotes":[{"hostId":"h_mini","label":"mac-mini","url":"http://192.0.2.7:3011","password":"saved-secret-6"}]}`,
			() => ({ status: 409, body: JSON.stringify({ code: "DECISION_PEER_INBOUND" }) }),
		);
		await expect(ipc.invoke("remotes:remove", "http://192.0.2.7:3011")).rejects.toThrow(/links to this computer/);
		expect((await ipc.invoke("remotes:list") as { hostId: string }[]).map((host) => host.hostId)).toEqual(["h_mini"]);
	});

	it("remove keeps the host when decision sync cannot be stopped", async () => {
		for (const daemon of [
			() => ({ status: 500, body: JSON.stringify({ code: "DECISION_PEERS" }) }),
			() => { throw new Error("connect ECONNREFUSED"); },
		]) {
			const { ipc } = await setup(
				`{"remotes":[{"hostId":"h_mini","label":"mac-mini","url":"http://192.0.2.7:3011","password":"saved-secret-5"}]}`,
				daemon,
			);
			await expect(ipc.invoke("remotes:remove", "http://192.0.2.7:3011")).rejects.toThrow(/decision sync/);
			expect((await ipc.invoke("remotes:list") as { hostId: string }[]).map((host) => host.hostId)).toEqual(["h_mini"]);
		}
	});

	it("setDecisionSync uses the sealed password path", async () => {
		const cipher = { encrypt: (plain: string) => `sealed:${plain}`, decrypt: (sealed: string) => sealed.replace(/^sealed:/, "") };
		setPasswordCipher(() => cipher);
		try {
			const { ipc, calls } = await setup(
				`{"remotes":[{"hostId":"h_mini","label":"mac-mini","url":"http://192.0.2.7:3011","sealedPassword":"sealed:keychain-secret"}]}`,
				() => ({ status: 200, body: JSON.stringify({ peer: {}, warnings: [] }) }),
			);
			await ipc.invoke("remotes:setDecisionSync", "http://192.0.2.7:3011", true);
			expect((calls[0].body as { credential: string }).credential).toBe("keychain-secret");
		} finally {
			setPasswordCipher(() => null);
		}
	});

	it("setDecisionSync refuses a host never connected and one this account does not own", async () => {
		const { ipc, calls } = await setup(
			`{"remotes":[{"label":"old","url":"http://192.0.2.8:3011","password":"pw"},{"hostId":"h_other","label":"other","url":"http://192.0.2.9:3011","password":"pw","accountUserId":"someone-else"}]}`,
			() => ({ status: 200, body: "{}" }),
		);
		expect(await ipc.invoke("remotes:setDecisionSync", "http://192.0.2.8:3011", true)).toEqual({ ok: false, code: "NO_HOST_ID" });
		expect(await ipc.invoke("remotes:setDecisionSync", "http://192.0.2.9:3011", true)).toEqual({ ok: false, code: "NOT_FOUND" });
		expect(calls).toEqual([]);
	});
});

it.each([
	new ExpectedIpcError("Sign in to Orchestrator Cloud"),
	new LocalIdentityUnavailableError(),
])("marks expected remotes:list failures even when the subclass has its own code", async (error) => {
	const ipc = fakeIpc();
	registerRemotes(ipc.ipcMain, {
		file: await tempFile(),
		registry: new RemoteRegistry(async () => { throw new Error("must not connect"); }),
		requireAccount: signedIn,
		localIdentity: async () => { throw error; },
	});
	await expect(ipc.invoke("remotes:list", true)).resolves.toEqual({ code: error.code, message: error.toString(), expected: true });
	await expect(ipc.invoke("remotes:list")).rejects.toBe(error);
});
