import {
	buildFleetTree,
	emptyFleetRollup,
	fleetManagerChoices,
	fleetProjectKey,
	fleetReportsGoTo,
	fleetResultKeys,
	fleetSessionKey,
	fleetState,
	fleetStateOrder,
	fleetTeamKeys,
	flattenFleetSessions,
	followFleetReports,
	getDisplayStatusLabel,
	isFleetSessionArchived,
	limitFleetCollapsePreferences,
	narrowFleet,
	parseFleetCollapsePreferences,
	rememberFleetCollapsePreference,
	resolveFleetCollapsedKeys,
	type AttentionZone,
	type FleetCollapsePreferences,
	type FleetGroupBy,
	type FleetMachineNode,
	type FleetProjectNode,
	type FleetReportLine,
	type FleetRollup,
	type FleetSessionAddress,
	type FleetSessionNode,
	type FleetSessionRole,
	type FleetState,
} from "@aoagents/product-ui";
import { useCallback, useDeferredValue, useEffect, useImperativeHandle, useLayoutEffect, useMemo, useRef, useState, type KeyboardEvent, type MouseEvent as ReactMouseEvent, type ReactNode, type Ref, type RefObject } from "react";
import { flushSync } from "react-dom";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { Activity, Archive, ArrowLeft, Bot, Check, ChevronLeft, ChevronRight, Circle, CircleAlert, CircleHelp, Clock, Folder, GitPullRequest, Monitor, Search, Server, Users, Workflow } from "@/components/app-icons";
import { useCanChangeManagers } from "../hooks/useCanChangeManagers";
import { useCanStartForManagers } from "../hooks/useCanStartForManagers";
import { useUiStore } from "../stores/ui-store";
import { ARCHIVE_ERROR_TOAST_MS, useTerminateSession } from "../hooks/useTerminateSession";
import { fleetReturnConflicts, sessionRollupStatus, stateView, type FleetReturn } from "../hooks/useOpenFleetSession";
import { useFleetListEntries, type FleetListEvents } from "../hooks/useFleetListEntries";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import type { MessageKey } from "../i18n";
import { boardSearchText, boardSearchTokens } from "../lib/board-search";
import { changeSessionManager, type ManagerChange, useManagerChange } from "../lib/change-session-manager";
import { isFleetStackKey, type FleetCanvasDirection, type FleetHeldStacks } from "../lib/fleet-canvas-layout";
import { moveCard, readPositions, writePositions, type Point, type Positions } from "../lib/fleet-positions";
import { scopeFleetTree } from "../lib/fleet-scope";
import { fleetTeams } from "../lib/fleet-team-list";
import { LOCAL_HOST, sessionUiKey } from "../lib/hosts";
import { getSessionStatusView, sessionNeedsInput } from "../lib/session-presentation";
import { cn } from "../lib/utils";
import { canArchiveWorkerSession, CLOUD_PROJECT_KIND, type WorkspaceSession, type WorkspaceSummary } from "../types/workspace";
import { FleetCanvas, type FleetCanvasCard, type FleetCanvasHandle, type FleetMapHandle } from "./FleetCanvas";
import { EmptyState } from "./EmptyState";
import { FleetManagerPicker } from "./FleetManagerPicker";
import { FleetPath, type FleetPathStep } from "./FleetPath";
import { FleetSessionDetails } from "./FleetSessionDetails";
import { FleetTeamList, type FleetTeamEntry, type FleetTeamSection } from "./FleetTeamList";
import { FilterChip, ToolbarSearch } from "./PageToolbar";
import { SessionArchiveDialog, type SessionArchiveChoice } from "./SessionArchiveDialog";
import { Button } from "./ui/button";
import { CloseButton } from "./ui/close-button";
import {
	ContextMenu,
	ContextMenuContent,
	ContextMenuItem,
	ContextMenuLabel,
	ContextMenuSeparator,
	ContextMenuSub,
	ContextMenuSubContent,
	ContextMenuSubTrigger,
	ContextMenuTrigger,
} from "./ui/context-menu";
import { menuFocusReturnTarget } from "./ui/menu-focus";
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
const FLEET_COLLAPSE_STORAGE_KEY = "ao.fleet.branch-state.v1";
const NO_KEYS: ReadonlySet<string> = new Set();

type CardMove = { key: string; from?: Point; savedPlace?: Point; outrankedBy: ReadonlySet<string> };
type Arrangement = { positions: Positions; moves: readonly CardMove[] };
type FleetLayout = FleetCanvasDirection | "mine";

const WHOLE_FLEET = "global";
const savedArrangement = (scope: string) => ({ scope, positions: readPositions(scope), moves: [] as readonly CardMove[], saved: true });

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

function stableSort<Item>(items: readonly Item[], priority: (item: Item) => number): Item[] {
	return items
		.map((item, index) => ({ item, index }))
		.sort((left, right) => priority(left.item) - priority(right.item) || left.index - right.index)
		.map(({ item }) => item);
}

/** Sibling keys in the order Fleet first drew them, by the key of what they sit under. */
type HeldOrder = ReadonlyMap<string, readonly string[]>;
const NOTHING_HELD: HeldOrder = new Map();

/** Siblings Fleet has not drawn yet join the end of their group, the most urgent first; the rest keep their place. */
function orderFleet(
	projects: readonly FleetProjectNode<WorkspaceSession>[],
	held: HeldOrder,
	managers: ReadonlyMap<string, string | undefined>,
	stacks: FleetHeldStacks,
	change: ManagerChange | undefined,
	isRead: (machineId: string) => boolean,
) {
	let drawn = held;
	let changed: Map<string, string | undefined> | undefined;
	let nextStacks = stacks;
	const order = <Node extends { key: string; rollup: FleetRollup; zone?: AttentionZone }>(
		groupKey: string,
		nodes: readonly Node[],
		isNodeRead: (node: Node) => boolean,
	): Node[] => {
		const known = drawn.get(groupKey) ?? [];
		const places = new Map(known.map((key, index) => [key, index]));
		const byUrgency = stableSort(nodes, (node) => attentionPriority(node.rollup, node.zone));
		const joining = byUrgency.filter((node) => !places.has(node.key) && isNodeRead(node));
		if (joining.length) drawn = new Map(drawn).set(groupKey, [...known, ...joining.map((node) => node.key)]);
		return stableSort(byUrgency, (node) => places.get(node.key) ?? known.length);
	};
	const orderSessions = (groupKey: string, nodes: readonly FleetSessionNode<WorkspaceSession>[]): FleetSessionNode<WorkspaceSession>[] => {
		for (const { key, machineId, session } of nodes) {
			const confirmed = change?.sessionId === session.id && (change.hostId ?? LOCAL_HOST) === machineId && change.managerSessionId === session.managerSessionId;
			if (!confirmed && !isRead(machineId)) continue;
			const known = managers.has(key);
			if (known && managers.get(key) === session.managerSessionId) continue;
			(changed ??= new Map(managers)).set(key, session.managerSessionId);
			if (!known || (confirmed && change.undo)) continue;
			const siblings = drawn.get(groupKey);
			if (siblings?.includes(key)) drawn = new Map(drawn).set(groupKey, siblings.filter((id) => id !== key));
			const team = nextStacks.get(groupKey);
			if (team && (team.homes.has(key) || team.order.includes(key))) {
				const homes = new Map(team.homes);
				homes.delete(key);
				nextStacks = new Map(nextStacks).set(groupKey, { ...team, homes, order: team.order.filter((id) => id !== key) });
			}
		}
		return order(groupKey, nodes, (node) => isRead(node.machineId)).map((node) => ({ ...node, children: orderSessions(node.key, node.children) }));
	};
	const ordered = order(WHOLE_FLEET, projects, (project) => project.machines.every(({ machine }) => isRead(machine.id))).map((project) => ({
		...project,
		machines: order(project.key, project.machines, ({ machine }) => isRead(machine.id)).map((machine) => ({
			...machine,
			sessions: orderSessions(machine.key, machine.sessions),
		})),
	}));
	return { projects: ordered, held: drawn, managers: changed ?? managers, stacks: nextStacks };
}

/** For each session with others under it, whether Fleet first drew it as a manager of managers, and what it knew then. */
type HeldTier = { leadsManagers: boolean; heardFrom: ReadonlySet<string> };
type HeldTiers = ReadonlyMap<string, HeldTier>;
const NO_TIERS: HeldTiers = new Map();

/** Two of its sessions each lead at least two, whatever else it started. */
const leadsTwoTeams = (node: FleetSessionNode<WorkspaceSession>) => node.children.filter((child) => child.children.length > 1).length > 1;
/** Most of its sessions lead others. One or two workers with a helper do not make their manager one of these. */
const mostlyLeadsManagers = (node: FleetSessionNode<WorkspaceSession>) => {
	const teams = node.children.filter((child) => child.role === "manager").length;
	return teams > 1 && 2 * teams > node.children.length;
};

/**
 * Decided once, so a session that starts or ends moves no team beside it. What is still on its way from another computer
 * can change the answer, so that waits for all of them, and a no is looked at again when one not heard from before
 * brings sessions.
 */
function findManagersOfManagers(
	projects: readonly FleetProjectNode<WorkspaceSession>[],
	held: HeldTiers,
	isRead: (machineId: string) => boolean,
	answered: readonly string[],
	mayChange: boolean,
): { keys: ReadonlySet<string>; held: HeldTiers } {
	const keys = new Set<string>();
	const joining: [string, HeldTier][] = [];
	const visit = (node: FleetSessionNode<WorkspaceSession>) => {
		if (!node.children.length) return;
		const known = held.get(node.key);
		const machineIds = [node, ...node.children, ...node.children.flatMap((child) => child.children)].map(({ machineId }) => machineId);
		const firstHeard = answered.filter((machineId) => !known?.heardFrom.has(machineId));
		const isHeld = known && (known.leadsManagers || !firstHeard.some((machineId) => machineIds.includes(machineId)));
		const isCertain = leadsTwoTeams(node);
		const leadsManagers = isHeld ? known.leadsManagers : isCertain || mostlyLeadsManagers(node);
		if (leadsManagers) keys.add(node.key);
		const isSettled = (isCertain || !mayChange) && machineIds.every(isRead);
		if (isSettled && (!known || firstHeard.length)) {
			joining.push([node.key, { leadsManagers, heardFrom: new Set([...(known?.heardFrom ?? []), ...answered, ...machineIds]) }]);
		}
		node.children.forEach(visit);
	};
	for (const project of projects) for (const machine of project.machines) machine.sessions.forEach(visit);
	return { keys, held: joining.length ? new Map([...held, ...joining]) : held };
}

const fleetHostKey = (machineId: string): string => JSON.stringify(["host", machineId]);

/** This computer first, then saved hosts in their saved order, then any machine that is not saved. */
function hostRank(machineId: string, hostOrder: readonly string[]): number {
	if (machineId === LOCAL_HOST) return -1;
	const index = hostOrder.indexOf(machineId);
	return index < 0 ? hostOrder.length : index;
}

const machineIcon = (machineId: string) => machineId === LOCAL_HOST
	? <Monitor aria-hidden="true" className="size-icon-md" />
	: <Server aria-hidden="true" className="size-icon-md" />;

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

/** What a roll-up says, in order: idle sessions are taken out of Working and counted on their own. */
function rollupEntries(rollup: FleetRollup, idle: number, t: TFunction): RollupEntry[] {
	const count = (state: FleetState) => state === "idle" ? idle : state === "working" ? rollup.working - idle : rollup[state];
	return fleetStateOrder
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

function archivedAsContext(projects: FleetProjectNode<WorkspaceSession>[]) {
	const live = narrowFleet(projects, (node) => !isFleetSessionArchived(node.session));
	if (!live.leadIns.size) return { projects, leadIns: live.leadIns };
	const recounted = new Map(live.projects.map((project) => [project.key, project]));
	return {
		leadIns: live.leadIns,
		// Narrowing drops a machine with no sessions; this view keeps it.
		projects: projects.map((project) => {
			const counted = recounted.get(project.key);
			if (!counted) return project;
			const machines = new Map(counted.machines.map((machine) => [machine.key, machine]));
			return { ...counted, machines: project.machines.map((machine) => machines.get(machine.key) ?? machine) };
		}),
	};
}

/** Only its workers' reports still matter: "Reports to" would read as if it sent some itself. */
const isClosedManager = ({ role, session }: FleetSessionNode<WorkspaceSession>): boolean => role === "manager" && isFleetSessionArchived(session);

function hasChildren(row: FleetOverviewRow): boolean {
	switch (row.kind) {
		case "host": return row.group.branches.length > 0;
		case "machine": return row.node.sessions.length > 0;
		case "session": return row.node.children.length > 0;
		case "unscoped-machine": return false;
	}
}

type MenuChoice = {
	value: string;
	label: string;
	/** Tells two choices with one label apart. */
	detail?: string;
	count?: number;
};

/** Keeps a row's width whether or not it is the chosen one. */
function MenuCheck({ checked }: { checked: boolean }) {
	return (
		<span className="flex size-icon-sm shrink-0 items-center justify-center">
			{checked ? <Check aria-hidden="true" className="size-icon-sm" /> : null}
		</span>
	);
}

function MenuChoices({ label, value, choices, onChoose }: {
	label: string;
	value: string;
	choices: readonly MenuChoice[];
	onChoose: (value: string) => void;
}) {
	const current = choices.find((choice) => choice.value === value);
	return (
		<ContextMenuSub>
			<ContextMenuSubTrigger>
				<span className="flex-1 whitespace-nowrap">{label}</span>
				<span className="max-w-32 truncate text-passive">{current?.label}</span>
			</ContextMenuSubTrigger>
			<ContextMenuSubContent aria-label={label} className="max-h-(--radix-context-menu-content-available-height)! max-w-72 overflow-y-auto!" collisionPadding={8}>
				{choices.map((choice) => (
					<ContextMenuItem aria-checked={choice.value === value} key={choice.value} onSelect={() => onChoose(choice.value)} role="menuitemradio">
						<span className="flex min-w-0 flex-1 flex-col">
							<span className="truncate">{choice.label}</span>
							{choice.detail ? <span className="truncate text-xs text-passive">{choice.detail}</span> : null}
						</span>
						{choice.count === undefined ? null : <span className="tabular-nums text-passive">{choice.count}</span>}
						<MenuCheck checked={choice.value === value} />
					</ContextMenuItem>
				))}
			</ContextMenuSubContent>
		</ContextMenuSub>
	);
}

type FleetResult = {
	key: string;
	state: FleetState;
	title: string;
	/** Everything known of the session, for a screen reader. The card shows only part of it. */
	label: string;
	/** Who the session reports to, or its role. */
	lead: string;
	/** `lead` is a name somebody gave, so it can be of any length. */
	leadIsName: boolean;
	/** Its status, when that is not the one its group stands for, and what else the group does not say. */
	notes: string[];
	/** It waits for an answer or an approval, not for a fix. */
	asks: boolean;
	alert?: string;
	/** The machine it runs on and why that cannot be read. */
	place: string;
};

/** The status each group stands for, so a card in it need not repeat it. */
const GROUP_STATUS: Record<FleetState, Pick<WorkspaceSession, "status" | "displayStatus">> = {
	action: { status: "needs_input", displayStatus: "Needs input" },
	merge: { status: "mergeable", displayStatus: "Mergeable" },
	pending: { status: "review_pending", displayStatus: "Awaiting review" },
	working: { status: "working", displayStatus: "Working" },
	idle: { status: "idle", displayStatus: "Idle" },
	done: { status: "terminated", displayStatus: "Terminated" },
};

function hasStatus(session: WorkspaceSession, { status, displayStatus }: Pick<WorkspaceSession, "status" | "displayStatus">): boolean {
	return session.displayStatus ? session.displayStatus === displayStatus : session.status === status;
}

/** The map itself, which a press on its empty part leaves the keyboard on, and none of its cards. */
const isBareMap = (element: Element) => element.matches('[role="tree"]');

/** Its status already says that checks fail. */
function namesFailingChecks(session: WorkspaceSession): boolean {
	return hasStatus(session, { status: "ci_failed", displayStatus: "CI failing" }) || session.displayStatus === "Fixing CI failures";
}

/** Its own pull requests, without failing checks that its status already names. */
function unsaidScmRollup(session: WorkspaceSession): ScmRollup {
	const own = ownScmRollup(session);
	return { ...own, checksFailing: own.checksFailing && !namesFailingChecks(session) };
}

const GROUP_ICON: Record<FleetState, { icon: typeof Circle; className: string }> = {
	action: { icon: CircleAlert, className: "text-status-needs-you" },
	merge: { icon: GitPullRequest, className: "text-status-ready" },
	pending: { icon: Clock, className: "text-status-in-review" },
	working: { icon: Activity, className: "text-status-working" },
	idle: { icon: Circle, className: "text-status-idle" },
	done: { icon: Archive, className: "text-status-terminated" },
};

function ResultIcon({ result }: { result: FleetResult }) {
	const { icon, className } = GROUP_ICON[result.state];
	const Icon = result.asks ? CircleHelp : icon;
	return <Icon aria-hidden="true" className={cn("mt-0.5 size-icon-sm shrink-0", className)} />;
}

/** Who the session reports to and its status. A long name is cut to what the words after it leave, and those are never cut. */
function ResultLine({ result: { lead, leadIsName, notes, alert } }: { result: FleetResult }) {
	const phrases = alert ? [...notes, alert] : notes;
	const colorOf = (index: number) => (index === notes.length ? "text-destructive" : undefined);
	// Each dot belongs to the word before it, so that no line begins with one.
	const dotBefore = (index: number) => (index < phrases.length ? <span className={cn("whitespace-pre", colorOf(index))}>{" · "}</span> : null);
	return (
		<span className={cn("text-xs text-muted-foreground", leadIsName && "flex flex-wrap")}>
			{/* A name asks for a few letters only, then grows into the room that is left on its line. */}
			<span className="max-w-max grow basis-11 truncate">{lead}</span>
			{dotBefore(0)}
			{phrases.flatMap((phrase, index) => {
				// Beside a name each word is an item of its own, so the words wrap as in a sentence.
				const words = leadIsName ? phrase.split(/(?<= )/) : [phrase];
				return words.map((word, position) => (
					<span className={cn(leadIsName && "whitespace-break-spaces", colorOf(index))} key={`${index}-${position}`}>
						{word}
						{position === words.length - 1 ? dotBefore(index + 1) : null}
					</span>
				));
			})}
		</span>
	);
}

/** The card of the nearest row above or below, closest to straight up or down. */
function cardInNextRow(cards: ReadonlyMap<string, HTMLElement>, key: string, direction: 1 | -1): string | undefined {
	const from = cards.get(key)?.getBoundingClientRect();
	if (!from) return undefined;
	return [...cards]
		.map(([candidate, element]) => {
			const { top, left } = element.getBoundingClientRect();
			return { key: candidate, down: (top - from.top) * direction, across: Math.abs(left - from.left) };
		})
		.filter(({ down }) => down > 0)
		.sort((a, b) => a.down - b.down || a.across - b.across)[0]?.key;
}

/** How far the second click of a double-click may be from the first. Past it, the pointer dragged something. */
const DOUBLE_CLICK_REACH = 8;

type MachineLine = { machineId: string; text: string };

/** By status: the same matches as the map, as cards under their state with who each reports to. */
function FleetStatusList({ results, viewKey, otherMachines, selectedKey, ref, ...events }: FleetListEvents & {
	results: readonly FleetResult[];
	/** Changes when the person changes which sessions are listed. */
	viewKey: string;
	/** Saved machines with no sessions cached, said here as the map says them. */
	otherMachines: readonly MachineLine[];
	selectedKey?: string;
	ref?: Ref<FleetCanvasHandle>;
}) {
	const { t } = useTranslation();
	const windowRef = useRef<HTMLDivElement>(null);
	/** The card just picked or put back, where it stood before the details took or gave back their room. */
	const held = useRef<{ card: HTMLElement; top: number; width: number }>(undefined);
	const holdHeight = (card: HTMLElement) => {
		if (windowRef.current) held.current = { card, top: card.getBoundingClientRect().top, width: windowRef.current.clientWidth };
	};
	useLayoutEffect(() => {
		const from = held.current;
		held.current = undefined;
		const list = windowRef.current;
		// Without a new width there are no new columns, and nothing has moved.
		if (!from || !list || list.clientWidth === from.width) return;
		list.scrollTop += from.card.getBoundingClientRect().top - from.top;
		from.card.scrollIntoView({ block: "nearest" });
	}, [selectedKey]);
	const entryProps = useFleetListEntries({ keys: results.map((result) => result.key), viewKey, keyInNextRow: cardInNextRow, onHold: holdHeight, ref, ...events });
	return (
		<div className="@container min-h-0 flex-1 overflow-y-auto p-3" ref={windowRef}>
			{fleetStateOrder.map((state) => {
				const entries = results.filter((result) => result.state === state);
				if (!entries.length) return null;
				const view = stateView(state, t);
				return (
					<section className="mb-5" key={state}>
						<h3 className="flex items-center gap-1.5 px-1 pb-2 text-xs text-muted-foreground">
							<span aria-hidden="true" className={cn("size-1.5 rounded-full", view.dotClassName)} />
							{`${view.label} · ${entries.length}`}
						</h3>
						<ul className="grid grid-cols-1 gap-3 @md:grid-cols-2 @2xl:grid-cols-3 @4xl:grid-cols-4">
							{entries.map((result) => (
								<li className="min-w-0" key={result.key}>
									<Pressable
										aria-label={result.label}
										aria-pressed={result.key === selectedKey}
										className={cn(
											"flex h-full w-full min-w-0 items-start gap-2.5 rounded-lg border border-border bg-surface px-3 py-2.5 text-control hover:bg-interactive-hover focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring",
											result.key === selectedKey && "border-logo-accent-text bg-logo-accent-text/10 hover:bg-logo-accent-text/10",
										)}
										{...entryProps(result.key)}
									>
										<ResultIcon result={result} />
										<span className="flex min-w-0 flex-1 flex-col">
											<span className="truncate font-medium">{result.title}</span>
											<ResultLine result={result} />
											{result.place ? <span className="text-xs text-muted-foreground">{result.place}</span> : null}
										</span>
										<ChevronRight aria-hidden="true" className="size-icon-sm shrink-0 self-center text-muted-foreground" />
									</Pressable>
								</li>
							))}
						</ul>
					</section>
				);
			})}
			{otherMachines.map(({ machineId, text }) => <p className="px-2 py-1 text-xs text-muted-foreground" key={machineId}>{text}</p>)}
		</div>
	);
}

export type FleetOverviewHandle = { openSearch: () => void };

/** A session as Fleet draws it: its parent is who it is drawn under. */
type FleetSession = WorkspaceSession & FleetReportLine & {
	startedBy?: FleetSessionAddress;
	source: WorkspaceSession;
};

/** An orchestrator reports to nobody, a closed session no more, and a cloud session to its own service. */
const canHaveManager = (session: WorkspaceSession) =>
	session.kind !== "orchestrator" && !session.cloud && !isFleetSessionArchived(session);

/** `short` is for a card on the map, where an ID after "Orchestrator" does not fit. */
type SessionName = { name: string; short: string; archived: boolean };

/** A session as the shared rules about managers read it. */
const reportingSession = (session: WorkspaceSession) => ({ ...session, activity: session.activity?.state });

/** The sessions of one project on one computer, each under who it reports to. */
function fleetSessions(workspace: WorkspaceSummary, localHostId: string | undefined): FleetSession[] {
	const sessions = workspace.sessions.map((source) => {
		// Lineage names this computer by its daemon host ID; the tree names it LOCAL_HOST.
		const parentHostId = localHostId && source.parentHostId === localHostId ? LOCAL_HOST : source.parentHostId;
		return { ...source, parentHostId, rollupStatus: sessionRollupStatus(source), source };
	});
	const reporting = followFleetReports(sessions.map(reportingSession));
	return sessions.map((session, index) => {
		const { parentHostId, parentSessionId, reportsToId } = reporting[index]!;
		return {
			...session,
			startedBy: session.parentSessionId
				? { machineId: session.parentHostId || (workspace.hostId ?? LOCAL_HOST), sessionId: session.parentSessionId }
				: undefined,
			parentHostId,
			parentSessionId,
			reportsToId,
		};
	});
}

/**
 * Machines with live work in this project or team, whatever machine each session runs on. Read from
 * everything cached, so a machine whose own sessions are kept off the map is still found by its ID.
 */
function machinesWithWork(
	{ localWorkspaces, remoteWorkspaces, localHostId, scope, teamKey }: {
		localWorkspaces: readonly WorkspaceSummary[];
		remoteWorkspaces: readonly WorkspaceSummary[];
		localHostId?: string;
		scope?: { projectId: string; machineId: string };
		teamKey?: string;
	},
): ReadonlySet<string> {
	const cached = [
		...localWorkspaces.map((workspace) => ({ workspace, machineId: LOCAL_HOST })),
		...remoteWorkspaces.flatMap((workspace) => workspace.hostId ? [{ workspace, machineId: workspace.hostId }] : []),
	].filter(({ workspace }) => workspace.kind !== CLOUD_PROJECT_KIND);
	// Every machine counts as reachable here, so lineage is followed through one that is not.
	const machine = (id: string) => ({ id, name: id, reachable: true });
	const tree = buildFleetTree(cached.map(({ workspace, machineId }) => ({
		project: { id: workspace.id, name: workspace.name },
		machine: machine(machineId),
		sessions: fleetSessions(workspace, localHostId),
	})));
	const { projects } = scope
		? scopeFleetTree(tree, { project: { id: scope.projectId, name: scope.projectId }, machine: machine(scope.machineId) })
		: { projects: tree };
	const team = teamKey ? fleetTeamKeys(projects, teamKey) : undefined;
	const machines = new Set<string>();
	const visit = (node: FleetSessionNode<WorkspaceSession>) => {
		if ((!team || team.has(node.key)) && !isFleetSessionArchived(node.session)) machines.add(node.machineId);
		node.children.forEach(visit);
	};
	for (const project of projects) for (const { sessions } of project.machines) sessions.forEach(visit);
	return machines;
}

/** Mounted only while it asks; the archive goes on without it. */
function FleetArchiveDialog({ session, failureToast, onClose }: { session: WorkspaceSession; failureToast: boolean; onClose: () => void }) {
	const { t } = useTranslation();
	const { mutateAsync } = useTerminateSession();
	const archive = async ({ deleteArtifacts }: SessionArchiveChoice) => {
		onClose();
		try {
			await mutateAsync({ ...session, deleteArtifacts });
		} catch (error) {
			if (!failureToast) return;
			useUiStore.getState().showGlobalToast(t("shell.couldNotArchiveNamed", { name: session.title }), error instanceof Error ? error.message : undefined, {
				tone: "error",
				dismissible: true,
				durationMs: ARCHIVE_ERROR_TOAST_MS,
				dedupeKey: `archive-failed:${sessionUiKey(session.id, session.hostId)}`,
			});
		}
	};
	return (
		<SessionArchiveDialog
			// Archive can be the menu's first item, where Enter used to open search.
			initialFocus="cancel"
			onConfirm={(choice) => void archive(choice)}
			onOpenChange={(open) => { if (!open) onClose(); }}
			open
			session={session}
		/>
	);
}

export function FleetOverview({
	archiveFailureToast = false,
	localHostId,
	localWorkspaces,
	localWorkspacesLoaded = true,
	localWorkspacesFailed = false,
	remoteWorkspaces = [],
	remoteHosts = [],
	remoteHostsLoaded = true,
	remoteHostsFailed = false,
	remoteFailedHostIds,
	remoteLoadedProjectHostIds,
	remoteLoadedSessionHostIds,
	remoteProjectFailed = false,
	onOpen,
	returnTo,
	onReturnTaken,
	scope,
	query: pageQuery,
	onQueryChange,
	searchInputRef,
	ref,
}: {
	/**
	 * The page's own search text. A page with its own search (a project's board)
	 * hands over the text and its setter, so both views keep one query.
	 */
	query?: string;
	onQueryChange?: (query: string) => void;
	/** Lets the page's find shortcut see whether Fleet's field has focus. */
	searchInputRef?: RefObject<HTMLInputElement | null>;
	ref?: Ref<FleetOverviewHandle>;
	/**
	 * Show one project on one machine (a project's own Fleet tab). The whole
	 * fleet is still built so cross-machine lineage resolves, then only the
	 * project with exactly this ID on exactly this machine is drawn.
	 */
	scope?: { projectId: string; machineId: string };
	/** For a page that does not report refused archives itself, as a project's page does. */
	archiveFailureToast?: boolean;
	/** This computer's stable daemon host ID, used by remote rows to address local parents. */
	localHostId?: string;
	localWorkspaces: readonly WorkspaceSummary[];
	localWorkspacesLoaded?: boolean;
	localWorkspacesFailed?: boolean;
	remoteWorkspaces?: readonly WorkspaceSummary[];
	remoteHosts?: readonly RemoteHost[];
	/** The list of saved machines has been read; until then remoteHosts may be missing some. */
	remoteHostsLoaded?: boolean;
	remoteHostsFailed?: boolean;
	remoteFailedHostIds?: readonly string[];
	remoteLoadedProjectHostIds?: readonly string[];
	remoteLoadedSessionHostIds?: readonly string[];
	remoteProjectFailed?: boolean;
	onOpen: (session: WorkspaceSession, hostId?: string, origin?: FleetReturn) => void;
	returnTo?: FleetReturn;
	onReturnTaken?: (place: "here" | "elsewhere") => void;
}) {
	const { t } = useTranslation();
	const [collapsePreferences, setCollapsePreferences] = useState<FleetCollapsePreferences>(readCollapsePreferences);
	const [showArchived, setShowArchived] = useState(returnTo?.showArchived ?? false);
	const [selectedKey, setSelectedKey] = useState<string>();
	const [openedOnKey, setOpenedOnKey] = useState<string>();
	const [pendingReturn, setPendingReturn] = useState(returnTo);
	const [revealKey, setRevealKey] = useState<string>();
	const [ownQuery, setOwnQuery] = useState("");
	const query = pageQuery ?? ownQuery;
	const setQuery = onQueryChange ?? setOwnQuery;
	const deferredQuery = useDeferredValue(query);
	const [searchOpen, setSearchOpen] = useState(false);
	// Text carried over from the board opens the field, which then stays until it is closed.
	if (query !== "" && !searchOpen) setSearchOpen(true);
	const [stateFilter, setStateFilter] = useState<FleetState>();
	const [teamKey, setTeamKey] = useState<string>();
	const [groupBy, setGroupBy] = useState<FleetGroupBy>(returnTo?.groupBy ?? "manager");
	const [direction, setDirection] = useState<FleetCanvasDirection>(returnTo?.layout === "right" ? "right" : "down");
	const [showsMine, setShowsMine] = useState(returnTo?.layout === "mine");
	// Folds made while the tree is narrowed last only as long as that search and state do.
	const [foldsWhileNarrowed, setFoldsWhileNarrowed] = useState({ narrowedBy: "", keys: NO_KEYS });
	const [temporaryOpenKeys, setTemporaryOpenKeys] = useState<ReadonlySet<string>>(NO_KEYS);
	const detailsTitleRef = useRef<HTMLHeadingElement>(null);
	const titleTakesFocus = useRef(false);
	const shownPick = useRef<{ key: string; parentKey: string }>(undefined);
	const lostPick = useRef<{ key: string; parentKey: string }>(undefined);
	const focusedPick = useRef<{ key: string; parentKey: string; element: HTMLElement }>(undefined);
	const detachPick = (key: string, element: HTMLElement) => {
		const picked = shownPick.current;
		if (picked?.key === key && element.contains(document.activeElement)) focusedPick.current = { ...picked, element };
		else if (focusedPick.current?.element === element) focusedPick.current = undefined;
	};
	// The last session the keyboard was on, in either view. It outlives a view that a filter empties.
	const reachedKey = useRef<string>(undefined);
	const reach = (key: string) => {
		reachedKey.current = key;
	};
	const mapRef = useRef<HTMLDivElement>(null);
	const [panelOverlays, setPanelOverlays] = useState(false);
	const detailsRef = useCallback((panel: HTMLElement | null) => {
		if (!panel) return;
		// The panel's own breakpoint decides whether it stands beside the map or over it.
		const measure = () => setPanelOverlays(getComputedStyle(panel).position === "absolute");
		measure();
		const observer = new ResizeObserver(measure);
		observer.observe(panel);
		// Runs as the panel leaves, while what had the keyboard is still in it.
		return () => {
			observer.disconnect();
			setPanelOverlays(false);
			if (panel.contains(document.activeElement)) lostPick.current = shownPick.current;
		};
	}, []);
	const canvasRef = useRef<FleetMapHandle>(null);
	const frameRef = useRef<HTMLDivElement>(null);
	// The same width at which the panel's own breakpoint puts it beside the view.
	const [fitsBeside, setFitsBeside] = useState(false);
	useLayoutEffect(() => {
		const frame = frameRef.current!;
		const measure = () => setFitsBeside(frame.clientWidth > 720);
		measure();
		const observer = new ResizeObserver(measure);
		observer.observe(frame);
		return () => observer.disconnect();
	}, []);
	const listRef = useRef<FleetCanvasHandle>(null);
	const emptyRef = useRef<HTMLDivElement>(null);
	const ownSearchRef = useRef<HTMLInputElement>(null);
	const searchRef = searchInputRef ?? ownSearchRef;
	const searchRequested = useRef(false);
	/** The session whose card or row the menu was opened on, and what it offered then: an open menu does not grow. */
	const [menu, setMenu] = useState<{ key: string; change: boolean; start: boolean; archive: boolean }>();
	const pickerRequested = useRef<string>(undefined);
	/** Whose manager is being chosen, and the button that asked; without one the keyboard returns to the card. */
	const [picking, setPicking] = useState<{ key: string; button?: HTMLElement }>();
	const archiveRequested = useRef<string>(undefined);
	const [archivingKey, setArchivingKey] = useState<string>();
	/** The card the archive was asked from, until the keyboard has a place without it. */
	const archivedFrom = useRef<{ key: string; card: Element | null }>(undefined);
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
	// Refusing access erases what was saved from a machine, so it stays unread until its lists load again.
	const [unreadSinceRefusal, setUnreadSinceRefusal] = useState(NO_KEYS);
	const stillUnread = [...hostsById].filter(([hostId, { status }]) => refusedHostIds.has(hostId)
		|| (unreadSinceRefusal.has(hostId) && (status !== "connected" || remoteReadState(hostId) !== "ready"))).map(([hostId]) => hostId);
	if (stillUnread.length !== unreadSinceRefusal.size || stillUnread.some((hostId) => !unreadSinceRefusal.has(hostId))) {
		setUnreadSinceRefusal(new Set(stillUnread));
	}
	const machinePending = (machineId: string) => {
		if (machineId === LOCAL_HOST) return !localWorkspacesLoaded;
		const host = hostsById.get(machineId);
		if (!host) return !localHostId;
		return host.status === "connecting" || (host.status === "connected" && remoteReadState(machineId) === "pending");
	};
	const machineAnswered = (machineId: string) => machineId === LOCAL_HOST
		? localWorkspacesLoaded
		: hostsById.get(machineId)?.status === "connected" && remoteReadState(machineId) === "ready";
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
		return { scopes, projects: buildFleetTree(scopes, { showArchived, knownMachines }) };
	}, [hostsById, localHostId, localWorkspaces, showArchived, t, visibleRemoteWorkspaces]);
	// A filter or fold only hides the picked session; it is unpicked once it has left the fleet.
	const sessionsByKey = useMemo(
		() => new Map(fleet.scopes.flatMap(({ project, machine, sessions }) =>
			sessions.map((session) => [fleetSessionKey(project.id, machine.id, session.id), session] as const))),
		[fleet],
	);
	const machinesWithSessions = useMemo(
		() => new Set(fleet.scopes.flatMap(({ machine, sessions }) => sessions.length ? [machine.id] : [])),
		[fleet],
	);
	if (selectedKey && !sessionsByKey.has(selectedKey)) setSelectedKey(undefined);
	// A filter or fold keeps the focused team; a manager that left the fleet cannot.
	if (teamKey && !sessionsByKey.has(teamKey)) setTeamKey(undefined);
	const scopeProjectId = scope?.projectId;
	const scopeMachineId = scope?.machineId;
	const scoped = scopeProjectId !== undefined && scopeMachineId !== undefined;
	const { projects: unorderedProjects, adoptedParents } = useMemo(() => {
		if (!scoped) return { projects: fleet.projects, adoptedParents: new Map<string, FleetSessionNode<WorkspaceSession>>() };
		const target = fleet.scopes.find((candidate) => candidate.project.id === scopeProjectId && candidate.machine.id === scopeMachineId) ?? {
			project: { id: scopeProjectId, name: scopeProjectId },
			machine: {
				id: scopeMachineId,
				name: scopeMachineId === LOCAL_HOST ? t("remote.thisComputer") : hostsById.get(scopeMachineId)?.label ?? scopeMachineId,
				reachable: scopeMachineId === LOCAL_HOST || hostsById.get(scopeMachineId)?.status !== "offline",
			},
		};
		return scopeFleetTree(fleet.projects, target);
	}, [fleet, hostsById, scoped, scopeMachineId, scopeProjectId, t]);
	/** Those with a session drawn here, whatever a search leaves of them. A project's board gets the whole fleet, only to look up who started what. */
	const managedProjects = useMemo(() => {
		const drawn = new Set(unorderedProjects.flatMap((project) => project.machines)
			.flatMap(({ sessions }) => flattenFleetSessions(sessions, NO_KEYS))
			.map(({ node }) => fleetProjectKey(node.projectId, node.machineId)));
		return fleet.scopes.flatMap(({ project, machine, sessions }) => {
			const key = fleetProjectKey(project.id, machine.id);
			const hostId = machine.id === LOCAL_HOST ? undefined : machine.id;
			const session = drawn.has(key) ? sessions.find(({ source }) => canHaveManager(source)) : undefined;
			if (!session || (hostId && (hostsById.get(hostId)?.status !== "connected" || refusedHostIds.has(hostId)))) return [];
			return [{ key, projectId: project.id, hostId, sessionId: session.id }];
		});
	}, [fleet, hostsById, refusedHostIds, unorderedProjects]);
	const changeable = useCanChangeManagers(managedProjects);
	const startsForManagers = useCanStartForManagers(useMemo(() => [...new Set(managedProjects.map(({ hostId }) => hostId ?? LOCAL_HOST))], [managedProjects]));
	const { change: managerChange, changing } = useManagerChange();
	const [followedChange, setFollowedChange] = useState(managerChange);
	const confirmedChange = managerChange !== followedChange ? managerChange : undefined;
	const [heldOrder, setHeldOrder] = useState(NOTHING_HELD);
	const [heldManagers, setHeldManagers] = useState<ReadonlyMap<string, string | undefined>>(new Map());
	const [heldStacks, setHeldStacks] = useState<FleetHeldStacks>(new Map());
	// What was saved from a machine may be old, so its cards are held only once it has answered.
	const unreadMachineIds = JSON.stringify([LOCAL_HOST, ...hostsById.keys()].filter(machinePending));
	const { projects: allProjects, held: nextHeldOrder, managers: nextManagers, stacks: nextStacks } = useMemo(() => {
		const unreadIds = new Set(JSON.parse(unreadMachineIds) as string[]);
		return orderFleet(unorderedProjects, heldOrder, heldManagers, heldStacks, confirmedChange, (machineId) => !unreadIds.has(machineId));
	}, [heldOrder, heldManagers, heldStacks, confirmedChange, unorderedProjects, unreadMachineIds]);
	if (nextHeldOrder !== heldOrder) setHeldOrder(nextHeldOrder);
	if (nextManagers !== heldManagers) setHeldManagers(nextManagers);
	if (nextStacks !== heldStacks) setHeldStacks(nextStacks);
	// Searched as the board searches: every word, in a session's title, ID, branch, PR numbers or project.
	const searchWords = boardSearchTokens(query ? deferredQuery : "").join(" ");
	const teamKeys = useMemo(() => teamKey ? fleetTeamKeys(allProjects, teamKey) : undefined, [allProjects, teamKey]);
	const isNarrowed = Boolean(teamKey || stateFilter || searchWords);
	const narrowedBy = isNarrowed ? JSON.stringify([teamKey ?? "", stateFilter ?? "", searchWords]) : "";
	const positionScope = scoped ? fleetProjectKey(scopeProjectId, scopeMachineId) : WHOLE_FLEET;
	const [mine, setMine] = useState(() => savedArrangement(positionScope));
	if (mine.scope !== positionScope) setMine(savedArrangement(positionScope));
	const layout: FleetLayout = showsMine && mine.positions.size ? "mine" : direction;
	const arrangementKey = (shown: FleetLayout) => JSON.stringify([positionScope, narrowedBy, groupBy, shown]);
	const [temporary, setTemporary] = useState<Arrangement & { view: string }>();
	if (temporary && temporary.view !== arrangementKey(layout)) setTemporary(undefined);
	const arrangement: Arrangement | undefined = isNarrowed ? temporary : layout === "mine" ? mine : undefined;
	const movable = groupBy === "manager" && (isNarrowed || layout === "mine" || !mine.positions.size);
	const [notice, setNotice] = useState<{ text: string; view: string; id: number }>();
	const { projects: visibleProjects, leadIns } = useMemo(() => {
		if (!teamKeys && !stateFilter && !searchWords) {
			return showArchived ? { projects: allProjects, leadIns: NO_KEYS } : archivedAsContext(allProjects);
		}
		const words = searchWords ? searchWords.split(" ") : [];
		return narrowFleet(allProjects, (node) => {
			if (!showArchived && isFleetSessionArchived(node.session)) return false;
			if (teamKeys && !teamKeys.has(node.key)) return false;
			if (stateFilter && fleetState(node) !== stateFilter) return false;
			const text = words.length ? `${boardSearchText(node.session)}\n${node.session.workspaceName.toLowerCase()}` : "";
			return words.every((word) => text.includes(word));
		});
	}, [allProjects, searchWords, showArchived, stateFilter, teamKeys]);
	// Held until the person changes what is shown, which arranges the map anew. By status keeps the map as it was.
	const tiersView = JSON.stringify([scopeMachineId, scopeProjectId, layout, narrowedBy, showArchived]);
	const [heldTiers, setHeldTiers] = useState({ view: tiersView, held: NO_TIERS });
	const tiersInView = heldTiers.view === tiersView ? heldTiers.held : NO_TIERS;
	const answeredMachineIds = JSON.stringify([LOCAL_HOST, ...hostsById.keys()].filter(machineAnswered));
	// Until the list of computers, their sessions and the ID they know this one by are read, sessions can be missing.
	const sessionsMayArrive = !remoteHostsLoaded || unreadMachineIds !== "[]" || (remoteHosts.length > 0 && !localHostId);
	const { keys: managersOfManagers, held: nextHeldTiers } = useMemo(() => {
		const unreadIds = new Set(JSON.parse(unreadMachineIds) as string[]);
		return findManagersOfManagers(visibleProjects, tiersInView, (machineId) => !unreadIds.has(machineId), JSON.parse(answeredMachineIds) as string[], sessionsMayArrive);
	}, [answeredMachineIds, sessionsMayArrive, tiersInView, unreadMachineIds, visibleProjects]);
	if (heldTiers.view !== tiersView || nextHeldTiers !== tiersInView) setHeldTiers({ view: tiersView, held: nextHeldTiers });
	// Every change of team, search or state starts with the whole tree open, a return to an earlier one included.
	if (foldsWhileNarrowed.narrowedBy !== narrowedBy) setFoldsWhileNarrowed({ narrowedBy, keys: NO_KEYS });
	const narrowedFolds = foldsWhileNarrowed.narrowedBy === narrowedBy ? foldsWhileNarrowed.keys : NO_KEYS;
	// The menu counts the whole team, whatever else is chosen, so its numbers stay put.
	const { stateCounts, managers, sessionTotal } = useMemo(() => {
		const stateCounts = new Map<FleetState, number>();
		const managers: FleetSessionNode<WorkspaceSession>[] = [];
		let sessionTotal = 0;
		const visit = (node: FleetSessionNode<WorkspaceSession>) => {
			if (node.role === "manager") managers.push(node);
			if ((showArchived || !isFleetSessionArchived(node.session)) && (!teamKeys || teamKeys.has(node.key))) {
				const state = fleetState(node);
				stateCounts.set(state, (stateCounts.get(state) ?? 0) + 1);
				sessionTotal += 1;
			}
			node.children.forEach(visit);
		};
		for (const project of allProjects) for (const machine of project.machines) machine.sessions.forEach(visit);
		return { stateCounts, managers, sessionTotal };
	}, [allProjects, showArchived, teamKeys]);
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
	const foldedKeys = useMemo(() => {
		// While narrowed, every branch is open so the matches show; saved folds come back after.
		if (isNarrowed) return narrowedFolds;
		const keys = resolveFleetCollapsedKeys(visibleProjects, collapsePreferences);
		// The top of the tree starts open whatever its size: machines, their projects
		// and top sessions. Only deeper large branches start folded, and a person's
		// own choice always wins.
		for (const group of hostGroups) {
			if (collapsePreferences[group.key]) keys.add(group.key);
		}
		for (const project of visibleProjects) {
			for (const machine of project.machines) {
				for (const key of [machine.key, ...machine.sessions.map((session) => session.key)]) {
					if (collapsePreferences[key] === undefined) keys.delete(key);
				}
			}
		}
		return keys;
	}, [collapsePreferences, hostGroups, isNarrowed, narrowedFolds, visibleProjects]);
	const collapsed = useMemo(
		() => temporaryOpenKeys.size ? new Set([...foldedKeys].filter((key) => !temporaryOpenKeys.has(key))) : foldedKeys,
		[foldedKeys, temporaryOpenKeys],
	);
	const rows = useMemo(
		// A machine with nothing to show cannot match, so it leaves with the rest.
		() => flattenRows(visibleProjects, hostGroups, hostOrder, isNarrowed ? [] : unscopedHosts, collapsed, scoped, adoptedParents),
		[visibleProjects, hostGroups, hostOrder, isNarrowed, unscopedHosts, collapsed, scoped, adoptedParents],
	);
	const everyRow = useMemo(
		() => flattenRows(visibleProjects, hostGroups, hostOrder, [], NO_KEYS, scoped, adoptedParents),
		[visibleProjects, hostGroups, hostOrder, scoped, adoptedParents],
	);
	const unfoldedRows = useMemo(
		() => everyRow.filter((row): row is SessionRow => row.kind === "session"),
		[everyRow],
	);
	// From the whole fleet: a filter must not change what a card says.
	const reportReceivers = useMemo(
		() => new Map(fleet.projects.flatMap((project) => project.machines)
			.flatMap(({ sessions }) => flattenFleetSessions(sessions, NO_KEYS))
			.map(({ node }) => [node.key, fleetReportsGoTo(node)])),
		[fleet],
	);
	// Session IDs are host-local: history and parents are named per machine.
	const sessionNames = useMemo(() => {
		const names = new Map<string, Map<string, SessionName>>();
		const add = (machineId: string, sessions: readonly WorkspaceSession[]) => {
			const machine = names.get(machineId) ?? new Map<string, SessionName>();
			const orchestrators = sessions.filter((session) => session.kind === "orchestrator");
			for (const session of sessions) {
				// An orchestrator without a title of its own is titled by its ID.
				const needsId = session.kind === "orchestrator" && (session.title === session.id
					|| orchestrators.some((other) => other.id !== session.id && other.title === session.title));
				const short = needsId ? t("shell.orchestrator") : session.title;
				machine.set(session.id, {
					name: needsId ? `${short} · ${session.id}` : short,
					short,
					archived: isFleetSessionArchived(session),
				});
			}
			names.set(machineId, machine);
		};
		for (const workspace of localWorkspaces) add(LOCAL_HOST, workspace.sessions);
		for (const workspace of visibleRemoteWorkspaces) if (workspace.hostId) add(workspace.hostId, workspace.sessions);
		return names;
	}, [localWorkspaces, t, visibleRemoteWorkspaces]);
	// Idle sessions at or under each row: descendants only for a session, like its roll-up.
	const idleCounts = useMemo(() => {
		const values = new Map<string, number>();
		const visitSession = (node: FleetSessionNode<WorkspaceSession>): number => {
			const under = node.children.reduce((total, child) => total + visitSession(child), 0);
			values.set(node.key, under);
			return under + (fleetState(node) === "idle" && !leadIns.has(node.key) ? 1 : 0);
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
			const drawn = unsaidScmRollup(node.session);
			addScmRollup(drawn, under);
			values.set(node.key, drawn);
			if (leadIns.has(node.key)) return under;
			const rollup = ownScmRollup(node.session);
			addScmRollup(rollup, under);
			return rollup;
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
	const toggle = (key: string) => {
		const folding = !collapsed.has(key);
		if (temporaryOpenKeys.has(key)) setTemporaryOpenKeys(new Set([...temporaryOpenKeys].filter((opened) => opened !== key)));
		if (isNarrowed) {
			const keys = new Set(narrowedFolds);
			if (folding) keys.add(key);
			else keys.delete(key);
			setFoldsWhileNarrowed({ narrowedBy, keys });
			return;
		}
		setCollapsePreferences((current) => {
			const next = rememberFleetCollapsePreference(current, key, folding);
			writeCollapsePreferences(next);
			return next;
		});
	};
	const startTaskFor = ({ node: { projectId, machineId, session } }: SessionRow) =>
		useUiStore.getState().requestNewTask(projectId, machineId === LOCAL_HOST ? undefined : machineId, { managerId: session.id });
	const openSession = (node: FleetSessionNode<WorkspaceSession>) =>
		onOpen(sessionsByKey.get(node.key)!.source, node.machineId === LOCAL_HOST ? undefined : node.machineId, {
			targetKey: node.key,
			scope,
			query,
			filter: stateFilter,
			teamKey,
			groupBy,
			layout,
			showArchived,
		});
	const roleName = (role: FleetSessionRole) => {
		switch (role) {
			case "orchestrator": return t("shell.orchestrator");
			case "manager": return t("fleet.manager");
			case "worker": return t("settings.models.workerRole");
		}
	};
	const roleLabel = (row: SessionRow) => roleName(row.node.role);
	const idleUnder = (row: FleetOverviewRow) => idleCounts.get(row.key) ?? 0;
	const rollupText = (rollup: FleetRollup, idle: number) => rollupEntries(rollup, idle, t)
		.map((entry) => `${entry.count} ${entry.label}`)
		.join(", ") || t("fleet.empty");
	const machineLabel = (machineId: string) => machineId === LOCAL_HOST
		? t("remote.thisComputer")
		: hostsById.get(machineId)?.label ?? machineId;
	const otherMachineText = (row: SessionRow) =>
		row.otherMachine ? t("fleet.onMachine", { machine: machineLabel(row.node.machineId) }) : undefined;
	const nameOf = ({ machineId, sessionId }: FleetSessionAddress, form: "name" | "short" = "name") =>
		sessionNames.get(machineId)?.get(sessionId)?.[form] ?? `${machineLabel(machineId)}/${sessionId}`;
	const adoptedParentText = ({ adoptedParent }: SessionRow) =>
		adoptedParent && t("fleet.spawnedBy", { name: nameOf({ machineId: adoptedParent.machineId, sessionId: adoptedParent.session.id }) });
	const parentUnavailableText = (row: SessionRow) => {
		switch (row.node.parentUnavailableReason) {
			case undefined: return undefined;
			case "machine-offline": return t("fleet.parentMachineOffline");
			case "machine-unknown": return t("fleet.parentMachineUnknown");
			case "missing": return t("fleet.parentUnavailable");
		}
	};
	/** Who gets its reports: nobody while they wait for an orchestrator, and not said when it is not known. A closed manager sends none. */
	const reportsToName = (node: FleetSessionNode<WorkspaceSession>) => {
		if (isClosedManager(node)) return undefined;
		const { key, machineId } = node;
		const { reportsToId } = sessionsByKey.get(key)!;
		return reportsToId ? nameOf({ machineId, sessionId: reportsToId }) : undefined;
	};
	/** On the card of a team whose reports go past it. */
	const reportsGoToText = (row: SessionRow, form?: "short") => {
		const receiver = reportReceivers.get(row.key);
		return receiver && t("fleet.reportsGoTo", { name: nameOf(receiver, form) });
	};
	const startedByName = ({ key }: FleetSessionNode<WorkspaceSession>) => {
		const { startedBy } = sessionsByKey.get(key)!;
		if (!startedBy) return undefined;
		const archived = sessionNames.get(startedBy.machineId)?.get(startedBy.sessionId)?.archived;
		return [nameOf(startedBy), archived ? t("fleet.archived") : undefined].filter(Boolean).join(" · ");
	};
	const statusOf = ({ displayStatus, status }: Pick<WorkspaceSession, "displayStatus" | "status">) => displayStatus
		? getDisplayStatusLabel(displayStatus, (key, values) => t(key as MessageKey, values))
		: getSessionStatusView(status, t).label;
	const sessionStatus = (row: SessionRow) => statusOf(row.node.session);
	const hasSavedSessionList = (machineId: string) => machineId === scopeMachineId
		|| machinesWithSessions.has(machineId)
		|| Boolean(remoteLoadedSessionHostIds?.includes(machineId)
			&& (scopedHostIds.has(machineId) || remoteLoadedProjectHostIds?.includes(machineId)));
	/** Why what is shown from a machine may be out of date or missing. */
	const machineWarning = (machineId: string) => {
		if (machineId === LOCAL_HOST) {
			if (localWorkspacesFailed) return t(localWorkspacesLoaded ? "fleet.stale" : "shell.couldNotLoadSessions");
			return localWorkspacesLoaded ? undefined : t("session.statusChecking");
		}
		const host = hostsById.get(machineId);
		if (host?.failureReason === "unauthorized") return t("remote.passwordRejected");
		if (host?.status === "connecting") return t("session.statusChecking");
		if (host?.status === "offline") return t("remote.offline");
		if (remoteReadState(machineId) === "failed" || (remoteProjectFailed && machineId === scopeMachineId)) {
			return t(hasSavedSessionList(machineId) ? "fleet.stale" : "shell.couldNotLoadSessions");
		}
		if (remoteReadState(machineId) === "pending") return t("session.statusChecking");
		return undefined;
	};
	/** A session drawn under another machine has no row of its own machine above it to say this. */
	const otherMachineWarning = (row: SessionRow) => row.otherMachine ? machineWarning(row.node.machineId) : undefined;
	const detailsContext = (row: SessionRow): string[] => {
		const { machineId } = row.node;
		const remote = machineId === LOCAL_HOST ? undefined : [
			t("fleet.onMachine", { machine: machineLabel(machineId) }),
			machineWarning(machineId),
		].filter(Boolean).join(" · ");
		return [remote, parentUnavailableText(row), reportsGoToText(row)].filter((line): line is string => Boolean(line));
	};
	/** Under its machine's row a branch is a project; the machine's state is said once, on that row. */
	const connectionLabel = (row: HostRow | MachineRow) => {
		if (row.kind === "host") return machineWarning(row.group.machine.id);
		return row.project ? undefined : machineWarning(row.node.machine.id);
	};
	const unscopedMachineLabel = (host: RemoteHost) => machineWarning(host.hostId) ?? t("fleet.empty");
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
		return row.kind === "session" ? unsaidScmRollup(row.node.session) : emptyScmRollup();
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
				reportsGoToText(row),
				otherMachineText(row),
				otherMachineWarning(row),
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

	const rowsByKey = new Map(rows.map((row) => [row.key, row]));
	const everyRowByKey = new Map(everyRow.map((row) => [row.key, row]));
	const unfoldedByKey = new Map(unfoldedRows.map((row) => [row.key, row]));
	const teams = groupBy === "team" ? fleetTeams(unfoldedRows) : [];
	const resultKeys: readonly string[] = groupBy === "team"
		? teams.flatMap(({ lead, members }) => [...(lead ? [lead] : []), ...members]).map((row) => row.key).filter((key) => !leadIns.has(key))
		: fleetResultKeys(unfoldedRows.map((row) => row.node), leadIns, groupBy);
	// The lists have no folds, so a session folded away on the map still shows its details there.
	const listed = groupBy !== "manager";
	const pickedRow = selectedKey ? (listed ? unfoldedByKey : rowsByKey).get(selectedKey) : undefined;
	// Beside Team list there is always a session to read. Until the person picks one it is the first worker that needs them.
	const detailsStay = groupBy === "team" && fitsBeside;
	const firstToRead = () => {
		const nodes = resultKeys.map((key) => unfoldedByKey.get(key)!.node);
		const needsPerson = nodes.filter((node) => fleetState(node) === "action");
		const isWorker = (node: FleetSessionNode<WorkspaceSession>) => node.role === "worker";
		return (needsPerson.find(isWorker) ?? needsPerson[0] ?? nodes.find(isWorker) ?? nodes[0])?.key;
	};
	const nextOpenedOnKey = !detailsStay || pickedRow ? undefined
		: openedOnKey && resultKeys.includes(openedOnKey) ? openedOnKey : firstToRead();
	if (nextOpenedOnKey !== openedOnKey) setOpenedOnKey(nextOpenedOnKey);
	const selectedRow = pickedRow ?? (nextOpenedOnKey ? unfoldedByKey.get(nextOpenedOnKey) : undefined);
	const selectedSession = selectedRow?.kind === "session" ? selectedRow : undefined;
	const managerOf = (row: SessionRow): SessionRow | undefined => {
		let current: SessionRow | undefined = row;
		while (current && current.node.role !== "manager") current = unfoldedByKey.get(current.parentKey);
		return current;
	};
	const manager = selectedSession && managerOf(selectedSession);
	const titleOf = (row: FleetOverviewRow) => row.kind === "host" ? row.group.machine.name
		: row.kind === "machine" ? row.project?.name ?? row.node.machine.name
			: row.kind === "session" ? row.node.session.title : row.host.label;
	const iconOf = (row: FleetOverviewRow) => row.kind === "host" ? machineIcon(row.group.machine.id)
		: row.kind === "machine" ? row.project
			? <Folder aria-hidden="true" className="size-icon-md" />
			: machineIcon(row.node.machine.id)
			: row.kind === "unscoped-machine" ? <Server aria-hidden="true" className="size-icon-md" />
				: row.node.role === "orchestrator" ? <Workflow aria-hidden="true" className="size-icon-md" />
					: row.node.role === "manager" ? <Users aria-hidden="true" className="size-icon-md" />
						: <Bot aria-hidden="true" className="size-icon-md" />;
	const captionOf = (row: FleetOverviewRow): string[] => {
		const said = (parts: (string | undefined)[]) => parts.filter((part): part is string => Boolean(part));
		if (row.kind === "unscoped-machine") return [unscopedMachineLabel(row.host)];
		if (row.kind !== "session") {
			const rollup = row.kind === "host" ? row.group.rollup : row.node.rollup;
			return said([connectionLabel(row), hasChildren(row) ? undefined : rollupText(rollup, idleUnder(row))]);
		}
		const pullRequests = scmRollupFor(row).pullRequests;
		return said([
			reportsGoToText(row, "short"),
			`${roleLabel(row)} · ${sessionStatus(row)}`,
			otherMachineText(row),
			adoptedParentText(row),
			row.node.session.isTerminated ? t("fleet.archived") : undefined,
			parentUnavailableText(row),
			pullRequests > 0 ? t("fleet.prCount", { count: pullRequests }) : undefined,
		]);
	};
	const countsOf = (row: FleetOverviewRow): Pick<FleetCanvasCard, "counts" | "countLines"> => {
		if (row.kind === "unscoped-machine" || !hasChildren(row) || !collapsed.has(row.key)) return {};
		const rollup = row.kind === "host" ? row.group.rollup : row.node.rollup;
		const scm = row.kind === "session" ? emptyScmRollup() : scmRollupFor(row);
		const entries = rollupEntries(rollup, idleUnder(row), t).length + (scm.pullRequests > 0 ? 1 : 0) + (scm.checksFailing ? 1 : 0);
		if (!entries) return {};
		return {
			counts: <><Rollup idle={idleUnder(row)} rollup={rollup} /><ScmRollupView rollup={scm} /></>,
			countLines: Math.ceil(entries / 2),
		};
	};
	const pileStateOf = (row: FleetOverviewRow) => {
		if (row.kind !== "session" || hasChildren(row)) return undefined;
		const state = fleetState(row.node);
		return state === "action" ? undefined : state;
	};
	const isUnread = (row: FleetOverviewRow) => {
		switch (row.kind) {
			case "machine": return machinePending(row.node.machine.id);
			case "session": return machinePending(row.node.machineId);
			default: return false;
		}
	};
	const cards = rows.map((row): FleetCanvasCard => {
		const expanded = hasChildren(row) ? !collapsed.has(row.key) : undefined;
		return {
			key: row.key,
			parentKey: "parentKey" in row ? row.parentKey : undefined,
			label: rowLabel(row),
			title: titleOf(row),
			caption: captionOf(row),
			warning: row.kind === "session" ? otherMachineWarning(row) : undefined,
			alert: row.kind === "session" && scmRollupFor(row).checksFailing ? t("pr.card.checksFailing") : undefined,
			icon: iconOf(row),
			iconClassName: row.kind === "session" ? getSessionStatusView(row.node.session.status, t).className : undefined,
			muted: row.kind === "unscoped-machine",
			session: row.kind === "session",
			expanded,
			foldLabel: t(expanded ? "fleet.collapse" : "fleet.expand", { title: titleOf(row) }),
			pileState: pileStateOf(row),
			unread: isUnread(row),
			starting: row.kind === "session" && row.node.session.provisionState === "provisioning" && fleetState(row.node) === "idle",
			team: row.kind === "session" && row.node.role === "manager",
			leadsManagers: managersOfManagers.has(row.key),
			...countsOf(row),
		};
	});

	const matchCount = stateFilter || searchWords ? t("fleet.matchCount", { shown: resultKeys.length, total: sessionTotal }) : undefined;
	// Read out when what narrows the map changes, not each time a session does.
	const [announcedCount, setAnnouncedCount] = useState({ narrowedBy, text: matchCount });
	if (announcedCount.narrowedBy !== narrowedBy) setAnnouncedCount({ narrowedBy, text: matchCount });
	const resultIndex = selectedSession ? resultKeys.indexOf(selectedSession.key) : -1;
	const results = groupBy === "status" ? resultKeys.map((key): FleetResult => {
		const row = unfoldedByKey.get(key)!;
		const { session, machineId } = row.node;
		const state = fleetState(row.node);
		const parent = reportsToName(row.node);
		const project = scoped ? undefined : session.workspaceName;
		const machine = machineId === LOCAL_HOST ? undefined : machineLabel(machineId);
		const warning = machineWarning(machineId);
		const archived = session.isTerminated ? t("fleet.archived") : undefined;
		const parentMissing = parentUnavailableText(row);
		const checksFailing = ownScmRollup(session).checksFailing ? t("pr.card.checksFailing") : undefined;
		const said = (parts: (string | undefined)[]) => parts.filter((part): part is string => Boolean(part));
		return {
			key,
			state,
			title: session.title,
			label: said([
				session.title,
				parent === undefined ? roleLabel(row) : t("fleet.reportsTo", { name: parent }),
				sessionStatus(row),
				project,
				machine,
				warning,
				archived,
				parentMissing,
				checksFailing,
			]).join(", "),
			lead: parent ?? roleLabel(row),
			leadIsName: parent !== undefined,
			notes: said([parent === undefined ? project : undefined, hasStatus(session, GROUP_STATUS[state]) ? undefined : sessionStatus(row), archived]),
			asks: state === "action" && sessionNeedsInput(session),
			alert: namesFailingChecks(session) ? undefined : checksFailing,
			// The project's own page already names its machine; there it is worth a line only with a warning.
			place: said([warning || machineId !== scopeMachineId ? machine : undefined, warning, parentMissing]).join(" · "),
		};
	}) : [];
	const teamEntry = (row: SessionRow): FleetTeamEntry => {
		const { node } = row;
		const reportsGoTo = reportsGoToText(row);
		// Who gets the team's reports says more than who the manager itself reports to.
		const parent = node.role === "worker" || reportsGoTo ? undefined : reportsToName(node);
		return {
			key: row.key,
			title: node.session.title,
			icon: <span className={cn("shrink-0", getSessionStatusView(node.session.status, t).className)}>{iconOf(row)}</span>,
			details: [
				roleLabel(row),
				parent === undefined ? undefined : t("fleet.reportsTo", { name: parent }),
				sessionStatus(row),
				reportsGoTo,
				node.session.isTerminated ? t("fleet.archived") : undefined,
				otherMachineText(row),
				otherMachineWarning(row),
				parentUnavailableText(row),
			].filter(Boolean).join(" · "),
			alert: unsaidScmRollup(node.session).checksFailing ? t("pr.card.checksFailing") : undefined,
		};
	};
	const teamSections = teams.map(({ key, placeKey, lead, members }, index): FleetTeamSection => {
		const { node } = lead ?? members[0]!;
		const receiver = reportsToName(node);
		const starter = startedByName(node);
		return {
			key,
			place: placeKey === teams[index - 1]?.placeKey ? undefined : [
				machineLabel(node.machineId),
				scoped ? undefined : node.session.workspaceName,
				machineWarning(node.machineId),
			].filter(Boolean).join(" · "),
			lead: lead && teamEntry(lead),
			heading: lead ? undefined : `${receiver ? t("fleet.reportsTo", { name: receiver }) : starter ? t("fleet.spawnedBy", { name: starter }) : t("fleet.noManager")} · ${members.length}`,
			members: members.map(teamEntry),
		};
	});
	const otherMachines = isNarrowed ? [] : unscopedHosts.map((host) => ({ machineId: host.hostId, text: `${host.label}, ${unscopedMachineLabel(host)}` }));
	const empty = listed ? !resultKeys.length && !otherMachines.length : !rows.length;

	const titleCounts = new Map<string, number>();
	for (const manager of managers) titleCounts.set(manager.session.title, (titleCounts.get(manager.session.title) ?? 0) + 1);
	const teamChoices: MenuChoice[] = [
		{ value: "", label: t("fleet.allTeams") },
		...stableSort(managers, (manager) => hostRank(manager.machineId, hostOrder)).map((manager) => ({
			value: manager.key,
			label: manager.session.title,
			detail: titleCounts.get(manager.session.title)! > 1
				? `${manager.session.workspaceName} · ${machineLabel(manager.machineId)}`
				: undefined,
		})),
	];
	const statusChoices: MenuChoice[] = [
		{ value: "", label: t("fleet.allStatuses"), count: sessionTotal },
		...fleetStateOrder
			// Done is only worth a row once there is archived work to show.
			.filter((state) => state !== "done" || showArchived || stateCounts.get(state) || stateFilter === state)
			.map((state) => ({ value: state, label: stateView(state, t).label, count: stateCounts.get(state) ?? 0 })),
	];
	const groupChoices: MenuChoice[] = [
		{ value: "manager", label: t("fleet.byManager") },
		{ value: "status", label: t("fleet.byStatus") },
		{ value: "team", label: t("fleet.teamList") },
	];
	const layoutChoices: MenuChoice[] = [
		{ value: "down", label: t("fleet.layoutDown") },
		{ value: "right", label: t("fleet.layoutRight") },
		...(mine.positions.size ? [{ value: "mine", label: t("fleet.layoutMine") }] : []),
	];
	const chooseLayout = (value: string) => {
		setShowsMine(value === "mine");
		if (value !== "mine") setDirection(value as FleetCanvasDirection);
	};
	const teamTitle = teamKey ? managers.find((manager) => manager.key === teamKey)?.session.title : undefined;

	const keysAbove = (key: string) => {
		const above = new Set<string>();
		let row = everyRowByKey.get(key);
		while (row && "parentKey" in row && row.parentKey) {
			above.add(row.parentKey);
			row = everyRowByKey.get(row.parentKey);
		}
		return above;
	};
	const say = (text: string, shown = layout) => setNotice((current) => ({ text, view: arrangementKey(shown), id: (current?.id ?? 0) + 1 }));
	const keepArrangement = (positions: Positions, moves: readonly CardMove[], message: string) => {
		if (isNarrowed) {
			setTemporary({ view: arrangementKey(layout), positions, moves });
			return say(message);
		}
		const saved = writePositions(positionScope, positions);
		setMine({ scope: positionScope, positions, moves, saved });
		setShowsMine(true);
		say(saved ? message : t("fleet.moveNotSaved"), "mine");
	};
	const placedByHand = arrangement?.positions ?? new Map<string, Point>();
	const rankedPositions = (drawn: Positions, key: string, outrankedBy = NO_KEYS): Positions => {
		const ranked = [...[...drawn.keys()].filter((placed) => !placedByHand.has(placed)), ...placedByHand.keys()].filter((placed) => placed !== key);
		const above = ranked.findIndex((placed) => outrankedBy.has(placed));
		ranked.splice(above < 0 ? ranked.length : above, 0, key);
		// A collision can draw a card away from its saved place, so only the moved card and new ones take the drawn one.
		const places = new Map([...drawn, ...placedByHand, [key, drawn.get(key)!]]);
		return new Map(ranked.map((placed) => [placed, places.get(placed)!]));
	};
	const move = (key: string, to: Point) => {
		const boxes = canvasRef.current?.footprints() ?? [];
		const box = boxes.find((candidate) => candidate.key === key);
		const moved = moveCard(boxes, key, to);
		if (!box || !moved) return;
		const from = box.parentKey && isFleetStackKey(box.parentKey) ? undefined : { x: box.x, y: box.y };
		const saved = [...placedByHand.keys()];
		const outrankedBy = new Set(saved.slice(saved.indexOf(key) + 1));
		keepArrangement(rankedPositions(moved, key), [...(arrangement?.moves ?? []), { key, from, savedPlace: placedByHand.get(key), outrankedBy }], t(isNarrowed ? "fleet.movedHere" : "fleet.moved"));
	};
	const moves = arrangement?.moves ?? [];
	const lastMove = moves.findLast((made) => unfoldedByKey.has(made.key));
	const undoMove = ({ key, from, savedPlace, outrankedBy }: CardMove) => {
		flushSync(() => setTemporaryOpenKeys(new Set([...temporaryOpenKeys, ...keysAbove(key)])));
		canvasRef.current?.revealCard(key);
		let positions: Positions = new Map([...placedByHand].filter(([placed]) => placed !== key));
		if (from) {
			const restored = moveCard(canvasRef.current?.footprints() ?? [], key, from);
			if (!restored) return say(t("fleet.undoBlocked"));
			positions = rankedPositions(new Map([...restored, [key, savedPlace ?? from]]), key, outrankedBy);
		}
		keepArrangement(positions, moves.filter((made) => made !== lastMove), t("fleet.undone"));
	};
	const noticeText = notice?.view === arrangementKey(layout) ? notice.text
		: layout === "mine" && !isNarrowed && !mine.saved ? t("fleet.moveNotSaved") : undefined;
	const clearNotice = () => {
		if (notice) setNotice(undefined);
	};

	const mapCovered = panelOverlays && Boolean(selectedSession) && !empty;
	/** The details name who started a session unless that is who they say gets its reports, or is drawn right above it. A closed manager's always do. */
	const starterSaid = ({ key, parentKey, node }: SessionRow) => {
		const { startedBy, reportsToId } = sessionsByKey.get(key)!;
		if (!startedBy) return Boolean(node.parentAddress);
		if (isClosedManager(node)) return false;
		const isStarter = (address?: FleetSessionAddress) => address?.machineId === startedBy.machineId && address.sessionId === startedBy.sessionId;
		if (reportsToId) return isStarter({ machineId: node.machineId, sessionId: reportsToId });
		return groupBy === "manager" && !mapCovered && unfoldedByKey.has(parentKey) && isStarter(node.parentAddress);
	};
	const drawnView = () => listed ? listRef.current : canvasRef.current;
	// Team list also draws the managers that only lead to a match.
	const hasEntry = (key: string) => groupBy === "team" ? unfoldedByKey.has(key) : resultKeys.includes(key);
	const focusMap = (kept?: readonly string[]) => {
		if (emptyRef.current) emptyRef.current.focus();
		// Read from the page: what was just drawn may have covered the map.
		else if (mapRef.current?.hasAttribute("inert")) detailsTitleRef.current?.focus();
		else drawnView()?.focusTabStop(kept);
	};
	/** Drops a search, status or team from a control that leaves with it, and keeps the worker the person was on. */
	const widen = (drop: () => void) => {
		const key = selectedKey ?? openedOnKey ?? reachedKey.current;
		const kept = key ? [key, ...keysAbove(key)] : [];
		// The focus target is whatever the wider map draws, so draw it first.
		flushSync(drop);
		focusMap(kept);
	};
	const openSearch = () => {
		flushSync(() => setSearchOpen(true));
		searchRef.current?.focus();
		searchRef.current?.select();
	};
	const closeSearch = () => widen(() => {
		setQuery("");
		setSearchOpen(false);
	});
	useImperativeHandle(ref, () => ({ openSearch }));

	const goTo = (key: string) => {
		setTemporaryOpenKeys(keysAbove(key));
		setSelectedKey(key);
		canvasRef.current?.revealCard(key);
		listRef.current?.revealCard(key);
	};
	const stepTo = (index: number) => {
		// At either end the pressed button turns off and cannot keep the keyboard.
		titleTakesFocus.current = index === 0 || index === resultKeys.length - 1;
		goTo(resultKeys[index]!);
	};
	const pathTo = (row: SessionRow): FleetPathStep[] => {
		const path: SessionRow[] = [];
		for (let each: SessionRow | undefined = row; each; each = unfoldedByKey.get(each.parentKey)) path.unshift(each);
		// A worker on another machine is drawn under its manager's.
		const { machineId, session: { workspaceName } } = path[0]!.node;
		return [
			{ key: "machine", label: machineLabel(machineId) },
			...(scoped ? [] : [{ key: "project", label: workspaceName }]),
			...path.map((each) => ({
				key: each.key,
				label: [each.node.role === "orchestrator" && roleLabel(each), each.node.session.title].filter(Boolean).join(" · "),
				onSelect: () => {
					// The pressed step becomes the last one, which is no button.
					titleTakesFocus.current = true;
					goTo(each.key);
				},
			})),
		];
	};
	const endReturn = (place: "here" | "elsewhere") => {
		setPendingReturn(undefined);
		onReturnTaken?.(place);
	};
	const returnMachineId = pendingReturn && (JSON.parse(pendingReturn.targetKey) as string[])[2]!;
	useLayoutEffect(() => {
		if (!pendingReturn) return;
		const { targetKey } = pendingReturn;
		const session = sessionsByKey.get(targetKey);
		if (session && !showArchived && isFleetSessionArchived(session)) return setShowArchived(true);
		const drawnHere = fleetTeamKeys(allProjects, targetKey).size > 0;
		const holdsTarget = (node: FleetSessionNode<WorkspaceSession>): boolean => node.key === targetKey || node.children.some(holdsTarget);
		const root = fleet.projects.flatMap((project) => project.machines.flatMap((machine) => machine.sessions)).find(holdsTarget);
		const awaitedMachineId = root ? (root.parentUnavailable ? root.parentAddress?.machineId : undefined) : returnMachineId;
		const outsideScope = scoped && drawnHere && awaitedMachineId !== scopeMachineId;
		if (awaitedMachineId && !outsideScope && machinePending(awaitedMachineId)) return;
		if (!session || !drawnHere) {
			if (scoped) endReturn("elsewhere");
			return;
		}
		const conflicts = fleetReturnConflicts(session, pendingReturn);
		setQuery(conflicts.query ? "" : pendingReturn.query);
		setStateFilter(conflicts.filter ? undefined : pendingReturn.filter);
		setTeamKey(pendingReturn.teamKey && fleetTeamKeys(allProjects, pendingReturn.teamKey).has(targetKey) ? pendingReturn.teamKey : undefined);
		setRevealKey(targetKey);
		endReturn("here");
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- only the request or what the machines have answered can settle it
	}, [pendingReturn, sessionsByKey, allProjects, showArchived, localWorkspacesLoaded, localHostId, hostsById, remoteFailedHostIds, remoteLoadedProjectHostIds, remoteLoadedSessionHostIds]);
	useLayoutEffect(() => {
		if (!revealKey) return;
		if (selectedKey !== revealKey) {
			setSelectedKey(revealKey);
			setTemporaryOpenKeys(keysAbove(revealKey));
			return;
		}
		setRevealKey(undefined);
		// A card that kept the keyboard while the list was put in a new order is not scrolled to by focus alone.
		listRef.current?.revealCard(revealKey);
		drawnView()?.focusCard(revealKey);
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- one request selects, then focuses once the card is drawn
	}, [revealKey, selectedKey]);
	/** The row of a session whose manager can be changed here. */
	const changeableRow = (key?: string) => {
		const row = key ? unfoldedByKey.get(key) : undefined;
		return row && canHaveManager(sessionsByKey.get(row.key)!.source) && changeable.has(fleetProjectKey(row.node.projectId, row.node.machineId))
			? row : undefined;
	};
	/** The row of an open manager a task can be started for here. */
	const startableRow = (key?: string) => {
		const row = key ? unfoldedByKey.get(key) : undefined;
		return row?.node.role === "manager" && canHaveManager(sessionsByKey.get(row.key)!.source) && startsForManagers.has(row.node.machineId)
			? row : undefined;
	};
	const pickerFor = ({ key, node: { projectId, machineId } }: SessionRow) => {
		const { source } = sessionsByKey.get(key)!;
		const { sessions } = fleet.scopes.find(({ project, machine }) => project.id === projectId && machine.id === machineId)!;
		const { managerId, choices, comingAlong } = fleetManagerChoices(source.id, sessions.map((session) => reportingSession(session.source)));
		const titles = choices.map(({ session }) => session.title);
		return {
			title: source.title,
			comingAlong,
			currentId: managerId,
			choices: choices.map(({ session, manages }) => {
				const role: FleetSessionRole = session.kind === "orchestrator" ? "orchestrator" : manages ? "manager" : "worker";
				const sameTitle = titles.filter((title) => title === session.title).length > 1;
				return {
					id: session.id,
					title: session.title,
					role,
					detail: [roleName(role), statusOf(session), sameTitle && session.id].filter(Boolean).join(" · "),
				};
			}),
			onChoose: (id: string) => {
				setPicking(undefined);
				if (id === managerId) return;
				const isStarter = id === source.parentSessionId && !source.parentHostId;
				void changeSessionManager(source, { managerSessionId: isStarter ? null : id, name: nameOf({ machineId, sessionId: id }) });
			},
		};
	};
	const archivableSession = (key?: string) => {
		const source = key ? sessionsByKey.get(key)?.source : undefined;
		return source && canArchiveWorkerSession(source) ? source : undefined;
	};
	const canReach = ({ hostId }: WorkspaceSession) => !hostId || (hostsById.get(hostId)?.status === "connected" && !refusedHostIds.has(hostId));
	const openMenuOn = (target: Element) => {
		const key = target.closest("[data-fleet-session]")?.getAttribute("data-fleet-session");
		const archivable = archivableSession(key ?? undefined);
		setMenu(key ? {
			key,
			change: Boolean(changeableRow(key)),
			start: Boolean(startableRow(key)),
			archive: archivable !== undefined && canReach(archivable),
		} : undefined);
	};
	const changeRow = menu?.change ? changeableRow(menu.key) : undefined;
	const startRow = menu?.start ? startableRow(menu.key) : undefined;
	const toArchive = menu?.archive ? archivableSession(menu.key) : undefined;
	const menuSession = (changeRow ?? startRow)?.node.session ?? toArchive;
	const archivingSession = archivableSession(archivingKey);
	// A project's page reports only its own sessions, and its tree also draws workers they started elsewhere.
	const startedElsewhere = scoped && archivingSession !== undefined
		&& (archivingSession.workspaceId !== scopeProjectId || (archivingSession.hostId ?? LOCAL_HOST) !== scopeMachineId);
	// Archived elsewhere or gone meanwhile.
	if (archivingKey && !archivingSession) setArchivingKey(undefined);
	const pickerRow = changeableRow(picking?.key);
	// Its session closed or left meanwhile.
	if (picking && !pickerRow) setPicking(undefined);
	const isChanging = (row: SessionRow) => changing.has(sessionUiKey(row.node.session.id, row.node.session.hostId));
	useLayoutEffect(() => {
		if (!managerChange || followedChange === managerChange) return;
		const { sessionId, managerSessionId, hostId = LOCAL_HOST } = managerChange;
		const scopeOfChange = fleet.scopes.find(({ machine, sessions }) => machine.id === hostId
			&& sessions.some(({ source }) => source.id === sessionId && source.managerSessionId === managerSessionId));
		// The list draws it a moment after the change is known.
		if (!scopeOfChange) return;
		setFollowedChange(managerChange);
		const key = fleetSessionKey(scopeOfChange.project.id, hostId, sessionId);
		const active = document.activeElement;
		const nowhere = !active || active === document.body || isBareMap(active);
		const onSession = active?.closest("[data-fleet-session]")?.getAttribute("data-fleet-session") === key
			|| (selectedKey === key && detailsTitleRef.current?.closest("aside")?.contains(active));
		// Somebody who went on is left where they are.
		if (!nowhere && !onSession) return;
		if (unfoldedByKey.has(key)) {
			setSelectedKey(key);
			setTemporaryOpenKeys(keysAbove(key));
			setRevealKey(key);
		} else if (nowhere) focusMap();
	// oxlint-disable-next-line react-hooks/exhaustive-deps -- one change is followed once, when the list shows it
	}, [managerChange, fleet]);
	useEffect(() => {
		if (!pendingReturn) return;
		const leave = () => endReturn("here");
		window.addEventListener("pointerdown", leave, true);
		window.addEventListener("keydown", leave, true);
		return () => {
			window.removeEventListener("pointerdown", leave, true);
			window.removeEventListener("keydown", leave, true);
		};
	});
	const missingReturn = () => {
		if (!pendingReturn || !returnMachineId || sessionsByKey.has(pendingReturn.targetKey)) return undefined;
		if (returnMachineId === LOCAL_HOST) return localWorkspacesLoaded ? t("session.notFound") : undefined;
		const host = hostsById.get(returnMachineId);
		return host && (host.status !== "connected" || host.failureReason === "unauthorized" || remoteReadState(returnMachineId) !== "ready")
			? `${host.label} · ${unscopedMachineLabel(host)}`
			: t("session.notFound");
	};
	const missingReturnText = missingReturn();
	const focusTeam = manager && manager.key !== teamKey ? () => {
		titleTakesFocus.current = true;
		setTeamKey(manager.key);
	} : undefined;
	useLayoutEffect(() => {
		if (!titleTakesFocus.current) return;
		titleTakesFocus.current = false;
		detailsTitleRef.current?.focus();
	}, [selectedKey, teamKey]);
	useLayoutEffect(() => {
		if (!mapCovered) return;
		const active = document.activeElement;
		if (!active || active === document.body || mapRef.current?.contains(active)) detailsTitleRef.current?.focus();
	}, [mapCovered]);
	useLayoutEffect(() => {
		shownPick.current = selectedSession && { key: selectedSession.key, parentKey: selectedSession.parentKey };
	});
	useEffect(() => {
		const focused = focusedPick.current;
		const lost = lostPick.current ?? (focused && !focused.element.isConnected ? focused : undefined);
		lostPick.current = undefined;
		focusedPick.current = undefined;
		if (!lost || (document.activeElement && document.activeElement !== document.body)) return;
		if (emptyRef.current) (emptyRef.current.querySelector("button") ?? emptyRef.current).focus();
		else if (!listed) canvasRef.current?.focusCard(lost.key);
		else {
			const entry = [lost.key, lost.parentKey].find(hasEntry);
			if (entry) listRef.current?.focusCard(entry);
			else listRef.current?.focusTabStop();
		}
	});
	useEffect(() => {
		const from = archivedFrom.current;
		if (!from || archivingKey) return;
		const active = document.activeElement;
		if (active && active !== document.body) {
			if (active !== from.card) archivedFrom.current = undefined;
			return;
		}
		// While its card is there, the closing confirmation gives it the keyboard.
		if (from.card?.isConnected) return;
		archivedFrom.current = undefined;
		if (listed && hasEntry(from.key)) listRef.current?.focusCard(from.key);
		else focusMap();
	});
	useEffect(() => {
		if (openedOnKey) listRef.current?.revealCard(openedOnKey);
	}, [openedOnKey]);
	const openResult = (key: string) => {
		const row = unfoldedByKey.get(key);
		if (row) openSession(row.node);
	};
	const firstClick = useRef<{ x: number; y: number; onPage: boolean; pickedKey?: string }>(undefined);
	const pick = (key: string) => {
		if (firstClick.current) firstClick.current.pickedKey = key;
		setSelectedKey((current) => current === key && !detailsStay ? undefined : key);
	};
	/** The first click of the double-click this event ends, if it does end one. */
	const doubleClickStart = ({ detail, clientX, clientY }: ReactMouseEvent) => {
		const first = firstClick.current;
		return first && detail > 1 && Math.hypot(clientX - first.x, clientY - first.y) <= DOUBLE_CLICK_REACH ? first : undefined;
	};
	/** The session a double-click opens: the one its first click picked. That click may have moved another card, or the details, under the second. */
	const doubleClickedKey = (event: ReactMouseEvent) => doubleClickStart(event)?.pickedKey;
	// A list or menu drawn over the page hands its clicks on to the page too, but does not sit in it.
	const isOnPage = (event: ReactMouseEvent) => event.currentTarget.contains(event.target as Node);
	/** Whether the first click closed the list or menu it landed on, so that this one, meant for it, reaches what lay under it. */
	const fellThrough = (event: ReactMouseEvent) => doubleClickStart(event)?.onPage === false && isOnPage(event);
	const takeClick = (event: ReactMouseEvent) => {
		if (doubleClickedKey(event) || fellThrough(event)) {
			event.preventDefault();
			event.stopPropagation();
		} else firstClick.current = event.detail === 1 ? { x: event.clientX, y: event.clientY, onPage: isOnPage(event) } : undefined;
	};
	/** The press before such a click leaves the keyboard where it is. */
	const takePress = (event: ReactMouseEvent) => {
		if (fellThrough(event)) event.preventDefault();
	};
	const openDoubleClicked = (event: ReactMouseEvent) => {
		const key = doubleClickedKey(event);
		if (key) openResult(key);
	};
	const dismissDetails = () => {
		if (!selectedKey) return;
		setSelectedKey(undefined);
		// The card cannot take the keyboard while covered, and the panel leaves only with the next render.
		mapRef.current?.removeAttribute("inert");
		// A session the status list leaves out has no entry to return to.
		if (listed && !hasEntry(selectedKey)) listRef.current?.focusTabStop();
		else drawnView()?.focusCard(selectedKey, true);
	};
	/** Escape undoes one thing at a time, back to the whole map. Menus, the search field and a carried card take it first. */
	const stepBack = (event: KeyboardEvent<HTMLElement>) => {
		if (event.key !== "Escape" || event.defaultPrevented) return;
		if (selectedSession && !empty && !detailsStay) dismissDetails();
		else if (searchOpen) closeSearch();
		else if (stateFilter) widen(() => setStateFilter(undefined));
		else if (teamKey) widen(() => setTeamKey(undefined));
		else return;
		event.preventDefault();
	};
	/** Shift+F10 and the Menu key open the map's menu at whatever has focus. */
	const openMenuFromKeyboard = (event: KeyboardEvent<HTMLElement>) => {
		if (event.key !== "ContextMenu" && !(event.shiftKey && event.key === "F10")) return;
		event.preventDefault();
		const target = event.target as HTMLElement;
		const box = target.getBoundingClientRect();
		target.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: box.left, clientY: box.bottom }));
	};

	/** Machines this view depends on that are not fully read, so finding nobody waiting proves nothing. */
	const unreadMachines = (): MachineLine[] => {
		const withWork = scoped || teamKey ? machinesWithWork({ localWorkspaces, remoteWorkspaces, localHostId, scope, teamKey }) : undefined;
		// A machine with nothing saved could hold part of any team. A project's own tab does not take on such a machine,
		// unless it refused access and has not been read since: its work for this project was erased with the rest.
		const matters = (machineId: string) => !withWork || machineId === scopeMachineId || withWork.has(machineId)
			|| (!machinesWithSessions.has(machineId) && (!scoped || unreadSinceRefusal.has(machineId)));
		const machines = [...new Set([LOCAL_HOST, ...hostOrder, ...machinesWithSessions])]
			.filter((machineId) => matters(machineId) && machineWarning(machineId))
			.map((machineId) => ({ machineId, text: `${machineLabel(machineId)} · ${machineWarning(machineId)}` }));
		// Without the list of saved machines, nothing says which others there are to wait for.
		return remoteHostsLoaded ? machines : [
			...machines,
			{ machineId: "saved-machines", text: t(remoteHostsFailed ? "remote.loadHostsFailed" : "session.statusChecking") },
		];
	};
	const unread = empty && !searchWords && stateFilter === "action" ? unreadMachines() : [];

	// Typed words may be what hides everything, so their message comes before the filter's.
	const [emptyTitle, emptyHint]: [string, ReactNode] = searchWords
		? [t("fleet.searchEmptyTitle"), t("fleet.searchEmptyHint")]
		: unread.length
			? [t("fleet.noneHere"), unread.map(({ machineId, text }) => <span className="block" key={machineId}>{text}</span>)]
			: stateFilter === "action"
				? [
					t(teamKey ? "fleet.nothingNeedsYouInTeam" : "fleet.nothingNeedsYou"),
					t("fleet.stillWorking", { count: stateCounts.get("working") ?? 0 }),
				]
				: [t("fleet.noneHere"), t("fleet.noneHereHint")];
	const emptyAction = searchWords ? (
		// The button leaves with the empty state, so the field it cleared takes focus.
		<Button onClick={() => { setQuery(""); openSearch(); }} size="sm" variant="secondary">{t("board.searchClear")}</Button>
	) : (
		<Button onClick={() => widen(() => stateFilter ? setStateFilter(undefined) : setTeamKey(undefined))} size="sm" variant="secondary">{t("fleet.viewAll")}</Button>
	);
	const emptyMessage: ReactNode = (
		<div
			className={cn("flex flex-1 flex-col p-6 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring", isNarrowed && "justify-center")}
			ref={emptyRef}
			tabIndex={0}
		>
			{isNarrowed
				? <EmptyState actions={emptyAction} description={emptyHint} title={emptyTitle} />
				: <p className="text-sm text-muted-foreground">{t("fleet.empty")}</p>}
		</div>
	);

	const listProps = {
		onDetach: detachPick,
		onOpen: openResult,
		onPick: pick,
		onReach: reach,
		otherMachines,
		ref: listRef,
		selectedKey: selectedSession?.key,
		viewKey: narrowedBy,
	};
	return (
		<section aria-label={t("fleet.title")} className="flex min-h-0 flex-1 flex-col" onClickCapture={takeClick} onDoubleClick={openDoubleClicked} onKeyDown={stepBack} onMouseDownCapture={takePress}>
			{missingReturnText ? <p className="px-4 py-2 text-xs text-muted-foreground" role="status">{missingReturnText}</p> : null}
			{searchOpen || stateFilter || teamKey ? (
				<div className="flex flex-wrap items-center gap-2 border-b border-border px-3 py-2">
					{teamKey ? (
						<>
							<Button onClick={() => widen(() => setTeamKey(undefined))} size="sm" variant="quiet">
								<ArrowLeft aria-hidden="true" />
								{t("fleet.allTeams")}
							</Button>
							<span className="min-w-0 truncate text-control">{teamTitle}</span>
						</>
					) : null}
					{stateFilter ? (
						<FilterChip
							label={stateView(stateFilter, t).label}
							onRemove={() => widen(() => setStateFilter(undefined))}
							removeLabel={t("fleet.clearFilter", { filter: stateView(stateFilter, t).label })}
						/>
					) : null}
					{matchCount ? <span className="whitespace-nowrap text-xs tabular-nums text-muted-foreground">{matchCount}</span> : null}
					{searchOpen ? (
						<div
							className="ms-auto flex min-w-0 items-center gap-1"
							onKeyDown={(event) => {
								if (event.key !== "Escape") return;
								event.preventDefault();
								closeSearch();
							}}
						>
							<ToolbarSearch inputRef={searchRef} label={t("fleet.search")} onQueryChange={setQuery} persistent query={query} />
							<CloseButton aria-label={t("fleet.closeSearch")} onClick={closeSearch} size="icon-sm" />
						</div>
					) : null}
				</div>
			) : null}
			<div className="@container relative flex min-h-0 flex-1" ref={frameRef}>
				<ContextMenu>
					<ContextMenuTrigger
						asChild
						onContextMenu={(event) => openMenuOn(event.target as Element)}
					>
						<div className={cn("flex min-h-0 min-w-0 flex-col", detailsStay && selectedSession && !empty ? "w-detail-panel shrink-0" : "flex-1")} inert={mapCovered} onKeyDown={openMenuFromKeyboard} onKeyDownCapture={clearNotice} onPointerDownCapture={clearNotice} ref={mapRef}>
							{empty ? emptyMessage : (
								<>
									{/* Kept mounted under the lists, so zoom, pan and open stacks come back with it. */}
									<div className="relative flex min-h-0 flex-1" hidden={listed}>
										<FleetCanvas
											cards={cards}
											label={t("fleet.hierarchy")}
											onOpen={openResult}
											onPick={pick}
											onReach={reach}
											onDetach={detachPick}
											onToggle={toggle}
											pile={!isNarrowed}
											frameRef={frameRef}
											heldStacks={heldStacks}
											onHoldStacks={setHeldStacks}
											ref={canvasRef}
											selectedKey={pickedRow?.key}
											stackView={(state, count) => {
												const view = stateView(state as FleetState, t);
												return { label: t("fleet.stack", { count, state: view.label }), dotClassName: view.dotClassName };
											}}
											viewKey={JSON.stringify([scopeMachineId, scopeProjectId, groupBy, layout, narrowedBy, showArchived])}
											direction={layout === "mine" && !isNarrowed ? undefined : direction}
											positions={arrangement?.positions}
											movable={movable}
											onMove={move}
											onMoveBlocked={() => say(t("fleet.moveBlocked"))}
											firstResultKey={resultKeys.find((key) => rowsByKey.has(key))}
										/>
										<p className="pointer-events-none absolute inset-x-3 bottom-12 flex justify-center" role="status">
											{noticeText ? <span className="rounded-md border border-border bg-overlay px-2 py-1 text-xs text-muted-foreground" key={notice?.id}>{noticeText}</span> : null}
										</p>
									</div>
									{groupBy === "status" ? <FleetStatusList {...listProps} results={results} /> : null}
									{groupBy === "team" ? <FleetTeamList {...listProps} sections={teamSections} /> : null}
								</>
							)}
						</div>
					</ContextMenuTrigger>
					<ContextMenuContent
						aria-label={t("fleet.options")}
						collisionPadding={8}
						onCloseAutoFocus={(event) => {
							if (pickerRequested.current) {
								event.preventDefault();
								setPicking({ key: pickerRequested.current });
								pickerRequested.current = undefined;
								return;
							}
							if (archiveRequested.current) {
								event.preventDefault();
								const key = archiveRequested.current;
								archiveRequested.current = undefined;
								// The confirmation gives the keyboard back to what has it as it opens.
								drawnView()?.focusCard(key);
								archivedFrom.current = { key, card: document.activeElement };
								setArchivingKey(key);
								return;
							}
							if (searchRequested.current) {
								searchRequested.current = false;
								event.preventDefault();
								openSearch();
								return;
							}
							// Where the menu opened may be gone, the empty map, or in a map that a list hides or details cover.
							const opener = menuFocusReturnTarget();
							const target = opener && !isBareMap(opener) && !opener.closest("[hidden], [inert]") ? opener : undefined;
							if (canvasRef.current?.focusFramedIfHidden(target)) event.preventDefault();
							else if (!target) {
								event.preventDefault();
								focusMap();
							}
						}}
					>
						{menuSession ? (
							<>
								<ContextMenuLabel>{menuSession.title}</ContextMenuLabel>
								{changeRow ? <ContextMenuItem disabled={isChanging(changeRow)} onSelect={() => { pickerRequested.current = changeRow.key; }}>{t("fleet.changeManager")}</ContextMenuItem> : null}
								{startRow ? <ContextMenuItem onSelect={() => startTaskFor(startRow)}>{t("fleet.newTaskForManager")}</ContextMenuItem> : null}
								{toArchive && (changeRow || startRow) ? <ContextMenuSeparator /> : null}
								{toArchive ? <ContextMenuItem onSelect={() => { archiveRequested.current = menu?.key; }}>{t("shell.archiveSession")}</ContextMenuItem> : null}
								<ContextMenuSeparator />
							</>
						) : null}
						<ContextMenuItem keepIcon onSelect={() => { searchRequested.current = true; }}>
							<Search aria-hidden="true" />
							{t("fleet.search")}
						</ContextMenuItem>
						<ContextMenuSeparator />
						<MenuChoices
							choices={statusChoices}
							label={t("fleet.statuses")}
							onChoose={(value) => setStateFilter((value || undefined) as FleetState | undefined)}
							value={stateFilter ?? ""}
						/>
						<MenuChoices choices={teamChoices} label={t("fleet.focusTeam")} onChoose={(value) => setTeamKey(value || undefined)} value={teamKey ?? ""} />
						{groupBy === "manager" ? (
							<MenuChoices choices={layoutChoices} label={t("fleet.layout")} onChoose={chooseLayout} value={layout} />
						) : null}
						<MenuChoices choices={groupChoices} label={t("fleet.groupSessions")} onChoose={(value) => setGroupBy(value as FleetGroupBy)} value={groupBy} />
						<ContextMenuSeparator />
						<ContextMenuItem aria-checked={showArchived} onSelect={() => setShowArchived((value) => !value)} role="menuitemcheckbox">
							<span className="flex-1">{t("fleet.showArchived")}</span>
							<MenuCheck checked={showArchived} />
						</ContextMenuItem>
						{movable && !empty ? (
							<>
								<ContextMenuSeparator />
								<ContextMenuLabel>{t(isNarrowed ? "fleet.moveHintHere" : "fleet.moveHint")}</ContextMenuLabel>
								{lastMove ? <ContextMenuItem onSelect={() => undoMove(lastMove)}>{t("fleet.undo")}</ContextMenuItem> : null}
							</>
						) : null}
					</ContextMenuContent>
				</ContextMenu>
				{selectedSession && !empty ? (
					<aside
						aria-label={t("fleet.detailsPanel")}
						className={cn(
							// oxlint-disable-next-line shadcn/no-arbitrary-values -- translucent windows clear bg-background; no theme class supplies its solid fallback
							"flex flex-col overflow-y-auto border-l border-border bg-background @max-[720px]:absolute @max-[720px]:inset-0 @max-[720px]:w-auto @max-[720px]:border-l-0 @max-[720px]:bg-[var(--ao-center-cover,var(--color-bg-primary))]",
							detailsStay ? "min-w-0 flex-1" : "w-detail-panel shrink-0",
						)}
						ref={detailsRef}
					>
						<div className="flex h-9 shrink-0 items-center gap-0.5 pl-4 pr-1.5">
							<span className="min-w-0 flex-1 truncate text-xs text-muted-foreground">{t("fleet.detailsPanel")}</span>
							{resultIndex < 0 ? null : (
								<>
									<span className="whitespace-nowrap pr-1 text-xs tabular-nums text-muted-foreground">
										{t("fleet.resultPosition", { position: resultIndex + 1, total: resultKeys.length })}
									</span>
									<Button aria-label={t("fleet.previousResult")} disabled={resultIndex === 0} onClick={() => stepTo(resultIndex - 1)} size="icon-sm" variant="quiet">
										<ChevronLeft aria-hidden="true" />
									</Button>
									<Button aria-label={t("fleet.nextResult")} disabled={resultIndex === resultKeys.length - 1} onClick={() => stepTo(resultIndex + 1)} size="icon-sm" variant="quiet">
										<ChevronRight aria-hidden="true" />
									</Button>
								</>
							)}
							{detailsStay ? null : <CloseButton aria-label={t("fleet.closeDetails")} onClick={dismissDetails} size="icon-sm" />}
						</div>
						{groupBy === "team" ? <FleetPath steps={pathTo(selectedSession)} /> : null}
						<FleetSessionDetails
							key={selectedSession.key}
							className={cn("mx-2 mb-2", groupBy === "team" && "@container/details")}
							onClose={detailsStay ? undefined : dismissDetails}
							context={detailsContext(selectedSession)}
							onFocusTeam={focusTeam}
							changingManager={isChanging(selectedSession)}
							onChangeManager={changeableRow(selectedSession.key) && ((button) => setPicking({ key: selectedSession.key, button }))}
							onOpen={() => openSession(selectedSession.node)}
							reportsTo={reportsToName(selectedSession.node)}
							parentName={starterSaid(selectedSession) ? null : startedByName(selectedSession.node)}
							roleLabel={roleLabel(selectedSession)}
							session={selectedSession.node.session}
							statusLabel={sessionStatus(selectedSession)}
							titleRef={detailsTitleRef}
						/>
					</aside>
				) : null}
			</div>
			{picking && pickerRow ? (
				<FleetManagerPicker
					{...pickerFor(pickerRow)}
					key={picking.key}
					onClose={() => setPicking(undefined)}
					returnFocus={() => {
						const active = document.activeElement;
						if (active && active !== document.body) return;
						if (picking.button?.isConnected) picking.button.focus();
						else if (mapRef.current?.hasAttribute("inert")) detailsTitleRef.current?.focus();
						else drawnView()?.focusCard(picking.key);
					}}
				/>
			) : null}
			{archivingSession ? <FleetArchiveDialog failureToast={archiveFailureToast || startedElsewhere} onClose={() => setArchivingKey(undefined)} session={archivingSession} /> : null}
			<span aria-live="polite" className="sr-only">{announcedCount.text}</span>
		</section>
	);
}
