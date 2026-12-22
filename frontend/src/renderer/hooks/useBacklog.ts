import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import type { components } from "../../api/schema";
import { AoError } from "../../../../packages/shared/telemetry/ao-error";
import { apiErrorException, projectSettingsError } from "../lib/api-error-exception";
import { clientForSessionHost } from "../lib/host-clients";
import { projectQueryKey } from "./useProjectSettingsQuery";

export type BacklogTask = components["schemas"]["BacklogTaskResponse"];
export type BacklogSlots = components["schemas"]["BacklogSlotsResponse"];
export type BacklogHold = components["schemas"]["BacklogHoldResponse"];
export const BACKLOG_PRIORITIES = ["urgent", "high", "normal", "low"] as const;
export type BacklogPriority = (typeof BACKLOG_PRIORITIES)[number];
export const MAX_BACKLOG_LIMIT = 100;
const ENDED_STATUSES = ["finished", "failed", "removed", "expired"] as const;

// The scheduler ticks every 15 s; a queue on screen is re-read often enough to follow it.
const REFRESH_MS = 5_000;

export const backlogQueryKey = (projectId: string, hostId?: string) => ["backlog", hostId ?? "local", projectId] as const;

export const backlogHistoryQueryKey = (projectId: string, hostId?: string) => ["backlog-history", hostId ?? "local", projectId] as const;

/**
 * What the project's queue has ended, newest first. Read per status: the full
 * list sorts live tasks first, so a long queue would crowd ended ones out.
 */
export function useBacklogHistory(projectId: string, { hostId, enabled }: { hostId?: string; enabled: boolean }) {
	return useQuery({
		queryKey: backlogHistoryQueryKey(projectId, hostId),
		enabled,
		refetchInterval: REFRESH_MS * 3,
		queryFn: async () => {
			const pages = await Promise.all(
				ENDED_STATUSES.map(async (status) => {
					const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/backlog", {
						params: { query: { project: projectId, status } },
					});
					if (error) throw apiErrorException(error);
					return data;
				}),
			);
			return {
				tasks: pages.flatMap((page) => page?.tasks ?? []).sort((a, b) => Date.parse(b.updatedAt) - Date.parse(a.updatedAt)),
				truncated: pages.some((page) => page?.nextOffset != null),
			};
		},
	});
}

/**
 * There is no queue to show and a read has failed. `isError` alone is not enough:
 * each refetch puts a query with no data back to pending, which would hide the
 * error. Data of `null` (no backlog there) survives a refetch and a failure.
 */
export const backlogLoadFailed = (query: { data: unknown; isError: boolean; errorUpdateCount: number }) =>
	!query.data && (query.isError || (query.data === undefined && query.errorUpdateCount > 0));

/** The live queue's read, shared so one query serves every view of a project. */
export const backlogQueryOptions = (projectId: string, hostId: string | undefined, enabled: boolean) => ({
	queryKey: backlogQueryKey(projectId, hostId),
	enabled,
	refetchInterval: REFRESH_MS,
	queryFn: async () => {
		const { data, error, response } = await clientForSessionHost(hostId).GET("/api/v1/backlog", {
			params: { query: { project: projectId } },
		});
		if (response?.status === 404 || response?.status === 501) return null;
		if (error) throw apiErrorException(error);
		if (!Array.isArray(data?.tasks)) return null;
		const project = data.projects?.find((candidate) => candidate.projectId === projectId);
		return {
			tasks: data.tasks,
			slots: project?.slots,
			// Why the next task is not being started, if something holds it.
			hold: project?.hold,
			// One page is read; say so when the queue is longer than that.
			truncated: data.nextOffset != null,
		};
	},
});

/**
 * One project's queue on its own machine. `data` is null when that daemon has no
 * backlog (an older host), so callers draw nothing rather than an error.
 */
export function useBacklog(projectId: string, { hostId, enabled }: { hostId?: string; enabled: boolean }) {
	const queryClient = useQueryClient();
	const queryKey = backlogQueryKey(projectId, hostId);
	const query = useQuery(backlogQueryOptions(projectId, hostId, enabled));
	const refresh = () => Promise.all([
		queryClient.invalidateQueries({ queryKey }),
		queryClient.invalidateQueries({ queryKey: backlogHistoryQueryKey(projectId, hostId) }),
	]);

	const enqueue = useMutation({
		mutationFn: async (body: { prompt: string; priority: BacklogPriority; name?: string; issueId?: string; harness?: string; model?: string; effort?: string }) => {
			const { error } = await clientForSessionHost(hostId).POST("/api/v1/projects/{id}/backlog", {
				params: { path: { id: projectId } },
				body,
			});
			if (error) throw apiErrorException(error);
		},
		onSuccess: refresh,
	});
	/** Moves a task to the front of its band, or of `priority`'s band. */
	const bump = useMutation({
		mutationFn: async ({ taskId, priority }: { taskId: string; priority?: BacklogPriority }) => {
			const { error } = await clientForSessionHost(hostId).POST("/api/v1/backlog/{taskId}/bump", {
				params: { path: { taskId } },
				body: { priority },
			});
			if (error) throw apiErrorException(error);
		},
		// A task the scheduler claimed first answers with an error: re-read either way.
		onSettled: refresh,
	});
	const remove = useMutation({
		mutationFn: async (taskId: string) => {
			const { error } = await clientForSessionHost(hostId).DELETE("/api/v1/backlog/{taskId}", {
				params: { path: { taskId } },
			});
			if (error) throw apiErrorException(error);
		},
		onSettled: refresh,
	});
	const setLimit = useMutation({
		// The project is replaced as a whole, so it is read just before it is written.
		mutationFn: async (maxConcurrent: number) => {
			const client = clientForSessionHost(hostId);
			const path = { id: projectId };
			const read = await client.GET("/api/v1/projects/{id}", { params: { path } });
			if (read.error) throw apiErrorException(read.error);
			if (read.data?.status !== "ok") throw new AoError("PROJECT_SETTINGS_DEGRADED", "The project cannot be changed right now.");
			const project = read.data.project as components["schemas"]["Project"];
			const { error } = await client.PUT("/api/v1/projects/{id}", {
				params: { path },
				body: {
					displayName: project.name,
					...(project.configRevision ? { baseRevision: project.configRevision } : {}),
					config: { ...project.config, concurrency: { ...project.config?.concurrency, maxConcurrent } },
				},
			});
			if (error) throw projectSettingsError(error);
		},
		onSettled: () => Promise.all([refresh(), queryClient.invalidateQueries({ queryKey: projectQueryKey(projectId, hostId) })]),
	});

	return { query, enqueue, bump, remove, setLimit };
}

export type Backlog = ReturnType<typeof useBacklog>;
