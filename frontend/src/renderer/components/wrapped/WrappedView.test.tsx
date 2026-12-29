import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { beforeEach, expect, it, vi } from "vitest";
import type { WrappedStats } from "../../../shared/wrapped";
import { aoBridge } from "../../lib/bridge";
import WrappedView from "./WrappedView";

const cloud = vi.hoisted(() => ({ current: { client: {}, ready: false, loading: false, baseUrl: "", userId: "" } as Record<string, unknown> }));
const hosts = vi.hoisted(() => ({ connected: [] as string[], get: vi.fn() }));
vi.mock("../../../shared/fork-build", () => ({ FORK_BUILD: true }));
vi.mock("../../hooks/useCloudCp", () => ({ useCloudCp: () => cloud.current }));
vi.mock("../../hooks/useHostConnection", () => ({ useConnectedHosts: () => hosts.connected }));
vi.mock("../../lib/host-clients", () => ({ clientForHost: () => ({ GET: hosts.get }) }));
vi.mock("../PageTopbar", () => ({ PageTopbar: () => null, PageTopbarTitle: () => null }));

const stats = vi.fn<() => Promise<WrappedStats | null>>();

function show() {
	render(
		<QueryClientProvider client={new QueryClient()}>
			<WrappedView />
		</QueryClientProvider>,
	);
}

beforeEach(() => {
	stats.mockReset();
	hosts.connected = [];
	hosts.get.mockReset();
	localStorage.clear();
	cloud.current = { client: {}, ready: false, loading: false, baseUrl: "", userId: "" };
	aoBridge.wrapped.stats = stats;
});

it("explains an empty year instead of showing a blank page", async () => {
	stats.mockResolvedValue(null);
	show();
	await screen.findByText("Nothing to wrap up yet");
	expect(document.querySelector("iframe")).toBeNull();
});

it("offers a retry when the database can't be read", async () => {
	stats.mockRejectedValue(new Error("no database"));
	show();
	await screen.findByRole("button", { name: "Try again" });
});

it("fills the page without letting a model name break out of the script", async () => {
	stats.mockResolvedValue({ year: 2026, models: [{ id: "</script><b>" }], links: { prs: [["https://github.com/a/b/pull/1", "m"]], moved: [] } } as unknown as WrappedStats);
	show();
	const page = (await screen.findByTitle("Wrapped 2026")).getAttribute("srcdoc") ?? "";
	expect(page).toContain('"year":2026');
	expect(page).not.toContain("</script><b>");
	expect(page).not.toContain("github.com/a/b");
	expect(page).not.toContain("/*DATA*/null");
});

it("shows the year at once with what Cloud said last time, without waiting for Cloud to answer", async () => {
	const never = () => new Promise<never>(() => undefined);
	cloud.current = { client: { me: never, listSessions: never }, ready: true, loading: false, baseUrl: "https://cp.test", userId: "user-1" };
	localStorage.setItem("ao.wrapped.elsewhere.2026.user-1", JSON.stringify({
		at: Date.now() - 3_600_000,
		sessions: [{ id: "c1", box: "org-1", where: 2, createdAt: "2026-06-01T10:00:00Z", orchestrator: false, mine: false, prs: [], artifacts: 0 }],
		moved: [],
		unreached: false,
	}));
	stats.mockResolvedValue({ year: 2026, sessions: 1, projects: 1, first_day: "2026-06-01", days: [["2026-06-01", 1]], per_session: [{ d: 0, h: 9 }], links: { prs: [], moved: [] } } as unknown as WrappedStats);
	show();
	const page = (await screen.findByTitle("Wrapped 2026", undefined, { timeout: 500 })).getAttribute("srcdoc") ?? "";
	expect(page).toContain('"remote_sessions":1');
	expect(page).not.toContain('"unreached":true');
});

it("retries paired machines and saves their year without reading Cloud in the fork", async () => {
	const me = vi.fn();
	cloud.current = { client: { me }, ready: false, loading: false, baseUrl: "", userId: "" };
	hosts.connected = ["paired-host"];
	hosts.get.mockRejectedValueOnce(new Error("machine offline")).mockResolvedValue({ data: { sessions: [
		{ id: "remote-1", projectId: "project-1", createdAt: "2026-06-01T10:00:00Z", kind: "worker", startedByUser: true },
	] } });
	stats.mockResolvedValue(null);
	show();
	fireEvent.click(await screen.findByRole("button", { name: "Try again" }));
	const page = (await screen.findByTitle("Wrapped 2026")).getAttribute("srcdoc") ?? "";
	expect(page).toContain('"remote_sessions":1');
	expect(me).not.toHaveBeenCalled();
	expect(JSON.parse(localStorage.getItem("ao.wrapped.elsewhere.2026.fork-local") ?? "null").sessions).toHaveLength(1);
	cleanup();
	hosts.get.mockImplementation(() => new Promise<never>(() => undefined));
	show();
	expect((await screen.findByTitle("Wrapped 2026", undefined, { timeout: 500 })).getAttribute("srcdoc")).toContain('"remote_sessions":1');
});
