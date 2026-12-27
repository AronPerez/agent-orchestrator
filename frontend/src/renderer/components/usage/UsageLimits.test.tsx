import { render, screen, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { AgentAccount } from "../../hooks/useAgentAccounts";
import type { ProviderLimits } from "../../hooks/useProviderLimits";
import { TooltipProvider } from "../ui/tooltip";
import { UsageLimits } from "./UsageLimits";

const now = new Date("2026-12-03T00:00:00Z");

const agy = (overrides: Partial<ProviderLimits> = {}): ProviderLimits => ({
	harness: "agy",
	state: "ok",
	fetchedAt: "2026-12-02T23:58:00Z",
	windows: [
		{ id: "gemini-5h", label: "Gemini · Session (5h)", usedPercent: 11, resetsAt: "2026-12-03T04:00:00Z", durationMinutes: 300 },
		{ id: "gemini-weekly", label: "Gemini · Weekly", usedPercent: 100, resetsAt: "2026-12-08T00:00:00Z", durationMinutes: 10080 },
		{ id: "3p-5h", label: "Claude & GPT · Session (5h)", usedPercent: 0, durationMinutes: 300 },
	],
	...overrides,
});

const codexAccount = { id: "device-codex", provider: "codex", device: true, kind: "subscription", default: true, signedIn: true, loggedIn: true, email: "someone@example.com" } as AgentAccount;

function show(providers: ProviderLimits[], accounts: AgentAccount[] = []) {
	return render(<TooltipProvider><UsageLimits accounts={accounts} providers={providers} now={now} /></TooltipProvider>);
}

const section = () => screen.getByRole("region", { name: "AGY" });
const bars = () => within(section()).queryAllByRole("progressbar");

describe("UsageLimits agy section", () => {
	it("draws each agy limit with the same meter the accounts use", () => {
		show([agy()]);

		expect(within(section()).getByText("This computer's login")).toBeInTheDocument();
		expect(bars().map((bar) => bar.getAttribute("aria-label"))).toEqual([
			"Gemini · Session (5h): 11% used",
			"Gemini · Weekly: 100% used",
			"Claude & GPT · Session (5h): 0% used",
		]);
		expect(within(section()).getByText("Resets in 4h 0m")).toBeInTheDocument();
		expect(within(section()).getByText(/^Checked/)).toBeInTheDocument();
		expect(screen.queryByText("No accounts report limits yet")).not.toBeInTheDocument();
	});

	it("follows the account providers", () => {
		show([agy()], [codexAccount]);

		expect(screen.getAllByRole("heading", { level: 2 }).map((heading) => heading.textContent)).toEqual(["Codex", "AGY"]);
	});

	it.each([
		["signed_out", undefined, "Signed out"],
		["api_key", undefined, "API keys have no account quota. Token use is on the Spend tab."],
		["update_required", undefined, "Update AGY to see its limits."],
		["unsupported", undefined, "AGY limits aren't supported on this system yet."],
		["unsupported", "agy ran /usage as a prompt", "Stopped checking: AGY treated the check as a prompt."],
		["unavailable", "offline", "Couldn't check limits right now. Trying again shortly."],
	] as const)("says why there are no numbers when %s %s", (state, problem, message) => {
		show([agy({ state, problem, windows: [], fetchedAt: undefined })]);

		expect(within(section()).getByText(message, { exact: false })).toBeInTheDocument();
		expect(bars()).toHaveLength(0);
	});

	it("keeps the last numbers, with their age, when a later check fails", () => {
		show([agy({ state: "unavailable", problem: "offline" })]);

		expect(bars()).toHaveLength(3);
		expect(within(section()).getByText(/Showing numbers from/)).toBeInTheDocument();
	});

	it("says so when agy reports no limits", () => {
		show([agy({ windows: [] })]);

		expect(within(section()).getByText("No limit windows reported yet.")).toBeInTheDocument();
	});

	it("shows nothing for an agy that is not installed", () => {
		show([agy({ state: "not_installed", windows: [] })]);

		expect(screen.queryByRole("region", { name: "AGY" })).not.toBeInTheDocument();
		expect(screen.getByText("No accounts report limits yet")).toBeInTheDocument();
	});
});

describe("UsageLimits", () => {
	it("renders AGY quota windows alongside Codex and Claude Code", () => {
		const now = new Date("2026-11-30T12:00:00Z");
		const accounts: AgentAccount[] = [
			{
				id: "device-agy",
				provider: "agy",
				device: true,
				email: "agy-user@example.com",
				plan: "Google AI Ultra",
				kind: "subscription",
				default: false,
				signedIn: true,
				loggedIn: true,
				limits: {
					fetchedAt: "2026-11-30T11:59:00Z",
					windows: [
						{ id: "gemini-5h", label: "Gemini · Session (5h)", usedPercent: 12, durationMinutes: 300, resetsAt: "2026-11-30T15:15:00Z" },
						{ id: "gemini-weekly", label: "Gemini · Weekly", usedPercent: 3, durationMinutes: 10080, resetsAt: "2026-12-07T10:44:31Z" },
						{ id: "3p-5h", label: "Claude and GPT · Session (5h)", usedPercent: 0, durationMinutes: 300 },
					],
				},
			},
		];
		render(<TooltipProvider><UsageLimits accounts={accounts} now={now} /></TooltipProvider>);
		expect(screen.getByRole("heading", { name: "AGY" })).toBeInTheDocument();
		expect(screen.getByText("agy-user@example.com")).toBeInTheDocument();
		expect(screen.getByText("This computer's login · Google AI Ultra plan")).toBeInTheDocument();
		expect(screen.getByText("Gemini · Session (5h)")).toBeInTheDocument();
		expect(screen.getByText("Gemini · Weekly")).toBeInTheDocument();
		expect(screen.getByText("Claude and GPT · Session (5h)")).toBeInTheDocument();
		expect(screen.getByRole("progressbar", { name: "Gemini · Session (5h): 12% used" })).toHaveAttribute("aria-valuenow", "12");
	});

	it("renders OpenCode's own login after the providers with saved accounts", () => {
		const now = new Date("2026-11-30T12:00:00Z");
		const accounts: AgentAccount[] = [
			{
				id: "device-opencode",
				provider: "opencode",
				device: true,
				email: "",
				plan: "OpenCode Go",
				kind: "subscription",
				default: false,
				signedIn: true,
				loggedIn: true,
				limits: {
					fetchedAt: "2026-11-30T11:58:00Z",
					windows: [
						{ id: "rolling", label: "Session (5h)", usedPercent: 13, durationMinutes: 300, resetsAt: "2026-11-30T15:00:00Z" },
						{ id: "weekly", label: "Weekly", usedPercent: 70, durationMinutes: 10080, resetsAt: "2026-12-02T00:00:00Z" },
						{ id: "monthly", label: "Monthly", usedPercent: 84, resetsAt: "2026-12-21T00:00:00Z" },
					],
				},
			},
			{
				id: "acct-codex",
				provider: "codex",
				device: false,
				email: "codex-user@example.com",
				kind: "subscription",
				default: true,
				signedIn: true,
				loggedIn: true,
			},
		];
		render(<TooltipProvider><UsageLimits accounts={accounts} now={now} /></TooltipProvider>);
		expect(screen.getByRole("heading", { name: "OpenCode" })).toBeInTheDocument();
		expect(screen.getByText("OpenCode CLI login")).toBeInTheDocument();
		expect(screen.getByText("This computer's login · OpenCode Go plan")).toBeInTheDocument();
		expect(screen.getByText("Session (5h)")).toBeInTheDocument();
		expect(screen.getByText("Weekly")).toBeInTheDocument();
		expect(screen.getByText("Monthly")).toBeInTheDocument();
		expect(screen.getByRole("progressbar", { name: "Session (5h): 13% used" })).toHaveAttribute("aria-valuenow", "13");
		expect(screen.getAllByRole("heading", { level: 2 }).map((heading) => heading.textContent)).toEqual(["Codex", "OpenCode"]);
	});

	it("explains non-subscription API-key logins without marking them signed out", () => {
		const now = new Date("2026-11-30T12:00:00Z");
		const accounts: AgentAccount[] = [
			{
				id: "device-agy",
				provider: "agy",
				device: true,
				kind: "subscription",
				default: false,
				signedIn: false,
				loggedIn: true,
			},
		];
		render(<TooltipProvider><UsageLimits accounts={accounts} now={now} /></TooltipProvider>);
		expect(screen.getByText("Logged in without a subscription")).toBeInTheDocument();
		expect(screen.queryByText("Signed out")).not.toBeInTheDocument();
	});
});
