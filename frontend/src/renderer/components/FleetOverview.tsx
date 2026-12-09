import {
	attentionZone,
	buildFleetTree,
	emptyFleetRollup,
	getDisplayStatusLabel,
	limitFleetCollapsePreferences,
	parseFleetCollapsePreferences,
	rememberFleetCollapsePreference,
	resolveFleetCollapsedKeys,
	type AttentionZone,
	type FleetCollapsePreferences,
	type FleetMachineNode,
	type FleetProjectNode,
	type FleetRollup,
	type FleetSessionNode,
	type SessionStatus,
} from "@aoagents/product-ui";
import { Fragment, useEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { Bot, ChevronDown, ChevronRight, Folder, Monitor, Server, Users, Workflow } from "@/components/app-icons";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import type { MessageKey } from "../i18n";
import { boardSearchText, boardSearchTokens } from "../lib/board-search";
import { scopeFleetTree } from "../lib/fleet-scope";
import { LOCAL_HOST } from "../lib/hosts";
import { getAttentionZoneViewForZone, getSessionStatusView, sessionNeedsInput } from "../lib/session-presentation";
import { cn } from "../lib/utils";
import { CLOUD_PROJECT_KIND, type WorkspaceSession, type WorkspaceSummary } from "../types/workspace";
import { FleetSessionDetails } from "./FleetSessionDetails";
import { ToolbarSearch } from "./PageToolbar";
import { Button } from "./ui/button";
import { Pressable } from "./ui/pressable";

/** A machine's project branches, in the order they are drawn under it. */
type FleetHostGroup = {
	key: string;
	machine: FleetMachineNode<WorkspaceSession>["machine"];
	/** Every session drawn under this machine, across its projects. */
	rollup: FleetRollup;
	branches: { node: FleetMachineNode<WorkspaceSession>; project: FleetProjectNode<WorkspaceSession>["project"] }[];
};

/** One machine, drawn once at the top of the whole-fleet tree. */
type HostRow = {
	kind: "host";
	key: string;
	depth: number;
	group: FleetHostGroup;
};

type MachineRow = {
	kind: "machine";
	key: string;
	/** Absent when the tree is scoped to one project and machines are the top level. */
	parentKey?: string;
	depth: number;
	node: FleetMachineNode<WorkspaceSession>;
	/**
	 * Set in the whole-fleet tree, where this branch sits under its machine's row
	 * and is drawn as the project it holds. Absent on a project's own tab, where
	 * the page names the project and the branch is drawn as its machine.
	 */
	project?: FleetProjectNode<WorkspaceSession>["project"];
};

type SessionRow = {
	kind: "session";
	key: string;
	parentKey: string;
	depth: number;
	node: FleetSessionNode<WorkspaceSession>;
	/** The session runs on a different machine from the branch it is drawn under. */
	otherMachine: boolean;
	/** In a project-scoped tree: the parent elsewhere that this root was spawned by. */
	adoptedParent?: FleetSessionNode<WorkspaceSession>;
};

type UnscopedMachineRow = {
	kind: "unscoped-machine";
	key: string;
	depth: number;
	host: RemoteHost;
};

type FleetOverviewRow = HostRow | MachineRow | SessionRow | UnscopedMachineRow;

type ScmRollup = {
	pullRequests: number;
	checksFailing: boolean;
};

const rollupOrder: AttentionZone[] = ["action", "merge", "pending", "working", "done"];
/**
 * A session's state as Fleet says it. The shared zones have no place for an
 * idle session and file it under Working, so a branch with nothing running
 * read as busy; here idle is a state of its own, after Working.
 */
type FleetState = AttentionZone | "idle";
const stateOrder: FleetState[] = ["action", "merge", "pending", "working", "idle", "done"];
/** A row's left padding; its title starts one chevron and gap (28px) further in. */
const rowIndent = (depth: number) => 12 + (depth - 1) * 20;
const FLEET_COLLAPSE_STORAGE_KEY = "ao.fleet.branch-state.v1";
const NO_KEYS: ReadonlySet<string> = new Set();

function readCollapsePreferences(): FleetCollapsePreferences {
	try {
		return parseFleetCollapsePreferences(window.localStorage.getItem(FLEET_COLLAPSE_STORAGE_KEY));
	} catch {
		return {};
	}
}

function writeCollapsePreferences(preferences: FleetCollapsePreferences): void {
	try {
		window.localStorage.setItem(
			FLEET_COLLAPSE_STORAGE_KEY,
			JSON.stringify(limitFleetCollapsePreferences(preferences)),
		);
	} catch {
		// A full or unavailable preference store should never make the fleet unusable.
	}
}

function attentionPriority(rollup: FleetRollup, zone?: AttentionZone): number {
	const count = (candidate: AttentionZone) => rollup[candidate] + (zone === candidate ? 1 : 0);
	for (let index = 0; index < rollupOrder.length; index++) {
		if (count(rollupOrder[index]!) > 0) return index;
	}
	return rollupOrder.length;
}

function stableAttentionSort<Item>(items: readonly Item[], priority: (item: Item) => number): Item[] {
	return items
		.map((item, index) => ({ item, index }))
		.sort((left, right) => priority(left.item) - priority(right.item) || left.index - right.index)
		.map(({ item }) => item);
}

function orderSessions(nodes: readonly FleetSessionNode<WorkspaceSession>[]): FleetSessionNode<WorkspaceSession>[] {
	return stableAttentionSort(nodes, (node) => attentionPriority(node.rollup, node.zone)).map((node) => ({
		...node,
		children: orderSessions(node.children),
	}));
}

function orderProjects(nodes: readonly FleetProjectNode<WorkspaceSession>[]): FleetProjectNode<WorkspaceSession>[] {
	return stableAttentionSort(nodes, (node) => attentionPriority(node.rollup)).map((project) => ({
		...project,
		machines: stableAttentionSort(project.machines, (machine) => attentionPriority(machine.rollup)).map((machine) => ({
			...machine,
			sessions: orderSessions(machine.sessions),
		})),
	}));
}

const fleetHostKey = (machineId: string): string => JSON.stringify(["host", machineId]);

/** This computer first, then saved hosts in their saved order, then any machine that is not saved. */
function hostRank(machineId: string, hostOrder: readonly string[]): number {
	if (machineId === LOCAL_HOST) return -1;
	const index = hostOrder.indexOf(machineId);
	return index < 0 ? hostOrder.length : index;
}

const machineIcon = (machineId: string) => machineId === LOCAL_HOST
	? <Monitor aria-hidden="true" className="size-icon-sm" />
	: <Server aria-hidden="true" className="size-icon-sm" />;

/**
 * Regroup the builder's project → machine tree as machine → project, so each
 * machine is one row however many projects it runs. Projects keep their
 * attention order within it; flattenRows puts the machines in order.
 */
function groupByHost(projects: readonly FleetProjectNode<WorkspaceSession>[]): FleetHostGroup[] {
	const groups = new Map<string, FleetHostGroup>();
	for (const project of projects) {
		for (const node of project.machines) {
			let group = groups.get(node.machine.id);
			if (!group) {
				group = { key: fleetHostKey(node.machine.id), machine: node.machine, rollup: emptyFleetRollup(), branches: [] };
				groups.set(node.machine.id, group);
			}
			for (const zone of rollupOrder) group.rollup[zone] += node.rollup[zone];
			group.branches.push({ node, project: project.project });
		}
	}
	return [...groups.values()];
}

function flattenRows(
	projects: readonly FleetProjectNode<WorkspaceSession>[],
	hosts: readonly FleetHostGroup[],
	hostOrder: readonly string[],
	unscopedHosts: readonly RemoteHost[],
	collapsed: ReadonlySet<string>,
	scoped: boolean,
	adoptedParents: ReadonlyMap<string, FleetSessionNode<WorkspaceSession>>,
): FleetOverviewRow[] {
	const rows: FleetOverviewRow[] = [];
	const addSessions = (
		nodes: readonly FleetSessionNode<WorkspaceSession>[],
		depth: number,
		parentKey: string,
		machineId: string,
	) => {
		for (const node of nodes) {
			rows.push({
				kind: "session",
				key: node.key,
				parentKey,
				depth,
				node,
				otherMachine: node.machineId !== machineId,
				adoptedParent: adoptedParents.get(node.key),
			});
			if (!collapsed.has(node.key)) addSessions(node.children, depth + 1, node.key, machineId);
		}
	};
	if (scoped) {
		// A project-scoped tree starts at its machines: the page already names the project.
		for (const node of projects) {
			for (const machine of node.machines) {
				rows.push({ kind: "machine", key: machine.key, depth: 1, node: machine });
				if (!collapsed.has(machine.key)) addSessions(machine.sessions, 2, machine.key, machine.machine.id);
			}
		}
		return rows;
	}
	// One sequence for every machine: this computer, then saved hosts in their
	// saved order. A machine's place must not move as its sessions change state,
	// and a saved host with nothing cached yet must not jump when its first
	// project loads. The sort is stable, so equal ranks keep their given order.
	const top = [
		...hosts.map((group) => ({ id: group.machine.id, group, host: undefined })),
		...unscopedHosts.map((host) => ({ id: host.hostId, group: undefined, host })),
	].sort((left, right) => hostRank(left.id, hostOrder) - hostRank(right.id, hostOrder));
	for (const { group, host } of top) {
		if (host) {
			rows.push({ kind: "unscoped-machine", key: JSON.stringify(["unscoped-machine", host.hostId]), depth: 1, host });
			continue;
		}
		rows.push({ kind: "host", key: group.key, depth: 1, group });
		if (collapsed.has(group.key)) continue;
		for (const { node, project } of group.branches) {
			rows.push({ kind: "machine", key: node.key, parentKey: group.key, depth: 2, node, project });
			if (!collapsed.has(node.key)) addSessions(node.sessions, 3, node.key, node.machine.id);
		}
	}
	return rows;
}

type RollupEntry = { key: FleetState; count: number; label: string; dotClassName: string };

function stateView(state: FleetState, t: TFunction): { label: string; dotClassName: string } {
	if (state === "idle") return { label: getSessionStatusView("idle", t).label, dotClassName: "bg-muted-foreground/60" };
	const view = getAttentionZoneViewForZone(state, t);
	return { label: view.label, dotClassName: view.dotClassName };
}

/** What a roll-up says, in order: idle sessions are taken out of Working and counted on their own. */
function rollupEntries(rollup: FleetRollup, idle: number, t: TFunction): RollupEntry[] {
	const count = (state: FleetState) => state === "idle" ? idle : state === "working" ? rollup.working - idle : rollup[state];
	return stateOrder
		.map((state) => ({ key: state, count: count(state), ...stateView(state, t) }))
		.filter((entry) => entry.count > 0);
}

function Rollup({ rollup, idle }: { rollup: FleetRollup; idle: number }) {
	const { t } = useTranslation();
	const entries = rollupEntries(rollup, idle, t);
	if (!entries.length) return <span className="text-xs text-muted-foreground">{t("fleet.empty")}</span>;
	return (
		<span className="flex min-w-0 flex-wrap items-center justify-end gap-x-3 gap-y-1 text-xs text-muted-foreground">
			{entries.map((entry) => (
				<span className="inline-flex items-center gap-1.5 whitespace-nowrap" key={entry.key}>
					<span aria-hidden="true" className={cn("size-1.5 rounded-full", entry.dotClassName)} />
					<span className="tabular-nums">{entry.count}</span> {entry.label}
				</span>
			))}
		</span>
	);
}

function ScmRollupView({ rollup }: { rollup: ScmRollup }) {
	const { t } = useTranslation();
	if (rollup.pullRequests === 0 && !rollup.checksFailing) return null;
	return (
		<span className="inline-flex min-w-0 flex-wrap items-center justify-end gap-x-3 gap-y-1 text-xs text-muted-foreground">
			{rollup.pullRequests > 0 ? <span className="whitespace-nowrap">{t("fleet.prCount", { count: rollup.pullRequests })}</span> : null}
			{rollup.checksFailing ? (
				<span className="whitespace-nowrap text-destructive">{t("pr.card.checksFailing")}</span>
			) : null}
		</span>
	);
}

function emptyScmRollup(): ScmRollup {
	return { pullRequests: 0, checksFailing: false };
}

function addScmRollup(target: ScmRollup, source: ScmRollup): void {
	target.pullRequests += source.pullRequests;
	target.checksFailing ||= source.checksFailing;
}

function ownScmRollup(session: WorkspaceSession): ScmRollup {
	return {
		pullRequests: session.prs.length,
		checksFailing: session.prs.some((pr) => pr.ci === "failing"),
	};
}

function fleetPrStatus(pr: WorkspaceSession["prs"][number]): SessionStatus {
	if (pr.ci === "failing") return "ci_failed";
	if (pr.state === "draft") return "draft";
	if (pr.review === "changes_requested") return "changes_requested";
	if (pr.reviewComments) return "commented";
	if (pr.mergeability === "mergeable") return "mergeable";
	if (pr.review === "review_required") return "review_pending";
	if (pr.mergeability === "blocked") return "pr_open";
	if (pr.review === "approved") return "approved";
	return "pr_open";
}

function fleetRollupStatus(session: WorkspaceSession): SessionStatus {
	// A running agent is working, whatever its pull request says: comments,
	// failing checks or requested changes are what it is working on, and they
	// count again the moment it stops. Only an agent that is waiting on the
	// person is theirs to act on while it runs.
	if (session.activity?.state === "active" && !sessionNeedsInput(session)) return "working";
	const liveStatus = session.status === "merged" && !session.isTerminated ? "idle" : session.status;
	const active = session.prs.filter((pr) => pr.state === "open" || pr.state === "draft");
	const statuses = new Set(active.map(fleetPrStatus));
	const derivedStatus = ([
		"ci_failed",
		"changes_requested",
		"commented",
		"draft",
		"review_pending",
		"pr_open",
		"approved",
		"mergeable",
	] as const).find((status) => statuses.has(status));
	const deliveryStatus = session.scmStatus ?? derivedStatus ??
		(session.prs.some((pr) => pr.state === "merged") ? "merged" : undefined);
	if (!deliveryStatus) return liveStatus;
	const deliveryZone = deliveryStatus === "merged" ? "done" : attentionZone(deliveryStatus);
	return rollupOrder.indexOf(attentionZone(liveStatus)) <= rollupOrder.indexOf(deliveryZone)
		? liveStatus
		: deliveryStatus;
}

const isIdle = (node: FleetSessionNode<WorkspaceSession>) =>
	node.zone === "working" && fleetRollupStatus(node.session) === "idle";
const fleetState = (node: FleetSessionNode<WorkspaceSession>): FleetState => isIdle(node) ? "idle" : node.zone;

/**
 * The tree with only the sessions that match and the rows that lead to them.
 * Roll-ups are counted again over the matches alone, so a row folded while the
 * tree is narrowed counts its matches: not everything it held before, and not
 * a parent that is only there to lead to one (`leadIns`, by key).
 */
function narrowFleet(
	projects: readonly FleetProjectNode<WorkspaceSession>[],
	matches: (node: FleetSessionNode<WorkspaceSession>) => boolean,
): { projects: FleetProjectNode<WorkspaceSession>[]; leadIns: ReadonlySet<string> } {
	const leadIns = new Set<string>();
	const sum = (rollups: readonly FleetRollup[]) => {
		const total = emptyFleetRollup();
		for (const rollup of rollups) for (const zone of rollupOrder) total[zone] += rollup[zone];
		return total;
	};
	const withOwn = (node: FleetSessionNode<WorkspaceSession>) =>
		leadIns.has(node.key) ? node.rollup : { ...node.rollup, [node.zone]: node.rollup[node.zone] + 1 };
	const narrowSessions = (nodes: readonly FleetSessionNode<WorkspaceSession>[]): FleetSessionNode<WorkspaceSession>[] =>
		nodes.flatMap((node) => {
			const children = narrowSessions(node.children);
			if (!matches(node)) {
				if (!children.length) return [];
				leadIns.add(node.key);
			}
			return [{ ...node, children, rollup: sum(children.map(withOwn)) }];
		});
	const narrowed = projects.flatMap((project) => {
		const machines = project.machines.flatMap((machine) => {
			const sessions = narrowSessions(machine.sessions);
			return sessions.length ? [{ ...machine, sessions, rollup: sum(sessions.map(withOwn)) }] : [];
		});
		return machines.length ? [{ ...project, machines, rollup: sum(machines.map((machine) => machine.rollup)) }] : [];
	});
	return { projects: narrowed, leadIns };
}

function hasChildren(row: FleetOverviewRow): boolean {
	switch (row.kind) {
		case "host": return row.group.branches.length > 0;
		case "machine": return row.node.sessions.length > 0;
		case "session": return row.node.children.length > 0;
		case "unscoped-machine": return false;
	}
}

/** Lineage names this computer by its daemon host ID; the tree names it LOCAL_HOST. */
function fleetSessions(workspace: WorkspaceSummary, localHostId: string | undefined): WorkspaceSession[] {
	return workspace.sessions.map((session) => ({
		...session,
		...(localHostId && session.parentHostId === localHostId ? { parentHostId: LOCAL_HOST } : {}),
		rollupStatus: fleetRollupStatus(session),
	}));
}

export function FleetOverview({
	localHostId,
	localWorkspaces,
	remoteWorkspaces = [],
	remoteHosts = [],
	remoteFailedHostIds,
	remoteLoadedProjectHostIds,
	remoteLoadedSessionHostIds,
	onOpen,
	scope,
	query: pageQuery,
}: {
	/**
	 * The page's own search text. A page that already has a search field (a
	 * project's board) hands its text over and Fleet draws no second field.
	 */
	query?: string;
	/**
	 * Show one project on one machine (a project's own Fleet tab). The whole
	 * fleet is still built so cross-machine lineage resolves, then only the
	 * project with exactly this ID on exactly this machine is drawn.
	 */
	scope?: { projectId: string; machineId: string };
	/** This computer's stable daemon host ID, used by remote rows to address local parents. */
	localHostId?: string;
	localWorkspaces: readonly WorkspaceSummary[];
	remoteWorkspaces?: readonly WorkspaceSummary[];
	remoteHosts?: readonly RemoteHost[];
	remoteFailedHostIds?: readonly string[];
	remoteLoadedProjectHostIds?: readonly string[];
	remoteLoadedSessionHostIds?: readonly string[];
	onOpen: (session: WorkspaceSession, hostId?: string) => void;
}) {
	const { t } = useTranslation();
	const [collapsePreferences, setCollapsePreferences] = useState<FleetCollapsePreferences>(readCollapsePreferences);
	const [showArchived, setShowArchived] = useState(false);
	const [focusedKey, setFocusedKey] = useState<string>();
	const [selectedKey, setSelectedKey] = useState<string>();
	const [ownQuery, setOwnQuery] = useState("");
	const [stateFilter, setStateFilter] = useState<FleetState>();
	// Folds made while the tree is narrowed last only as long as that search and state do.
	const [foldsWhileNarrowed, setFoldsWhileNarrowed] = useState({ narrowedBy: "", keys: NO_KEYS });
	const rowRefs = useRef(new Map<string, HTMLElement>());
	const hostsById = useMemo(() => new Map(remoteHosts.map((host) => [host.hostId, host])), [remoteHosts]);
	const refusedHostIds = useMemo(
		() => new Set(remoteHosts.filter((host) => host.failureReason === "unauthorized").map((host) => host.hostId)),
		[remoteHosts],
	);
	const visibleRemoteWorkspaces = useMemo(
		() => remoteWorkspaces.filter((workspace) => !workspace.hostId || !refusedHostIds.has(workspace.hostId)),
		[refusedHostIds, remoteWorkspaces],
	);
	const remoteReadState = (hostId: string): "ready" | "pending" | "failed" => {
		if (remoteFailedHostIds?.includes(hostId)) return "failed";
		if (remoteLoadedProjectHostIds === undefined && remoteLoadedSessionHostIds === undefined) return "ready";
		return remoteLoadedProjectHostIds?.includes(hostId) && remoteLoadedSessionHostIds?.includes(hostId) ? "ready" : "pending";
	};
	const fleet = useMemo(() => {
		const scopes = [
			...localWorkspaces
				.filter((workspace) => workspace.kind !== CLOUD_PROJECT_KIND)
				.map((workspace) => ({
					project: { id: workspace.id, name: workspace.name },
					machine: { id: LOCAL_HOST, name: t("remote.thisComputer"), reachable: true },
					sessions: fleetSessions(workspace, localHostId),
				})),
			...visibleRemoteWorkspaces
				.filter((workspace) => workspace.kind !== CLOUD_PROJECT_KIND && Boolean(workspace.hostId))
				.map((workspace) => {
					const hostId = workspace.hostId!;
					const host = hostsById.get(hostId);
					return {
						project: { id: workspace.id, name: workspace.name },
						machine: {
							id: hostId,
							name: host?.label ?? hostId,
							reachable: host ? host.status === "connected" : true,
						},
						sessions: fleetSessions(workspace, localHostId),
					};
				}),
		];
		const knownMachines = [
			{ id: LOCAL_HOST, reachable: true },
			...[...hostsById.values()].map((host) => ({
				id: host.hostId,
				reachable: host.status === "connected" && host.failureReason !== "unauthorized",
			})),
		];
		return { scopes, projects: orderProjects(buildFleetTree(scopes, { showArchived, knownMachines })) };
	}, [hostsById, localHostId, localWorkspaces, showArchived, t, visibleRemoteWorkspaces]);
	const scopeProjectId = scope?.projectId;
	const scopeMachineId = scope?.machineId;
	const scoped = scopeProjectId !== undefined && scopeMachineId !== undefined;
	const { projects: allProjects, adoptedParents } = useMemo(() => {
		if (!scoped) return { projects: fleet.projects, adoptedParents: new Map<string, FleetSessionNode<WorkspaceSession>>() };
		const target = fleet.scopes.find((candidate) => candidate.project.id === scopeProjectId && candidate.machine.id === scopeMachineId) ?? {
			project: { id: scopeProjectId, name: scopeProjectId },
			machine: {
				id: scopeMachineId,
				name: scopeMachineId === LOCAL_HOST ? t("remote.thisComputer") : hostsById.get(scopeMachineId)?.label ?? scopeMachineId,
				reachable: scopeMachineId === LOCAL_HOST || hostsById.get(scopeMachineId)?.status !== "offline",
			},
		};
		const narrowed = scopeFleetTree(fleet.projects, target);
		return { projects: orderProjects(narrowed.projects), adoptedParents: narrowed.adoptedParents };
	}, [fleet, hostsById, scoped, scopeMachineId, scopeProjectId, t]);
	// Searched as the board searches: every word, in a session's title, ID, branch or PR numbers.
	const searchWords = boardSearchTokens(pageQuery ?? ownQuery).join(" ");
	const isNarrowed = Boolean(stateFilter || searchWords);
	const narrowedBy = `${stateFilter ?? ""}\n${searchWords}`;
	const { projects: visibleProjects, leadIns } = useMemo(() => {
		if (!stateFilter && !searchWords) return { projects: allProjects, leadIns: NO_KEYS };
		const words = searchWords ? searchWords.split(" ") : [];
		return narrowFleet(allProjects, (node) => {
			if (stateFilter && fleetState(node) !== stateFilter) return false;
			const text = words.length ? boardSearchText(node.session) : "";
			return words.every((word) => text.includes(word));
		});
	}, [allProjects, searchWords, stateFilter]);
	// Every change of search or state starts with the whole tree open, a return to an earlier one included.
	if (foldsWhileNarrowed.narrowedBy !== narrowedBy) setFoldsWhileNarrowed({ narrowedBy, keys: NO_KEYS });
	const narrowedFolds = foldsWhileNarrowed.narrowedBy === narrowedBy ? foldsWhileNarrowed.keys : NO_KEYS;
	// The buttons count the whole tree, whatever is typed, so their numbers stay put.
	const stateCounts = useMemo(() => {
		const counts = new Map<FleetState, number>();
		const visit = (node: FleetSessionNode<WorkspaceSession>) => {
			counts.set(fleetState(node), (counts.get(fleetState(node)) ?? 0) + 1);
			node.children.forEach(visit);
		};
		for (const project of allProjects) for (const machine of project.machines) machine.sessions.forEach(visit);
		return counts;
	}, [allProjects]);
	const scopedHostIds = useMemo(() => new Set(visibleRemoteWorkspaces.map((workspace) => workspace.hostId).filter(Boolean)), [visibleRemoteWorkspaces]);
	const unscopedHosts = useMemo(
		() => scoped ? [] : remoteHosts.filter((host) => !scopedHostIds.has(host.hostId)),
		[remoteHosts, scoped, scopedHostIds],
	);
	const hostOrder = useMemo(() => remoteHosts.map((host) => host.hostId), [remoteHosts]);
	const hostGroups = useMemo(
		() => scoped ? [] : groupByHost(visibleProjects),
		[scoped, visibleProjects],
	);
	const collapsed = useMemo(() => {
		// While narrowed, every branch is open so the matches show; saved folds come back after.
		if (isNarrowed) return narrowedFolds;
		const keys = resolveFleetCollapsedKeys(visibleProjects, collapsePreferences);
		// A machine is the top of the whole-fleet tree, so it starts open whatever
		// its size; its projects keep the size default. A person's fold still wins.
		for (const group of hostGroups) {
			if (collapsePreferences[group.key]) keys.add(group.key);
		}
		// A project's own tab opens on its machines and their top sessions; only
		// deeper large branches start folded. Explicit choices still win.
		if (scoped) {
			for (const project of visibleProjects) {
				for (const machine of project.machines) {
					for (const key of [machine.key, ...machine.sessions.map((session) => session.key)]) {
						if (collapsePreferences[key] === undefined) keys.delete(key);
					}
				}
			}
		}
		return keys;
	}, [collapsePreferences, hostGroups, isNarrowed, narrowedFolds, scoped, visibleProjects]);
	const rows = useMemo(
		// A machine with nothing to show cannot match, so it leaves with the rest.
		() => flattenRows(visibleProjects, hostGroups, hostOrder, isNarrowed ? [] : unscopedHosts, collapsed, scoped, adoptedParents),
		[visibleProjects, hostGroups, hostOrder, isNarrowed, unscopedHosts, collapsed, scoped, adoptedParents],
	);
	// Session IDs are host-local: history and parents are named per machine.
	const sessionNames = useMemo(() => {
		const names = new Map<string, Map<string, string>>();
		const add = (machineId: string, sessions: readonly WorkspaceSession[]) => {
			const machine = names.get(machineId) ?? new Map<string, string>();
			for (const session of sessions) machine.set(session.id, session.title);
			names.set(machineId, machine);
		};
		for (const workspace of localWorkspaces) add(LOCAL_HOST, workspace.sessions);
		for (const workspace of visibleRemoteWorkspaces) if (workspace.hostId) add(workspace.hostId, workspace.sessions);
		return names;
	}, [localWorkspaces, visibleRemoteWorkspaces]);
	// Idle sessions at or under each row: descendants only for a session, like its roll-up.
	const idleCounts = useMemo(() => {
		const values = new Map<string, number>();
		const visitSession = (node: FleetSessionNode<WorkspaceSession>): number => {
			const under = node.children.reduce((total, child) => total + visitSession(child), 0);
			values.set(node.key, under);
			return under + (isIdle(node) && !leadIns.has(node.key) ? 1 : 0);
		};
		for (const project of visibleProjects) {
			for (const machine of project.machines) {
				values.set(machine.key, machine.sessions.reduce((total, session) => total + visitSession(session), 0));
			}
		}
		for (const group of hostGroups) {
			values.set(group.key, group.branches.reduce((total, { node }) => total + (values.get(node.key) ?? 0), 0));
		}
		return values;
	}, [hostGroups, leadIns, visibleProjects]);
	const scmRollups = useMemo(() => {
		const values = new Map<string, ScmRollup>();
		// A session's own row keeps its pull requests; the rows above count them only if it matched.
		const visitSession = (node: FleetSessionNode<WorkspaceSession>): ScmRollup => {
			const under = emptyScmRollup();
			for (const child of node.children) addScmRollup(under, visitSession(child));
			const rollup = ownScmRollup(node.session);
			addScmRollup(rollup, under);
			values.set(node.key, rollup);
			return leadIns.has(node.key) ? under : rollup;
		};
		for (const project of visibleProjects) {
			for (const machine of project.machines) {
				const machineRollup = emptyScmRollup();
				for (const session of machine.sessions) addScmRollup(machineRollup, visitSession(session));
				values.set(machine.key, machineRollup);
			}
		}
		for (const group of hostGroups) {
			const hostRollup = emptyScmRollup();
			for (const { node } of group.branches) addScmRollup(hostRollup, values.get(node.key) ?? emptyScmRollup());
			values.set(group.key, hostRollup);
		}
		return values;
	}, [hostGroups, leadIns, visibleProjects]);
	const activeFocusKey = rows.some((row) => row.key === focusedKey) ? focusedKey : rows[0]?.key;

	useEffect(() => {
		if (focusedKey !== activeFocusKey) setFocusedKey(activeFocusKey);
	}, [activeFocusKey, focusedKey]);

	const toggle = (key: string) => {
		if (isNarrowed) {
			const keys = new Set(narrowedFolds);
			if (!keys.delete(key)) keys.add(key);
			setFoldsWhileNarrowed({ narrowedBy, keys });
			return;
		}
		setCollapsePreferences((current) => {
			const next = rememberFleetCollapsePreference(current, key, !collapsed.has(key));
			writeCollapsePreferences(next);
			return next;
		});
	};
	const focusRow = (row?: FleetOverviewRow) => {
		if (!row) return;
		setFocusedKey(row.key);
		rowRefs.current.get(row.key)?.focus();
	};
	const openSession = (node: FleetSessionNode<WorkspaceSession>) =>
		onOpen(node.session, node.machineId === LOCAL_HOST ? undefined : node.machineId);
	const activate = (row: FleetOverviewRow) => {
		if (row.kind === "session") {
			openSession(row.node);
			return;
		}
		if (hasChildren(row)) toggle(row.key);
	};
	/** A session row unfolds its details below it; picking it again folds them away. */
	const select = (row: FleetOverviewRow) => {
		if (row.kind !== "session") {
			activate(row);
			return;
		}
		setFocusedKey(row.key);
		setSelectedKey((current) => current === row.key ? undefined : row.key);
	};
	const closeDetails = () => {
		const key = selectedKey;
		setSelectedKey(undefined);
		if (key) rowRefs.current.get(key)?.focus();
	};
	const handleKeyDown = (event: KeyboardEvent<HTMLElement>, row: FleetOverviewRow, index: number) => {
		let handled = true;
		switch (event.key) {
			case "ArrowDown": focusRow(rows[index + 1]); break;
			case "ArrowUp": focusRow(rows[index - 1]); break;
			case "Home": focusRow(rows[0]); break;
			case "End": focusRow(rows.at(-1)); break;
			case "ArrowRight":
				if (hasChildren(row) && collapsed.has(row.key)) toggle(row.key);
				else if (hasChildren(row)) focusRow(rows[index + 1]);
				else handled = false;
				break;
			case "ArrowLeft":
				if (hasChildren(row) && !collapsed.has(row.key)) toggle(row.key);
				else focusRow(rows.find((candidate) => candidate.key === ("parentKey" in row ? row.parentKey : undefined)));
				break;
			case "Enter": activate(row); break;
			case " ": select(row); break;
			case "Escape":
				if (selectedKey) closeDetails();
				else handled = false;
				break;
			default: handled = false;
		}
		if (handled) event.preventDefault();
	};
	const roleLabel = (row: SessionRow) => {
		switch (row.node.role) {
			case "orchestrator": return t("shell.orchestrator");
			case "manager": return t("fleet.manager");
			case "worker": return t("settings.models.workerRole");
		}
	};
	const idleUnder = (row: FleetOverviewRow) => idleCounts.get(row.key) ?? 0;
	const rollupText = (rollup: FleetRollup, idle: number) => rollupEntries(rollup, idle, t)
		.map((entry) => `${entry.count} ${entry.label}`)
		.join(", ") || t("fleet.empty");
	const machineLabel = (machineId: string) => machineId === LOCAL_HOST
		? t("remote.thisComputer")
		: hostsById.get(machineId)?.label ?? machineId;
	const otherMachineText = (row: SessionRow) =>
		row.otherMachine ? t("fleet.onMachine", { machine: machineLabel(row.node.machineId) }) : undefined;
	const adoptedParentText = (row: SessionRow) =>
		row.adoptedParent ? t("fleet.spawnedBy", { name: row.adoptedParent.session.title }) : undefined;
	const parentUnavailableText = (row: SessionRow) => {
		switch (row.node.parentUnavailableReason) {
			case undefined: return undefined;
			case "machine-offline": return t("fleet.parentMachineOffline");
			case "machine-unknown": return t("fleet.parentMachineUnknown");
			case "missing": return t("fleet.parentUnavailable");
		}
	};
	const parentName = (node: FleetSessionNode<WorkspaceSession>) => {
		const address = node.parentAddress;
		if (!address) return undefined;
		if (node.parentUnavailable) return `${machineLabel(address.machineId)}/${address.sessionId}`;
		return sessionNames.get(address.machineId)?.get(address.sessionId) ?? address.sessionId;
	};
	const sessionStatus = (row: SessionRow) => row.node.session.displayStatus
		? getDisplayStatusLabel(row.node.session.displayStatus, (key, values) => t(key as MessageKey, values))
		: getSessionStatusView(row.node.session.status, t).label;
	const machineConnectionLabel = (machine: FleetMachineNode<WorkspaceSession>["machine"]) => {
		if (machine.id === LOCAL_HOST) return undefined;
		const host = hostsById.get(machine.id);
		const status = host?.status;
		if (status === "connecting") return t("session.statusChecking");
		if (status === "offline" || !machine.reachable) return t("remote.offline");
		if (remoteReadState(machine.id) === "failed") return t("fleet.stale");
		if (remoteReadState(machine.id) === "pending") return t("session.statusChecking");
		return undefined;
	};
	/** Under its machine's row a branch is a project; the machine's state is said once, on that row. */
	const connectionLabel = (row: HostRow | MachineRow) => {
		if (row.kind === "host") return machineConnectionLabel(row.group.machine);
		return row.project ? undefined : machineConnectionLabel(row.node.machine);
	};
	const unscopedMachineLabel = (host: RemoteHost) => {
		if (host.failureReason === "unauthorized") return t("remote.passwordRejected");
		if (host.status === "connecting") return t("session.statusChecking");
		if (host.status === "offline") return t("remote.offline");
		if (remoteReadState(host.hostId) === "failed") return t("fleet.stale");
		if (remoteReadState(host.hostId) === "pending") return t("session.statusChecking");
		return t("fleet.empty");
	};
	/**
	 * A row counts what is under it only while that is folded away: an open row
	 * has its sessions right beneath it, and repeating their totals on every
	 * ancestor drew the same numbers several times. A row with nothing to open
	 * (an empty project) still says so.
	 */
	const showsCounts = (row: FleetOverviewRow) => !hasChildren(row) || collapsed.has(row.key);
	/** An open session row keeps its own pull requests; folded, it speaks for its workers too. */
	const scmRollupFor = (row: FleetOverviewRow): ScmRollup => {
		if (showsCounts(row)) return scmRollups.get(row.key) ?? emptyScmRollup();
		return row.kind === "session" ? ownScmRollup(row.node.session) : emptyScmRollup();
	};
	const scmRollupText = (row: FleetOverviewRow) => {
		const rollup = scmRollupFor(row);
		return [
			rollup.pullRequests > 0 ? t("fleet.prCount", { count: rollup.pullRequests }) : undefined,
			rollup.checksFailing ? t("pr.card.checksFailing") : undefined,
		].filter(Boolean).join(", ");
	};
	const rowLabel = (row: FleetOverviewRow) => {
		switch (row.kind) {
			case "host": return [
				row.group.machine.name,
				connectionLabel(row),
				showsCounts(row) ? rollupText(row.group.rollup, idleUnder(row)) : undefined,
				scmRollupText(row),
			].filter(Boolean).join(", ");
			case "machine": return [
				row.project?.name ?? row.node.machine.name,
				connectionLabel(row),
				showsCounts(row) ? rollupText(row.node.rollup, idleUnder(row)) : undefined,
				scmRollupText(row),
			].filter(Boolean).join(", ");
			case "session": return [
				row.node.session.title,
				roleLabel(row),
				sessionStatus(row),
				otherMachineText(row),
				adoptedParentText(row),
				row.node.session.isTerminated ? t("fleet.archived") : undefined,
				parentUnavailableText(row),
				showsCounts(row) && rollupOrder.some((zone) => row.node.rollup[zone] > 0) ? rollupText(row.node.rollup, idleUnder(row)) : undefined,
				scmRollupText(row),
			].filter(Boolean).join(", ");
			case "unscoped-machine": return [
				row.host.label,
				unscopedMachineLabel(row.host),
			].join(", ");
		}
	};

	return (
		<section aria-label={t("fleet.title")} className="flex min-h-0 flex-1 flex-col">
			<div className="flex flex-wrap items-center justify-end gap-x-2 gap-y-1 border-b border-border px-3 py-2">
				<div aria-label={t("fleet.states")} className="me-auto flex min-w-0 flex-wrap items-center gap-1" role="group">
					{stateOrder.filter((state) => stateCounts.get(state) || state === stateFilter).map((state) => {
						const view = stateView(state, t);
						return (
							<Button aria-pressed={state === stateFilter} key={state} onClick={() => setStateFilter(state === stateFilter ? undefined : state)} size="sm" variant="quiet">
								<span aria-hidden="true" className={cn("size-1.5 rounded-full", view.dotClassName)} />
								{view.label}
								<span className="tabular-nums text-muted-foreground">{stateCounts.get(state) ?? 0}</span>
							</Button>
						);
					})}
				</div>
				{pageQuery === undefined ? <ToolbarSearch label={t("fleet.search")} onQueryChange={setOwnQuery} persistent query={ownQuery} /> : null}
				<Button aria-pressed={showArchived} onClick={() => setShowArchived((value) => !value)} size="sm" variant="ghost">
					{t("fleet.showArchived")}
				</Button>
			</div>
			{rows.length === 0 ? (
				<p className="p-6 text-sm text-muted-foreground">{t(isNarrowed ? "fleet.noMatches" : "fleet.empty")}</p>
			) : (
				<div aria-label={t("fleet.hierarchy")} className="board-scrollbar min-h-0 flex-1 overflow-y-auto py-1" role="tree">
					{rows.map((row, index) => {
						const expandable = hasChildren(row);
						const expanded = expandable ? !collapsed.has(row.key) : undefined;
						const title = row.kind === "host" ? row.group.machine.name
							: row.kind === "machine" ? row.project?.name ?? row.node.machine.name
								: row.kind === "session" ? row.node.session.title : row.host.label;
						const icon = row.kind === "host" ? machineIcon(row.group.machine.id)
							: row.kind === "machine" ? row.project
								? <Folder aria-hidden="true" className="size-icon-sm" />
								: machineIcon(row.node.machine.id)
								: row.kind === "unscoped-machine" ? <Server aria-hidden="true" className="size-icon-sm" />
									: row.node.role === "orchestrator" ? <Workflow aria-hidden="true" className="size-icon-sm" />
										: row.node.role === "manager" ? <Users aria-hidden="true" className="size-icon-sm" />
											: <Bot aria-hidden="true" className="size-icon-sm" />;
						const selected = row.kind === "session" && row.key === selectedKey;
						return (
							<Fragment key={row.key}>
							<Pressable
								asChild
								onClick={() => select(row)}
								onDoubleClick={row.kind === "session" ? () => openSession(row.node) : undefined}
							>
								<div
									aria-expanded={expanded}
									aria-label={rowLabel(row)}
									aria-level={row.depth}
									aria-selected={row.kind === "session" ? selected : undefined}
									className={cn(
										"flex min-h-9 w-full min-w-0 cursor-default items-center gap-2 pr-3 text-sm hover:bg-interactive-hover/50 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring",
										selected && "bg-interactive-hover hover:bg-interactive-hover",
										row.depth === 1 && index > 0 && "border-t border-border/70",
										row.kind === "host" && "font-medium",
										row.kind === "unscoped-machine" && "text-muted-foreground",
									)}
									onFocus={() => setFocusedKey(row.key)}
									onKeyDown={(event) => handleKeyDown(event, row, index)}
									ref={(element) => {
										if (element) rowRefs.current.set(row.key, element);
										else rowRefs.current.delete(row.key);
									}}
									role="treeitem"
									style={{ paddingLeft: `${rowIndent(row.depth)}px` }}
									tabIndex={activeFocusKey === row.key ? 0 : -1}
								>
									{expandable ? (
										<Button
											aria-label={t(expanded ? "fleet.collapse" : "fleet.expand", { title })}
											className="-ml-1"
											onClick={(event) => {
												event.stopPropagation();
												toggle(row.key);
											}}
											// A double-click on the chevron toggles twice; it must not open the session.
											onDoubleClick={(event) => event.stopPropagation()}
											size="icon-xs"
											tabIndex={-1}
											variant="quiet"
										>
											{expanded ? <ChevronDown /> : <ChevronRight />}
										</Button>
									) : <span aria-hidden="true" className="w-5 shrink-0" />}
									<span className={cn("shrink-0 text-muted-foreground", row.kind === "session" && getSessionStatusView(row.node.session.status, t).className)}>{icon}</span>
									{/* The title keeps part of a narrow row; the status text wraps instead. */}
									<span className="min-w-[30%] flex-1 truncate">{title}</span>
									{row.kind === "host" || row.kind === "machine" ? (
											<span className="flex min-w-0 flex-wrap items-center justify-end gap-x-3 gap-y-1">
												{connectionLabel(row) ? <span className="text-xs text-muted-foreground">{connectionLabel(row)}</span> : null}
												{showsCounts(row) ? <Rollup idle={idleUnder(row)} rollup={row.kind === "host" ? row.group.rollup : row.node.rollup} /> : null}
												<ScmRollupView rollup={scmRollupFor(row)} />
											</span>
										)
										: row.kind === "unscoped-machine" ? (
											<span className="text-xs text-muted-foreground">
												{unscopedMachineLabel(row.host)}
											</span>
										) : (
											<span className="flex min-w-0 flex-wrap items-center justify-end gap-x-3 gap-y-1 text-xs text-muted-foreground">
												<span>{roleLabel(row)} · {sessionStatus(row)}</span>
												{otherMachineText(row) ? <span>{otherMachineText(row)}</span> : null}
												{adoptedParentText(row) ? <span>{adoptedParentText(row)}</span> : null}
												{row.node.session.isTerminated ? <span>{t("fleet.archived")}</span> : null}
												{parentUnavailableText(row) ? <span>{parentUnavailableText(row)}</span> : null}
												{showsCounts(row) && rollupOrder.some((zone) => row.node.rollup[zone] > 0) ? <Rollup idle={idleUnder(row)} rollup={row.node.rollup} /> : null}
												<ScmRollupView rollup={scmRollupFor(row)} />
											</span>
										)}
								</div>
							</Pressable>
							{selected && row.kind === "session" ? (
								<FleetSessionDetails
									className="mb-2 mr-3 mt-1"
									onClose={closeDetails}
									onOpen={() => openSession(row.node)}
									parentName={parentName(row.node)}
									roleLabel={roleLabel(row)}
									session={row.node.session}
									statusLabel={sessionStatus(row)}
									style={{ marginLeft: `${rowIndent(row.depth) + 28}px` }}
								/>
							) : null}
							</Fragment>
						);
					})}
				</div>
			)}
		</section>
	);
}
