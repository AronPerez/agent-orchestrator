import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import "../../i18n";
import { useBacklog } from "../../hooks/useBacklog";
import type { QueueProject } from "../../hooks/useQueueProjects";
import { useUiStore } from "../../stores/ui-store";
import { BacklogPage } from "./BacklogPage";
import { BacklogView } from "./BacklogView";
import { QueuedLane } from "./QueuedLane";

const { GET, projects } = vi.hoisted(() => ({ GET: vi.fn(), projects: { current: [] as unknown[] } }));

vi.mock("../../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET, POST: vi.fn() }), labelForHost: () => "M4" }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn() }));
vi.mock("../PageTopbar", () => ({ PageTopbar: () => null, PageTopbarTitle: () => null }));
vi.mock("../../hooks/useQueueProjects", () => ({ useQueueProjects: () => ({ projects: projects.current, loading: false, failed: false }) }));
vi.mock("../SessionMemoryPanel", () => ({ SessionMemoryPanel: () => <div>memory window</div> }));

const task = (projectId: string, id: string) => ({
	id, projectId, name: `Task ${id}`, prompt: id, priority: "normal", status: "queued", position: 1, attemptCount: 0,
	createdBy: "human", createdAt: new Date(Date.now() - 60_000).toISOString(), updatedAt: new Date().toISOString(),
});
const account = { reason: "account_limit", message: "full", harness: "claude-code", resetsAt: "2026-12-11T12:00:00Z" };
const memory = { reason: "memory_pressure", message: "low" };

function serve(hold: unknown) {
	GET.mockImplementation(async (path: string, options: { params: { query?: { project?: string; status?: string } } }) => {
		if (path !== "/api/v1/backlog") return { data: { tickets: [] }, response: { status: 200 } };
		const { project = "web", status } = options.params.query ?? {};
		const tasks = status ? [] : [task(project, `${project}-first`), task(project, `${project}-second`)];
		return { data: { tasks, projects: [{ projectId: project, slots: { used: 0, limit: 3 }, hold }] }, response: { status: 200 } };
	});
}

const wrap = (children: ReactNode) =>
	render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{children}</QueryClientProvider>);

function Lane({ hostId }: { hostId?: string }) {
	const backlog = useBacklog("web", { hostId, enabled: true });
	return <QueuedLane backlog={backlog} projectId="web" hostId={hostId} scopeKey="web" where="web" onOpenSession={() => undefined} />;
}

function Tab() {
	const backlog = useBacklog("web", { enabled: true });
	return <BacklogView backlog={backlog} projectId="web" sessions={[]} onOpenSession={() => undefined} />;
}

const rows = () => screen.getAllByRole("listitem");

describe("a held queue", () => {
	const openGlobalSettings = vi.fn();
	beforeEach(() => {
		window.localStorage.clear();
		GET.mockReset();
		openGlobalSettings.mockReset();
		useUiStore.setState({ openGlobalSettings, developerMode: false, diagnostics: false });
	});

	it("says why on the lane, marks only the next task and leads to the account", async () => {
		serve(account);
		wrap(<Lane />);
		const notice = await screen.findByRole("status");
		expect(notice).toHaveTextContent("Held: your default Claude Code account has used its limit. Resets ");
		expect(within(rows()[0]).getByLabelText("Held")).toBeInTheDocument();
		expect(within(rows()[1]).queryByLabelText("Held")).not.toBeInTheDocument();
		await userEvent.click(within(notice).getByRole("button", { name: "Accounts" }));
		expect(openGlobalSettings).toHaveBeenCalledWith("harness", { focusAgentId: "claude-code", hostId: undefined });
	});

	it("says why on the Backlog tab and opens the memory window", async () => {
		useUiStore.setState({ developerMode: true, diagnostics: true });
		serve(memory);
		wrap(<Tab />);
		const notice = await screen.findByRole("status");
		expect(notice).toHaveTextContent("Held: this computer is critically low on memory. Starts resume when it eases.");
		expect(within(rows()[0]).getByLabelText("Held")).toBeInTheDocument();
		await userEvent.click(within(notice).getByRole("button", { name: "Memory" }));
		expect(screen.getByText("memory window")).toBeInTheDocument();
	});

	// The window only reads memory with Diagnostics on, so it would never load.
	it.each([
		{ developerMode: false, diagnostics: false },
		{ developerMode: true, diagnostics: false },
		{ developerMode: false, diagnostics: true },
	])("says why without a memory link when Diagnostics cannot show it (%o)", async (settings) => {
		useUiStore.setState(settings);
		serve(memory);
		wrap(<Tab />);
		const notice = await screen.findByRole("status");
		expect(notice).toHaveTextContent("Held: this computer is critically low on memory.");
		expect(within(notice).queryByRole("button")).not.toBeInTheDocument();
	});

	it("names another machine, and offers no memory window for it", async () => {
		useUiStore.setState({ developerMode: true, diagnostics: true });
		serve(memory);
		wrap(<Lane hostId="m4" />);
		const notice = await screen.findByRole("status");
		expect(notice).toHaveTextContent("Held: M4 is critically low on memory.");
		expect(within(notice).queryByRole("button")).not.toBeInTheDocument();
	});

	const queueProject = (id: string) => ({ key: `local:${id}`, offline: false, workspace: { id, name: id, sessions: [] } }) as unknown as QueueProject;

	it("says a memory hold once for the machine on the Backlog page", async () => {
		projects.current = [queueProject("web"), queueProject("api")];
		serve(memory);
		wrap(<BacklogPage />);
		expect(await screen.findByText(/no queue starts anything until it eases/)).toBeInTheDocument();
		expect(await screen.findByText("Task api-first")).toBeInTheDocument();
		expect(screen.getAllByRole("status")).toHaveLength(1);
		expect(screen.getAllByLabelText("Held")).toHaveLength(2);
	});

	it("says an account hold on each held project of the Backlog page", async () => {
		projects.current = [queueProject("web"), queueProject("api")];
		serve(account);
		wrap(<BacklogPage />);
		expect(await screen.findByText("Task api-first")).toBeInTheDocument();
		expect(screen.getAllByRole("status")).toHaveLength(2);
	});

	it("says nothing when nothing is held", async () => {
		serve(undefined);
		wrap(<Lane />);
		expect(await screen.findByText("Task web-first")).toBeInTheDocument();
		expect(screen.queryByRole("status")).not.toBeInTheDocument();
		expect(screen.queryByLabelText("Held")).not.toBeInTheDocument();
	});
});
