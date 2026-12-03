import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { ProviderLimits } from "../hooks/useProviderLimits";
import type { WorkspaceSession } from "../types/workspace";
import { ProviderLimitsMeters } from "./ProviderLimitsSummary";
import { SessionAccountSummary } from "./SessionAccountSummary";

const { getMock, hostsAsked } = vi.hoisted(() => ({ getMock: vi.fn(), hostsAsked: [] as Array<string | undefined> }));

vi.mock("../lib/host-clients", async (importOriginal) => ({
	...await importOriginal<typeof import("../lib/host-clients")>(),
	clientForSessionHost: (hostId?: string) => {
		hostsAsked.push(hostId);
		return { GET: getMock };
	},
}));

const agy = (overrides: Partial<ProviderLimits> = {}): ProviderLimits => ({
	harness: "agy",
	state: "ok",
	fetchedAt: "2026-12-02T23:58:00Z",
	windows: [{ id: "gemini-5h", label: "Gemini · Session (5h)", usedPercent: 11, durationMinutes: 300 }],
	...overrides,
});

const answer = (limits: ProviderLimits) => getMock.mockResolvedValue({ data: { providers: [limits] }, response: { status: 200 } });

const session = (overrides: Partial<WorkspaceSession> = {}) => ({ id: "s-1", provider: "agy", isTerminated: false, ...overrides }) as WorkspaceSession;

function renderWithClient(ui: React.ReactElement) {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const view = render(ui, { wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider> });
	return { ...view, client };
}

beforeEach(() => {
	getMock.mockReset();
	hostsAsked.length = 0;
});
afterEach(cleanup);

const meter = () => screen.queryByRole("progressbar", { name: "Gemini · Session (5h), 11% used" });

describe("an agy session's limits", () => {
	it("shows the computer's sign-in and its meters, read from the session's host", async () => {
		answer(agy());
		renderWithClient(<SessionAccountSummary session={session()} hostId="host-1" />);

		await waitFor(() => expect(meter()).toBeInTheDocument());
		expect(screen.getByText("This computer's login")).toBeInTheDocument();
		expect(hostsAsked).toContain("host-1");
	});

	it("says when agy is signed out", async () => {
		answer(agy({ state: "signed_out", windows: [] }));
		renderWithClient(<SessionAccountSummary session={session()} />);

		expect(await screen.findByText("Signed out")).toBeInTheDocument();
	});

	it("shows nothing where agy is not installed", async () => {
		answer(agy({ state: "not_installed", windows: [] }));
		const { container, client } = renderWithClient(<SessionAccountSummary session={session()} />);

		await waitFor(() => expect(client.isFetching()).toBe(0));
		expect(container).toBeEmptyDOMElement();
	});

	it.each([
		["an ended session", session({ isTerminated: true })],
		["a cloud session", session({ cloud: { orgId: "org-1" } as WorkspaceSession["cloud"] })],
	])("asks nothing for %s", (_, value) => {
		answer(agy());
		const { container } = renderWithClient(<SessionAccountSummary session={value} />);

		expect(container).toBeEmptyDOMElement();
		expect(getMock).not.toHaveBeenCalled();
	});
});

describe("ProviderLimitsMeters in agy's account settings", () => {
	it("leaves signed out to the sign-in row above it", async () => {
		answer(agy({ state: "signed_out", windows: [] }));
		const { container, client } = renderWithClient(<ProviderLimitsMeters harness="agy" hideSignedOut />);

		await waitFor(() => expect(client.isFetching()).toBe(0));
		expect(container).toBeEmptyDOMElement();
	});

	// A terminal login reports no success of its own, and on Linux agy reads
	// authorized before and after it.
	it("reads again when a login that was running ends", async () => {
		answer(agy());
		const props = { harness: "agy" as const, authorized: true };
		const { rerender, client } = renderWithClient(<ProviderLimitsMeters {...props} signInRunning={false} />);
		await waitFor(() => expect(client.isFetching()).toBe(0));
		const refreshes = () => getMock.mock.calls.filter(([, options]) => options.params.query.refresh).length;

		rerender(<ProviderLimitsMeters {...props} signInRunning />);
		expect(refreshes()).toBe(0);
		rerender(<ProviderLimitsMeters {...props} signInRunning={false} />);

		await waitFor(() => expect(refreshes()).toBe(1));
	});

	it("reads again after a sign-in and after a sign-out, not on opening", async () => {
		answer(agy());
		const props = { harness: "agy" as const, hideSignedOut: true };
		const { rerender, client } = renderWithClient(<ProviderLimitsMeters {...props} signedInNow={false} authorized={false} />);
		await waitFor(() => expect(client.isFetching()).toBe(0));
		const refreshes = () => getMock.mock.calls.filter(([, options]) => options.params.query.refresh).length;
		expect(refreshes()).toBe(0);

		rerender(<ProviderLimitsMeters {...props} signedInNow authorized />);
		await waitFor(() => expect(refreshes()).toBe(1));

		rerender(<ProviderLimitsMeters {...props} signedInNow={false} authorized={false} />);
		await waitFor(() => expect(refreshes()).toBe(2));
	});
});
