import { useQueries, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo } from "react";
import { AoError } from "../../../../../packages/shared/telemetry/ao-error";
import type { components } from "../../../api/schema";
import { useDecisionBoard } from "../../hooks/useDecisionInbox";
import { useCachedRemoteWorkspaces, useWorkspaceQuery } from "../../hooks/useWorkspaceQuery";
import { apiErrorCode } from "../../lib/api-client";
import type { DecisionCall } from "../../lib/decision-inbox";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST, sessionUiKey, type HostId } from "../../lib/hosts";
import { sessionNeedsInput } from "../../lib/session-presentation";
import type { WorkspaceSession } from "../../types/workspace";
import { sessionCalls } from "../SessionOpenQuestions";
import {
	chatSwarm,
	historyOf,
	isLiveSwarm,
	joinHistory,
	pendingSwarmQuestions,
	swarmPanelState,
	swarmWorkerRows,
	unreadAttempt,
	unreadTurns,
	type Swarm,
	type TurnHistory,
} from "./swarm-record";
import { CHECK_MAX_PAGES, CHECK_PAGE_SIZE, swarmKey, useSwarmStore } from "./swarm-request";

/** How often a swarm that can still change is read again. */
export const SWARM_POLL_MS = 5_000;
/** And how often a chat with none, so a new goal or a retry shows. */
const SWARM_IDLE_POLL_MS = 30_000;
/** The most the service gives in one page. */
const SWARM_PAGE_SIZE = 200;
const NO_SWARMS: Swarm[] = [];

export const swarmPageKey = (hostId: HostId | undefined, sessionId: string) => ["swarm-session", hostId ?? LOCAL_HOST, sessionId] as const;

type SwarmFilter = { projectId: string; sessionId: string; state?: "active" | "failed" | "stopped"; clientMessageId?: string };

/**
 * Records newest first, to the list's end or the first page that is `enough`.
 * A page that fails throws, so a part read is never kept as the whole.
 * Null without the route.
 */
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
		// A cursor that does not advance would be asked for ever.
		cursor = enough?.(data.swarms) || data.nextCursor === cursor ? undefined : data.nextCursor;
	} while (cursor);
	return swarms;
}

/** A done record stays done. Any other may change: a failed or stopped goal can be retried. */
const canChange = (swarm: Swarm) => swarm.state !== "done" || isLiveSwarm(swarm);

/**
 * All of a chat's records, newest first, since each goal is drawn in the chat.
 * The first read takes the whole list. A later one takes what can have changed:
 * the active ones, the newest pages back to a record already read, and any other
 * that can change and is in neither. Null without the route.
 */
async function readChatSwarms(hostId: HostId | undefined, projectId: string, sessionId: string, known: Swarm[]): Promise<Swarm[] | null> {
	const chat = { projectId, sessionId };
	const records = new Map(known.map((swarm) => [swarm.id, swarm]));
	const active = await readSwarmPages(hostId, { ...chat, state: "active" });
	const recent = active && (await readSwarmPages(hostId, chat, (page) => page.some((swarm) => records.has(swarm.id))));
	if (!active || !recent) return null;
	const latest = new Map([...active, ...recent].map((swarm) => [swarm.id, swarm]));
	const add = (found: Swarm[] | null) => found?.forEach((swarm) => latest.set(swarm.id, swarm));
	const unseen = () => known.filter((swarm) => canChange(swarm) && !latest.has(swarm.id));
	// A retry can reopen a failed or stopped one and end it again between two reads.
	// Those still as they were come in two lists, however many they are.
	if (unseen().some((swarm) => swarm.state === "failed" || swarm.state === "stopped")) {
		for (const state of ["failed", "stopped"] as const) add(await readSwarmPages(hostId, { ...chat, state }));
	}
	// The ones in no list have changed or are gone: only what a read of each says now is kept.
	const missing = unseen();
	for (const swarm of missing) records.delete(swarm.id);
	const single = await Promise.all(missing.map((swarm) => readSwarmPages(hostId, { ...chat, clientMessageId: swarm.clientMessageId })));
	single.forEach(add);
	for (const swarm of latest.values()) records.set(swarm.id, swarm);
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

type ConversationPage = components["schemas"]["ConversationSnapshotResponse"];
export type SwarmOnHost = { swarm: Swarm; hostId?: HostId };
type Sessions = Map<string, WorkspaceSession>;

const workerIdsOf = (swarm: Swarm) => swarm.workers.filter((worker) => !worker.reused && worker.sessionId).map((worker) => worker.sessionId!);

const wholeSecond = (at: string) => Math.floor(Date.parse(at) / 1000);

/**
 * The turns of each goal's session that took its workers' reports. Read only
 * while that session waits for someone: its agent may have asked in one.
 */
function useReportTurns(entries: readonly SwarmOnHost[], sessionsOf: (hostId: HostId | undefined) => Sessions) {
	const asking = new Map<string, { hostId?: HostId; projectId: string; workerIds: Set<string> }>();
	for (const { swarm, hostId } of entries) {
		const session = sessionsOf(hostId).get(swarm.recipientSessionId);
		const workerIds = workerIdsOf(swarm);
		if (!session || session.isTerminated || !sessionNeedsInput(session) || workerIds.length === 0) continue;
		const key = sessionUiKey(session.id, hostId);
		const others = asking.get(key)?.workerIds ?? [];
		asking.set(key, { hostId, projectId: swarm.projectId, workerIds: new Set([...others, ...workerIds]) });
	}
	const results = useQueries({
		queries: [...asking].map(([key, { hostId, projectId, workerIds }]) => {
			const sessionId = [...workerIds].sort();
			return {
				queryKey: ["swarm-reports", key, sessionId],
				queryFn: async () => {
					const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/reports", { params: { query: { projectId, sessionId } } });
					if (error || !data) throw new AoError("SWARM_REPORTS_UNREADABLE", "reports unreadable");
					return data.recordsDeliveredTurn ? data.reports.filter((report) => report.deliveryState === "acknowledged") : [];
				},
				refetchInterval: SWARM_POLL_MS,
				retry: false,
			};
		}),
	});
	const reports = new Map([...asking.keys()].map((key, index) => [key, results[index]?.data ?? []] as const));
	return (swarm: Swarm, hostId: HostId | undefined): string[] => {
		const workerIds = workerIdsOf(swarm);
		// What a worker reports after the swarm ended is about other work. Whole seconds, as task status compares them.
		const ended = swarm.endedAt ? wholeSecond(swarm.endedAt) : Infinity;
		return (reports.get(sessionUiKey(swarm.recipientSessionId, hostId)) ?? []).flatMap(({ sessionId, deliveredTurnId, createdAt }) =>
			deliveredTurnId && workerIds.includes(sessionId) && wholeSecond(createdAt) <= ended ? [deliveredTurnId] : []);
	};
}

/** Reads a goal's chat back from `page` until the messages of `turnId`, and of those it is a retry of, are found. */
async function readBack(hostId: HostId | undefined, sessionId: string, page: ConversationPage, turnId: string): Promise<TurnHistory> {
	let found: TurnHistory = { turns: [], messages: [] };
	let beforeSequence = page.oldestSequence;
	for (let read = 0; read < CHECK_MAX_PAGES && beforeSequence !== undefined && unreadAttempt(found, turnId); read++) {
		const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/sessions/{sessionId}/conversation", {
			params: { path: { sessionId }, query: { limit: CHECK_PAGE_SIZE, beforeSequence, outputLimit: 64 } },
		});
		if (error || !data) throw new AoError("SWARM_CONVERSATION_UNREADABLE", "conversation unreadable");
		found = joinHistory(found, data);
		const older: number | undefined = data.oldestSequence;
		// Also stops a chat that would hand out the same page again.
		beforeSequence = data.hasMoreBefore && older !== undefined && older < beforeSequence ? older : undefined;
	}
	return historyOf(found, turnId);
}

/**
 * What older pages say about the turns `asked`. Each is looked up once, found or
 * not, since what was sent does not change; only a read that failed is tried again.
 */
function useOlderHistory(asked: Map<string, { hostId?: HostId; sessionId: string; page: ConversationPage; turnId: string }>) {
	const list = [...asked.values()];
	const results = useQueries({
		queries: list.map(({ hostId, sessionId, page, turnId }) => ({
			queryKey: ["swarm-older-turn", hostId ?? LOCAL_HOST, sessionId, turnId],
			queryFn: () => readBack(hostId, sessionId, page, turnId),
			staleTime: Infinity,
			refetchInterval: ({ state }: { state: { status: string } }) => (state.status === "error" ? SWARM_POLL_MS : false),
			retry: false,
		})),
	});
	return (hostId: HostId | undefined, sessionId: string, page: ConversationPage) =>
		list.reduce((joined, of, index) => {
			const older = of.sessionId === sessionId && of.hostId === hostId ? results[index]?.data : undefined;
			return older ? joinHistory(joined, older) : joined;
		}, page);
}

/**
 * How several swarms stand, from their records and the sessions working on them.
 * `sessionsOf` holds each computer's sessions by id.
 */
export function useSwarmStatuses(entries: readonly SwarmOnHost[], sessionsOf: (hostId: HostId | undefined) => Sessions) {
	// A chat is read only while its session says something there waits, or its account ran out.
	const reads = new Map<string, { hostId?: HostId; sessionId: string }>();
	const wanted = entries.map(({ swarm, hostId }) => {
		const sessions = sessionsOf(hostId);
		return [swarm.recipientSessionId, ...workerIdsOf(swarm)].filter((id) => {
			const session = sessions.get(id);
			const due = session && !session.isTerminated && (sessionNeedsInput(session) || session.lastTurnFailure?.usageLimited);
			if (due) reads.set(sessionUiKey(id, hostId), { hostId, sessionId: id });
			return due;
		});
	});
	const list = [...reads.values()];
	const results = useQueries({
		queries: list.map(({ hostId, sessionId }) => ({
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
	const read = new Map(list.flatMap(({ hostId, sessionId }, index) => (results[index]?.data ? [[sessionUiKey(sessionId, hostId), results[index]!.data!] as const] : [])));
	const reportTurnsOf = useReportTurns(entries, sessionsOf);
	const unread = new Map(entries.flatMap(({ swarm, hostId }) => {
		const sessionId = swarm.recipientSessionId;
		const key = sessionUiKey(sessionId, hostId);
		const page = read.get(key);
		return page ? unreadTurns(swarm, page, reportTurnsOf(swarm, hostId)).map((turnId) => [`${key} ${turnId}`, { hostId, sessionId, page, turnId }] as const) : [];
	}));
	const withOlder = useOlderHistory(unread);
	const board = useDecisionBoard();
	return entries.map(({ swarm, hostId }, at) => {
		const pages = new Map(wanted[at]!.flatMap((id) => {
			const page = read.get(sessionUiKey(id, hostId));
			return page ? [[id, id === swarm.recipientSessionId ? withOlder(hostId, id, page) : page] as const] : [];
		}));
		return swarmStatus(swarm, hostId, sessionsOf(hostId), wanted[at]!, pages, reportTurnsOf(swarm, hostId), board);
	});
}

function swarmStatus(swarm: Swarm, hostId: HostId | undefined, sessions: Sessions, read: string[], pages: Map<string, ConversationPage>, reportTurnIds: string[], board: ReturnType<typeof useDecisionBoard>) {
	const paused = new Map<string, string>();
	for (const id of read) {
		const failure = sessions.get(id)?.lastTurnFailure;
		if (!failure?.usageLimited) continue;
		const resetsAt = pages.get(id)?.turns.find((turn) => turn.id === failure.turnId)?.usageLimit?.resetsAt;
		if (!resetsAt) paused.set(id, "");
		else if (Date.parse(resetsAt) > Date.now()) paused.set(id, resetsAt);
	}

	const questions = pendingSwarmQuestions(swarm, pages, reportTurnIds);
	const calls: DecisionCall[] = [];
	const callers = workerIdsOf(swarm).flatMap((id) => {
		const session = sessions.get(id);
		const waiting = session ? sessionCalls(board, session, hostId ?? LOCAL_HOST) : [];
		calls.push(...waiting);
		return waiting.length > 0 ? [session!] : [];
	});
	const asking = new Set([...questions.map((question) => question.sessionId), ...callers.map((caller) => caller.id)]);
	const rows = swarmWorkerRows(swarm, sessions, paused, asking);
	const state = swarmPanelState(swarm, { needsYou: questions.length > 0 || callers.length > 0, paused, rows });
	return { sessions, rows, state, questions, calls, callers, paused };
}

/** How a swarm stands, from its record and the sessions working on it. */
export function useSwarmStatus(swarm: Swarm, hostId?: HostId) {
	const sessions = useHostSessions(hostId);
	return useSwarmStatuses([{ swarm, hostId }], () => sessions)[0]!;
}
