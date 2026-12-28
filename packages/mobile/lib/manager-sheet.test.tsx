import { act, create, type ReactTestRenderer } from "react-test-renderer";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { HostedOrchestrator, HostedSession } from "./hostedRows";

const fixtures = vi.hoisted(() => ({
	platform: "ios",
	params: {} as Record<string, string>,
	back: vi.fn(),
	app: { allSessions: [] as unknown[], allOrchestrators: [] as unknown[], refreshHost: vi.fn(async () => {}) },
}));
vi.mock("react-native", () => ({ Platform: { get OS() { return fixtures.platform; } } }));
vi.mock("expo-router", () => ({ useRouter: () => ({}), useLocalSearchParams: () => fixtures.params }));
vi.mock("./backNavigation", () => ({ backOr: fixtures.back }));
vi.mock("./store", () => ({ useApp: () => fixtures.app }));
vi.mock("./haptics", () => ({ haptics: { select: vi.fn() } }));
vi.mock("./NativePickerList", async () => {
	const React = await import("react");
	return { NativePickerList: ({ header, ...props }: { header: React.ReactNode }) => React.createElement("NativePickerList", props, header) };
});
vi.mock("./chat/ComposerSearchField", () => ({ ComposerSearchField: "ComposerSearchField" }));
vi.mock("./ui", () => ({ SheetHeader: "SheetHeader" }));
vi.mock("./RouteErrorBoundary", () => ({ SheetErrorBoundary: "SheetErrorBoundary" }));
vi.mock("./ThemeProvider", async () => {
	const { darkTheme } = await import("./theme");
	return { useTheme: () => darkTheme };
});

import ManagerSheetRoute from "../app/sheets/manager";
import { managerSheetRoute, resetSheetResults, takeSheetResult, type ClosedSession, type ManagerChoice } from "./sheetResult";

const session = (id: string, over: Partial<HostedSession> = {}) => ({
	id, projectId: "project", hostId: "box", hostName: "Build box", displayName: id, status: "working", mode: "chat", branch: null, ...over,
}) as HostedSession;
/** Without a title, as a normal start leaves it. */
const orchestrator = (id: string, over: Partial<HostedOrchestrator> = {}): HostedOrchestrator => ({
	id, projectId: "project", projectName: "Project", hostId: "box", hostName: "Build box", status: "working", mode: "chat", ...over,
});
const team = [
	session("Alone", { parentSessionId: "lead", status: "idle" }),
	session("Release", { parentSessionId: "lead" }),
	session("Tax", { parentSessionId: "Release" }),
	session("Retries", { parentSessionId: "Tax" }),
	session("Reporting", { parentSessionId: "lead" }),
	session("Refunds", { parentSessionId: "Reporting", branch: "fix/refunds" }),
];

let view: ReactTestRenderer | undefined;
const chosen = vi.fn();
function open(sessionId: string, closed: ClosedSession[] = []) {
	fixtures.params = managerSheetRoute({ sessionId, hostId: "box", projectId: "project", closed, onSelect: chosen }).params;
	act(() => { view = create(<ManagerSheetRoute />); });
}
const redraw = () => act(() => view!.update(<ManagerSheetRoute />));
const picker = () => view!.root.findByType("NativePickerList" as never).props;
const rows = () => picker().options.map(({ title, detail }: { title: string; detail: string }) => `${title}: ${detail}`);
/** The line above the rows. It is the list's own title: iOS lays the bar over anything the page puts above the list. */
const line = () => {
	const [only, ...others] = new Set(picker().options.map(({ section }: { section?: string }) => section));
	expect(others).toEqual([]);
	return only;
};
const search = (text: string) => act(() => view!.root.findByType("ComposerSearchField" as never).props.onQuery(text));
const choose = (id: string) => act(() => picker().onSelect(id));

beforeEach(() => {
	vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
	fixtures.platform = "ios";
	fixtures.app.allSessions = team;
	fixtures.app.allOrchestrators = [orchestrator("lead")];
	chosen.mockClear();
	fixtures.back.mockClear();
	fixtures.app.refreshHost.mockClear();
	resetSheetResults();
});
afterEach(() => {
	act(() => view?.unmount());
	view = undefined;
	vi.unstubAllGlobals();
});

describe("Change manager sheet", () => {
	it("lists the project's open sessions on this computer, and marks the present manager", () => {
		fixtures.app.allSessions = [
			...team, session("Closed", { status: "terminated", isTerminated: true }),
			session("Other project", { projectId: "other" }), session("Other computer", { hostId: "mac" }),
		];
		fixtures.app.allOrchestrators = [orchestrator("lead"), orchestrator("mac lead", { hostId: "mac" })];
		open("Refunds");
		expect(rows()).toEqual([
			"Orchestrator: Working", "Release: Manager · Working", "Tax: Manager · Working", "Reporting: Manager · Working", "Alone: Worker · Idle", "Retries: Worker · Working",
		]);
		expect(picker().selected).toBe("Reporting");
		expect(line()).toBe("Refunds");
		expect(view!.root.findAllByType("SheetHeader" as never)).toEqual([]);
	});

	it("leaves out everybody below a manager, through a closed session too, and says how many come along", () => {
		fixtures.app.allSessions = [...team, session("Left", { parentSessionId: "Closed" })];
		open("Release", [{ id: "Closed", parentSessionId: "Retries" }]);
		expect(rows()).toEqual(["Orchestrator: Working", "Reporting: Manager · Working", "Alone: Worker · Idle", "Refunds: Worker · Working"]);
		expect(line()).toBe("Release · 3 sessions come along");
		act(() => view!.unmount());
		open("Reporting");
		expect(line()).toBe("Reporting · 1 session comes along");
	});

	it("carries its title on Android, where no bar does", () => {
		fixtures.platform = "android";
		open("Refunds");
		expect(view!.root.findByType("SheetHeader" as never).props).toEqual({ title: "Change manager" });
	});

	it("finds a manager by words of its name, its ID or what the row says", () => {
		fixtures.app.allSessions = [...team, session("app-42", { displayName: "Search service" })];
		open("Refunds");
		search("SERVICE sea");
		expect(rows()).toEqual(["Search service: Worker · Working"]);
		search("app-42");
		expect(rows()).toEqual(["Search service: Worker · Working"]);
		search("idle");
		expect(rows()).toEqual(["Alone: Worker · Idle"]);
		search("nobody");
		expect(rows()).toEqual([]);
		expect(picker().empty).toBe("No matches");
	});

	it("tells two with one name apart by their ID, also after a search hides one of them", () => {
		fixtures.app.allSessions = [...team, session("app-1", { displayName: "Docs" }), session("app-2", { displayName: "Docs" }), session("Moved", { managerSessionId: "lead" })];
		// The older one is still offered as the manager the session has now.
		fixtures.app.allOrchestrators = [orchestrator("lead-2", { createdAt: "2026-12-22T09:00:00Z", otherLive: [orchestrator("lead", { createdAt: "2026-12-21T09:00:00Z" })] })];
		open("Moved");
		expect(rows()).toEqual(expect.arrayContaining(["Docs: Worker · Working · app-1", "Docs: Worker · Working · app-2", "Orchestrator: Working · lead", "Orchestrator: Working · lead-2"]));
		search("app-2");
		expect(rows()).toEqual(["Docs: Worker · Working · app-2"]);
		choose("lead-2");
		expect(chosen).toHaveBeenCalledExactlyOnceWith({ managerSessionId: "lead-2", name: "Orchestrator · lead-2" });
	});

	it("lists an orchestrator that has a title of its own under it", () => {
		fixtures.app.allOrchestrators = [orchestrator("lead", { title: "Storefront lead" })];
		open("Refunds");
		expect(rows()[0]).toBe("Storefront lead: Working");
		choose("lead");
		expect(chosen).toHaveBeenCalledExactlyOnceWith({ managerSessionId: "lead", name: "Storefront lead" });
	});

	it("closes and hands back the choice, or null for whoever started the session", () => {
		fixtures.app.allSessions = team.map((row) => row.id === "Tax" ? { ...row, managerSessionId: "Alone" } : row);
		open("Tax");
		expect(picker().selected).toBe("Alone");
		choose("Reporting");
		expect(fixtures.back).toHaveBeenCalledOnce();
		expect(chosen).toHaveBeenLastCalledWith({ managerSessionId: "Reporting", name: "Reporting" });
		act(() => view!.unmount());
		open("Tax");
		choose("Release");
		expect(chosen).toHaveBeenLastCalledWith({ managerSessionId: null, name: "Release" });
	});

	it.each([["the same row", "Release"], ["another row", "Alone"], ["the present manager", "Reporting"]])("takes only the first of two quick taps, the second on %s", (_what, second) => {
		open("Refunds");
		act(() => {
			const { onSelect } = picker();
			onSelect("Release");
			onSelect(second);
		});
		choose(second);
		expect(chosen).toHaveBeenCalledExactlyOnceWith({ managerSessionId: "Release", name: "Release" });
		expect(fixtures.back).toHaveBeenCalledOnce();
	});

	it("does not take a session with the starter's ID for the starter, when that is on another computer", () => {
		fixtures.app.allSessions = [...team, session("Far", { parentHostId: "mac", parentSessionId: "Alone" })];
		open("Far");
		expect(picker().selected).toBe("");
		choose("Alone");
		expect(chosen).toHaveBeenCalledExactlyOnceWith({ managerSessionId: "Alone", name: "Alone" });
	});

	it("only closes when the present manager is chosen", () => {
		open("Refunds");
		choose("Reporting");
		expect(fixtures.back).toHaveBeenCalledOnce();
		expect(chosen).not.toHaveBeenCalled();
	});

	it("follows the machine while it is open: a session moved by somebody else, and one that closed", () => {
		open("Refunds");
		fixtures.app.allSessions = team.filter(({ id }) => id !== "Alone")
			.map((row) => row.id === "Refunds" ? { ...row, managerSessionId: "Release" } : row.id === "Reporting" ? { ...row, managerSessionId: "Refunds" } : row);
		redraw();
		expect(picker().selected).toBe("Release");
		expect(line()).toBe("Refunds · 1 session comes along");
		expect(rows()).toEqual(["Orchestrator: Working", "Release: Manager · Working", "Tax: Manager · Working", "Retries: Worker · Working"]);
	});

	it("reads its own computer again when pulled down, and lets go of the choice when it closes", async () => {
		open("Refunds");
		const { resultKey } = fixtures.params;
		await act(async () => picker().onRefresh());
		expect(fixtures.app.refreshHost).toHaveBeenCalledExactlyOnceWith("box");
		expect(picker().refreshing).toBe(false);
		act(() => view!.unmount());
		expect(takeSheetResult<ManagerChoice>(resultKey)).toBeUndefined();
	});
});
