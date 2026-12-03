import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import type { TFunction } from "i18next";
import { appI18n } from "../../../i18n";
import type { ComponentProps } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { AgentAuthPlan } from "../../../hooks/useAgentAuth";
import type { InstallJob } from "../../../hooks/useHarnessUpdates";
import { agentReadiness } from "../../../test/agent-readiness-fixtures";
import { describeHarness } from "./describe-harness";
import { HarnessAccountTab } from "./HarnessAccountTab";

vi.mock("../../../lib/host-clients", async (importOriginal) => ({
	...await importOriginal<typeof import("../../../lib/host-clients")>(),
	clientForSessionHost: () => ({
		GET: async () => ({
			data: { providers: [{ harness: "agy", state: "ok", windows: [{ id: "gemini-5h", label: "Gemini · Session (5h)", usedPercent: 11 }] }] },
			response: { status: 200 },
		}),
	}),
}));

afterEach(cleanup);

function details(freshness: "fresh" | "stale" = "fresh", agentId: "goose" | "agy" = "goose") {
	return describeHarness({
		agentId, t: appI18n.t.bind(appI18n) as TFunction, language: "en",
		readinessAgent: agentReadiness(agentId, agentId, { authentication: "authorized", freshness }),
		authPlan: { available: true, action: "login" } as AgentAuthPlan,
		installed: true, pending: false, readinessPending: false, readinessFailed: false,
		authPlansPending: false, authPlansFailed: false, authWorkflow: null,
	});
}

function renderTab(props: Partial<ComponentProps<typeof HarnessAccountTab>> = {}) {
	return render(<HarnessAccountTab details={details()} authWorkflowActive={false} copied={false} diagnosticsExpanded={false}
		onToggleDiagnostics={vi.fn()} onCopyDiagnostics={vi.fn()} onInstall={vi.fn()} onSelectMethod={vi.fn()} onCopyCommand={vi.fn()} onUpdate={vi.fn()}
		onLogin={vi.fn()} onLogout={vi.fn()} onVerify={vi.fn()} onCloseAuth={vi.fn()} onRetryAuth={vi.fn()} onTerminalState={vi.fn()} {...props} />);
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
			onLogin={vi.fn()} onLogout={vi.fn()} onVerify={vi.fn()} onCloseAuth={vi.fn()} onRetryAuth={vi.fn()} onTerminalState={vi.fn()} />);
		expect(announcer).toHaveTextContent("Connected");
		expect(screen.getByRole("button", { name: "Log in again" })).toHaveFocus();
	});
});

describe("HarnessAccountTab limits of a sign-in without accounts", () => {
	it("draws agy's meters under its sign-in row", async () => {
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		render(<QueryClientProvider client={client}>
			<HarnessAccountTab details={details("fresh", "agy")} authWorkflowActive={false} copied={false} diagnosticsExpanded={false}
				onToggleDiagnostics={vi.fn()} onCopyDiagnostics={vi.fn()} onInstall={vi.fn()} onSelectMethod={vi.fn()} onCopyCommand={vi.fn()} onUpdate={vi.fn()}
				onLogin={vi.fn()} onLogout={vi.fn()} onVerify={vi.fn()} onCloseAuth={vi.fn()} onRetryAuth={vi.fn()} onTerminalState={vi.fn()} />
		</QueryClientProvider>);

		expect(await screen.findByRole("progressbar", { name: "Gemini · Session (5h), 11% used" })).toBeInTheDocument();
	});
});

describe("HarnessAccountTab diagnostics", () => {
	function withDiagnostics() {
		const job = { agentId: "goose", status: "failed", method: "npm", error: "install failed" } as unknown as InstallJob;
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
});
