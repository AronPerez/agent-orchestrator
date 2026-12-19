import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { DecisionCall } from "../lib/decision-inbox";

const { get, post } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }));
vi.mock("../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET: get, POST: post }) }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn(), useRouter: () => ({}) }));
vi.mock("../hooks/useDecisionSessionTarget", () => ({ useDecisionMachine: () => ({ kind: "checking" }) }));
vi.mock("../lib/external-link-policy", async (original) => {
	const policy = await original<typeof import("../lib/external-link-policy")>();
	return { ...policy, isWebLink: vi.fn(policy.isWebLink), openLinkInSystemBrowser: vi.fn() };
});

import { isWebLink, openLinkInSystemBrowser } from "../lib/external-link-policy";
import { DecisionCallPanel } from "./DecisionCallPanel";

afterEach(() => {
	cleanup();
	vi.clearAllMocks();
});

function show(call: Partial<DecisionCall>) {
	const record: DecisionCall = {
		id: "sample", link: "ao://decisions/sample", state: "done", stateLabel: "Done", title: "Choose a release day", context: "Choose a day.",
		options: [], links: [], hostId: "local", machineLabel: "This computer", ownerSessionId: "worker", ownerSessionName: "Worker", raisedAt: "2026-12-01T12:00:00Z", retired: false,
		...call,
	};
	get.mockImplementation((path: string) => Promise.resolve({ data: path === "/api/v1/decision-sync/status"
		? { hostId: "local", machineLabel: "This computer", peers: [], origins: [], conflicts: [] }
		: path === "/api/v1/decisions" ? { calls: [] } : { call: record, history: [] } }));
	post.mockResolvedValue({ data: record });
	const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } });
	return render(<QueryClientProvider client={client}><DecisionCallPanel callId="sample" /></QueryClientProvider>);
}

describe("Decisions shared web link policy", () => {
	it.each([
		["https://example.test/result", true], ["http://example.test/result", true], ["mailto:help@example.test", false],
		["file:///example/result", false], ["javascript:void(0)", false], ["http://[", false],
	] as const)("uses the shared policy for a displayed outcome: %s", async (url, accepted) => {
		const user = userEvent.setup();
		show({ outcome: "Completed", outcomeLink: url });
		await screen.findByText(url);
		expect(isWebLink).toHaveBeenCalledWith(url);
		if (accepted) {
			await user.click(screen.getByRole("link", { name: url }));
			expect(openLinkInSystemBrowser).toHaveBeenCalledWith(url);
		} else expect(screen.queryByRole("link", { name: url })).not.toBeInTheDocument();
	});

	it.each(["https://example.test/result", "mailto:help@example.test"])("uses the same policy before recording an outcome: %s", async (url) => {
		const user = userEvent.setup();
		show({ state: "decided", stateLabel: "Decided for you", decided: { undo: "Reopen the call", carriedOut: true } });
		await user.type(await screen.findByRole("textbox", { name: "What happened" }), "Completed");
		await user.type(screen.getByRole("textbox", { name: "Link (optional)" }), `  ${url}  `);
		await user.click(screen.getByRole("button", { name: "Record outcome" }));
		expect(isWebLink).toHaveBeenCalledWith(url);
		if (url.startsWith("https:")) {
			expect(post).toHaveBeenCalledWith("/api/v1/decisions/{id}/outcome", expect.objectContaining({ body: expect.objectContaining({ link: url, text: "Completed" }) }));
		} else {
			expect(screen.getByRole("textbox", { name: "Link (optional)" })).toHaveAttribute("aria-invalid", "true");
			expect(post).not.toHaveBeenCalled();
		}
	});
});
