import type { TFunction } from "i18next";
import type { ListedAutomation } from "../components/AutomationsView";
import { apiErrorDetails } from "../lib/api-client";
import { labelForHost } from "../lib/host-clients";
import { isLocal, type HostId } from "../lib/hosts";
import type { ShellContextValue } from "../lib/shell-context";
import { STANDALONE_WORKSPACE_ID } from "../types/workspace";
import type { HostAutomations } from "./useAutomations";
import type { RemoteHost } from "./useRemoteHosts";

/** The host that owns a row, when it is not this computer (or AO Cloud). */
const remoteHostOf = (entry: ListedAutomation): HostId | undefined => entry.hostId && !isLocal(entry.hostId) ? entry.hostId : undefined;

export function useAutomationHostEntries({ automations, all, savedHosts, remoteWorkspaces, projectName, t }: {
	automations: ListedAutomation[];
	all: { hosts: HostAutomations[] };
	savedHosts: RemoteHost[];
	remoteWorkspaces: ShellContextValue["remoteWorkspaces"];
	projectName: (id: string) => string;
	t: TFunction;
}) {
	// A host whose list may be out of date (not connected, or its latest read failed) is read-only.
	const staleHosts = new Set(all.hosts.filter((host) => !isLocal(host.hostId) && host.stale).map((host) => host.hostId));
	const hostLabel = (id: HostId) => isLocal(id) ? t("automations.host.local") : savedHosts.find((host) => host.hostId === id)?.label ?? labelForHost(id) ?? id;
	// A host's project is named from that host's projects, never from this computer's.
	const entryProjectName = (entry: ListedAutomation) => {
		const host = entry.local && remoteHostOf(entry);
		if (!host) return projectName(entry.projectId);
		return entry.projectId === STANDALONE_WORKSPACE_ID ? t("standalone.workspaceName")
			: remoteWorkspaces?.find((workspace) => workspace.hostId === host && workspace.id === entry.projectId)?.name ?? entry.projectId;
	};
	// The host's name beside a row or its details; nothing for this computer.
	const entryHostLabel = (entry: ListedAutomation) => {
		const host = remoteHostOf(entry);
		return host ? hostLabel(host) : undefined;
	};
	// Projects that own at least one automation, so the filter never offers an empty choice. The
	// same name on several hosts names its host too.
	const projectEntries = [...new Map(automations.map((item) => [item.projectKey, item])).values()];
	const projectOptions = projectEntries.map((entry) => {
		const name = entryProjectName(entry);
		const shared = projectEntries.some((other) => other !== entry && entryProjectName(other) === name);
		return { id: entry.projectKey, name: shared && entry.hostId ? `${name} · ${hostLabel(entry.hostId)}` : name };
	});
	const hostOptions = all.hosts.map((host) => ({ id: host.hostId, name: hostLabel(host.hostId) }));
	// Where a new automation may run besides this computer: a host that is away is listed, not pickable.
	const formHosts = all.hosts.filter((host) => !isLocal(host.hostId)).map((host) => ({ id: host.hostId, label: hostLabel(host.hostId), available: !host.stale }));
	const failureMessage = (error: unknown, host: HostId | undefined, fallback: string) => {
		const message = error instanceof Error ? error.message : fallback;
		if (!host || isLocal(host)) return message;
		// That computer words this one as "restart this computer", which here would mean the wrong one.
		const notClosed = error instanceof Error && apiErrorDetails(error.cause)?.lastRunNotClosed === true;
		return t("automations.host.errorOnHost", { host: hostLabel(host), message: notClosed ? t("automations.runNow.refusedOnHost", { host: hostLabel(host) }) : message });
	};
	return { staleHosts, hostLabel, entryProjectName, entryHostLabel, projectOptions, hostOptions, formHosts, failureMessage };
}
