import { apiErrorException } from "../lib/api-error-exception";
import { useQuery } from "@tanstack/react-query";
import { clientForSessionHost } from "../lib/host-clients";
import { projectQueryKey } from "./useProjectSettingsQuery";

type WorkerTuning = { model?: string; mode?: string; effort?: string };

// Resolves the worker harness a spawn would actually use for one project: the
// project's worker setup first, then the daemon-wide default. This mirrors the
// resolution the New Task composer performs, so form pickers can preselect the
// real agent instead of parking on a "project default" label. The query key
// matches the composer's project query so both share one cache entry. With a
// host, it is that host's project (the same id exists on every machine).
export function useProjectWorkerDefaults(projectId: string, hostId?: string) {
	const query = useQuery({
		queryKey: projectQueryKey(projectId, hostId),
		enabled: Boolean(projectId),
		queryFn: async () => {
			const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/projects/{id}", {
				params: { path: { id: projectId } },
			});
			if (error) throw apiErrorException(error);
			if (data?.status !== "ok") throw new Error("Project config unavailable");
			return data.project as { agent?: string; config?: { agentConfig?: WorkerTuning; worker?: { agent?: string; agentConfig?: WorkerTuning } } };
		},
	});
	return {
		// A failed lookup is settled too; unrelated automation edits must remain usable.
		loaded: query.status !== "pending",
		harness: query.data?.config?.worker?.agent || query.data?.agent || "",
		agentConfig: query.data?.config?.agentConfig,
		worker: query.data?.config?.worker,
	};
}

export function useProjectDefaultWorker(projectId: string): string {
	return useProjectWorkerDefaults(projectId).harness;
}
