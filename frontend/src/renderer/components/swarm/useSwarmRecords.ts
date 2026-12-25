import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo } from "react";
import { AoError } from "../../../../../packages/shared/telemetry/ao-error";
import { useDecisionBoard } from "../../hooks/useDecisionInbox";
import { useCachedRemoteWorkspaces, useWorkspaceQuery } from "../../hooks/useWorkspaceQuery";
import { apiErrorCode } from "../../lib/api-client";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST, sessionUiKey, type HostId } from "../../lib/hosts";
import { sessionNeedsInput } from "../../lib/session-presentation";
import type { WorkspaceSession } from "../../types/workspace";
import { sessionCalls } from "../SessionOpenQuestions";
import {
	chatSwarm,
	isLiveSwarm,
	pendingSwarmQuestions,
	swarmPanelState,
	swarmWorkerRows,
	type Swarm,
} from "./swarm-record";
import { swarmKey, useSwarmStore } from "./swarm-request";

/** How often a swarm that can still change is read again. */
const SWARM_POLL_MS = 5_000;
/** And how often a chat with none, so a new goal or a retry shows. */
const SWARM_IDLE_POLL_MS = 30_000;
/** The most the service gives in one page. */
const SWARM_PAGE_SIZE = 200;
const NO_SWARMS: Swarm[] = [];

export const swarmPageKey = (hostId: HostId | undefined, sessionId: string) => ["swarm-session", hostId ?? LOCAL_HOST, sessionId] as const;

type SwarmFilter = { projectId: string; sessionId: string; state?: "active"; clientMessageId?: string };

/** Records newest first, to the list's end or the first page that is `enough`. Null without the route. */
async function readSwarmPages(hostId: HostId | undefined, filter: SwarmFilter, enough?: (page: Swarm[]) => boolean): Promise<Swarm[] | null> {
	const swarms: Swarm[] = [];
	let cursor: string | undefined;
	do {
		const { data, error, response } = await clientForSessionHost(hostId).GET("/api/v1/swarms", {
			params: { query: { ...filter, limit: SWARM_PAGE_SIZE, cursor } },
		});
		if (error || !data?.swarms) {
			if (response.status === 501 || apiErrorCode(error) === "ROUTE_NOT_FOUND") return null;
			throw new AoError("SWARMS_UNREADABLE", "swarms unreadable");
		}
		swarms.push(...data.swarms);
		cursor = enough?.(data.swarms) ? undefined : data.nextCursor;
	} while (cursor);
	return swarms;
}

/**
 * All of a chat's records, newest first, since each goal is drawn in the chat.
 * The first read takes the whole list. A later one takes what can have changed:
 * the active ones, the newest pages back to a record already read, and once more
 * each one that has left the active ones. Null without the route.
 */
async function readChatSwarms(hostId: HostId | undefined, projectId: string, sessionId: string, known: Swarm[]): Promise<Swarm[] | null> {
	const chat = { projectId, sessionId };
	const records = new Map(known.map((swarm) => [swarm.id, swarm]));
	const active = await readSwarmPages(hostId, { ...chat, state: "active" });
	const recent = active && (await readSwarmPages(hostId, chat, (page) => page.some((swarm) => records.has(swarm.id))));
	if (!active || !recent) return null;
	const listed = new Set([...active, ...recent].map((swarm) => swarm.id));
	const left = known.filter((swarm) => isLiveSwarm(swarm) && !listed.has(swarm.id));
	// Settled or gone: only what the read says now is kept.
	for (const swarm of left) records.delete(swarm.id);
	const readAgain = await Promise.all(left.map((swarm) => readSwarmPages(hostId, { ...chat, clientMessageId: swarm.clientMessageId })));
	for (const swarm of [...active, ...recent, ...readAgain.flatMap((found) => found ?? [])]) records.set(swarm.id, swarm);
	return [...records.values()].sort((a, b) => Date.parse(b.requestedAt) - Date.parse(a.requestedAt));
}

/**
 * A chat's swarms. `swarm` is the chat's own, undefined while unread and on a
 * service that does not keep the record; `shown` is the panel's, the one chosen
 * under a goal if any; `isPending` covers the first read.
 */
export function useChatSwarm({ hostId, projectId, sessionId, enabled }: { hostId?: HostId; projectId: string; sessionId: string; enabled: boolean }) {
	const sessionKey = sessionUiKey(sessionId, hostId);
	// A swarm just started here: read until its first worker shows.
	const awaited = useSwarmStore((state) => state.awaited[sessionKey]);
	// How many goals this chat has sent that the service has.
	const sent = useSwarmStore((state) => state.sent[swarmKey(hostId, projectId, sessionId)]?.length ?? 0);
	const queryClient = useQueryClient();
	const queryKey = ["swarms", hostId ?? LOCAL_HOST, projectId, sessionId];
	const query = useQuery({
		queryKey,
		enabled,
		retry: false,
		queryFn: () => readChatSwarms(hostId, projectId, sessionId, queryClient.getQueryData<Swarm[] | null>(queryKey) ?? []),
		refetchInterval: ({ state }) => {
			// The service keeps no swarm record. A read that failed is asked again.
			if (state.data === null) return false;
			const swarm = state.data && chatSwarm(state.data, sessionId);
			return awaited || (swarm && isLiveSwarm(swarm)) ? SWARM_POLL_MS : SWARM_IDLE_POLL_MS;
		},
	});
	const { refetch } = query;
	// The record is written with the goal, so it is there once the service has it.
	useEffect(() => {
		if (enabled && sent > 0) void refetch();
	}, [enabled, sent, refetch]);
	const swarm = useMemo(() => (query.data ? chatSwarm(query.data, sessionId) : undefined), [query.data, sessionId]);
	const chosen = useSwarmStore((state) => state.chosen[sessionKey]);
	const shown = query.data?.find((of) => of.id === chosen) ?? swarm;
	return { swarm, shown, swarms: query.data ?? NO_SWARMS, unrecorded: query.data === null, isPending: enabled && query.isPending, refetch };
}

/** The sessions of one computer, by id. */
export function useHostSessions(hostId: HostId | undefined): Map<string, WorkspaceSession> {
	const local = useWorkspaceQuery({ includeCloud: false, enabled: !hostId }).data;
	const remote = useCachedRemoteWorkspaces(hostId);
	const workspaces = hostId ? remote : local;
	return useMemo(
		() => new Map((workspaces ?? []).flatMap((workspace) => workspace.sessions.map((session) => [session.id, session] as const))),
		[workspaces],
	);
}

/** How a swarm stands, from its record and the sessions working on it. */
export function useSwarmStatus(swarm: Swarm, hostId?: HostId) {
	const sessions = useHostSessions(hostId);
	const workerIds = swarm.workers.filter((worker) => !worker.reused && worker.sessionId).map((worker) => worker.sessionId!);
	// A chat is read only while its session says something there waits, or its account ran out.
	const read = [swarm.recipientSessionId, ...workerIds].filter((id) => {
		const session = sessions.get(id);
		return session && !session.isTerminated && (sessionNeedsInput(session) || session.lastTurnFailure?.usageLimited);
	});
	const results = useQueries({
		queries: read.map((sessionId) => ({
			queryKey: swarmPageKey(hostId, sessionId),
			queryFn: async () => {
				const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/conversation", {
					params: { path: { sessionId }, query: { limit: 100 } },
				});
				if (error || !data) throw new AoError("SWARM_CONVERSATION_UNREADABLE", "conversation unreadable");
				return data;
			},
			refetchInterval: SWARM_POLL_MS,
			retry: false,
		})),
	});
	const pages = new Map(read.flatMap((id, index) => (results[index]?.data ? [[id, results[index]!.data!] as const] : [])));

	const paused = new Map<string, string>();
	for (const id of read) {
		const failure = sessions.get(id)?.lastTurnFailure;
		if (!failure?.usageLimited) continue;
		const resetsAt = pages.get(id)?.turns.find((turn) => turn.id === failure.turnId)?.usageLimit?.resetsAt;
		if (!resetsAt) paused.set(id, "");
		else if (Date.parse(resetsAt) > Date.now()) paused.set(id, resetsAt);
	}

	const questions = pendingSwarmQuestions(swarm, pages);
	const board = useDecisionBoard();
	const callers = workerIds.flatMap((id) => {
		const session = sessions.get(id);
		return session && sessionCalls(board, session, hostId ?? LOCAL_HOST).length > 0 ? [session] : [];
	});
	const asking = new Set([...questions.map((question) => question.sessionId), ...callers.map((caller) => caller.id)]);
	const rows = swarmWorkerRows(swarm, sessions, paused, asking);
	const state = swarmPanelState(swarm, { needsYou: questions.length > 0 || callers.length > 0, paused, rows });
	return { sessions, rows, state, questions, callers, paused };
}
