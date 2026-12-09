import { useQuery } from "@tanstack/react-query";
import { apiErrorException } from "../lib/api-error-exception";
import { clientForSessionHost } from "../lib/host-clients";

/** Open tickets of one project from one source, re-read while the page is open. */
export function useProjectTickets({ projectId, hostId, source, team, assignee, label, enabled }: {
	projectId: string;
	hostId?: string;
	source: "issues" | "linear";
	team?: string;
	assignee?: string;
	label?: string;
	enabled: boolean;
}) {
	return useQuery({
		queryKey: ["backlog-new-tickets", hostId ?? "local", projectId, source, team ?? "", assignee ?? "", label ?? ""],
		enabled,
		retry: false,
		refetchInterval: 60_000,
		queryFn: async () => {
			const { data, error } = await clientForSessionHost(hostId).GET("/api/v1/projects/{id}/tickets", {
				params: {
					path: { id: projectId },
					query: source === "linear"
						? { source: "linear", team: team || undefined, assignee: "me" }
						: { assignee: assignee || undefined, label: label || undefined },
				},
			});
			if (error) throw apiErrorException(error);
			return data?.tickets ?? [];
		},
	});
}
