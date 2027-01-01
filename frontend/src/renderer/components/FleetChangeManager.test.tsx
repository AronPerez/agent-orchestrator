import { QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { remoteWorkspaceQueryKey, workspaceQueryKey } from "../hooks/useWorkspaceQuery";
import { apiClient, setApiBaseUrl } from "../lib/api-client";
import { LOCAL_HOST } from "../lib/hosts";
import { queryClient } from "../lib/query-client";
import { useUiStore } from "../stores/ui-store";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import { FleetOverview } from "./FleetOverview";
import { GlobalToast } from "./GlobalToast";

type Overrides = Partial<WorkspaceSession>;
type Call = { params?: { path: { sessionId: string } }; body: Record<string, string | null> };
type Answer = { data?: unknown; error?: unknown; response: { status: number } };

const api = vi.hoisted(() => ({ CAN: vi.fn(), GET: vi.fn(), PUT: vi.fn(), POST: vi.fn(), KILL: vi.fn() }));
/** Every request, in the order it was sent: which computer, how, and what. */
const sent = vi.hoisted(() => [] as string[]);
vi.mock("../lib/host-clients", async (original) => ({
	...await original<typeof import("../lib/host-clients")>(),
	clientForHost: (hostId: string) => ({ POST: (_: string, call: Call) => api.KILL(hostId, call.params!.path.sessionId, call.body) as Promise<Answer> }),
	clientForSessionHost: (hostId?: string) => {
		const send = (method: string, path: string) => sent.push(`${hostId ?? "here"} ${method} ${path}`);
		return {
			GET: (path: string, ...rest: unknown[]) => {
				send("GET", path);
				return (path === "/api/v1/coordination/capabilities" ? api.CAN(hostId) : api.GET(path, ...rest)) as Promise<Answer>;
			},
			PUT: (path: string, call: Call) => { send("PUT", path); return api.PUT(hostId, call.params!.path.sessionId, call.body.managerSessionId) as Promise<Answer>; },
			POST: (path: string, call: Call) => { send("POST", path); return api.POST(hostId, call.body) as Promise<Answer>; },
		};
	},
}));

const session = (id: string, title: string, parentSessionId?: string, overrides: Overrides = {}): WorkspaceSession => ({
	id, title, parentSessionId, workspaceId: "store", workspaceName: "Storefront", provider: "codex", kind: "worker", status: "working", updatedAt: "2026-12-27T12:00:00Z", prs: [], ...overrides,
});
const lead = session("store-9", "store-9", undefined, { kind: "orchestrator", createdAt: "2026-12-24T09:00:00Z" });
const closed: Overrides = { status: "terminated", isTerminated: true };
const team = [
	lead,
	session("release", "Checkout release", "store-9"),
	session("tax", "Confirm tax rounding", "release"),
	session("copy", "Update receipt copy", "release"),
	session("audit", "Audit the footer", "store-9", { status: "idle" }),
	session("search", "Search team", "store-9"),
	session("rank", "Rank exact matches", "search"),
	session("done", "Closed long ago", "store-9", closed),
];
const box: RemoteHost = { hostId: "box", label: "Build box", status: "connected", url: "https://box.example.test" };

/** What the services have stored: a read answers with it. */
let stored: Record<"here" | "box", WorkspaceSession[]>;
const workspaceOf = (sessions: WorkspaceSession[], hostId?: string): WorkspaceSummary[] =>
	[...new Map(sessions.map(({ workspaceId, workspaceName }) => [workspaceId, workspaceName]))].map(([id, name]) => (
		{ id, name, path: `/code/${id}`, hostId, sessions: sessions.filter(({ workspaceId }) => workspaceId === id).map((each) => ({ ...each })) }));
const give = (list: "here" | "box", sessionId: string, managerSessionId?: string) => {
	stored[list] = stored[list].map((each) => each.id === sessionId ? { ...each, managerSessionId } : each);
};

type Scope = Parameters<typeof FleetOverview>[0]["scope"];
function Page({ remoteHosts = [], pending = false, open = true, scope, archiveFailureToast }: { remoteHosts?: RemoteHost[]; pending?: boolean; open?: boolean; scope?: Scope; archiveFailureToast?: boolean }) {
	const here = useQuery({ queryKey: workspaceQueryKey, queryFn: async () => workspaceOf(stored.here), staleTime: Infinity }, queryClient);
	const there = useQuery({ queryKey: remoteWorkspaceQueryKey("box"), queryFn: async () => workspaceOf(stored.box, "box"), staleTime: Infinity }, queryClient);
	return (
		<QueryClientProvider client={queryClient}>
			{open ? <FleetOverview archiveFailureToast={archiveFailureToast} localWorkspaces={here.data ?? []} onOpen={vi.fn()} remoteHosts={remoteHosts} remoteLoadedProjectHostIds={["box"]} remoteLoadedSessionHostIds={pending ? [] : ["box"]} remoteWorkspaces={there.data ?? []} scope={scope} /> : null}
			<input aria-label="Elsewhere" />
			<GlobalToast />
		</QueryClientProvider>
	);
}
async function show(sessions: WorkspaceSession[] = team, props: Parameters<typeof Page>[0] = {}, there: WorkspaceSession[] = []) {
	stored = { here: sessions, box: there.map((each) => ({ ...each, hostId: "box" })) };
	queryClient.setQueryData(workspaceQueryKey, workspaceOf(stored.here));
	queryClient.setQueryData(remoteWorkspaceQueryKey("box"), workspaceOf(stored.box, "box"));
	const { rerender } = render(<Page {...props} />);
	// A menu offers what was known when it opened, so wait for the answers, unless a test holds them back.
	const turn = () => act(async () => { await new Promise((resolve) => setTimeout(resolve, 0)); });
	for (let turns = 0; queryClient.isFetching() && turns < 20; turns++) await turn();
	// They reach the page one turn after they came.
	await turn();
	return (next: Parameters<typeof Page>[0]) => rerender(<Page {...props} {...next} />);
}

const card = (name: string) => screen.getByRole("treeitem", { name: new RegExp(`^${name}(,|$)`) });
const outline = () => screen.getAllByRole("treeitem").map((item) => `${"  ".repeat(Number(item.getAttribute("aria-level")) - 1)}${item.getAttribute("title")}`);
const panel = () => screen.getByRole("complementary", { name: "Session details" });
const picker = () => screen.getByRole("dialog", { name: "Change manager" });
const choices = () => within(picker()).getAllByRole("option").map((option) => option.textContent);
const choice = (name: string) => within(picker()).getByRole("option", { name: new RegExp(name) });
const menuOf = async (name: string) => {
	fireEvent.contextMenu(card(name));
	return screen.findByRole("menu", { name: "Fleet options" });
};
async function openPicker(name: string) {
	await userEvent.click(within(await menuOf(name)).getByRole("menuitem", { name: "Change manager" }));
	return screen.findByRole("dialog", { name: "Change manager" });
}
async function move(name: string, to: string) {
	await openPicker(name);
	await userEvent.click(choice(to));
}

beforeEach(() => {
	setApiBaseUrl("http://127.0.0.1:3001");
	window.localStorage.clear();
	queryClient.clear();
	vi.clearAllMocks();
	sent.length = 0;
	useUiStore.setState({ globalToasts: [], newTaskRequest: null });
	api.CAN.mockResolvedValue({ error: { code: "ROUTE_NOT_FOUND" }, response: { status: 404 } });
	api.POST.mockResolvedValue({ data: { allowed: true }, response: { status: 200 } });
	api.PUT.mockImplementation(async (hostId: string | undefined, sessionId: string, managerSessionId: string | null) => {
		const list = hostId ? "box" : "here";
		const previous = stored[list].find((each) => each.id === sessionId)!.managerSessionId ?? null;
		give(list, sessionId, managerSessionId ?? undefined);
		return { data: { managerSessionId, previousManagerSessionId: previous }, response: { status: 200 } };
	});
	api.KILL.mockImplementation(async (hostId: string | undefined, sessionId: string) => {
		const list = hostId ? "box" : "here";
		stored[list] = stored[list].map((each) => each.id === sessionId ? { ...each, ...closed } : each);
		return { data: {}, response: { status: 200 } };
	});
	vi.spyOn(apiClient, "POST").mockImplementation(((_: string, call: Call) => api.KILL(undefined, call.params!.path.sessionId, call.body)) as never);
});

afterEach(() => {
	setApiBaseUrl(null);
	vi.restoreAllMocks();
});

describe("Change manager", () => {
	describe("is offered", () => {
		it("in a card's menu under the session's name, by right-click and by Shift+F10", async () => {
			await show();
			const menu = await menuOf("Audit the footer");
			expect(menu.textContent).toMatch(/^Audit the footerChange managerArchive sessionSearch fleet/);
			await userEvent.keyboard("{Escape}");
			act(() => card("Search team").focus());
			fireEvent.keyDown(card("Search team"), { key: "F10", shiftKey: true });
			expect((await screen.findByRole("menu", { name: "Fleet options" })).textContent).toMatch(/^Search teamChange manager/);
		});

		it("in details, and in the menu of both lists", async () => {
			await show();
			await userEvent.click(card("Audit the footer"));
			await userEvent.click(within(panel()).getByRole("button", { name: "Change manager" }));
			expect(picker()).toHaveTextContent("Audit the footer");
			await userEvent.keyboard("{Escape}");
			for (const list of ["By status", "Team list"]) {
				fireEvent.contextMenu(screen.queryByRole("tree") ?? screen.getAllByRole("button", { name: /^Audit the footer/ })[0]!);
				await userEvent.click(within(await screen.findByRole("menu", { name: "Fleet options" })).getByRole("menuitem", { name: /^Group sessions/ }));
				await userEvent.click(within(await screen.findByRole("menu", { name: /^Group sessions/ })).getByRole("menuitemradio", { name: list }));
				fireEvent.contextMenu(screen.getAllByRole("button", { name: /^Audit the footer/ })[0]!);
				expect((await screen.findByRole("menu", { name: "Fleet options" })).textContent).toMatch(/^Audit the footerChange manager/);
				await userEvent.keyboard("{Escape}");
			}
		});

		it.each([
			["an orchestrator", "store-9", team],
			["the map's background", undefined, team],
			["a closed session", "Checkout release", team.map((each) => each.id === "release" ? { ...each, ...closed } : each)],
			["a cloud session", "Audit the footer", team.map((each) => each.id === "audit" ? { ...each, cloud: { orgId: "org" } as WorkspaceSession["cloud"] } : each)],
		])("not for %s", async (_, name, sessions) => {
			await show(sessions);
			fireEvent.contextMenu(name ? card(name) : screen.getByRole("tree"));
			const menu = await screen.findByRole("menu", { name: "Fleet options" });
			expect(within(menu).queryByRole("menuitem", { name: "Change manager" })).not.toBeInTheDocument();
			await userEvent.keyboard("{Escape}");
			if (!name) return;
			await userEvent.click(card(name));
			expect(within(panel()).queryByRole("button", { name: "Change manager" })).not.toBeInTheDocument();
		});

		it.each([
			["a computer this app may only view", "connected", { data: { allowed: false }, response: { status: 200 } }],
			["an older service", "connected", { error: { code: "ROUTE_NOT_FOUND" }, response: { status: 404 } }],
			["a computer that cannot be reached", "offline", { data: { allowed: true }, response: { status: 200 } }],
		] as const)("not on %s, and still on this one", async (_, status, answer) => {
			api.POST.mockImplementation(async (hostId?: string) => hostId ? answer : { data: { allowed: true }, response: { status: 200 } });
			await show([lead, session("audit", "Audit the footer", "store-9")], { remoteHosts: [{ ...box, status }] }, [session("oven", "Watch the oven")]);
			await userEvent.click(card("Watch the oven"));
			expect(within(panel()).queryByRole("button", { name: "Change manager" })).not.toBeInTheDocument();
			await userEvent.click(card("Audit the footer"));
			expect(within(panel()).getByRole("button", { name: "Change manager" })).toBeInTheDocument();
			expect(api.POST).toHaveBeenCalledWith(undefined, { method: "PUT", path: "/api/v1/sessions/audit/manager" });
		});
	});

	describe("asks what may be done about managers", () => {
		const asksOf = (computer: string) => [`${computer} GET /api/v1/coordination/capabilities`, `${computer} POST /api/v1/access/check`];
		const [here, there] = [asksOf("here"), asksOf("box")];
		const bakery = [session("oven", "Watch the oven"), session("tray", "Swap the tray", "oven")];
		const offers = async (name: string) => within(await menuOf(name)).getAllByRole("menuitem").slice(0, 2).map((item) => item.textContent);
		beforeEach(() => api.CAN.mockResolvedValue({ data: { capabilities: ["spawn-manager"] }, response: { status: 200 } }));
		const boardOf = (machineId: string) => ({ projectId: "store", machineId });
		const offline: RemoteHost = { ...box, status: "offline" };

		it.each([
			["this computer, on the board of a project here", LOCAL_HOST, box, here, "Search team"],
			["the other computer, on the board of a project there", "box", box, there, "Watch the oven"],
			["nobody, on the board of a project on a computer that is offline", "box", offline, [], undefined],
			["both, on the page of the whole fleet", undefined, box, [...there, ...here], "Watch the oven"],
			["this computer alone, on the page of the whole fleet while the other is offline", undefined, offline, here, "Search team"],
		] as const)("%s", async (_, machineId, host, asked, offered) => {
			await show(team, { remoteHosts: [host], scope: machineId ? boardOf(machineId) : undefined }, bakery);
			expect([...sent].sort()).toEqual(asked);
			if (offered) expect(await offers(offered)).toEqual(["Change manager", "New task for this manager"]);
			else expect((await offers("Watch the oven")).join()).not.toMatch(/manager/);
			expect([...sent].sort()).toEqual(asked);
		});

		it("here too, once a session started from the other computer is drawn on its board", async () => {
			await show([lead, session("audit", "Audit the footer", "store-9")], { remoteHosts: [box], scope: boardOf("box") }, bakery);
			expect([...sent].sort()).toEqual(there);
			stored.here = [...stored.here, session("crumbs", "Sweep the crumbs", "oven", { parentHostId: "box" })];
			await act(() => queryClient.invalidateQueries({ queryKey: workspaceQueryKey }));
			await waitFor(() => expect([...sent].sort()).toEqual([...there, ...here]));
			expect(card("Sweep the crumbs")).toHaveAttribute("aria-level", "3");
			expect(within(await menuOf("Sweep the crumbs")).getByRole("menuitem", { name: "Change manager" })).toBeInTheDocument();
		});

		it("and an answer that comes while a menu is open waits for the next one", async () => {
			let answer!: () => void;
			const later = new Promise<void>((resolve) => { answer = resolve; });
			api.POST.mockImplementation(async () => { await later; return { data: { allowed: true }, response: { status: 200 } }; });
			api.CAN.mockImplementation(async () => { await later; return { data: { capabilities: ["spawn-manager"] }, response: { status: 200 } }; });
			await show();
			const menu = await menuOf("Search team");
			const before = menu.textContent;
			await act(async () => { answer(); await new Promise((resolve) => setTimeout(resolve, 0)); });
			expect(menu.textContent).toBe(before);
			await userEvent.keyboard("{Escape}");
			expect(await offers("Search team")).toEqual(["Change manager", "New task for this manager"]);
		});
	});

	describe("the list", () => {
		it("has the open sessions that can lead it, the orchestrator first, then managers, and marks the present one", async () => {
			await show();
			await openPicker("Confirm tax rounding");
			expect(choices()).toEqual([
				"store-9Orchestrator · Working",
				"Checkout releaseManager · WorkingCurrent",
				"Search teamManager · Working",
				"Update receipt copyWorker · Working",
				"Audit the footerWorker · Idle",
				"Rank exact matchesWorker · Working",
			]);
		});

		it("says how many sessions come along, and leaves out everybody below", async () => {
			await show();
			expect(await openPicker("Checkout release")).toHaveTextContent("Checkout release · 2 sessions come along");
			expect(choices().join()).not.toMatch(/Checkout release|Confirm tax|Update receipt/);
			await userEvent.keyboard("{Escape}");
			expect(await openPicker("Search team")).toHaveTextContent("Search team · 1 session comes along");
			await userEvent.keyboard("{Escape}");
			expect(await openPicker("Audit the footer")).not.toHaveTextContent("come");
		});

		it("adds the IDs of two with one name, and survives a loop in old data", async () => {
			await show([...team, session("twin", "Search team", "store-9"), session("a", "First of a loop", "b"), session("b", "Second of a loop", "a")]);
			await openPicker("Audit the footer");
			expect(choices()).toEqual(expect.arrayContaining(["Search teamManager · Working · search", "Search teamWorker · Working · twin", "First of a loopManager · Working"]));
			await userEvent.keyboard("{Escape}");
			await openPicker("First of a loop");
			expect(choices().join()).not.toContain("of a loop");
		});

		it("has only sessions of the same project on the same computer", async () => {
			await show(team, { remoteHosts: [box] }, [session("store-9", "Box lead", undefined, { kind: "orchestrator" }), session("audit", "Watch the oven", "store-9"), session("release", "Bakery release", "store-9")]);
			await openPicker("Watch the oven");
			expect(choices()).toEqual(["Box leadOrchestrator · WorkingCurrent", "Bakery releaseWorker · Working"]);
			await userEvent.click(choice("Bakery release"));
			expect(api.PUT).toHaveBeenCalledWith("box", "audit", "release");
			await waitFor(() => expect(outline().slice(-3)).toEqual(["    Box lead", "      Bakery release", "        Watch the oven"]));
			expect(outline()).toContain("      Audit the footer");
		});

		it("has both orchestrators first when two are open at once", async () => {
			await show([...team, session("store-12", "store-12", undefined, { kind: "orchestrator", createdAt: "2026-12-26T09:00:00Z" })]);
			await openPicker("Audit the footer");
			expect(choices().slice(0, 3)).toEqual(["store-9Orchestrator · WorkingCurrent", "store-12Orchestrator · Working", "Checkout releaseManager · Working"]);
		});

		it("goes away when its session closes meanwhile", async () => {
			await show();
			await openPicker("Audit the footer");
			stored.here = stored.here.map((each) => each.id === "audit" ? { ...each, ...closed } : each);
			await act(() => queryClient.invalidateQueries({ queryKey: workspaceQueryKey }));
			await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
			await waitFor(() => expect(screen.getAllByRole("treeitem")).toContain(document.activeElement));
			stored.here = team;
			await act(() => queryClient.invalidateQueries({ queryKey: workspaceQueryKey }));
			await waitFor(() => expect(screen.getByRole("treeitem", { name: /^Audit the footer/ })).toBeInTheDocument());
			expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		});

		it("is searched and chosen from with the keyboard", async () => {
			await show();
			await openPicker("Audit the footer");
			const field = within(picker()).getByRole("combobox", { name: "Search fleet" });
			await waitFor(() => expect(field).toHaveFocus());
			await userEvent.keyboard("nothing like it");
			expect(picker()).toHaveTextContent("No matches");
			await userEvent.clear(field);
			await userEvent.keyboard("manager working{ArrowDown}{Enter}");
			expect(api.PUT).toHaveBeenCalledWith(undefined, "audit", "search");
		});

		it("closes alone on Escape, back to the card or the button it came from", async () => {
			await show();
			await openPicker("Audit the footer");
			await userEvent.keyboard("{Escape}");
			await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
			await userEvent.click(card("Audit the footer"));
			const button = within(panel()).getByRole("button", { name: "Change manager" });
			await userEvent.click(button);
			await userEvent.keyboard("{Escape}");
			await waitFor(() => expect(button).toHaveFocus());
			expect(api.PUT).not.toHaveBeenCalled();
		});

		it("changes nothing when the present manager is chosen", async () => {
			await show();
			await move("Audit the footer", "store-9");
			await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
			expect(api.PUT).not.toHaveBeenCalled();
		});
	});

	describe("a choice", () => {
		it("made with a double-click leaves alone the card its second click lands on", async () => {
			await show();
			/** Presses and clicks, and says whether the press may take the keyboard. */
			const pressed = (at: HTMLElement, detail: number, clientX = 100) => {
				const takesKeyboard = fireEvent.mouseDown(at, { detail, clientX, clientY: 100 });
				fireEvent.click(at, { detail, clientX, clientY: 100 });
				return takesKeyboard;
			};
			await openPicker("Audit the footer");
			// While the list stays open, both clicks count.
			pressed(within(picker()).getByRole("combobox"), 1);
			pressed(choice("Checkout release"), 2);
			await waitFor(() => expect(panel()).toHaveTextContent("Reports to Checkout release"));

			await openPicker("Audit the footer");
			pressed(choice("Search team"), 1);
			await waitFor(() => expect(panel()).toHaveTextContent("Reports to Search team"));
			expect(pressed(card("Update receipt copy"), 2)).toBe(false);
			fireEvent.doubleClick(card("Update receipt copy"), { detail: 2, clientX: 100, clientY: 100 });
			expect(within(panel()).getByRole("heading", { name: "Audit the footer" })).toBeInTheDocument();

			// A click of its own counts, right after the list closed too: a new one, or one further away.
			for (const [title, detail, clientX] of [["Update receipt copy", 1, 100], ["Rank exact matches", 2, 140]] as const) {
				await openPicker("Audit the footer");
				pressed(choice("Search team"), 1);
				expect(pressed(card(title), detail, clientX)).toBe(true);
				expect(within(panel()).getByRole("heading", { name: title })).toBeInTheDocument();
			}
		});

		it("moves the card to the end of the new team, opens its details and keeps the keyboard on it", async () => {
			await show();
			await move("Audit the footer", "Checkout release");
			await waitFor(() => expect(outline().slice(2, 7)).toEqual(["    store-9", "      Checkout release", "        Confirm tax rounding", "        Update receipt copy", "        Audit the footer"]));
			await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
			expect(panel()).toHaveTextContent("Reports to Checkout release");
			expect(panel()).toHaveTextContent("Spawned by Orchestrator · store-9");
			expect(screen.getByText("Moved to Checkout release").closest("[role=status]")).toBeInTheDocument();
		});

		it("brings a whole team along", async () => {
			await show();
			await move("Checkout release", "Search team");
			await waitFor(() => expect(outline().slice(-3)).toEqual(["        Checkout release", "          Confirm tax rounding", "          Update receipt copy"]));
			expect(api.PUT).toHaveBeenCalledTimes(1);
		});

		it("moves no card in My layout, also for a whole team, only the team's own lines", async () => {
			vi.spyOn(Element.prototype, "clientWidth", "get").mockReturnValue(1200);
			vi.spyOn(Element.prototype, "clientHeight", "get").mockReturnValue(700);
			await show();
			act(() => card("Update receipt copy").focus());
			fireEvent.keyDown(card("Update receipt copy"), { key: "ArrowDown", shiftKey: true });
			const places = () => Object.fromEntries(screen.getAllByRole("treeitem").map((item) => [item.getAttribute("title"), [item.style.left, item.style.top]]));
			const lines = () => [...document.querySelectorAll(".fleet-canvas-connectors path:first-child")].map((line) => line.getAttribute("d"));
			const [placesBefore, linesBefore] = [places(), lines()];
			await move("Checkout release", "Search team");
			await waitFor(() => expect(card("Checkout release")).toHaveAttribute("aria-level", "5"));
			expect(card("Confirm tax rounding")).toHaveAttribute("aria-level", "6");
			expect(places()).toEqual(placesBefore);
			// Its line now comes from Search team. The two inside the team may take another way; the other five stay.
			expect(lines()).toHaveLength(8);
			expect(lines()).not.toEqual(linesBefore);
			expect(lines().filter((line) => linesBefore.includes(line)).length).toBeGreaterThanOrEqual(5);
		});

		it("of who started it sends no manager, and names an orchestrator as details do", async () => {
			await show(team.map((each) => each.id === "audit" ? { ...each, managerSessionId: "release" } : each));
			await move("Audit the footer", "store-9");
			expect(api.PUT).toHaveBeenCalledWith(undefined, "audit", null);
			expect(await screen.findByText("Moved to Orchestrator · store-9")).toBeInTheDocument();
		});

		it("works for a session nobody started", async () => {
			await show([...team, session("alone", "Old check-in")]);
			await move("Old check-in", "Search team");
			await waitFor(() => expect(outline()).toContain("        Old check-in"));
			await userEvent.click(screen.getByRole("button", { name: "Undo" }));
			await waitFor(() => expect(outline()).toContain("    Old check-in"));
			expect(api.PUT).toHaveBeenLastCalledWith(undefined, "alone", null);
		});

		it("opens a folded team to show the card in it", async () => {
			const crew = Array.from({ length: 12 }, (_, index) => session(`crew-${index}`, `Crew ${index}`, "release"));
			await show([...team, ...crew]);
			expect(card("Checkout release")).toHaveAttribute("aria-expanded", "false");
			await userEvent.click(card("Audit the footer"));
			await userEvent.click(within(panel()).getByRole("button", { name: "Change manager" }));
			await userEvent.click(choice("Checkout release"));
			await waitFor(() => expect(card("Checkout release")).toHaveAttribute("aria-expanded", "true"));
			await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
			expect(card("Audit the footer")).toHaveAttribute("aria-level", "5");
		});

		it("out of the focused team leaves the keyboard on a card of that team", async () => {
			await show();
			await userEvent.click(card("Checkout release"));
			await userEvent.click(within(panel()).getByRole("button", { name: "Focus team" }));
			await move("Confirm tax rounding", "Search team");
			expect(await screen.findByText("Moved to Search team")).toBeInTheDocument();
			await waitFor(() => expect(screen.queryByRole("treeitem", { name: /^Confirm tax/ })).not.toBeInTheDocument());
			await waitFor(() => expect(screen.getAllByRole("treeitem")).toContain(document.activeElement));
		});

		it.each(["By status", "Team list"])("keeps the keyboard on the session in %s", async (list) => {
			await show();
			fireEvent.contextMenu(screen.getByRole("tree"));
			await userEvent.click(within(await screen.findByRole("menu", { name: "Fleet options" })).getByRole("menuitem", { name: /^Group sessions/ }));
			await userEvent.click(within(await screen.findByRole("menu", { name: /^Group sessions/ })).getByRole("menuitemradio", { name: list }));
			const entry = () => screen.getAllByRole("button", { name: /^Audit the footer/ })[0]!;
			fireEvent.contextMenu(entry());
			await userEvent.click(within(await screen.findByRole("menu", { name: "Fleet options" })).getByRole("menuitem", { name: "Change manager" }));
			await userEvent.click(choice("Checkout release"));
			await waitFor(() => expect(panel()).toHaveTextContent("Reports to Checkout release"));
			await waitFor(() => expect(entry()).toHaveFocus());
		});

		it("does not take the keyboard from somebody who went on", async () => {
			let answer!: () => void;
			const answered = api.PUT.getMockImplementation()!;
			api.PUT.mockImplementationOnce(async (...call: unknown[]) => {
				await new Promise<void>((resolve) => { answer = resolve; });
				return answered(...call) as Promise<Answer>;
			});
			await show();
			await move("Audit the footer", "Checkout release");
			await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
			act(() => screen.getByRole("textbox", { name: "Elsewhere" }).focus());
			await act(async () => answer());
			await waitFor(() => expect(outline()).toContain("        Audit the footer"));
			expect(screen.getByRole("textbox", { name: "Elsewhere" })).toHaveFocus();
			expect(screen.queryByRole("complementary", { name: "Session details" })).not.toBeInTheDocument();
		});

		it("still takes the keyboard when a press left it on the empty map meanwhile", async () => {
			let answer!: () => void;
			const answered = api.PUT.getMockImplementation()!;
			api.PUT.mockImplementationOnce(async (...call: unknown[]) => {
				await new Promise<void>((resolve) => { answer = resolve; });
				return answered(...call) as Promise<Answer>;
			});
			await show();
			await move("Audit the footer", "Checkout release");
			await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
			act(() => screen.getByRole("tree").focus());
			expect(card("Audit the footer")).not.toHaveFocus();
			await act(async () => answer());
			await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
		});

		it("cannot be followed by another one for that session until the answer is known", async () => {
			let answer!: () => void;
			api.PUT.mockImplementationOnce(() => new Promise((_, reject) => { answer = () => reject(new TypeError("Failed to fetch")); }));
			api.GET.mockImplementation(async () => ({ data: { session: { id: "audit", managerSessionId: "release" } }, response: { status: 200 } }));
			await show();
			await userEvent.click(card("Audit the footer"));
			const button = () => within(panel()).getByRole("button", { name: "Change manager" });
			await userEvent.click(button());
			await userEvent.click(choice("Checkout release"));
			await waitFor(() => expect(button()).toHaveAttribute("aria-disabled", "true"));
			await waitFor(() => expect(button()).toHaveFocus());
			await userEvent.keyboard("{Enter}");
			expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
			expect(within(await menuOf("Audit the footer")).getByRole("menuitem", { name: "Change manager" })).toHaveAttribute("aria-disabled", "true");
			await userEvent.keyboard("{Escape}");
			expect(within(await menuOf("Search team")).getByRole("menuitem", { name: "Change manager" })).not.toHaveAttribute("aria-disabled");
			await userEvent.keyboard("{Escape}");
			give("here", "audit", "release");
			await act(async () => answer());
			expect(await screen.findByText("Moved to Checkout release")).toBeInTheDocument();
			await waitFor(() => expect(button()).not.toHaveAttribute("aria-disabled", "true"));
		});

		it("that is refused leaves every card in place and says so as an alert", async () => {
			api.PUT.mockResolvedValue({ error: { code: "MANAGER_LOOP", message: "Internal words" }, response: { status: 409 } });
			await show();
			const before = outline();
			await move("Audit the footer", "Checkout release");
			expect(await screen.findByRole("alert")).toHaveTextContent("Could not change the manager. Nothing moved.");
			expect(outline()).toEqual(before);
			expect(document.body).not.toHaveTextContent("Internal words");
		});
	});

	describe("Undo", () => {
		it.each(["Undo", "Undo and reconnect", "move back"])("orders remote siblings during and after a slow read on %s", async (action) => {
			const update = await show([], { remoteHosts: [box] }, team);
			const tax = "Confirm tax rounding";
			const copy = "Update receipt copy";
			const manual = action === "move back";
			const siblings = manual ? [copy, tax] : [tax, copy];
			const map = () => outline().map((name) => name.trim()).filter((name) => [tax, copy, "Search team"].includes(name));
			expect(map()).toEqual([tax, copy, "Search team"]);
			if (manual) update({ pending: true });
			await move(tax, "Search team");
			await waitFor(() => expect(map()).toEqual([copy, "Search team", tax]));
			if (manual) await move(tax, "Checkout release");
			else {
				update({ pending: true });
				await userEvent.click(await screen.findByRole("button", { name: "Undo" }));
			}
			await waitFor(() => expect(map()).toEqual([...siblings, "Search team"]));
			fireEvent.contextMenu(screen.getByRole("tree"));
			await userEvent.click(within(await screen.findByRole("menu", { name: "Fleet options" })).getByRole("menuitem", { name: /^Group sessions/ }));
			await userEvent.click(within(await screen.findByRole("menu", { name: /^Group sessions/ })).getByRole("menuitemradio", { name: "Team list" }));
			const list = () => screen.getAllByRole("button", { name: /^(Confirm tax rounding|Update receipt copy)/ })
				.filter((button) => button.hasAttribute("aria-pressed")).map((button) => button.textContent);
			expect(list()).toEqual(siblings.map((name) => expect.stringContaining(name)));
			if (action === "Undo and reconnect") update({ remoteHosts: [{ ...box, status: "offline" }] });
			update({ pending: false });
			expect(list()).toEqual(siblings.map((name) => expect.stringContaining(name)));
			fireEvent.contextMenu(screen.getAllByRole("button", { name: /^Confirm tax rounding/ })[0]!);
			await userEvent.click(within(await screen.findByRole("menu", { name: "Fleet options" })).getByRole("menuitem", { name: /^Group sessions/ }));
			await userEvent.click(within(await screen.findByRole("menu", { name: /^Group sessions/ })).getByRole("menuitemradio", { name: "By manager" }));
			expect(map()).toEqual([...siblings, "Search team"]);
		});

		it("puts a worker before its original sibling on the map and in Team list", async () => {
			await show();
			const before = outline();
			await move("Confirm tax rounding", "Search team");
			await userEvent.click(await screen.findByRole("button", { name: "Undo" }));
			await waitFor(() => expect(outline()).toEqual(before));
			fireEvent.contextMenu(screen.getByRole("tree"));
			await userEvent.click(within(await screen.findByRole("menu", { name: "Fleet options" })).getByRole("menuitem", { name: /^Group sessions/ }));
			await userEvent.click(within(await screen.findByRole("menu", { name: /^Group sessions/ })).getByRole("menuitemradio", { name: "Team list" }));
			const entries = screen.getAllByRole("button", { name: /^(Confirm tax rounding|Update receipt copy)/ }).filter((button) => button.hasAttribute("aria-pressed"));
			expect(entries.map((button) => button.textContent)).toEqual([expect.stringContaining("Confirm tax rounding"), expect.stringContaining("Update receipt copy")]);
		});

		it("puts the card back, with the keyboard on it", async () => {
			await show();
			const before = outline();
			await move("Audit the footer", "Checkout release");
			await userEvent.click(await screen.findByRole("button", { name: "Undo" }));
			await waitFor(() => expect(outline()).toEqual(before));
			await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
			expect(screen.queryByRole("button", { name: "Undo" })).not.toBeInTheDocument();
		});

		it("that the service refuses, as when the old manager has closed, moves nothing", async () => {
			await show();
			await move("Confirm tax rounding", "Search team");
			await waitFor(() => expect(outline().slice(-1)).toEqual(["        Confirm tax rounding"]));
			const moved = outline();
			api.PUT.mockResolvedValue({ error: { code: "MANAGER_CLOSED" }, response: { status: 409 } });
			await userEvent.click(screen.getByRole("button", { name: "Undo" }));
			expect(await screen.findByRole("alert")).toHaveTextContent("Could not change the manager. Nothing moved.");
			expect(outline()).toEqual(moved);
		});

		it("still works after Fleet was left, and coming back does not jump to the card", async () => {
			const update = await show();
			await move("Audit the footer", "Checkout release");
			await screen.findByRole("button", { name: "Undo" });
			update({ open: false });
			await userEvent.click(screen.getByRole("button", { name: "Undo" }));
			await waitFor(() => expect(api.PUT).toHaveBeenLastCalledWith(undefined, "audit", null));
			update({ open: true });
			expect(outline()).toContain("      Audit the footer");
			expect(screen.queryByRole("complementary", { name: "Session details" })).not.toBeInTheDocument();
		});
	});

	it("follows a change made in another window without a click", async () => {
		await show();
		give("here", "audit", "release");
		await act(() => queryClient.invalidateQueries({ queryKey: workspaceQueryKey }));
		await waitFor(() => expect(outline()).toContain("        Audit the footer"));
		expect(document.body).toHaveFocus();
	});
});

describe("New task for this manager", () => {
	const entry = "New task for this manager";
	const can = { data: { capabilities: ["automation-authored", "spawn-manager"] }, response: { status: 200 } };
	beforeEach(() => { api.CAN.mockResolvedValue(can); });
	const offered = async (name: string) => {
		const found = within(await menuOf(name)).queryByRole("menuitem", { name: entry }) !== null;
		await userEvent.keyboard("{Escape}");
		return found;
	};

	it("stands after Change manager in a manager's menu, by right-click and by Shift+F10, and opens New task for it", async () => {
		await show();
		const menu = await menuOf("Checkout release");
		expect(menu.textContent).toMatch(/^Checkout releaseChange managerNew task for this managerArchive sessionSearch fleet/);
		await userEvent.click(within(menu).getByRole("menuitem", { name: entry }));
		expect(useUiStore.getState().newTaskRequest).toMatchObject({ projectId: "store", hostId: undefined, managerId: "release" });

		act(() => card("Search team").focus());
		fireEvent.keyDown(card("Search team"), { key: "F10", shiftKey: true });
		expect(await screen.findByRole("menuitem", { name: entry })).toBeInTheDocument();
		await userEvent.keyboard("{ArrowDown}{Enter}");
		expect(useUiStore.getState().newTaskRequest).toMatchObject({ projectId: "store", hostId: undefined, managerId: "search" });
	});

	it("is for managers only", async () => {
		await show();
		expect(await offered("Checkout release")).toBe(true);
		expect(await offered("store-9")).toBe(false);
		expect(await offered("Audit the footer")).toBe(false);
	});

	it.each([
		["a manager that has closed", closed],
		["a manager in Cloud", { cloud: { orgId: "org" } as WorkspaceSession["cloud"] }],
	])("is not for %s", async (_, overrides) => {
		await show(team.map((each) => each.id === "release" ? { ...each, ...overrides } : each));
		expect(await offered("Checkout release")).toBe(false);
	});

	it("needs no right to change managers", async () => {
		api.POST.mockResolvedValue({ data: { allowed: false }, response: { status: 200 } });
		await show();
		expect((await menuOf("Checkout release")).textContent).toMatch(/^Checkout releaseNew task for this managerArchive sessionSearch fleet/);
	});

	it.each([
		["an older service", "connected", { data: { capabilities: ["automation-authored"] }, response: { status: 200 } }],
		["a service without that call", "connected", { error: { code: "ROUTE_NOT_FOUND" }, response: { status: 404 } }],
		["a computer that cannot be reached", "offline", can],
	] as const)("is not on %s, and still on this one", async (_, status, answer) => {
		api.CAN.mockImplementation(async (hostId?: string) => hostId ? answer : can);
		await show(team, { remoteHosts: [{ ...box, status }] }, [session("bake", "Bakery release"), session("oven", "Watch the oven", "bake")]);
		expect(await offered("Bakery release")).toBe(false);
		expect(await offered("Checkout release")).toBe(true);
	});

	it("opens on the manager's own computer", async () => {
		await show(team, { remoteHosts: [box] }, [session("bake", "Bakery release"), session("oven", "Watch the oven", "bake")]);
		await userEvent.click(within(await menuOf("Bakery release")).getByRole("menuitem", { name: entry }));
		expect(useUiStore.getState().newTaskRequest).toMatchObject({ projectId: "store", hostId: "box", managerId: "bake" });
	});

	it("asks each computer once, however many projects and managers it has", async () => {
		await show(team, { remoteHosts: [box] }, [session("bake", "Bakery release"), session("oven", "Watch the oven", "bake")]);
		await userEvent.click(card("Checkout release"));
		expect(api.CAN.mock.calls).toEqual([[undefined], ["box"]]);
	});
});

describe("Archive session", () => {
	const entry = (menu: HTMLElement) => within(menu).queryByRole("menuitem", { name: "Archive session" });
	const question = () => screen.findByRole("dialog", { name: "Are you sure you want to archive this session?" });
	const confirm = async () => userEvent.click(within(await question()).getByRole("button", { name: "Confirm, archive session" }));
	const archive = async (name: string) => {
		await userEvent.click(entry(await menuOf(name))!);
		return question();
	};
	/** What the menu holds above the map's own options, with its lines. */
	const blockOf = (menu: HTMLElement) => {
		const rows = [...menu.children].map((row) => row.getAttribute("role") === "separator" ? "-" : row.textContent);
		return rows.slice(0, rows.indexOf("Search fleet"));
	};
	const changed = (id: string, change: Overrides) => team.map((each) => each.id === id ? { ...each, ...change } : each);
	const showArchived = async () => {
		fireEvent.contextMenu(screen.getByRole("tree"));
		await userEvent.click(within(await screen.findByRole("menu", { name: "Fleet options" })).getByRole("menuitemcheckbox", { name: "Show archived" }));
	};

	it("is last in a session's part of the menu, under a line, by right-click and by the keyboard", async () => {
		await show();
		expect(blockOf(await menuOf("Audit the footer"))).toEqual(["Audit the footer", "Change manager", "-", "Archive session", "-"]);
		await userEvent.keyboard("{Escape}");
		for (const key of [{ key: "F10", shiftKey: true }, { key: "ContextMenu" }]) {
			act(() => card("Search team").focus());
			fireEvent.keyDown(card("Search team"), key);
			expect(entry(await screen.findByRole("menu", { name: "Fleet options" }))).toBeInTheDocument();
			await userEvent.keyboard("{Escape}");
		}
	});

	it("stands alone for a session that can neither change manager nor take a task", async () => {
		await show(changed("audit", { cloud: { orgId: "org" } }));
		expect(blockOf(await menuOf("Audit the footer"))).toEqual(["Audit the footer", "Archive session", "-"]);
	});

	it("is in the menu of both lists", async () => {
		await show();
		for (const list of ["By status", "Team list"]) {
			fireEvent.contextMenu(screen.queryByRole("tree") ?? screen.getAllByRole("button", { name: /^Audit the footer/ })[0]!);
			await userEvent.click(within(await screen.findByRole("menu", { name: "Fleet options" })).getByRole("menuitem", { name: /^Group sessions/ }));
			await userEvent.click(within(await screen.findByRole("menu", { name: /^Group sessions/ })).getByRole("menuitemradio", { name: list }));
			fireEvent.contextMenu(screen.getAllByRole("button", { name: /^Audit the footer/ })[0]!);
			expect(entry(await screen.findByRole("menu", { name: "Fleet options" }))).toBeInTheDocument();
			await userEvent.keyboard("{Escape}");
		}
	});

	it.each([
		["an orchestrator", "store-9", team],
		["an archived session", "Checkout release", changed("release", closed)],
		["a session shared with this person as a guest", "Audit the footer", changed("audit", { cloud: { orgId: "org", shared: true } })],
	])("is not there for %s", async (_, name, sessions) => {
		await show(sessions);
		expect(blockOf(await menuOf(name))).toEqual([]);
	});

	it("is not there for a session on a computer that cannot be reached", async () => {
		await show(team, { remoteHosts: [{ ...box, status: "offline" }] }, [session("oven", "Watch the oven")]);
		expect(blockOf(await menuOf("Watch the oven"))).toEqual([]);
	});

	it("archives after the confirmation only, and leaves the keyboard on the map", async () => {
		await show(team, { archiveFailureToast: true });
		await archive("Audit the footer");
		expect(api.KILL).not.toHaveBeenCalled();
		await confirm();
		await waitFor(() => expect(outline()).not.toContain("      Audit the footer"));
		expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
		expect(api.KILL.mock.calls).toEqual([[undefined, "audit", undefined]]);
		expect(useUiStore.getState().globalToasts).toEqual([]);
		await waitFor(() => expect(screen.getAllByRole("treeitem")).toContain(document.activeElement));
	});

	it("starts on Cancel, so a repeated Enter archives nothing", async () => {
		await show(changed("audit", { cloud: { orgId: "org" } }));
		act(() => card("Audit the footer").focus());
		fireEvent.keyDown(card("Audit the footer"), { key: "F10", shiftKey: true });
		await waitFor(() => expect(entry(screen.getByRole("menu", { name: "Fleet options" }))).toHaveFocus());
		await userEvent.keyboard("{Enter}");
		expect(within(await question()).getByRole("button", { name: "Cancel" })).toHaveFocus();
		await userEvent.keyboard("{Enter}");
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		expect(card("Audit the footer")).toHaveFocus();
		expect(api.KILL).not.toHaveBeenCalled();
	});

	it("keeps the keyboard on a card that stays as Archived", async () => {
		await show();
		await showArchived();
		await archive("Audit the footer");
		await confirm();
		await waitFor(() => expect(card("Audit the footer")).toHaveAccessibleName(/Archived/));
		await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
	});

	it.each(["Cancel", "Escape"])("sends nothing on %s, and the keyboard returns to the card", async (way) => {
		await show();
		const dialog = await archive("Audit the footer");
		if (way === "Escape") await userEvent.keyboard("{Escape}");
		else await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		await waitFor(() => expect(card("Audit the footer")).toHaveFocus());
		expect(api.KILL).not.toHaveBeenCalled();
	});

	it("archives on the session's own computer, not one with the same ID here", async () => {
		await show(team, { remoteHosts: [box] }, [session("audit", "Watch the oven")]);
		await archive("Watch the oven");
		await confirm();
		await waitFor(() => expect(outline().join()).not.toContain("Watch the oven"));
		expect(api.KILL.mock.calls).toEqual([["box", "audit", undefined]]);
		expect(outline()).toContain("      Audit the footer");
	});

	it.each([
		["says so with the reason where the page has no archive message of its own", true],
		["leaves it to the page's own message", false],
	])("that is refused brings the card back and %s", async (_, archiveFailureToast) => {
		api.KILL.mockResolvedValue({ error: { code: "INTERNAL", message: "The service is shutting down." }, response: { status: 500 } });
		await show(team, { archiveFailureToast });
		await archive("Audit the footer");
		await confirm();
		await waitFor(() => expect(queryClient.isMutating()).toBe(0));
		await waitFor(() => expect(card("Audit the footer")).toBeInTheDocument());
		expect(useUiStore.getState().globalToasts.map(({ title, body, tone }) => ({ title, body, tone }))).toEqual(archiveFailureToast
			? [{ title: "Could not archive Audit the footer", body: "The service is shutting down.", tone: "error" }]
			: []);
	});

	it.each([
		["computer", "box", [lead, session("crumbs", "Sweep the crumbs", "oven", { parentHostId: "box" })], [session("oven", "Watch the oven")]],
		["project", LOCAL_HOST, [session("oven", "Watch the oven"), session("crumbs", "Sweep the crumbs", "oven", { workspaceId: "docs", workspaceName: "Docs" })], []],
	] as const)("that is refused says so on a project's board only for a session of another %s, which the board's own message leaves out", async (_, machineId, here, there) => {
		api.KILL.mockResolvedValue({ error: { code: "INTERNAL", message: "The service is shutting down." }, response: { status: 500 } });
		await show([...here], { remoteHosts: [box], scope: { projectId: "store", machineId } }, [...there]);
		await archive("Sweep the crumbs");
		await confirm();
		await waitFor(() => expect(useUiStore.getState().globalToasts.map(({ title, body }) => ({ title, body }))).toEqual([
			{ title: "Could not archive Sweep the crumbs", body: "The service is shutting down." },
		]));

		act(() => useUiStore.setState({ globalToasts: [] }));
		await archive("Watch the oven");
		await confirm();
		await waitFor(() => expect(api.KILL).toHaveBeenCalledTimes(2));
		await waitFor(() => expect(queryClient.isMutating()).toBe(0));
		expect(card("Watch the oven")).toBeInTheDocument();
		expect(useUiStore.getState().globalToasts).toEqual([]);
	});

	it("asks no more once the session was archived elsewhere", async () => {
		await show();
		await archive("Audit the footer");
		stored.here = changed("audit", closed);
		await act(() => queryClient.invalidateQueries({ queryKey: workspaceQueryKey }));
		await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
		await waitFor(() => expect(screen.getAllByRole("treeitem")).toContain(document.activeElement));
		expect(api.KILL).not.toHaveBeenCalled();
	});
});
