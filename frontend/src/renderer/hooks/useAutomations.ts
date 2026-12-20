import { apiErrorException } from "../lib/api-error-exception";
import { useEffect, useState } from "react";
import { keepPreviousData, useMutation, useQueries, useQuery, useQueryClient, type MutateOptions, type QueryClient, type UseMutationResult, type QueryKey } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { clientForSessionHost } from "../lib/host-clients";
import { isLocal, LOCAL_HOST, type HostId } from "../lib/hosts";
import {
	AutomationChangedError,
	automationErrorCode,
	classifyAutomationError,
	type AutomationRequestError,
} from "../lib/automation-host-error";
import { classifyHostError, type HostErrorKind } from "../lib/host-error";
import { AUTOMATION_UPDATE_MUTATION_KEY } from "../lib/remote-chat-cache";
import { STANDALONE_WORKSPACE_ID } from "../types/workspace";
import { useConnectedHosts } from "./useHostConnection";
import { recheckRemoteHost } from "./useWorkspaceQuery";

export type Automation = components["schemas"]["AutomationResponse"];
export type AutomationRun = components["schemas"]["AutomationRunResponse"];
export type CreateAutomationInput = components["schemas"]["CreateAutomationRequest"];
export type UpdateAutomationInput = components["schemas"]["UpdateAutomationRequest"];
export type SchedulePreview = components["schemas"]["SchedulePreviewResponse"];

/**
 * Every hook below takes the host that owns the automations. Left out (or
 * "local"), it is this computer's daemon, as before. An automation is owned,
 * scheduled and run by exactly one daemon, so a request never names two hosts
 * and a bare automation id is never looked up across hosts.
 */
type AutomationHost = HostId | undefined;

const remoteHost = (hostId: AutomationHost): HostId | undefined => (hostId && !isLocal(hostId) ? hostId : undefined);

export const automationsQueryKey = ["automations"] as const;
export const remoteAutomationsQueryKey = (hostId: HostId) => ["remote-automations", hostId] as const;
export const automationsQueryKeyForHost = (hostId?: AutomationHost) => {
	const remote = remoteHost(hostId);
	return remote ? remoteAutomationsQueryKey(remote) : automationsQueryKey;
};
export const automationRunsQueryKey = (id: string | null, hostId?: AutomationHost) => [...automationsQueryKeyForHost(hostId), id, "runs"] as const;

// How long a host that answered "no such route" to Run now is treated as lacking
// it. The host may be updated while the app stays open.
const UNSUPPORTED_MEMORY_MS = 10 * 60_000;
const runCapabilityKey = (hostId: HostId) => ["automation-capability", hostId, "run"] as const;

/**
 * The daemon gives a Scratchpad automation no project. The app names it by the
 * Scratchpad's workspace id instead, so pickers and filters never hold an empty
 * value; this turns that id back into the daemon's.
 */
export function daemonProjectId(projectId: string): string {
	return projectId === STANDALONE_WORKSPACE_ID ? "" : projectId;
}

function fromDaemon(automation: Automation): Automation {
	return automation.projectId ? automation : { ...automation, projectId: STANDALONE_WORKSPACE_ID };
}

/**
 * A failure of a request to `hostId`'s daemon. A request that never got an
 * answer, or one a gateway or credential refused, asks the app to check that
 * host again, as its project and session reads do.
 */
function requestFailure(hostId: AutomationHost, error: unknown, response?: Response): AutomationRequestError {
	const remote = remoteHost(hostId);
	if (remote) recheckRemoteHost(remote, response?.status);
	return Object.assign(apiErrorException(error), { code: automationErrorCode(error), status: response?.status, hostId: remote });
}

/** A request that rejected without an answer (the host is unreachable). */
function networkFailure(hostId: AutomationHost, cause: unknown): never {
	const remote = remoteHost(hostId);
	if (remote) recheckRemoteHost(remote);
	throw cause;
}

async function fetchAutomationPage(hostId: AutomationHost, cursor?: string) {
	const { data, error, response } = await clientForSessionHost(hostId)
		.GET("/api/v1/automations", { params: { query: { limit: 100, cursor } } })
		.catch((cause: unknown) => networkFailure(hostId, cause));
	if (error) throw requestFailure(hostId, error, response);
	return data;
}

async function fetchAutomations(hostId: AutomationHost): Promise<Automation[]> {
	const automations: Automation[] = [];
	let cursor: string | undefined;
	do {
		const page = await fetchAutomationPage(hostId, cursor);
		automations.push(...(page?.automations ?? []).map(fromDaemon));
		cursor = page?.nextCursor;
	} while (cursor);
	return automations;
}

async function fetchAutomation(hostId: AutomationHost, id: string): Promise<Automation> {
	const { data, error, response } = await clientForSessionHost(hostId)
		.GET("/api/v1/automations/{automationId}", { params: { path: { automationId: id } } })
		.catch((cause: unknown) => networkFailure(hostId, cause));
	if (error) throw requestFailure(hostId, error, response);
	if (!data) throw new Error("Automation response was empty");
	return fromDaemon(data.automation);
}

/** One host's list. Shared so every observer of the key carries the same options. */
function automationsQueryOptions(hostId: AutomationHost, connected = true) {
	const remote = remoteHost(hostId);
	return {
		queryKey: automationsQueryKeyForHost(hostId),
		queryFn: () => fetchAutomations(hostId),
		refetchInterval: (query: { state: { data?: Automation[] } }) =>
			query.state.data?.some(
				(a) => a.activeRun !== undefined || a.latestRun?.status === "pending" || a.latestRun?.status === "spawning" || a.latestRun?.status === "running",
			) ? 15_000 : 60_000,
		// A host's last list is kept for the whole session (it is small, and dropped with the host
		// by forgetRemoteHost), so reopening the page while the host is away still shows it.
		...(remote ? { retry: 1, enabled: connected, gcTime: Number.POSITIVE_INFINITY } : {}),
	};
}

export function useAutomations(hostId?: HostId) {
	const connected = useConnectedHosts();
	const remote = remoteHost(hostId);
	// A host that is not connected is not asked; whatever was read from it stays.
	return useQuery(automationsQueryOptions(hostId, !remote || connected.includes(remote)));
}

export type HostAutomations = {
	hostId: HostId;
	/** The last list read from the host, kept (and marked `stale`) while it cannot be read now. */
	automations: Automation[];
	status: "loading" | "ready" | "error";
	/** Why the latest read failed; absent once a read succeeds. */
	error?: Error;
	errorKind?: HostErrorKind;
	/** The host is not connected or its latest read failed, so `automations` may be out of date. */
	stale: boolean;
	/** When `automations` was read, in epoch milliseconds; 0 before the first read. */
	updatedAt: number;
};

/**
 * Every host's automations in one pass: this computer's, then each connected
 * host's. One host failing never empties another's list. `cachedHostIds` are
 * saved hosts that are not connected now: their last list (still in memory)
 * shows, marked stale, and nothing is requested from them.
 */
export function useAllAutomations(options: { cachedHostIds?: HostId[] } = {}): { hosts: HostAutomations[]; isLoading: boolean } {
	const connected = useConnectedHosts();
	const cached = options.cachedHostIds;
	const hostIds = [LOCAL_HOST, ...new Set([...connected, ...(cached ?? [])].filter((hostId) => !isLocal(hostId)))];
	// This computer's daemon is always asked; a saved host only while connected.
	const isReadable = (hostId: HostId) => isLocal(hostId) || connected.includes(hostId);
	const queries = useQueries({ queries: hostIds.map((hostId) => automationsQueryOptions(hostId, isReadable(hostId))) });
	const hosts = hostIds.map((hostId, index): HostAutomations => {
		const query = queries[index]!;
		const hasData = query.data !== undefined;
		return {
			hostId,
			automations: query.data ?? [],
			status: query.isError ? "error" : hasData ? "ready" : "loading",
			error: query.error ?? undefined,
			errorKind: query.error ? classifyHostError(query.error) : undefined,
			stale: !isReadable(hostId) || query.isError,
			updatedAt: query.dataUpdatedAt,
		};
	});
	return { hosts, isLoading: hosts.some((host) => host.status === "loading" && isReadable(host.hostId)) };
}

/**
 * A mutation whose calls each carry the host they were made for. A mutation's
 * options are replaced on every render, so one that read its host from the
 * render it ran in would aim a slow request's cache writes (or its rollback) at
 * whichever host is selected when it settles. `wire` takes the host as it is when
 * the person acts; everything after reads it from the variables.
 */
function bindHost<TVars, TWire, TData, TError, TContext>(
	mutation: UseMutationResult<TData, TError, TWire, TContext>,
	wire: (variables: TVars) => TWire,
) {
	return {
		...mutation,
		mutate: (variables: TVars, options?: MutateOptions<TData, TError, TWire, TContext>) => mutation.mutate(wire(variables), options),
		mutateAsync: (variables: TVars, options?: MutateOptions<TData, TError, TWire, TContext>) => mutation.mutateAsync(wire(variables), options),
	};
}

type OnHost = { host: AutomationHost };

export function useCreateAutomation(hostId?: HostId) {
	const client = useQueryClient();
	const mutation = useMutation({
		mutationFn: async ({ host, body }: OnHost & { body: CreateAutomationInput }) => {
			const { data, error, response } = await clientForSessionHost(host)
				.POST("/api/v1/automations", { body: { ...body, projectId: daemonProjectId(body.projectId) } })
				.catch((cause: unknown) => networkFailure(host, cause));
			if (error) throw requestFailure(host, error, response);
			if (!data) throw new Error("Automation response was empty");
			return fromDaemon(data.automation);
		},
		onSuccess: (automation, { host }) => client.setQueryData<Automation[]>(automationsQueryKeyForHost(host), (current) => current && [...current, automation]),
	});
	return bindHost(mutation, (body: CreateAutomationInput) => ({ host: hostId, body }));
}

export type UpdateAutomationVariables = {
	id: string;
	body: UpdateAutomationInput;
	/**
	 * The `updatedAt` of the automation as the form was opened with it. When set,
	 * the host's copy is read first and an `AutomationChangedError` is thrown if it
	 * differs, before anything is sent or shown as changed. Left out (a toggle, or
	 * "save anyway" after the warning), the update is sent as is.
	 */
	expectedUpdatedAt?: string;
};

// For each automation with an update waiting: the copy the host last confirmed,
// which is what a failed update goes back to. A snapshot taken at the time of the
// edit could already hold another update's unconfirmed value.
type Confirmed = { automation?: Automation; waiting: number };
const confirmedUpdates = new WeakMap<QueryClient, Map<string, Confirmed>>();
const confirmedKey = (key: QueryKey, id: string) => JSON.stringify([key, id]);

function trackUpdate(client: QueryClient, key: QueryKey, id: string) {
	const entries = confirmedUpdates.get(client) ?? new Map<string, Confirmed>();
	confirmedUpdates.set(client, entries);
	const entryKey = confirmedKey(key, id);
	const entry = entries.get(entryKey) ?? { automation: client.getQueryData<Automation[]>(key)?.find((item) => item.id === id), waiting: 0 };
	entry.waiting += 1;
	entries.set(entryKey, entry);
	return { entry, done: () => { if (--entry.waiting === 0) entries.delete(entryKey); } };
}

export function useUpdateAutomation(hostId?: HostId) {
	const client = useQueryClient();
	const mutation = useMutation({
		mutationKey: AUTOMATION_UPDATE_MUTATION_KEY,
		mutationFn: async ({ host, id, body }: OnHost & UpdateAutomationVariables) => {
			const { data, error, response } = await clientForSessionHost(host)
				.PATCH("/api/v1/automations/{automationId}", { params: { path: { automationId: id } }, body })
				.catch((cause: unknown) => networkFailure(host, cause));
			if (error) throw requestFailure(host, error, response);
			if (!data) throw new Error("Automation response was empty");
			return fromDaemon(data.automation);
		},
		onMutate: async ({ host, id, body, expectedUpdatedAt }) => {
			// A throw here fails the mutation before mutationFn, so a stale form
			// changes nothing on the host and nothing in the cache.
			if (expectedUpdatedAt !== undefined) {
				const current = await fetchAutomation(host, id);
				if (current.updatedAt !== expectedUpdatedAt) throw new AutomationChangedError(remoteHost(host), current);
			}
			const key = automationsQueryKeyForHost(host);
			await client.cancelQueries({ queryKey: key });
			const tracked = trackUpdate(client, key, id);
			client.setQueryData<Automation[]>(key, (current) => current?.map((item) => item.id === id ? { ...item, ...body } as Automation : item));
			return tracked;
		},
		onError: (error, { host, id }, context) => {
			// What the host holds replaces what the list showed. A list that is gone
			// (its host was removed or refused this device) is not brought back.
			const changed = error instanceof AutomationChangedError ? error.current as Automation : undefined;
			// The host just confirmed this copy, so a waiting update goes back to it too.
			const waiting = changed && confirmedUpdates.get(client)?.get(confirmedKey(automationsQueryKeyForHost(host), id));
			if (waiting) waiting.automation = changed;
			const confirmed = changed ?? context?.entry.automation;
			if (!confirmed) return;
			client.setQueryData<Automation[]>(automationsQueryKeyForHost(host), (current) => current?.map((item) => item.id === id ? confirmed : item));
		},
		onSuccess: (automation, { host }, context) => {
			if (context) context.entry.automation = automation;
			client.setQueryData<Automation[]>(automationsQueryKeyForHost(host), (current) => current?.map((item) => item.id === automation.id ? automation : item));
		},
		onSettled: (_data, _error, _variables, context) => context?.done(),
	});
	return bindHost(mutation, (variables: UpdateAutomationVariables) => ({ host: hostId, ...variables }));
}

export function useDeleteAutomation(hostId?: HostId) {
	const client = useQueryClient();
	const mutation = useMutation({
		mutationFn: async ({ host, id }: OnHost & { id: string }) => {
			const { error, response } = await clientForSessionHost(host)
				.DELETE("/api/v1/automations/{automationId}", { params: { path: { automationId: id } } })
				.catch((cause: unknown) => networkFailure(host, cause));
			if (error) throw requestFailure(host, error, response);
			return id;
		},
		onSuccess: (id, { host }) => client.setQueryData<Automation[]>(automationsQueryKeyForHost(host), (current) => current?.filter((item) => item.id !== id)),
	});
	return bindHost(mutation, (id: string) => ({ host: hostId, id }));
}

function rememberRunUnsupported(client: QueryClient, hostId: AutomationHost, error: unknown) {
	const remote = remoteHost(hostId);
	if (remote && classifyAutomationError(error) === "unsupported") client.setQueryData(runCapabilityKey(remote), false);
}

export function useRunAutomation(hostId?: HostId) {
	const client = useQueryClient();
	const mutation = useMutation({
		mutationFn: async ({ host, id }: OnHost & { id: string }) => {
			const { error, response } = await clientForSessionHost(host)
				.POST("/api/v1/automations/{automationId}/run", { params: { path: { automationId: id } } })
				.catch((cause: unknown) => networkFailure(host, cause));
			if (error) throw requestFailure(host, error, response);
		},
		onError: (error, { host }) => rememberRunUnsupported(client, host, error),
		onSettled: (_data, _error, { host }) => client.invalidateQueries({ queryKey: automationsQueryKeyForHost(host) }),
	});
	return bindHost(mutation, (id: string) => ({ host: hostId, id }));
}

/**
 * Whether Run now may be offered for this host's automations: false for a few
 * minutes after the host answered that it has no such route (an older build).
 * Always true for this computer's daemon.
 */
export function useAutomationRunSupported(hostId?: HostId): boolean {
	const remote = remoteHost(hostId);
	const { data, dataUpdatedAt } = useQuery({
		queryKey: runCapabilityKey(remote ?? LOCAL_HOST),
		queryFn: async () => true,
		enabled: false,
		// Kept for the session, so the answer outlives the page that learned it.
		gcTime: Number.POSITIVE_INFINITY,
	});
	const unsupported = Boolean(remote) && data === false;
	// Nothing else re-renders a mounted page when the memory runs out.
	const [, expire] = useState(0);
	useEffect(() => {
		if (!unsupported) return;
		const left = UNSUPPORTED_MEMORY_MS - (Date.now() - dataUpdatedAt);
		if (left <= 0) return;
		const timer = setTimeout(() => expire((count) => count + 1), left);
		return () => clearTimeout(timer);
	}, [unsupported, dataUpdatedAt]);
	return !(unsupported && Date.now() - dataUpdatedAt < UNSUPPORTED_MEMORY_MS);
}

/**
 * What a schedule would do, asked of the daemon that will run it; `request` null
 * asks nothing. `unsupported` is a host too old to preview, repeat or end a
 * schedule: it has no such route, and answers 404 or, because the path also
 * matches one automation, 405.
 */
export function useSchedulePreview(hostId: HostId | undefined, request: components["schemas"]["SchedulePreviewRequest"] | null) {
	const query = useQuery({
		queryKey: ["automation-preview", hostId ?? LOCAL_HOST, request],
		enabled: request !== null,
		retry: false,
		staleTime: 30_000,
		placeholderData: keepPreviousData,
		queryFn: async () => {
			const { data, error, response } = await clientForSessionHost(hostId)
				.POST("/api/v1/automations/schedule-preview", { body: request! })
				.catch((cause: unknown) => networkFailure(hostId, cause));
			if (response.status === 404 || response.status === 405) return null;
			if (error) throw requestFailure(hostId, error, response);
			return data;
		},
	});
	return {
		preview: request && !query.error ? query.data ?? undefined : undefined,
		error: request ? query.error : null,
		unsupported: Boolean(remoteHost(hostId)) && query.data === null,
	};
}

export function useAutomationRuns(id: string | null, hostId?: HostId) {
	return useQuery({
		queryKey: automationRunsQueryKey(id, hostId),
		queryFn: async () => {
			if (!id) return [];
			const { data, error, response } = await clientForSessionHost(hostId)
				.GET("/api/v1/automations/{automationId}/runs", { params: { path: { automationId: id }, query: { limit: 100 } } })
				.catch((cause: unknown) => networkFailure(hostId, cause));
			if (error) throw requestFailure(hostId, error, response);
			return data?.runs ?? [];
		},
		enabled: Boolean(id),
		refetchInterval: (query) =>
			query.state.data?.some((r) => r.status === "pending" || r.status === "spawning" || r.status === "running") ? 15_000 : 60_000,
	});
}
