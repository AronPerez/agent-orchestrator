import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect, it, vi } from "vitest";
import type { DecisionCall } from "../lib/decision-inbox";
import { TYPED_NAMES } from "../test/typed-names";

const { getMock } = vi.hoisted(() => ({ getMock: vi.fn() }));
vi.mock("../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET: getMock, POST: vi.fn() }) }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn(), useRouter: () => ({}) }));
vi.mock("../hooks/useDecisionSessionTarget", () => ({ useDecisionMachine: () => ({ kind: "checking" }) }));

import { DecisionCallPanel } from "./DecisionCallPanel";
import { TooltipProvider } from "./ui/tooltip";

const call: DecisionCall = {
	id: "dec_1",
	link: "ao://decisions/dec_1",
	state: "in_progress",
	stateLabel: "In progress",
	title: "Which layout first?",
	context: "Two layouts are ready.",
	options: [{ label: "Tree", consequence: "", recommended: true }],
	links: [],
	projectId: "shop",
	projectName: "Shop",
	hostId: "h_a",
	machineLabel: "mac-mini",
	ownerSessionId: "shop-1",
	ownerSessionName: "worker one",
	raisedAt: "2026-11-18T09:00:00Z",
	retired: false,
};

it.each(TYPED_NAMES.flatMap((name) => [
	[name, false, `Sent to ${name}`] as const,
	[name, true, `Sent to ${name} instead`] as const,
]))("shows the session name %s as typed in an answer's history (stand-in: %s)", async (name, fallback, sentence) => {
	const history = [{ id: "d1", kind: "delivered", authorKind: "system", status: "sent", sessionId: "shop-1", sessionName: name, fallback, hostId: "h_a", writtenAt: "2026-11-18T10:05:00Z" }];
	getMock.mockImplementation((path: string) => Promise.resolve({
		data: path === "/api/v1/decisions/board" ? { calls: [], needsYouCount: 0, servingHostId: "h_a", doneSince: "2026-11-11T12:00:00Z" }
			: path === "/api/v1/decisions" ? { calls: [] }
				: path === "/api/v1/decision-sync/status" ? { hostId: "h_a", peers: [], origins: [], conflicts: [] } : { call, history },
		response: { status: 200 },
	}));
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = render(<QueryClientProvider client={client}><TooltipProvider><DecisionCallPanel callId="dec_1" onClose={vi.fn()} /></TooltipProvider></QueryClientProvider>);

	await userEvent.click(await screen.findByRole("button", { name: "History" }));

	const what = view.baseElement.querySelector("[data-slot='history-what']")!;
	expect(what.textContent).toBe(sentence);
	expect(what.querySelector("span.font-medium.text-foreground")?.textContent).toBe(name);
});
