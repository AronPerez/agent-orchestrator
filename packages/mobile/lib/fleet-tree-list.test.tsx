import { useFocusEffect } from "expo-router";
import { useCallback, type ComponentProps } from "react";
import { BackHandler } from "react-native";
import { act, create, type ReactTestInstance, type ReactTestRenderer } from "react-test-renderer";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, type DashboardSession, type OrchestratorLink } from "./api";
import type { ArchiveSource } from "./archive/useArchivedSessions";
import { CLOUD_HOST_ID } from "./cloud/mapping";
import { UnreachableError } from "./connectionError";
import type { HostedOrchestrator, HostedProject, HostedSession } from "./hostedRows";

const fixtures = vi.hoisted(() => ({
	push: vi.fn(),
	platform: "ios",
	scrollToOffset: vi.fn(),
	focusEffects: new Set<{ focus(): void; blur(): void }>(),
	blur: () => { for (const effect of fixtures.focusEffects) effect.blur(); },
	focus: () => { for (const effect of fixtures.focusEffects) effect.focus(); },
	back: [] as (() => boolean)[],
	dismissKeyboard: vi.fn(),
	announce: vi.fn(),
	getItem: vi.fn(async (_key: string) => null as string | null),
	setItem: vi.fn(async (_key: string, _value: string) => {}),
	getSession: vi.fn(),
	canChangeSessionManager: vi.fn(async () => false),
	changeSessionManager: vi.fn(),
	archiveOptions: null as null | { active: boolean; exhaustive: boolean; refreshToken: number },
	archive: {
		rows: [] as HostedSession[], total: 0, loading: false, error: null as string | null,
		hasMore: false, loadMore: vi.fn(), retry: vi.fn(),
	},
	app: {
		kill: vi.fn(async () => {}), renameWorker: vi.fn(async () => {}), setWorkerPinned: vi.fn(async () => {}),
		setWorkerRead: vi.fn(async () => {}),
		restore: vi.fn(async () => {}), resumeAgent: vi.fn(async () => {}), configForHost: vi.fn(), refreshHost: vi.fn(async () => {}),
		connection: "open", currentHostId: "box", hostStates: [], projects: [], allProjects: [],
	},
	theme: new Proxy({}, { get: (_, key) => `#${String(key)}` }),
}));

vi.mock("expo-router", async () => {
	const React = await import("react");
	return {
		useRouter: () => ({ push: fixtures.push }),
		useFocusEffect: (effect: () => void | (() => void)) => React.useEffect(() => {
			let cleanup = effect();
			const subscription = {
				focus: () => { cleanup = effect(); },
				blur: () => { cleanup?.(); cleanup = undefined; },
			};
			fixtures.focusEffects.add(subscription);
			return () => {
				subscription.blur();
				fixtures.focusEffects.delete(subscription);
			};
		}, [effect]),
	};
});
vi.mock("./api", () => ({
	getSession: fixtures.getSession,
	canChangeSessionManager: fixtures.canChangeSessionManager,
	changeSessionManager: fixtures.changeSessionManager,
	ApiError: class ApiError extends Error {
		constructor(readonly status: number, message: string) {
			super(message);
		}
	},
}));
vi.mock("react-native-safe-area-context", () => ({
	SafeAreaListener: "SafeAreaListener",
	SafeAreaProvider: "SafeAreaProvider",
	SafeAreaView: "SafeAreaView",
}));
vi.mock("@react-native-async-storage/async-storage", () => ({
	default: { getItem: fixtures.getItem, setItem: fixtures.setItem },
}));
vi.mock("react-native", async () => {
	const React = await import("react");
	const host = (name: string) => ({ children, ...props }: { children?: React.ReactNode }) => React.createElement(name, props, children);
	return {
		AccessibilityInfo: { announceForAccessibility: fixtures.announce },
		FlatList: React.forwardRef(function FlatList({ data, renderItem, CellRendererComponent, ListHeaderComponent, ListEmptyComponent, ...props }: any, ref) {
			React.useImperativeHandle(ref, () => ({ scrollToOffset: fixtures.scrollToOffset }));
			return React.createElement("FlatList", { ...props, data },
				ListHeaderComponent,
				data.length ? data.map((item: { key: string }, index: number) => React.createElement(CellRendererComponent, { key: item.key, cellKey: item.key }, renderItem({ item, index }))) : ListEmptyComponent);
		}),
		BackHandler: {
			addEventListener: (_event: string, handler: () => boolean) => {
				fixtures.back.push(handler);
				return { remove: () => { fixtures.back = fixtures.back.filter((entry) => entry !== handler); } };
			},
		},
		Keyboard: { dismiss: fixtures.dismissKeyboard },
		Platform: { get OS() { return fixtures.platform; } },
		Pressable: host("Pressable"),
		ScrollView: host("ScrollView"),
		RefreshControl: host("RefreshControl"),
		StyleSheet: { absoluteFill: {}, hairlineWidth: 0.5, create: (styles: object) => styles },
		Text: host("Text"),
		View: host("View"),
		Alert: { alert: vi.fn() },
	};
});
vi.mock("./store", () => ({ useApp: () => fixtures.app }));
vi.mock("./archive/useArchivedSessions", () => ({
	useArchivedSessions: (_sources: unknown, options: { active: boolean; exhaustive: boolean; refreshToken: number }) => {
		fixtures.archiveOptions = options;
		return fixtures.archive;
	},
}));
vi.mock("./worker-list-row", () => ({ WorkerListRow: "WorkerListRow" }));
vi.mock("./archived-worker-row", () => ({ ArchivedWorkerRow: "ArchivedWorkerRow" }));
vi.mock("./haptics", () => ({ haptics: { select: vi.fn(), success: vi.fn(), error: vi.fn(), warning: vi.fn() } }));
vi.mock("./ThemeProvider", () => ({
	useTheme: () => fixtures.theme,
	useThemedStyles: (factory: (theme: object) => object) => factory(fixtures.theme),
}));
vi.mock("./Toast", () => ({ ToastHost: "ToastHost" }));
vi.mock("./AppSymbol", () => ({ AppSymbol: "AppSymbol" }));
vi.mock("./icons", () => ({ Feather: "Feather" }));
vi.mock("react-native-svg", () => ({ default: "Svg", Circle: "Circle", Defs: "Defs", Pattern: "Pattern", Rect: "Rect" }));
vi.mock("./useNow", () => ({ useNow: () => Date.parse("2026-12-27T12:00:00Z"), MINUTE_MS: 60_000 }));
vi.mock("./ui", () => ({ Button: "Button", Dot: "Dot", EmptyState: "EmptyState" }));
vi.mock("./refreshControlColors", () => ({ refreshControlColors: () => ({}) }));

import { FleetTreeList } from "./fleet-tree-list";
import { FLEET_COLLAPSE_STORAGE_KEY } from "./fleet-collapse-store";
import type { MobileFleetHost } from "./fleet-tree-model";
import { takeSheetResult, type ManagerChoice, type managerSheetRoute } from "./sheetResult";

function worker(id: string, over: Partial<DashboardSession> = {}): HostedSession {
	return {
		id,
		projectId: "project",
		hostId: "box",
		hostName: "Build box",
		status: "working",
		mode: "chat",
		branch: null,
		issueId: null,
		issueTitle: null,
		userPrompt: null,
		displayName: id,
		summary: null,
		createdAt: "2026-11-17T12:00:00Z",
		lastActivityAt: "2026-11-17T12:00:00Z",
		...over,
	};
}

function orchestrator(id: string, over: Partial<OrchestratorLink> = {}): HostedOrchestrator {
	return {
		id,
		projectId: "project",
		projectName: "Project",
		title: "Storefront lead",
		hostId: "box",
		hostName: "Build box",
		status: "working",
		mode: "chat",
		...over,
	};
}

const project: HostedProject = { id: "project", name: "Project", hostId: "box", hostName: "Build box" };
let mountedViews: ReactTestRenderer[] = [];

function render(
	sessions: HostedSession[],
	archiveSources: readonly ArchiveSource[] = [],
	connection: "closed" | "connecting" | "open" = "closed",
	additionalHosts: readonly MobileFleetHost[] = [],
	orchestrators: readonly HostedOrchestrator[] = [],
): ReactTestRenderer {
	let view!: ReactTestRenderer;
	act(() => {
		view = create(fleetList(sessions, archiveSources, connection, additionalHosts, orchestrators));
	});
	mountedViews.push(view);
	return view;
}

function fleetList(
	sessions: HostedSession[],
	archiveSources: readonly ArchiveSource[] = [],
	connection: "closed" | "connecting" | "open" = "closed",
	additionalHosts: readonly MobileFleetHost[] = [],
	orchestrators: readonly HostedOrchestrator[] = [],
	over: Partial<ComponentProps<typeof FleetTreeList>> = {},
) {
	return (
		<FleetTreeList
			contentBottomInset={0}
			archiveSources={archiveSources}
			hosts={[{ hostId: "box", name: "Build box", connection }, ...additionalHosts]}
			onRefresh={() => {}}
			orchestrators={orchestrators}
			projects={[project]}
			query=""
			refreshing={false}
			sessions={sessions}
			{...over}
		/>
	);
}

function workerRow(view: ReactTestRenderer, id: string, hostId = "box"): ReactTestInstance | undefined {
	return view.root.findAllByType("WorkerListRow" as never)
		.find((row) => row.props.session.id === id && row.props.hostId === hostId);
}
function shownRows(view: ReactTestRenderer): string[] {
	return view.root.findAllByType("WorkerListRow" as never).map((row) => `${row.props.hostId}/${row.props.session.id}`);
}
function toggleTeam(view: ReactTestRenderer, id: string, hostId?: string) {
	act(() => workerRow(view, id, hostId)!.props.onTreeToggle());
}
/** Every text on the screen, with its non-breaking spaces as plain ones. */
function texts(view: ReactTestRenderer): string[] {
	return view.root.findAllByType("Text" as never).map((node) => [node.props.children].flat().join("").replaceAll("\u00a0", " "));
}
function projectRows(view: ReactTestRenderer): string[] {
	return view.root.findAllByType("Pressable" as never)
		.map((row) => String(row.props.accessibilityLabel)).filter((label) => /^(project|other), /i.test(label));
}

afterEach(() => {
	act(() => {
		for (const view of mountedViews) view.unmount();
	});
	mountedViews = [];
	vi.useRealTimers();
});

beforeEach(() => {
	vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
	fixtures.push.mockClear();
	fixtures.announce.mockClear();
	fixtures.platform = "ios";
	fixtures.scrollToOffset.mockClear();
	fixtures.back = [];
	fixtures.getItem.mockReset().mockResolvedValue(null);
	fixtures.setItem.mockClear();
	fixtures.getSession.mockReset().mockImplementation(() => new Promise(() => {}));
	fixtures.app.configForHost.mockReset().mockReturnValue({
		host: "box.test", httpPort: "3011", muxPort: "3011", password: "secret", hostId: "box",
	});
	fixtures.app.restore.mockReset().mockResolvedValue(undefined);
	fixtures.archiveOptions = null;
	Object.assign(fixtures.archive, { rows: [], total: 0, loading: false, error: null, hasMore: false });
	fixtures.archive.loadMore.mockClear();
	fixtures.archive.retry.mockClear();
});

describe("FleetTreeList", () => {
	it("keeps a large offline branch summarized while folded and persists disclosure", async () => {
		const view = render(Array.from({ length: 8 }, (_, index) => worker(`Worker ${index}`)));
		await act(async () => {});
		const projectRow = view.root.findByProps({ accessibilityLabel: "Project, 8 working" });
		expect(projectRow.props.accessibilityState).toEqual({ expanded: false });
		expect(view.root.findAllByProps({ children: "Build box" })).toHaveLength(0);

		act(() => projectRow.props.onPress());
		expect(view.root.findByProps({ accessibilityLabel: "Build box, offline, 8 working" })).toBeTruthy();
		expect(fixtures.setItem).toHaveBeenCalledWith(
			FLEET_COLLAPSE_STORAGE_KEY,
			expect.stringContaining(":false"),
		);
	});

	it("routes a worker row through its owning machine", () => {
		const view = render([worker("Manager"), worker("Child", { parentSessionId: "Manager", status: "needs_input" })]);
		expect(workerRow(view, "Child")).toBeUndefined();
		toggleTeam(view, "Manager");
		const child = view.root.findAllByType("WorkerListRow" as never)
			.find((row) => row.props.session.id === "Child")!;

		expect(child.props.hostId).toBe("box");
		expect(child.props.session.projectId).toBe("project");
		expect(view.root.findAllByType("WorkerListRow" as never).find((row) => row.props.session.id === "Manager")?.props.treeDepth).toBe(2);
		expect(child.props.treeDepth).toBe(3);
	});

	it("announces descendant attention and missing-parent state", () => {
		const view = render([
			worker("Manager"),
			worker("Child", { parentSessionId: "Manager", status: "needs_input" }),
			worker("Orphan", { parentSessionId: "missing" }),
		]);

		const rows = view.root.findAllByType("WorkerListRow" as never);
		expect(rows.find((row) => row.props.session.id === "Manager")?.props).toMatchObject({ projectName: "Manager", counts: "1 needs you" });
		expect(rows.find((row) => row.props.session.id === "Orphan")?.props.projectName).toBe("Worker · Parent unavailable");
	});

	it("renders worker rows through the existing action-capable row", () => {
		const view = render([worker("Worker")]);
		const row = view.root.findByType("WorkerListRow" as never);

		expect(row.props.session.id).toBe("Worker");
		expect(row.props.onSetPinned).toEqual(expect.any(Function));
		expect(row.props.onRename).toEqual(expect.any(Function));
		expect(row.props.onDelete).toEqual(expect.any(Function));
		expect(row.props.onResume).toEqual(expect.any(Function));
	});

	it("hydrates an archived parent and keeps the archive disclosure available", () => {
		fixtures.archive.rows = [
			worker("Grandparent", { status: "terminated", isTerminated: true }),
			worker("Parent", { parentSessionId: "Grandparent", status: "terminated", isTerminated: true }),
			worker("Unrelated", { projectId: "other", status: "terminated", isTerminated: true }),
		];
		fixtures.archive.total = 3;
		const sources: ArchiveSource[] = [{ hostId: "box", summary: { total: 3, byProject: { project: 3 } } }];
		const view = render([worker("Child", { parentSessionId: "Parent" })], sources);
		toggleTeam(view, "Grandparent");
		toggleTeam(view, "Parent");

		expect(view.root.findAllByType("WorkerListRow" as never).map((row) => row.props.session.id)).toEqual(["Grandparent", "Parent", "Child"]);
		expect(view.root.findByProps({ accessibilityLabel: "Archive, 3 sessions" })).toBeTruthy();
		expect(projectRows(view)).toEqual(["Project, 1 working"]);
		expect(fixtures.archiveOptions).toMatchObject({ active: false, exhaustive: false });
	});

	it("looks up a replaced orchestrator directly without exhausting the worker archive", async () => {
		let answer!: (session: DashboardSession) => void;
		fixtures.getSession.mockReturnValueOnce(new Promise((resolve) => { answer = resolve; }));
		const historical = {
			...worker("Past orchestrator", { kind: "orchestrator", status: "terminated", isTerminated: true }),
			hostId: undefined,
			hostName: undefined,
		};
		const view = render([worker("Child", { parentSessionId: "Past orchestrator" })], [], "open");

		expect(fixtures.getSession).toHaveBeenCalledWith(
			expect.objectContaining({ hostId: "box" }),
			"Past orchestrator",
			expect.objectContaining({ signal: expect.any(AbortSignal) }),
		);
		await act(async () => {
			answer(historical);
			await new Promise((resolve) => setTimeout(resolve, 0));
		});
		const orchestratorRow = view.root.findAllByType("Pressable" as never).find((row) =>
			String(row.props.accessibilityLabel).includes("Past orchestrator, Orchestrator"))!;
		expect(orchestratorRow).toBeTruthy();
		expect(orchestratorRow.props.accessibilityActions).toEqual([
			{ name: "toggleBranch", label: "Collapse branch" },
		]);
		act(() => orchestratorRow.props.onAccessibilityAction({ nativeEvent: { actionName: "toggleBranch" } }));
		expect(view.root.findAllByType("WorkerListRow" as never)).toHaveLength(0);
		expect(fixtures.archiveOptions).toMatchObject({ active: false, exhaustive: false });
	});

	describe("closed parents after the app was closed", () => {
		const gone = { status: "terminated", isTerminated: true } as const;
		const parents = {
			Lead: worker("Lead", { kind: "orchestrator", ...gone }),
			Manager: worker("Manager", { parentSessionId: "Lead", goal: "Private goal text", ...gone }),
		};
		const child = worker("Child", { parentSessionId: "Manager" });
		let stored: Map<string, string>;
		beforeEach(() => {
			stored = new Map();
			fixtures.getItem.mockImplementation(async (key) => stored.get(key) ?? null);
			fixtures.setItem.mockImplementation(async (key, value) => { stored.set(key, value); });
			answer(parents);
		});
		afterEach(() => { fixtures.setItem.mockImplementation(async () => {}); });
		const answer = (known: Record<string, HostedSession>) => fixtures.getSession.mockReset().mockImplementation(async (_config, id: string) => {
			if (!known[id]) throw new ApiError(404, "Not Found");
			return known[id];
		});
		const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 20)); });
		/** Opens the app anew, as after it was closed: nothing is left but what is stored. */
		const open = async (connection: "closed" | "open", sessions = [child]) => {
			act(() => { for (const view of mountedViews.splice(0)) view.unmount(); });
			const view = render(sessions, [], connection);
			await settle();
			return view;
		};
		const labels = (view: ReactTestRenderer) => view.root.findAllByType("Pressable" as never).map((row) => String(row.props.accessibilityLabel));

		it("keeps a worker where it stood when the list opens while the computer is off", async () => {
			const connected = shownRows(await open("open"));
			expect(connected).toContain("box/Manager");
			const looked = fixtures.getSession.mock.calls.length;

			const off = await open("closed");
			expect(fixtures.getSession).toHaveBeenCalledTimes(looked);
			expect(shownRows(off)).toEqual(connected);
			expect(labels(off).some((label) => label.startsWith("Lead, Orchestrator"))).toBe(true);
			expect(workerRow(off, "Manager")!.props.projectName).not.toContain("Parent unavailable");
			expect(JSON.stringify([...stored])).not.toContain("Private goal text");
		});

		it("asks again once the computer is reached: the stored parent stands until the answer, which then counts", async () => {
			await open("open");
			answer({});
			fixtures.getSession.mockImplementation(() => new Promise(() => {}));
			expect(shownRows(await open("open"))).toEqual(["box/Manager"]);
			expect(fixtures.getSession.mock.calls.map(([, id]) => id)).toEqual(["Manager"]);

			answer({ ...parents, Manager: { ...parents.Manager, displayName: "Renamed" } });
			await open("open");
			expect(workerRow(await open("closed"), "Manager")!.props.session.displayName).toBe("Renamed");
		});

		const refresh = async (view: ReactTestRenderer) => {
			await act(async () => list(view).props.refreshControl.props.onRefresh());
			await settle();
		};

		it("keeps a worker where it stood when the computer goes off while the list is open, also after a refresh", async () => {
			const view = await open("open");
			const connected = shownRows(view);
			act(() => view.update(fleetList([child], [], "closed")));
			await refresh(view);
			expect(shownRows(view)).toEqual(connected);
			expect(labels(view).some((label) => label.startsWith("Lead, Orchestrator"))).toBe(true);
			expect(workerRow(view, "Manager")!.props.projectName).not.toContain("Parent unavailable");
		});

		it("lets go of a parent deleted since, once a refresh reaches the computer", async () => {
			const view = await open("open");
			answer({});
			await refresh(view);
			expect(shownRows(view)).toEqual(["box/Child"]);
			act(() => view.update(fleetList([child], [], "closed")));
			await refresh(view);
			expect(shownRows(view)).toEqual(["box/Child"]);
		});

		it("forgets a parent the computer no longer has", async () => {
			await open("open");
			answer({});
			expect(shownRows(await open("open"))).toEqual(["box/Child"]);
			expect(shownRows(await open("closed"))).toEqual(["box/Child"]);
		});

		it("forgets a parent that was restored from here", async () => {
			const view = await open("open");
			expect([...stored.values()].join()).toContain('"Manager"');
			fixtures.getSession.mockImplementation(() => new Promise(() => {}));
			await act(async () => { workerRow(view, "Manager")!.props.onRestore(); });
			await settle();
			expect(shownRows(view)).toEqual(["box/Child"]);
			await refresh(view);
			expect(shownRows(view)).toEqual(["box/Child"]);
			expect(shownRows(await open("closed"))).toEqual(["box/Child"]);
		});

		it("keeps the parents of sessions a filter left out", async () => {
			const other = worker("Other child", { parentSessionId: "Other manager" });
			answer({ ...parents, "Other manager": worker("Other manager", gone) });
			await open("open", [child, other]);
			await open("open", [child]);
			expect(shownRows(await open("closed", [child, other])).sort()).toEqual(["box/Manager", "box/Other manager"]);
		});

		it("stores nothing of a Cloud session", async () => {
			const cloud = { hostId: CLOUD_HOST_ID, hostName: "Cloud" };
			answer({ Manager: { ...parents.Manager, ...cloud, parentSessionId: undefined } });
			act(() => {
				mountedViews.push(create(fleetList([{ ...child, ...cloud }], [], "open", [{ hostId: CLOUD_HOST_ID, name: "Cloud", connection: "open" }])));
			});
			await settle();
			expect(shownRows(mountedViews.at(-1)!)).toEqual([`${CLOUD_HOST_ID}/Manager`]);
			expect([...stored.keys()].filter((key) => key.startsWith("ao.board"))).toEqual([]);
		});
	});

	it("draws a cross-host worker under its parent and names the worker's machine", () => {
		const view = render([
			{ ...worker("Parent"), hostId: "mac", hostName: "Mac" },
			worker("Parent"),
			worker("Child", { parentHostId: "mac", parentSessionId: "Parent", status: "needs_input" }),
		], [], "open", [{ hostId: "mac", name: "Mac", connection: "open" }]);
		toggleTeam(view, "Parent", "mac");

		const rows = view.root.findAllByType("WorkerListRow" as never);
		const child = rows.find((row) => row.props.session.id === "Child")!;
		const parents = rows.filter((row) => row.props.session.id === "Parent");
		expect(child.props.hostId).toBe("box");
		expect(child.props.treeDepth).toBe(3);
		expect(child.props.projectName).toBe("Worker · On Build box");
		expect(parents.map((row) => [row.props.hostId, row.props.projectName, row.props.counts])).toEqual([
			["mac", "Manager", "1 needs you"],
			["box", "Worker", ""],
		]);
	});

	it("marks cached sessions under a lead on another machine while their own machine is unreachable", () => {
		const list = (connection: MobileFleetHost["connection"]) => fleetList([
			{ ...worker("Lead"), hostId: "mac", hostName: "Mac" },
			worker("Task", { parentHostId: "mac", parentSessionId: "Lead" }),
		], [], connection, [{ hostId: "mac", name: "Mac", connection: "open" }], [
			orchestrator("orch", { parentHostId: "mac", parentSessionId: "Lead" }),
		]);
		let view!: ReactTestRenderer;
		act(() => { view = create(list("closed")); });
		mountedViews.push(view);
		toggleTeam(view, "Lead", "mac");

		for (const [connection, words] of [
			["closed", ["On Build box", "Offline"]],
			["connecting", ["On Build box", "Connecting…"]],
			["open", ["On Build box"]],
		] as const) {
			act(() => view.update(list(connection)));
			expect(workerRow(view, "Task")!.props.projectName).toBe(["Worker", ...words].join(" · "));
			expect(texts(view)).toContain(["Orchestrator", "Working", ...words].join(" · "));
			expect(view.root.findByProps({ accessibilityLabel: ["Storefront lead", "Orchestrator", "Working", ...words].join(", ") })).toBeTruthy();
		}
	});

	it("keeps a cross-host child as a marked root when its parent machine is offline or unknown", () => {
		const view = render([
			{ ...worker("Parent"), hostId: "mac", hostName: "Mac" },
			worker("Waiting", { parentHostId: "mac", parentSessionId: "Parent" }),
			worker("Stranger", { parentHostId: "unpaired", parentSessionId: "Parent" }),
		], [], "open", [{ hostId: "mac", name: "Mac", connection: "closed" }]);

		const rows = view.root.findAllByType("WorkerListRow" as never);
		expect(rows.find((row) => row.props.session.id === "Waiting")?.props).toMatchObject({
			treeDepth: 2,
			projectName: "Worker · Parent's machine not connected",
		});
		expect(rows.find((row) => row.props.session.id === "Stranger")?.props).toMatchObject({
			treeDepth: 2,
			projectName: "Worker · Parent on an unknown machine",
		});
	});

	it("looks up a cross-host parent on its qualified host despite a local ID collision", async () => {
		fixtures.app.configForHost.mockImplementation((hostId: string) => ({
			host: `${hostId}.test`, httpPort: "3011", muxPort: "3011", password: "secret", hostId,
		}));
		fixtures.getSession.mockResolvedValueOnce(worker("Parent", {
			status: "terminated",
			isTerminated: true,
		}));
		const view = render([
			worker("Parent"),
			worker("Child", { parentHostId: "mac", parentSessionId: "Parent" }),
		], [], "open", [{ hostId: "mac", name: "Mac", connection: "open" }]);

		expect(fixtures.getSession).toHaveBeenCalledWith(
			expect.objectContaining({ hostId: "mac" }),
			"Parent",
			expect.objectContaining({ signal: expect.any(AbortSignal) }),
		);
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		expect(projectRows(view)).toEqual(["project, 1 working", "Project, 1 working"]);
	});

	it("looks up a cross-host parent for an orchestrator child", () => {
		fixtures.app.configForHost.mockImplementation((hostId: string) => ({
			host: `${hostId}.test`, httpPort: "3011", muxPort: "3011", password: "secret", hostId,
		}));
		render([], [], "open", [{ hostId: "mac", name: "Mac", connection: "open" }], [
			orchestrator("Child", { parentHostId: "mac", parentSessionId: "Parent" }),
		]);

		expect(fixtures.getSession).toHaveBeenCalledWith(
			expect.objectContaining({ hostId: "mac" }),
			"Parent",
			expect.objectContaining({ signal: expect.any(AbortSignal) }),
		);
	});

	it("gates ancestor lookup on an open host and retries after reconnect", async () => {
		const child = worker("Child", { parentSessionId: "Parent" });
		fixtures.getSession
			.mockRejectedValueOnce(new Error("temporary timeout"))
			.mockResolvedValueOnce(worker("Parent", { status: "terminated", isTerminated: true }));
		const view = render([child]);

		expect(fixtures.getSession).not.toHaveBeenCalled();
		act(() => view.update(fleetList([child], [], "open")));
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		expect(fixtures.getSession).toHaveBeenCalledTimes(1);

		act(() => view.update(fleetList([child], [], "closed")));
		act(() => view.update(fleetList([child], [], "open")));
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		expect(fixtures.getSession).toHaveBeenCalledTimes(2);
	});

	it("serializes lookups and blocks the host after authentication rejection", async () => {
		let rejectLookup!: (cause: unknown) => void;
		fixtures.getSession.mockReturnValueOnce(new Promise((_resolve, reject) => { rejectLookup = reject; }));
		render([
			worker("First", { parentSessionId: "Parent one" }),
			worker("Second", { parentSessionId: "Parent two" }),
		], [], "open");

		expect(fixtures.getSession).toHaveBeenCalledTimes(1);
		await act(async () => rejectLookup(new ApiError(401, "Unauthorized")));
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

		expect(fixtures.getSession).toHaveBeenCalledTimes(1);
	});

	it("continues with healthy parents while a sibling lookup backs off", async () => {
		fixtures.getSession
			.mockRejectedValueOnce(new ApiError(500, "Parent one failed"))
			.mockResolvedValueOnce(worker("Parent two", { status: "terminated", isTerminated: true }));
		render([
			worker("First", { parentSessionId: "Parent one" }),
			worker("Second", { parentSessionId: "Parent two" }),
		], [], "open");

		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

		expect(fixtures.getSession.mock.calls.map((call) => call[1])).toEqual(["Parent one", "Parent two"]);
	});

	it("treats a gone parent as missing without starving later lookups", async () => {
		fixtures.getSession
			.mockRejectedValueOnce(new ApiError(410, "Gone"))
			.mockResolvedValueOnce(worker("Parent two", { status: "terminated", isTerminated: true }));
		render([
			worker("First", { parentSessionId: "Parent one" }),
			worker("Second", { parentSessionId: "Parent two" }),
		], [], "open");

		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

		expect(fixtures.getSession.mock.calls.map((call) => call[1])).toEqual(["Parent one", "Parent two"]);
	});

	it("refreshes an exact ancestor and updates its cached rename", async () => {
		fixtures.getSession
			.mockResolvedValueOnce(worker("Parent", { displayName: "Old parent", status: "terminated", isTerminated: true }))
			.mockResolvedValueOnce(worker("Parent", { displayName: "Refreshed parent", status: "terminated", isTerminated: true }));
		const child = worker("Child", { parentSessionId: "Parent" });
		const view = render([child], [], "open");
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

		let parent = view.root.findAllByType("WorkerListRow" as never)
			.find((row) => row.props.session.id === "Parent")!;
		expect(parent.props.session.displayName).toBe("Old parent");
		await act(async () => parent.props.onRename("Renamed parent"));
		parent = view.root.findAllByType("WorkerListRow" as never)
			.find((row) => row.props.session.id === "Parent")!;
		expect(parent.props.session.displayName).toBe("Renamed parent");

		await act(async () => view.root.findByType("FlatList" as never).props.refreshControl.props.onRefresh());
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		parent = view.root.findAllByType("WorkerListRow" as never)
			.find((row) => row.props.session.id === "Parent")!;
		expect(fixtures.getSession).toHaveBeenCalledTimes(2);
		expect(parent.props.session.displayName).toBe("Refreshed parent");
	});

	it("lets a refreshed archive row replace an older exact lookup", async () => {
		fixtures.getSession.mockResolvedValueOnce(worker("Parent", {
			displayName: "Lookup parent",
			status: "terminated",
			isTerminated: true,
		}));
		const child = worker("Child", { parentSessionId: "Parent" });
		const view = render([child], [], "open");
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });

		fixtures.archive.rows = [worker("Parent", {
			displayName: "Archive parent",
			status: "terminated",
			isTerminated: true,
		})];
		fixtures.archive.total = 1;
		await act(async () => {
			view.update(fleetList([child], [], "open"));
			await new Promise((resolve) => setTimeout(resolve, 0));
		});

		const parent = view.root.findAllByType("WorkerListRow" as never)
			.find((row) => row.props.session.id === "Parent")!;
		expect(parent.props.session.displayName).toBe("Archive parent");
	});

	it("updates an archive-sourced ancestor while its archive refreshes", async () => {
		fixtures.archive.rows = [worker("Parent", {
			displayName: "Archive parent",
			status: "terminated",
			isTerminated: true,
		})];
		fixtures.archive.total = 1;
		const view = render([worker("Child", { parentSessionId: "Parent" })], [], "open");
		const refreshToken = fixtures.archiveOptions!.refreshToken;

		let parent = view.root.findAllByType("WorkerListRow" as never)
			.find((row) => row.props.session.id === "Parent")!;
		await act(async () => parent.props.onRename("Renamed parent"));
		parent = view.root.findAllByType("WorkerListRow" as never)
			.find((row) => row.props.session.id === "Parent")!;

		expect(parent.props.session.displayName).toBe("Renamed parent");
		expect(fixtures.archiveOptions!.refreshToken).toBe(refreshToken + 1);
	});

	it("serializes archive restore and opens the restored session", async () => {
		let finishRestore!: () => void;
		fixtures.app.restore.mockReturnValueOnce(new Promise<void>((resolve) => { finishRestore = resolve; }));
		const archived = worker("Archived", { status: "terminated", isTerminated: true });
		fixtures.archive.rows = [archived];
		fixtures.archive.total = 1;
		const view = render([worker("Live")], [], "open");

		act(() => view.root.findByProps({ accessibilityLabel: "Archive, 1 session" }).props.onPress());
		expect(fixtures.archiveOptions).toMatchObject({ active: true, exhaustive: false });
		expect(view.root.findByType("FlatList" as never).props.onEndReached).toBe(fixtures.archive.loadMore);
		let row = view.root.findByType("ArchivedWorkerRow" as never);
		act(() => row.props.onOpen(archived));
		expect(fixtures.push).toHaveBeenCalledWith({
			pathname: "/session/[id]",
			params: { id: "Archived", projectId: "project", hostId: "box", archived: "1" },
		});
		expect(fixtures.app.restore).not.toHaveBeenCalled();
		fixtures.push.mockClear();
		act(() => row.props.onRestore(archived));
		row = view.root.findByType("ArchivedWorkerRow" as never);

		expect(row.props.restoring).toBe(true);
		expect(row.props.restoreDisabled).toBe(true);
		act(() => row.props.onRestore(archived));
		expect(fixtures.app.restore).toHaveBeenCalledTimes(1);

		await act(async () => finishRestore());
		expect(fixtures.push).toHaveBeenCalledWith({
			pathname: "/session/[id]",
			params: { id: "Archived", projectId: "project", hostId: "box" },
		});
	});

	it("does not navigate when archive restore finishes after the page loses focus", async () => {
		let finishRestore!: () => void;
		fixtures.app.restore.mockReturnValueOnce(new Promise<void>((resolve) => { finishRestore = resolve; }));
		const archived = worker("Archived", { status: "terminated", isTerminated: true });
		fixtures.archive.rows = [archived];
		fixtures.archive.total = 1;
		const view = render([worker("Live")], [], "open");

		act(() => view.root.findByProps({ accessibilityLabel: "Archive, 1 session" }).props.onPress());
		act(() => view.root.findByType("ArchivedWorkerRow" as never).props.onRestore(archived));
		act(() => fixtures.blur());
		await act(async () => finishRestore());

		expect(fixtures.push).not.toHaveBeenCalled();
	});

	it("merges a tap made before stored disclosure preferences finish loading", async () => {
		let resolveStored!: (value: string | null) => void;
		fixtures.getItem.mockReturnValueOnce(new Promise((resolve) => { resolveStored = resolve; }));
		const view = render(Array.from({ length: 8 }, (_, index) => worker(`Worker ${index}`)));
		const projectRow = view.root.findByProps({ accessibilityLabel: "Project, 8 working" });

		act(() => projectRow.props.onPress());
		expect(fixtures.setItem).not.toHaveBeenCalled();
		await act(async () => resolveStored(JSON.stringify(Object.fromEntries(
			Array.from({ length: 2_000 }, (_, index) => [`old-${index}`, true]),
		))));

		const saved = JSON.parse(fixtures.setItem.mock.calls.at(-1)![1]);
		expect(Object.keys(saved)).toHaveLength(2_000);
		expect(saved["old-0"]).toBeUndefined();
		expect(Object.values(saved)).toContain(false);
	});

	it("passes replyAt before hostId to setWorkerRead and skips read without replyAt", async () => {
		fixtures.app.setWorkerRead.mockClear();
		const replyAt = "2026-12-19T12:00:00Z";
		const target = worker("Target", { replyAt });
		const noReply = worker("NoReply", { replyAt: undefined });
		const view = render([target, noReply]);
		const rows = view.root.findAllByType("WorkerListRow" as never);
		const targetRow = rows.find((row) => row.props.session.id === target.id)!;
		const noReplyRow = rows.find((row) => row.props.session.id === noReply.id)!;

		await act(async () => { await targetRow.props.onSetRead(true); });
		expect(fixtures.app.setWorkerRead).toHaveBeenCalledWith(target.id, true, replyAt, "box");

		await act(async () => { await targetRow.props.onSetRead(false); });
		expect(fixtures.app.setWorkerRead).toHaveBeenCalledWith(target.id, false, replyAt, "box");

		fixtures.app.setWorkerRead.mockClear();
		await act(async () => { await noReplyRow.props.onSetRead(true); });
		expect(fixtures.app.setWorkerRead).not.toHaveBeenCalled();
	});

	const twinHosts: MobileFleetHost[] = [{ hostId: "mac", name: "Mac", connection: "open" }];
	const twinProjects: HostedProject[] = [project, { ...project, hostId: "mac", hostName: "Mac" }];
	const twins = [
		worker("Lead"),
		worker("Task", { parentSessionId: "Lead", displayName: "Fix login", status: "needs_input", displayStatus: "Checks failed", branch: "fix/login", prs: [{ number: 214, url: "u", state: "open", ciStatus: "failing" }] }),
		{ ...worker("Lead"), hostId: "mac", hostName: "Mac" },
		{ ...worker("Task", { parentSessionId: "Lead", displayName: "Write docs" }), hostId: "mac", hostName: "Mac" },
	];
	const twinList = (over: Partial<ComponentProps<typeof FleetTreeList>> = {}) =>
		fleetList(twins, [], "open", twinHosts, [], { projects: twinProjects, ...over });
	function renderTwins(over: Partial<ComponentProps<typeof FleetTreeList>> = {}) {
		let view!: ReactTestRenderer;
		act(() => { view = create(twinList(over)); });
		mountedViews.push(view);
		return view;
	}

	it("keeps one team open at a time, apart for the same ID on two machines", () => {
		const view = renderTwins();
		expect(shownRows(view)).toEqual(["box/Lead", "mac/Lead"]);
		expect(workerRow(view, "Lead", "box")!.props).toMatchObject({ projectName: "Manager", counts: "1 needs you" });

		toggleTeam(view, "Lead", "box");
		expect(shownRows(view)).toEqual(["box/Lead", "box/Task", "mac/Lead"]);
		toggleTeam(view, "Lead", "mac");
		expect(workerRow(view, "Lead", "box")!.props.treeExpanded).toBe(false);
		expect(workerRow(view, "Lead", "mac")!.props.treeExpanded).toBe(true);
		expect(shownRows(view)).toEqual(["box/Lead", "mac/Lead", "mac/Task"]);
		expect(texts(view)).not.toContain("Back to results");
		expect(fixtures.push).not.toHaveBeenCalled();
	});

	it("keeps the managers above an open nested team", () => {
		const view = render([
			worker("Top"),
			worker("Middle", { parentSessionId: "Top" }),
			worker("Leaf", { parentSessionId: "Middle" }),
			worker("Other"),
			worker("Other task", { parentSessionId: "Other" }),
		]);
		toggleTeam(view, "Top");
		toggleTeam(view, "Middle");
		expect(shownRows(view)).toEqual(["box/Top", "box/Middle", "box/Leaf", "box/Other"]);
		toggleTeam(view, "Middle");
		expect(shownRows(view)).toEqual(["box/Top", "box/Middle", "box/Other"]);
		toggleTeam(view, "Other");
		expect(shownRows(view)).toEqual(["box/Top", "box/Other", "box/Other task"]);
	});

	it("opens the paths to search matches, counts only them, and puts the open team back", () => {
		const view = renderTwins();
		toggleTeam(view, "Lead", "mac");
		fixtures.setItem.mockClear();

		act(() => view.update(twinList({ query: "LOGIN #214" })));
		expect(shownRows(view)).toEqual(["box/Lead", "box/Task"]);
		expect(texts(view)).toContain("1 of 4 sessions");
		expect(workerRow(view, "Lead", "box")!.props).toMatchObject({ projectName: "Manager", counts: "1 needs you" });
		toggleTeam(view, "Lead", "box");
		expect(shownRows(view)).toEqual(["box/Lead"]);

		const list = view.root.findByType("FlatList" as never);
		expect(list.props.keyboardDismissMode).toBe("interactive");
		expect(list.props.keyboardShouldPersistTaps).toBe("handled");
		fixtures.platform = "android";
		act(() => view.update(twinList({ query: "LOGIN #214" })));
		expect(list.props.keyboardDismissMode).toBe("on-drag");
		expect(list.props.keyboardShouldPersistTaps).toBe("handled");

		act(() => view.update(twinList({ query: "nothing like it" })));
		expect(shownRows(view)).toEqual([]);
		expect(view.root.findAllByType("EmptyState" as never)).toHaveLength(1);

		act(() => view.update(twinList()));
		expect(shownRows(view)).toEqual(["box/Lead", "mac/Lead", "mac/Task"]);
		expect(fixtures.setItem).not.toHaveBeenCalled();
	});

	it("narrows by one state and counts idle sessions apart from working ones", () => {
		const view = render([
			worker("Lead"),
			worker("Asks", { parentSessionId: "Lead", status: "needs_input" }),
			worker("Rests", { parentSessionId: "Lead", status: "idle" }),
		]);
		expect(workerRow(view, "Lead")!.props).toMatchObject({ projectName: "Manager", counts: "1 needs you · 1 idle" });
		const chip = () => view.root.findByProps({ testID: "fleet-state-action" });
		act(() => chip().props.onPress());
		expect(chip().props.accessibilityState).toEqual({ selected: true });
		expect(shownRows(view)).toEqual(["box/Lead", "box/Asks"]);
		act(() => chip().props.onPress());
		expect(shownRows(view)).toEqual(["box/Lead"]);
	});

	it("moves crowded counts under a name instead of squeezing or cutting either", () => {
		const statuses = ["needs_input", "mergeable", "pr_open", "working", "idle"] as const;
		const view = render(
			statuses.map((status) => worker(status, { status, parentSessionId: "lead" })),
			[], "open", [], [orchestrator("lead")],
		);
		const flat = (style: unknown): Record<string, unknown> => Object.assign({}, ...[style].flat(3).filter(Boolean));
		const text = (value: string) => (node: ReactTestInstance) =>
			(node.type as unknown) === "Text" && [node.props.children].flat().join("") === value;

		for (const name of ["Project", "Build box", "Storefront lead"]) {
			const row = view.root.findAll((node) => (node.type as unknown) === "Pressable"
				&& String(node.props.accessibilityLabel).startsWith(`${name}, `))[0]!;
			// The row's label ends with the same counts, so nothing the row says is reworded on screen.
			const counts = row.find((node) => (node.type as unknown) === "Text"
				&& String(node.props.children).split("· ").length === statuses.length);
			expect(String(row.props.accessibilityLabel).endsWith(counts.props.children.replaceAll("\u00a0", " "))).toBe(true);
			expect(counts.props.numberOfLines).toBeUndefined();

			const line = counts.parent!.parent!;
			expect(flat(line.props.style)).toMatchObject({ flexDirection: "row", flexWrap: "wrap", flex: 1 });
			// A name that starts from zero width never wraps the line: the counts would take it all.
			let block = line.find(text(name));
			while (block.parent !== line && block.parent?.parent !== line) block = block.parent!;
			expect(flat(block.props.style).flex).toBeUndefined();
			expect(flat(block.props.style).flexBasis).toBeUndefined();
		}
	});

	it("does not say nothing needs you while a machine cannot be read", () => {
		const list = (status: DashboardSession["status"], mac: MobileFleetHost["connection"], studio: MobileFleetHost["connection"], query = "") =>
			fleetList([worker("Asks", { status })], [], "open", [
				{ hostId: "mac", name: "Mac", connection: mac },
				{ hostId: "studio", name: "", connection: studio },
			], [], { query });
		let view!: ReactTestRenderer;
		act(() => { view = create(list("needs_input", "closed", "connecting")); });
		mountedViews.push(view);
		const empty = () => view.root.findAllByType("EmptyState" as never).map(({ props }) => [props.title, props.message]);
		act(() => view.root.findByProps({ testID: "fleet-state-action" }).props.onPress());
		expect(shownRows(view)).toEqual(["box/Asks"]);
		expect(empty()).toEqual([]);

		act(() => view.update(list("working", "closed", "connecting")));
		expect(empty()).toEqual([["No sessions here", "Mac · Offline\nstudio · Connecting…"]]);
		act(() => view.update(list("working", "closed", "connecting", "nothing like it")));
		expect(empty()).toEqual([["No matches", "Try a different name, session ID, branch or pull request."]]);
		act(() => view.update(list("working", "open", "connecting")));
		expect(empty()).toEqual([["No sessions here", "studio · Connecting…"]]);
		act(() => view.update(list("working", "open", "open")));
		expect(empty()).toEqual([["Nothing needs you", "1 session is working. You can leave Fleet open or check progress."]]);

		act(() => view.update(list("working", "closed", "open")));
		expect(empty()).toEqual([["No sessions here", "Mac · Offline"]]);
		act(() => view.root.findByType("EmptyState" as never).props.action.props.onPress());
		expect(empty()).toEqual([]);
		expect(shownRows(view)).toEqual(["box/Asks"]);
	});

	it.each([
		[0, "0 sessions are working."],
		[1, "1 session is working."],
		[5, "5 sessions are working."],
	])("says how much work goes on when nothing needs you, with %i working", (count, sentence) => {
		const list = (asks: DashboardSession["status"], mac: MobileFleetHost["connection"]) => fleetList([
			worker("Asks", { status: asks }),
			...Array.from({ length: count }, (_, index) => worker(`Busy ${index}`)),
		], [], "open", [{ hostId: "mac", name: "Mac", connection: mac }]);
		let view!: ReactTestRenderer;
		act(() => { view = create(list("needs_input", "open")); });
		mountedViews.push(view);
		act(() => view.root.findByProps({ testID: "fleet-state-action" }).props.onPress());
		const empty = () => view.root.findAllByType("EmptyState" as never).map(({ props }) => [props.title, props.message]);

		act(() => view.update(list("idle", "open")));
		expect(empty()).toEqual([["Nothing needs you", `${sentence} You can leave Fleet open or check progress.`]]);
		act(() => view.update(list("idle", "closed")));
		expect(empty()).toEqual([["No sessions here", "Mac · Offline"]]);
	});

	it("keeps the plain sentence for another state that has emptied", () => {
		const list = (status: DashboardSession["status"]) => fleetList([worker("Task", { status })], [], "open");
		let view!: ReactTestRenderer;
		act(() => { view = create(list("mergeable")); });
		mountedViews.push(view);
		act(() => view.root.findByProps({ testID: "fleet-state-merge" }).props.onPress());
		act(() => view.update(list("working")));
		const { title, message } = view.root.findByType("EmptyState" as never).props;
		expect([title, message]).toEqual(["No sessions here", "This filter has no current matches."]);
	});

	it("does not say nothing needs you from rows that may be out of date", () => {
		const list = (freshness: MobileFleetHost["freshness"], phoneOffline = false, status: DashboardSession["status"] = "working") =>
			fleetList([worker("Asks", { status })], [], "open", [
				{ hostId: "mac", name: "Mac", connection: "open", freshness },
			], [], { phoneOffline });
		let view!: ReactTestRenderer;
		act(() => { view = create(list("lagging", false, "needs_input")); });
		mountedViews.push(view);
		const empty = () => view.root.findAllByType("EmptyState" as never).map(({ props }) => [props.title, props.message]);
		act(() => view.root.findByProps({ testID: "fleet-state-action" }).props.onPress());
		act(() => view.update(list("lagging")));
		expect(empty()).toEqual([["No sessions here", "Reconnecting to Mac…"]]);
		act(() => view.update(list("unreachable")));
		expect(empty()).toEqual([["No sessions here", "Can't reach Mac"]]);
		act(() => view.update(list("live", true)));
		expect(empty()).toEqual([["No sessions here", "You're offline"]]);
		act(() => view.update(list("live")));
		expect(empty()).toEqual([["Nothing needs you", "1 session is working. You can leave Fleet open or check progress."]]);
	});

	it("shows a second live orchestrator of one project, and counts it when it needs you", () => {
		const view = render([], [], "open", [], [
			orchestrator("first", { otherLive: [orchestrator("second", { status: "needs_input" })] }),
		]);
		act(() => view.root.findByProps({ testID: "fleet-state-action" }).props.onPress());
		expect(view.root.findAllByType("EmptyState" as never)).toHaveLength(0);
		expect(texts(view)).toContain("Storefront lead");
	});

	it("shows one session's details over the list and returns to the same row and search", () => {
		const inspecting = vi.fn();
		const view = renderTwins({ query: "task", onInspectingChange: inspecting });
		const list = view.root.findByType("FlatList" as never);
		const before = shownRows(view);

		act(() => workerRow(view, "Task", "box")!.props.onInspect());
		expect(fixtures.push).not.toHaveBeenCalled();
		expect(fixtures.dismissKeyboard).toHaveBeenCalled();
		expect(inspecting).toHaveBeenLastCalledWith(true);
		const details = view.root.findByProps({ testID: "fleet-session-details" });
		const said = details.findAllByType("Text" as never).map((node) => [node.props.children].flat().join("")).join("\n");
		for (const fact of ["Fix login", "Task", "Checks failed", "Build box", "Lead", "fix/login", "#214"]) expect(said).toContain(fact);
		expect(said).not.toContain("Write docs");
		expect(details.props.accessibilityViewIsModal).toBe(true);
		expect(list.props.accessibilityElementsHidden).toBe(true);
		expect(list.props.importantForAccessibility).toBe("no-hide-descendants");
		expect(list.props.scrollsToTop).toBe(false);

		act(() => details.findByProps({ title: "Reply" }).props.onPress());
		expect(fixtures.push).toHaveBeenCalledTimes(1);
		expect(fixtures.push).toHaveBeenCalledWith({
			pathname: "/session/[id]",
			params: { id: "Task", projectId: "project", hostId: "box" },
		});

		let handled = false;
		act(() => { handled = fixtures.back.at(-1)!(); });
		expect(handled).toBe(true);
		expect(fixtures.back).toHaveLength(0);
		expect(view.root.findAllByProps({ testID: "fleet-session-details" })).toHaveLength(0);
		expect(view.root.findByType("FlatList" as never)).toBe(list);
		expect(list.props.accessibilityElementsHidden).toBe(false);
		expect(list.props.scrollsToTop).toBe(true);
		expect(shownRows(view)).toEqual(before);
		expect(inspecting).toHaveBeenLastCalledWith(false);

		act(() => workerRow(view, "Task", "mac")!.props.onInspect());
		expect(texts(view)).toContain("Write docs");
		act(() => view.root.findByProps({ accessibilityLabel: "Back to results" }).props.onPress());
		expect(shownRows(view)).toEqual(before);
	});

	it("finds and inspects sessions by the project heading shown on their machine", async () => {
		const billing = (hostId: string, hostName: string, displayName: string): HostedSession =>
			({ ...worker("ao-41", { projectId: "billing-service", displayName }), hostId, hostName });
		const sessions = [
			billing("box", "Build box", "Fix checkout"),
			billing("mac", "Mac", "Write docs"),
			worker("ao-42", { projectId: "", displayName: "Update notes" }),
		];
		const projects: HostedProject[] = [{ id: "billing-service", name: "Invoices", hostId: "mac", hostName: "Mac" }];
		const list = (query: string) => fleetList(sessions, [], "open", twinHosts, [], { projects, query });
		let view!: ReactTestRenderer;
		await act(async () => { view = create(list("")); });
		mountedViews.push(view);

		for (const [heading, id, hostId, machine] of [
			["billing-service", "ao-41", "box", "Build box"],
			["Invoices", "ao-41", "mac", "Mac"],
			["Standalone", "ao-42", "box", "Build box"],
		] as const) {
			act(() => view.update(list("")));
			expect(texts(view)).toContain(heading);
			act(() => view.update(list(heading)));
			expect(shownRows(view), heading).toEqual([`${hostId}/${id}`]);

			act(() => workerRow(view, id, hostId)!.props.onInspect());
			expect(texts(view)).toContain(`${heading} · ${machine}`);
			act(() => view.root.findByProps({ accessibilityLabel: "Back to results" }).props.onPress());
			expect(shownRows(view)).toEqual([`${hostId}/${id}`]);
		}
	});

	it("takes Back before an open search, also after returning from the chat", () => {
		const endSearch = vi.fn(() => true);
		function SearchedFleet() {
			useFocusEffect(useCallback(() => {
				const subscription = BackHandler.addEventListener("hardwareBackPress", endSearch);
				return () => subscription.remove();
			}, []));
			return twinList({ query: "task" });
		}
		let view!: ReactTestRenderer;
		act(() => { view = create(<SearchedFleet />); });
		mountedViews.push(view);
		act(() => workerRow(view, "Task", "mac")!.props.onInspect());
		act(() => fixtures.blur());
		expect(fixtures.back).toHaveLength(0);
		act(() => fixtures.focus());
		act(() => { fixtures.back.at(-1)!(); });
		expect(endSearch).not.toHaveBeenCalled();
		expect(view.root.findAllByProps({ testID: "fleet-session-details" })).toHaveLength(0);
		expect(workerRow(view, "Task", "mac")).toBeDefined();
		act(() => { fixtures.back.at(-1)!(); });
		expect(endSearch).toHaveBeenCalledTimes(1);
	});

	it("inspects an orchestrator without opening it, and opens a shared session in its organization", () => {
		const view = render([
			worker("Shared", { cloudShare: { orgId: "org-2", role: "viewer" } }),
		], [], "open", [], [orchestrator("orch")]);
		const row = view.root.findAllByType("Pressable" as never)
			.find((node) => String(node.props.accessibilityLabel).startsWith("Storefront lead, "))!;
		act(() => row.props.onPress());
		expect(fixtures.push).not.toHaveBeenCalled();
		act(() => view.root.findByType("Button" as never).props.onPress());
		expect(fixtures.push).toHaveBeenLastCalledWith({
			pathname: "/session/[id]",
			params: { id: "orch", projectId: "project", hostId: "box" },
		});
		act(() => view.root.findByProps({ accessibilityLabel: "Back to results" }).props.onPress());

		act(() => workerRow(view, "Shared")!.props.onInspect());
		act(() => view.root.findByType("Button" as never).props.onPress());
		expect(fixtures.push).toHaveBeenLastCalledWith({
			pathname: "/session/[id]",
			params: { id: "Shared", projectId: "project", hostId: "box", orgId: "org-2" },
		});
	});

	it("shows a worker's goal between its manager and its work, on its own machine's details only", () => {
		const goal = "Ship the login fix before Friday";
		const view = render([
			worker("Lead"),
			worker("Task", { parentSessionId: "Lead", branch: "fix/login", goal }),
			{ ...worker("Lead"), hostId: "mac", hostName: "Mac" },
			{ ...worker("Task", { parentSessionId: "Lead" }), hostId: "mac", hostName: "Mac" },
		], [], "open", twinHosts, [orchestrator("orch")]);
		const inspected = (open: () => void) => {
			act(open);
			const lines = view.root.findByProps({ testID: "fleet-session-details" })
				.findAllByType("Text" as never).map((node) => [node.props.children].flat().join(""));
			act(() => view.root.findByProps({ accessibilityLabel: "Back to results" }).props.onPress());
			return lines;
		};
		toggleTeam(view, "Lead", "box");
		const withGoal = inspected(() => workerRow(view, "Task", "box")!.props.onInspect());
		const at = withGoal.findIndex((line) => line.includes(goal));
		expect(at).toBeGreaterThan(withGoal.findIndex((line) => line.startsWith("Reports to")));
		expect(at).toBeLessThan(withGoal.indexOf("fix/login"));

		toggleTeam(view, "Lead", "mac");
		expect(inspected(() => workerRow(view, "Task", "mac")!.props.onInspect()).join("\n")).not.toContain("Goal");
		const lead = view.root.findAllByType("Pressable" as never)
			.find((node) => String(node.props.accessibilityLabel).startsWith("Storefront lead, "))!;
		expect(inspected(() => lead.props.onPress()).join("\n")).not.toContain("Goal");
	});

	const teamSessions = [
		worker("Release", { parentSessionId: "orch" }),
		worker("Tax", { parentSessionId: "Release", status: "needs_input" }),
		worker("Retries", { parentSessionId: "Release" }),
		worker("Reporting", { parentSessionId: "orch" }),
		worker("Refunds", { parentSessionId: "Reporting", status: "needs_input" }),
		worker("Alone", { parentSessionId: "orch" }),
	];
	const teamList = (over: Partial<ComponentProps<typeof FleetTreeList>> = {}, sessions = teamSessions) =>
		fleetList(sessions, [], "open", [], [orchestrator("orch")], over);
	function renderTeams(over: Partial<ComponentProps<typeof FleetTreeList>> = {}, sessions = teamSessions) {
		let view!: ReactTestRenderer;
		act(() => { view = create(teamList(over, sessions)); });
		mountedViews.push(view);
		return view;
	}
	const press = (view: ReactTestRenderer, accessibilityLabel: string) =>
		act(() => view.root.findByProps({ accessibilityLabel }).props.onPress({ stopPropagation() {} }));
	const button = (view: ReactTestRenderer, title: string) =>
		view.root.findAllByType("Button" as never).find((node) => node.props.title === title);
	const list = (view: ReactTestRenderer) => view.root.findAll((node) => (node.type as unknown) === "FlatList")[0]!;
	const rowIndex = (view: ReactTestRenderer, id: string) => {
		const index = list(view).props.data.findIndex((row: { key: string }) => row.key.endsWith(`"${id}"]`));
		expect(index).toBeGreaterThanOrEqual(0);
		return index;
	};
	const HEADER = 200;
	const ROW = 60;
	/** Lays the list out in a page of `height`: a header, then rows, under bars that cover its top and bottom. */
	const layOut = (view: ReactTestRenderer, { height, top = 0, bottom = 0 }: { height: number; top?: number; bottom?: number }) => act(() => {
		const content = HEADER + list(view).props.data.length * ROW;
		view.root.findByType("SafeAreaListener" as never).props.onChange({ insets: { top, bottom }, frame: { height } });
		list(view).props.onContentSizeChange(400, content);
		const cells = view.root.findAll((node) => (node.type as unknown) === "View" && node.props.cellKey);
		expect(cells).toHaveLength(list(view).props.data.length);
		cells.forEach((cell, index) => cell.props.onLayout({ nativeEvent: { layout: { y: HEADER + index * ROW, height: ROW } } }));
	});
	const offsets = () => fixtures.scrollToOffset.mock.calls.map(([{ offset }]) => offset);
	const inspectRow = (view: ReactTestRenderer, id: string) => act(() => workerRow(view, id)!.props.onInspect());
	const shownTitle = (view: ReactTestRenderer) => view.root.findByProps({ testID: "fleet-session-details" })
		.findAll((node) => (node.type as unknown) === "Text" && node.props.accessibilityRole === "header")[0]!.props.children;

	it("steps through every listed session in the list's order, closed teams included, and stops at the ends", () => {
		const view = renderTeams();
		const lead = view.root.findAllByType("Pressable" as never)
			.find((node) => String(node.props.accessibilityLabel).startsWith("Storefront lead, "))!;
		act(() => lead.props.onPress());
		const seen = [shownTitle(view)];
		expect(texts(view)).toContain("1 of 7");
		expect(view.root.findByProps({ accessibilityLabel: "Previous result" }).props.disabled).toBe(true);
		for (let step = 0; step < 6; step += 1) {
			press(view, "Next result");
			seen.push(shownTitle(view));
		}
		expect(texts(view)).toContain("7 of 7");
		expect(view.root.findByProps({ accessibilityLabel: "Next result" }).props.disabled).toBe(true);
		expect(seen[0]).toBe("Storefront lead");
		expect([...seen].sort()).toEqual(["Alone", "Refunds", "Release", "Reporting", "Retries", "Storefront lead", "Tax"]);
		expect(seen.indexOf("Tax")).toBeGreaterThan(seen.indexOf("Release"));
		expect(fixtures.announce).toHaveBeenLastCalledWith(`${seen.at(-1)}, 7 of 7`);

		press(view, "Previous result");
		expect(shownTitle(view)).toBe(seen.at(-2));
	});

	it("steps only through what the filter and search list, without the managers that lead there", () => {
		const view = renderTeams();
		act(() => view.root.findByProps({ testID: "fleet-state-action" }).props.onPress());
		inspectRow(view, "Tax");
		expect(texts(view)).toContain("1 of 2");
		press(view, "Next result");
		expect(shownTitle(view)).toBe("Refunds");

		act(() => view.update(teamList({}, teamSessions.map((session) => session.id === "Refunds" ? { ...session, status: "working" } : session))));
		expect(shownTitle(view)).toBe("Refunds");
		expect(view.root.findAllByProps({ accessibilityLabel: "Next result" })).toHaveLength(0);
	});

	it("shows the session stepped to in the list on the way back, by opening its team", () => {
		const view = renderTeams();
		expect(workerRow(view, "Tax")).toBeUndefined();
		inspectRow(view, "Release");
		press(view, "Next result");
		const stepped = shownTitle(view);
		act(() => { fixtures.back.at(-1)!(); });
		expect(workerRow(view, String(stepped))).toBeDefined();
	});

	it("opens a folded project on the way to the session stepped to, without saving that", () => {
		const second: HostedProject = { ...project, id: "second", name: "Second" };
		const view = render([]);
		act(() => view.update(fleetList([
			worker("First"),
			...Array.from({ length: 8 }, (_, index) => worker(`Later ${index}`, { projectId: "second" })),
		], [], "open", [], [], { projects: [project, second] })));
		expect(shownRows(view)).toEqual(["box/First"]);
		fixtures.setItem.mockClear();
		inspectRow(view, "First");
		press(view, "Next result");
		const stepped = String(shownTitle(view));
		press(view, "Back to results");
		expect(workerRow(view, stepped)).toBeDefined();
		expect(fixtures.setItem).not.toHaveBeenCalled();

		press(view, "Second, 8 working");
		expect(shownRows(view)).toEqual(["box/First"]);
	});

	it("opens a folded lead, and a team folded under a filter, for the session stepped to", () => {
		const view = renderTeams();
		const lead = () => view.root.findAllByType("Pressable" as never)
			.find((node) => String(node.props.accessibilityLabel).startsWith("Storefront lead, "))!;
		press(view, "Collapse Storefront lead");
		expect(shownRows(view)).toEqual([]);
		act(() => lead().props.onPress());
		press(view, "Next result");
		const stepped = String(shownTitle(view));
		press(view, "Back to results");
		expect(workerRow(view, stepped)).toBeDefined();

		act(() => view.root.findByProps({ testID: "fleet-state-action" }).props.onPress());
		toggleTeam(view, "Reporting");
		expect(workerRow(view, "Refunds")).toBeUndefined();
		inspectRow(view, "Tax");
		press(view, "Next result");
		press(view, "Back to results");
		expect(workerRow(view, "Refunds")).toBeDefined();
		toggleTeam(view, "Reporting");
		expect(workerRow(view, "Refunds")).toBeUndefined();
	});

	it("focuses one team from a member's details, and goes back to all teams", () => {
		fixtures.archive.total = 2;
		const view = renderTeams();
		toggleTeam(view, "Release");
		inspectRow(view, "Tax");
		act(() => button(view, "Focus team")!.props.onPress());

		expect(view.root.findAllByProps({ testID: "fleet-session-details" })).toHaveLength(0);
		expect(shownRows(view).sort()).toEqual(["box/Release", "box/Retries", "box/Tax"]);
		expect(texts(view)).toContain("All 3");
		expect(texts(view)).toContain("Needs you 1");
		expect(texts(view)).not.toContain("Archive");
		inspectRow(view, "Retries");
		expect(button(view, "Focus team")).toBeUndefined();
		expect(texts(view)).toContain("3 of 3");
		act(() => { fixtures.back.at(-1)!(); });

		press(view, "All teams");
		expect(shownRows(view)).toContain("box/Reporting");
		expect(texts(view)).toContain("All 7");
		expect(view.root.findAllByProps({ accessibilityLabel: "All teams" })).toHaveLength(0);
	});

	it.each([
		["Focus team", (view: ReactTestRenderer) => act(() => button(view, "Focus team")!.props.onPress())],
		["Back to results", (view: ReactTestRenderer) => press(view, "Back to results")],
	])("takes the second tap of a double tap on %s, so that it opens nothing in the list", (_name, leaveDetails) => {
		vi.useFakeTimers();
		const view = renderTeams();
		const covers = () => view.root.findAll((node) => (node.type as unknown) === "View" && node.props.testID === "fleet-tap-cover");
		inspectRow(view, "Release");
		expect(covers()).toHaveLength(0);
		leaveDetails(view);
		expect(covers()).toHaveLength(1);
		expect(covers()[0]!.props.onStartShouldSetResponder()).toBe(true);
		act(() => { vi.advanceTimersByTime(350); });
		expect(covers()).toHaveLength(1);
		act(() => { vi.advanceTimersByTime(150); });
		expect(covers()).toHaveLength(0);
	});

	it.each([
		["ios", ["top"], 0],
		["android", [], 24],
	])("keeps the way back, the count and the steps above what scrolls, below the bars: %s", (platform, edges, paddingTop) => {
		fixtures.platform = platform;
		const view = renderTeams({ overlayTopInset: 24, contentBottomInset: 83 });
		inspectRow(view, "Release");
		const details = view.root.findByProps({ testID: "fleet-session-details" });
		// Its own provider: the app's outer one measures the window, without this screen's navigation bar.
		expect(details.type).toBe("SafeAreaProvider");
		const row = details.findByProps({ testID: "fleet-details-bar" });
		expect(row.type).toBe("SafeAreaView");
		expect(row.props.edges).toEqual(edges);
		expect(Object.assign({}, ...row.props.style).paddingTop).toBe(paddingTop);
		const page = details.findByType("ScrollView" as never);
		expect(page.props.contentContainerStyle).toEqual({ paddingBottom: 83 });
		for (const accessibilityLabel of ["Back to results", "Previous result", "Next result"]) {
			expect(details.findAllByProps({ accessibilityLabel }).length).toBeGreaterThan(0);
			expect(page.findAllByProps({ accessibilityLabel })).toHaveLength(0);
		}
		const count = (node: typeof page) => node.findAllByType("Text" as never).filter((text) => / of \d+$/.test(String(text.props.children)));
		expect(count(details)).toHaveLength(1);
		expect(count(page)).toHaveLength(0);
		expect(page.findAllByProps({ testID: "fleet-session-path" }).length).toBeGreaterThan(0);
	});

	it("limits how large the text of the details' top row gets, and draws a line under that row", () => {
		const view = renderTeams();
		inspectRow(view, "Release");
		const row = view.root.findByProps({ testID: "fleet-details-bar" });
		expect(row.findAllByType("Text" as never).map(({ props }) => [props.children, props.maxFontSizeMultiplier]))
			.toEqual([["Back to results", 1.3], [expect.stringMatching(/^\d+ of \d+$/), 1.3]]);
		expect(Object.assign({}, ...row.props.style)).toMatchObject({ borderBottomWidth: 0.5, borderBottomColor: "#borderDefault" });
	});

	it("keeps the filter with a focused team, and says when nothing there needs you", () => {
		const view = renderTeams();
		act(() => view.root.findByProps({ testID: "fleet-state-action" }).props.onPress());
		inspectRow(view, "Tax");
		act(() => button(view, "Focus team")!.props.onPress());
		expect(shownRows(view).sort()).toEqual(["box/Release", "box/Tax"]);

		const answered = teamSessions.map((session) => session.id === "Tax" ? { ...session, status: "working" as const } : session);
		act(() => view.update(teamList({}, answered)));
		const empty = view.root.findByType("EmptyState" as never).props;
		expect([empty.title, empty.message]).toEqual([
			"Nothing needs you in this team", "3 sessions are working. You can leave Fleet open or check progress.",
		]);
		act(() => empty.action.props.onPress());
		expect(shownRows(view).sort()).toEqual(["box/Release", "box/Retries", "box/Tax"]);
	});

	it.each([
		["iOS, under a clear bar", "ios", 116, -116],
		["iOS, below a solid bar", "ios", 0, 0],
		["Android", "android", 24, 0],
	])("shows the list from its top after focusing a team and after going back to all teams: %s", (_name, platform, top, offset) => {
		fixtures.platform = platform;
		const view = renderTeams({ contentInsetAdjustmentBehavior: "automatic" });
		layOut(view, { height: 400, top, bottom: 83 });
		inspectRow(view, "Release");
		press(view, "Next result");
		act(() => button(view, "Focus team")!.props.onPress());
		expect(fixtures.scrollToOffset.mock.calls).toEqual([[{ offset, animated: false }]]);
		press(view, "All teams");
		expect(offsets()).toEqual([offset, offset]);
	});

	it("scrolls the session stepped to a third down the page on the way back, and nowhere without a step", () => {
		const view = renderTeams();
		inspectRow(view, "Release");
		press(view, "Back to results");
		expect(offsets()).toEqual([]);

		for (const back of [() => press(view, "Back to results"), () => act(() => { fixtures.back.at(-1)!(); })]) {
			fixtures.scrollToOffset.mockClear();
			inspectRow(view, "Release");
			press(view, "Next result");
			const stepped = String(shownTitle(view));
			layOut(view, { height: 240 });
			expect(offsets()).toEqual([]);
			back();
			expect(offsets()).toEqual([HEADER + rowIndex(view, stepped) * ROW - (240 - ROW) / 3]);
		}

		fixtures.scrollToOffset.mockClear();
		inspectRow(view, "Release");
		press(view, "Back to results");
		expect(offsets()).toEqual([]);
	});

	it("stops at the list's own ends on the way back: the last row clears the tab bar, and a list that fits stays put", () => {
		const view = renderTeams({ contentInsetAdjustmentBehavior: "automatic" });
		const stepToLast = () => {
			inspectRow(view, "Release");
			while (!view.root.findByProps({ accessibilityLabel: "Next result" }).props.disabled) press(view, "Next result");
		};
		stepToLast();
		const content = HEADER + list(view).props.data.length * ROW;
		layOut(view, { height: 400, top: 116, bottom: 83 });
		press(view, "Back to results");
		expect(offsets()).toEqual([content + 83 - 400]);

		fixtures.scrollToOffset.mockClear();
		stepToLast();
		layOut(view, { height: content + 300, top: 116, bottom: 83 });
		// Grown to the page, the content would reach past the bars and scroll.
		expect(list(view).props.contentContainerStyle.flexGrow).toBe(0);
		press(view, "Back to results");
		expect(offsets()).toEqual([-116]);
	});

	it("goes near a row that isn't drawn, then to its place, and gives up on a row or a list that is gone", () => {
		vi.useFakeTimers();
		const view = renderTeams();
		const wait = () => act(() => { vi.advanceTimersByTime(120); });
		const later = () => act(() => { vi.advanceTimersByTime(10_000); });
		const without = (id: string) => act(() => view.update(teamList({}, teamSessions.filter((session) => session.id !== id))));
		const stepAndBack = () => {
			fixtures.scrollToOffset.mockClear();
			inspectRow(view, "Release");
			press(view, "Next result");
			const stepped = String(shownTitle(view));
			press(view, "Back to results");
			return stepped;
		};
		const stepped = stepAndBack();
		layOut(view, { height: 240 });
		wait();
		// Off the list and back, the row is drawn anew: its old place no longer counts.
		without(stepped);
		act(() => view.update(teamList({})));
		stepAndBack();
		const place = HEADER + rowIndex(view, stepped) * ROW - (240 - ROW) / 3;
		expect(offsets()).toHaveLength(1);
		expect(Math.abs(offsets()[0]! - place)).toBeLessThan(HEADER);
		expect(offsets()[0]).not.toBe(place);
		layOut(view, { height: 240 });
		wait();
		later();
		expect(offsets().slice(1)).toEqual([place]);
		expect(vi.getTimerCount()).toBe(0);

		without(stepped);
		act(() => view.update(teamList({})));
		stepAndBack();
		without(stepped);
		later();
		expect(offsets()).toHaveLength(1);
		expect(vi.getTimerCount()).toBe(0);

		act(() => view.update(teamList({})));
		stepAndBack();
		act(() => view.unmount());
		mountedViews = [];
		wait();
		expect(offsets()).toHaveLength(1);
		expect(vi.getTimerCount()).toBe(0);
	});

	it("stops looking for a row that is never drawn, at once when the person moves on", () => {
		vi.useFakeTimers();
		const view = renderTeams();
		const lookFor = () => {
			fixtures.scrollToOffset.mockClear();
			inspectRow(view, "Release");
			press(view, "Next result");
			press(view, "Back to results");
			act(() => { vi.advanceTimersByTime(120); });
			expect(offsets()).toHaveLength(2);
		};
		lookFor();
		act(() => { vi.advanceTimersByTime(10_000); });
		expect(offsets()).toHaveLength(5);

		for (const moveOn of [
			() => inspectRow(view, "Release"),
			() => act(() => list(view).props.onTouchStart()),
			() => { inspectRow(view, "Release"); act(() => button(view, "Focus team")!.props.onPress()); },
			() => press(view, "All teams"),
		]) {
			lookFor();
			moveOn();
			const scrolled = offsets().length;
			act(() => { vi.advanceTimersByTime(10_000); });
			expect(offsets()).toHaveLength(scrolled);
			if (view.root.findAllByProps({ testID: "fleet-session-details" }).length) press(view, "Back to results");
		}
	});

	it("offers no team to focus for a lead or a worker without a manager, and drops a team that is gone", () => {
		const view = renderTeams();
		inspectRow(view, "Alone");
		expect(button(view, "Focus team")).toBeUndefined();
		act(() => { fixtures.back.at(-1)!(); });
		inspectRow(view, "Reporting");
		act(() => button(view, "Focus team")!.props.onPress());
		act(() => view.update(teamList({}, teamSessions.filter(({ id }) => id !== "Reporting" && id !== "Refunds"))));
		expect(view.root.findAllByProps({ accessibilityLabel: "All teams" })).toHaveLength(0);
		expect(shownRows(view)).toContain("box/Release");
	});

	it("draws the path from the computer to the session, and names a parent it cannot reach", () => {
		const path = (view: ReactTestRenderer) => view.root.findByProps({ testID: "fleet-session-path" })
			.findAllByType("Text" as never).map((node) => node.props.children);
		const view = renderTeams();
		toggleTeam(view, "Release");
		inspectRow(view, "Tax");
		expect(path(view)).toEqual(["Build box", "Project", "Storefront lead", "Release", "Tax"]);
		expect(texts(view)).toEqual(expect.arrayContaining(["Reports to Release", "Project · Build box"]));

		const orphan = render([worker("Lost", { parentSessionId: "gone", displayName: "Lost work" })], [], "open");
		inspectRow(orphan, "Lost");
		expect(path(orphan)).toEqual(["Build box", "Project", "Parent unavailable", "Lost"]);
	});

	it("outlines only the path's last step in blue, on a dotted band that takes no touches and is not read out", () => {
		const view = renderTeams();
		toggleTeam(view, "Release");
		inspectRow(view, "Tax");
		const path = view.root.findByProps({ testID: "fleet-session-path" });
		const card = (text: string) => path.findAllByType("Text" as never).find((node) => node.props.children === text)!
			.parent!.parent!.props.style.flat().reduce((style: object, part: object | false) => ({ ...style, ...part }), {});
		const cards = ["Build box", "Project", "Storefront lead", "Release", "Tax"].map(card);
		expect(cards.map(({ borderColor, borderWidth }) => [borderColor, borderWidth]))
			.toEqual([["#borderDefault", 0.5], ["#borderDefault", 0.5], ["#borderDefault", 0.5], ["#borderDefault", 0.5], ["#highlight", 1]]);
		// The wider edge comes off the padding, so the step keeps its size.
		const inset = ({ borderWidth, paddingHorizontal, paddingVertical }: Record<string, number>) => [borderWidth! + paddingHorizontal!, borderWidth! + paddingVertical!];
		expect(inset(cards[4])).toEqual(inset(cards[0]));

		const ground = path.findByProps({ testID: "fleet-path-ground" });
		// A size in percent does not follow a path that grows, so its new rows had no dots.
		expect(ground.findByType("Rect" as never).props).toMatchObject({ width: expect.any(Number), height: expect.any(Number) });
		expect(ground.props).toMatchObject({ accessibilityElementsHidden: true, importantForAccessibility: "no-hide-descendants", pointerEvents: "none" });
		expect(ground.findAllByType("Text" as never)).toEqual([]);
	});

	it("draws a screen for the computer in the path and a team tree on Focus team", () => {
		const view = renderTeams();
		inspectRow(view, "Release");
		const [first] = view.root.findByProps({ testID: "fleet-session-path" }).findAllByType("Feather" as never);
		expect(first!.props.name).toBe("monitor");
		expect(button(view, "Focus team")!.props.icon).toBe("network");
	});

	const past = (id: string, over: Partial<DashboardSession> = {}) => worker(id, { status: "terminated", isTerminated: true, ...over });
	const answerWith = (...found: HostedSession[]) => fixtures.getSession.mockImplementation(async (_config, id: string) => {
		const session = found.find((item) => item.id === id);
		if (!session) throw new ApiError(404, "Not Found");
		return session;
	});
	/** The ID of every session row the list draws, indented by how deep it is. */
	const outline = (view: ReactTestRenderer) => list(view).props.data
		.filter((row: { kind: string }) => row.kind === "session")
		.map(({ depth, node }: { depth: number; node: { session: { id: string } } }) => `${"  ".repeat(depth - 2)}${node.session.id}`);
	const detailLines = (view: ReactTestRenderer) => texts(view).filter((line) => /^(Reports to|Reports go to|Spawned by|Parent unavailable|No recorded parent)/.test(line));
	const lookUps = () => fixtures.getSession.mock.calls.map(([, id]) => id);
	async function renderTeam(sessions: HostedSession[], orchestrators: HostedOrchestrator[]) {
		const view = render(sessions, [], "open", [], orchestrators);
		// One look-up at a time for each machine.
		for (let round = 0; round < 6; round++) await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		return view;
	}

	/** As a normal start leaves an orchestrator: its rows are titled by the ID. */
	const UNNAMED = { title: undefined };

	it("draws a replaced orchestrator's workers under the current one, and says who started them", async () => {
		answerWith(past("lead-1", { kind: "orchestrator" }));
		const view = await renderTeam([
			worker("Release", { parentSessionId: "lead-1" }),
			worker("Tax", { parentSessionId: "Release", status: "needs_input" }),
			worker("New", { parentSessionId: "lead-2" }),
		], [orchestrator("lead-2", UNNAMED)]);
		toggleTeam(view, "Release");
		expect(outline(view)).toEqual(["lead-2", "  Release", "    Tax", "  New"]);
		expect(texts(view)).not.toContain("Parent unavailable");

		inspectRow(view, "Release");
		expect(detailLines(view)).toEqual(["Reports to Orchestrator · lead-2", "Spawned by Orchestrator · lead-1 · Archived"]);
		expect(view.root.findByProps({ testID: "fleet-session-path" }).findAllByType("Text" as never).map((node) => node.props.children))
			.toEqual(["Build box", "Project", "lead-2", "Release"]);
		press(view, "Next result");
		expect(shownTitle(view)).toBe("Tax");
		expect(detailLines(view)).toEqual(["Reports to Release"]);
		press(view, "Next result");
		expect(detailLines(view)).toEqual(["Reports to Orchestrator · lead-2"]);
	});

	it("names orchestrators without their ID while their names differ", async () => {
		answerWith(past("lead-1", { kind: "orchestrator", displayName: "First lead" }));
		const view = await renderTeam([worker("Release", { parentSessionId: "lead-1" })], [orchestrator("lead-2")]);
		inspectRow(view, "Release");
		expect(detailLines(view)).toEqual(["Reports to Storefront lead", "Spawned by First lead · Archived"]);
	});

	it("tells orchestrators apart by their ID when they share a name", async () => {
		answerWith(past("lead-1", { kind: "orchestrator", displayName: "Storefront lead" }));
		const view = await renderTeam([worker("Release", { parentSessionId: "lead-1" })], [orchestrator("lead-2")]);
		inspectRow(view, "Release");
		expect(detailLines(view)).toEqual(["Reports to Orchestrator · lead-2", "Spawned by Orchestrator · lead-1 · Archived"]);
	});

	it("leaves the workers of a closed orchestrator there when its replacement has exited, and names nobody for their reports", async () => {
		answerWith(past("lead-1", { kind: "orchestrator" }));
		const view = await renderTeam([worker("Release", { parentSessionId: "lead-1" })], [orchestrator("lead-2", { ...UNNAMED, activity: "exited" })]);
		expect(outline(view)).toEqual(["lead-2", "lead-1", "  Release"]);
		expect(texts(view).filter((text) => String(text).includes("Reports go to"))).toEqual([]);
		inspectRow(view, "Release");
		expect(detailLines(view)).toEqual(["Spawned by Orchestrator · lead-1 · Archived"]);
	});

	it("keeps a closed manager's workers together under it until the last one is done, and says where their reports go", async () => {
		answerWith(past("Release", { parentSessionId: "old" }), past("old", { kind: "orchestrator" }));
		const team = [worker("Tax", { parentSessionId: "Release" }), worker("Retries", { parentSessionId: "Release" })];
		const view = await renderTeam(team, [orchestrator("lead", UNNAMED)]);
		toggleTeam(view, "Release");
		expect(outline(view)).toEqual(["lead", "  Release", "    Tax", "    Retries"]);
		expect(workerRow(view, "Release")!.props.projectName).toBe("Manager · Reports go to Orchestrator · lead");
		expect(workerRow(view, "Tax")!.props.projectName).toBe("Worker");
		inspectRow(view, "Tax");
		expect(detailLines(view)).toEqual(["Reports to Orchestrator · lead", "Spawned by Release · Archived"]);

		act(() => view.update(fleetList(team.map((session) => past(session.id, { parentSessionId: "Release" })), [], "open", [], [orchestrator("lead", UNNAMED)])));
		expect(outline(view)).toEqual(["lead"]);
	});

	describe("the details of a closed manager", () => {
		const boss = worker("Boss", { parentSessionId: "lead" });
		const task = worker("Task", { parentSessionId: "Release" });
		/** What its details say, after its row said the same. */
		const said = (view: ReactTestRenderer, onRow?: string) => {
			expect(workerRow(view, "Release")!.props.projectName).toBe(["Manager", onRow].filter(Boolean).join(" · "));
			inspectRow(view, "Release");
			return detailLines(view);
		};

		it("say where its workers' reports go, as its row does, and never who it reports to itself", async () => {
			answerWith(past("Release", { parentSessionId: "old" }), past("old", { kind: "orchestrator" }));
			const view = await renderTeam([task], [orchestrator("lead", UNNAMED)]);
			expect(said(view, "Reports go to Orchestrator · lead")).toEqual(["Reports go to Orchestrator · lead", "Spawned by Orchestrator · old · Archived"]);
		});

		it("name a running manager above it only as who started it", async () => {
			answerWith(past("Release", { parentSessionId: "Boss" }));
			const view = await renderTeam([boss, task], [orchestrator("lead", UNNAMED)]);
			toggleTeam(view, "Boss");
			expect(said(view, "Reports go to Orchestrator · lead")).toEqual(["Reports go to Orchestrator · lead", "Spawned by Boss"]);
		});

		it("say nothing about reports while no orchestrator runs", async () => {
			answerWith(past("Release", { parentSessionId: "Boss" }));
			const view = await renderTeam([worker("Boss"), task], []);
			toggleTeam(view, "Boss");
			expect(said(view)).toEqual(["Spawned by Boss"]);
		});

		it("say nothing about reports that go to two places", async () => {
			answerWith(past("Release", { parentSessionId: "lead" }));
			const elsewhere = worker("Elsewhere", { parentSessionId: "Release", projectId: "other" });
			const view = await renderTeam([task, elsewhere], [orchestrator("lead", UNNAMED)]);
			expect(said(view)).toEqual(["Spawned by Orchestrator · lead"]);
		});

		it("still say that its own manager is gone", async () => {
			answerWith(past("Release", { managerSessionId: "gone", parentSessionId: "lead" }));
			const view = await renderTeam([task], [orchestrator("lead", UNNAMED)]);
			expect(said(view, "Parent unavailable · Reports go to Orchestrator · lead").slice(1))
				.toEqual(["Parent unavailable · gone", "Reports go to Orchestrator · lead", "Spawned by Orchestrator · lead"]);
		});
	});

	it("says where the reports of an exited manager's workers go until it is back", () => {
		const team = (activity: string) => teamSessions.map((session) => session.id === "Release" ? { ...session, activity } : session);
		const view = renderTeams({}, team("exited"));
		expect(workerRow(view, "Release")!.props.projectName).toBe("Manager · Reports go to Storefront lead");
		toggleTeam(view, "Release");
		inspectRow(view, "Tax");
		expect(detailLines(view)).toEqual(["Reports to Storefront lead", "Spawned by Release"]);
		act(() => view.update(teamList({}, team("active"))));
		expect(detailLines(view)).toEqual(["Reports to Release"]);
		press(view, "Back to results");
		expect(workerRow(view, "Release")!.props.projectName).toBe("Manager");
	});

	it("keeps the workers of an older open orchestrator there, and says that the newest gets their reports", () => {
		const view = render([worker("Release", { parentSessionId: "lead-1" })], [], "open", [], [
			orchestrator("lead-1", { title: "First lead", createdAt: "2026-12-21T09:00:00Z", otherLive: [
				orchestrator("lead-2", { title: "Second lead", createdAt: "2026-12-22T09:00:00Z" }),
			] }),
		]);
		expect(outline(view)).toEqual(["lead-1", "  Release", "lead-2"]);
		const said = view.root.findAllByType("Pressable" as never).map((row) => String(row.props.accessibilityLabel));
		expect(said).toEqual(expect.arrayContaining([
			"First lead, Orchestrator, Working, Reports go to Second lead, 1 working",
			"Second lead, Orchestrator, Working",
		]));
		inspectRow(view, "Release");
		expect(detailLines(view)).toEqual(["Reports to Second lead", "Spawned by First lead"]);
	});

	it("shows the newest orchestrator's ID where reports go to it, on an orchestrator's row and a manager's", () => {
		const view = render([
			worker("Release", { parentSessionId: "lead-1" }),
			worker("Reporting", { parentSessionId: "lead-2", activity: "exited" }),
			worker("Refunds", { parentSessionId: "Reporting" }),
		], [], "open", [], [orchestrator("lead-1", { title: "First lead", otherLive: [orchestrator("lead-3", UNNAMED), orchestrator("lead-2", UNNAMED)] })]);
		expect(texts(view)).toContain("Orchestrator · Working · Reports go to Orchestrator · lead-2");
		expect(workerRow(view, "Reporting")!.props.projectName).toBe("Manager · Reports go to Orchestrator · lead-2");
	});

	it("lets the line under a lead's name wrap when its computer is off, and keeps every count with its word", () => {
		const lead = orchestrator("lead", { parentHostId: "mac", parentSessionId: "Boss" });
		const view = render([
			{ ...worker("Boss"), hostId: "mac", hostName: "Mac" },
			worker("Tax", { parentSessionId: "lead", status: "needs_input" }),
		], [], "closed", [{ hostId: "mac", name: "Mac", connection: "open" }], [lead]);
		toggleTeam(view, "Boss", "mac");
		const shown = (start: string) => view.root.findAllByType("Text" as never).filter((node) => String(node.props.children).startsWith(start));
		const [line] = shown("Orchestrator");
		expect(line!.props.children).toBe("Orchestrator\u00a0· Working\u00a0· On Build box\u00a0· Offline");
		expect(line!.props.numberOfLines).toBeUndefined();
		// The project's, the computer's and the lead's.
		expect(shown("1").map((node) => node.props.children)).toEqual(["1\u00a0needs\u00a0you\u00a0· 2\u00a0working", "1\u00a0needs\u00a0you\u00a0· 2\u00a0working", "1\u00a0needs\u00a0you"]);
		expect(view.root.findByProps({ accessibilityLabel: "Storefront lead, Orchestrator, Working, On Build box, Offline, 1 needs you" })).toBeTruthy();
	});

	it("keeps saying where a team's reports go while a filter hides some of its workers", () => {
		const view = renderTeams({ query: "Tax" }, teamSessions.map((session) => session.id === "Release" ? { ...session, activity: "exited" } : session));
		expect(workerRow(view, "Release")!.props.projectName).toBe("Manager · Reports go to Storefront lead");
	});

	it("draws and counts a moved worker under its manager, for the team's focus too", () => {
		const view = renderTeams({}, teamSessions.map((session) => session.id === "Tax" ? { ...session, managerSessionId: "Reporting" } : session));
		expect(workerRow(view, "Release")!.props.counts).toBe("1 working");
		expect(workerRow(view, "Reporting")!.props.counts).toBe("2 needs you");
		toggleTeam(view, "Reporting");
		inspectRow(view, "Tax");
		expect(detailLines(view)).toEqual(["Reports to Reporting", "Spawned by Release"]);
		act(() => button(view, "Focus team")!.props.onPress());
		expect(outline(view)).toEqual(["orch", "  Reporting", "    Tax", "    Refunds"]);
	});

	it("keeps a focused team when its manager closes while a worker runs on, and drops it with the last worker", async () => {
		answerWith(past("Release", { parentSessionId: "orch" }));
		const view = renderTeams();
		inspectRow(view, "Release");
		act(() => button(view, "Focus team")!.props.onPress());
		const without = (...closed: string[]) => teamList({}, teamSessions.filter(({ id }) => !closed.includes(id)));

		act(() => view.update(without("Release")));
		expect(outline(view)).toEqual(["orch", "  Release", "    Tax", "    Retries"]);
		expect(texts(view)).not.toContain("Parent unavailable");
		expect(workerRow(view, "Release")!.props.session).toMatchObject({ status: "terminated", isTerminated: true });
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		act(() => view.update(without("Release", "Tax")));
		expect(outline(view)).toEqual(["orch", "  Release", "    Retries"]);
		expect(view.root.findAllByProps({ accessibilityLabel: "All teams" })).not.toHaveLength(0);
		expect(workerRow(view, "Release")!.props.projectName).toBe("Manager · Reports go to Storefront lead");

		act(() => view.update(without("Release", "Tax", "Retries")));
		expect(view.root.findAllByProps({ accessibilityLabel: "All teams" })).toHaveLength(0);
		expect(outline(view)).toContain("  Reporting");
	});

	it("lets go of a focused team whose manager was deleted, once its computer says so", async () => {
		answerWith();
		const view = renderTeams();
		inspectRow(view, "Release");
		act(() => button(view, "Focus team")!.props.onPress());
		act(() => view.update(teamList({}, teamSessions.filter(({ id }) => id !== "Release"))));
		expect(outline(view)).toEqual(["orch", "  Release", "    Tax", "    Retries"]);
		await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		expect(lookUps()).toEqual(["Release"]);
		expect(view.root.findAllByProps({ accessibilityLabel: "All teams" })).toHaveLength(0);
		expect(outline(view).map((row: string) => row.trim())).toEqual(expect.arrayContaining(["Tax", "Retries", "Reporting"]));
		expect(workerRow(view, "Release")).toBeUndefined();
	});

	it("keeps a team that was focused after its manager had closed through a refresh, until that manager is deleted", async () => {
		answerWith(past("Release", { parentSessionId: "orch" }));
		const view = await renderTeam(teamSessions.filter(({ id }) => id !== "Release"), [orchestrator("orch")]);
		const refresh = async () => {
			await act(async () => list(view).props.refreshControl.props.onRefresh());
			await act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		};
		inspectRow(view, "Release");
		act(() => button(view, "Focus team")!.props.onPress());
		expect(outline(view)).toEqual(["orch", "  Release", "    Tax", "    Retries"]);

		await refresh();
		expect(lookUps()).toEqual(["Release", "Release"]);
		expect(outline(view)).toEqual(["orch", "  Release", "    Tax", "    Retries"]);
		expect(view.root.findAllByProps({ accessibilityLabel: "All teams" })).not.toHaveLength(0);

		answerWith();
		await refresh();
		expect(view.root.findAllByProps({ accessibilityLabel: "All teams" })).toHaveLength(0);
		expect(workerRow(view, "Release")).toBeUndefined();
	});

	it("looks up a closed manager before whoever started the worker, and nobody above the starter", async () => {
		answerWith(past("Manager", { parentSessionId: "lead" }), past("Starter", { parentSessionId: "Above the starter" }));
		const view = await renderTeam([worker("Task", { parentSessionId: "Starter", managerSessionId: "Manager" })], [orchestrator("lead")]);
		expect(lookUps()).toEqual(["Manager", "Starter"]);
		toggleTeam(view, "Manager");
		expect(outline(view)).toEqual(["lead", "  Manager", "    Task"]);
		inspectRow(view, "Task");
		expect(detailLines(view)).toEqual(["Reports to Storefront lead", "Spawned by Starter · Archived"]);
	});

	it("names a starter on another computer, and says so when the manager is gone", async () => {
		answerWith();
		const mac = { hostId: "mac", hostName: "Mac" };
		const view = render([
			worker("Here", { parentHostId: "mac", parentSessionId: "Far", managerSessionId: "Lead" }),
			worker("There", { parentHostId: "mac", parentSessionId: "Far" }),
			worker("Lost", { parentSessionId: "Lead", managerSessionId: "gone" }),
			worker("Lead"),
			{ ...worker("Far"), ...mac },
		], [], "open", twinHosts, []);
		toggleTeam(view, "Lead", "box");
		inspectRow(view, "Here");
		expect(detailLines(view)).toEqual(["Reports to Lead", "Spawned by Far"]);
		press(view, "Back to results");
		inspectRow(view, "Lost");
		expect(detailLines(view)).toEqual(["Parent unavailable", "Parent unavailable · gone", "Spawned by Lead"]);
		press(view, "Back to results");
		toggleTeam(view, "Far", "mac");
		inspectRow(view, "There");
		expect(detailLines(view)).toEqual(["Spawned by Far"]);
	});

	it("names nobody for reports that wait for an orchestrator to start, and still says who started the session", async () => {
		const exited = orchestrator("lead", { activity: "exited" });
		const cases: [string, HostedSession[], HostedOrchestrator[], string][] = [
			["a closed orchestrator", [], [], "Spawned by First lead · Archived"],
			["an exited orchestrator", [], [exited], "Spawned by Storefront lead"],
			["a closed manager", [past("Starter")], [], "Spawned by Starter · Archived"],
			["an exited manager", [worker("Starter", { activity: "exited" })], [exited], "Spawned by Starter"],
		];
		for (const [name, starters, orchestrators, line] of cases) {
			const starter = starters[0]?.id ?? "lead";
			answerWith(past("lead", { kind: "orchestrator", displayName: "First lead" }), past("Starter"));
			const view = await renderTeam([worker("Task", { parentSessionId: starter }), ...starters.filter((session) => !session.isTerminated)], orchestrators);
			if (starter === "Starter") {
				expect(workerRow(view, "Starter")!.props.projectName, name).toBe("Manager");
				toggleTeam(view, "Starter");
			}
			expect(texts(view).filter((text) => String(text).includes("Reports go to")), name).toEqual([]);
			inspectRow(view, "Task");
			expect(detailLines(view), name).toEqual([line]);
			act(() => view.unmount());
		}
	});

	it("does not say that an orchestrator reports to whoever started it", () => {
		const view = render([], [], "open", [], [orchestrator("lead-1", { title: "First lead", otherLive: [
			orchestrator("lead-2", { title: "Second lead", parentSessionId: "lead-1" }),
		] })]);
		act(() => view.root.findAllByType("Pressable" as never)
			.find((row) => String(row.props.accessibilityLabel).startsWith("Second lead, "))!.props.onPress());
		expect(shownTitle(view)).toBe("Second lead");
		expect(detailLines(view)).toEqual(["Spawned by First lead"]);
	});

	describe("Change manager", () => {
		const settle = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
		const said = (view: ReactTestRenderer) => view.root.findByType("ToastHost" as never).props.toast.current;
		const offered = (view: ReactTestRenderer) => button(view, "Change manager") !== undefined;
		/** Opens a session's details and waits for the machine's answer about the route. */
		async function inspectAsked(view: ReactTestRenderer, id: string) {
			inspectRow(view, id);
			await settle();
		}
		/** What the sheet was opened with, and the way it hands back a choice. */
		function openSheet(view: ReactTestRenderer) {
			act(() => button(view, "Change manager")!.props.onPress());
			const { pathname, params } = fixtures.push.mock.lastCall![0] as ReturnType<typeof managerSheetRoute>;
			expect(pathname).toBe("/sheets/manager");
			return { params, choose: (managerSessionId: string | null, name: string) => act(async () => takeSheetResult<ManagerChoice>(params.resultKey)!({ managerSessionId, name })) };
		}
		const moved = (id: string, managerSessionId?: string) => teamSessions.map((session) => session.id === id ? { ...session, managerSessionId } : session);

		beforeEach(() => {
			fixtures.canChangeSessionManager.mockReset().mockResolvedValue(true);
			fixtures.changeSessionManager.mockReset().mockImplementation(async (_config, _id, managerSessionId: string | null) => managerSessionId ?? undefined);
			fixtures.app.refreshHost.mockReset().mockResolvedValue(undefined);
			fixtures.app.configForHost.mockImplementation((hostId: string) => ({ hostId }));
		});

		it("opens the sheet for the session on its computer, with the closed sessions the list leaves out", async () => {
			answerWith(past("Closed", { parentSessionId: "Release" }), past("elsewhere", { projectId: "other" }));
			const view = renderTeams({}, [...teamSessions, worker("Left", { parentSessionId: "Closed" }), worker("Other", { projectId: "other", parentSessionId: "elsewhere" })]);
			for (let round = 0; round < 4; round++) await settle();
			await inspectAsked(view, "Release");
			expect(fixtures.canChangeSessionManager).toHaveBeenCalledExactlyOnceWith({ hostId: "box" }, "Release", { signal: expect.any(AbortSignal) });
			const { params } = openSheet(view);
			expect(params).toMatchObject({ sessionId: "Release", hostId: "box", projectId: "project" });
			expect(JSON.parse(params.closed!)).toEqual([{ id: "Closed", parentSessionId: "Release" }]);
		});

		it("is not offered for a closed manager", async () => {
			answerWith(past("Release", { parentSessionId: "orch" }));
			const view = renderTeams({}, teamSessions.filter(({ id }) => id !== "Release"));
			await settle();
			await inspectAsked(view, "Alone");
			expect(offered(view)).toBe(true);
			press(view, "Back to results");
			await inspectAsked(view, "Release");
			expect(offered(view)).toBe(false);
		});

		it("moves the session at once from the answer, says who to, and then follows the next read", async () => {
			let read!: () => void;
			fixtures.app.refreshHost.mockImplementation(() => new Promise<void>((resolve) => { read = resolve; }));
			const view = renderTeams();
			toggleTeam(view, "Release");
			await inspectAsked(view, "Tax");
			await openSheet(view).choose("Reporting", "Reporting");
			expect(fixtures.changeSessionManager).toHaveBeenCalledExactlyOnceWith({ hostId: "box" }, "Tax", "Reporting");
			expect(said(view)).toMatchObject({ text: "Moved to Reporting", tone: "success" });
			expect(detailLines(view)).toEqual(["Reports to Reporting", "Spawned by Release"]);
			expect(fixtures.app.refreshHost).toHaveBeenCalledExactlyOnceWith("box");

			// A read that began before the change must not move it back.
			act(() => view.update(teamList({}, teamSessions.map((session) => ({ ...session })))));
			expect(detailLines(view)).toEqual(["Reports to Reporting", "Spawned by Release"]);
			act(() => view.update(teamList({}, moved("Tax", "Reporting"))));
			await act(async () => read());
			expect(detailLines(view)).toEqual(["Reports to Reporting", "Spawned by Release"]);
			// Somebody else moves it again.
			act(() => view.update(teamList({}, moved("Tax", "Alone"))));
			expect(detailLines(view)).toEqual(["Reports to Alone", "Spawned by Release"]);
		});

		it("keeps the move when the read after it fails, until one comes", async () => {
			const view = renderTeams();
			toggleTeam(view, "Release");
			fixtures.app.refreshHost.mockRejectedValue(new ApiError(503, "Busy"));
			await inspectAsked(view, "Tax");
			await openSheet(view).choose("Reporting", "Reporting");
			await settle();
			expect(detailLines(view)).toEqual(["Reports to Reporting", "Spawned by Release"]);
			act(() => view.update(teamList({}, teamSessions.map((session) => ({ ...session })))));
			expect(detailLines(view)).toEqual(["Reports to Release"]);
		});

		it("goes back to as started with null", async () => {
			const view = renderTeams({}, moved("Tax", "Reporting"));
			toggleTeam(view, "Reporting");
			await inspectAsked(view, "Tax");
			await openSheet(view).choose(null, "Release");
			expect(fixtures.changeSessionManager).toHaveBeenCalledExactlyOnceWith({ hostId: "box" }, "Tax", null);
			expect(said(view)!.text).toBe("Moved to Release");
			expect(detailLines(view)).toEqual(["Reports to Release"]);
		});

		const NOTHING_MOVED = { text: "Could not change the manager. Nothing moved.", tone: "warning" };
		const NOT_CONFIRMED = { text: "Could not confirm the new manager. Check the list before you try again.", tone: "warning" };

		it("says at once that nothing moved when it is refused, reads again, and can be tried again before that read is back", async () => {
			fixtures.app.refreshHost.mockReturnValue(new Promise(() => {}));
			fixtures.changeSessionManager.mockRejectedValue(new ApiError(409, "Session Reporting already reports to this session"));
			const view = renderTeams();
			toggleTeam(view, "Release");
			await inspectAsked(view, "Tax");
			await openSheet(view).choose("Reporting", "Reporting");
			expect(said(view)).toMatchObject(NOTHING_MOVED);
			expect(fixtures.getSession).not.toHaveBeenCalled();
			expect(detailLines(view)).toEqual(["Reports to Release"]);
			expect(fixtures.app.refreshHost).toHaveBeenCalledExactlyOnceWith("box");
			expect(button(view, "Change manager")!.props.disabled).toBe(false);
		});

		it.each([
			["no answer", new Error("offline")],
			["a broken service", new ApiError(502, "Bad Gateway")],
			["an answer that cannot be read", new SyntaxError("Unexpected token <")],
		])("says nothing after %s until a read shows that the session moved", async (_what, cause) => {
			let read!: (session: DashboardSession) => void;
			fixtures.changeSessionManager.mockRejectedValue(cause);
			fixtures.getSession.mockImplementation(() => new Promise((resolve) => { read = resolve; }));
			const view = renderTeams();
			toggleTeam(view, "Release");
			await inspectAsked(view, "Tax");
			await openSheet(view).choose("Reporting", "Reporting");
			expect(fixtures.getSession).toHaveBeenCalledExactlyOnceWith({ hostId: "box" }, "Tax");
			expect(said(view)).toBeUndefined();
			expect(button(view, "Change manager")!.props.disabled).toBe(true);

			await act(async () => read(worker("Tax", { managerSessionId: "Reporting" })));
			expect(said(view)).toMatchObject({ text: "Moved to Reporting", tone: "success" });
			expect(detailLines(view)).toEqual(["Reports to Reporting", "Spawned by Release"]);
			expect(fixtures.app.refreshHost).toHaveBeenCalledExactlyOnceWith("box");
			expect(button(view, "Change manager")!.props.disabled).toBe(false);
		});

		it("knows after no answer that the session is back as it was started", async () => {
			fixtures.changeSessionManager.mockRejectedValue(new Error("offline"));
			fixtures.getSession.mockResolvedValue(worker("Tax", { parentSessionId: "Release" }));
			const view = renderTeams({}, moved("Tax", "Reporting"));
			toggleTeam(view, "Reporting");
			await inspectAsked(view, "Tax");
			await openSheet(view).choose(null, "Release");
			expect(said(view)).toMatchObject({ text: "Moved to Release", tone: "success" });
			expect(detailLines(view)).toEqual(["Reports to Release"]);
		});

		it.each([
			["the time limit", new UnreachableError("timeout")],
			["a lost connection, before or after the request went out", new UnreachableError("offline")],
			["an error of the service or of a tunnel", new ApiError(504, "Gateway Timeout")],
			["an answer that cannot be read", new SyntaxError("Unexpected end of JSON input")],
		])("does not take the old manager as proof after %s: the change can still arrive", async (_what, cause) => {
			fixtures.changeSessionManager.mockRejectedValue(cause);
			fixtures.getSession.mockResolvedValue(worker("Tax", { parentSessionId: "Release" }));
			const view = renderTeams();
			toggleTeam(view, "Release");
			await inspectAsked(view, "Tax");
			await openSheet(view).choose("Reporting", "Reporting");
			expect(fixtures.getSession).toHaveBeenCalledExactlyOnceWith({ hostId: "box" }, "Tax");
			expect(said(view)).toMatchObject(NOT_CONFIRMED);
			expect(detailLines(view)).toEqual(["Reports to Release"]);
			expect(fixtures.app.refreshHost).toHaveBeenCalledExactlyOnceWith("box");
			expect(button(view, "Change manager")!.props.disabled).toBe(false);
			// It arrived after all: a later read brings it.
			act(() => view.update(teamList({}, moved("Tax", "Reporting"))));
			expect(detailLines(view)).toEqual(["Reports to Reporting", "Spawned by Release"]);
		});

		it("says that it is not known when the read fails too", async () => {
			fixtures.changeSessionManager.mockRejectedValue(new UnreachableError("offline"));
			fixtures.getSession.mockRejectedValue(new UnreachableError("offline"));
			const view = renderTeams();
			toggleTeam(view, "Release");
			await inspectAsked(view, "Tax");
			await openSheet(view).choose("Reporting", "Reporting");
			expect(said(view)).toMatchObject(NOT_CONFIRMED);
			expect(detailLines(view)).toEqual(["Reports to Release"]);
			expect(fixtures.app.refreshHost).toHaveBeenCalledExactlyOnceWith("box");
			expect(button(view, "Change manager")!.props.disabled).toBe(false);
		});

		it("waits for one change before it takes the next", async () => {
			let answer!: (managerSessionId: string) => void;
			fixtures.changeSessionManager.mockImplementation(() => new Promise((resolve) => { answer = resolve; }));
			const view = renderTeams();
			await inspectAsked(view, "Alone");
			await openSheet(view).choose("Reporting", "Reporting");
			expect(button(view, "Change manager")!.props.disabled).toBe(true);
			expect(said(view)).toBeUndefined();
			await act(async () => answer("Reporting"));
			expect(button(view, "Change manager")!.props.disabled).toBe(false);
		});

		it.each([
			["has come back", (read: PromiseWithResolvers<void>) => read.resolve()],
			["has failed", (read: PromiseWithResolvers<void>) => read.reject(new ApiError(503, "Busy"))],
		])("can be used again after a move only once the read after it %s", async (_what, finish) => {
			const read = Promise.withResolvers<void>();
			fixtures.app.refreshHost.mockReturnValue(read.promise);
			const view = renderTeams();
			await inspectAsked(view, "Alone");
			await openSheet(view).choose("Reporting", "Reporting");
			// Until then the sheet would mark the old manager, from the old list.
			expect(said(view)!.text).toBe("Moved to Reporting");
			expect(button(view, "Change manager")!.props.disabled).toBe(true);
			await act(async () => finish(read));
			expect(button(view, "Change manager")!.props.disabled).toBe(false);
		});

		it("is not offered by a machine that is too old, refuses, or cannot say", async () => {
			for (const answer of [async () => false, async () => { throw new ApiError(500, "Broken"); }]) {
				fixtures.canChangeSessionManager.mockImplementation(answer);
				const view = renderTeams();
				await inspectAsked(view, "Alone");
				expect(offered(view)).toBe(false);
			}
		});

		it("asks a machine again after a no, and once for each project after a yes", async () => {
			fixtures.canChangeSessionManager.mockResolvedValueOnce(false);
			const view = renderTeams();
			await inspectAsked(view, "Alone");
			expect(offered(view)).toBe(false);
			press(view, "Back to results");
			await inspectAsked(view, "Alone");
			expect(offered(view)).toBe(true);
			press(view, "Back to results");
			inspectRow(view, "Release");
			expect(offered(view)).toBe(true);
			expect(fixtures.canChangeSessionManager).toHaveBeenCalledTimes(2);
		});

		it("is not offered for an orchestrator, a cloud session, or a computer or phone that is offline", async () => {
			const lead = renderTeams();
			act(() => lead.root.findAllByType("Pressable" as never).find((row) => String(row.props.accessibilityLabel).startsWith("Storefront lead, Orchestrator"))!.props.onPress());
			await settle();
			expect(texts(lead)).toContain("orch");
			expect(offered(lead)).toBe(false);

			const cloud = render([{ ...worker("Cloud"), hostId: CLOUD_HOST_ID }], [], "open", [{ hostId: CLOUD_HOST_ID, name: "Cloud", connection: "open" }]);
			act(() => workerRow(cloud, "Cloud", CLOUD_HOST_ID)!.props.onInspect());
			await settle();
			expect(offered(cloud)).toBe(false);

			const away = render([worker("Alone")], [], "closed");
			await inspectAsked(away, "Alone");
			expect(offered(away)).toBe(false);
			const offline = renderTeams({ phoneOffline: true });
			await inspectAsked(offline, "Alone");
			expect(offered(offline)).toBe(false);
			expect(fixtures.canChangeSessionManager).not.toHaveBeenCalled();
		});

		it("takes the button away when the session closes or its computer goes offline", async () => {
			answerWith(past("Release", { parentSessionId: "orch" }));
			const view = renderTeams();
			await inspectAsked(view, "Release");
			expect(offered(view)).toBe(true);
			act(() => button(view, "Focus team")!.props.onPress());
			inspectRow(view, "Release");
			act(() => view.update(teamList({}, teamSessions.filter(({ id }) => id !== "Release"))));
			expect(texts(view)).toContain("Release");
			expect(offered(view)).toBe(false);
			act(() => view.update(teamList({ hosts: [{ hostId: "box", name: "Build box", connection: "closed" }] })));
			expect(offered(view)).toBe(false);
		});
	});

	it("gives a goal its own part between the buttons and Work, with a clock while it has time left", () => {
		const timeboxDeadlineAt = "2026-12-27T12:18:00Z";
		const goal = "Ship the login fix";
		const view = render([
			worker("Timed", { goal, timeboxDeadlineAt }),
			worker("Untimed", { goal }),
			worker("Ended", { goal, timeboxDeadlineAt, contractOutcome: "completed" }),
			worker("Goalless", { timeboxDeadlineAt }),
		], [], "open");
		const goalPart = (id: string) => {
			inspectRow(view, id);
			const details = view.root.findByProps({ testID: "fleet-session-details" });
			const lines = details.findAllByType("Text" as never).map((node) => [node.props.children].flat().join(""));
			const clocks = details.findAllByType("Feather" as never).filter((node) => node.props.name === "clock").length;
			const headings = details.findAllByType("Text" as never).filter((node) => node.props.accessibilityRole === "header").map((node) => node.props.children);
			act(() => { fixtures.back.at(-1)!(); });
			return { lines: lines.includes("Goal") ? lines.slice(lines.indexOf("Goal"), lines.indexOf("Work")) : [], clocks, headings };
		};
		expect(goalPart("Timed")).toEqual({ lines: ["Goal", "18m left", goal], clocks: 1, headings: ["Timed", "Goal", "Work"] });
		expect(goalPart("Untimed")).toEqual({ lines: ["Goal", goal], clocks: 0, headings: ["Untimed", "Goal", "Work"] });
		expect(goalPart("Ended")).toEqual({ lines: ["Goal", goal], clocks: 0, headings: ["Ended", "Goal", "Work"] });
		expect(goalPart("Goalless")).toEqual({ lines: [], clocks: 0, headings: ["Goalless", "Work"] });
	});

	it("searches the archive only once its own disclosure is opened", () => {
		fixtures.archive.rows = [
			worker("Old login", { status: "terminated", isTerminated: true }),
			worker("Old docs", { status: "terminated", isTerminated: true }),
		];
		fixtures.archive.total = 2;
		const live = [worker("Live")];
		const view = render(live, [], "open");
		act(() => view.root.findByProps({ accessibilityLabel: "Archive, 2 sessions" }).props.onPress());
		expect(view.root.findAllByType("ArchivedWorkerRow" as never)).toHaveLength(2);

		act(() => view.update(fleetList(live, [], "open", [], [], { query: "login" })));
		expect(fixtures.archiveOptions).toMatchObject({ active: false, exhaustive: false });
		expect(view.root.findAllByType("ArchivedWorkerRow" as never)).toHaveLength(0);
		act(() => view.root.findByProps({ accessibilityLabel: "Archive" }).props.onPress());
		expect(fixtures.archiveOptions).toMatchObject({ active: true, exhaustive: true });
		expect(view.root.findAllByType("ArchivedWorkerRow" as never).map((row) => row.props.session.id)).toEqual(["Old login"]);

		act(() => view.update(fleetList(live, [], "open")));
		expect(fixtures.archiveOptions).toMatchObject({ active: true, exhaustive: false });
		expect(view.root.findAllByType("ArchivedWorkerRow" as never)).toHaveLength(2);
	});
});
