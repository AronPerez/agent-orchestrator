import { create } from "zustand";
import {
	remoteSessionsQueryKey,
	remoteWorkspaceQueryKey,
	workspaceQueryKey,
	workspaceQueryKeyForHost,
} from "../hooks/useWorkspaceQuery";
import { appI18n } from "../i18n";
import { useUiStore } from "../stores/ui-store";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import { clientForSessionHost } from "./host-clients";
import { sessionUiKey } from "./hosts";
import { queryClient } from "./query-client";

const UNDO_MS = 8_000;
const REQUEST_TIMEOUT_MS = 15_000;

type ManagedSession = Pick<WorkspaceSession, "id" | "hostId" | "managerSessionId">;
/** Null: whoever started it. */
type StoredManager = string | null;

export type ManagerChange = { sessionId: string; hostId?: string; managerSessionId?: string; undo?: boolean };

export const useManagerChange = create<{
	/** The last change this window made, Undo included, for a view that follows the session. */
	change?: ManagerChange;
	/** Sessions, by sessionUiKey, whose change is not settled. No other one is offered meanwhile. */
	changing: ReadonlySet<string>;
}>(() => ({ changing: new Set() }));

/**
 * Only a 4xx is a refusal. After anything else the change may be stored, or still on its way, so the
 * session itself is read: a list read can have begun before it. An old manager there proves nothing.
 */
async function send(session: ManagedSession, managerSessionId: StoredManager): Promise<{ stored: StoredManager; previous: StoredManager } | "refused" | "unknown"> {
	const params = { path: { sessionId: session.id } };
	try {
		const { data, response } = await clientForSessionHost(session.hostId).PUT("/api/v1/sessions/{sessionId}/manager", {
			params, body: { managerSessionId }, signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
		});
		if (data?.managerSessionId !== undefined) return { stored: data.managerSessionId, previous: data.previousManagerSessionId };
		if (response.status >= 400 && response.status < 500) return "refused";
	} catch {
		// No answer, or one that cannot be read.
	}
	try {
		const { data } = await clientForSessionHost(session.hostId).GET("/api/v1/sessions/{sessionId}", {
			params, signal: AbortSignal.timeout(REQUEST_TIMEOUT_MS),
		});
		if (data && (data.session.managerSessionId ?? null) === managerSessionId) return { stored: managerSessionId, previous: session.managerSessionId ?? null };
	} catch {
		// The session cannot be read either.
	}
	return "unknown";
}

/** Draws the answer in every list. A read that began before it is dropped, so only a later one can say otherwise. */
async function show({ id, hostId, managerSessionId }: ManagedSession, undo: boolean) {
	const lists = hostId ? remoteWorkspaceQueryKey(hostId) : workspaceQueryKey;
	const single = hostId ? remoteSessionsQueryKey(hostId) : ["session", id];
	await Promise.all([lists, single].map((queryKey) => queryClient.cancelQueries({ queryKey, exact: true })));
	const change = <Session extends { id: string }>(session: Session): Session => session.id === id ? { ...session, managerSessionId, reportsTo: undefined } : session;
	queryClient.setQueryData<WorkspaceSummary[]>(lists, (workspaces) =>
		workspaces?.map((workspace) => ({ ...workspace, sessions: workspace.sessions.map(change) })));
	queryClient.setQueryData<{ id: string } | { id: string }[]>(single, (current) => Array.isArray(current) ? current.map(change) : current && change(current));
	useManagerChange.setState({ change: { sessionId: id, hostId, managerSessionId, undo: undo || undefined } });
}

async function makeChange(session: ManagedSession, managerSessionId: StoredManager, name: string | undefined, isLatest: () => boolean) {
	const { showGlobalToast } = useUiStore.getState();
	const answer = await send(session, managerSessionId);
	if (typeof answer === "object") {
		const managed = { ...session, managerSessionId: answer.stored ?? undefined };
		await show(managed, name === undefined);
		if (name !== undefined && isLatest()) {
			const key = sessionUiKey(session.id, session.hostId);
			const undo = () => {
				if (pending.has(key) || !useUiStore.getState().globalToasts.some((toast) => toast.action?.run === undo)) return;
				void changeSessionManager(managed, { managerSessionId: answer.previous });
			};
			showGlobalToast(appI18n.t("fleet.movedTo", { name }), undefined, {
				durationMs: UNDO_MS,
				dedupeKey: `session-manager:${key}`,
				action: { label: appI18n.t("fleet.undo"), run: undo },
			});
		}
	} else showGlobalToast(appI18n.t(answer === "refused" ? "fleet.changeManagerFailed" : "fleet.changeManagerUnconfirmed"), undefined, "error");
	void queryClient.invalidateQueries({ queryKey: workspaceQueryKeyForHost(session.hostId) });
}

const pending = new Map<string, Promise<void>>();

/**
 * Gives a session to another manager, and says so with Undo when `name` is given. It belongs to
 * the window, not to the page it was asked on. Changes of one session go out one after the other.
 */
export function changeSessionManager(session: ManagedSession, { managerSessionId, name }: { managerSessionId: StoredManager; name?: string }): Promise<void> {
	const key = sessionUiKey(session.id, session.hostId);
	if (name !== undefined) {
		const { globalToasts, dismissGlobalToast } = useUiStore.getState();
		const previous = globalToasts.find((toast) => toast.dedupeKey === `session-manager:${key}`);
		if (previous) dismissGlobalToast(previous.nonce);
	}
	const change: Promise<void> = (pending.get(key) ?? Promise.resolve()).then(() => makeChange(session, managerSessionId, name, () => pending.get(key) === change));
	const settle = () => useManagerChange.setState({ changing: new Set(pending.keys()) });
	pending.set(key, change);
	settle();
	return change.finally(() => {
		if (pending.get(key) !== change) return;
		pending.delete(key);
		settle();
	});
}
