import { fleetSessionKey } from "@aoagents/product-ui";
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { FleetReturn } from "../hooks/useOpenFleetSession";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { LOCAL_HOST } from "../lib/hosts";
import type { WorkspaceSession, WorkspaceSummary } from "../types/workspace";
import { FleetOverview } from "./FleetOverview";

type Overrides = Partial<WorkspaceSession>;

const session = (id: string, title: string, status: WorkspaceSession["status"], parentSessionId?: string, overrides: Overrides = {}): WorkspaceSession => ({
	id,
	workspaceId: "storefront",
	workspaceName: "Storefront",
	title,
	provider: "codex",
	kind: "worker",
	status,
	updatedAt: "2026-12-27T12:00:00Z",
	prs: [],
	parentSessionId,
	...overrides,
});
const workspace = (sessions: WorkspaceSession[], overrides: Partial<WorkspaceSummary> = {}): WorkspaceSummary =>
	({ id: "storefront", name: "Storefront", path: "/code/storefront", sessions, ...overrides });

const storefront = [
	session("lead", "Storefront lead", "working", undefined, { kind: "orchestrator" }),
	session("release", "Checkout release", "working", "lead"),
	session("retries", "Check payment retries", "working", "release"),
	session("tax", "Confirm tax rounding", "needs_input", "release"),
	session("reporting", "Receipts & reporting", "working", "lead"),
	session("copy", "Update receipt copy", "review_pending", "reporting"),
	session("audit", "Audit the footer", "working", "lead"),
	session("alone", "Old check-in", "idle"),
];
const scope = { projectId: "storefront", machineId: LOCAL_HOST };
const keyOf = (id: string) => fleetSessionKey("storefront", LOCAL_HOST, id);

let room = 1200;
let resized: ResizeObserverCallback[] = [];
const resizeTo = (width: number) => {
	room = width;
	act(() => resized.forEach((callback) => callback([], {} as ResizeObserver)));
};

const fleet = () => screen.getByRole("region", { name: "Session fleet" });
const details = () => screen.queryByRole("complementary", { name: "Session details" });
const picked = () => details() && within(details()!).getByRole("heading", { level: 2 }).textContent;
const headings = () => within(fleet()).getAllByRole("heading", { level: 3 }).filter((heading) => !details()?.contains(heading));
const entry = (name: string) => screen.getAllByRole("button", { name: new RegExp(`^${name}`) }).find((button) => button.hasAttribute("aria-pressed"))!;
const path = () => within(details()!).queryByRole("navigation", { name: "Breadcrumb" });
const steps = () => path() && within(path()!).getAllByRole("listitem").map((step) => step.textContent);
/** Each heading with the workers listed under it. */
const teams = () => headings().map((heading) => [
	heading.querySelector(".font-medium")?.textContent ?? heading.textContent,
	[...heading.closest("section")!.querySelectorAll("li .font-medium")].map((title) => title.textContent),
]);

async function openMenu() {
	fireEvent.contextMenu(screen.queryByRole("tree") ?? headings()[0] ?? screen.getByText("No matches"));
	return screen.findByRole("menu", { name: "Fleet options" });
}
async function choose(menu: RegExp, choice: RegExp) {
	await userEvent.click(within(await openMenu()).getByRole("menuitem", { name: menu }));
	await userEvent.click(within(await screen.findByRole("menu", { name: menu })).getByRole("menuitemradio", { name: choice }));
}
const chooseTeamList = () => choose(/^Group sessions/, /^Team list$/);
async function search(text: string) {
	await userEvent.click(within(await openMenu()).getByRole("menuitem", { name: "Search fleet" }));
	await userEvent.type(screen.getByRole("searchbox", { name: "Search fleet" }), text);
}

const show = (props: Partial<Parameters<typeof FleetOverview>[0]> = {}) => {
	const view = (more: typeof props = {}) => <FleetOverview localWorkspaces={[workspace(storefront)]} onOpen={vi.fn()} scope={scope} {...props} {...more} />;
	const { rerender } = render(view());
	return { rerender: (more: typeof props) => rerender(view(more)) };
};

describe("Team list", () => {
	beforeEach(() => {
		room = 1200;
		resized = [];
		vi.spyOn(Element.prototype, "clientWidth", "get").mockImplementation(() => room);
		vi.stubGlobal("ResizeObserver", class {
			constructor(callback: ResizeObserverCallback) {
				resized.push(callback);
			}
			observe() {}
			unobserve() {}
			disconnect() {}
		});
	});
	afterEach(() => {
		vi.restoreAllMocks();
		vi.unstubAllGlobals();
		window.localStorage.clear();
	});

	it("is the third way to group, and lists every worker once: under its manager, right under the lead, or without a manager", async () => {
		show();
		await userEvent.click(within(await openMenu()).getByRole("menuitem", { name: /^Group sessions/ }));
		const choices = await screen.findByRole("menu", { name: /^Group sessions/ });
		expect(within(choices).getAllByRole("menuitemradio").map((choice) => choice.textContent)).toEqual(["By manager", "By status", "Team list"]);
		await userEvent.click(within(choices).getByRole("menuitemradio", { name: "Team list" }));

		expect(teams()).toEqual([
			["Storefront lead", ["Audit the footer"]],
			["Checkout release", ["Confirm tax rounding", "Check payment retries"]],
			["Receipts & reporting", ["Update receipt copy"]],
			["No manager · 1", ["Old check-in"]],
		]);
		expect(entry("Checkout release")).toHaveTextContent("Manager · Reports to Storefront lead · Working");
		expect(entry("Confirm tax rounding")).toHaveTextContent(/Worker · Input needed$/);
		expect(headings()[0]!.closest("section")!.previousElementSibling).toHaveTextContent(/^This computer$/);
	});

	it("opens on all teams with the first worker that needs the person beside it, and stays there when that worker is answered", async () => {
		const { rerender } = show();
		await chooseTeamList();
		expect(picked()).toBe("Confirm tax rounding");
		expect(entry("Confirm tax rounding")).toHaveAttribute("aria-pressed", "true");
		expect(entry("Confirm tax rounding")).toHaveAttribute("tabindex", "0");
		expect(screen.queryByRole("button", { name: "All teams" })).not.toBeInTheDocument();
		expect(within(details()!).getByText("4 of 8")).toBeInTheDocument();

		const answered = storefront.map((item): WorkspaceSession => item.id === "tax" ? { ...item, status: "working" } : item.id === "copy" ? { ...item, status: "needs_input" } : item);
		rerender({ localWorkspaces: [workspace(answered)] });
		expect(picked()).toBe("Confirm tax rounding");
	});

	it.each([
		["the first worker when nobody needs the person", storefront.map((item): WorkspaceSession => ({ ...item, status: "working" })), "Audit the footer"],
		["a manager that needs the person when no worker does", storefront.map((item): WorkspaceSession => ({ ...item, status: item.id === "reporting" ? "needs_input" : "working" })), "Receipts & reporting"],
		["the lead when it is alone", storefront.slice(0, 1), "Storefront lead"],
	])("opens on %s", async (_, sessions, title) => {
		show({ localWorkspaces: [workspace(sessions)] });
		await chooseTeamList();
		expect(picked()).toBe(title);
	});

	it("keeps details open beside the list, and leaves the map as it was when the person goes back", async () => {
		show();
		await chooseTeamList();
		expect(within(details()!).queryByRole("button", { name: "Close details" })).not.toBeInTheDocument();
		await userEvent.click(entry("Update receipt copy"));
		await userEvent.click(entry("Update receipt copy"));
		expect(picked()).toBe("Update receipt copy");
		await userEvent.keyboard("{Escape}");
		expect(picked()).toBe("Update receipt copy");
		act(() => within(details()!).getByRole("button", { name: /^Open session/ }).focus());
		await userEvent.keyboard("{Escape}");
		expect(picked()).toBe("Update receipt copy");
	});

	it("does not carry the session it opened on to the map", async () => {
		show();
		await chooseTeamList();
		expect(picked()).toBe("Confirm tax rounding");
		await choose(/^Group sessions/, /^By manager$/);
		expect(details()).not.toBeInTheDocument();
	});

	it("leaves the map's stacks closed over the session it opened on", async () => {
		const crew = Array.from({ length: 5 }, (_, index) => session(`crew-${index}`, `Crew ${index + 1}`, "working", "lead"));
		show({ localWorkspaces: [workspace([storefront[0]!, ...crew])] });
		await chooseTeamList();
		expect(picked()).toBe("Crew 1");
		await choose(/^Group sessions/, /^By manager$/);
		expect(screen.getByRole("treeitem", { name: "5 Working" })).toHaveAttribute("aria-expanded", "false");
	});

	it("shows the session picked on the map", async () => {
		show();
		await userEvent.click(screen.getByRole("treeitem", { name: /^Check payment retries/ }));
		await chooseTeamList();
		expect(picked()).toBe("Check payment retries");
	});

	it("steps through the teams in the order they are drawn, managers included", async () => {
		show();
		await chooseTeamList();
		const order = [picked()];
		for (let step = 0; step < 4; step++) {
			await userEvent.click(screen.getByRole("button", { name: "Next result" }));
			order.push(picked());
		}
		expect(order).toEqual(["Confirm tax rounding", "Check payment retries", "Receipts & reporting", "Update receipt copy", "Old check-in"]);
		expect(screen.getByRole("button", { name: "Next result" })).toBeDisabled();
		expect(within(details()!).getByRole("heading", { level: 2 })).toHaveFocus();
	});

	it("moves with the arrow keys over managers and workers alike, opens with Enter and comes back to Team list", async () => {
		const onOpen = vi.fn();
		show({ onOpen });
		await chooseTeamList();
		act(() => entry("Storefront lead").focus());
		for (const name of ["Audit the footer", "Checkout release", "Confirm tax rounding"]) {
			await userEvent.keyboard("{ArrowDown}");
			expect(entry(name)).toHaveFocus();
		}
		await userEvent.keyboard("{Enter}");
		const origin = onOpen.mock.lastCall![2] as FleetReturn;
		expect(origin).toMatchObject({ targetKey: keyOf("tax"), groupBy: "team" });
	});

	it("shows the same list again on the way back from a chat", () => {
		show({ returnTo: { targetKey: keyOf("copy"), query: "", groupBy: "team", layout: "down", showArchived: false } });
		expect(teams()).toHaveLength(4);
		expect(picked()).toBe("Update receipt copy");
		expect(entry("Update receipt copy")).toHaveFocus();
	});

	it("shortens to one team, a status or a search, with a match beside it, and brings the picked session back after", async () => {
		show();
		await chooseTeamList();
		await userEvent.click(entry("Audit the footer"));
		await choose(/^Focus a team/, /^Receipts & reporting$/);
		// The lead only leads to the team, so it is drawn but not counted.
		expect(teams()).toEqual([["Storefront lead", []], ["Receipts & reporting", ["Update receipt copy"]]]);
		expect(picked()).toBe("Update receipt copy");
		expect(within(details()!).getByText("2 of 2")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "All teams" }));
		expect(picked()).toBe("Audit the footer");

		await choose(/^Statuses/, /^Needs you/);
		expect(teams()).toEqual([["Storefront lead", []], ["Checkout release", ["Confirm tax rounding"]]]);
		expect(picked()).toBe("Confirm tax rounding");
		await userEvent.keyboard("{Escape}");
		expect(teams()).toHaveLength(4);

		await search("check-in");
		await waitFor(() => expect(teams()).toEqual([["No manager · 1", ["Old check-in"]]]));
		expect(picked()).toBe("Old check-in");
		await userEvent.clear(screen.getByRole("searchbox", { name: "Search fleet" }));
		await userEvent.type(screen.getByRole("searchbox", { name: "Search fleet" }), "nothing like this");
		await screen.findByText("No matches");
		expect(details()).not.toBeInTheDocument();
	});

	it("hands the keyboard to the manager when the worker that had it leaves", async () => {
		const { rerender } = show();
		await chooseTeamList();
		await userEvent.click(entry("Update receipt copy"));
		expect(entry("Update receipt copy")).toHaveFocus();
		rerender({ localWorkspaces: [workspace(storefront.filter((item) => item.id !== "copy"))] });
		await waitFor(() => expect(entry("Receipts & reporting")).toHaveFocus());
		expect(picked()).toBe("Confirm tax rounding");
	});

	it("opens on the list where details would cover it, and closes them back to it", async () => {
		room = 700;
		show();
		await chooseTeamList();
		expect(teams()).toHaveLength(4);
		expect(details()).not.toBeInTheDocument();
		await userEvent.click(entry("Update receipt copy"));
		expect(picked()).toBe("Update receipt copy");
		// Over the list the details are as wide as beside it, so the buttons share a row there too.
		expect(within(details()!).getByRole("group", { name: "Selected session" })).toHaveClass("@container/details");
		await userEvent.click(screen.getByRole("button", { name: "Close details" }));
		expect(details()).not.toBeInTheDocument();
		expect(entry("Update receipt copy")).toHaveFocus();

		resizeTo(1200);
		expect(picked()).toBe("Confirm tax rounding");
		resizeTo(700);
		expect(details()).not.toBeInTheDocument();
	});

	it("shows the way from the computer down to the session, and picks the manager whose step is pressed", async () => {
		show();
		await chooseTeamList();
		expect(steps()).toEqual(["This computer", "Orchestrator · Storefront lead", "Checkout release", "Confirm tax rounding"]);
		expect(within(path()!).getByText("Confirm tax rounding")).toHaveAttribute("aria-current", "page");
		expect(within(path()!).getAllByRole("button").map((step) => step.textContent)).toEqual(["Orchestrator · Storefront lead", "Checkout release"]);

		await userEvent.click(within(path()!).getByRole("button", { name: "Checkout release" }));
		expect(picked()).toBe("Checkout release");
		expect(steps()).toEqual(["This computer", "Orchestrator · Storefront lead", "Checkout release"]);
		expect(within(details()!).getByRole("heading", { level: 2 })).toHaveFocus();
		expect(entry("Checkout release")).toHaveAttribute("aria-pressed", "true");
		expect(entry("Checkout release")).toHaveAttribute("tabindex", "0");
	});

	it("shows the way in a narrow window too, and only in Team list", async () => {
		room = 700;
		show();
		await chooseTeamList();
		await userEvent.click(entry("Update receipt copy"));
		await userEvent.click(within(path()!).getByRole("button", { name: "Receipts & reporting" }));
		expect(picked()).toBe("Receipts & reporting");
		await userEvent.click(screen.getByRole("button", { name: "Close details" }));
		expect(entry("Receipts & reporting")).toHaveFocus();

		await userEvent.click(entry("Receipts & reporting"));
		resizeTo(1200);
		await choose(/^Group sessions/, /^By status$/);
		expect(picked()).toBe("Receipts & reporting");
		expect(path()).not.toBeInTheDocument();
	});

	it("leads through a manager that a search leaves only as the way to its match", async () => {
		show();
		await chooseTeamList();
		await search("tax rounding");
		await userEvent.click(within(path()!).getByRole("button", { name: "Checkout release" }));
		expect(picked()).toBe("Checkout release");
	});

	describe("across machines", () => {
		const host = (hostId: string, label: string, status: RemoteHost["status"]): RemoteHost => ({ hostId, label, status, url: `https://${hostId}.example.test` });
		const remote = (sessions: WorkspaceSession[]) => workspace(sessions.map((item) => ({ ...item, workspaceId: "bakery", workspaceName: "Bakery", hostId: "build-box" })), { id: "bakery", name: "Bakery", hostId: "build-box" });
		const places = () => [...fleet().querySelectorAll("section + p, div > p:first-child")].map((place) => place.textContent).filter((text) => text?.includes("·"));

		it("names each machine and project once above its teams, and why a machine's list may be old", async () => {
			show({
				scope: undefined,
				remoteHosts: [host("build-box", "Build box", "offline"), host("spare", "Spare", "offline")],
				remoteWorkspaces: [remote([session("baker", "Bakery lead", "working", undefined, { kind: "orchestrator" }), session("oven", "Watch the oven", "working", "baker"), session("solo", "Sweep the floor", "working")])],
			});
			await chooseTeamList();
			expect(places()).toEqual(["This computer · Storefront", "Build box · Bakery · Offline"]);
			expect(teams().slice(-3)).toEqual([["No manager · 1", ["Old check-in"]], ["Bakery lead", ["Watch the oven"]], ["No manager · 1", ["Sweep the floor"]]]);
			expect(entry("Watch the oven")).toHaveTextContent(/Worker · Working$/);
			expect(screen.getByText("Spare, Offline")).toBeInTheDocument();
		});

		it("starts the way at the computer and project the team is drawn under", async () => {
			show({
				scope: undefined,
				remoteHosts: [host("build-box", "Build box", "connected")],
				remoteWorkspaces: [remote([session("baker", "Bakery lead", "working", undefined, { kind: "orchestrator" }), session("oven", "Watch the oven", "working", "baker")])],
			});
			await chooseTeamList();
			await userEvent.click(entry("Watch the oven"));
			expect(steps()).toEqual(["Build box", "Bakery", "Orchestrator · Bakery lead", "Watch the oven"]);
			await userEvent.click(entry("Old check-in"));
			expect(steps()).toEqual(["This computer", "Storefront", "Old check-in"]);
		});

		it("says who a worker reports to when Fleet cannot draw that manager, not that it has none", async () => {
			show({ localWorkspaces: [workspace([session("orphan", "Lost worker", "working", "gone"), session("alone", "Old check-in", "idle")])] });
			await chooseTeamList();
			expect(teams()).toEqual([["Reports to This computer/gone · 1", ["Lost worker"]], ["No manager · 1", ["Old check-in"]]]);
			expect(entry("Lost worker")).toHaveTextContent("Parent unavailable");
		});
	});
});
