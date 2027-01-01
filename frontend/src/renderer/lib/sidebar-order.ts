import {
	attentionZone,
	CLOUD_PROJECT_KIND,
	isOrchestratorSession,
	sessionNeedsAttention,
	sortedWorkerSessions,
	ownScratchpadWorkspaces,
	STANDALONE_PROJECT_KIND,
	STANDALONE_WORKSPACE_ID,
	type WorkspaceSession,
	type WorkspaceSummary,
} from "../types/workspace";
import { parseRefKey, sessionUiKey } from "./hosts";

/** What the sidebar's hide preference needs to tell one project row from another. */
export type HideableProject = Pick<WorkspaceSummary, "id" | "hostId" | "kind" | "cloudOrgId">;

const REMOTE_KEY_PREFIX = "remote:";
const CLOUD_KEY_PREFIX = "cloud:";

/**
 * A hidden project's key: the sidebar's per-machine row key, so the same
 * project id on two machines (or here and on a remote host) hides separately.
 * Local and Cloud projects both have no host and their ids can match, so a
 * Cloud project is keyed by its organization too.
 */
export function hiddenProjectKey(project: HideableProject): string {
	if (!project.hostId && project.kind === CLOUD_PROJECT_KIND) {
		return `${CLOUD_KEY_PREFIX}${encodeURIComponent(project.cloudOrgId ?? "")}:${encodeURIComponent(project.id)}`;
	}
	return sessionUiKey(project.id, project.hostId);
}

export function withoutHiddenProjects<T extends HideableProject>(projects: readonly T[], hiddenProjectKeys: readonly string[]): T[] {
	const hidden = new Set(hiddenProjectKeys);
	return projects.filter((project) => !hidden.has(hiddenProjectKey(project)));
}

/**
 * Puts a reordered list back into the full saved order: each listed id takes
 * the next slot a listed id held, so ids that are not listed (hidden projects,
 * the Sessions section's own) keep their places. Listed ids the saved order
 * has not seen go last.
 */
export function mergeListedOrder(savedOrder: readonly string[], listed: readonly string[]): string[] {
	const listedIds = new Set(listed);
	const queue = [...listed];
	const merged = savedOrder.map((id) => (listedIds.has(id) ? queue.shift()! : id));
	return [...merged, ...queue];
}

/** Project lists the sidebar has confirmed, for pruning hide preferences. */
export type HiddenProjectsSnapshot = {
	/** Every local and Cloud project, once the local list and every Cloud source have loaded. */
	projects?: readonly HideableProject[];
	/** Each remote host whose project list was read on its current connection, with its project ids. */
	remote: ReadonlyMap<string, readonly string[]>;
};

/**
 * Drops hide preferences for projects removed outside this app (for example
 * `ao project rm`), so adding the same folder again does not start hidden,
 * and moves a hide saved under a bare id to the Cloud project it named
 * before Cloud projects had their own key. Keys are kept while their list is
 * unconfirmed. Cloud keys are never pruned here, and neither is a remote
 * Sessions row, which a host lists only while it holds sessions.
 */
export function reconcileHiddenProjectKeys(keys: readonly string[], snapshot: HiddenProjectsSnapshot): string[] {
	const next: string[] = [];
	const keep = (key: string) => {
		if (!next.includes(key)) next.push(key);
	};
	const projects = snapshot.projects;
	const localIds = projects && new Set(projects.filter((project) => !project.hostId && project.kind !== CLOUD_PROJECT_KIND).map((project) => project.id));
	const cloudKeys = new Map((projects ?? []).filter((project) => !project.hostId && project.kind === CLOUD_PROJECT_KIND).map((project) => [project.id, hiddenProjectKey(project)]));
	for (const key of keys) {
		if (key.startsWith(REMOTE_KEY_PREFIX)) {
			let ref: { host: string; id: string } | undefined;
			try {
				ref = parseRefKey(key.slice(REMOTE_KEY_PREFIX.length));
			} catch {}
			const ids = ref && snapshot.remote.get(ref.host);
			if (!ref || !ids || ref.id === STANDALONE_WORKSPACE_ID || ids.includes(ref.id)) keep(key);
			continue;
		}
		if (key.startsWith(CLOUD_KEY_PREFIX) || !localIds || localIds.has(key)) {
			keep(key);
			continue;
		}
		const cloudKey = cloudKeys.get(key);
		if (cloudKey) keep(cloudKey);
	}
	return next;
}

/**
 * Items listed in `order` keep that order; items it has never seen are placed
 * before (`"start"`) or after (`"end"`) the ones it has. The sidebar uses this
 * for drag-reordered projects and sessions.
 */
export function applyOrder<T>(
	items: readonly T[],
	idOf: (item: T) => string,
	order: readonly string[],
	unplaced: "start" | "end",
): T[] {
	if (order.length === 0) return [...items];
	const byId = new Map(items.map((item) => [idOf(item), item]));
	const placed = order.flatMap((id) => {
		const item = byId.get(id);
		return item ? [item] : [];
	});
	const placedIds = new Set(order);
	const rest = items.filter((item) => !placedIds.has(idOf(item)));
	return unplaced === "start" ? [...rest, ...placed] : [...placed, ...rest];
}

/** Stable partition: pinned ids first, each group keeping its incoming order. */
export function pinnedFirst<T>(items: readonly T[], idOf: (item: T) => string, pinnedIds: readonly string[]): T[] {
	if (pinnedIds.length === 0) return [...items];
	const pinned = new Set(pinnedIds);
	return [...items.filter((item) => pinned.has(idOf(item))), ...items.filter((item) => !pinned.has(idOf(item)))];
}

export function orderedSidebarProjects(workspaces: readonly WorkspaceSummary[], projectOrder: readonly string[], pinnedProjectIds: readonly string[]) {
	return pinnedFirst(applyOrder(workspaces, (item) => item.id, projectOrder, "start"), (item) => item.id, pinnedProjectIds);
}

/** A worker the user pinned. Pins live in the session's own sidebar group. */
export function isPinnedWorker(session: WorkspaceSession): boolean {
	return session.isPinned === true && !isOrchestratorSession(session);
}

/**
 * A group's saved drag order, kept per part. A row that gains or loses its pin
 * after the drag is new to its part, so a fresh pin still lands on top instead
 * of taking the slot it had while unpinned.
 */
export type GroupOrder = { readonly pinned: readonly string[]; readonly rest: readonly string[] };

export const EMPTY_GROUP_ORDER: GroupOrder = { pinned: [], rest: [] };

/** Splits a group's shown order into its parts, by each session's pin now. */
export function splitGroupOrder(order: readonly string[], sessions: readonly WorkspaceSession[]): GroupOrder {
	const pinned = new Set(sessions.filter(isPinnedWorker).map((session) => session.id));
	return { pinned: order.filter((id) => pinned.has(id)), rest: order.filter((id) => !pinned.has(id)) };
}

/**
 * Drops each listed session from the saved part it no longer belongs to, so a
 * session that loses or regains its pin is new to its part and is not put back
 * in its old slot. Sessions that kept their pin state keep their drag order.
 * Returns `order` itself when nothing changed.
 */
export function pruneGroupOrder(order: GroupOrder, sessions: readonly WorkspaceSession[]): GroupOrder {
	const listed = new Set(sessions.map((session) => session.id));
	const pinnedNow = new Set(sessions.filter(isPinnedWorker).map((session) => session.id));
	const pinned = order.pinned.filter((id) => !listed.has(id) || pinnedNow.has(id));
	const rest = order.rest.filter((id) => !listed.has(id) || !pinnedNow.has(id));
	return pinned.length === order.pinned.length && rest.length === order.rest.length ? order : { pinned, rest };
}

/**
 * One sidebar group's sessions (a project's, or the Sessions section's) in
 * the order the group lists them: its pinned workers on top, newest pin first,
 * then everything else. A drag order reorders each part within itself, so a
 * drag never moves a row across the pin boundary. `arrangeRest` sorts the
 * unpinned part further (a project floats sessions that need attention).
 */
export function orderGroupSessions(
	sessions: readonly WorkspaceSession[],
	order: GroupOrder,
	arrangeRest: (rest: WorkspaceSession[]) => WorkspaceSession[] = (rest) => rest,
): WorkspaceSession[] {
	const pinned = sessions.filter(isPinnedWorker).sort((a, b) => pinnedTime(b) - pinnedTime(a));
	const rest = sessions.filter((session) => !isPinnedWorker(session));
	const idOf = (session: WorkspaceSession) => session.id;
	return [...applyOrder(pinned, idOf, order.pinned, "start"), ...arrangeRest(applyOrder(rest, idOf, order.rest, "start"))];
}

/**
 * A project's sessions in the order its list shows them: pinned sessions outside
 * folders, then its folders, then the rest. Each part keeps the incoming order.
 * Folder keys without a listed session (archived, deleted, offline) are skipped.
 * With `pinnedFolder`, every pinned session goes in `pinned`, filed or not, for the list's Pinned folder.
 * An unpinned session `lifts` accepts goes in `lifted`, which the list shows after the pinned ones, above the folders.
 */
export function arrangeProjectSessions<T extends { key: string; session: WorkspaceSession }, F extends { sessionKeys: readonly string[] }>(
	entries: readonly T[],
	folders: readonly F[],
	pinnedFolder = false,
	lifts?: (entry: T, filed: boolean) => boolean,
): { lifted: T[]; pinned: T[]; folders: { folder: F; entries: T[] }[]; rest: T[] } {
	const grouped = folders.map((folder) => ({ folder, entries: [] as T[] }));
	const folderOf = new Map(grouped.flatMap((group) => group.folder.sessionKeys.map((key) => [key, group] as const)));
	const lifted: T[] = [];
	const pinned: T[] = [];
	const rest: T[] = [];
	for (const entry of entries) {
		const isPinned = isPinnedWorker(entry.session);
		const folder = folderOf.get(entry.key);
		if (!isPinned && lifts?.(entry, folder !== undefined)) lifted.push(entry);
		else ((pinnedFolder && isPinned ? undefined : folder?.entries) ?? (isPinned ? pinned : rest)).push(entry);
	}
	return { lifted, pinned, folders: grouped, rest };
}

/** A session's slot in one part of its group's saved order: next to the session `id`. */
export type SessionSlot = { id: string; edge: "before" | "after" };
export type SessionPlace = SessionSlot & { key: string; pinned: boolean };
/** Saves a dragged place, and returns how to undo it: back beside its nearest old neighbour that `stays`, or out of the order when none does. */
export type PlaceSession = (place: SessionPlace) => (stays: (key: string) => boolean) => void;

/** Moves a session within one part of its group. The other part keeps it until its pin settles. */
export function placeInGroupOrder(order: GroupOrder, { key, pinned, id, edge }: SessionPlace): GroupOrder {
	const part = pinned ? "pinned" : "rest";
	const next = order[part].filter((other) => other !== key);
	const at = next.indexOf(id);
	if (at < 0) return order;
	next.splice(edge === "after" ? at + 1 : at, 0, key);
	return { ...order, [part]: next };
}

/** Adds the rows a list shows but its order does not place yet, on top as they show; one whose pin is still saving keeps its old slot too. */
export function coverGroupOrder(order: GroupOrder, shown: GroupOrder): GroupOrder {
	const cover = (saved: readonly string[], keys: readonly string[]) => [...keys.filter((key) => !saved.includes(key)), ...saved];
	return { pinned: cover(order.pinned, shown.pinned), rest: cover(order.rest, shown.rest) };
}

/** A session's own slot in its group: next to the nearest neighbour that still `stays` there. Null when none does. */
export function slotAmong(keys: readonly string[], key: string, stays: (key: string) => boolean): SessionSlot | null {
	const at = keys.indexOf(key);
	if (at < 0) return null;
	const above = keys.slice(0, at).reverse().find(stays);
	if (above !== undefined) return { id: above, edge: "after" };
	const below = keys.slice(at + 1).find(stays);
	return below === undefined ? null : { id: below, edge: "before" };
}

/** One place in a list with folders that keeps its own order: a folder's sessions, or the loose ones. */
export type DropGroup = { id: string; keys: readonly string[] };
/** A band of the list, and the drop target it stands for: a folder to file in, a row to land above, or a group's end. */
export type DropZone = { over: string; top: number; bottom: number };
type BoxOf = (id: string) => { top: number; bottom: number } | undefined;

export function groupEndDropId(groupId: string): string {
	return `end:${groupId}`;
}

/** The bands a dragged session can be over, top to bottom. `groups` ends with the loose sessions, `rootId`. */
export function sessionDropZones(groups: readonly DropGroup[], rootId: string, boxOf: BoxOf): DropZone[] {
	const zones: DropZone[] = [];
	for (const { id, keys } of groups) {
		const rows = keys.flatMap((key) => {
			const box = boxOf(key);
			return box ? [{ key, top: box.top, bottom: box.bottom }] : [];
		});
		const folder = id === rootId ? undefined : boxOf(id);
		if (folder) zones.push({ over: id, top: folder.top, bottom: rows[0]?.top ?? folder.bottom });
		if (rows.length === 0) {
			const bottom = zones.at(-1)?.bottom;
			if (id === rootId && bottom !== undefined) zones.push({ over: rootId, top: bottom, bottom });
			continue;
		}
		let top = rows[0].top;
		for (const row of rows) {
			const middle = (row.top + row.bottom) / 2;
			zones.push({ over: row.key, top, bottom: middle });
			top = middle;
		}
		zones.push({ over: groupEndDropId(id), top, bottom: folder?.bottom ?? rows[rows.length - 1].bottom });
	}
	return zones;
}

/** The bands a dragged folder can be over: above each folder, or after the last one. */
export function folderDropZones(folderIds: readonly string[], rootId: string, boxOf: BoxOf): DropZone[] {
	return sessionDropZones([{ id: rootId, keys: folderIds }], rootId, boxOf);
}

export function dropZoneAt(zones: readonly DropZone[], y: number): DropZone | undefined {
	return zones.filter((zone) => zone.top <= y).at(-1);
}

/** The id the sidebar keeps a list's Pinned folder's fold under. It is not a folder the daemon keeps. */
export function pinnedFolderId(scopeKey: string): string {
	return `@pinned:${scopeKey}`;
}

/**
 * Row keys of the workers another project's orchestrator started. The daemon
 * files those only in that orchestrator's project (`IsListedInProject`), though
 * the sidebar lists them in their own.
 */
export function sessionsFiledElsewhere(workspaces: readonly WorkspaceSummary[]): ReadonlySet<string> {
	const onDaemon = workspaces.filter((workspace) => workspace.kind !== CLOUD_PROJECT_KIND);
	const projectOfOrchestrator = new Map(
		onDaemon
			.filter((workspace) => workspace.kind !== STANDALONE_PROJECT_KIND)
			.flatMap(({ hostId, id, sessions }) => sessions.filter((session) => session.kind === "orchestrator").map((session) => [sessionUiKey(session.id, hostId), id] as const)),
	);
	return new Set(
		onDaemon.flatMap(({ hostId, id, sessions }) =>
			sessions
				.filter(({ parentHostId, parentSessionId }) => {
					const owner = parentSessionId && !parentHostId ? projectOfOrchestrator.get(sessionUiKey(parentSessionId, hostId)) : undefined;
					return owner !== undefined && owner !== id;
				})
				.map((session) => sessionUiKey(session.id, hostId))),
	);
}

/**
 * `sessionOrders` key the Sessions list publishes under while it is not grouped
 * by project: every listed session's `sessionUiKey`, in the
 * order shown. Keyboard navigation then follows that list instead.
 */
export const FLAT_SESSION_ORDER_KEY = "@sidebar/flat";
export const FLAT_ATTENTION_ORDER_KEY = "@sidebar/attention";

/** `sessionOrders` keys of a list with folders: every session in the order shown, and the ones closed folders hide. */
export const folderOrderKey = (listKey: string) => `@sidebar/folders/${listKey}`;
export const closedFolderOrderKey = (listKey: string) => `@sidebar/closed-folders/${listKey}`;

export type SidebarNavSession = {
	sessionId: string;
	projectId: string;
	hostId?: string;
	session: WorkspaceSession;
};

export type SidebarOrderInput = {
	includeCollapsed?: boolean;
	workspaces: readonly WorkspaceSummary[];
	remoteWorkspaces?: readonly WorkspaceSummary[];
	/** Saved drag order of the project list. */
	projectOrder?: readonly string[];
	/** Projects pinned to the top of the list. */
	pinnedProjectIds?: readonly string[];
	/** Drag order of each project's sessions, keyed by `sessionUiKey(projectId, hostId)`. */
	sessionOrders?: Readonly<Record<string, readonly string[]>>;
	/** Projects hidden from the sidebar, keyed by `hiddenProjectKey`. */
	hiddenProjectKeys?: readonly string[];
};

/**
 * Sessions the sidebar lists for one project: workers only, terminated ones
 * and bot sessions dropped (the Bots section lists those).
 */
function listedSessions(
	workspace: WorkspaceSummary,
	sessionOrders: SidebarOrderInput["sessionOrders"],
	includeCollapsed: boolean,
): WorkspaceSession[] {
	const visible = sortedWorkerSessions(workspace.sessions).filter((session) => session.isTerminated !== true);
	// The published order is what the group shows now, so splitting it by each
	// session's current pin reproduces that list exactly.
	// Own keys only: a project id can be an Object property name such as "constructor".
	const key = sessionUiKey(workspace.id, workspace.hostId);
	const published = (orderKey: string) => (sessionOrders && Object.hasOwn(sessionOrders, orderKey) ? sessionOrders[orderKey] : undefined);
	const foldered = published(folderOrderKey(key));
	if (foldered) {
		const closed = new Set(includeCollapsed ? [] : published(closedFolderOrderKey(key)));
		return applyOrder(visible, (session) => session.id, foldered, "start").filter((session) => !closed.has(session.id));
	}
	const saved = published(key);
	return orderGroupSessions(visible, splitGroupOrder(saved ?? [], visible));
}

/**
 * Every session reachable from the sidebar, in the order the sidebar shows
 * them: Sessions (the projectless agents), then projects (pinned first) in the
 * user's order, then remote hosts, leaving out hidden projects. Each group lists its own pinned sessions
 * first. A session is listed once, keyed by host. Keyboard navigation and the
 * V1 ⌘1–9 jump both walk this list so they always agree with what is on screen.
 */
export function buildSidebarSessionOrder({
	includeCollapsed = false,
	workspaces,
	remoteWorkspaces = [],
	projectOrder = [],
	pinnedProjectIds = [],
	sessionOrders,
	hiddenProjectKeys = [],
}: SidebarOrderInput): SidebarNavSession[] {
	const entries: SidebarNavSession[] = [];
	const seen = new Set<string>();
	const add = (session: WorkspaceSession, workspace: WorkspaceSummary) => {
		const key = sessionUiKey(session.id, session.hostId ?? workspace.hostId);
		if (seen.has(key)) return;
		seen.add(key);
		entries.push({
			sessionId: session.id,
			projectId: workspace.id,
			hostId: session.hostId ?? workspace.hostId,
			session,
		});
	};

	const scratchpads = ownScratchpadWorkspaces(workspaces);
	// The Sessions section, above Projects, lists its local sessions and the
	// person's Cloud standalone agents as one list, in its own order; each agent
	// still routes by its project.
	const scratchpadOf = new Map(scratchpads.flatMap((workspace) => workspace.sessions.map((session) => [session.id, workspace] as const)));
	const scratchpad: WorkspaceSummary = {
		...(scratchpads.find((workspace) => workspace.kind === STANDALONE_PROJECT_KIND) ??
			{ id: STANDALONE_WORKSPACE_ID, name: "", kind: STANDALONE_PROJECT_KIND, path: "" }),
		sessions: scratchpads.flatMap((workspace) => workspace.sessions),
	};
	for (const session of listedSessions(scratchpad, sessionOrders, includeCollapsed)) add(session, scratchpadOf.get(session.id) ?? scratchpad);
	// A hidden project's sessions are not on screen, so they are not stepped through.
	const hidden = new Set(hiddenProjectKeys);
	const listed = (workspace: WorkspaceSummary) => !hidden.has(hiddenProjectKey(workspace));
	const projects = workspaces.filter((workspace) => !scratchpads.includes(workspace) && listed(workspace));
	const orderedProjects = orderedSidebarProjects(projects, projectOrder, pinnedProjectIds);
	for (const workspace of orderedProjects) {
		for (const session of listedSessions(workspace, sessionOrders, includeCollapsed)) add(session, workspace);
	}
	for (const workspace of remoteWorkspaces.filter(listed)) {
		for (const session of listedSessions(workspace, sessionOrders, includeCollapsed)) add(session, workspace);
	}
	const flatOrder = (includeCollapsed && sessionOrders?.[FLAT_ATTENTION_ORDER_KEY]) || sessionOrders?.[FLAT_SESSION_ORDER_KEY];
	if (!flatOrder) return entries;
	// Flat list: walk the rows in the order shown.
	const byKey = new Map(entries.map((entry) => [sessionUiKey(entry.sessionId, entry.hostId), entry]));
	return flatOrder.flatMap((key) => {
		const entry = byKey.get(key);
		return entry ? [entry] : [];
	});
}

function pinnedTime(session: WorkspaceSession): number {
	return session.pinnedAt ? new Date(session.pinnedAt).getTime() || 0 : 0;
}

export function sessionWantsAttention(session: WorkspaceSession): boolean {
	return attentionZone(session) === "merge" || sessionNeedsAttention(session);
}

type NavCursor = { sessionId?: string; hostId?: string };

function indexOfCurrent<T extends { sessionId: string; hostId?: string }>(list: readonly T[], current: NavCursor): number {
	if (!current.sessionId) return -1;
	return list.findIndex((entry) => entry.sessionId === current.sessionId && (entry.hostId ?? "") === (current.hostId ?? ""));
}

/**
 * The entry `direction` steps from the current session, wrapping at the ends,
 * optionally skipping entries that fail `accept`. With no current session
 * (home, a project board) forward starts at the first entry and backward at
 * the last. The current session itself is never returned.
 */
export function stepSessionNav<T extends { sessionId: string; hostId?: string }>(
	list: readonly T[],
	current: NavCursor,
	direction: -1 | 1,
	accept: (entry: T) => boolean = () => true,
): T | undefined {
	const currentIndex = indexOfCurrent(list, current);
	const start = currentIndex === -1 ? (direction === 1 ? -1 : list.length) : currentIndex;
	for (let step = 1; step <= list.length; step += 1) {
		const index = (((start + direction * step) % list.length) + list.length) % list.length;
		if (index === currentIndex) return undefined;
		if (accept(list[index])) return list[index];
	}
	return undefined;
}
