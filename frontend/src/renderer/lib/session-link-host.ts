import { sessionLinkHostQualifier } from "../../shared/session-link-host";
import { CLOUD_PROJECT_KIND, type WorkspaceSummary } from "../types/workspace";
import { parseArtifactLink, parseSessionLink } from "./session-links";

type SessionLinkHosts = {
	localHostId?: string;
	hosts: Array<{ hostId: string; status: string }>;
	settled: boolean;
	loadedProjectHostIds: string[];
	loadedSessionHostIds: string[];
	failedHostIds: string[];
};

export function parseExternalSessionLink(raw: string) {
	if (raw.includes("#")) return undefined;
	let hostId: string | undefined;
	let link = raw.replace(/^ao(?:-app)?:\/\//i, "ao://");
	if (/^ao-app:\/\//i.test(raw)) {
		const query = link.indexOf("?");
		if (query >= 0) {
			const params = new URLSearchParams(link.slice(query));
			const qualifier = sessionLinkHostQualifier(raw);
			if (!qualifier || [...params.keys()].some((key) => key !== "host")) return undefined;
			hostId = qualifier.hostId;
			link = link.slice(0, query);
		}
	}
	const artifact = parseArtifactLink(link);
	const target = parseSessionLink(link) ?? artifact;
	return target ? { link, artifact, target, hostId } : undefined;
}

export function sessionLinkHostState(hostId: string | undefined, hosts: SessionLinkHosts): "hostless" | "pending" | "unavailable" | "ready" {
	if (hostId === undefined) return "hostless";
	if (!hosts.localHostId || !hosts.settled) return "pending";
	const matches = hosts.hosts.filter((host) => host.hostId === hostId);
	if (hostId === hosts.localHostId) return matches.length === 0 ? "ready" : "unavailable";
	if (matches.length !== 1 || matches[0]!.status === "offline" || hosts.failedHostIds.includes(hostId)) return "unavailable";
	return matches[0]!.status === "connected" && hosts.loadedProjectHostIds.includes(hostId) && hosts.loadedSessionHostIds.includes(hostId) ? "ready" : "pending";
}

export function sessionLinkReady(raw: string, hostlessReady: boolean, localReady: boolean, hosts: SessionLinkHosts): boolean {
	const parsed = parseExternalSessionLink(raw);
	if (!parsed) return true;
	const state = sessionLinkHostState(parsed.hostId, hosts);
	return state === "hostless" ? hostlessReady : localReady && state !== "pending";
}

export function sessionLinkWorkspaces(hostId: string | undefined, localHostId: string | undefined, workspaces: WorkspaceSummary[], remoteWorkspaces: WorkspaceSummary[]): WorkspaceSummary[] {
	if (hostId === undefined) return [...workspaces, ...remoteWorkspaces];
	return hostId === localHostId
		? workspaces.filter((entry) => !entry.hostId && entry.kind !== CLOUD_PROJECT_KIND && !entry.cloudOrgId)
		: remoteWorkspaces.filter((entry) => entry.hostId === hostId);
}
