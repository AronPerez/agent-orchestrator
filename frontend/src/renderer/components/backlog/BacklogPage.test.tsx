import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import "../../i18n";
import type { QueueProject } from "../../hooks/useQueueProjects";
import { LOCAL_HOST, refKey } from "../../lib/hosts";
import { useUiStore } from "../../stores/ui-store";
import { BacklogPage } from "./BacklogPage";

const { GET, POST, navigate, projects, settings } = vi.hoisted(() => ({
	GET: vi.fn(),
	POST: vi.fn(),
	navigate: vi.fn(),
	projects: { current: [] as unknown[] },
	settings: { current: {} as Record<string, unknown> },
}));

vi.mock("../../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET, POST }) }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => navigate }));
vi.mock("../PageTopbar", () => ({ PageTopbar: () => null, PageTopbarTitle: () => null }));
vi.mock("../../hooks/useQueueProjects", () => ({ useQueueProjects: () => ({ projects: projects.current, loading: false, failed: false }) }));
vi.mock("../../hooks/useProjectSettingsQuery", () => ({ useProjectSettingsQuery: () => ({ query: { data: { config: settings.current } } }) }));

const workspace = (id: string, name: string) => ({ id, name, path: "", sessions: [{ id: `${id}-1`, issueId: "github:acme/web#9", isTerminated: false }] });
const local = { key: "local:web", offline: false, workspace: workspace("web", "web-shop") } as unknown as QueueProject;
const remote = { key: "m4:api", hostId: "m4", hostLabel: "M4", offline: true, workspace: workspace("api", "api-server") } as unknown as QueueProject;

const task = (id: string, extra: Record<string, unknown> = {}) => ({
	id, projectId: "web", name: `Task ${id}`, prompt: id, priority: "normal", status: "queued", position: 1, attemptCount: 0,
	createdBy: "human", createdAt: new Date(Date.now() - 60_000).toISOString(), updatedAt: new Date().toISOString(), ...extra,
});
const ticket = (n: number, extra: Record<string, unknown> = {}) => ({
	id: `github:acme/web#${n}`, ref: `#${n}`, title: `Ticket ${n}`, url: `https://example.test/${n}`, labels: [], assignees: [], ...extra,
});

function serve(tasks: unknown[], tickets: unknown[]) {
	GET.mockImplementation(async (path: string) =>
		path === "/api/v1/projects/{id}/tickets"
			? { data: { provider: "github", repo: "acme/web", tickets } }
			: { data: { tasks, projects: [{ projectId: "web", slots: { used: 1, limit: 3 } }] }, response: { status: 200 } },
	);
}

const renderPage = () =>
	render(
		<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
			<BacklogPage />
		</QueryClientProvider>,
	);

describe("BacklogPage", () => {
	beforeEach(() => {
		window.localStorage.clear();
		GET.mockReset();
		POST.mockReset().mockResolvedValue({});
		navigate.mockReset();
		projects.current = [local, remote];
		settings.current = {};
		serve([task("a"), task("b", { priority: "urgent" })], []);
	});

	it("lists each project's queue, and nothing about a machine that is not connected", async () => {
		renderPage();
		const queues = await screen.findAllByTestId("backlog-project-queue");
		expect(queues).toHaveLength(2);
		expect(await within(queues[0]).findByText("1 of 3 slots")).toBeInTheDocument();
		expect(within(queues[0]).getByText("Task a")).toBeInTheDocument();
		expect(within(queues[1]).getByText("M4")).toBeInTheDocument();
		expect(within(queues[1]).getByText("Connect to M4 to see its queue.")).toBeInTheDocument();
		expect(within(queues[1]).queryByText(/slots/)).not.toBeInTheDocument();
		await userEvent.click(within(queues[0]).getByRole("button", { name: "Open board" }));
		expect(navigate).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "web" } });
	});

	it("opens the project's board with the queue lane unfolded from the slot line", async () => {
		projects.current = [local];
		serve([], []);
		window.localStorage.setItem("ao.board.queued-lane.v1", JSON.stringify({ "local/web": true, other: true }));
		renderPage();

		await userEvent.click(await screen.findByRole("button", { name: /1 of 3 slots/ }));
		expect(navigate).toHaveBeenCalledWith({ to: "/projects/$projectId", params: { projectId: "web" } });
		const folds = JSON.parse(window.localStorage.getItem("ao.board.queued-lane.v1")!) as Record<string, boolean>;
		expect(folds[refKey({ host: LOCAL_HOST, id: "web" })]).toBe(false);
		expect(folds.other).toBe(true);
	});

	it("asks how to choose tickets when a project has no rule, and opens its settings", async () => {
		const openProjectSettings = vi.fn();
		useUiStore.setState({ openProjectSettings });
		renderPage();
		await userEvent.click(await screen.findByRole("button", { name: "New tickets" }));
		const inbox = (await screen.findAllByTestId("backlog-project-inbox"))[0];
		await userEvent.click(within(inbox).getByRole("button", { name: "Project settings" }));
		expect(openProjectSettings).toHaveBeenCalledWith("web", undefined);
		expect(GET).not.toHaveBeenCalledWith("/api/v1/projects/{id}/tickets", expect.anything());
	});

	it("shows what the intake rule matches, minus what is queued or running, and queues or ignores", async () => {
		settings.current = { trackerIntake: { assignee: "alice", label: "ready" } };
		serve([task("a", { issueId: "github:acme/web#2" })], [ticket(1), ticket(2), ticket(3), ticket(9), ticket(4, { priority: "urgent" })]);
		renderPage();
		await userEvent.click(await screen.findByRole("button", { name: "New tickets" }));
		expect(await screen.findByText("Ticket 1")).toBeInTheDocument();
		expect(GET).toHaveBeenCalledWith("/api/v1/projects/{id}/tickets", { params: { path: { id: "web" }, query: { assignee: "alice", label: "ready" } } });
		expect(screen.queryByText("Ticket 2")).not.toBeInTheDocument(); // queued
		expect(screen.queryByText("Ticket 9")).not.toBeInTheDocument(); // a worker is on it

		await userEvent.click(screen.getByRole("button", { name: "Queue: #4" }));
		await waitFor(() =>
			expect(POST).toHaveBeenCalledWith("/api/v1/projects/{id}/backlog", expect.objectContaining({
				body: expect.objectContaining({ issueId: "github:acme/web#4", priority: "urgent", name: "Ticket 4" }),
			})),
		);

		await userEvent.click(screen.getByRole("button", { name: "Ignore: #1" }));
		expect(screen.queryByText("Ticket 1")).not.toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "Show 1 ignored" }));
		expect(await screen.findByText("Ticket 1")).toBeInTheDocument();
	});

	it("does not report a missing repository when Linear still has tickets", async () => {
		settings.current = { trackerIntake: { assignee: "alice" } };
		window.localStorage.setItem("ao.backlog.linear-team.local.web", "ABC");
		GET.mockImplementation(async (path: string, options: { params: { query: { source?: string } } }) => {
			if (path !== "/api/v1/projects/{id}/tickets") return { data: { tasks: [], projects: [] }, response: { status: 200 } };
			return options.params.query.source === "linear"
				? { data: { provider: "linear", repo: "", tickets: [ticket(7, { id: "linear:ABC-7", ref: "ABC-7" })] } }
				: { error: { code: "TICKETS_NO_REPOSITORY", message: "This project has no GitHub or GitLab repository to read tickets from." } };
		});
		renderPage();
		await userEvent.click(await screen.findByRole("button", { name: "New tickets" }));
		expect(await screen.findByText("Ticket 7")).toBeInTheDocument();
		expect(screen.queryByText(/no GitHub or GitLab repository/)).not.toBeInTheDocument();
	});

	it("reads Linear for the team chosen in the picker", async () => {
		window.localStorage.setItem("ao.backlog.linear-team.local.web", "ABC");
		serve([], [ticket(7, { id: "linear:ABC-7", ref: "ABC-7" })]);
		renderPage();
		await userEvent.click(await screen.findByRole("button", { name: "New tickets" }));
		expect(await screen.findByText("Ticket 7")).toBeInTheDocument();
		expect(GET).toHaveBeenCalledWith("/api/v1/projects/{id}/tickets", { params: { path: { id: "web" }, query: { source: "linear", team: "ABC", assignee: "me" } } });
	});

	const openNewTickets = async () => {
		await userEvent.click(await screen.findByRole("button", { name: "New tickets" }));
		return (await screen.findAllByTestId("backlog-project-inbox"))[0];
	};

	it("settles when the only ticket source has no repository", async () => {
		projects.current = [local];
		settings.current = { trackerIntake: { assignee: "alice" } };
		GET.mockImplementation(async (path: string) =>
			path === "/api/v1/projects/{id}/tickets"
				? { error: { code: "TICKETS_NO_REPOSITORY", message: "This project has no GitHub or GitLab repository to read tickets from." } }
				: { data: { tasks: [], projects: [] }, response: { status: 200 } },
		);
		renderPage();
		const inbox = await openNewTickets();
		expect(await within(inbox).findByText("No new tickets.")).toBeInTheDocument();
	});

	it("says a machine too old for a backlog needs an update, instead of loading for ever", async () => {
		projects.current = [{ ...remote, offline: false }];
		settings.current = { trackerIntake: { assignee: "alice" } };
		GET.mockImplementation(async (path: string) =>
			path === "/api/v1/projects/{id}/tickets"
				? { data: { provider: "github", repo: "acme/web", tickets: [ticket(1)] } }
				: { error: { message: "not found" }, response: { status: 404 } },
		);
		renderPage();
		expect(await screen.findByText("Update M4 to queue work there.")).toBeInTheDocument();
		const inbox = await openNewTickets();
		expect(await within(inbox).findByText("Update M4 to queue work there.")).toBeInTheDocument();
		expect(within(inbox).queryByRole("button", { name: "Queue: #1" })).not.toBeInTheDocument();
	});

	it("offers no Queue until the backlog has loaded, and a retry when it cannot be read", async () => {
		projects.current = [local];
		settings.current = { trackerIntake: { assignee: "alice" } };
		let fail = true;
		GET.mockImplementation(async (path: string) => {
			if (path === "/api/v1/projects/{id}/tickets") return { data: { provider: "github", repo: "acme/web", tickets: [ticket(1)] } };
			return fail
				? { error: { message: "boom" }, response: { status: 500 } }
				: { data: { tasks: [], projects: [] }, response: { status: 200 } };
		});
		renderPage();
		const inbox = await openNewTickets();
		expect(await within(inbox).findByRole("button", { name: "Queue: #1" })).toBeDisabled();
		expect(await within(inbox).findByText("Couldn't load the queue.")).toBeInTheDocument();
		fail = false;
		await userEvent.click(within(inbox).getByRole("button", { name: "Retry" }));
		await waitFor(() => expect(within(inbox).getByRole("button", { name: "Queue: #1" })).toBeEnabled());
	});

	it("says a queue is incomplete rather than empty when more of it was not read", async () => {
		projects.current = [local];
		GET.mockResolvedValue({ data: { tasks: [task("busy", { status: "running" })], projects: [], nextOffset: 500 }, response: { status: 200 } });
		renderPage();
		expect(await screen.findByText("Only the first 500 tasks are shown.")).toBeInTheDocument();
		expect(screen.queryByText("Nothing queued")).not.toBeInTheDocument();
	});

	it("shows a starting task as starting, and numbers only the waiting ones", async () => {
		projects.current = [local];
		serve([task("going", { status: "starting" }), task("next"), task("later")], []);
		renderPage();
		const rows = await screen.findAllByRole("listitem");
		expect(within(rows[0]).getByLabelText("Starting")).toBeInTheDocument();
		expect(rows.map((row) => row.textContent?.match(/^\d*/)?.[0])).toEqual(["", "1", "2"]);
	});
});
