import { act, create, type ReactTestRenderer } from "react-test-renderer";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });

type Row = Record<string, unknown> & { id: string };
type Machine = { hostId: string; name: string; config: object; projects: Row[]; sessions: Row[]; orchestrators: Row[] };
const lab = vi.hoisted(() => ({ hostId: "mac", hostStates: [] as Machine[], cloud: null as Machine | null }));

vi.mock("react-native", () => ({ StyleSheet: { create: <T,>(styles: T) => styles }, View: "View" }));
vi.mock("expo-router", () => ({
	Stack: { Screen: () => null },
	useLocalSearchParams: () => ({ projectId: "shop", hostId: lab.hostId }),
	useNavigation: () => ({ isFocused: () => true }),
	useRouter: () => ({ push: vi.fn() }),
}));
vi.mock("../cloud/CloudProvider", () => ({ useCloud: () => ({ projects: [], refreshProjects: vi.fn() }) }));
vi.mock("../cloud/mapping", () => ({ isCloudHost: (hostId?: string) => hostId === "cloud" }));
vi.mock("../connectionError", () => ({ userFacingError: String }));
vi.mock("../experiments/store", () => ({ useExperiment: () => true }));
vi.mock("../orchestratorMode", () => ({ useOrchestratorModes: () => () => "v2" }));
vi.mock("./backend", () => ({ canManageCloudOrchestrator: () => true, machineOrchestrators: () => ({}), useCloudOrchestrators: () => ({}) }));
vi.mock("./ensureChat", () => ({ waitForOrchestratorChat: vi.fn() }));
vi.mock("./openFailure", () => ({ alertOpenFailure: vi.fn() }));
vi.mock("./OrchestratorDetails", () => ({ OrchestratorDetails: "OrchestratorDetails" }));
vi.mock("./useOrchestratorPresentation", () => ({ ORCHESTRATOR_V2_EXPERIMENT: "v2" }));
vi.mock("../RouteErrorBoundary", () => ({ RouteErrorBoundary: () => null }));
vi.mock("../ThemeProvider", () => ({ useTheme: () => ({}) }));
vi.mock("../ui", () => ({ EmptyState: "EmptyState" }));
// Every machine's rows, tagged with it, as the store keeps them.
vi.mock("../store", () => ({
	useApp: () => {
		const rows = (of: "sessions" | "orchestrators") => [...lab.hostStates, ...(lab.cloud ? [lab.cloud] : [])]
			.flatMap((host) => host[of].map((row) => ({ ...row, hostId: host.hostId, hostName: host.name })));
		return { hostStates: lab.hostStates, cloud: lab.cloud, allSessions: rows("sessions"), allOrchestrators: rows("orchestrators"), launchConductor: vi.fn(), refreshHost: vi.fn() };
	},
}));

import OrchestratorDetailsScreen from "../../app/orchestrator/[projectId]";

const identity = { name: "QA", nameSet: true, color: "teal.tuner", setUp: true, chatUnsupported: false };
const lead = (id: string, over: object = {}): Row => ({ id, projectId: "shop", projectName: "Shop", mode: "chat", status: "idle", ...over });
const worker = (id: string, over: object = {}): Row => ({ id, projectId: "shop", status: "working", ...over });
const machine = (hostId: string, sessions: Row[], orchestrators: Row[] = [lead("orch")]): Machine =>
	({ hostId, name: hostId, config: {}, projects: [{ id: "shop", name: "Shop", identity }], sessions, orchestrators });

let renderer: ReactTestRenderer | undefined;
const listed = () => {
	act(() => { renderer = create(<OrchestratorDetailsScreen />); });
	return (renderer!.root.findByType("OrchestratorDetails" as never).props.workers as Row[]).map((row) => row.id);
};

describe("the workers on an orchestrator's page", () => {
	beforeEach(() => { lab.hostId = "mac"; lab.hostStates = []; lab.cloud = null; });
	afterEach(() => { act(() => renderer?.unmount()); renderer = undefined; });

	it("are the ones that report to it now, whoever started them, in the machine's order", () => {
		lab.hostStates = [machine("mac", [
			worker("moved here", { parentSessionId: "lead", managerSessionId: "orch" }),
			worker("moved away", { parentSessionId: "orch", managerSessionId: "lead" }),
			worker("started by you"),
			worker("lead", { parentSessionId: "orch", status: "idle" }),
		])];
		expect(listed()).toEqual(["moved here", "lead"]);
	});

	it("include the workers of a closed manager and of the orchestrator it replaced", () => {
		lab.hostStates = [machine("mac", [
			worker("of a closed manager", { parentSessionId: "orch", managerSessionId: "closed manager" }),
			worker("of the one before", { parentSessionId: "closed orchestrator" }),
		])];
		expect(listed()).toEqual(["of a closed manager", "of the one before"]);
	});

	it("do not mix two machines with the same session names", () => {
		lab.hostStates = [
			machine("mac", [worker("w", { parentSessionId: "orch", managerSessionId: "lead" }), worker("lead", { parentSessionId: "orch" })]),
			machine("server", [worker("w", { parentSessionId: "lead", managerSessionId: "orch" }), worker("lead")]),
		];
		expect(listed()).toEqual(["lead"]);
		act(() => renderer!.unmount());
		lab.hostId = "server";
		expect(listed()).toEqual(["w"]);
	});

	it("keep a closed worker, which only an older service lists, under who had it last", () => {
		lab.hostStates = [machine("mac", [
			worker("closed", { parentSessionId: "orch", isTerminated: true }),
			worker("closed after a move here", { parentSessionId: "lead", managerSessionId: "orch", status: "terminated" }),
			worker("closed after a move away", { parentSessionId: "orch", managerSessionId: "lead", status: "terminated" }),
			worker("closed, from another machine", { parentSessionId: "orch", parentHostId: "server", status: "terminated" }),
		])];
		expect(listed()).toEqual(["closed", "closed after a move here"]);
	});

	it("stay while its agent has exited: their reports wait for it", () => {
		const sessions = [
			worker("its own", { parentSessionId: "orch" }),
			worker("of a closed manager", { parentSessionId: "closed manager" }),
			worker("of a running worker", { parentSessionId: "orch", managerSessionId: "its own" }),
			worker("started by you"),
			worker("of another project", { projectId: "other", parentSessionId: "closed manager" }),
		];
		lab.hostStates = [machine("mac", sessions)];
		expect(listed()).toEqual(["its own", "of a closed manager"]);
		act(() => renderer!.unmount());
		lab.hostStates = [machine("mac", sessions, [lead("orch", { activity: "exited" })])];
		expect(listed()).toEqual(["its own", "of a closed manager"]);
	});

	it("are none while the project has no orchestrator", () => {
		lab.hostStates = [machine("mac", [worker("w", { parentSessionId: "orch" })], [])];
		expect(listed()).toEqual([]);
	});

	it("are all of the project's sessions in Cloud", () => {
		lab.hostId = "cloud";
		lab.cloud = machine("cloud", [worker("a"), worker("b", { parentSessionId: "x", status: "terminated" }), worker("c", { projectId: "other" })]);
		expect(listed()).toEqual(["a", "b"]);
	});
});
