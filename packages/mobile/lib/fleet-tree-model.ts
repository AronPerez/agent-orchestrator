import { followFleetReports, type FleetReportingSession, type FleetReportLine } from "../../product-ui/src/fleet-teams";
import {
	buildFleetTree,
	fleetResultKeys,
	fleetRollupStatus,
	fleetState,
	flattenFleetSessions,
	resolveFleetCollapsedKeys,
	type FleetCollapsePreferences,
	type FleetProjectNode,
	type FleetSessionNode,
	type FleetState,
} from "../../product-ui/src/fleet-tree";
import { toSessionStatus, type SessionStatus } from "../../product-ui/src/session-models";
import type { DashboardPR, DashboardSession, OrchestratorLink } from "./api";
import { isArchived } from "./agentsView";
import { hostedRowKey, type HostedOrchestrator, type HostedProject, type HostedSession } from "./hostedRows";
import type { MachineFreshness } from "./machineFreshness";
import { sessionTitle } from "./sessionStatus";
import { statusVisual, type Theme } from "./theme";

export type MobileFleetHost = {
	hostId: string;
	name: string;
	connection: "closed" | "connecting" | "open";
	/** How current its rows are; absent means live. */
	freshness?: MachineFreshness;
};

export type MobileFleetSession = FleetReportingSession & FleetReportLine & {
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

/** The project heading Fleet shows, also when the machine did not list the project. */
export const mobileFleetProjectName = (projectId: string, name: string | undefined): string =>
	name ?? (projectId || "Standalone");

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

export const sessionPullRequests = (session: DashboardSession): DashboardPR[] =>
	session.prs?.length ? session.prs : session.pr ? [session.pr] : [];

/** Every running orchestrator as its own row, where other screens show one per project. */
export const allLiveOrchestrators = (orchestrators: readonly HostedOrchestrator[]): HostedOrchestrator[] =>
	orchestrators.flatMap((main) => [
		main,
		...(main.otherLive ?? []).map((other) => ({ ...other, hostId: main.hostId, hostName: main.hostName })),
	]);

const optionalStatus = (value: string | null | undefined) => value ? toSessionStatus(value) : undefined;

function sessionRollupStatus(session: DashboardSession, status: SessionStatus): SessionStatus {
	const pullRequests = sessionPullRequests(session);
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

/** The phone's rows as Fleet's shared rules read them, orchestrators first. */
export function mobileFleetSessions(
	sessions: readonly HostedSession[],
	orchestrators: readonly HostedOrchestrator[],
): MobileFleetSession[] {
	const leads = orchestrators.map((item): MobileFleetSession => {
		const terminated = item.isTerminal === true;
		const status = toSessionStatus(item.status ?? undefined, terminated);
		return {
			id: item.id,
			projectId: item.projectId,
			hostId: item.hostId,
			title: item.title ?? item.id,
			parentHostId: item.parentHostId,
			parentSessionId: item.parentSessionId,
			createdAt: item.createdAt,
			activity: item.activity,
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
		};
	});
	const workers = sessions.map((item): MobileFleetSession => {
		const status = toSessionStatus(item.status ?? undefined, item.isTerminated);
		return {
			id: item.id,
			projectId: item.projectId,
			hostId: item.hostId,
			title: sessionTitle(item),
			parentHostId: item.parentHostId,
			parentSessionId: item.parentSessionId,
			managerSessionId: item.managerSessionId,
			createdAt: item.createdAt,
			activity: item.activity,
			kind: item.kind === "orchestrator" ? "orchestrator" : "worker",
			status,
			rollupStatus: sessionRollupStatus(item, status),
			isTerminated: item.isTerminated,
			source: item,
		};
	});
	return [...leads, ...workers];
}

/** The state as Fleet writes it on a session's details. */
export const mobileFleetStateLabel = ({ source }: MobileFleetSession, theme: Theme): string =>
	source.displayStatus?.trim() || statusVisual(theme, source.status).label;

/** Each project's rows on each computer, by both. */
export function mobileFleetScopes(rows: readonly MobileFleetSession[]): Map<string, MobileFleetSession[]> {
	const scopes = new Map<string, MobileFleetSession[]>();
	for (const row of rows) {
		const key = scopeKey(row.hostId, row.projectId);
		const scope = scopes.get(key);
		if (scope) scope.push(row);
		else scopes.set(key, [row]);
	}
	return scopes;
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
	const tree = buildFleetTree([...mobileFleetScopes(mobileFleetSessions(sessions, orchestrators))].map(([key, rows]) => {
		const first = rows[0]!;
		const project = projectsByScope.get(key);
		const host = hostsById.get(first.hostId);
		return {
			project: {
				id: first.projectId,
				name: mobileFleetProjectName(first.projectId, project?.name),
			},
			machine: {
				id: first.hostId,
				name: project?.hostName ?? host?.name ?? first.hostId,
				reachable: host ? host.connection === "open" : true,
			},
			sessions: followFleetReports(rows),
		};
	}), {
		knownMachines: hosts.map((host) => ({ id: host.hostId, reachable: host.connection === "open" })),
	});
	return tree.flatMap((project) => {
		const machines = project.machines.filter((machine) => machine.sessions.length > 0);
		return machines.length > 0 ? [{ ...project, machines }] : [];
	});
}

export type MobileFleetName = {
	/** The title, or "Orchestrator" and its ID when it has no title of its own or another one of the project shares it. */
	full: string;
	/** `full` without that ID, where there is no room for it. */
	short: string;
	archived: boolean;
};

/** Names the sessions Fleet knows of, drawn or not, by their qualified key. */
export function mobileFleetNames(
	sessions: readonly HostedSession[],
	orchestrators: readonly HostedOrchestrator[],
): Map<string, MobileFleetName> {
	const rows = [
		...sessions.map((item) => ({ item, title: sessionTitle(item), orchestrator: item.kind === "orchestrator", archived: isArchived(item) })),
		...orchestrators.map((item) => ({ item, title: item.title ?? item.id, orchestrator: true, archived: item.isTerminal === true })),
	];
	const leads = rows.filter((row) => row.orchestrator);
	return new Map(rows.map(({ item, title, orchestrator, archived }) => {
		const needsId = orchestrator && (title === item.id || leads.some((lead) => lead.item.id !== item.id && lead.title === title
			&& lead.item.hostId === item.hostId && lead.item.projectId === item.projectId));
		const short = needsId ? "Orchestrator" : title;
		return [hostedRowKey(item.hostId, item.id), { full: needsId ? `${short} · ${item.id}` : short, short, archived }];
	}));
}

export function mobileFleetSearchText(
	{ id, title, source }: Pick<MobileFleetSession, "id" | "title" | "source">,
	projectName: string,
): string {
	const worker = "branch" in source ? source : undefined;
	return [
		title,
		id,
		projectName,
		worker ? undefined : "Orchestrator",
		worker?.branchNaming ? undefined : worker?.branch,
		...(worker ? sessionPullRequests(worker).map((pr) => `#${pr.number}`) : []),
	].filter(Boolean).join("\n").toLowerCase();
}

export type MobileFleetNode = FleetSessionNode<MobileFleetSession>;
export type MobileFleetEntry = {
	node: MobileFleetNode;
	parent?: MobileFleetNode;
	/** The rows it is drawn under: project, computer and every session above it. */
	above: readonly string[];
};

export function indexMobileFleet(projects: readonly FleetProjectNode<MobileFleetSession>[]): Map<string, MobileFleetEntry> {
	const entries = new Map<string, MobileFleetEntry>();
	const visit = (node: MobileFleetNode, above: readonly string[], parent?: MobileFleetNode) => {
		entries.set(node.key, { node, parent, above });
		for (const child of node.children) visit(child, [...above, node.key], node);
	};
	for (const project of projects) for (const machine of project.machines) for (const node of machine.sessions) visit(node, [project.key, machine.key]);
	return entries;
}

export const isMobileFleetTeam = ({ node, parent }: MobileFleetEntry): boolean =>
	node.children.length > 0 && (node.role !== "orchestrator" || parent !== undefined);

/** A session's parents, nearest first. */
export function mobileFleetAncestors({ parent }: MobileFleetEntry, entries: ReadonlyMap<string, MobileFleetEntry>): MobileFleetNode[] {
	const ancestors: MobileFleetNode[] = [];
	for (let node = parent; node; node = entries.get(node.key)?.parent) ancestors.push(node);
	return ancestors;
}

/** The listed sessions in the list's order, folded ones included and mere lead-ins left out. */
export const mobileFleetResults = (
	projects: readonly FleetProjectNode<MobileFleetSession>[],
	leadIns: ReadonlySet<string>,
): string[] => fleetResultKeys(
	flattenFleetSessions(projects.flatMap((project) => project.machines.flatMap((machine) => machine.sessions)), new Set())
		.map(({ node }) => node),
	leadIns,
	"manager",
);

export function mobileFleetCollapsedKeys(
	projects: readonly FleetProjectNode<MobileFleetSession>[],
	preferences: FleetCollapsePreferences,
	entries: ReadonlyMap<string, MobileFleetEntry>,
	expandedTeamKey: string | undefined,
	openedKeys: ReadonlySet<string>,
): Set<string> {
	const leaf = (node: MobileFleetNode): MobileFleetNode => ({ ...node, children: [] });
	const collapsed = resolveFleetCollapsedKeys(projects.map((project) => ({
		...project,
		machines: project.machines.map((machine) => ({
			...machine,
			sessions: machine.sessions.map((node) =>
				node.role === "orchestrator" ? { ...node, children: node.children.map(leaf) } : leaf(node)),
		})),
	})), preferences);
	for (const key of openedKeys) collapsed.delete(key);
	// Of the teams, only the expanded one and those above it are open.
	for (const [key, entry] of entries) if (isMobileFleetTeam(entry)) collapsed.add(key);
	let open = expandedTeamKey ? entries.get(expandedTeamKey) : undefined;
	while (open && isMobileFleetTeam(open)) {
		collapsed.delete(open.node.key);
		open = open.parent ? entries.get(open.parent.key) : undefined;
	}
	return collapsed;
}

export function countMobileFleetStates(
	nodes: readonly MobileFleetNode[],
	leadIns: ReadonlySet<string>,
): Record<FleetState, number> {
	const counts: Record<FleetState, number> = { action: 0, merge: 0, pending: 0, working: 0, idle: 0, done: 0 };
	const visit = (node: MobileFleetNode) => {
		if (!leadIns.has(node.key)) counts[fleetState(node)] += 1;
		node.children.forEach(visit);
	};
	nodes.forEach(visit);
	return counts;
}
