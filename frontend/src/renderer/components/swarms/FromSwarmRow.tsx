import { useQuery } from "@tanstack/react-query";
import { useNavigate } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import type { ArtifactRow } from "../../lib/artifacts";
import { clientForSessionHost } from "../../lib/host-clients";
import { LOCAL_HOST } from "../../lib/hosts";
import { ChevronRight, Users } from "../app-icons";
import { swarmFiles } from "../swarm/swarm-record";
import { Pressable } from "../ui/pressable";
import { swarmGoalText } from "./swarm-history";

/**
 * Says which swarm made the opened file, and opens that swarm. Nothing is drawn
 * for a file no swarm's worker lists, or where the computer can't say.
 */
export function FromSwarmRow({ artifact, onLeave }: { artifact: ArtifactRow; onLeave: () => void }) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const { sessionId } = artifact;
	const hostId = artifact.hostId === LOCAL_HOST ? undefined : artifact.hostId;
	const { data: started } = useQuery({
		queryKey: ["swarm-of-worker", hostId ?? LOCAL_HOST, sessionId],
		// Swarms are recorded by a computer's service, not by Cloud or a shared link.
		enabled: !artifact.cloud && !artifact.shared,
		retry: false,
		queryFn: async () => {
			const { data } = await clientForSessionHost(hostId).GET("/api/v1/swarms", { params: { query: { workerSessionId: sessionId } } });
			// A service without the list options ignores the worker and answers without a count.
			return data?.total === undefined ? [] : (data.swarms ?? []);
		},
	});
	const paths = [artifact.path, ...(artifact.previousPaths ?? [])];
	const swarm = started?.find((candidate) => swarmFiles(candidate).some((file) => file.sessionId === sessionId && paths.includes(file.path)));
	if (!swarm) return null;
	return (
		<div className="shrink-0 px-2">
			<Pressable
				className="flex w-full items-center gap-3 rounded-(--radius-control) px-2 py-2.5 text-start hover:bg-interactive-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring"
				onClick={() => {
					onLeave();
					void navigate({ to: "/swarms/$swarmId", params: { swarmId: swarm.id }, search: hostId ? { host: hostId } : {} });
				}}
			>
				<Users aria-hidden="true" className="size-icon-md shrink-0" />
				<span className="line-clamp-2 min-w-0 flex-1 text-sm wrap-anywhere text-foreground">{t("swarms.fromSwarm", { goal: swarmGoalText(swarm) })}</span>
				<ChevronRight aria-hidden="true" className="size-icon-sm shrink-0" />
			</Pressable>
		</div>
	);
}
