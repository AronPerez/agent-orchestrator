import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import type { TFunction } from "i18next";
import { appI18n } from "../../../i18n";
import type { ComponentProps } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AgentAuthPlan } from "../../../hooks/useAgentAuth";
import type { InstallJob } from "../../../hooks/useHarnessUpdates";
import { agentReadiness } from "../../../test/agent-readiness-fixtures";
import { describeHarness } from "./describe-harness";
import { TooltipProvider } from "../../ui/tooltip";
import { HarnessAccountTab } from "./HarnessAccountTab";

const { quota, reads } = vi.hoisted(() => ({ quota: { current: {} as Record<string, unknown> }, reads: [] as boolean[] }));
const okQuota = { harness: "agy", state: "ok", windows: [{ id: "gemini-5h", label: "Gemini · Session (5h)", usedPercent: 11 }] };

vi.mock("./HarnessAuthTerminalPanel", () => ({ HarnessAuthTerminalPanel: () => null }));

vi.mock("../../../lib/host-clients", async (importOriginal) => ({
	...await importOriginal<typeof import("../../../lib/host-clients")>(),
	clientForSessionHost: () => ({
		GET: async (path: string, options: { params: { query: { refresh?: boolean } } }) => {
			// The accounts panel beside the meters reads through this client too.
			if (path !== "/api/v1/usage/provider-limits") return { data: { accounts: [] }, response: { status: 200 } };
			reads.push(Boolean(options.params.query.refresh));
			return { data: { providers: [quota.current] }, response: { status: 200 } };
		},
	}),
}));

afterEach(cleanup);

function details(freshness: "fresh" | "stale" = "fresh", agentId: "goose" | "agy" = "goose", authentication: "authorized" | "unauthorized" | "unknown" = "authorized") {
	return describeHarness({
		agentId, t: appI18n.t.bind(appI18n) as TFunction, language: "en",
		readinessAgent: agentReadiness(agentId, agentId, { authentication, freshness }),
		authPlan: { available: true, action: "login" } as AgentAuthPlan,
		installed: true, pending: false, readinessPending: false, readinessFailed: false,
		authPlansPending: false, authPlansFailed: false, authWorkflow: null,
	});
}

function renderTab(props: Partial<ComponentProps<typeof HarnessAccountTab>> = {}) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	return render(<HarnessAccountTab details={details()} authWorkflowActive={false} copied={false} diagnosticsExpanded={false}
		onToggleDiagnostics={vi.fn()} onCopyDiagnostics={vi.fn()} onInstall={vi.fn()} onSelectMethod={vi.fn()} onCopyCommand={vi.fn()} onUpdate={vi.fn()}
		onLogin={vi.fn()} onConnect={vi.fn()} onLogout={vi.fn()} onVerify={vi.fn()} onCloseAuth={vi.fn()} onRetryAuth={vi.fn()} onTerminalState={vi.fn()} {...props} />, {
		wrapper: ({ children }) => <QueryClientProvider client={client}><TooltipProvider>{children}</TooltipProvider></QueryClientProvider>,
	});
}

describe("HarnessAccountTab sign-in row", () => {
	it("marks a fresh sign-in with the same green tone the Health tab uses", () => {
		renderTab();
		expect(screen.getByText("Connected", { selector: "span" }).querySelector(".bg-success")).not.toBeNull();
	});

	it("drops the green mark once the sign-in check is stale", () => {
		renderTab({ details: details("stale") });
		expect(screen.getByText("Connected", { selector: "span" }).querySelector(".bg-success")).toBeNull();
	});

	it("announces a verified sign-in and hands focus to the login action", () => {
		const view = renderTab({ loginPanel: <button type="button">Save and verify</button> });
		const announcer = view.container.querySelector("[data-signed-in-announcer]");
		expect(announcer).toHaveTextContent("");
		// It is not a status role, so the tab's own progress statuses stay unique.
		expect(screen.queryByRole("status")).toBeNull();
		view.rerender(<HarnessAccountTab details={details()} authWorkflowActive={false} signedIn copied={false} diagnosticsExpanded={false}
			onToggleDiagnostics={vi.fn()} onCopyDiagnostics={vi.fn()} onInstall={vi.fn()} onSelectMethod={vi.fn()} onCopyCommand={vi.fn()} onUpdate={vi.fn()}
			onLogin={vi.fn()} onConnect={vi.fn()} onLogout={vi.fn()} onVerify={vi.fn()} onCloseAuth={vi.fn()} onRetryAuth={vi.fn()} onTerminalState={vi.fn()} />);
		expect(announcer).toHaveTextContent("Connected");
		expect(screen.getByRole("button", { name: "Log in again" })).toHaveFocus();
	});
});

describe("HarnessAccountTab limits of a sign-in without accounts", () => {
	function renderAgy(authentication: "authorized" | "unauthorized" | "unknown") {
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const view = render(<QueryClientProvider client={client}><TooltipProvider>
			<HarnessAccountTab details={details("fresh", "agy", authentication)} authWorkflowActive={false} copied={false} diagnosticsExpanded={false}
				onToggleDiagnostics={vi.fn()} onCopyDiagnostics={vi.fn()} onInstall={vi.fn()} onSelectMethod={vi.fn()} onCopyCommand={vi.fn()} onUpdate={vi.fn()}
				onLogin={vi.fn()} onConnect={vi.fn()} onLogout={vi.fn()} onVerify={vi.fn()} onCloseAuth={vi.fn()} onRetryAuth={vi.fn()} onTerminalState={vi.fn()} />
		</TooltipProvider></QueryClientProvider>);
		return { ...view, client };
	}

	it("draws agy's meters under its sign-in row", async () => {
		quota.current = okQuota;
		renderAgy("authorized");

		expect(await screen.findByRole("progressbar", { name: "Gemini · Session (5h), 11% used" })).toBeInTheDocument();
	});

	// agy's row cannot tell: it reads unknown without a Keychain entry, and
	// connected for any installed agy on Linux.
	it.each(["unknown", "authorized"] as const)("says agy is signed out when its sign-in row reads %s", async (authentication) => {
		quota.current = { harness: "agy", state: "signed_out", windows: [] };
		const { container } = renderAgy(authentication);

		await waitFor(() => expect(container.querySelector('[data-account-problem="signed_out"]')).toHaveTextContent("Signed out"));
	});

	it("reads the limits again when agy's terminal login ends", async () => {
		quota.current = { harness: "agy", state: "signed_out", windows: [] };
		reads.length = 0;
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const base = details("fresh", "agy");
		const tab = (running: boolean) => <QueryClientProvider client={client}><TooltipProvider>
			<HarnessAccountTab details={{ ...base, rowAuthWorkflow: running ? { agentId: "agy", action: "login", phase: "running" } as unknown as typeof base.rowAuthWorkflow : null }}
				authWorkflowActive={running} copied={false} diagnosticsExpanded={false}
				onToggleDiagnostics={vi.fn()} onCopyDiagnostics={vi.fn()} onInstall={vi.fn()} onSelectMethod={vi.fn()} onCopyCommand={vi.fn()} onUpdate={vi.fn()}
				onLogin={vi.fn()} onConnect={vi.fn()} onLogout={vi.fn()} onVerify={vi.fn()} onCloseAuth={vi.fn()} onRetryAuth={vi.fn()} onTerminalState={vi.fn()} />
		</TooltipProvider></QueryClientProvider>;
		const view = render(tab(false));
		await waitFor(() => expect(reads).toEqual([false]));

		view.rerender(tab(true));
		view.rerender(tab(false));

		await waitFor(() => expect(reads).toContain(true));
	});

	it("reads the limits again as soon as the login command exits, even when the check stays inconclusive", async () => {
		quota.current = { harness: "agy", state: "signed_out", windows: [] };
		reads.length = 0;
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		const base = details("fresh", "agy");
		const tab = (phase: "running" | "unverified" | null) => <QueryClientProvider client={client}><TooltipProvider>
			<HarnessAccountTab details={{ ...base, rowAuthWorkflow: phase ? { agentId: "agy", action: "login", phase } as unknown as typeof base.rowAuthWorkflow : null }}
				authWorkflowActive={Boolean(phase)} copied={false} diagnosticsExpanded={false}
				onToggleDiagnostics={vi.fn()} onCopyDiagnostics={vi.fn()} onInstall={vi.fn()} onSelectMethod={vi.fn()} onCopyCommand={vi.fn()} onUpdate={vi.fn()}
				onLogin={vi.fn()} onConnect={vi.fn()} onLogout={vi.fn()} onVerify={vi.fn()} onCloseAuth={vi.fn()} onRetryAuth={vi.fn()} onTerminalState={vi.fn()} />
		</TooltipProvider></QueryClientProvider>;
		const view = render(tab("running"));
		await waitFor(() => expect(reads).toEqual([false]));

		// The panel stays open on "could not verify".
		view.rerender(tab("unverified"));

		await waitFor(() => expect(reads).toContain(true));
	});

	it("does not repeat a signed-out sign-in row", async () => {
		quota.current = { harness: "agy", state: "signed_out", windows: [] };
		const { container, client } = renderAgy("unauthorized");

		await waitFor(() => expect(client.isFetching()).toBe(0));
		expect(container.querySelector('[data-account-problem="signed_out"]')).toBeNull();
	});
});

describe("HarnessAccountTab diagnostics", () => {
	function withDiagnostics(output?: string) {
		const job = { agentId: "goose", status: "failed", method: "npm", error: "install failed", output } as unknown as InstallJob;
		return { ...details(), hasDiagnostics: true, job };
	}

	it("labels the copy button Copy diagnostics before a copy", () => {
		const view = renderTab({ details: withDiagnostics(), diagnosticsExpanded: true });
		const button = view.container.querySelector("[data-harness-copy-diagnostics]");
		expect(button).toHaveAccessibleName("Copy diagnostics");
	});

	it("confirms a copy with a check and Copied, like the Health tab", () => {
		const view = renderTab({ details: withDiagnostics(), diagnosticsExpanded: true, copied: true });
		const button = view.container.querySelector("[data-harness-copy-diagnostics]");
		expect(button).toHaveAccessibleName("Copied");
		expect(button?.querySelector(".icon-check")).not.toBeNull();
		expect(button?.querySelector(".icon-copy")).toBeNull();
	});

	it("shows captured output as plain text and copies the raw capture", () => {
		const raw = "\x1b[1m\x1b[32mgoose 1.2.3\x1b[0m\nfetching 10%\rfetching 100%";
		const onCopyDiagnostics = vi.fn();
		const view = renderTab({ details: withDiagnostics(raw), diagnosticsExpanded: true, onCopyDiagnostics });
		expect(view.container.querySelector("[data-harness-diagnostics] pre")?.textContent).toBe("goose 1.2.3\nfetching 100%");
		(view.container.querySelector("[data-harness-copy-diagnostics]") as HTMLButtonElement).click();
		expect(onCopyDiagnostics).toHaveBeenCalledWith(expect.objectContaining({ output: raw }));
	});

	it("omits the output block when the capture is only control sequences and a newline", () => {
		const view = renderTab({ details: withDiagnostics("\x1b[?25l\x1b[0m\n"), diagnosticsExpanded: true });
		expect(view.container.querySelector("[data-harness-diagnostics] pre")).toBeNull();
	});
});

describe("HarnessAccountTab npm install failure", () => {
	const rawError = "exit status 1";
	const rawOutput = "npm error code ENOTFOUND\nnpm error network request to https://registry.example.test/goose failed, reason: getaddrinfo ENOTFOUND registry.example.test";
	function failedNpmInstall(failureCause: InstallJob["failureCause"]) {
		const job = { agentId: "goose", status: "failed", method: "npm", error: rawError, output: rawOutput, failureCause } as unknown as InstallJob;
		return describeHarness({
			agentId: "goose", t: appI18n.t.bind(appI18n) as TFunction, language: "en", job,
			installed: false, pending: false, readinessPending: false, readinessFailed: false,
			authPlansPending: false, authPlansFailed: false, authWorkflow: null,
		});
	}

	it("summarizes a registry failure and keeps the raw output in diagnostics", () => {
		renderTab({ details: failedNpmInstall("network"), diagnosticsExpanded: true });
		const alert = screen.getByRole("alert");
		expect(alert).toHaveTextContent("Couldn't reach the npm registry. Check this machine's network or proxy, then try again.");
		expect(alert).not.toHaveTextContent(rawError);
		expect(alert).not.toHaveTextContent("registry.example.test");
		expect(document.querySelector("[data-harness-diagnostics]")).toHaveTextContent(rawError);
		expect(document.querySelector("[data-harness-diagnostics] pre")).toHaveTextContent("registry.example.test");
	});

	it("keeps the existing message for a failure it does not recognize", () => {
		renderTab({ details: failedNpmInstall("exit_nonzero") });
		expect(screen.getByRole("alert")).toHaveTextContent(rawError);
	});
});

describe("HarnessAccountTab with accounts", () => {
	it("hands the CLI's sign-in to the accounts list, with no Account card of its own", () => {
		const claude = describeHarness({
			agentId: "claude-code", t: appI18n.t.bind(appI18n) as TFunction, language: "en",
			readinessAgent: agentReadiness("claude-code", "Claude Code", { authentication: "authorized" }),
			authPlan: { available: true, action: "login" } as AgentAuthPlan,
			installed: true, pending: false, readinessPending: false, readinessFailed: false,
			authPlansPending: false, authPlansFailed: false, authWorkflow: null,
		});
		renderTab({ details: claude, loginPanel: <button type="button">Save and verify</button> });
		expect(screen.getByRole("heading", { name: "Accounts" }).closest("section")).toContainElement(screen.getByRole("button", { name: "Save and verify" }));
		expect(screen.queryByRole("heading", { name: "Account" })).toBeNull();
	});
});
