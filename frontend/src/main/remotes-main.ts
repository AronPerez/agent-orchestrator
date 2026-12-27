import { fitHostLabel } from "../../../packages/shared/hosts/host-label";
import { AoError, sentryErrorCode } from "../../../packages/shared/telemetry/ao-error";
import { execFile } from "node:child_process";
import { createHash } from "node:crypto";
import os from "node:os";
import path from "node:path";
import { promisify } from "node:util";
import {
	checkHostUpdate,
	IncompatibleRemoteVersionError,
	issueCoordinationToken,
	pairDevice,
	probeCoordinationToken,
	probeRemote,
	readAuthErrorCode,
	readHostUpdate,
	readRemoteIdentity,
	remoteUrl,
	revokeCoordinationToken,
	startHostUpdate,
	type CoordinationTokenHealth,
	type CoordinationTokenRevokeResult,
	type CoordinationTokenResult,
	type HostUpdateView,
	type PairDeviceResult,
	type RemoteHealth,
} from "./remote-request";
import { findRemote, toHostViews, updateSavedRemote, type LendState } from "./remotes-ipc";
import type { RemoteRegistry } from "./remote-registry";
import { ACCOUNT_TOKEN, DEVICE_TOKEN_PREFIX, completeDeviceStops, forgetRevoked, pendingDeviceStops, addRemote, holdsAccountToken, holdsPairingPassword, queueRemoteCleanup, readRemotes, removeCleanupRemote, updateRemote, type RemoteChanges, type RemoteEntry } from "./remotes-store";
import { captureMainError, ExpectedIpcError } from "./main-error-capture";
import { isUnreachableFetchError } from "./network-unreachable";

// An isolated desktop run must not read or write the real user's credentials.
// Without an override, keep the existing ~/.ao location.
export function remotesFilePath(env: NodeJS.ProcessEnv = process.env, homeDir = os.homedir(), cwd = process.cwd()): string {
	return path.resolve(cwd, env.AO_DATA_DIR?.trim() || path.join(homeDir, ".ao"), "remotes.json");
}

/** Carry the desktop-owned host store and its exact Cloud authority through the daemon to spawned agents. */
export function remotesDaemonEnvironment(
	env: NodeJS.ProcessEnv = process.env,
	homeDir = os.homedir(),
	cwd = process.cwd(),
	cloudAuthDir?: string,
): { AO_REMOTES_FILE: string; AO_CLOUD_ACCOUNT_FILE: string } {
	const remotesFile = remotesFilePath(env, homeDir, cwd);
	const authDir = cloudAuthDir ? path.resolve(cwd, cloudAuthDir) : path.dirname(remotesFile);
	return {
		AO_REMOTES_FILE: remotesFile,
		AO_CLOUD_ACCOUNT_FILE: path.join(authDir, "cloud_active_user"),
	};
}

type RunFile = (file: string, args: string[], options: { timeout: number }) => Promise<{ stdout: string }>;

function scheduleRemotesCleanupRetry(retry: () => Promise<void>): void {
	const timer = setInterval(() => { void retry().catch(() => undefined); }, 30_000);
	timer.unref?.();
}

/** The name other devices list this machine under: macOS's Computer Name
 * ("Dhruv’s Mac mini"), else the host name without its mDNS suffix. */
export async function computerName(
	run: RunFile = promisify(execFile),
	platform: NodeJS.Platform = process.platform,
	hostname: () => string = os.hostname,
): Promise<string> {
	if (platform === "darwin") {
		try {
			const name = (await run("/usr/sbin/scutil", ["--get", "ComputerName"], { timeout: 2_000 })).stdout.trim();
			if (name) return name;
		} catch {
			// No Computer Name set; the host name still identifies the machine.
		}
	}
	return hostname().replace(/\.local$/i, "");
}

// The slice of Electron's ipcMain these handlers need, so tests need no Electron.
type IpcMainLike = {
	// eslint-disable-next-line @typescript-eslint/no-explicit-any -- the listener
	// args must unify Electron's IpcMain (any[]) with a test fake (unknown[]),
	// and `never[]` rejects both; `any[]` here leaks nowhere past registration.
	handle(channel: string, listener: (event: unknown, ...args: any[]) => Promise<unknown>): void;
};

export type RemotesIpcDeps = {
	file: string;
	registry: RemoteRegistry;
	requireAccount: () => Promise<void>;
	getAccountId: () => Promise<string>;
	localIdentity: () => Promise<string | null>;
	/** An AO Cloud request made with the signed-in session, and only while it is account's; paths start with /api/cloud/v1. */
	cloudRequest: (method: string, path: string, options?: { body?: unknown; signal?: AbortSignal; account?: string }) => Promise<{ status: number; body: string }>;
	/** How long reading the account's machines from AO Cloud may take. */
	accountDirectoryTimeoutMs?: number;
	/** Called after a lend row is saved, so the lent links follow it. */
	onLendChange?: () => void;
	/** Whether the link for a host with a lend row on is up. */
	lendState?: (hostId: string) => LendState | undefined;
	/** The local daemon's loopback address, or null while it is not ready. */
	localDaemonBase?: () => string | null;
	daemonFetch?: typeof fetch;
	probe?: (entry: RemoteEntry) => Promise<RemoteHealth>;
	identity?: (entry: Pick<RemoteEntry, "url">) => Promise<string>;
	pair?: (entry: Pick<RemoteEntry, "url" | "hostId">, secret: string, device: { name: string; platform: string }) => Promise<PairDeviceResult>;
	issueCoordination?: (entry: Pick<RemoteEntry, "url" | "hostId" | "password">, device: { name: string; platform: string; clientId: string }) => Promise<CoordinationTokenResult>;
	probeCoordination?: (entry: Pick<RemoteEntry, "url" | "hostId" | "coordinationToken">) => Promise<CoordinationTokenHealth>;
	revokeCoordination?: (entry: Pick<RemoteEntry, "url" | "hostId" | "password">, deviceId: string) => Promise<CoordinationTokenRevokeResult>;
	authErrorCode?: (entry: RemoteEntry) => Promise<string | undefined>;
	deviceName?: () => Promise<string>;
	/** Main-process retry loop for hidden cleanup tombstones. */
	scheduleCleanupRetry?: (retry: () => Promise<void>) => void;
	/** A loopback request to this computer's own daemon; paths start with /api/v1. */
	localDaemonRequest?: (method: string, path: string, body?: unknown) => Promise<{ status: number; body: string }>;
	hostUpdate?: { read: (entry: RemoteEntry) => Promise<HostUpdateView | null>; start: (entry: RemoteEntry, version?: string) => Promise<HostUpdateView | null>; check: (entry: RemoteEntry) => Promise<string> };
};

/** What turning decision sync on or off for a saved host did. Never holds a credential or token. */
export type DecisionSyncResult =
	| { ok: true; warnings: { callId: string; field: string }[] }
	| { ok: false; code: string };
const OFFLINE_AFTER_SILENT_MS = 40_000;

export type LendKind = "browser" | "screen";

export type RemotesIpc = {
	setLend: (hostId: string, kind: LendKind, on: boolean) => Promise<void>;
	lendMoved: (hostId: string, to: { name: string; at: string }) => Promise<void>;
	/** Owned account hosts and local pairings with a lend row or an undelivered turn-off. */
	lendHosts: () => Promise<RemoteEntry[]>;
	/** Forgets a host's undelivered turn-off once the host has it. */
	lendRevoked: (hostId: string) => Promise<void>;
	/** Whether the user turned a row on for the host since the last call, which forgets it. */
	lendTurnedOn: (hostId: string) => boolean;
	/** Clears the daemon's carried-over computer-use target when no one signed in has its host; call when the account changes. */
	reconcileComputerUseTarget: () => Promise<void>;
	/** Applies a clear missed while the daemon was down; call when it becomes ready. */
	syncComputerUseTarget: () => Promise<void>;
};

export class LocalIdentityUnavailableError extends ExpectedIpcError {
	override readonly code: string = "LOCAL_IDENTITY_UNAVAILABLE_ERROR";
	constructor() { super("Local Orchestrator identity is unavailable; remote connection is offline"); }
}

type AccountHost = { hostId: string; label: string; url: string; token: string };

/**
 * Saved AO daemons in ~/.ao/remotes.json. Everything the renderer receives back
 * is password-free (see remotes-ipc.ts); a password only travels renderer -> main
 * when the user adds or edits one. Account host tokens never reach the renderer.
 */
export function registerRemotesIpc(
	ipcMain: IpcMainLike,
	{
		file, registry, requireAccount, getAccountId, localIdentity, cloudRequest, accountDirectoryTimeoutMs = 10_000,
		probe = probeRemote, identity = readRemoteIdentity, pair = pairDevice,
		issueCoordination = issueCoordinationToken, probeCoordination = probeCoordinationToken,
		revokeCoordination = revokeCoordinationToken,
		authErrorCode = readAuthErrorCode, deviceName = computerName,
		scheduleCleanupRetry = scheduleRemotesCleanupRetry,
		localDaemonRequest,
		onLendChange = () => undefined, lendState,
		localDaemonBase = () => null, daemonFetch = fetch,
		hostUpdate = { read: readHostUpdate, start: startHostUpdate, check: checkHostUpdate },
	}: RemotesIpcDeps,
): RemotesIpc {
	const disconnect = (url: string) => registry.disconnect(url);
	const refuseSelf = (hostId: string | undefined, localHostId: string | null) => {
		if (localHostId && hostId === localHostId) throw new AoError("REMOTE_HOST_IS_LOCAL", "This AO installation is already available locally; a remote connection to itself is not allowed.");
	};
	const requireLocalIdentity = async () => {
		const hostId = await localIdentity();
		if (!hostId) throw new LocalIdentityUnavailableError();
		return hostId;
	};
	const checkConnectionContext = async (localHostId: string, account: string) => {
		const [currentLocalHostId, currentAccount] = await Promise.all([localIdentity(), getAccountId()]);
		if (currentAccount !== account) throw new AoError("ACCOUNT_CHANGED_DURING_CONNECT", "Account changed during remote connection.");
		if (!currentLocalHostId) throw new LocalIdentityUnavailableError();
		if (currentLocalHostId !== localHostId) throw new AoError("LOCAL_IDENTITY_CHANGED", "Local AO identity changed; remote connection is offline");
	};
	const checkedProbe = async (entry: RemoteEntry, account: string): Promise<RemoteHealth> => {
		if (!entry.hostId) throw new AoError("REMOTE_HOST_NOT_PAIRED", "remote host must be paired again to record its identity");
		const localHostId = await requireLocalIdentity();
		refuseSelf(entry.hostId, localHostId);
		let actual: string;
		try {
			actual = await identity(entry);
		} catch (error) {
			if (error instanceof IncompatibleRemoteVersionError) return "incompatible";
			return "offline";
		}
		refuseSelf(actual, localHostId);
		if (actual !== entry.hostId) throw new AoError("REMOTE_HOST_IDENTITY_CHANGED", `remote host identity changed for ${entry.url}; connection refused`);
		await checkConnectionContext(localHostId, account);
		const health = await probe(entry);
		await checkConnectionContext(localHostId, account);
		return health;
	};
	const askAgainAt = new Map<string, number>();
	const ASK_AGAIN_MS = 60 * 60_000;
	// A password is kept as the fallback; a spent pairing code is not.
	const pairOwnToken = async (entry: RemoteEntry): Promise<{ entry: RemoteEntry; result: PairDeviceResult["kind"] }> => {
		const result = await pair(entry, entry.password, { name: await deviceName(), platform: process.platform });
		if (result.kind === "unsupported" && entry.hostId) askAgainAt.set(entry.hostId, Date.now() + ASK_AGAIN_MS);
		if (result.kind !== "paired") return { entry, result: result.kind };
		const { sealedPassword: _sealed, accountToken: _account, ...kept } = entry;
		return {
			entry: { ...kept, password: result.token, fallbackPassword: result.credential === "password" ? entry.password : undefined },
			result: "paired",
		};
	};
	// A token issued for an add or edit whose probe then failed, by account and host.
	// The code it replaced is spent, so a retry with the same code uses the token. In memory only.
	const unsaved = new Map<string, { typed: string } & Pick<RemoteEntry, "password" | "fallbackPassword">>();
	const unsavedKey = (account: string, hostId: string) => `${account}\n${hostId}`;
	const pairOrReuse = async (account: string, typed: RemoteEntry) => {
		const kept = typed.hostId ? unsaved.get(unsavedKey(account, typed.hostId)) : undefined;
		if (kept?.typed !== typed.password) return pairOwnToken(typed);
		return { entry: { ...typed, password: kept.password, fallbackPassword: kept.fallbackPassword }, result: "paired" as const };
	};
	const remember = (account: string, typed: RemoteEntry, paired: Awaited<ReturnType<typeof pairOwnToken>>, health: RemoteHealth) => {
		if (!typed.hostId) return;
		if (paired.result === "paired" && health !== "online" && health !== "unauthorized") {
			unsaved.set(unsavedKey(account, typed.hostId), { typed: typed.password, password: paired.entry.password, fallbackPassword: paired.entry.fallbackPassword });
		} else {
			unsaved.delete(unsavedKey(account, typed.hostId));
		}
	};
	type UnsavedCoordination = { token: string; deviceId: string; parentHash: string };
	const unsavedCoordination = new Map<string, UnsavedCoordination>();
	const credentialFingerprint = (credential: string) => createHash("sha256").update(credential).digest("hex");
	const coordinationKey = (entry: RemoteEntry) => entry.hostId ?? entry.url;
	const coordinationChanges = (candidate: UnsavedCoordination, pendingCoordinationDeviceIds: string[] = []): RemoteChanges => ({
		coordinationToken: candidate.token,
		coordinationDeviceId: candidate.deviceId,
		coordinationParentHash: candidate.parentHash,
		pendingCoordinationDeviceIds,
	});
	const verifiedRevoke = async (entry: RemoteEntry, deviceID: string, localHostId: string, account: string): Promise<CoordinationTokenRevokeResult> => {
		if (!entry.hostId || (entry.accountUserId && entry.accountUserId !== account)) throw new AoError("REMOTE_HOST_NOT_OWNED", "Host does not belong to this account.");
		const actual = await identity(entry);
		refuseSelf(actual, localHostId);
		if (actual !== entry.hostId) throw new AoError("REMOTE_HOST_IDENTITY_CHANGED", `remote host identity changed for ${entry.url}; connection refused`);
		await checkConnectionContext(localHostId, account);
		const retired = await revokeCoordination(entry, deviceID);
		await checkConnectionContext(localHostId, account);
		return retired;
	};
	const ensureCoordinationCredential = async (entry: RemoteEntry, localHostId: string, account: string): Promise<RemoteEntry> => {
		const parentHash = credentialFingerprint(entry.password);
		const key = coordinationKey(entry);
		const unsavedCandidate = unsavedCoordination.get(key);
		if (unsavedCandidate) {
			if (unsavedCandidate.parentHash !== parentHash) {
				let retired: CoordinationTokenRevokeResult;
				try { retired = await verifiedRevoke(entry, unsavedCandidate.deviceId, localHostId, account); }
				catch { return entry; }
				if (retired !== "retired") return entry;
				unsavedCoordination.delete(key);
			} else {
			let health: CoordinationTokenHealth;
			try { health = await probeCoordination({ ...entry, coordinationToken: unsavedCandidate.token }); }
			catch { return entry; }
			if (health === "valid" || health === "revoked") {
				try {
					const saved = await updateRemote(file, entry.url, coordinationChanges(unsavedCandidate));
					unsavedCoordination.delete(key);
					return saved;
				} catch {
					return entry;
				}
			}
			if (health === "offline") return entry;
			let retired: CoordinationTokenRevokeResult;
			try { retired = await verifiedRevoke(entry, unsavedCandidate.deviceId, localHostId, account); }
			catch { return entry; }
			if (retired !== "retired") return entry;
			unsavedCoordination.delete(key);
			}
		}

		let current = entry;
		if (current.coordinationToken && current.coordinationParentHash && current.coordinationParentHash !== parentHash) {
			const pending = [...new Set([...(current.pendingCoordinationDeviceIds ?? []), ...(current.coordinationDeviceId ? [current.coordinationDeviceId] : [])])];
			try {
				current = await updateRemote(file, current.url, {
					coordinationToken: "", coordinationDeviceId: "", coordinationParentHash: "",
					pendingCoordinationDeviceIds: pending,
				});
			} catch {
				return current;
			}
		}
		for (const deviceId of current.pendingCoordinationDeviceIds ?? []) {
			let retired: CoordinationTokenRevokeResult;
			try { retired = await verifiedRevoke(current, deviceId, localHostId, account); }
			catch { return current; }
			if (retired !== "retired") return current;
			const remaining = (current.pendingCoordinationDeviceIds ?? []).filter((candidate) => candidate !== deviceId);
			try {
				current = await updateRemote(file, current.url, { pendingCoordinationDeviceIds: remaining });
			} catch {
				return current;
			}
		}

		if (current.coordinationToken) {
			let health: CoordinationTokenHealth;
			try { health = await probeCoordination(current); }
			catch { return current; }
			if (health === "valid" && !current.coordinationParentHash) {
				try { return await updateRemote(file, current.url, { coordinationParentHash: parentHash }); }
				catch { return current; }
			}
			if (health !== "invalid") return current;
			// Without the issued device ID, replacing an invalid legacy token would
			// leak a row the client can never retire. Keep desktop access on the full
			// credential and wait for an explicit re-pair instead.
			if (!current.coordinationDeviceId) return current;
			let retired: CoordinationTokenRevokeResult;
			try { retired = await verifiedRevoke(current, current.coordinationDeviceId, localHostId, account); }
			catch { return current; }
			if (retired !== "retired") return current;
			try {
				current = await updateRemote(file, current.url, {
					coordinationToken: "", coordinationDeviceId: "", coordinationParentHash: "",
				});
			} catch {
				return current;
			}
		}
		let issued: CoordinationTokenResult;
		try {
			issued = await issueCoordination(current, { name: await deviceName(), platform: process.platform, clientId: localHostId });
		} catch {
			// This credential exists for headless CLI coordination. An older host,
			// transient failure, or display-name lookup must not break desktop use.
			return entry;
		}
		if (issued.kind !== "issued") return current;
		const candidate = { token: issued.token, deviceId: issued.deviceId, parentHash };
		const retireOrRemember = async () => {
			let retired: CoordinationTokenRevokeResult = "offline";
			try { retired = await verifiedRevoke(current, candidate.deviceId, localHostId, account); }
			catch { /* keep the candidate for reuse below */ }
			if (retired !== "retired") unsavedCoordination.set(key, candidate);
		};
		try {
			await checkConnectionContext(localHostId, account);
		} catch (error) {
			await retireOrRemember();
			throw error;
		}
		try {
			const saved = await updateRemote(file, current.url, coordinationChanges(candidate));
			unsavedCoordination.delete(key);
			return saved;
		} catch {
			await retireOrRemember();
			return current;
		}
	};
	const retireCoordinationChildren = async (entry: RemoteEntry, account: string): Promise<boolean> => {
		if (entry.coordinationToken && !entry.coordinationDeviceId) return false;
		const deviceIDs = [...new Set([
			...(entry.pendingCoordinationDeviceIds ?? []),
			...(entry.coordinationDeviceId ? [entry.coordinationDeviceId] : []),
		])];
		if (deviceIDs.length === 0) return true;
		if (!entry.hostId || (entry.accountUserId && entry.accountUserId !== account)) return false;
		let localHostId: string;
		try {
			localHostId = await requireLocalIdentity();
		} catch {
			return false;
		}
		for (const deviceID of deviceIDs) {
			let retired: CoordinationTokenRevokeResult;
			try {
				retired = await verifiedRevoke(entry, deviceID, localHostId, account);
			}
			catch { return false; }
			if (retired !== "retired") return false;
		}
		return true;
	};
	const hideAndRetire = async (entry: RemoteEntry, account: string, extraDeviceIDs: string[] = []): Promise<void> => {
		const cleanup = await queueRemoteCleanup(file, entry.url, entry.hostId, extraDeviceIDs);
		if (!cleanup) return;
		if (await retireCoordinationChildren(cleanup, account)) {
			await removeCleanupRemote(file, cleanup.url, cleanup.hostId);
		}
	};
	// Edits wait for every host's connects, so an update cannot leave a stale proxy.
	// A host's connect waits for earlier edits and its own connects, never another
	// host's probes: one machine timing out must not hold every other one offline.
	let pending: Promise<void> = Promise.resolve();
	const hostTails = new Map<string, Promise<void>>();
	const settled = (result: Promise<unknown>): Promise<void> => result.then(() => undefined, () => undefined);
	const ordered = <T>(operation: () => Promise<T>): Promise<T> => {
		const result = Promise.all([pending, ...hostTails.values()]).then(operation);
		pending = settled(result);
		return result;
	};
	const orderedForHost = <T>(url: string, operation: () => Promise<T>): Promise<T> => {
		const result = Promise.all([pending, hostTails.get(url)]).then(operation);
		const tail = settled(result);
		hostTails.set(url, tail);
		void tail.then(() => { if (hostTails.get(url) === tail) hostTails.delete(url); });
		return result;
	};
	const afterEdits = <T>(operation: () => Promise<T>): Promise<T> => pending.then(operation);
	// An account sync is an edit that waits for no host's probe; before it moves or removes
	// a host it waits for that host's earlier connect, so the connect can't replace its result.
	const syncEdit = <T>(operation: (afterConnects: (url: string) => Promise<void>) => Promise<T>): Promise<T> => {
		const earlier = new Map(hostTails);
		const result = pending.then(() => operation(async (url) => { await earlier.get(url); }));
		pending = settled(result);
		return result;
	};
	const accountID = async () => {
		await requireAccount();
		const id = await getAccountId();
		if (!id) throw new AoError("CLOUD_SIGN_IN_REQUIRED", "Sign in to AO Cloud to sync account hosts.");
		return id;
	};
	const owned = async (includeRevoking = false) => {
		const account = await getAccountId();
		const entries = await readRemotes(file, includeRevoking);
		// Local pairings have no account owner; account-scoped credentials stay isolated.
		return entries.filter((item) => !item.cleanupOnly && (!item.accountUserId || item.accountUserId === account));
	};
	const retryCleanupRecords = async (account: string) => {
		for (const cleanup of (await readRemotes(file)).filter((entry) => entry.cleanupOnly
			&& (!entry.accountUserId || entry.accountUserId === account))) {
			if (await retireCoordinationChildren(cleanup, account)) {
				await removeCleanupRemote(file, cleanup.url, cleanup.hostId);
			}
		}
	};
	scheduleCleanupRetry(() => ordered(async () => retryCleanupRecords(await getAccountId())));

	let missedWhileDown = false;
	const reconcileComputerUseTarget = async (clearWhenAccountUnknown = true) => {
		const base = localDaemonBase();
		if (!base) {
			missedWhileDown = true;
			return;
		}
		try {
			const response = await daemonFetch(`${base}/api/v1/computer-use/remote`, { redirect: "error", signal: AbortSignal.timeout(8_000) });
			const body = response.ok ? await response.json().catch(() => ({})) as { target?: { hostId?: string } } : {};
			const hostId = body.target?.hostId;
			if (!hostId) return;
			let entries: RemoteEntry[] = [];
			try {
				entries = await owned();
			} catch {
				if (!clearWhenAccountUnknown) return;
			}
			const entry = entries.find((saved) => saved.hostId === hostId);
			if (entry && !entry.password) return;
			const changed = await daemonFetch(`${base}/api/v1/computer-use/remote/target`, entry
				? {
					method: "PATCH", redirect: "error", signal: AbortSignal.timeout(8_000), headers: { "Content-Type": "application/json" },
					body: JSON.stringify({ hostId, url: remoteUrl(entry, "").href.replace(/\/+$/, ""), credential: entry.password }),
				}
				: { method: "DELETE", redirect: "error", signal: AbortSignal.timeout(8_000) });
			if (!changed.ok) throw new AoError("COMPUTER_USE_TARGET_SYNC_FAILED", `changing the computer-use target failed (${changed.status})`);
		} catch (error) {
			console.warn("[remotes] could not change the computer-use target", error);
		}
	};
	const syncComputerUseTarget = async () => {
		const missed = missedWhileDown;
		missedWhileDown = false;
		await retryDeviceStops();
		await reconcileComputerUseTarget(missed);
	};
	const hostsChanged = async () => {
		onLendChange();
		await reconcileComputerUseTarget();
	};

	const ownedHost = async (hostId: string) => {
		const entry = (await owned()).find((saved) => saved.hostId === hostId);
		if (!entry) throw new ExpectedIpcError("That computer is not one of your remote hosts.");
		return entry;
	};
	const saveLend = async (entry: RemoteEntry, lend: NonNullable<RemoteEntry["lend"]>) => {
		await updateRemote(file, entry.url, { lend });
		onLendChange();
	};
	const turnedOn = new Set<string>();
	const setLend = async (hostId: string, kind: LendKind, on: boolean) => {
		if (kind !== "browser" && kind !== "screen") throw new ExpectedIpcError("Unknown row.");
		const entry = await ownedHost(hostId);
		const { movedTo: _movedTo, pendingOff: _pendingOff, ...rows } = entry.lend ?? {};
		if (on) {
			rows[kind] = true;
			turnedOn.add(hostId);
		} else delete rows[kind];
		await saveLend(entry, rows.browser || rows.screen ? rows : { pendingOff: true });
	};
	const lendRevoked = async (hostId: string) => {
		const entry = (await owned().catch(() => [] as RemoteEntry[])).find((saved) => saved.hostId === hostId);
		if (entry?.lend?.pendingOff) await updateRemote(file, entry.url, { lend: {} });
		else if (!entry) await forgetRevoked(file, hostId, await getAccountId());
	};
	let retry: ReturnType<typeof setTimeout> | undefined;
	const retryDeviceStops = async () => {
		clearTimeout(retry);
		const base = localDaemonBase();
		if (!base) return;
		try {
			const pending = await pendingDeviceStops(file);
			if (!pending.length) return;
			const response = await daemonFetch(`${base}/api/v1/computer-use/remote`, { redirect: "error", signal: AbortSignal.timeout(8_000) });
			if (!response.ok) throw new AoError("COMPUTER_USE_DEVICES_UNREADABLE", `reading the paired computers failed (${response.status})`);
			const body = await response.json() as { devices?: Array<{ deviceId: string; hostId?: string; on: boolean }> };
			if (!Array.isArray(body.devices)) throw new Error("Missing paired device list");
			const completed = new Set(pending);
			let failure: unknown;
			for (const device of body.devices) {
				if (!device.on || !device.hostId || !pending.includes(device.hostId)) continue;
				try {
					const off = await daemonFetch(`${base}/api/v1/computer-use/remote/devices/${encodeURIComponent(device.deviceId)}`, {
						method: "PUT", redirect: "error", signal: AbortSignal.timeout(8_000), headers: { "Content-Type": "application/json" }, body: JSON.stringify({ on: false }),
					});
					if (!off.ok) throw new AoError("COMPUTER_USE_DEVICE_OFF_FAILED", `turning off a paired computer's screen row failed (${off.status})`);
				} catch (error) {
					completed.delete(device.hostId);
					failure = error;
				}
			}
			if (completed.size) {
				await completeDeviceStops(file, completed);
				onLendChange();
			}
			if (completed.size !== pending.length) throw failure;
		} catch (error) {
			console.warn("[remotes] could not turn off a moved host's paired-computer rows", error);
			retry = setTimeout(() => void ordered(retryDeviceStops), 30_000);
			retry.unref?.();
		}
	};
	const lendMoved = async (hostId: string, to: { name: string; at: string }) => {
		const entry = await ownedHost(hostId);
		await saveLend(entry, { movedTo: to });
		await retryDeviceStops();
	};
	const lendHosts = async () => {
		try {
			return (await owned(true)).filter((entry) => entry.lend?.browser || entry.lend?.screen || entry.lend?.pendingOff);
		} catch {
			return [];
		}
	};

	ipcMain.handle("remotes:list", (_event, includeErrorCode?: true) => afterEdits(async () => {
		try {
			// Local pairings need no Cloud account, so listing is never gated on one.
			const localHostId = await localIdentity();
			const entries = await owned();
			return toHostViews(entries.filter((entry) => !localHostId || entry.hostId !== localHostId), lendState);
		} catch (error) {
			// Electron only serializes the message of an IPC rejection. Send
			// coded failures as a structured result for the renderer bridge.
			const code = includeErrorCode === true ? sentryErrorCode(error) : undefined;
			if (!code || !(error instanceof Error)) throw error;
			captureMainError({ category: "ipc", reason: "handler", detail: "channel:remotes:list", error });
			return { code, message: error.toString(), ...(error instanceof ExpectedIpcError ? { expected: true } : {}) };
		}
	}));
	ipcMain.handle("remotes:add", async (_event, input: RemoteEntry) => ordered(async () => {
		const account = await getAccountId();
		const localHostId = await requireLocalIdentity();
		refuseSelf(input.hostId, localHostId);
		// Probe before saving: a host that never answered is worse than no host,
		// because it looks configured.
		let hostId: string;
		try {
			hostId = await identity(input);
		} catch (error) {
			if (error instanceof IncompatibleRemoteVersionError) return "incompatible" as RemoteHealth;
			return "offline" as RemoteHealth;
		}
		refuseSelf(hostId, localHostId);
		const typed: RemoteEntry = { label: input.label, url: input.url, password: input.password, hostId };
		await checkConnectionContext(localHostId, account);
		const paired = await pairOrReuse(account, typed);
		if (paired.result === "unauthorized") return "unauthorized" as RemoteHealth;
		const entry = paired.entry;
		const health = await checkedProbe(entry, account);
		remember(account, typed, paired, health);
		if (health === "online") {
			const previous = (await owned()).find((saved) => saved.hostId === hostId);
			await addRemote(file, entry);
			if (previous && previous.url !== entry.url) await disconnect(previous.url);
			await disconnect(entry.url);
			await hostsChanged();
		}
		return health;
	}));
	ipcMain.handle("remotes:update", async (_event, url: string, changes: RemoteChanges) => ordered(async () => {
		const account = await getAccountId();
		if (!(await owned()).some((entry) => entry.url === url)) throw new ExpectedIpcError("Host does not belong to this account.");
		const editable: RemoteChanges = { label: changes.label, url: changes.url, password: changes.password };
		const current = (await readRemotes(file)).find((entry) => !entry.cleanupOnly && entry.url === url);
		const saved = async (health: RemoteHealth) => {
			if (health === "online") await hostsChanged();
			return health;
		};
		if (editable.password !== undefined && current) {
			const typed: RemoteEntry = { ...current, url: editable.url ?? url, password: editable.password, fallbackPassword: undefined, sealedFallbackPassword: undefined };
			const localHostId = await requireLocalIdentity();
			refuseSelf(typed.hostId, localHostId);
			let actual: string;
			try {
				actual = await identity(typed);
			} catch (error) {
				return error instanceof IncompatibleRemoteVersionError ? "incompatible" : "offline";
			}
			refuseSelf(actual, localHostId);
			if (typed.hostId && actual !== typed.hostId) throw new ExpectedIpcError(`remote host identity changed for ${typed.url}; connection refused`);
			await checkConnectionContext(localHostId, account);
			const paired = await pairOrReuse(account, typed);
			if (paired.result === "unauthorized") return "unauthorized";
			editable.password = paired.entry.password;
			editable.fallbackPassword = paired.entry.fallbackPassword;
			const health = await updateSavedRemote(file, url, editable, disconnect, (entry) => checkedProbe(entry, account));
			remember(account, typed, paired, health);
			return saved(health);
		}
		return saved(await updateSavedRemote(file, url, editable, disconnect, (entry) => checkedProbe(entry, account)));
	}));
	ipcMain.handle("remotes:remove", async (_event, url: string) => ordered(async () => {
		const account = await getAccountId();
		const entries = (await readRemotes(file)).filter((candidate) => candidate.url === url
			&& (!candidate.accountUserId || candidate.accountUserId === account));
		const entry = entries.find((candidate) => !candidate.cleanupOnly)
			?? entries.find((candidate) => candidate.cleanupOnly);
		if (!entry) throw new AoError("REMOTE_HOST_NOT_OWNED", "Host does not belong to this account.");
		await stopDecisionSync(entry.hostId);
		await disconnect(url);
		const key = coordinationKey(entry);
		const unsavedCandidate = unsavedCoordination.get(key);
		await hideAndRetire(entry, account, unsavedCandidate ? [unsavedCandidate.deviceId] : []);
		if (unsavedCandidate) unsavedCoordination.delete(key);
		await hostsChanged();
	}));
	ipcMain.handle("remotes:connect", async (_event, url: string, hostId?: string) => orderedForHost(url, async () => {
		const account = await getAccountId();
		if (!(await owned()).some((entry) => entry.url === url && (!hostId || entry.hostId === hostId))) throw new AoError("REMOTE_HOST_NOT_OWNED", "Host does not belong to this account.");
		const entry = await findRemote(file, url, hostId);
		const localHostId = await localIdentity();
		refuseSelf(entry.hostId, localHostId);
		// A local restart must not retire an already verified, unchanged remote proxy.
		if (!localHostId) {
			const connected = registry.connected(entry);
			if (connected && await getAccountId() === account) return connected;
			throw new LocalIdentityUnavailableError();
		}
		let health: RemoteHealth;
		try { health = await checkedProbe(entry, account); }
		catch (error) {
			const connected = registry.connected(entry);
			if (error instanceof LocalIdentityUnavailableError && connected && await getAccountId() === account) return connected;
			throw error;
		}
		if (health === "offline") {
			const connected = registry.heardWithin(entry, OFFLINE_AFTER_SILENT_MS);
			if (connected && await accountID() === account) return connected;
		}
		let current = entry;
		// Only a release without device tokens, as after a rollback, refuses a token with
		// BAD_PASSWORD; the kept password works there. Any other answer, or none, keeps it out.
		if (health === "unauthorized" && current.fallbackPassword && current.password.startsWith(DEVICE_TOKEN_PREFIX)
			&& await authErrorCode(current) === "BAD_PASSWORD") {
			const previous: RemoteEntry = { ...current, password: current.fallbackPassword, fallbackPassword: undefined };
			if (await checkedProbe(previous, account) === "online") {
				current = await updateRemote(file, url, { password: previous.password });
				health = "online";
			}
		}
		if (health !== "online") throw new ExpectedIpcError(`host ${url} is ${health}`);
		// Swap a pairing password for this device's own token, but never under a
		// live connection: the new credential restarts the host's proxy.
		if (holdsPairingPassword(current) && !registry.connected(current) && Date.now() >= (askAgainAt.get(current.hostId ?? "") ?? 0)) {
			const paired = await pairOwnToken(current);
			if (paired.result === "paired") {
				current = await updateRemote(file, url, { password: paired.entry.password, fallbackPassword: paired.entry.fallbackPassword });
			}
		}
		current = await ensureCoordinationCredential(current, localHostId, account);
		await checkConnectionContext(localHostId, account);
		if (current !== entry) await hostsChanged();
		return registry.connect(current);
	}));
	// AO Cloud calls run outside the ordered queue: a slow answer must not hold
	// up list, connect and the other handlers for locally paired hosts.
	const accountHosts = async <T>(method: string, path: string, options: { body?: unknown; timeoutMs?: number; account?: string } = {}): Promise<T> => {
		const signal = options.timeoutMs === undefined ? undefined : AbortSignal.timeout(options.timeoutMs);
		let response: { status: number; body: string };
		try {
			const pending = cloudRequest(method, `/api/cloud/v1/me/hosts${path}`, { body: options.body, signal, account: options.account });
			// The signal cancels the fetch; the race also ends a wait that never
			// reaches the fetch, such as a stalled sign-in refresh.
			response = signal
				? await Promise.race([pending, new Promise<never>((_, reject) => signal.addEventListener("abort", () => reject(signal.reason), { once: true }))])
				: await pending;
		} catch (error) {
			// The Cloud proxy rejects a dropped connection as an expected error with
			// fetch's own text; this sync says it in its own words instead.
			if (error instanceof ExpectedIpcError && !isUnreachableFetchError(error.cause)) throw error;
			throw new ExpectedIpcError("Orchestrator Cloud did not answer the host sync.");
		}
		if (response.status >= 300) throw new ExpectedIpcError(`Orchestrator Cloud host sync failed (${response.status}).`);
		return (response.body ? JSON.parse(response.body) : {}) as T;
	};
	const importAccountHost = async (account: string, host: AccountHost, afterConnects: (url: string) => Promise<void>) => {
		if (!host.hostId || !ACCOUNT_TOKEN.test(host.token ?? "")) throw new ExpectedIpcError("Invalid account host credential.");
		const saved = async () => (await readRemotes(file)).find((entry) => !entry.cleanupOnly && entry.hostId === host.hostId);
		let local = await saved();
		if (local?.url !== host.url) {
			if (local) await afterConnects(local.url);
			await afterConnects(host.url);
			local = await saved();
		}
		// Keep the original password on the machine that performed pairing; a
		// Cloud refresh must not replace it with the narrower account token. A
		// password this launch cannot decrypt is kept the same way.
		if (local && (!local.accountUserId || (local.sealedPassword && !local.accountToken) || (local.password && !holdsAccountToken(local)))) {
			if (local.label !== host.label || local.url !== host.url) await updateRemote(file, local.url, { label: host.label, url: host.url });
			return;
		}
		if (local?.accountUserId === account) {
			if (local.sealedPassword && local.accountToken) {
				if (!local.coordinationToken || local.coordinationParentHash === credentialFingerprint(host.token)) {
					if (local.label !== host.label || local.url !== host.url) await updateRemote(file, local.url, { label: host.label, url: host.url });
					return;
				}
				const pending = [...new Set([...(local.pendingCoordinationDeviceIds ?? []), ...(local.coordinationDeviceId ? [local.coordinationDeviceId] : [])])];
				await updateRemote(file, local.url, {
					label: host.label, url: host.url,
					coordinationToken: "", coordinationDeviceId: "", coordinationParentHash: "",
					pendingCoordinationDeviceIds: pending,
				});
				return;
			}
			await updateRemote(file, local.url, {
				label: host.label, url: host.url, password: host.token, accountUserId: account,
			});
			return;
		}
		await addRemote(file, {
			hostId: host.hostId, label: host.label, url: host.url, password: host.token, accountUserId: account,
		});
	};
	// Syncs read the directory at the same time. One that started before an
	// already applied one holds an older listing and writes nothing.
	let startedSyncs = 0;
	let appliedSync = 0;
	ipcMain.handle("remotes:syncAccountHosts", async (_event, expectedAccountId: string) => {
		if (await accountID() !== expectedAccountId) throw new ExpectedIpcError("Account changed during host sync.");
		const sync = ++startedSyncs;
		const { hosts = [] } = await accountHosts<{ hosts?: AccountHost[] }>("GET", "", { timeoutMs: accountDirectoryTimeoutMs });
		await syncEdit(async (afterConnects) => {
			if (sync < appliedSync) return;
			const account = await accountID();
			if (account !== expectedAccountId) throw new ExpectedIpcError("Account changed during host sync.");
			appliedSync = sync;
			await retryCleanupRecords(account);
			for (const host of hosts) await importAccountHost(account, host, afterConnects);
			const current = new Set(hosts.map((host) => host.hostId));
			for (const entry of await owned()) {
				// Only account-imported credentials are directory-managed. A machine
				// paired here with its original password remains a local pairing.
				if (entry.hostId && entry.accountUserId === account && !current.has(entry.hostId) && holdsAccountToken(entry)) {
					// A host that still syncs decisions stays until that stops;
					// the next directory sync tries again.
					try {
						await stopDecisionSync(entry.hostId);
					} catch {
						continue;
					}
					await afterConnects(entry.url);
					await disconnect(entry.url);
					await hideAndRetire(entry, account);
				}
			}
			await hostsChanged();
		});
	});
	ipcMain.handle("remotes:rename", async (_event, url: string, name: string) => {
		const account = await accountID();
		const entry = (await owned()).find((saved) => saved.url === url);
		if (!entry?.hostId) throw new ExpectedIpcError("Host does not belong to this account.");
		const { hosts = [] } = await accountHosts<{ hosts?: AccountHost[] }>("GET", "", { timeoutMs: accountDirectoryTimeoutMs });
		const listed = hosts.find((host) => host.hostId === entry.hostId);
		if (!listed) return false;
		if (await accountID() !== account) throw new ExpectedIpcError("Account changed during host sync.");
		const label = fitHostLabel(name);
		// A changed token would make AO Cloud replace the machine's tunnel.
		await accountHosts("PUT", `/${encodeURIComponent(listed.hostId)}`, { body: { label, url: listed.url, token: listed.token }, timeoutMs: accountDirectoryTimeoutMs, account });
		await ordered(async () => {
			if (await accountID() !== account) return;
			appliedSync = ++startedSyncs;
			const saved = (await owned()).find((host) => host.hostId === entry.hostId);
			if (saved) await updateRemote(file, saved.url, { label });
			await hostsChanged();
		});
		return true;
	});
	ipcMain.handle("remotes:linkAccountHost", async (_event, url: string) => {
		await accountID();
		// Read before issuing: issuing the token moves it from any other account.
		const { hostKeys } = await accountHosts<{ hostKeys?: boolean }>("GET", "", { timeoutMs: accountDirectoryTimeoutMs });
		const issued = await ordered(async () => {
			const account = await accountID();
			const entry = (await readRemotes(file)).find((saved) => !saved.cleanupOnly && saved.url === url && (!saved.accountUserId || saved.accountUserId === account));
			if (!entry?.hostId) throw new ExpectedIpcError("Pair this host before linking it to your account.");
			const localHostId = await requireLocalIdentity();
			refuseSelf(entry.hostId, localHostId);
			const actual = await identity(entry);
			refuseSelf(actual, localHostId);
			if (actual !== entry.hostId) throw new ExpectedIpcError("Remote host identity changed; connection refused.");
			await checkConnectionContext(localHostId, account);
			const endpoint = new URL("/api/v1/remote-host/account-token", entry.url);
			const response = await fetch(endpoint, {
				method: "POST", redirect: "error",
				headers: { Authorization: `Bearer ${entry.password}`, "X-AO-Expected-Host-ID": entry.hostId, "X-AO-Account-ID": account },
				signal: AbortSignal.timeout(8_000),
			});
			if (!response.ok) throw new ExpectedIpcError("The host did not accept account linking. Check its password and version.");
			const result = await response.json() as { hostId?: string; token?: string; hostKey?: string };
			if (result.hostId !== entry.hostId || !ACCOUNT_TOKEN.test(result.token ?? "")) throw new ExpectedIpcError("The host returned an invalid account credential.");
			// With the machine's host key AO Cloud needs its own signature; an AO Cloud
			// that does not say it takes host keys refuses the field.
			const hostKey = hostKeys === true && /^[A-Za-z0-9_-]{43}$/.test(result.hostKey ?? "") ? result.hostKey : undefined;
			return { account, hostId: entry.hostId, registration: { label: entry.label, url: entry.url, token: result.token, hostKey } };
		});
		if (await accountID() !== issued.account) throw new ExpectedIpcError("Account changed during remote connection.");
		// No time limit: AO Cloud may first make the machine's tunnel, which can
		// take more than a minute.
		await accountHosts("PUT", `/${encodeURIComponent(issued.hostId)}`, { body: issued.registration, account: issued.account });
	});
	ipcMain.handle("remotes:setLend", (_event, hostId: string, kind: LendKind, on: boolean) => ordered(() => setLend(hostId, kind, on === true)));
	ipcMain.handle("remotes:startMove", async (_event, hostId: string, sessionId: string, input: { projectId?: unknown; transferId?: unknown; stopTurn?: unknown; afterTurn?: unknown }) => {
		const entry = (await owned()).find((saved) => saved.hostId === hostId);
		if (!entry?.hostId) throw new ExpectedIpcError("That computer is not one of your remote hosts.");
		if (!entry.password) throw new ExpectedIpcError(`Connect to ${entry.label} again before moving a session to it.`);
		refuseSelf(entry.hostId, await requireLocalIdentity());
		const base = localDaemonBase();
		if (!base) throw new LocalIdentityUnavailableError();
		const response = await daemonFetch(`${base}/api/v1/sessions/${encodeURIComponent(sessionId)}/move`, {
			method: "POST",
			redirect: "error",
			headers: { "Content-Type": "application/json" },
			body: JSON.stringify({
				destination: { hostId: entry.hostId, label: entry.label, url: entry.url, token: entry.password },
				projectId: typeof input?.projectId === "string" ? input.projectId : "",
				...(typeof input?.transferId === "string" && input.transferId ? { transferId: input.transferId } : {}),
				...(input?.stopTurn === true ? { stopTurn: true } : {}),
				...(input?.afterTurn === true ? { afterTurn: true } : {}),
			}),
			signal: AbortSignal.timeout(15_000),
		});
		return { ok: response.ok, status: response.status, body: await response.json().catch(() => ({})) as unknown };
	});
	const updatableHost = async (url: string) => {
		// Hand-paired hosts need no Cloud account (a fork build has none); owned()
		// still keeps an account's hosts to that account.
		const account = await getAccountId();
		const entry = (await owned()).find((saved) => saved.url === url);
		if (!entry?.hostId) throw new ExpectedIpcError("Host does not belong to this account.");
		const localHostId = await requireLocalIdentity();
		refuseSelf(entry.hostId, localHostId);
		let actual: string | undefined;
		try { actual = await identity(entry); }
		catch (error) {
			if (!(error instanceof IncompatibleRemoteVersionError)) return null;
			actual = error.hostId;
		}
		if (actual !== entry.hostId) throw new ExpectedIpcError(`remote host identity changed for ${entry.url}; connection refused`);
		await checkConnectionContext(localHostId, account);
		return entry;
	};
	ipcMain.handle("remotes:hostUpdate", async (_event, url: string) => {
		const entry = await updatableHost(url);
		return entry ? hostUpdate.read(entry) : null;
	});
	ipcMain.handle("remotes:checkHostUpdate", async (_event, url: string) => {
		const entry = await updatableHost(url);
		if (!entry) throw new ExpectedIpcError(`host ${url} is offline`);
		try { return await hostUpdate.check(entry); }
		catch (error) { throw new ExpectedIpcError(error instanceof Error ? error.message : String(error)); }
	});
	ipcMain.handle("remotes:startHostUpdate", async (_event, url: string, version?: string) => {
		const entry = await updatableHost(url);
		if (!entry) throw new ExpectedIpcError(`host ${url} is offline`);
		try { return await hostUpdate.start(entry, typeof version === "string" && version ? version : undefined); }
		catch (error) { throw new ExpectedIpcError(error instanceof Error ? error.message : String(error)); }
	});
	ipcMain.handle("remotes:logHarnessSync", async (_event, line: unknown) => {
		if (typeof line === "string") console.log(line.slice(0, 500));
	});
	ipcMain.handle("remotes:disconnect", async (_event, url: string) => orderedForHost(url, () => disconnect(url)));
	// Forgetting a host also stops decision sync with it: otherwise this
	// computer's daemon keeps copying decisions to it with no switch left to
	// turn that off. When that cannot be done the host stays, switch and all.
	async function stopDecisionSync(hostId: string | undefined) {
		if (!localDaemonRequest || !hostId) return;
		const status = await localDaemonRequest("DELETE", `/api/v1/decision-peers/${encodeURIComponent(hostId)}`)
			.then((response) => response.status, () => 0);
		// 404: never linked, or a daemon without decision sync.
		if (status === 204 || status === 404) return;
		// 409: that machine links to this one and keeps syncing on its own
		// credential. Forgetting the host here would hide that link.
		if (status === 409) {
			throw new ExpectedIpcError("That machine links to this computer to sync decisions, so it was not removed. "
				+ "Turn off its link on that machine, or revoke its \u201cDecision sync from\u201d device in Settings, then remove it.");
		}
		throw new ExpectedIpcError("Could not stop decision sync with this host, so it was not removed. Try again.");
	}
	// Linking a saved host for decision sync hands its saved (possibly
	// keychain-sealed) credential to this computer's daemon over loopback, once.
	// The daemon mints a sync-only token on that host and keeps only that; the
	// renderer gets back neither the credential nor the token.
	ipcMain.handle("remotes:setDecisionSync", async (_event, url: string, enabled: boolean): Promise<DecisionSyncResult> => ordered(async () => {
		if (!localDaemonRequest) return { ok: false, code: "UNAVAILABLE" };
		const entry = (await owned()).find((candidate) => candidate.url === url);
		if (!entry) return { ok: false, code: "NOT_FOUND" };
		if (!entry.hostId) return { ok: false, code: "NO_HOST_ID" };
		if (!enabled) {
			const response = await localDaemonRequest("DELETE", `/api/v1/decision-peers/${encodeURIComponent(entry.hostId)}`);
			return response.status === 204 || response.status === 404 ? { ok: true, warnings: [] } : { ok: false, code: errorCode(response.body) };
		}
		// An account-linked host's saved secret is an account token, which the
		// host does not accept for minting device credentials here yet.
		if (holdsAccountToken(entry) || !entry.password) return { ok: false, code: "UNSUPPORTED_CREDENTIAL" };
		const response = await localDaemonRequest("POST", "/api/v1/decision-peers", {
			url: entry.url, expectedHostId: entry.hostId, label: entry.label, credential: entry.password,
		});
		if (response.status !== 200) return { ok: false, code: errorCode(response.body) };
		const parsed = JSON.parse(response.body) as { warnings?: { callId: string; field: string }[] };
		return { ok: true, warnings: (parsed.warnings ?? []).map(({ callId, field }) => ({ callId, field })) };
	}));
	ipcMain.handle("remotes:computerName", () => computerName());
	ipcMain.handle("remotes:previewUrl", async (_event, hostId: string, sessionId: string, sourceUrl: string) => {
		const account = await getAccountId();
		if (!(await owned()).some((entry) => entry.hostId === hostId)) throw new AoError("REMOTE_HOST_NOT_OWNED", "Host does not belong to this account.");
		refuseSelf(hostId, await localIdentity());
		if (await getAccountId() !== account) throw new AoError("ACCOUNT_CHANGED_DURING_CONNECT", "Account changed during remote connection.");
		return registry.previewUrl(hostId, sessionId, sourceUrl);
	});
	ipcMain.handle("remotes:previewUrls", async (_event, hostId: string, requests: unknown) => {
		if (!Array.isArray(requests)) throw new ExpectedIpcError("preview addresses must be a list");
		const account = await getAccountId();
		if (!(await owned()).some((entry) => entry.hostId === hostId)) throw new AoError("REMOTE_HOST_NOT_OWNED", "Host does not belong to this account.");
		refuseSelf(hostId, await localIdentity());
		if (await getAccountId() !== account) throw new AoError("ACCOUNT_CHANGED_DURING_CONNECT", "Account changed during remote connection.");
		return requests.map((request: unknown) => {
			const { sessionId, sourceUrl } = (request ?? {}) as { sessionId?: unknown; sourceUrl?: unknown };
			if (typeof sessionId !== "string" || typeof sourceUrl !== "string") throw new ExpectedIpcError("each preview address needs a session and a source URL");
			return registry.previewUrl(hostId, sessionId, sourceUrl);
		});
	});
	ipcMain.handle("remotes:resolvePreviewUrl", async (_event, hostId: string, sessionId: string, viewedUrl: string) => {
		const account = await getAccountId();
		if (!(await owned()).some((entry) => entry.hostId === hostId)) throw new AoError("REMOTE_HOST_NOT_OWNED", "Host does not belong to this account.");
		refuseSelf(hostId, await localIdentity());
		if (await getAccountId() !== account) throw new AoError("ACCOUNT_CHANGED_DURING_CONNECT", "Account changed during remote connection.");
		return registry.resolvePreviewUrl(hostId, sessionId, viewedUrl);
	});
	ipcMain.handle("remotes:agentBrowserUrl", async (_event, hostId: string, sessionId: string) => {
		if (!(await owned()).some((entry) => entry.hostId === hostId)) throw new ExpectedIpcError("Host does not belong to this account.");
		return registry.agentBrowserUrl(hostId, sessionId);
	});
	ipcMain.handle("remotes:externalUrl", async (_event, hostId: string, url: string) => {
		const account = await getAccountId();
		refuseSelf(hostId, await localIdentity());
		if (!(await owned()).some((entry) => entry.hostId === hostId)) throw new ExpectedIpcError("Host does not belong to this account.");
		if (await getAccountId() !== account) throw new ExpectedIpcError("Account changed during remote connection.");
		return registry.externalUrl(hostId, url);
	});
	// Hand-paired hosts need no Cloud account (a fork build has none).
	ipcMain.handle("remotes:loopbackReach", async (_event, hostId: string) => {
		if (!(await owned()).some((entry) => entry.hostId === hostId)) throw new ExpectedIpcError("Host does not belong to this account.");
		return registry.loopbackReach(hostId);
	});

	return {
		setLend: (hostId, kind, on) => ordered(() => setLend(hostId, kind, on)),
		lendMoved: (hostId, to) => ordered(() => lendMoved(hostId, to)),
		lendHosts,
		lendRevoked: (hostId) => ordered(() => lendRevoked(hostId)),
		lendTurnedOn: (hostId) => turnedOn.delete(hostId),
		reconcileComputerUseTarget: () => ordered(() => reconcileComputerUseTarget()),
		syncComputerUseTarget: () => ordered(syncComputerUseTarget),
	};
}

/** The API error code from a daemon error body, never its message. */
function errorCode(body: string): string {
	try {
		const code = (JSON.parse(body) as { code?: unknown }).code;
		return typeof code === "string" && code ? code : "FAILED";
	} catch {
		return "FAILED";
	}
}
