import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { UsageReport, UsageReportSession } from "../../lib/usage-report";
import type { TeamSession } from "../../lib/usage-teams";
import { TooltipProvider } from "../ui/tooltip";
import { UsageSpend } from "./UsageSpend";

const navigate = vi.hoisted(() => vi.fn());
vi.mock("../../lib/navigate-to-session", () => ({ useNavigateToSession: () => navigate }));
vi.mock("../../hooks/useUsageReport", () => ({ useUsagePrices: () => ({ data: undefined }) }));
vi.mock("./UsagePrices", () => ({ UsagePricesDialog: () => null }));

const AT = "2026-12-20T10:00:00Z";
const names = new Map([["shop", "storefront"], ["web", "website"]]);

function used(sessionId: string, title: string, dollars: number, overrides: Partial<UsageReportSession> = {}): UsageReportSession {
	return { sessionId, title, projectId: "shop", harness: "codex", events: 1, pricedEvents: 1, tokens: dollars * 10_000, costNanos: dollars * 1e9, lastUsedAt: AT, ...overrides };
}

function reportOf(sessions: UsageReportSession[]): UsageReport {
	return {
		days: 7, resolution: "day", timeZone: "UTC", since: "2026-12-14T00:00:00Z", until: "2026-12-21T00:00:00Z", periods: ["2026-12-20"], sessions,
		rows: sessions.map((session) => ({
			period: "2026-12-20", harness: session.harness, model: "gpt-6.1-sol", speed: "standard", events: 1, pricedEvents: session.pricedEvents,
			inputTokens: session.tokens, cacheReadTokens: 0, cacheWriteTokens: 0, outputTokens: 0, inputCostNanos: session.costNanos, cacheReadCostNanos: 0,
			cacheWriteCostNanos: 0, outputCostNanos: 0, costNanos: session.costNanos, premiumNanos: 0, cacheSavingsNanos: 0,
		})),
	};
}

function known(id: string, title: string, overrides: Partial<TeamSession> = {}): TeamSession {
	return { id, title, provider: "codex", kind: "worker", workspaceId: "shop", replyAt: AT, ...overrides };
}

const lead = known("lead", "Checkout lead", { kind: "orchestrator" });
const form = known("form", "Payment form", { parentSessionId: "lead" });
const copy = known("copy", "Receipt copy", { parentSessionId: "lead" });

async function openSessions(sessions: UsageReportSession[], known?: TeamSession[], projectId?: string) {
	const user = userEvent.setup();
	render(
		<TooltipProvider>
			<UsageSpend report={reportOf(sessions)} unit="cost" onUnitChange={() => {}} projectNames={names} teamSessions={known} projectId={projectId} />
		</TooltipProvider>,
	);
	await user.click(screen.getByRole("button", { name: /Group by/ }));
	await user.click(await screen.findByRole("menuitem", { name: "Session" }));
	return user;
}

const cells = () => within(screen.getByRole("table")).getAllByRole("row").slice(1).map((row) => within(row).getAllByRole("cell").map((cell) => cell.textContent));
const shownNames = () => within(screen.getByRole("table")).getAllByRole("row").slice(1).map((row) => {
	const shown = within(row).getAllByRole("cell")[1]!.cloneNode(true) as HTMLElement;
	for (const spoken of shown.querySelectorAll(".sr-only")) spoken.remove();
	return shown.textContent;
});

describe("UsageSpend, grouped by session", () => {
	beforeEach(() => navigate.mockReset());

	it("shows a team as one row with its sessions under it, and never a zero for a missing report", async () => {
		await openSessions([used("form", "Payment form", 36), used("solo", "Solo", 12)], [lead, form, copy, known("solo", "Solo")]);
		expect(cells()).toEqual([
			["1", "Checkout lead · storefront1 of 3 sessions reported", "$36.00", "Partial · not a bill", "360K"],
			["", "Checkout leadNot reported", "—", "—", "—"],
			["", "Payment form", "$36.00", "75.0%", "360K"],
			["", "Receipt copyNot reported", "—", "—", "—"],
			["2", "Solostorefront", "$12.00", "25.0%", "120K"],
		]);
	});

	it("shows the team's share when every session reported", async () => {
		await openSessions([used("form", "Payment form", 36), used("lead", "Checkout lead", 12), used("solo", "Solo", 32)], [lead, form]);
		expect(cells()[0]).toEqual(["1", "Checkout lead · storefront2 of 2 sessions reported", "$48.00", "60.0%", "480K"]);
		expect(screen.queryByText("Partial · not a bill")).not.toBeInTheDocument();
	});

	it("does not call a team complete while a session may have been active", async () => {
		const doubt = known("stock", "Stock check", { parentSessionId: "lead", createdAt: "2026-12-01T00:00:00Z", replyAt: "2026-12-22T00:00:00Z" });
		await openSessions([used("form", "Payment form", 36), used("lead", "Checkout lead", 12)], [lead, form, doubt]);
		expect(cells()[0]).toEqual(["1", "Checkout lead · storefront2 of 2 sessions reported", "$48.00", "Partial · not a bill", "480K"]);
		expect(screen.queryByText("Stock check")).not.toBeInTheDocument();
	});

	it("keeps a partial team whose orchestrator is its only listed session, and opens it from the keyboard", async () => {
		const doubt = known("stock", "Stock check", { parentSessionId: "lead", createdAt: "2026-12-01T00:00:00Z", replyAt: "2026-12-22T00:00:00Z" });
		const user = await openSessions([used("lead", "Checkout lead", 12), used("solo", "Solo", 36)], [lead, doubt, known("solo", "Solo")]);
		expect(cells()).toEqual([
			["1", "Solostorefront", "$36.00", "75.0%", "360K"],
			["2", "Checkout lead · storefront1 of 1 sessions reported", "$12.00", "Partial · not a bill", "120K"],
			["", "Checkout lead", "$12.00", "25.0%", "120K"],
		]);
		screen.getByRole("button", { name: /^Solo/ }).focus();
		await user.tab();
		expect(screen.getByRole("button", { name: "Checkout lead" })).toHaveFocus();
		await user.keyboard("{Enter}");
		expect(navigate.mock.calls).toEqual([["shop", "lead"]]);
	});

	it("shows an orchestrator with nobody in doubt as an ordinary row", async () => {
		await openSessions([used("lead", "Checkout lead", 12)], [lead, { ...copy, replyAt: "2026-12-01T00:00:00Z" }]);
		expect(cells()).toEqual([["1", "Checkout leadstorefront", "$12.00", "100.0%", "120K"]]);
	});

	it("says a team is not priced when nothing it reported has a price", async () => {
		await openSessions([used("form", "Payment form", 0, { pricedEvents: 0, tokens: 5_000 }), used("lead", "Checkout lead", 0, { pricedEvents: 0, tokens: 1_000 })], [lead, form]);
		expect(cells()[0]?.slice(2)).toEqual(["Not priced", "—", "6K"]);
	});

	it("names the project of a team session from another project", async () => {
		await openSessions([used("form", "Payment form", 36), used("copy", "Receipt copy", 5, { projectId: "web" })], [lead, form, { ...copy, workspaceId: "web" }]);
		expect(cells().map((row) => row[1])).toEqual(["Checkout lead · storefront2 of 3 sessions reported", "Checkout leadNot reported", "Payment form", "Receipt copywebsite"]);
	});

	it("opens a session from its row, with or without a report", async () => {
		const user = await openSessions([used("form", "Payment form", 36)], [lead, form, copy]);
		await user.click(screen.getByRole("button", { name: /^Payment form/ }));
		await user.click(screen.getByRole("button", { name: /^Receipt copy/ }));
		expect(navigate.mock.calls).toEqual([["shop", "form"], ["shop", "copy"]]);
	});

	it("counts a team as one row for Show more and for the 50-row limit", async () => {
		const solo = Array.from({ length: 60 }, (_, index) => used(`solo-${index}`, `Solo ${index}`, 30 - index / 10));
		const user = await openSessions([used("form", "Payment form", 36), ...solo], [lead, form, copy]);
		const numbered = () => cells().map((row) => row[0]).filter(Boolean);
		expect(numbered()).toHaveLength(10);
		expect(cells()).toHaveLength(13);
		await user.click(screen.getByRole("button", { name: "Show more" }));
		expect(numbered()).toHaveLength(50);
		expect(cells()).toHaveLength(53);
	});

	it("offers no Show more when a team is what makes the table long", async () => {
		const workers = Array.from({ length: 12 }, (_, index) => known(`w-${index}`, `Worker ${index}`, { parentSessionId: "lead" }));
		await openSessions([used("w-0", "Worker 0", 36)], [lead, ...workers]);
		expect(cells()).toHaveLength(14);
		expect(screen.queryByRole("button", { name: "Show more" })).not.toBeInTheDocument();
	});

	it("lists sessions as before when no sessions are known", async () => {
		await openSessions([used("form", "Payment form", 36), used("solo", "Solo", 12)]);
		expect(cells().map((row) => row.slice(0, 2))).toEqual([["1", "Payment formstorefront"], ["2", "Solostorefront"]]);
	});

	it("shows the ID beside a repeated name, on the row and in the button's name", async () => {
		const user = await openSessions([used("form", "Payment form", 36), used("lantern-31", "Payment form", 12), used("solo", "Solo", 6)], [lead, form, copy]);
		expect(shownNames()).toEqual([
			"Checkout lead · storefront1 of 3 sessions reported",
			"Checkout leadNot reported",
			"Payment form",
			"Receipt copyNot reported",
			"Payment form · lantern-31storefront",
			"Solostorefront",
		]);
		await user.click(screen.getByRole("button", { name: /Payment form\s*· lantern-31/ }));
		expect(navigate.mock.calls).toEqual([["shop", "lantern-31"]]);
	});

	it("shows the IDs inside one team, keeping Not reported after the ID", async () => {
		const twin = known("lantern-32", "Payment form", { parentSessionId: "lead" });
		await openSessions([used("form", "Payment form", 36)], [lead, form, twin]);
		expect(shownNames()).toEqual([
			"Checkout lead · storefront1 of 3 sessions reported",
			"Checkout leadNot reported",
			"Payment form · form",
			"Payment form · lantern-32Not reported",
		]);
		expect(screen.getByRole("button", { name: /Payment form\s*· lantern-32/ })).toBeInTheDocument();
	});

	it("adds the orchestrator's ID to team rows of the same name and project", async () => {
		const older = known("lantern-7", "Checkout lead", { kind: "orchestrator" });
		const stock = known("stock", "Stock count", { parentSessionId: "lantern-7" });
		await openSessions([used("form", "Payment form", 36), used("stock", "Stock count", 12)], [lead, form, older, stock]);
		expect(shownNames()).toEqual([
			"Checkout lead · storefront · lead1 of 2 sessions reported",
			"Checkout leadNot reported",
			"Payment form",
			"Checkout lead · storefront · lantern-71 of 2 sessions reported",
			"Checkout leadNot reported",
			"Stock count",
		]);
	});

	it("counts names over all 50 listed rows, so Show more changes no ID", async () => {
		const between = Array.from({ length: 20 }, (_, index) => used(`other-${index}`, `Other ${index}`, 30 - index / 10));
		const beyond = Array.from({ length: 30 }, (_, index) => used(`tail-${index}`, `Tail ${index}`, 5 - index / 10));
		const user = await openSessions([used("lantern-1", "Labels", 90), used("lantern-2", "Packing", 80), ...between, used("lantern-3", "Labels", 8), ...beyond, used("lantern-4", "Packing", 1)]);
		const nameCell = (index: number) => shownNames()[index];
		expect([nameCell(0), nameCell(1)]).toEqual(["Labels · lantern-1storefront", "Packingstorefront"]);
		await user.click(screen.getByRole("button", { name: "Show more" }));
		expect([nameCell(0), nameCell(1)]).toEqual(["Labels · lantern-1storefront", "Packingstorefront"]);
		expect(shownNames()).toContain("Labels · lantern-3storefront");
	});
});
