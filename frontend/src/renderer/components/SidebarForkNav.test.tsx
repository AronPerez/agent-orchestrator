import type { ReactNode } from "react";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { SidebarMenu, SidebarProvider } from "@/components/ui/sidebar";
import { TooltipProvider } from "@/components/ui/tooltip";
import { SidebarForkNav } from "./SidebarForkNav";

vi.mock("@tanstack/react-router", () => ({
	useNavigate: () => vi.fn(),
	useRouterState: () => "/",
}));
vi.mock("../hooks/useDecisionInbox", () => ({
	useDecisionBoard: () => ({ isError: false, data: { needsYouCount: 3 } }),
}));

type RowProps = { label: string; ariaLabel?: string; trailing?: ReactNode; onClick: () => void };
const Row = ({ label, ariaLabel, trailing, onClick }: RowProps) => (
	<button type="button" data-testid="nav-row" aria-label={ariaLabel ?? label} onClick={onClick}>
		<span data-testid="row-label">{label}</span>
		{trailing}
	</button>
);
const extra = (label: string) => ({ label, icon: <span />, onClick: () => {} });

function renderNav({ open }: { open: boolean }) {
	return render(
		<TooltipProvider>
			<SidebarProvider defaultOpen={open}>
				<SidebarMenu>
					<SidebarForkNav Row={Row} automations={extra("Automations")} artifacts={extra("Artifacts")} />
				</SidebarMenu>
			</SidebarProvider>
		</TooltipProvider>,
	);
}

function save(order: string[], hidden: string[]) {
	localStorage.setItem("ao.sidebar.shortcuts", JSON.stringify({ order, hidden }));
}

const rows = () => screen.queryAllByTestId("row-label").map((el) => el.textContent);
const allSix = ["search", "automations", "decisions", "artifacts", "fleet", "backlog"];

afterEach(() => {
	cleanup();
	localStorage.clear();
});

describe("SidebarForkNav", () => {
	it("shows every shortcut in the default order when nothing is saved, expanded or collapsed", () => {
		const defaults = ["Search", "Automations", "Decisions", "Artifacts", "Fleet", "Backlog"];
		renderNav({ open: true });
		expect(rows()).toEqual(defaults);
		cleanup();
		renderNav({ open: false });
		expect(rows()).toEqual(defaults);
	});

	it("keeps the saved order and leaves hidden shortcuts off the collapsed rail", () => {
		save(["fleet", "search", "decisions", "automations", "artifacts", "backlog"], ["automations", "artifacts", "backlog"]);
		renderNav({ open: false });
		expect(rows()).toEqual(["Fleet", "Search", "Decisions"]);
		expect(screen.queryByRole("button", { name: /^More/ })).toBeNull();
		expect(screen.queryByRole("button", { name: "Edit shortcuts" })).toBeNull();
	});

	it("keeps the expanded sidebar as before: visible shortcuts, then More with the hidden ones", async () => {
		save(["fleet", "search", "decisions", "automations", "artifacts", "backlog"], ["automations", "artifacts", "backlog"]);
		renderNav({ open: true });
		expect(rows()).toEqual(["Fleet", "Search", "Decisions", "More"]);
		expect(screen.getByRole("button", { name: "Edit shortcuts" })).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "More" }));
		expect(rows()).toEqual(["Fleet", "Search", "Decisions", "More", "Automations", "Artifacts", "Backlog"]);
	});

	it("shows no shortcuts on the collapsed rail when all six are hidden", () => {
		save(allSix, allSix);
		renderNav({ open: false });
		expect(rows()).toEqual([]);
	});

	it("shows the waiting count on the collapsed rail only while Decisions is visible", () => {
		save(allSix, []);
		renderNav({ open: false });
		expect(screen.getByRole("button", { name: "Decisions, needs you: 3" })).toHaveTextContent("3");
		cleanup();

		save(allSix, ["decisions"]);
		renderNav({ open: false });
		expect(rows()).toEqual(["Search", "Automations", "Artifacts", "Fleet", "Backlog"]);
		expect(screen.queryByRole("button", { name: /needs you/ })).toBeNull();
		expect(screen.queryByText("3")).toBeNull();
	});

	it("still shows the waiting count on More when Decisions is hidden and the sidebar is expanded", () => {
		save(allSix, ["decisions"]);
		renderNav({ open: true });
		expect(screen.getByRole("button", { name: "More, Decisions, needs you: 3" })).toHaveTextContent("3");
	});
});
