import AsyncStorage from "@react-native-async-storage/async-storage";
import type { DashboardSession } from "./api";
import { BOARD_MAX_BYTES, isRowList, utf8ByteLength } from "./boardSnapshot";
import type { HostedSession } from "./hostedRows";

// Each paired machine's closed sessions that open ones still stand under in the
// Fleet list. The saved board holds open sessions only, so without these a list
// opened while the machine is off would not know where its workers belong.

/** The parents used last are kept: a list needs a handful of them. */
export const CLOSED_PARENTS_LIMIT = 100;

export function closedParentsKey(hostId: string): string {
	return `ao.board.parents.v1.${hostId}`;
}

let queue: Promise<unknown> = Promise.resolve();
/** Runs after every step asked for before it: a write reads what is stored first, and two at once would lose one. */
function inTurn<T>(step: () => Promise<T>): Promise<T> {
	const result = queue.then(step);
	queue = result.catch(() => {});
	return result;
}

async function read(hostId: string): Promise<DashboardSession[]> {
	try {
		const rows: unknown = JSON.parse(await AsyncStorage.getItem(closedParentsKey(hostId)) ?? "[]");
		return isRowList(rows) ? rows as DashboardSession[] : [];
	} catch {
		return [];
	}
}

async function change(hostId: string, next: (stored: DashboardSession[]) => DashboardSession[]): Promise<void> {
	await inTurn(async () => {
		const stored = await read(hostId);
		const text = JSON.stringify(next(stored).slice(-CLOSED_PARENTS_LIMIT));
		if (text === JSON.stringify(stored) || utf8ByteLength(text) > BOARD_MAX_BYTES) return;
		await AsyncStorage.setItem(closedParentsKey(hostId), text);
	}).catch(() => {});
}

export function readClosedParents(hostId: string): Promise<DashboardSession[]> {
	return inTurn(() => read(hostId));
}

/** A goal is private text, so it is left out, as it is from the saved board. */
export function rememberClosedParents(hostId: string, sessions: readonly HostedSession[]): Promise<void> {
	const rows = sessions.map(({ goal: _goal, hostId: _hostId, hostName: _hostName, hostAppearance: _hostAppearance, ...row }) => row);
	const ids = new Set(rows.map(({ id }) => id));
	return change(hostId, (stored) => [...stored.filter(({ id }) => !ids.has(id)), ...rows]);
}

export function forgetClosedParent(hostId: string, sessionId: string): Promise<void> {
	return change(hostId, (stored) => stored.filter(({ id }) => id !== sessionId));
}

/** Forgets all of a machine's, once the machine is forgotten. Rejects if they are still on the phone. */
export function forgetClosedParents(hostId: string): Promise<void> {
	return inTurn(() => AsyncStorage.removeItem(closedParentsKey(hostId)));
}
