import type { ReactNode } from "react";
import { act, create, type ReactTestRenderer } from "react-test-renderer";
import { afterEach, expect, it, vi } from "vitest";
import type { OrchestratorLink } from "../api";

const fixtures = vi.hoisted(() => ({
	orchestrators: [] as unknown[],
	lookUp: vi.fn(async () => ({ state: "failed", status: undefined })),
}));
vi.mock("expo-router", () => ({
	useFocusEffect: () => {},
	useLocalSearchParams: () => ({ id: "second", hostId: "mac" }),
	useRouter: () => ({ dismissTo: vi.fn(), push: vi.fn() }),
}));
vi.mock("react-native", () => ({
	ActivityIndicator: "ActivityIndicator", View: "View",
	AppState: { currentState: "active", addEventListener: () => ({ remove: () => {} }) },
	StyleSheet: { create: (styles: object) => styles },
}));
vi.mock("../chat/ArchivedChatScreen", () => ({ ArchivedChatScreen: "ArchivedChatScreen" }));
vi.mock("../chat/ChatSessionScreen", () => ({ ChatSessionScreen: "ChatSessionScreen" }));
vi.mock("../cloud/CloudSessionScreen", () => ({ CloudSessionScreen: "CloudSessionScreen" }));
vi.mock("./TerminalSessionScreen", () => ({ default: "TerminalSessionScreen" }));
vi.mock("../MachineRejectedState", () => ({ MachineRejectedState: "MachineRejectedState" }));
vi.mock("../RouteErrorBoundary", () => ({ RouteErrorBoundary: () => null }));
vi.mock("../launchFrame", () => ({ forgetSessionPageOpening: vi.fn(), noteSessionPageOpening: vi.fn() }));
vi.mock("../lastProject", () => ({ rememberLastProject: vi.fn() }));
vi.mock("../telemetry/useSessionSurface", () => ({ useSessionLoading: () => {}, useSessionSurface: () => {} }));
vi.mock("../ThemeProvider", () => ({ useTheme: () => ({}), useThemedStyles: () => ({}) }));
vi.mock("../ui", () => ({ Button: "Button", EmptyState: "EmptyState" }));
vi.mock("./sessionLookup", () => ({ lookUpSession: fixtures.lookUp }));
vi.mock("../store", () => {
	const app = () => ({
		config: { hostId: "mac" }, machine: "mac", paired: true, unreachable: false, currentHostId: "mac", connection: "open",
		error: null, errorStatus: null, loading: false, projects: [], sessions: [], orchestrators: fixtures.orchestrators,
	});
	return {
		HostScope: ({ children }: { children: ReactNode }) => children,
		useAppSnapshot: () => app,
		useAppSelector: <T,>(selector: (state: ReturnType<typeof app>) => T) => selector(app()),
	};
});

import MobileSessionRoute from "../../app/session/[id]";

let renderer: ReactTestRenderer | undefined;
afterEach(() => { act(() => renderer?.unmount()); vi.unstubAllGlobals(); });

it("follows a second live orchestrator's mode from the board, without a separate lookup", () => {
	vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
	const link = (id: string, over: Partial<OrchestratorLink> = {}): OrchestratorLink => ({ id, projectId: "p", projectName: "P", mode: "chat", ...over });
	const poll = (mode: OrchestratorLink["mode"]) => { fixtures.orchestrators = [link("first", { otherLive: [link("second", { mode })] })]; };

	poll("chat");
	act(() => { renderer = create(<MobileSessionRoute />); });
	expect(renderer!.root.findByType("ChatSessionScreen" as never).props.session.id).toBe("second");

	poll("tui");
	act(() => renderer!.update(<MobileSessionRoute />));
	expect(renderer!.root.findByType("TerminalSessionScreen" as never).props.session.id).toBe("second");
	expect(fixtures.lookUp).not.toHaveBeenCalled();
});
