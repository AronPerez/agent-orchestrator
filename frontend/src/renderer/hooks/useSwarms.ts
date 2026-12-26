import { useQueries, useQuery, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useState } from "react";
import { AoError } from "../../../../packages/shared/telemetry/ao-error";
import { isLiveSwarm, recordedGoal, type Swarm } from "../components/swarm/swarm-record";
import { apiErrorCode } from "../lib/api-client";
import { clientForSessionHost } from "../lib/host-clients";
import { LOCAL_HOST, sessionUiKey, type HostId } from "../lib/hosts";
import { useShellMaybe } from "../lib/shell-context";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import { useConnectedHosts } from "./useHostConnection";
import { useRemoteWorkspaces, useWorkspaceQuery } from "./useWorkspaceQuery";

// Recorded swarms of every computer: this one and each saved machine. An offline
// machine keeps what was last read from it; one whose service is too old for
// these reads is left out.

export type SwarmEntry = { swarm: Swarm; hostId?: HostId; offline: boolean };
export type SwarmFilter = "all" | "active" | "done" | "stopped" | "failed";

export const swarmEntryKey = (swarmId: string, hostId?: HostId) => sessionUiKey(swarmId, hostId);

const KEEP_MS = 60 * 60_000;
const SEARCH_DELAY_MS = 200;
/** How many ended swarms of one computer are read before "Show all". */
const FIRST_PAGE = 50;
/** The most the service gives in one page. */
const PAGE_SIZE = 200;
const LIVE_POLL_MS = 5_000;
const IDLE_POLL_MS = 30_000;

/** Null where the service keeps no swarm list. */
type HostSwarms = { swarms: Swarm[]; total: number } | null;
type ReadState = "open" | "active" | "done" | "stopped" | "failed";

const listKey = (hostId: HostId | undefined, state: "all" | ReadState, q: string, everything: boolean) =>
	["swarm-list", hostId ?? LOCAL_HOST, state, q, everything] as const;

async function readHostSwarms(hostId: HostId | undefined, filter: { state?: ReadState; q?: string }, everything: boolean): Promise<HostSwarms> {
	const swarms: Swarm[] = [];
	let total = 0;
	let cursor: string | undefined;
	do {
		const { data, error, response } = await clientForSessionHost(hostId).GET("/api/v1/swarms", {
			params: { query: { ...filter, limit: everything ? PAGE_SIZE : FIRST_PAGE, cursor } },
		});
		if (error || !data?.swarms) {
			if (response.status === 501 || apiErrorCode(error) === "ROUTE_NOT_FOUND") return null;
			throw new AoError("SWARMS_UNREADABLE", "swarms unreadable");
		}
		// A service with the record but not the list options answers without a count.
		if (data.total === undefined) return null;
		swarms.push(...data.swarms);
		total = data.total;
		// A cursor that does not advance would be asked for ever.
		cursor = !everything || data.nextCursor === cursor ? undefined : data.nextCursor;
	} while (cursor);
	return { swarms, total };
}

/** This computer, then each saved machine, with whether it answers now. */
function useSwarmHosts(): { hostId?: HostId; connected: boolean }[] {
	const connected = useConnectedHosts();
	const saved = useShellMaybe()?.remoteHosts;
	return useMemo(() => {
		const remote = new Set([...connected, ...(saved ?? []).map((host) => host.hostId)]);
		return [{ connected: true }, ...[...remote].map((hostId) => ({ hostId, connected: connected.includes(hostId) }))];
	}, [connected, saved]);
}

function useSettled(value: string): string {
	const [settled, setSettled] = useState(value);
	useEffect(() => {
		// Clearing the box shows the whole list at once.
		const timer = setTimeout(() => setSettled(value), value ? SEARCH_DELAY_MS : 0);
		return () => clearTimeout(timer);
	}, [value]);
	return settled;
}

/** Every swarm read from one computer, each as it was last read. */
function lastRead(queryClient: QueryClient, hostId: HostId | undefined): Swarm[] {
	const reads = queryClient.getQueryCache().findAll({ queryKey: ["swarm-list", hostId ?? LOCAL_HOST] });
	const swarms = new Map<string, Swarm>();
	for (const read of reads.sort((a, b) => a.state.dataUpdatedAt - b.state.dataUpdatedAt)) {
		for (const swarm of (read.state.data as HostSwarms | undefined)?.swarms ?? []) swarms.set(swarm.id, swarm);
	}
	return [...swarms.values()];
}

/** The find box's text, looked for where the service looks for it. */
function mentions(swarm: Swarm, project: string, q: string): boolean {
	const workers = swarm.workers.flatMap((worker) => [worker.name, ...(worker.files ?? []), ...(worker.pullRequests ?? []).map((pull) => pull.title)]);
	return [swarm.goal, swarm.result, project, ...workers].some((text) => text?.toLowerCase().includes(q.toLowerCase()));
}

const newestFirst = (a: SwarmEntry, b: SwarmEntry) => Date.parse(b.swarm.requestedAt) - Date.parse(a.swarm.requestedAt);

export type SwarmList = {
	/** Swarms still open, newest first; empty under an ended filter. */
	open: SwarmEntry[];
	/** Ended swarms read so far, newest first. */
	ended: SwarmEntry[];
	/** How many ended ones match, read or not. */
	endedTotal: number;
	isPending: boolean;
	/** These rows answer an earlier filter or search; the new ones are on their way. */
	stale: boolean;
	/** Nothing could be read at all. */
	failed: boolean;
	retry: () => void;
};

export function useSwarmList({
	filter,
	search,
	everything,
	projectName,
	enabled = true,
}: {
	filter: SwarmFilter;
	search: string;
	everything: boolean;
	projectName: (swarm: Swarm, hostId: HostId | undefined) => string;
	/** False reads nothing, for a surface that is not showing. */
	enabled?: boolean;
}): SwarmList {
	const queryClient = useQueryClient();
	const q = useSettled(search.trim());
	const hosts = useSwarmHosts();
	const wantsOpen = filter === "all" || filter === "active";
	const wantsEnded = filter !== "active";
	const readState = filter === "done" || filter === "stopped" || filter === "failed" ? filter : undefined;
	const options = (state: "all" | ReadState, all: boolean, host: { hostId?: HostId; connected: boolean }, wanted: boolean) => ({
		queryKey: listKey(host.hostId, state, q, all),
		queryFn: () => readHostSwarms(host.hostId, { state: state === "all" ? undefined : state, q: q || undefined }, all),
		enabled: enabled && wanted && host.connected,
		retry: false,
		gcTime: KEEP_MS,
		refetchInterval: ({ state: { data } }: { state: { data?: HostSwarms } }) =>
			data === null ? (false as const) : data?.swarms.some(isLiveSwarm) ? LIVE_POLL_MS : IDLE_POLL_MS,
	});
	const open = useQueries({ queries: hosts.map((host) => options("open", true, host, wantsOpen)) });
	const listed = useQueries({ queries: hosts.map((host) => options(readState ?? "all", everything, host, wantsEnded)) });

	const queries = [...(wantsOpen ? open : []), ...(wantsEnded ? listed : [])];
	const isPending = q !== search.trim() || queries.some((query) => query.isLoading);
	const failed = !isPending && queries.some((query) => query.isError) && !queries.some((query) => query.data);

	// A computer that does not answer cannot be asked for a new filter or
	// search, so what it last sent is filtered here.
	const answers = (results: typeof open, index: number) => hosts[index]!.connected && !(results[index]?.isError && !results[index]?.data);
	const kept = hosts.map(({ hostId }, index) =>
		answers(open, index) && answers(listed, index)
			? []
			: lastRead(queryClient, hostId).filter((swarm) => (!readState || swarm.state === readState) && (!q || mentions(swarm, projectName(swarm, hostId), q))),
	);

	// The query results are new objects on every render; this says when they changed.
	const stamp = [
		...[...open, ...listed].map((query) => `${query.dataUpdatedAt}:${query.isError}`),
		...kept.map((swarms) => swarms.map((swarm) => swarm.id).join()),
	].join();
	const next = useMemo(() => {
		const rowsOf = (results: typeof open, index: number) => (answers(results, index) ? (results[index]?.data?.swarms ?? []) : kept[index]!);
		const entries = (results: typeof open, keep: (swarm: Swarm) => boolean) =>
			hosts
				.flatMap((host, index) => {
					const offline = !host.connected || Boolean(results[index]?.isError);
					return rowsOf(results, index)
						.filter(keep)
						.map((swarm) => ({ swarm, hostId: host.hostId, offline }));
				})
				.sort(newestFirst);
		const openEntries = wantsOpen ? entries(open, (swarm) => swarm.state === "open") : [];
		const ended = wantsEnded ? entries(listed, (swarm) => swarm.state !== "open") : [];
		// A computer that cannot be asked gives no count; its own rows are the count.
		const total = wantsEnded
			? listed.reduce((sum, query, index) => sum + (answers(listed, index) ? (query.data?.total ?? 0) : rowsOf(listed, index).length), 0)
			: 0;
		// The unfiltered count includes the open ones.
		const openListed = filter === "all" ? openEntries.length : 0;
		return { open: openEntries, ended, endedTotal: Math.max(ended.length, total - openListed) };
		// eslint-disable-next-line react-hooks/exhaustive-deps -- `stamp` stands for the query results.
	}, [hosts, filter, q, everything, stamp]);

	// While a new search, filter or page is being read, the last list stays.
	const [shown, setShown] = useState(next);
	if (!isPending && shown !== next) setShown(next);

	const stale = isPending && shown.open.length + shown.ended.length > 0;
	return {
		...(stale ? shown : next),
		stale,
		isPending,
		failed,
		retry: () => queries.forEach((query) => void query.refetch()),
	};
}

/** One recorded swarm; `entry` is null when the computer has no such record. */
export function useSwarmRecord(swarmId: string, hostId: HostId | undefined) {
	const connected = useConnectedHosts();
	const offline = Boolean(hostId) && !connected.includes(hostId!);
	const queryClient = useQueryClient();
	const query = useQuery({
		queryKey: ["swarm-record", hostId ?? LOCAL_HOST, swarmId],
		enabled: !offline,
		retry: false,
		gcTime: KEEP_MS,
		queryFn: async (): Promise<Swarm | null> => {
			const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/swarms/{swarmId}", { params: { path: { swarmId } } });
			if (data?.swarm) return data.swarm;
			if (apiErrorCode(error) === "SWARM_NOT_FOUND" || apiErrorCode(error) === "ROUTE_NOT_FOUND") return null;
			throw new AoError("SWARMS_UNREADABLE", "swarm unreadable");
		},
		// Opened from the list, it shows at once, and stays readable if the computer goes away.
		placeholderData: () =>
			queryClient
				.getQueriesData<HostSwarms>({ queryKey: ["swarm-list", hostId ?? LOCAL_HOST] })
				.flatMap(([, data]) => data?.swarms ?? [])
				.find((swarm) => swarm.id === swarmId),
		refetchInterval: ({ state: { data } }) => (data === null ? false : data && isLiveSwarm(data) ? LIVE_POLL_MS : IDLE_POLL_MS),
	});
	const swarm = query.data;
	const entry: SwarmEntry | null | undefined = swarm ? { swarm, hostId, offline: offline || query.isError } : swarm;
	return {
		entry,
		isPending: !offline && query.isPending,
		// An offline computer with nothing kept has nothing to say either.
		failed: !swarm && swarm !== null && (query.isError || offline),
		retry: () => void query.refetch(),
	};
}

const goalKey = (goal: string) => recordedGoal(goal).text.trim().toLowerCase().replace(/\s+/g, " ");

/**
 * Finds the swarms still running in a project with the same goal: not ended, or
 * with a worker still working. `find` looks in the last read, `findNow` reads
 * again and gives the newest. Reads nothing until it is wanted.
 */
export function useRunningRepeats(hostId: HostId | undefined, wanted: boolean) {
	const running = useQuery({
		queryKey: listKey(hostId, "active", "", true),
		queryFn: () => readHostSwarms(hostId, { state: "active" }, true),
		enabled: wanted,
		retry: false,
		gcTime: KEEP_MS,
		refetchInterval: IDLE_POLL_MS,
	});
	const matches = (read: HostSwarms | undefined, projectId: string, goal: string) => {
		const key = goalKey(goal);
		return read?.swarms.filter((other) => isLiveSwarm(other) && other.projectId === projectId && goalKey(other.goal) === key) ?? [];
	};
	return {
		find: (projectId: string, goal: string) => (wanted ? matches(running.data, projectId, goal) : []),
		findNow: async (projectId: string, goal: string): Promise<Swarm | undefined> => matches((await running.refetch()).data, projectId, goal)[0],
	};
}

/**
 * For an ended swarm, one still running with the same goal in the same project:
 * another one first, else itself while a worker of its own still works.
 */
export function useActiveRepeat({ swarm, hostId, offline }: SwarmEntry): Swarm | undefined {
	const running = useRunningRepeats(hostId, !offline && swarm.state !== "open").find(swarm.projectId, swarm.goal);
	return running.find((other) => other.id !== swarm.id) ?? running[0];
}

/** Each computer's sessions and project names, for what a record only names by id. */
export function useSwarmSessions() {
	const local = useWorkspaceQuery({ includeCloud: false }).data;
	const saved = useShellMaybe()?.remoteHosts;
	const savedIds = useMemo(() => saved?.map((host) => host.hostId), [saved]);
	const remote = useRemoteWorkspaces({ cachedHostIds: savedIds }).data;
	return useMemo(() => {
		const sessions = new Map<string, Map<string, WorkspaceSession>>();
		const projects = new Map<string, string>();
		const add = (workspaces: readonly WorkspaceSummary[]) => {
			for (const workspace of workspaces) {
				projects.set(sessionUiKey(workspace.id, workspace.hostId), workspace.name);
				const host = workspace.hostId ?? LOCAL_HOST;
				const known = sessions.get(host) ?? new Map<string, WorkspaceSession>();
				for (const session of workspace.sessions) known.set(session.id, session);
				sessions.set(host, known);
			}
		};
		add(local ?? []);
		add(remote);
		const none = new Map<string, WorkspaceSession>();
		return {
			sessionsOf: (hostId: HostId | undefined) => sessions.get(hostId ?? LOCAL_HOST) ?? none,
			/** A removed project has only its id left. */
			projectName: (swarm: Swarm, hostId: HostId | undefined) => projects.get(sessionUiKey(swarm.projectId, hostId)) ?? swarm.projectId,
			hasProject: (swarm: Swarm, hostId: HostId | undefined) => projects.has(sessionUiKey(swarm.projectId, hostId)),
		};
	}, [local, remote]);
}
