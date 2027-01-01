import { AoError } from "../../../packages/shared/telemetry/ao-error";
import { randomUUID } from "node:crypto";
import { mkdir, readFile, rename, rm, stat, writeFile } from "node:fs/promises";
import { dirname } from "node:path";

// Saved desktop connections. Older records have no hostId and must be paired
// again before a saved password can be sent to their address.
export type RemoteEntry = {
	label: string;
	url: string;
	password: string;
	hostId?: string;
	accountUserId?: string;
	/** An encrypted password this launch could not decrypt, kept so a write does not lose it. */
	sealedPassword?: string;
	/** Set beside sealedPassword when that password is the account's token, not a pairing password. */
	accountToken?: true;
	/** The pairing password swapped for the token in `password`, used again if the host forgets the token. */
	fallbackPassword?: string;
	/** An encrypted fallbackPassword this launch could not decrypt. */
	sealedFallbackPassword?: string;
	/**
	 * Route-filtered agent-coordination token. Intentionally plaintext so the Go
	 * CLI can use it; remotes.json is owner-only and the token is protected as
	 * full transitive host authority because it can prompt OS-authority agents.
	 */
	coordinationToken?: string;
	/** Device row backing coordinationToken, used to retire it remotely. */
	coordinationDeviceId?: string;
	/** SHA-256 of the full credential that issued coordinationToken. */
	coordinationParentHash?: string;
	/** Old coordination children that must be retired before another is issued. */
	pendingCoordinationDeviceIds?: string[];
	/** Hidden tombstone retaining the original host authority until child cleanup succeeds. */
	cleanupOnly?: true;
	/** What this Mac lends the host: its browser, its screen, or where another Mac took it over. */
	lend?: { browser?: true; screen?: true; movedTo?: { name: string; at: string }; pendingOff?: true };
};

export const DEVICE_TOKEN_PREFIX = "aod_";
export const COORDINATION_TOKEN_PREFIX = "aoc_";

export function holdsPairingPassword(entry: Pick<RemoteEntry, "password">): boolean {
	return entry.password !== "" && !entry.password.startsWith(DEVICE_TOKEN_PREFIX) && !ACCOUNT_TOKEN.test(entry.password);
}

/** An AO account's token for a host: 32 random bytes in hex. A pairing password never has this shape. */
export const ACCOUNT_TOKEN = /^[0-9a-f]{64}$/;

/** Whether the saved credential is the account's token; read from the marker when the password cannot be decrypted. */
export function holdsAccountToken(entry: Pick<RemoteEntry, "password" | "accountToken">): boolean {
	return entry.password ? ACCOUNT_TOKEN.test(entry.password) : entry.accountToken === true;
}

export type PasswordCipher = { encrypt(plain: string): string; decrypt(sealed: string): string };

// Resolved on every read and write: the OS keychain may only be usable once the app is ready.
let currentCipher: () => PasswordCipher | null = () => null;

/** Saved passwords are encrypted with the cipher this returns; null keeps them in plaintext. */
export function setPasswordCipher(resolve: () => PasswordCipher | null): void {
	currentCipher = resolve;
}

type StoredRemote = Omit<RemoteEntry, "password"> & { password?: string };

function unsealFallback(plain: string | undefined, sealed: string | undefined, cipher: PasswordCipher | null): Pick<RemoteEntry, "fallbackPassword" | "sealedFallbackPassword"> {
	if (sealed === undefined) return plain ? { fallbackPassword: plain } : {};
	if (cipher) {
		try {
			return { fallbackPassword: cipher.decrypt(sealed) };
		} catch {
			// Encrypted by another keychain; kept below.
		}
	}
	return { sealedFallbackPassword: sealed };
}

function sealFallback(plain: string | undefined, sealed: string | undefined, cipher: PasswordCipher | null): Pick<RemoteEntry, "fallbackPassword" | "sealedFallbackPassword"> {
	if (plain) return cipher ? { sealedFallbackPassword: cipher.encrypt(plain) } : { fallbackPassword: plain };
	return sealed ? { sealedFallbackPassword: sealed } : {};
}

function unseal({ password, sealedPassword, accountToken, fallbackPassword, sealedFallbackPassword, ...stored }: StoredRemote, cipher: PasswordCipher | null): RemoteEntry {
	const rest = { ...stored, ...unsealFallback(fallbackPassword, sealedFallbackPassword, cipher) };
	if (sealedPassword === undefined) return { ...rest, password: password ?? "" };
	if (cipher) {
		try {
			return { ...rest, password: cipher.decrypt(sealedPassword) };
		} catch {
			// Encrypted by another keychain; keep it and let the host ask for a new pairing.
		}
	}
	return { ...rest, password: "", sealedPassword, ...(accountToken ? { accountToken } : {}) };
}

function seal({ password, sealedPassword, accountToken, fallbackPassword, sealedFallbackPassword, ...entry }: RemoteEntry, cipher: PasswordCipher | null): StoredRemote {
	const rest = { ...entry, ...sealFallback(fallbackPassword, sealedFallbackPassword, cipher) };
	if (cipher && password) return { ...rest, sealedPassword: cipher.encrypt(password), ...(ACCOUNT_TOKEN.test(password) ? { accountToken: true as const } : {}) };
	if (!password && sealedPassword) return { ...rest, sealedPassword, ...(accountToken ? { accountToken } : {}) };
	return { ...rest, password };
}

export class RemotesFilePermissionError extends Error {
	readonly code: string = "REMOTES_FILE_PERMISSION_ERROR";
	constructor(
		readonly path: string,
		readonly mode: number,
	) {
		super(
			`${path} holds remote credentials and is readable by others (mode ${mode.toString(8).padStart(4, "0")}) — run: chmod 600 ${path}`,
		);
	}
}

function isMissing(error: unknown): boolean {
	return (error as NodeJS.ErrnoException | undefined)?.code === "ENOENT";
}

type Saved = { remotes: StoredRemote[]; revoking?: StoredRemote[]; devicesOff?: string[] };

export async function readRemotes(path: string, includeRevoking = false): Promise<RemoteEntry[]> {
	const { remotes, revoking = [] } = await readStoredRemotes(path);
	const cipher = currentCipher();
	return (includeRevoking ? [...remotes, ...revoking] : remotes).map((stored) => unseal(stored, cipher));
}

async function readStoredRemotes(path: string): Promise<Saved> {
	let mode: number;
	try {
		mode = (await stat(path)).mode & 0o777;
	} catch (error) {
		if (isMissing(error)) return { remotes: [] };
		throw error;
	}
	// Mirrors the CLI: a world-readable credential file is refused, not tolerated.
	// Windows is exempt for the same reason it is in the CLI (cli/remote.go:154):
	// Node reports 0o666 for every writable file there, so the check would refuse
	// every remotes.json on that platform and take saved hosts down with it.
	if (process.platform !== "win32" && mode & 0o077) throw new RemotesFilePermissionError(path, mode);

	const parsed = JSON.parse(await readFile(path, "utf8")) as Partial<Saved>;
	return { ...parsed, remotes: parsed.remotes ?? [] };
}

/** Rewrites plaintext passwords encrypted, when a cipher is available. */
export async function sealSavedPasswords(path: string): Promise<void> {
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		if (!currentCipher() || ![...saved.remotes, ...(saved.revoking ?? [])].some((stored) => stored.password || stored.fallbackPassword)) return;
		await writeRemotes(path, saved);
	});
}

// Write beside the existing file so interruption never truncates the only
// saved copy. The temporary file is 0600 before its contents are written.
async function writeRemotes(path: string, saved: Saved): Promise<void> {
	await mkdir(dirname(path), { recursive: true, mode: 0o700 });
	const temporary = `${path}.${randomUUID()}.tmp`;
	let renamed = false;
	try {
		const cipher = currentCipher();
		const protect = (entry: StoredRemote) => seal(unseal(entry, cipher), cipher);
		const stored = {
			...saved, remotes: saved.remotes.map(protect),
			revoking: saved.revoking?.length ? saved.revoking.map(protect) : undefined,
		};
		await writeFile(temporary, `${JSON.stringify(stored, null, 2)}\n`, {
			encoding: "utf8",
			mode: 0o600,
			flag: "wx",
		});
		await rename(temporary, path);
		renamed = true;
	} finally {
		if (!renamed) await rm(temporary, { force: true });
	}
}

// A concurrent add/update/remove must not overwrite another call's read-modify-write.
let mutationQueue: Promise<void> = Promise.resolve();

function serializeMutation<T>(operation: () => Promise<T>): Promise<T> {
	const queued = mutationQueue.then(operation, operation);
	mutationQueue = queued.then(() => undefined, () => undefined);
	return queued;
}

export async function addRemote(path: string, entry: RemoteEntry): Promise<void> {
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		const existing = saved.remotes.map((entry) => unseal(entry, currentCipher()));
		const sameHost = (candidate: Pick<RemoteEntry, "hostId">) => !!entry.hostId && candidate.hostId === entry.hostId;
		const legacySameAddress = (candidate: RemoteEntry) => candidate.url === entry.url && (!candidate.hostId || !entry.hostId);
		const replaced = existing.filter((candidate) => sameHost(candidate) || legacySameAddress(candidate));
		const pendingCoordinationDeviceIds = [...new Set([
			...(entry.pendingCoordinationDeviceIds ?? []),
			...replaced.flatMap((candidate) => [
				...(candidate.pendingCoordinationDeviceIds ?? []),
				...(candidate.coordinationDeviceId ? [candidate.coordinationDeviceId] : []),
			]),
		])].filter((deviceId) => deviceId !== entry.coordinationDeviceId);
		const previousLend = replaced.find((candidate) => candidate.lend)?.lend ?? saved.revoking?.find((candidate) => sameHost(candidate))?.lend;
		saved.revoking = saved.revoking?.filter((candidate) => !sameHost(candidate));
		const withLend = entry.lend || !previousLend ? entry : { ...entry, lend: previousLend };
		const replacement: RemoteEntry = pendingCoordinationDeviceIds.length > 0
			? { ...withLend, cleanupOnly: undefined, pendingCoordinationDeviceIds }
			: { ...withLend, cleanupOnly: undefined };
		const displaced = existing
			.filter((candidate) => candidate.url === entry.url && !sameHost(candidate) && !legacySameAddress(candidate))
			.map((candidate) => toCleanupRemote(candidate))
			.filter((candidate): candidate is RemoteEntry => candidate !== undefined);
		saved.remotes = [
			...existing.filter((candidate) => !replaced.includes(candidate) && candidate.url !== entry.url),
			...displaced,
			replacement,
		];
		await writeRemotes(path, saved);
	});
}

function coordinationDeviceIDs(entry: Pick<RemoteEntry, "coordinationDeviceId" | "pendingCoordinationDeviceIds">, extra: string[] = []): string[] {
	return [...new Set([
		...(entry.pendingCoordinationDeviceIds ?? []),
		...(entry.coordinationDeviceId ? [entry.coordinationDeviceId] : []),
		...extra,
	])];
}

function toCleanupRemote(entry: RemoteEntry, extraDeviceIDs: string[] = []): RemoteEntry | undefined {
	const pendingCoordinationDeviceIds = coordinationDeviceIDs(entry, extraDeviceIDs);
	if (pendingCoordinationDeviceIds.length === 0 && !entry.coordinationToken) return undefined;
	const untrackedCoordinationToken = entry.coordinationToken && !entry.coordinationDeviceId
		? entry.coordinationToken
		: undefined;
	const {
		coordinationToken: _token, coordinationDeviceId: _device, coordinationParentHash: _parent,
		pendingCoordinationDeviceIds: _pending, ...kept
	} = entry;
	return {
		...kept,
		cleanupOnly: true,
		...(untrackedCoordinationToken ? { coordinationToken: untrackedCoordinationToken } : {}),
		...(pendingCoordinationDeviceIds.length > 0 ? { pendingCoordinationDeviceIds } : {}),
	};
}

function queueLendStop(saved: Saved, entry: RemoteEntry): void {
	if (!entry.hostId || !(entry.lend?.browser || entry.lend?.screen || entry.lend?.pendingOff)) return;
	const {
		fallbackPassword: _fallback, sealedFallbackPassword: _sealed,
		coordinationToken: _coordination, coordinationDeviceId: _device, coordinationParentHash: _parent,
		pendingCoordinationDeviceIds: _pending, cleanupOnly: _cleanup, ...connection
	} = entry;
	saved.revoking = [
		...(saved.revoking ?? []).filter((candidate) => candidate.hostId !== entry.hostId || candidate.accountUserId !== entry.accountUserId),
		{ ...connection, lend: { pendingOff: true } },
	];
}

/** Hide an active host locally while durably retaining any remote child cleanup. */
export async function queueRemoteCleanup(path: string, url: string, hostId: string | undefined, extraDeviceIDs: string[] = []): Promise<RemoteEntry | undefined> {
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		const existing = saved.remotes.map((entry) => unseal(entry, currentCipher()));
		const current = existing.find((candidate) => candidate.url === url
			&& (!hostId || candidate.hostId === hostId)
			&& !candidate.cleanupOnly)
			?? existing.find((candidate) => candidate.url === url
				&& (!hostId || candidate.hostId === hostId)
				&& candidate.cleanupOnly);
		if (!current) return undefined;
		const cleanup = toCleanupRemote(current, extraDeviceIDs);
		queueLendStop(saved, current);
		saved.remotes = existing.flatMap((candidate) => candidate === current
			? (cleanup ? [cleanup] : [])
			: [candidate]);
		await writeRemotes(path, saved);
		return cleanup;
	});
}

/** Keep the cleanup of a child issued to a host that is no longer saved. False while the host is saved. */
export async function queueRemovedRemoteCleanup(path: string, entry: RemoteEntry, deviceId: string): Promise<boolean> {
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		const existing = saved.remotes.map((candidate) => unseal(candidate, currentCipher()));
		const same = existing.filter((candidate) => candidate.hostId === entry.hostId && candidate.accountUserId === entry.accountUserId);
		if (!entry.hostId || same.some((candidate) => !candidate.cleanupOnly)) return false;
		const waiting = same.find((candidate) => candidate.url === entry.url);
		const cleanup = toCleanupRemote(waiting ?? entry, [deviceId]);
		if (!cleanup) return false;
		saved.remotes = waiting ? existing.map((candidate) => candidate === waiting ? cleanup : candidate) : [...existing, cleanup];
		await writeRemotes(path, saved);
		return true;
	});
}

/** Drop the children a cleanup revoked. Its tombstone stays while others, queued meanwhile, still wait. */
export async function removeCleanupRemote(path: string, done: RemoteEntry): Promise<void> {
	const revoked = coordinationDeviceIDs(done);
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		const remotes = saved.remotes.flatMap((candidate) => {
			if (!candidate.cleanupOnly || candidate.url !== done.url || candidate.hostId !== done.hostId
				|| candidate.accountUserId !== done.accountUserId) return [candidate];
			const waiting = coordinationDeviceIDs(candidate).filter((id) => !revoked.includes(id));
			// A token without a device ID cannot be revoked, so it was not.
			const untracked = candidate.coordinationToken && !candidate.coordinationDeviceId;
			return waiting.length > 0 || untracked ? [{ ...candidate, pendingCoordinationDeviceIds: waiting.length > 0 ? waiting : undefined }] : [];
		});
		await writeRemotes(path, { ...saved, remotes });
	});
}

/** An edit: only the fields it carries change. */
export type RemoteChanges = Partial<RemoteEntry>;

/**
 * Absent fields keep their saved value. Written with an explicit `??` per field
 * rather than a spread because Electron's structured clone preserves a key whose
 * value is undefined — `{ password: undefined }` must not wipe a working
 * password, which is exactly what "leave blank to keep it" sends.
 */
export function applyRemoteChanges(entry: RemoteEntry, changes: RemoteChanges): RemoteEntry {
	const passwordChanged = changes.password !== undefined && changes.password !== entry.password;
	const pending = passwordChanged
		? [...new Set([...(entry.pendingCoordinationDeviceIds ?? []), ...(entry.coordinationDeviceId ? [entry.coordinationDeviceId] : [])])]
		: changes.pendingCoordinationDeviceIds ?? entry.pendingCoordinationDeviceIds;
	const changedString = (next: string | undefined, current: string | undefined) => next === undefined ? current : next || undefined;
	return {
		label: changes.label ?? entry.label,
		url: changes.url ?? entry.url,
		password: changes.password ?? entry.password,
		hostId: entry.hostId,
		accountUserId: changes.accountUserId ?? entry.accountUserId,
		sealedPassword: changes.password === undefined ? entry.sealedPassword : undefined,
		accountToken: changes.password === undefined ? entry.accountToken : undefined,
		fallbackPassword: changes.password === undefined ? entry.fallbackPassword : changes.fallbackPassword,
		sealedFallbackPassword: changes.password === undefined ? entry.sealedFallbackPassword : undefined,
		coordinationToken: passwordChanged ? undefined : changedString(changes.coordinationToken, entry.coordinationToken),
		coordinationDeviceId: passwordChanged ? undefined : changedString(changes.coordinationDeviceId, entry.coordinationDeviceId),
		coordinationParentHash: passwordChanged ? undefined : changedString(changes.coordinationParentHash, entry.coordinationParentHash),
		pendingCoordinationDeviceIds: pending && pending.length > 0 ? pending : undefined,
		cleanupOnly: entry.cleanupOnly,
		lend: changes.lend ?? entry.lend,
	};
}

export async function updateRemote(path: string, url: string, changes: RemoteChanges): Promise<RemoteEntry> {
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		const existing = saved.remotes.map((entry) => unseal(entry, currentCipher()));
		const current = existing.find((candidate) => candidate.url === url && !candidate.cleanupOnly);
		if (!current) throw new AoError("SAVED_REMOTE_NOT_FOUND", "no saved host for this address");
		const updated = applyRemoteChanges(current, changes);
		// Re-pointing a host MOVES its entry. A different identified host already
		// sitting on the new address may still own live child credentials, so keep
		// those under that original host as a cleanup tombstone. Legacy duplicates
		// and duplicate rows for the same host retain the existing absorb behavior.
		const remotes = existing.flatMap((candidate): RemoteEntry[] => {
			if (candidate === current) return [updated];
			if (candidate.cleanupOnly) return [candidate];
			if (candidate.url === updated.url) {
				const differentHost = !!candidate.hostId && !!updated.hostId && candidate.hostId !== updated.hostId;
				const cleanup = differentHost ? toCleanupRemote(candidate) : undefined;
				return cleanup ? [cleanup] : [];
			}
			if (updated.hostId && candidate.hostId === updated.hostId) return [];
			return [candidate];
		});
		if (changes.lend?.movedTo && updated.hostId && !saved.devicesOff?.includes(updated.hostId)) {
			(saved.devicesOff ??= []).push(updated.hostId);
		}
		await writeRemotes(path, { ...saved, remotes });
		return updated;
	});
}

export async function removeRemote(path: string, url: string): Promise<void> {
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		const existing = saved.remotes;
		const entry = existing.find((candidate) => !candidate.cleanupOnly && candidate.url === url);
		if (!entry) return;
		saved.remotes = existing.filter((candidate) => candidate.cleanupOnly || candidate.url !== url);
		queueLendStop(saved, unseal(entry, currentCipher()));
		await writeRemotes(path, saved);
	});
}

export async function forgetRevoked(path: string, hostId: string, account: string): Promise<void> {
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		if (!saved.revoking?.length) return;
		saved.revoking = saved.revoking.filter((entry) => entry.hostId !== hostId || (entry.accountUserId ?? account) !== account);
		await writeRemotes(path, saved);
	});
}

export async function pendingDeviceStops(path: string): Promise<string[]> {
	return (await readStoredRemotes(path)).devicesOff ?? [];
}

export async function completeDeviceStops(path: string, completed: Set<string>): Promise<void> {
	return serializeMutation(async () => {
		const saved = await readStoredRemotes(path);
		saved.devicesOff = saved.devicesOff?.filter((id) => !completed.has(id));
		if (!saved.devicesOff?.length) delete saved.devicesOff;
		await writeRemotes(path, saved);
	});
}
