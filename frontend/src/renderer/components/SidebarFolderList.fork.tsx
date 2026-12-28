import { useEffect, useLayoutEffect, useMemo, useRef, type ReactNode, type RefObject } from "react";
import { useTranslation } from "react-i18next";
import { useProjectFolders, type FolderScope, type ListedFolder } from "../hooks/useSessionFolders";
import { isUrgentMarker } from "../hooks/useSidebarGroup";
import { sessionUiKey } from "../lib/hosts";
import { getSessionRowIndicator, isSessionRowWorkingIndicator } from "../lib/session-presentation";
import { arrangeProjectSessions, closedFolderOrderKey, folderOrderKey, isPinnedWorker } from "../lib/sidebar-order";
import { nestStackedSessions, type SidebarStackPlacement } from "../lib/sidebar-stack";
import { cn } from "../lib/utils";
import { isSessionUnread, useSessionReadStore } from "../stores/session-read-store";
import { useSidebarOrderStore } from "../stores/sidebar-order-store";
import { useSidebarViewStore } from "../stores/sidebar-view-store";
import { STANDALONE_WORKSPACE_ID, type WorkspaceSession } from "../types/workspace";
import { FolderDraftRow, ProjectFolderDrag, SidebarFolderRow, type FolderSignal } from "./SidebarProjectFolders";

export const STANDALONE_FOLDER_SCOPE: FolderScope = { key: sessionUiKey(STANDALONE_WORKSPACE_ID), projectId: STANDALONE_WORKSPACE_ID };

const NO_FOLDERS: readonly ListedFolder[] = [];
const ids = (sessions: readonly WorkspaceSession[]) => sessions.map((session) => session.id);

export type FolderedSessions = {
	folders: readonly ListedFolder[];
	groups: readonly { folder: ListedFolder; sessions: WorkspaceSession[] }[];
	/** The sessions in no folder, pinned ones first. */
	unfiled: WorkspaceSession[];
	placement: ReadonlyMap<string, SidebarStackPlacement>;
};

/** Files a list's sessions in its folders. `foldered` is null while the list has no folder rows. */
export function useFolderedSessions(scope: FolderScope | null, listKey: string, sessions: WorkspaceSession[], activeSessionId: string | undefined) {
	const folders = useProjectFolders(scope);
	const naming = useSidebarViewStore((state) => scope !== null && state.folderDraft?.scopeKey === scope.key);
	const hasFolderRows = naming || Boolean(folders?.length);
	const { foldered, all } = useMemo((): { foldered: FolderedSessions | null; all: WorkspaceSession[] } => {
		if (!hasFolderRows) return { foldered: null, all: sessions };
		const arranged = arrangeProjectSessions(sessions.map((session) => ({ key: sessionUiKey(session.id, session.hostId), session })), folders ?? NO_FOLDERS);
		const placement = new Map<string, SidebarStackPlacement>();
		const nest = (entries: readonly { session: WorkspaceSession }[]) => {
			const nested = nestStackedSessions(entries.map((entry) => entry.session));
			for (const [id, place] of nested.placement) placement.set(id, place);
			return nested.ordered;
		};
		const groups = arranged.folders.map(({ folder, entries }) => ({ folder, sessions: nest(entries) }));
		const unfiled = nest([...arranged.pinned, ...arranged.rest]);
		const inOrder = (filed: WorkspaceSession[]) => [...unfiled.filter(isPinnedWorker), ...filed, ...unfiled.filter((session) => !isPinnedWorker(session))];
		return {
			foldered: {
				folders: folders ?? NO_FOLDERS,
				groups,
				unfiled,
				placement,
			},
			all: inOrder(groups.flatMap((group) => group.sessions)),
		};
	}, [folders, hasFolderRows, sessions]);

	// The sessions closed folders hide, but for the open one: next, previous and
	// closing it start from its place in the list.
	const hidden = useMemo(
		() => new Set(foldered?.groups.flatMap((group) => (group.folder.collapsed ? ids(group.sessions) : [])).filter((id) => id !== activeSessionId)),
		[activeSessionId, foldered],
	);

	useEffect(() => {
		if (!foldered) return;
		const { setSessionOrder, clearSessionOrder } = useSidebarOrderStore.getState();
		setSessionOrder(folderOrderKey(listKey), ids(all));
		setSessionOrder(closedFolderOrderKey(listKey), [...hidden]);
		return () => {
			clearSessionOrder(folderOrderKey(listKey));
			clearSessionOrder(closedFolderOrderKey(listKey));
		};
	}, [all, foldered, hidden, listKey]);

	const lastActiveId = useRef(activeSessionId);
	const revealId = useRef<string | undefined>(undefined);
	useEffect(() => {
		if (lastActiveId.current !== activeSessionId) {
			lastActiveId.current = activeSessionId;
			revealId.current = activeSessionId;
		}
		const session = revealId.current ? sessions.find(({ id }) => id === revealId.current) : undefined;
		if (!session || !folders) return;
		revealId.current = undefined;
		const key = sessionUiKey(session.id, session.hostId);
		const folder = folders.find((candidate) => candidate.sessionKeys.includes(key));
		if (folder?.collapsed) useSidebarViewStore.getState().setFolderCollapsed(folder.id, false);
	}, [activeSessionId, folders, sessions]);

	return { foldered, shown: foldered && all.filter((session) => !hidden.has(session.id)), takesFolders: folders !== undefined };
}

/** How many sessions outside folders to list before Show more. `sessionLimit` makes room for every pinned session; those in a folder need none. */
export function unfiledLimit(foldered: FolderedSessions | null, limit: number, sessionLimit: number) {
	if (!foldered) return sessionLimit;
	const filedPins = foldered.groups.reduce((count, group) => count + group.sessions.filter(isPinnedWorker).length, 0);
	return Math.max(limit, sessionLimit - filedPins);
}

/** A session list with folders: pinned sessions, then the folders, then the rest. A drag files a session instead of reordering it. */
export function FolderedSessionList({ scope, foldered, unfiled, level, flat = false, testId, activeSessionId, projectRef, onRootOver, renderRow, children }: {
	scope: FolderScope;
	foldered: FolderedSessions;
	/** The unfiled sessions to list: all of them, or those before Show more. */
	unfiled: readonly WorkspaceSession[];
	/** The folder rows' level in the sidebar tree. */
	level: number;
	/** Only the folders' own sessions hang off a rail. */
	flat?: boolean;
	testId: string;
	activeSessionId?: string;
	projectRef: RefObject<HTMLElement | null>;
	onRootOver: (over: boolean) => void;
	renderRow: (session: WorkspaceSession, options: { level: number; tree: boolean; draggingRef: RefObject<boolean> }) => ReactNode;
	/** The list's last row, such as Show more. */
	children?: ReactNode;
}) {
	const draggingRef = useRef(false);
	const row = (session: WorkspaceSession, filed = false) => renderRow(session, { level: filed ? level + 1 : level, tree: filed || !flat, draggingRef });
	return (
		<ProjectFolderDrag folders={foldered.folders} onRootOver={onRootOver} projectRef={projectRef} scope={scope}>
			{(dragging, dropId) => (
				// styles.css draws the folder rail for a compact list with this pair of attributes.
				<div className="sidebar-tree" data-standalone-folders="" data-tree-folders="compact">
					<ul className={cn("flex min-w-0 flex-col gap-0.5", flat ? "py-0.5" : "py-1", dragging && "pointer-events-none")} data-slot="sidebar-menu-sub" data-testid={testId} role="presentation">
						{unfiled.filter(isPinnedWorker).map((session) => row(session))}
						{foldered.groups.map(({ folder, sessions }) => (
							<SessionFolder
								activeSessionId={activeSessionId}
								dropOver={dropId === folder.id}
								flat={flat}
								folder={folder}
								key={folder.id}
								scope={scope}
								sessions={sessions}
								treeLevel={level}
							>
								{sessions.map((session) => row(session, true))}
							</SessionFolder>
						))}
						<FolderDraftRow flat={flat} folders={foldered.folders} projectRef={projectRef} scope={scope} />
						{unfiled.filter((session) => !isPinnedWorker(session)).map((session) => row(session))}
						{children}
					</ul>
					<DragFlag dragging={dragging} flagRef={draggingRef} />
				</div>
			)}
		</ProjectFolderDrag>
	);
}

/** Tells the memoized rows, through a ref, that a drag is under way. */
function DragFlag({ dragging, flagRef }: { dragging: boolean; flagRef: RefObject<boolean> }) {
	useLayoutEffect(() => {
		flagRef.current = dragging;
	}, [dragging, flagRef]);
	return null;
}

const INDICATOR_LABEL_KEYS = {
	working: "shell.activityWorking",
	fixing_ci: "shell.activityFixingCi",
	input: "shell.activityInput",
	review: "shell.activityReview",
	ready: "shell.activityReady",
	merged: "shell.activityMerged",
} as const;

const ATTENTION_LABEL_KEYS = {
	"CI failing": "shell.activityCiFailing",
	"Merge conflicts": "shell.activityConflicts",
	"Changes requested": "shell.activityChangesRequested",
} as const;

function attentionLabelKey(displayStatus: string | undefined) {
	return ATTENTION_LABEL_KEYS[displayStatus as keyof typeof ATTENTION_LABEL_KEYS] ?? "shell.activityAttention";
}

const SIGNAL_ORDER = ["input", "attention", "ready", "review", "unread", "fixing_ci", "working"];

/** The hidden session a closed folder speaks for: the one that asks the most of the user. */
function signalSession(sessions: readonly WorkspaceSession[], read: Parameters<typeof isSessionUnread>[1]): WorkspaceSession | undefined {
	let best: WorkspaceSession | undefined;
	let bestRank = SIGNAL_ORDER.length;
	for (const session of sessions) {
		const rank = SIGNAL_ORDER.indexOf(getSessionRowIndicator(session) ?? (isSessionUnread(session, read) ? "unread" : ""));
		if (rank < 0 || rank >= bestRank) continue;
		best = session;
		bestRank = rank;
	}
	return best;
}

function SessionFolder({ activeSessionId, dropOver, flat, folder, scope, sessions, treeLevel, children }: {
	activeSessionId?: string;
	dropOver: boolean;
	flat: boolean;
	folder: ListedFolder;
	scope: FolderScope;
	sessions: readonly WorkspaceSession[];
	treeLevel: number;
	children: ReactNode;
}) {
	const { t } = useTranslation();
	const signalId = useSessionReadStore((state) => (folder.collapsed ? signalSession(sessions, state)?.id : undefined));
	const session = sessions.find(({ id }) => id === signalId);
	let signal: FolderSignal | null = null;
	if (session) {
		const indicator = getSessionRowIndicator(session);
		signal = {
			indicator,
			urgent: !indicator || isUrgentMarker(isSessionRowWorkingIndicator(indicator) ? null : indicator),
			label: indicator ? t(indicator === "attention" ? attentionLabelKey(session.displayStatus) : INDICATOR_LABEL_KEYS[indicator]) : t("threads.unread"),
			session,
		};
	}
	return (
		<SidebarFolderRow
			containsActive={sessions.some(({ id }) => id === activeSessionId)}
			count={sessions.length}
			detailed={false}
			dropOver={dropOver}
			flat={flat}
			folder={folder}
			scope={scope}
			signal={signal}
			treeLevel={treeLevel}
		>
			{children}
		</SidebarFolderRow>
	);
}
