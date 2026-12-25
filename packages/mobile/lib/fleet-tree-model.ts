import {
	buildFleetTree,
	fleetRollupStatus,
	type FleetProjectNode,
	type FleetTreeSession,
} from "../../product-ui/src/fleet-tree";
import { toSessionStatus, type SessionStatus } from "../../product-ui/src/session-models";
import type { DashboardPR, DashboardSession, OrchestratorLink } from "./api";
import type { HostedOrchestrator, HostedProject, HostedSession } from "./hostedRows";
import { sessionTitle } from "./sessionStatus";

export type MobileFleetHost = {
	hostId: string;
	name: string;
	connection: "closed" | "connecting" | "open";
};

export type MobileFleetSession = FleetTreeSession & {
	projectId: string;
	hostId: string;
	title: string;
	source: DashboardSession | OrchestratorLink;
};

type MobileFleetInput = {
	projects: readonly HostedProject[];
	sessions: readonly HostedSession[];
	orchestrators: readonly HostedOrchestrator[];
	hosts: readonly MobileFleetHost[];
};

const scopeKey = (hostId: string, projectId: string) => JSON.stringify([hostId, projectId]);

function pullRequestStatus(pr: DashboardPR): SessionStatus {
	if (pr.ciStatus === "failing") return "ci_failed";
	if (pr.isDraft) return "draft";
	if (pr.reviewDecision === "changes_requested") return "changes_requested";
	if (pr.unresolvedThreads) return "commented";
	if (pr.mergeability?.mergeable) return "mergeable";
	if (pr.reviewDecision === "pending") return "review_pending";
	if (pr.mergeability?.state === "blocked") return "pr_open";
	if (pr.reviewDecision === "approved") return "approved";
	return "pr_open";
}

const optionalStatus = (value: string | null | undefined) => value ? toSessionStatus(value) : undefined;

function sessionRollupStatus(session: DashboardSession, status: SessionStatus): SessionStatus {
	const pullRequests = session.prs?.length ? session.prs : session.pr ? [session.pr] : [];
	return fleetRollupStatus({
		status,
		isTerminated: session.isTerminated,
		activity: session.activity,
		displayStatus: session.displayStatus,
		scmStatus: optionalStatus(session.scmStatus),
		openPrStatuses: pullRequests
			.filter((pr) => pr.state !== "merged" && pr.state !== "closed")
			.map(pullRequestStatus),
		hasMergedPr: pullRequests.some((pr) => pr.state === "merged"),
	});
}

/** Adapt the phone's host-qualified cache to the shared project → machine tree. */
export function buildMobileFleetTree({
	projects,
	sessions,
	orchestrators,
	hosts,
}: MobileFleetInput): FleetProjectNode<MobileFleetSession>[] {
	const projectsByScope = new Map(projects.map((project) => [scopeKey(project.hostId, project.id), project]));
	const hostsById = new Map(hosts.map((host) => [host.hostId, host]));
	const grouped = new Map<string, MobileFleetSession[]>();

	const add = (hostId: string, projectId: string, item: MobileFleetSession) => {
		const key = scopeKey(hostId, projectId);
		const current = grouped.get(key) ?? [];
		current.push(item);
		grouped.set(key, current);
	};
	for (const item of orchestrators) {
		const terminated = item.isTerminal === true;
		const status = toSessionStatus(item.status ?? undefined, terminated);
		add(item.hostId, item.projectId, {
			id: item.id,
			projectId: item.projectId,
			hostId: item.hostId,
			title: "Orchestrator",
			parentHostId: item.parentHostId,
			parentSessionId: item.parentSessionId,
			kind: "orchestrator",
			status,
			rollupStatus: fleetRollupStatus({
				status,
				isTerminated: terminated,
				activity: item.activity,
				displayStatus: item.displayStatus,
				scmStatus: optionalStatus(item.scmStatus),
				openPrStatuses: [],
				hasMergedPr: false,
			}),
			isTerminated: terminated,
			source: item,
		});
	}
	for (const item of sessions) {
		const status = toSessionStatus(item.status ?? undefined, item.isTerminated);
		add(item.hostId, item.projectId, {
			id: item.id,
			projectId: item.projectId,
			hostId: item.hostId,
			title: sessionTitle(item),
			parentHostId: item.parentHostId,
			parentSessionId: item.parentSessionId,
			kind: item.kind === "orchestrator" ? "orchestrator" : "worker",
			status,
			rollupStatus: sessionRollupStatus(item, status),
			isTerminated: item.isTerminated,
			source: item,
		});
	}

	const tree = buildFleetTree([...grouped.entries()].map(([key, rows]) => {
		const first = rows[0]!;
		const project = projectsByScope.get(key);
		const host = hostsById.get(first.hostId);
		return {
			project: {
				id: first.projectId,
				name: project?.name ?? (first.projectId || "Standalone"),
			},
			machine: {
				id: first.hostId,
				name: project?.hostName ?? host?.name ?? first.hostId,
				reachable: host ? host.connection === "open" : true,
			},
			sessions: rows,
		};
	}), {
		knownMachines: hosts.map((host) => ({ id: host.hostId, reachable: host.connection === "open" })),
	});
	return tree.flatMap((project) => {
		const machines = project.machines.filter((machine) => machine.sessions.length > 0);
		return machines.length > 0 ? [{ ...project, machines }] : [];
	});
}
