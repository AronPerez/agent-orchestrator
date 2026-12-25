import { createFileRoute } from "@tanstack/react-router";
import { SwarmRecordView } from "../components/swarms/SwarmRecordView";
import type { HostId } from "../lib/hosts";

export const Route = createFileRoute("/_shell/swarms/$swarmId")({
	// `host` names the saved computer that keeps the record; none means this one.
	validateSearch: (search: Record<string, unknown>): { host?: HostId } => (typeof search.host === "string" && search.host ? { host: search.host } : {}),
	component: SwarmRoute,
});

function SwarmRoute() {
	const { swarmId } = Route.useParams();
	const { host } = Route.useSearch();
	return <SwarmRecordView hostId={host} swarmId={swarmId} />;
}
