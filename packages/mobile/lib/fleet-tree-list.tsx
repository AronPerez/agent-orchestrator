import { useFocusEffect, useRouter } from "expo-router";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactElement, type RefObject } from "react";
import {
	AccessibilityInfo,
	Alert,
	BackHandler,
	FlatList,
	Keyboard,
	Platform,
	Pressable,
	RefreshControl,
	ScrollView,
	StyleSheet,
	Text,
	View,
	type LayoutRectangle,
	type ScrollViewProps,
	type ViewProps,
} from "react-native";
import { SafeAreaListener, SafeAreaProvider, SafeAreaView } from "react-native-safe-area-context";
import Svg, { Circle, Defs, Pattern, Rect } from "react-native-svg";
import { fleetReportsGoTo } from "../../product-ui/src/fleet-teams";
import {
	fleetState,
	fleetStateOrder,
	fleetTeamKeys,
	isFleetSessionArchived,
	limitFleetCollapsePreferences,
	narrowFleet,
	rememberFleetCollapsePreference,
	type FleetMachineNode,
	type FleetParentUnavailableReason,
	type FleetProjectNode,
	type FleetSessionNode,
	type FleetState,
} from "../../product-ui/src/fleet-tree";
import { AppSymbol } from "./AppSymbol";
import { ApiError, canChangeSessionManager, changeSessionManager, getSession, type DashboardSession } from "./api";
import { ArchivedWorkerRow } from "./archived-worker-row";
import { archivedSessionHref, rememberArchivedRow } from "./session/sessionRoute";
import { useArchivedSessions, type ArchiveSource } from "./archive/useArchivedSessions";
import { boardOrderAt, isArchived } from "./agentsView";
import { relativeTime } from "./notificationView";
import { ARCHIVE_CLOUD_SESSION_CONFIRM } from "./cloud/sessionMenu";
import { isCloudHost } from "./cloud/mapping";
import type { ServerConfig } from "./config";
import { userFacingError } from "./connectionError";
import { contractTimeLeft } from "./contractTimeLeft";
import {
	readFleetCollapsePreferences,
	writeFleetCollapsePreferences,
} from "./fleet-collapse-store";
import {
	allLiveOrchestrators,
	buildMobileFleetTree,
	countMobileFleetStates,
	indexMobileFleet,
	isMobileFleetTeam,
	mobileFleetAncestors,
	mobileFleetCollapsedKeys,
	mobileFleetNames,
	mobileFleetProjectName,
	mobileFleetResults,
	mobileFleetSearchText,
	mobileFleetStateLabel,
	sessionPullRequests,
	type MobileFleetEntry,
	type MobileFleetHost,
	type MobileFleetNode,
	type MobileFleetSession,
} from "./fleet-tree-model";
import { freshnessLine } from "./machineFreshness";
import { haptics } from "./haptics";
import { Feather, type FeatherIconName } from "./icons";
import {
	hostedRowKey,
	hostedSessionKey,
	sessionHostId,
	type HostedOrchestrator,
	type HostedProject,
	type HostedSession,
} from "./hostedRows";
import { prLifecycle, prRowStatus } from "./prView";
import { refreshControlColors } from "./refreshControlColors";
import { sessionTitle } from "./sessionStatus";
import { managerSheetRoute, type ManagerChoice } from "./sheetResult";
import { statusVisual, type Theme } from "./theme";
import { useTheme, useThemedStyles } from "./ThemeProvider";
import { ToastHost } from "./Toast";
import { Button, Dot, EmptyState } from "./ui";
import { fontScaleCap, gutter, iconSize, press, radius, space, stateOpacity, touchTarget, type } from "./tokens";
import { rowDividerWidth } from "./divider";
import { breakAfterDots, keepPartsWhole } from "./lineBreaks";
import { useApp } from "./store";
import { useClosedParents } from "./useClosedParents";
import { MINUTE_MS, useNow } from "./useNow";
import { useToast } from "./useToast";
import { ARCHIVE_SESSION_CONFIRM } from "./worker-action-model";
import { WorkerListRow } from "./worker-list-row";

type ProjectRow = { kind: "project"; key: string; depth: number; node: FleetProjectNode<MobileFleetSession> };
type MachineRow = { kind: "machine"; key: string; depth: number; node: FleetMachineNode<MobileFleetSession> };
type SessionRow = {
	kind: "session";
	key: string;
	depth: number;
	node: FleetSessionNode<MobileFleetSession>;
	/** The session runs on a different machine from the branch it is drawn under. */
	otherMachine: boolean;
};
type ArchiveHeaderRow = { kind: "archive"; key: string };
type ArchivedSessionRow = { kind: "archived"; key: string; session: DashboardSession };
type ArchiveStatusRow = { kind: "archive-status"; key: string };
export type MobileFleetRow = ProjectRow | MachineRow | SessionRow | ArchiveHeaderRow | ArchivedSessionRow | ArchiveStatusRow;

/** A manager just chosen here, shown until a read that began after it has brought the row. */
type ManagerMove = { key: string; managerSessionId?: string; /** The row before the change. */ row?: HostedSession; readAgain: boolean };

/** Changes who a session reports to. Answers the manager it has now, that it did not move, or that nobody could say. */
async function storeManager(config: ServerConfig, sessionId: string, managerSessionId: string | null): Promise<{ stored?: string } | "not moved" | "unknown"> {
	try {
		return { stored: await changeSessionManager(config, sessionId, managerSessionId) };
	} catch (cause) {
		// Only a 4xx says that nothing was stored. After anything else the change can still
		// arrive, so the machine is asked, and the old manager there proves nothing.
		if (cause instanceof ApiError && cause.status >= 400 && cause.status < 500) return "not moved";
	}
	const session = await getSession(config, sessionId).catch(() => undefined);
	return session && session.managerSessionId === (managerSessionId ?? undefined) ? { stored: session.managerSessionId } : "unknown";
}

type MissingAncestor = { key: string; hostId: string; sessionId: string };
type LineageRow = { id: string; hostId: string; parentHostId?: string; parentSessionId?: string; managerSessionId?: string };
type AncestorController = { hostId: string; controller: AbortController };
type AncestorFailure = { hostId: string; count: number; retryAt: number };
type AncestorRetryTimer = { hostId: string; timer: ReturnType<typeof setTimeout> };

const ANCESTOR_RETRY_BASE_MS = 1_000;
const ANCESTOR_RETRY_MAX_MS = 30_000;

function resolveFleetLineage(
	liveSessions: readonly HostedSession[],
	orchestrators: readonly HostedOrchestrator[],
	candidates: readonly HostedSession[],
	/** Each stands in for its own look-up until that answers. */
	kept: ReadonlyMap<string, HostedSession>,
): { ancestors: HostedSession[]; missing: MissingAncestor[] } {
	const current = new Map<string, LineageRow>();
	for (const session of liveSessions) current.set(hostedRowKey(session.hostId, session.id), session);
	for (const orchestrator of orchestrators) current.set(hostedRowKey(orchestrator.hostId, orchestrator.id), orchestrator);
	const history = new Map(candidates.map((session) => [hostedRowKey(session.hostId, session.id), session]));
	const ancestors = new Map<string, HostedSession>();
	const missing = new Map<string, MissingAncestor>();
	const visited = new Set<string>();

	const find = (hostId: string, sessionId: string): LineageRow | undefined => {
		const key = hostedRowKey(hostId, sessionId);
		const available = current.get(key);
		if (available) return available;
		const lookedUp = history.get(key);
		if (!lookedUp) missing.set(key, { key, hostId, sessionId });
		const historical = lookedUp ?? kept.get(key);
		if (historical) ancestors.set(key, historical);
		return historical;
	};
	const visit = (row: LineageRow) => {
		const rowKey = hostedRowKey(row.hostId, row.id);
		if (visited.has(rowKey)) return;
		visited.add(rowKey);
		const manager = row.managerSessionId ? find(row.hostId, row.managerSessionId) : undefined;
		const starter = row.parentSessionId ? find(row.parentHostId || row.hostId, row.parentSessionId) : undefined;
		// The starter of a session with a manager is only named, so nobody above it is needed.
		const above = row.managerSessionId ? manager : starter;
		if (above) visit(above);
	};

	for (const session of liveSessions) visit(session);
	for (const orchestrator of orchestrators) visit(orchestrator);
	return { ancestors: [...ancestors.values()], missing: [...missing.values()] };
}

const NO_KEYS: ReadonlySet<string> = new Set();
const CHIP_HEIGHT = 32;

const stateLabels: Record<FleetState, string> = {
	action: "needs you",
	merge: "ready",
	pending: "in review",
	working: "working",
	idle: "idle",
	done: "done",
};
const chipLabel = (state: FleetState) => stateLabels[state].charAt(0).toUpperCase() + stateLabels[state].slice(1);
const countAll = (counts: Record<FleetState, number>) => fleetStateOrder.reduce((sum, state) => sum + counts[state], 0);

function rollupText(nodes: readonly FleetSessionNode<MobileFleetSession>[], leadIns: ReadonlySet<string>): string {
	const counts = countMobileFleetStates(nodes, leadIns);
	return fleetStateOrder
		.filter((state) => counts[state] > 0)
		.map((state) => `${counts[state]} ${stateLabels[state]}`)
		.join(" · ");
}

const fleetSessions = (projects: readonly FleetProjectNode<MobileFleetSession>[]) =>
	projects.flatMap((project) => project.machines.flatMap((machine) => machine.sessions));

function flattenRows(
	projects: readonly FleetProjectNode<MobileFleetSession>[],
	collapsed: ReadonlySet<string>,
): MobileFleetRow[] {
	const rows: MobileFleetRow[] = [];
	const addSessions = (nodes: readonly FleetSessionNode<MobileFleetSession>[], depth: number, machineId: string) => {
		for (const node of nodes) {
			rows.push({ kind: "session", key: node.key, depth, node, otherMachine: node.machineId !== machineId });
			if (!collapsed.has(node.key)) addSessions(node.children, depth + 1, machineId);
		}
	};
	for (const node of projects) {
		rows.push({ kind: "project", key: node.key, depth: 0, node });
		if (collapsed.has(node.key)) continue;
		for (const machine of node.machines) {
			rows.push({ kind: "machine", key: machine.key, depth: 1, node: machine });
			if (!collapsed.has(machine.key)) addSessions(machine.sessions, 2, machine.machine.id);
		}
	}
	return rows;
}

const parentUnavailableLabels: Record<FleetParentUnavailableReason, string> = {
	"missing": "Parent unavailable",
	"machine-offline": "Parent's machine not connected",
	"machine-unknown": "Parent on an unknown machine",
};

function parentUnavailableText(node: FleetSessionNode<MobileFleetSession>): string | undefined {
	return node.parentUnavailableReason ? parentUnavailableLabels[node.parentUnavailableReason] : undefined;
}

function rowHasChildren(row: ProjectRow | MachineRow | SessionRow): boolean {
	if (row.kind === "project") return row.node.machines.length > 0;
	if (row.kind === "machine") return row.node.sessions.length > 0;
	return row.node.children.length > 0;
}

function isWorkerSession(source: DashboardSession | { projectId: string }): source is DashboardSession {
	return "branch" in source && source.kind !== "orchestrator";
}

function sessionRole(node: FleetSessionNode<MobileFleetSession>): "Orchestrator" | "Manager" | "Worker" {
	if (node.role === "orchestrator") return "Orchestrator";
	if (node.role === "manager") return "Manager";
	return "Worker";
}

function connectionLabel(host: MobileFleetHost | undefined): string | undefined {
	if (host?.connection === "connecting") return "Connecting…";
	return host?.connection === "closed" ? "Offline" : undefined;
}

/** What an empty "Needs you" list says once every machine is read: the desktop's sentence. */
const stillWorkingText = (count: number): string =>
	`${count} ${count === 1 ? "session is" : "sessions are"} working. You can leave Fleet open or check progress.`;

/** Why an empty "Needs you" list cannot be trusted, in the words the app uses for each cause. */
function unreadReasons(hosts: readonly MobileFleetHost[], phoneOffline: boolean): string[] {
	const staleText = (machine?: string, freshness?: MobileFleetHost["freshness"]) =>
		freshnessLine({ machine, freshness, lastSyncAt: 0, phoneOffline, now: 0 })?.text;
	const reasons = phoneOffline ? [staleText()] : hosts.map((host) => {
		const name = host.name || host.hostId;
		const connection = connectionLabel(host);
		return connection ? `${name} · ${connection}` : staleText(name, host.freshness);
	});
	return reasons.filter((reason) => reason !== undefined);
}

/** How long after a tap a second one still counts as a double tap. */
const DOUBLE_TAP_MS = 500;

/** The desktop's icon for each role. */
const roleIcons: Record<MobileFleetNode["role"], FeatherIconName> = { orchestrator: "workflow", manager: "users", worker: "bot" };

/** The blue edge around the session the path leads to. */
const PATH_LAST_EDGE_WIDTH = 1;
/** Points between the dots, as on the desktop map's ground. */
const GROUND_DOT_SPACING = 20;
/** Taller and wider than any path. A size in percent keeps its first height on iOS when the path grows. */
const GROUND_SIZE = 10_000;

/** The desktop map's dotted ground, behind the path. */
function FleetPathGround() {
	const theme = useTheme();
	return (
		<View
			accessibilityElementsHidden
			importantForAccessibility="no-hide-descendants"
			pointerEvents="none"
			style={StyleSheet.absoluteFill}
			testID="fleet-path-ground"
		>
			<Svg width="100%" height="100%">
				<Defs>
					<Pattern id="dots" width={GROUND_DOT_SPACING} height={GROUND_DOT_SPACING} patternUnits="userSpaceOnUse">
						<Circle cx={GROUND_DOT_SPACING / 2} cy={GROUND_DOT_SPACING / 2} r={1} fill={theme.textTertiary} fillOpacity={0.22} />
					</Pattern>
				</Defs>
				<Rect width={GROUND_SIZE} height={GROUND_SIZE} fill="url(#dots)" />
			</Svg>
		</View>
	);
}

/** Computer, project and everyone above the session, down to the session itself. */
function FleetSessionPath({ node, ancestors, machineName, projectName }: {
	node: MobileFleetNode;
	/** Nearest first. */
	ancestors: readonly MobileFleetNode[];
	machineName: string;
	projectName: string;
}) {
	const theme = useTheme();
	const styles = useThemedStyles(makeStyles);
	const unavailable = parentUnavailableText(ancestors.at(-1) ?? node);
	const icon = (name: FeatherIconName) => <Feather name={name} size={iconSize.sm} color={theme.textSecondary} />;
	const steps: { key: string; icon: ReactElement; text: string }[] = [
		{ key: "machine", icon: icon("monitor"), text: machineName },
		{ key: "project", icon: <AppSymbol name="folder" size={iconSize.sm} />, text: projectName },
		...(unavailable ? [{ key: "unavailable", icon: icon("circle"), text: unavailable }] : []),
		...[...ancestors].reverse().map(({ key, role, session }) => ({ key, icon: icon(roleIcons[role]), text: session.title })),
		{ key: node.key, icon: icon(roleIcons[node.role]), text: node.session.id },
	];
	return (
		<View style={styles.path} testID="fleet-session-path">
			<FleetPathGround />
			{steps.map((step) => {
				const last = step.key === node.key;
				return (
					<View key={step.key} style={styles.pathStep}>
						<View style={[styles.pathCard, last && styles.pathCardLast]}>
							{step.icon}
							<Text style={styles.pathText}>{step.text}</Text>
						</View>
						{last ? null : <AppSymbol name="next" size={iconSize.xs} color={theme.textTertiary} />}
					</View>
				);
			})}
		</View>
	);
}

function FleetSessionDetails({
	entry: { node, parent },
	reportsTo,
	reportsGoTo,
	startedBy,
	ancestors,
	host,
	projectName,
	position,
	total,
	contentBottomInset,
	contentInsetAdjustmentBehavior,
	overlayTopInset,
	onBack,
	onStep,
	onOpen,
	onFocusTeam,
	onChangeManager,
	changingManager,
}: {
	entry: MobileFleetEntry;
	/** Who gets its reports now. Null: nobody. Absent: not known. */
	reportsTo?: string | null;
	/** Who gets its workers' reports, when it is closed. */
	reportsGoTo?: string;
	/** Who started it, when that is somebody else. */
	startedBy?: string;
	ancestors: readonly MobileFleetNode[];
	host: MobileFleetHost | undefined;
	projectName: string;
	/** Its place in the list, from 0; -1 once the list no longer holds it. */
	position: number;
	total: number;
	contentBottomInset: number;
	contentInsetAdjustmentBehavior?: ScrollViewProps["contentInsetAdjustmentBehavior"];
	overlayTopInset: number;
	onBack(): void;
	onStep(position: number): void;
	onOpen(): void;
	onFocusTeam?(): void;
	/** Absent when its manager cannot be changed from here. */
	onChangeManager?(): void;
	changingManager: boolean;
}) {
	const theme = useTheme();
	const styles = useThemedStyles(makeStyles);
	const now = useNow(MINUTE_MS);
	useFocusEffect(useCallback(() => {
		const subscription = BackHandler.addEventListener("hardwareBackPress", () => {
			onBack();
			return true;
		});
		return () => subscription.remove();
	}, [onBack]));

	const { session } = node;
	const reason = mobileFleetStateLabel(session, theme);
	const worker = isWorkerSession(session.source) ? session.source : undefined;
	const pullRequests = worker ? sessionPullRequests(worker) : [];
	const waiting = !isFleetSessionArchived(session) && session.rollupStatus === "needs_input";
	const parentUnavailable = parentUnavailableText(node);
	const managerName = reportsTo === undefined ? parent?.session.title : reportsTo;
	const manager = managerName ? `Reports to ${managerName}`
		: parentUnavailable ? [parentUnavailable, node.parentAddress?.sessionId].filter(Boolean).join(" · ")
			: node.parentAddress ? undefined : "No recorded parent";
	const branch = worker?.branchNaming ? undefined : worker?.branch;
	const machineName = host?.name ?? node.machineId;
	const timeLeft = worker?.goal ? contractTimeLeft(worker, now) : undefined;
	const android = Platform.OS === "android";

	return (
		// Its own provider: the app's outer one measures the window, without this screen's navigation bar.
		<SafeAreaProvider
			accessibilityViewIsModal
			onAccessibilityEscape={onBack}
			style={[StyleSheet.absoluteFill, styles.details]}
			testID="fleet-session-details"
		>
			<SafeAreaView
				edges={android ? [] : ["top"]}
				style={[styles.bar, styles.detailsBar, { paddingTop: android ? overlayTopInset : 0 }]}
				testID="fleet-details-bar"
			>
				<Pressable
					accessibilityLabel="Back to results"
					accessibilityRole="button"
					onPress={onBack}
					style={({ pressed }) => [styles.back, styles.barBack, pressed && styles.pressed]}
				>
					<AppSymbol name="back" size={iconSize.sm} color={theme.accent} />
					<Text maxFontSizeMultiplier={fontScaleCap.chrome} style={[styles.backLabel, styles.barBackLabel]}>Back to results</Text>
				</Pressable>
				{position < 0 ? null : (
					<>
						<Text maxFontSizeMultiplier={fontScaleCap.chrome} style={styles.position}>{`${position + 1} of ${total}`}</Text>
						{([
							["Previous result", "chevronBackward", position - 1],
							["Next result", "chevronForward", position + 1],
						] as const).map(([label, symbol, target]) => {
							const disabled = target < 0 || target >= total;
							return (
								<Pressable
									key={label}
									accessibilityLabel={label}
									accessibilityRole="button"
									accessibilityState={{ disabled }}
									disabled={disabled}
									onPress={() => onStep(target)}
									style={({ pressed }) => [styles.step, disabled && styles.stepDisabled, pressed && styles.pressed]}
								>
									<AppSymbol name={symbol} size={iconSize.md} color={theme.accent} />
								</Pressable>
							);
						})}
					</>
				)}
			</SafeAreaView>
			<ScrollView
				contentContainerStyle={{ paddingBottom: contentBottomInset }}
				contentInsetAdjustmentBehavior={contentInsetAdjustmentBehavior}
			>
				<FleetSessionPath node={node} ancestors={ancestors} machineName={machineName} projectName={projectName} />
				<View style={styles.detailsBody}>
					<Text accessibilityRole="header" style={styles.detailsTitle}>{session.title}</Text>
					{session.title === session.id ? null : <Text style={styles.detail}>{session.id}</Text>}
					<Text style={styles.fact}>{`${sessionRole(node)} · ${reason}`}</Text>
					<Text style={styles.detail}>{[projectName, machineName, connectionLabel(host)].filter(Boolean).join(" · ")}</Text>
					{manager ? <Text style={styles.detail}>{manager}</Text> : null}
					{reportsGoTo ? <Text style={styles.detail}>{`Reports go to ${reportsGoTo}`}</Text> : null}
					{startedBy ? <Text style={styles.detail}>{`Spawned by ${startedBy}`}</Text> : null}
				</View>
				<View style={[styles.detailsBody, styles.actions]}>
					<Button title={waiting ? "Reply" : "Open session"} icon="openExternal" onPress={onOpen} />
					{onFocusTeam ? <Button title="Focus team" variant="secondary" icon="network" onPress={onFocusTeam} /> : null}
					{onChangeManager ? <Button title="Change manager" variant="secondary" disabled={changingManager} onPress={onChangeManager} /> : null}
				</View>
				{worker?.goal ? (
					<View style={styles.detailsBody}>
						<View style={styles.goalHead}>
							<Text accessibilityRole="header" style={styles.title}>Goal</Text>
							{timeLeft ? (
								<View style={styles.goalTime}>
									<Feather name="clock" size={iconSize.sm} color={theme.textTertiary} />
									<Text style={[styles.detail, styles.goalTimeText]}>{timeLeft}</Text>
								</View>
							) : null}
						</View>
						<Text style={styles.detail}>{worker.goal}</Text>
					</View>
				) : null}
				{worker ? (
					<View style={styles.detailsBody}>
						<Text accessibilityRole="header" style={styles.title}>Work</Text>
						{worker.issueId ? <Text style={styles.detail}>{worker.issueId}</Text> : null}
						{branch ? <Text style={styles.detail}>{branch}</Text> : null}
						{pullRequests.map((pr) => (
							<Text key={pr.url} style={styles.detail}>
								{[`PR #${pr.number}`, prLifecycle(pr), prRowStatus(pr)?.text].filter(Boolean).join(" · ")}
							</Text>
						))}
						{worker.artifacts?.length ? (
							<Text style={styles.detail}>{`Artifacts: ${worker.artifacts.length} · Open session to inspect`}</Text>
						) : null}
						{pullRequests.length ? null : <Text style={styles.detail}>No linked pull requests.</Text>}
					</View>
				) : null}
			</ScrollView>
		</SafeAreaProvider>
	);
}

export function FleetTreeList({
	projects,
	sessions: readSessions,
	orchestrators: mainOrchestrators,
	hosts,
	phoneOffline = false,
	archiveSources = [],
	query,
	onInspectingChange,
	listRef,
	contentBottomInset,
	contentInsetAdjustmentBehavior,
	overlayTopInset = 0,
	refreshing,
	onRefresh,
	ListHeaderComponent,
	ListEmptyComponent,
	onScroll,
}: {
	projects: readonly HostedProject[];
	sessions: readonly HostedSession[];
	orchestrators: readonly HostedOrchestrator[];
	hosts: readonly MobileFleetHost[];
	/** The phone has no network, so no machine's rows are current. */
	phoneOffline?: boolean;
	archiveSources?: readonly ArchiveSource[];
	query: string;
	onInspectingChange?(inspecting: boolean): void;
	listRef?: RefObject<FlatList<MobileFleetRow> | null>;
	contentBottomInset: number;
	contentInsetAdjustmentBehavior?: ScrollViewProps["contentInsetAdjustmentBehavior"];
	overlayTopInset?: number;
	refreshing: boolean;
	onRefresh(): void | Promise<void>;
	ListHeaderComponent?: ReactElement | null;
	ListEmptyComponent?: ReactElement | null;
	onScroll?: ScrollViewProps["onScroll"];
}) {
	const router = useRouter();
	const theme = useTheme();
	const styles = useThemedStyles(makeStyles);
	const {
		configForHost,
		currentHostId,
		kill,
		refreshHost,
		renameWorker,
		setWorkerPinned,
		setWorkerRead,
		restore,
		resumeAgent,
	} = useApp();
	const [preferences, setPreferences] = useState<Record<string, boolean>>({});
	const preferencesRef = useRef(preferences);
	const preferencesLoaded = useRef(false);
	const pendingPreferenceWrite = useRef(false);
	useEffect(() => {
		let active = true;
		void readFleetCollapsePreferences().then((stored) => {
			if (!active) return;
			const merged = Object.entries(preferencesRef.current).reduce(
				(current, [key, value]) => rememberFleetCollapsePreference(current, key, value),
				limitFleetCollapsePreferences(stored),
			);
			preferencesRef.current = merged;
			preferencesLoaded.current = true;
			setPreferences(merged);
			if (pendingPreferenceWrite.current) {
				pendingPreferenceWrite.current = false;
				void writeFleetCollapsePreferences(merged);
			}
		});
		return () => { active = false; };
	}, []);

	const [move, setMove] = useState<ManagerMove>();
	const sessions = useMemo(() => move ? readSessions.map((session) =>
		hostedSessionKey(session) === move.key && (!move.readAgain || session === move.row)
			? { ...session, managerSessionId: move.managerSessionId } : session) : readSessions, [move, readSessions]);
	const readSessionsRef = useRef(readSessions);
	readSessionsRef.current = readSessions;
	const orchestrators = useMemo(() => allLiveOrchestrators(mainOrchestrators), [mainOrchestrators]);
	const liveSessions = useMemo(() => sessions.filter((session) => !isArchived(session)), [sessions]);
	const inlineArchive = useMemo(() => sessions.filter(isArchived), [sessions]);
	const hostsById = useMemo(() => new Map(hosts.map((host) => [host.hostId, host])), [hosts]);
	const [filter, setFilter] = useState<FleetState>();
	const [teamKey, setTeamKey] = useState<string>();
	const [expandedTeamKey, setExpandedTeamKey] = useState<string>();
	/** Rows opened to show the session last stepped to. Never saved. */
	const [openedKeys, setOpenedKeys] = useState<ReadonlySet<string>>(NO_KEYS);
	const [selectedKey, setSelectedKey] = useState<string>();
	/** The session Previous or Next last went to, for the way back to scroll to. */
	const steppedKey = useRef<string>(undefined);
	const ownListRef = useRef<FlatList<MobileFleetRow>>(null);
	const list = listRef ?? ownListRef;
	/** The list's page, what iOS's bars cover of it, its content, and the places of the rows now drawn. */
	const layout = useRef({ height: 0, top: 0, bottom: 0, content: 0, rows: new Map<string, LayoutRectangle>() }).current;
	const insetsForBars = Platform.OS === "ios" && contentInsetAdjustmentBehavior === "automatic";
	const FleetCell = useMemo(() => function FleetCell({ onLayout, ...cell }: ViewProps & { cellKey: string }) {
		const { cellKey } = cell;
		useEffect(() => () => { layout.rows.delete(cellKey); }, [cellKey]);
		return (
			<View
				{...cell}
				onLayout={(event) => {
					layout.rows.set(cellKey, event.nativeEvent.layout);
					onLayout?.(event);
				}}
			/>
		);
	}, [layout]);
	const searchWords = useMemo(() => query.toLowerCase().split(/\s+/).filter(Boolean), [query]);
	const searching = searchWords.length > 0;
	const narrowedBy = searching || filter || teamKey ? JSON.stringify([teamKey ?? "", filter ?? "", searchWords]) : "";
	const [narrowedFolds, setNarrowedFolds] = useState({ narrowedBy, keys: NO_KEYS });
	if (narrowedFolds.narrowedBy !== narrowedBy) setNarrowedFolds({ narrowedBy, keys: NO_KEYS });
	const [archiveOpen, setArchiveOpen] = useState(false);
	const [searchArchiveOpen, setSearchArchiveOpen] = useState(false);
	if (!searching && searchArchiveOpen) setSearchArchiveOpen(false);
	const archiveHidden = Boolean(filter || teamKey);
	const archiveShown = !archiveHidden && (searching ? searchArchiveOpen : archiveOpen);
	const [archiveRefresh, setArchiveRefresh] = useState(0);
	const archive = useArchivedSessions(archiveSources, {
		active: archiveShown,
		exhaustive: archiveShown && searching,
		inline: inlineArchive,
		refreshToken: archiveRefresh,
	});
	const liveKeys = useMemo(
		() => new Set(liveSessions.map(hostedSessionKey)),
		[liveSessions],
	);
	const archivedRows = useMemo(
		() => archive.rows.filter((session) => !liveKeys.has(hostedSessionKey(session))),
		[archive.rows, liveKeys],
	);
	const [lookedUpAncestors, setLookedUpAncestors] = useState<Map<string, HostedSession>>(() => new Map());
	const lookedUpAncestorsRef = useRef(lookedUpAncestors);
	lookedUpAncestorsRef.current = lookedUpAncestors;
	const archiveCandidates = useMemo(
		() => archivedRows.flatMap((session) => sessionHostId(session) ? [session as HostedSession] : []),
		[archivedRows],
	);
	useEffect(() => {
		if (!archiveCandidates.length) return;
		const refreshedKeys = new Set(archiveCandidates.map(hostedSessionKey));
		setLookedUpAncestors((current) => {
			if (![...refreshedKeys].some((key) => current.has(key))) return current;
			const next = new Map(current);
			for (const key of refreshedKeys) next.delete(key);
			lookedUpAncestorsRef.current = next;
			return next;
		});
	}, [archiveCandidates]);
	/** The focused team's manager as last read, to keep the team when it closes. */
	const [focusedManager, setFocusedManager] = useState<HostedSession>();
	const { saved: savedParents, remember: rememberParents, recall: recallParents, drop: dropSavedParent } = useClosedParents(hosts);
	const keptParents = useMemo(() => focusedManager ? new Map(savedParents).set(
		hostedSessionKey(focusedManager),
		{ ...focusedManager, status: "terminated", displayStatus: undefined, isTerminated: true },
	) : savedParents, [focusedManager, savedParents]);
	const lineage = useMemo(
		() => resolveFleetLineage(liveSessions, orchestrators, [...archiveCandidates, ...lookedUpAncestors.values()], keptParents),
		[archiveCandidates, keptParents, liveSessions, lookedUpAncestors, orchestrators],
	);
	useEffect(() => rememberParents(lineage.ancestors), [lineage.ancestors, rememberParents]);
	const [ancestorRequestEpoch, setAncestorRequestEpoch] = useState(0);
	const ancestorControllers = useRef(new Map<string, AncestorController>());
	const ancestorMissingAtRefresh = useRef(new Map<string, number>());
	const ancestorAuthBlockedHosts = useRef(new Set<string>());
	const ancestorFailures = useRef(new Map<string, AncestorFailure>());
	const ancestorRetryTimers = useRef(new Map<string, AncestorRetryTimer>());
	const previousHostConnections = useRef(new Map<string, MobileFleetHost["connection"]>());
	useEffect(() => {
		const next = new Map(hosts.map((host) => [host.hostId, host.connection]));
		let recovered = false;
		for (const host of hosts) {
			const previous = previousHostConnections.current.get(host.hostId);
			if (host.connection === "open" && previous !== undefined && previous !== "open") {
				ancestorAuthBlockedHosts.current.delete(host.hostId);
				for (const [key, failure] of ancestorFailures.current) {
					if (failure.hostId === host.hostId) ancestorFailures.current.delete(key);
				}
				for (const [key, retry] of ancestorRetryTimers.current) {
					if (retry.hostId !== host.hostId) continue;
					clearTimeout(retry.timer);
					ancestorRetryTimers.current.delete(key);
				}
				recovered = true;
			}
		}
		previousHostConnections.current = next;
		if (recovered) setAncestorRequestEpoch((value) => value + 1);
	}, [hosts]);
	useEffect(() => {
		const missingKeys = new Set(lineage.missing.map((request) => request.key));
		for (const key of ancestorMissingAtRefresh.current.keys()) {
			if (!missingKeys.has(key)) ancestorMissingAtRefresh.current.delete(key);
		}
		for (const key of ancestorFailures.current.keys()) {
			if (!missingKeys.has(key)) ancestorFailures.current.delete(key);
		}
		for (const [key, retry] of ancestorRetryTimers.current) {
			if (missingKeys.has(key)) continue;
			clearTimeout(retry.timer);
			ancestorRetryTimers.current.delete(key);
		}
		for (const [key, active] of ancestorControllers.current) {
			if (!missingKeys.has(key) || hostsById.get(active.hostId)?.connection !== "open") {
				active.controller.abort();
				ancestorControllers.current.delete(key);
			}
		}
		const busyHosts = new Set([...ancestorControllers.current.values()].map((active) => active.hostId));
		const scheduleRetry = (key: string, hostId: string, retryAt: number) => {
			if (ancestorRetryTimers.current.has(key)) return;
			const timer = setTimeout(() => {
				ancestorRetryTimers.current.delete(key);
				setAncestorRequestEpoch((value) => value + 1);
			}, Math.max(0, retryAt - Date.now()));
			ancestorRetryTimers.current.set(key, { hostId, timer });
		};
		for (const request of lineage.missing) {
			if (hostsById.get(request.hostId)?.connection !== "open") continue;
			if (ancestorAuthBlockedHosts.current.has(request.hostId) || busyHosts.has(request.hostId)) continue;
			if (ancestorMissingAtRefresh.current.get(request.key) === archiveRefresh) continue;
			const failure = ancestorFailures.current.get(request.key);
			if (failure && failure.retryAt > Date.now()) {
				scheduleRetry(request.key, request.hostId, failure.retryAt);
				continue;
			}
			const config = configForHost(request.hostId);
			if (!config) continue;
			const controller = new AbortController();
			ancestorControllers.current.set(request.key, { hostId: request.hostId, controller });
			busyHosts.add(request.hostId);
			void getSession(config, request.sessionId, { signal: controller.signal }).then((session) => {
				if (controller.signal.aborted) return;
				if (session.id !== request.sessionId) {
					ancestorMissingAtRefresh.current.set(request.key, archiveRefresh);
					return;
				}
				ancestorFailures.current.delete(request.key);
				const hosted: HostedSession = {
					...session,
					hostId: request.hostId,
					hostName: hostsById.get(request.hostId)?.name ?? request.hostId,
				};
				setLookedUpAncestors((current) => {
					const next = new Map(current);
					next.set(request.key, hosted);
					lookedUpAncestorsRef.current = next;
					return next;
				});
			}).catch((cause) => {
				if (controller.signal.aborted) return;
				if (cause instanceof ApiError && (cause.status === 401 || cause.status === 403)) {
					ancestorAuthBlockedHosts.current.add(request.hostId);
					return;
				}
				if (cause instanceof ApiError && (cause.status === 404 || cause.status === 410)) {
					ancestorFailures.current.delete(request.key);
					ancestorMissingAtRefresh.current.set(request.key, archiveRefresh);
					setFocusedManager((manager) => manager && hostedSessionKey(manager) === request.key ? undefined : manager);
					dropSavedParent(request.hostId, request.sessionId);
					return;
				}
				const count = (ancestorFailures.current.get(request.key)?.count ?? 0) + 1;
				const retryAt = Date.now() + Math.min(ANCESTOR_RETRY_MAX_MS, ANCESTOR_RETRY_BASE_MS * (2 ** (count - 1)));
				ancestorFailures.current.set(request.key, { hostId: request.hostId, count, retryAt });
				scheduleRetry(request.key, request.hostId, retryAt);
			}).finally(() => {
				if (ancestorControllers.current.get(request.key)?.controller === controller) ancestorControllers.current.delete(request.key);
				if (!controller.signal.aborted) setAncestorRequestEpoch((value) => value + 1);
			});
		}
	}, [ancestorRequestEpoch, archiveRefresh, configForHost, dropSavedParent, hostsById, lineage.missing]);
	useEffect(() => () => {
		for (const active of ancestorControllers.current.values()) active.controller.abort();
		ancestorControllers.current.clear();
		for (const retry of ancestorRetryTimers.current.values()) clearTimeout(retry.timer);
		ancestorRetryTimers.current.clear();
	}, []);
	const updateLookedUpAncestor = useCallback((session: DashboardSession, changes: Partial<DashboardSession>) => {
		const key = hostedSessionKey(session);
		if (liveKeys.has(key)) return;
		const hostId = sessionHostId(session);
		if (!hostId) return;
		const current = lookedUpAncestorsRef.current;
		const cached: HostedSession = current.get(key) ?? {
			...session,
			hostId,
			hostName: hostsById.get(hostId)?.name ?? hostId,
		};
		const next = new Map(current);
		next.set(key, { ...cached, ...changes });
		lookedUpAncestorsRef.current = next;
		setLookedUpAncestors(next);
		setArchiveRefresh((value) => value + 1);
	}, [hostsById, liveKeys]);
	const dropLookedUpAncestor = useCallback((session: DashboardSession) => {
		const key = hostedSessionKey(session);
		const hostId = sessionHostId(session);
		if (hostId) dropSavedParent(hostId, session.id);
		const current = lookedUpAncestorsRef.current;
		if (!current.has(key)) return;
		const next = new Map(current);
		next.delete(key);
		lookedUpAncestorsRef.current = next;
		setLookedUpAncestors(next);
		setArchiveRefresh((value) => value + 1);
	}, [dropSavedParent]);
	const clearLookedUpAncestors = useCallback(() => {
		recallParents();
		for (const active of ancestorControllers.current.values()) active.controller.abort();
		ancestorControllers.current.clear();
		for (const retry of ancestorRetryTimers.current.values()) clearTimeout(retry.timer);
		ancestorRetryTimers.current.clear();
		ancestorFailures.current.clear();
		ancestorMissingAtRefresh.current.clear();
		const next = new Map<string, HostedSession>();
		lookedUpAncestorsRef.current = next;
		setLookedUpAncestors(next);
	}, [recallParents]);
	const treeSessions = useMemo(() => {
		const byAddress = new Map<string, HostedSession>();
		for (const session of lineage.ancestors) byAddress.set(hostedSessionKey(session), session);
		// A live poll is newer than the archive page when the same address appears in both.
		for (const session of liveSessions) byAddress.set(hostedSessionKey(session), session);
		return [...byAddress.values()];
	}, [lineage.ancestors, liveSessions]);
	const tree = useMemo(
		() => buildMobileFleetTree({ projects, sessions: treeSessions, orchestrators, hosts }),
		[hosts, orchestrators, projects, treeSessions],
	);
	const projectNames = useMemo(
		() => new Map(projects.map((project) => [hostedRowKey(project.hostId, project.id), project.name])),
		[projects],
	);
	const projectNameFor = useCallback(
		(hostId: string, projectId: string) =>
			mobileFleetProjectName(projectId, projectNames.get(hostedRowKey(hostId, projectId))),
		[projectNames],
	);
	const entries = useMemo(() => indexMobileFleet(tree), [tree]);
	const names = useMemo(() => mobileFleetNames(treeSessions, orchestrators), [orchestrators, treeSessions]);
	/** From every worker of the team: a filter must not change what is said. */
	const reportsGoToName = useCallback((key: string) => {
		const receiver = fleetReportsGoTo(entries.get(key)!.node);
		return receiver && names.get(hostedRowKey(receiver.machineId, receiver.sessionId))?.full;
	}, [entries, names]);
	/** A closed session reports to nobody: only its workers' reports still go somewhere. */
	const reportsToIdOf = ({ session }: MobileFleetNode) => isFleetSessionArchived(session) ? null : session.reportsToId;
	const reportsToName = (node: MobileFleetNode) => {
		const reportsToId = reportsToIdOf(node);
		return reportsToId ? names.get(hostedRowKey(node.session.hostId, reportsToId))?.full : reportsToId;
	};
	const startedByName = (node: MobileFleetNode) => {
		const { parentAddress, session: { hostId, source } } = node;
		const reportsToId = reportsToIdOf(node);
		if (!source.parentSessionId) return undefined;
		const receiverKey = reportsToId === undefined
			? parentAddress && hostedRowKey(parentAddress.machineId, parentAddress.sessionId)
			: reportsToId && hostedRowKey(hostId, reportsToId);
		const starterKey = hostedRowKey(source.parentHostId || hostId, source.parentSessionId);
		const starter = names.get(starterKey);
		if (!starter || starterKey === receiverKey) return undefined;
		return starter.archived ? `${starter.full} · Archived` : starter.full;
	};
	const team = teamKey ? entries.get(teamKey)?.node : undefined;
	if (teamKey && !team) setTeamKey(undefined);
	const teamAddress = team && hostedRowKey(team.machineId, team.session.id);
	const atTeamAddress = (session: HostedSession) => hostedSessionKey(session) === teamAddress;
	const teamManager = teamAddress
		? liveSessions.find(atTeamAddress) ?? archiveCandidates.find(atTeamAddress) ?? lookedUpAncestors.get(teamAddress)
		: undefined;
	// One that has closed can be in none of them for a while: its last copy stays.
	if (teamManager !== focusedManager && (teamManager || !team)) setFocusedManager(teamManager);
	/** Every session that is not archived, or only the focused team's. */
	const live = useMemo(() => {
		const teamKeys = teamKey ? fleetTeamKeys(tree, teamKey) : undefined;
		return narrowFleet(tree, (node) => !isFleetSessionArchived(node.session) && (!teamKeys || teamKeys.has(node.key)));
	}, [teamKey, tree]);
	const stateCounts = useMemo(() => countMobileFleetStates(fleetSessions(live.projects), live.leadIns), [live]);
	const matchesSearch = useCallback(
		(session: Pick<MobileFleetSession, "id" | "title" | "source">, hostId: string, projectId: string) => {
			const text = mobileFleetSearchText(session, projectNameFor(hostId, projectId));
			return searchWords.every((word) => text.includes(word));
		},
		[projectNameFor, searchWords],
	);
	const visible = useMemo(() => {
		if (!filter && !searching) return live;
		return narrowFleet(live.projects, (node) => !live.leadIns.has(node.key)
			&& (!filter || fleetState(node) === filter)
			&& matchesSearch(node.session, node.machineId, node.projectId));
	}, [filter, live, matchesSearch, searching]);
	const collapsed = useMemo(
		() => narrowedBy
			? new Set([...narrowedFolds.keys].filter((key) => !openedKeys.has(key)))
			: mobileFleetCollapsedKeys(visible.projects, preferences, entries, expandedTeamKey, openedKeys),
		[entries, expandedTeamKey, narrowedBy, narrowedFolds.keys, openedKeys, preferences, visible.projects],
	);
	const treeRows = useMemo(() => flattenRows(visible.projects, collapsed), [collapsed, visible.projects]);
	const shownArchive = useMemo(
		() => searching ? archivedRows.filter((session) => matchesSearch(
			{ id: session.id, title: sessionTitle(session), source: session },
			sessionHostId(session) ?? currentHostId ?? "",
			session.projectId,
		)) : archivedRows,
		[archivedRows, currentHostId, matchesSearch, searching],
	);
	const archiveCount = !searching ? archive.total : searchArchiveOpen ? shownArchive.length : undefined;
	const rows = useMemo<MobileFleetRow[]>(() => {
		if (archive.total === 0 || archiveHidden) return treeRows;
		const archiveRows: MobileFleetRow[] = [{ kind: "archive", key: "archive:header" }];
		if (archiveShown) {
			archiveRows.push(...shownArchive.map((session) => ({
				kind: "archived" as const,
				key: `archive:${hostedSessionKey(session)}`,
				session,
			})));
			if (archive.loading || archive.error || archive.hasMore) {
				archiveRows.push({ kind: "archive-status", key: "archive:status" });
			}
		}
		return [...treeRows, ...archiveRows];
	}, [archive.error, archive.hasMore, archive.loading, archive.total, archiveHidden, archiveShown, shownArchive, treeRows]);
	const rowsRef = useRef(rows);
	rowsRef.current = rows;

	const setCollapsed = useCallback((key: string, nextCollapsed: boolean) => {
		const next = rememberFleetCollapsePreference(preferencesRef.current, key, nextCollapsed);
		preferencesRef.current = next;
		setPreferences(next);
		if (preferencesLoaded.current) void writeFleetCollapsePreferences(next);
		else pendingPreferenceWrite.current = true;
	}, []);
	const toggle = useCallback((key: string) => {
		const folded = collapsed.has(key);
		setOpenedKeys((current) => current.has(key) ? new Set([...current].filter((opened) => opened !== key)) : current);
		if (narrowedBy) {
			const keys = new Set(collapsed);
			if (folded) keys.delete(key);
			else keys.add(key);
			setNarrowedFolds({ narrowedBy, keys });
			return;
		}
		const entry = entries.get(key);
		if (entry && isMobileFleetTeam(entry)) setExpandedTeamKey(folded ? key : entry.parent?.key);
		else setCollapsed(key, !folded);
	}, [collapsed, entries, narrowedBy, setCollapsed]);
	const selected = selectedKey ? entries.get(selectedKey) : undefined;
	if (selectedKey && !selected) setSelectedKey(undefined);
	const inspecting = selected !== undefined;
	useEffect(() => {
		if (!inspecting) return;
		onInspectingChange?.(true);
		return () => onInspectingChange?.(false);
	}, [inspecting, onInspectingChange]);
	/** The next look for a row that wasn't drawn yet. It ends when the person moves on. */
	const nextLook = useRef<ReturnType<typeof setTimeout>>(undefined);
	const inspect = useCallback((key: string) => {
		Keyboard.dismiss();
		clearTimeout(nextLook.current);
		steppedKey.current = undefined;
		setSelectedKey(key);
	}, []);
	// The native scroll stops at ends that leave out the bars, so the list's own are kept to here.
	const scrollTo = useCallback((offset: number) => {
		clearTimeout(nextLook.current);
		const { height, top, bottom, content } = layout;
		list.current?.scrollToOffset({ offset: Math.max(0 - top, Math.min(offset, content + bottom - height)), animated: false });
	}, [layout, list]);
	const showTeam = (key: string | undefined) => {
		setTeamKey(key);
		scrollTo(-layout.top);
	};
	const scrollToRow = useCallback((key: string, looks = 5) => {
		const index = rowsRef.current.findIndex((row) => row.key === key);
		if (index < 0 || !list.current) return;
		const place = layout.rows.get(key);
		const { y, height } = place ?? { y: (layout.content * index) / rowsRef.current.length, height: 0 };
		scrollTo(y - (layout.height - height) / 3);
		// A row far away isn't drawn yet: that went near it, so look it up again.
		if (!place && looks > 1) nextLook.current = setTimeout(() => scrollToRow(key, looks - 1), 120);
	}, [layout, list, scrollTo]);
	/** The details just closed under a tap: a second one would open what the list has there. */
	const [tapCovered, setTapCovered] = useState(false);
	useEffect(() => {
		if (!tapCovered) return;
		const timer = setTimeout(() => setTapCovered(false), DOUBLE_TAP_MS);
		return () => clearTimeout(timer);
	}, [tapCovered]);
	const backToResults = useCallback(() => {
		setSelectedKey(undefined);
		setTapCovered(true);
		if (steppedKey.current) scrollToRow(steppedKey.current);
	}, [scrollToRow]);
	const results = useMemo(() => inspecting ? mobileFleetResults(visible.projects, visible.leadIns) : [], [inspecting, visible]);
	const stepTo = (position: number) => {
		const key = results[position]!;
		const { node, parent, above } = entries.get(key)!;
		haptics.select();
		steppedKey.current = key;
		setSelectedKey(key);
		// The list opens every row above the session, so the way back finds it there.
		setOpenedKeys(new Set(above));
		if (!narrowedBy && parent && isMobileFleetTeam(entries.get(parent.key)!)) setExpandedTeamKey(parent.key);
		AccessibilityInfo.announceForAccessibility(`${node.session.title}, ${position + 1} of ${results.length}`);
	};
	const ancestors = selected ? mobileFleetAncestors(selected, entries) : [];
	const manager = selected && [selected.node, ...ancestors].find((node) => node.role === "manager");
	const focusTeam = manager && manager.key !== teamKey ? () => {
		showTeam(manager.key);
		setSelectedKey(undefined);
		setTapCovered(true);
	} : undefined;
	const toast = useToast();
	const [changingManager, setChangingManager] = useState(false);
	const changeManager = async (hostId: string, sessionId: string, { managerSessionId, name }: ManagerChoice) => {
		const config = configForHost(hostId);
		setChangingManager(true);
		const answer = config ? await storeManager(config, sessionId, managerSessionId) : "not moved";
		// Read again after a failure too: a refusal can mean that the list is old.
		const readAgain = refreshHost(hostId).catch(() => {});
		if (typeof answer === "string") {
			setChangingManager(false);
			haptics.error();
			toast.show(answer === "unknown"
				? "Could not confirm the new manager. Check the list before you try again."
				: "Could not change the manager. Nothing moved.", { tone: "warning", duration: "long" });
			return;
		}
		haptics.success();
		toast.show(`Moved to ${name}`, { tone: "success" });
		const key = hostedRowKey(hostId, sessionId);
		const made: ManagerMove = {
			key, managerSessionId: answer.stored, readAgain: false,
			row: readSessionsRef.current.find((session) => hostedSessionKey(session) === key),
		};
		setMove(made);
		await readAgain;
		setMove((current) => current === made ? { ...made, readAgain: true } : current);
		// Not before: the sheet reads the list, which had the old manager until now.
		setChangingManager(false);
	};
	/** The session whose manager could be changed, if its machine allows it. */
	const movable = selected && !phoneOffline && isWorkerSession(selected.node.session.source)
		&& !isFleetSessionArchived(selected.node.session) && !isCloudHost(selected.node.machineId)
		&& hostsById.get(selected.node.machineId)?.connection === "open" ? selected.node : undefined;
	const movableHostId = movable?.machineId;
	const movableId = movable?.session.id;
	const movableProject = movable && hostedRowKey(movable.machineId, movable.projectId);
	/** The projects whose machine said yes. Any other answer is asked for again. */
	const [changeableProjects, setChangeableProjects] = useState(NO_KEYS);
	const changeable = movableProject !== undefined && changeableProjects.has(movableProject);
	useEffect(() => {
		if (!movableHostId || !movableId || !movableProject || changeable) return;
		const config = configForHost(movableHostId);
		if (!config) return;
		const controller = new AbortController();
		canChangeSessionManager(config, movableId, { signal: controller.signal }).then((allowed) => {
			if (allowed && !controller.signal.aborted) setChangeableProjects((projects) => new Set(projects).add(movableProject));
		}).catch(() => { /* Not offered while the machine cannot say. */ });
		return () => controller.abort();
	}, [changeable, configForHost, movableHostId, movableId, movableProject]);
	const openManagerSheet = movable && changeable ? () => {
		const { machineId: hostId, projectId, session: { id: sessionId } } = movable;
		router.push(managerSheetRoute({
			sessionId, hostId, projectId,
			closed: lineage.ancestors.filter((session) => session.hostId === hostId && session.projectId === projectId),
			onSelect: (choice) => void changeManager(hostId, sessionId, choice),
		}));
	} : undefined;
	const openSelected = () => {
		if (!selected) return;
		const { node } = selected;
		const { source } = node.session;
		const orgId = isWorkerSession(source) ? source.cloudShare?.orgId : undefined;
		router.push({
			pathname: "/session/[id]",
			params: { id: node.session.id, projectId: node.projectId, hostId: node.machineId, ...(orgId ? { orgId } : {}) },
		});
	};
	const nowBucket = Math.floor(Date.now() / 60_000);
	const [renamingWorkerId, setRenamingWorkerId] = useState<string>();
	const [activeSwipeId, setActiveSwipeId] = useState<string>();
	const activeSwipeRef = useRef<{ id: string; close(): void } | undefined>(undefined);
	const openExclusiveSwipe = useCallback((id: string, close: () => void) => {
		const previous = activeSwipeRef.current;
		if (previous?.id !== id) previous?.close();
		activeSwipeRef.current = { id, close };
		setActiveSwipeId(id);
	}, []);
	const closeExclusiveSwipe = useCallback((id: string) => {
		if (activeSwipeRef.current?.id === id) activeSwipeRef.current = undefined;
		setActiveSwipeId((active) => active === id ? undefined : active);
	}, []);
	const renameTreeWorker = useCallback(async (session: DashboardSession, displayName: string) => {
		await renameWorker(session.id, displayName, sessionHostId(session));
		updateLookedUpAncestor(session, { displayName });
	}, [renameWorker, updateLookedUpAncestor]);
	const updateWorkerPin = useCallback(async (session: DashboardSession, pinned: boolean) => {
		try {
			await setWorkerPinned(session.id, pinned, sessionHostId(session));
			updateLookedUpAncestor(session, { isPinned: pinned });
			haptics.success();
		} catch (cause) {
			haptics.error();
			Alert.alert("Couldn't update pin", userFacingError(cause, "Please try again."));
		}
	}, [setWorkerPinned, updateLookedUpAncestor]);
	const updateWorkerRead = useCallback(async (session: DashboardSession, read: boolean) => {
		const hostId = sessionHostId(session);
		if (isCloudHost(hostId) || (read && !session.replyAt)) return;
		try {
			await setWorkerRead(session.id, read, session.replyAt, hostId);
			updateLookedUpAncestor(session, { unread: !read });
			haptics.success();
		} catch (cause) {
			haptics.error();
			Alert.alert(read ? "Couldn't mark as read" : "Couldn't mark as unread", userFacingError(cause, "Please try again."));
		}
	}, [setWorkerRead, updateLookedUpAncestor]);
	const runWorkerRecovery = useCallback(async (session: DashboardSession, kind: "resume" | "restore") => {
		try {
			await (kind === "resume"
				? resumeAgent(session.id, sessionHostId(session))
				: restore(session.id, sessionHostId(session)));
			dropLookedUpAncestor(session);
			haptics.success();
		} catch (cause) {
			haptics.error();
			Alert.alert(
				kind === "resume" ? "Couldn't resume the agent" : "Couldn't restore the session",
				userFacingError(cause, "Please try again."),
			);
		}
	}, [dropLookedUpAncestor, restore, resumeAgent]);
	const confirmDeleteSession = useCallback((session: DashboardSession) => {
		haptics.warning();
		const copy = isCloudHost(sessionHostId(session)) ? ARCHIVE_CLOUD_SESSION_CONFIRM : ARCHIVE_SESSION_CONFIRM;
		Alert.alert(copy.title, copy.message, [
			{ text: copy.cancel, style: "cancel" },
			{
				text: copy.confirm,
				style: "destructive",
				onPress: () => void kill(session.id, sessionHostId(session))
					.then(() => dropLookedUpAncestor(session))
					.catch(() => {}),
			},
		]);
	}, [dropLookedUpAncestor, kill]);
	const machineOffline = useCallback((session: DashboardSession) => {
		const hostId = sessionHostId(session);
		return hostId ? hostsById.get(hostId)?.connection !== "open" : false;
	}, [hostsById]);
	const [restoringKey, setRestoringKey] = useState<string>();
	const [restoreErrors, setRestoreErrors] = useState<Record<string, string>>({});
	const restoringRef = useRef<string | undefined>(undefined);
	const restoreGeneration = useRef(0);
	const focusEpoch = useRef(0);
	useFocusEffect(useCallback(() => () => { focusEpoch.current += 1; }, []));
	useEffect(() => () => { restoreGeneration.current += 1; }, []);
	const restoreArchived = useCallback(async (session: DashboardSession) => {
		if (restoringRef.current || machineOffline(session)) return;
		const key = hostedSessionKey(session);
		const generation = restoreGeneration.current;
		const focusedAt = focusEpoch.current;
		const current = () => generation === restoreGeneration.current;
		restoringRef.current = key;
		setRestoringKey(key);
		setRestoreErrors(({ [key]: _cleared, ...rest }) => rest);
		try {
			await restore(session.id, sessionHostId(session));
			if (!current()) return;
			haptics.success();
			if (focusEpoch.current !== focusedAt) return;
			router.push({
				pathname: "/session/[id]",
				params: { id: session.id, projectId: session.projectId, hostId: sessionHostId(session) ?? currentHostId },
			});
		} catch (cause) {
			if (!current()) return;
			haptics.error();
			setRestoreErrors((currentErrors) => ({
				...currentErrors,
				[key]: userFacingError(cause, "Couldn't restore this session."),
			}));
		} finally {
			if (current()) {
				restoringRef.current = undefined;
				setRestoringKey(undefined);
			}
		}
	}, [currentHostId, machineOffline, restore, router]);
	const refreshTree = useCallback(async () => {
		try {
			await onRefresh();
		} finally {
			clearLookedUpAncestors();
			setArchiveRefresh((value) => value + 1);
		}
	}, [clearLookedUpAncestors, onRefresh]);

	const renderItem = useCallback(({ item }: { item: MobileFleetRow }) => {
		if (item.kind === "archive") {
			return (
				<Pressable
					accessibilityLabel={archiveCount === undefined ? "Archive" : `Archive, ${archiveCount} session${archiveCount === 1 ? "" : "s"}`}
					accessibilityRole="button"
					accessibilityState={{ expanded: archiveShown }}
					onPress={() => (searching ? setSearchArchiveOpen : setArchiveOpen)((open) => !open)}
					style={({ pressed }) => [styles.row, styles.archiveRow, pressed && styles.pressed]}
				>
					<AppSymbol name={archiveShown ? "chevronDown" : "chevronForward"} size={iconSize.xs} />
					<AppSymbol name="archive" size={iconSize.md} />
					<Text style={styles.title}>Archive</Text>
					<Text style={styles.rollup}>{archiveCount}</Text>
				</Pressable>
			);
		}
		if (item.kind === "archive-status") {
			if (archive.error) {
				return (
					<Pressable accessibilityLabel="Retry loading archived sessions" accessibilityRole="button"
						onPress={archive.retry} style={({ pressed }) => [styles.archiveStatus, pressed && styles.pressed]}>
						<Text accessibilityRole="alert" style={styles.archiveError}>{archive.error}</Text>
						<Text style={styles.archiveAction}>Retry</Text>
					</Pressable>
				);
			}
			if (archive.loading) {
				return <View accessible accessibilityLabel="Loading archived sessions" style={styles.archiveStatus}>
					<Text style={styles.detail}>Loading archived sessions…</Text>
				</View>;
			}
			return (
				<Pressable accessibilityLabel="Show more archived sessions" accessibilityRole="button"
					onPress={archive.loadMore} style={({ pressed }) => [styles.archiveStatus, pressed && styles.pressed]}>
					<Text style={styles.archiveAction}>Show more</Text>
				</Pressable>
			);
		}
		if (item.kind === "archived") {
			const hostId = sessionHostId(item.session);
			const key = hostedSessionKey(item.session);
			return (
				<ArchivedWorkerRow
					nowBucket={nowBucket}
					offline={machineOffline(item.session)}
					onOpen={(session) => {
						const href = archivedSessionHref(session, currentHostId);
						rememberArchivedRow(session, href.params.hostId);
						router.push(href);
					}}
					onRestore={(session) => void restoreArchived(session)}
					projectName={projectNames.get(hostId ? hostedRowKey(hostId, item.session.projectId) : item.session.projectId)}
					restoreDisabled={restoringKey !== undefined}
					restoreError={restoreErrors[key]}
					restoring={restoringKey === key}
					session={item.session}
					showMachine
				/>
			);
		}
		const expandable = rowHasChildren(item);
		const expanded = expandable ? !collapsed.has(item.key) : undefined;
		if (item.kind === "project") {
			const summary = rollupText(fleetSessions([item.node]), visible.leadIns);
			return (
				<Pressable
					accessibilityLabel={`${item.node.project.name}, ${summary}`}
					accessibilityRole="button"
					accessibilityState={{ expanded }}
					onPress={() => toggle(item.key)}
					style={({ pressed }) => [styles.row, styles.projectRow, pressed && styles.pressed]}
				>
					<AppSymbol name={expanded ? "chevronDown" : "chevronForward"} size={iconSize.xs} />
					<AppSymbol name="folder" size={iconSize.md} />
					<View style={styles.nameAndCounts}>
						<Text numberOfLines={1} style={styles.title}>{item.node.project.name}</Text>
						<Text style={styles.rollup}>{keepPartsWhole(summary)}</Text>
					</View>
				</Pressable>
			);
		}
		if (item.kind === "machine") {
			const host = hostsById.get(item.node.machine.id);
			const connection = host?.connection === "connecting" ? "connecting"
				: host?.connection === "closed" || !item.node.machine.reachable ? "offline" : undefined;
			const summary = rollupText(item.node.sessions, visible.leadIns);
			return (
				<Pressable
					accessibilityLabel={[item.node.machine.name, connection, summary].filter(Boolean).join(", ")}
					accessibilityRole="button"
					accessibilityState={{ expanded }}
					onPress={() => toggle(item.key)}
					style={({ pressed }) => [styles.row, styles.indentedRow, pressed && styles.pressed]}
				>
					<AppSymbol name={expanded ? "chevronDown" : "chevronForward"} size={iconSize.xs} />
					<AppSymbol name="server" size={iconSize.md} />
					<View style={styles.nameAndCounts}>
						<View style={styles.copy}>
							<Text numberOfLines={1} style={styles.title}>{item.node.machine.name}</Text>
							{connection ? <Text style={styles.detail}>{connection === "offline" ? "Offline" : "Connecting…"}</Text> : null}
						</View>
						<Text style={styles.rollup}>{keepPartsWhole(summary)}</Text>
					</View>
				</Pressable>
			);
		}

		const role = sessionRole(item.node);
		const visual = statusVisual(theme, item.node.session.source.status);
		const onMachine = item.otherMachine
			? `On ${hostsById.get(item.node.machineId)?.name ?? item.node.machineId}`
			: undefined;
		const connection = item.otherMachine ? connectionLabel(hostsById.get(item.node.machineId)) : undefined;
		const parentUnavailable = parentUnavailableText(item.node);
		const receiver = reportsGoToName(item.key);
		const reportsLine = receiver && `Reports go to ${receiver}`;
		const detail = [role, visual.label, onMachine, connection, parentUnavailable, reportsLine].filter(Boolean).join(" · ");
		const descendants = rollupText(item.node.children, visible.leadIns);
		const source = item.node.session.source;
		if (isWorkerSession(source)) {
			const rowKey = hostedSessionKey(source);
			return (
				<WorkerListRow
					activeSwipeId={activeSwipeId}
					counts={descendants}
					hostId={item.node.machineId ?? currentHostId}
					isRenaming={renamingWorkerId === rowKey}
					updated={relativeTime(boardOrderAt(source))}
					onDelete={() => confirmDeleteSession(source)}
					onRename={(title) => renameTreeWorker(source, title)}
					onRenameCancel={() => setRenamingWorkerId(undefined)}
					onRenameStart={() => setRenamingWorkerId(rowKey)}
					onRestore={() => void runWorkerRecovery(source, "restore")}
					onResume={() => void runWorkerRecovery(source, "resume")}
					onSetPinned={(pinned) => updateWorkerPin(source, pinned)}
					onSetRead={(read) => updateWorkerRead(source, read)}
					onSwipeClose={closeExclusiveSwipe}
					onSwipeOpen={openExclusiveSwipe}
					onTreeToggle={expandable ? () => toggle(item.key) : undefined}
					onInspect={() => inspect(item.key)}
					projectName={[role, onMachine, connection, parentUnavailable, reportsLine].filter(Boolean).join(" · ")}
					rowKey={rowKey}
					session={source}
					treeDepth={item.depth}
					treeExpanded={expanded}
				/>
			);
		}
		return (
			<Pressable
				accessibilityActions={expandable ? [{
					name: "toggleBranch",
					label: `${expanded ? "Collapse" : "Expand"} branch`,
				}] : undefined}
				accessibilityLabel={[
					item.node.session.title,
					role,
					visual.label,
					onMachine,
					connection,
					parentUnavailable,
					reportsLine,
					descendants,
				].filter(Boolean).join(", ")}
				accessibilityRole="button"
				onAccessibilityAction={expandable ? (event) => {
					if (event.nativeEvent.actionName === "toggleBranch") toggle(item.key);
				} : undefined}
				onPress={() => inspect(item.key)}
				style={({ pressed }) => [
					styles.row,
					{ paddingLeft: gutter + item.depth * space.lg },
					pressed && styles.pressed,
				]}
			>
				{expandable ? (
					<Pressable
						accessibilityLabel={`${expanded ? "Collapse" : "Expand"} ${item.node.session.title}`}
						accessibilityRole="button"
						accessibilityState={{ expanded }}
						hitSlop={space.sm}
						onPress={(event) => {
							event.stopPropagation();
							toggle(item.key);
						}}
						style={styles.disclosure}
					>
						<AppSymbol name={expanded ? "chevronDown" : "chevronForward"} size={iconSize.xs} />
					</Pressable>
				) : <View style={styles.disclosure} />}
				<Dot color={visual.color} breathing={visual.breathing} size={8} />
				<View style={styles.nameAndCounts}>
					<View style={styles.copy}>
						<Text numberOfLines={1} style={styles.title}>{item.node.session.title}</Text>
						<Text style={styles.detail}>{breakAfterDots(detail)}</Text>
					</View>
					{descendants ? <Text style={styles.rollup}>{keepPartsWhole(descendants)}</Text> : null}
				</View>
			</Pressable>
		);
	}, [activeSwipeId, archive.error, archive.loadMore, archive.loading, archive.retry, archiveCount, archiveShown,
		closeExclusiveSwipe, collapsed, confirmDeleteSession, currentHostId, hostsById, inspect, machineOffline, nowBucket,
		openExclusiveSwipe, projectNames, renameTreeWorker, renamingWorkerId, reportsGoToName, restoreArchived, restoreErrors, restoringKey, router,
		runWorkerRecovery, searching, styles, theme, toggle, updateWorkerPin, visible.leadIns]);

	const total = countAll(stateCounts);
	const matched = countAll(countMobileFleetStates(fleetSessions(visible.projects), visible.leadIns));
	const unread = filter === "action" ? unreadReasons(hosts, phoneOffline) : [];
	const [emptyTitle, emptyMessage] = searching ? ["No matches", "Try a different name, session ID, branch or pull request."]
		: unread.length ? ["No sessions here", unread.join("\n")]
			: filter === "action" ? [team ? "Nothing needs you in this team" : "Nothing needs you", stillWorkingText(stateCounts.working)]
				: ["No sessions here", "This filter has no current matches."];
	const header = (
		<>
			{ListHeaderComponent}
			{team ? (
				<View style={styles.bar}>
					<Pressable
						accessibilityLabel="All teams"
						accessibilityRole="button"
						onPress={() => showTeam(undefined)}
						style={({ pressed }) => [styles.back, pressed && styles.pressed]}
					>
						<AppSymbol name="back" size={iconSize.sm} color={theme.accent} />
						<Text style={styles.backLabel}>All teams</Text>
					</Pressable>
					<Text accessibilityRole="header" numberOfLines={1} style={[styles.title, styles.teamName]}>{team.session.title}</Text>
				</View>
			) : null}
			<ScrollView
				horizontal
				contentContainerStyle={styles.chips}
				keyboardShouldPersistTaps="handled"
				scrollsToTop={false}
				showsHorizontalScrollIndicator={false}
				style={styles.chipStrip}
			>
				{[undefined, ...fleetStateOrder.filter((state) => stateCounts[state] > 0 || state === filter)].map((state) => (
					<Pressable
						key={state ?? "all"}
						accessibilityRole="button"
						accessibilityState={{ selected: filter === state }}
						hitSlop={{ top: (touchTarget - CHIP_HEIGHT) / 2, bottom: (touchTarget - CHIP_HEIGHT) / 2 }}
						onPress={() => {
							haptics.select();
							setFilter(filter === state ? undefined : state);
						}}
						style={({ pressed }) => [styles.chip, filter === state ? styles.chipSelected : styles.chipIdle, pressed && styles.chipPressed]}
						testID={`fleet-state-${state ?? "all"}`}
					>
						<Text style={[styles.chipLabel, filter === state && styles.chipLabelSelected]}>
							{state ? `${chipLabel(state)} ${stateCounts[state]}` : `All ${total}`}
						</Text>
					</Pressable>
				))}
			</ScrollView>
			{filter || searching ? (
				<Text accessibilityLiveRegion="polite" style={[styles.detail, styles.matches]}>{`${matched} of ${total} sessions`}</Text>
			) : null}
			{narrowedBy && matched === 0 && !(searching && archiveShown) ? (
				<EmptyState
					icon="search"
					title={emptyTitle}
					message={emptyMessage}
					action={archiveHidden
						? <Button title="View all sessions" variant="secondary" onPress={() => filter ? setFilter(undefined) : showTeam(undefined)} />
						: undefined}
				/>
			) : null}
		</>
	);

	return (
		<>
			<FlatList
				ref={list}
				accessibilityElementsHidden={inspecting}
				importantForAccessibility={inspecting ? "no-hide-descendants" : "auto"}
				scrollsToTop={!inspecting}
				data={rows}
				CellRendererComponent={FleetCell}
				onContentSizeChange={(_width, height) => { layout.content = height; }}
				onTouchStart={() => clearTimeout(nextLook.current)}
				scrollToOverflowEnabled={insetsForBars}
				keyExtractor={(item) => item.key}
				// Grown for an empty list's message only: rows that fit between the bars don't scroll.
				contentContainerStyle={{ flexGrow: rows.length ? 0 : 1, paddingBottom: contentBottomInset }}
				contentInsetAdjustmentBehavior={contentInsetAdjustmentBehavior}
				keyboardDismissMode={Platform.OS === "ios" ? "interactive" : "on-drag"}
				keyboardShouldPersistTaps="handled"
				ListEmptyComponent={narrowedBy ? undefined : ListEmptyComponent ?? undefined}
				ListHeaderComponent={header}
				onEndReached={archiveShown ? archive.loadMore : undefined}
				onEndReachedThreshold={1.5}
				onScroll={onScroll}
				refreshControl={(
					<RefreshControl
						refreshing={refreshing}
						onRefresh={refreshTree}
						progressViewOffset={Platform.OS === "android" ? overlayTopInset : undefined}
						{...refreshControlColors(theme)}
					/>
				)}
				renderItem={renderItem}
			/>
			{/* After the list, never before it: iOS's large title follows the page's first views to a scroll view. */}
			<SafeAreaListener
				pointerEvents="none"
				style={StyleSheet.absoluteFill}
				onChange={({ insets, frame }) => {
					layout.height = frame.height;
					if (insetsForBars) Object.assign(layout, { top: insets.top, bottom: insets.bottom });
				}}
			/>
			{selected ? (
				<FleetSessionDetails
					entry={selected}
					reportsTo={reportsToName(selected.node)}
					reportsGoTo={isFleetSessionArchived(selected.node.session) ? reportsGoToName(selected.node.key) : undefined}
					startedBy={startedByName(selected.node)}
					ancestors={ancestors}
					host={hostsById.get(selected.node.machineId)}
					projectName={projectNameFor(selected.node.machineId, selected.node.projectId)}
					position={results.indexOf(selected.node.key)}
					total={results.length}
					contentBottomInset={contentBottomInset}
					contentInsetAdjustmentBehavior={contentInsetAdjustmentBehavior}
					overlayTopInset={overlayTopInset}
					onBack={backToResults}
					onStep={stepTo}
					onOpen={openSelected}
					onFocusTeam={focusTeam}
					onChangeManager={openManagerSheet}
					changingManager={changingManager}
				/>
			) : null}
			{tapCovered ? <View onStartShouldSetResponder={() => true} style={StyleSheet.absoluteFill} testID="fleet-tap-cover" /> : null}
			<ToastHost toast={toast} bottomOffset={Platform.OS === "android" ? contentBottomInset : undefined} />
		</>
	);
}

const makeStyles = (theme: Theme) => StyleSheet.create({
	row: {
		minHeight: touchTarget,
		flexDirection: "row",
		alignItems: "center",
		gap: space.sm,
		paddingHorizontal: gutter,
		paddingVertical: space.sm,
		borderBottomColor: theme.borderSubtle,
		borderBottomWidth: rowDividerWidth,
	},
	projectRow: { minHeight: touchTarget + space.xxs },
	archiveRow: { marginTop: space.md },
	indentedRow: { paddingLeft: gutter + space.lg },
	pressed: { backgroundColor: theme.bgSubtle },
	archiveStatus: { minHeight: touchTarget, paddingHorizontal: gutter, flexDirection: "row", alignItems: "center", justifyContent: "center", gap: space.sm },
	archiveError: { ...type.footnote, color: theme.red, flexShrink: 1 },
	archiveAction: { ...type.footnote, color: theme.accent, fontWeight: "600" },
	disclosure: { width: iconSize.md, minHeight: iconSize.md, alignItems: "center", justifyContent: "center" },
	// Counts that do not fit beside the name move to the next line; `copy` keeps its text's width as its basis so they can.
	nameAndCounts: { flex: 1, minWidth: 0, flexDirection: "row", flexWrap: "wrap", alignItems: "center", columnGap: space.sm },
	copy: { minWidth: 0, flexGrow: 1, flexShrink: 1 },
	title: { ...type.headline, color: theme.textPrimary, minWidth: 0, flexShrink: 1 },
	detail: { ...type.footnote, color: theme.textTertiary },
	rollup: { ...type.caption1, color: theme.textTertiary, flexShrink: 1 },
	chipStrip: { flexGrow: 0 },
	chips: { flexDirection: "row", alignItems: "center", gap: space.sm, paddingHorizontal: gutter, paddingVertical: space.sm },
	chip: { height: CHIP_HEIGHT, justifyContent: "center", paddingHorizontal: space.md, borderRadius: radius.pill, borderCurve: "continuous" },
	chipIdle: { borderWidth: rowDividerWidth, borderColor: theme.borderDefault },
	chipSelected: { backgroundColor: theme.accentTint },
	chipPressed: { opacity: press.opacity },
	chipLabel: { ...type.subheadline, color: theme.textSecondary },
	chipLabelSelected: { color: theme.accent },
	matches: { paddingHorizontal: gutter, paddingBottom: space.sm },
	details: { backgroundColor: theme.bgBase },
	bar: { flexDirection: "row", alignItems: "center" },
	detailsBar: { borderBottomWidth: rowDividerWidth, borderBottomColor: theme.borderDefault },
	barBack: { flexGrow: 1, flexShrink: 1, paddingRight: space.sm },
	barBackLabel: { flexShrink: 1 },
	position: { ...type.footnote, color: theme.textTertiary, fontVariant: ["tabular-nums"] },
	step: { minWidth: touchTarget, minHeight: touchTarget, alignItems: "center", justifyContent: "center" },
	stepDisabled: { opacity: stateOpacity.disabled },
	teamName: { flex: 1, paddingRight: gutter },
	path: {
		flexDirection: "row", flexWrap: "wrap", alignItems: "center", gap: space.sm,
		paddingHorizontal: gutter, paddingVertical: space.sm,
		borderBottomWidth: rowDividerWidth, borderBottomColor: theme.borderDefault,
	},
	pathStep: { flexDirection: "row", alignItems: "center", gap: space.sm, maxWidth: "100%" },
	pathCard: {
		flexDirection: "row", alignItems: "center", gap: space.xs, flexShrink: 1,
		paddingHorizontal: space.sm, paddingVertical: space.xs,
		borderWidth: rowDividerWidth, borderColor: theme.borderDefault, borderRadius: radius.sm, borderCurve: "continuous",
		backgroundColor: theme.bgElevated,
	},
	// The wider edge comes off the padding, so the step keeps its size.
	pathCardLast: {
		borderWidth: PATH_LAST_EDGE_WIDTH, borderColor: theme.highlight,
		paddingHorizontal: space.sm + rowDividerWidth - PATH_LAST_EDGE_WIDTH,
		paddingVertical: space.xs + rowDividerWidth - PATH_LAST_EDGE_WIDTH,
	},
	pathText: { ...type.footnote, color: theme.textPrimary, flexShrink: 1 },
	actions: { gap: space.sm },
	back: { minHeight: touchTarget, flexDirection: "row", alignItems: "center", gap: space.xs, paddingHorizontal: gutter },
	backLabel: { ...type.body, color: theme.accent },
	detailsBody: { gap: space.xxs, paddingHorizontal: gutter, paddingVertical: space.sm },
	detailsTitle: { ...type.title2, color: theme.textPrimary },
	fact: { ...type.body, color: theme.textPrimary },
	// A time that does not fit beside the heading moves under it.
	goalHead: { flexDirection: "row", flexWrap: "wrap", alignItems: "center", justifyContent: "space-between", columnGap: space.sm },
	goalTime: { flexDirection: "row", alignItems: "center", gap: space.xs, maxWidth: "100%" },
	goalTimeText: { flexShrink: 1 },
});
