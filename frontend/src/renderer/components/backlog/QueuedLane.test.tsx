import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useBacklog, type BacklogTask } from "../../hooks/useBacklog";
import "../../i18n";
import { QueuedLane } from "./QueuedLane";

const { GET, POST, PUT, DELETE } = vi.hoisted(() => ({ GET: vi.fn(), POST: vi.fn(), PUT: vi.fn(), DELETE: vi.fn() }));

vi.mock("../../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET, POST, PUT, DELETE }) }));

const task = (id: string, priority: BacklogTask["priority"], extra: Partial<BacklogTask> = {}): BacklogTask => ({
	id,
	projectId: "demo",
	name: "",
	prompt: `Do ${id}\nwith details`,
	priority,
	status: "queued",
	position: 0,
	attemptCount: 0,
	createdBy: "human",
	createdAt: new Date(Date.now() - 60_000).toISOString(),
	updatedAt: new Date().toISOString(),
	...extra,
});

function serve(tasks: BacklogTask[], slots = { used: 1, limit: 3 }) {
	GET.mockImplementation(async (path: string) =>
		path === "/api/v1/projects/{id}/tickets"
			? { data: { provider: "github", repo: "acme/demo", tickets: [] } }
			: path === "/api/v1/backlog"
			? { data: { tasks, projects: [{ projectId: "demo", slots }] }, response: { status: 200 } }
			: { data: { status: "ok", project: { id: "demo", name: "Demo", configRevision: "r2", config: { defaultBranch: "develop", concurrency: { maxStartsPerPass: 1 } } } } },
	);
}

function Lane({ offlineHost }: { offlineHost?: string }) {
	const backlog = useBacklog("demo", { enabled: !offlineHost });
	return <QueuedLane backlog={backlog} projectId="demo" scopeKey="demo" where="Demo" offlineHost={offlineHost} onOpenSession={() => undefined} />;
}

const renderLane = (props: { offlineHost?: string } = {}) =>
	render(
		<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
			<Lane {...props} />
		</QueryClientProvider>,
	);

describe("QueuedLane", () => {
	beforeEach(() => {
		window.localStorage.clear();
		GET.mockReset();
		POST.mockReset().mockResolvedValue({});
		PUT.mockReset().mockResolvedValue({});
		DELETE.mockReset().mockResolvedValue({});
	});

	it("lists waiting tasks by priority, numbered in the order they start", async () => {
		serve([task("first", "urgent"), task("second", "normal", { issueId: "github:acme/demo#7" }), task("gone", "low", { status: "running", sessionId: "demo-1" })]);
		renderLane();
		const rows = await screen.findAllByRole("listitem");
		expect(rows.map((row) => row.textContent)).toEqual([
			expect.stringMatching(/^1Do first/),
			expect.stringMatching(/^2Do second#7/),
		]);
		expect(screen.getAllByRole("heading").map((heading) => heading.textContent)).toEqual(["Urgent", "Normal"]);
		expect(screen.getByText("1 of 3 slots")).toBeInTheDocument();
	});

	it("moves a task to the front and removes one only after confirming", async () => {
		serve([task("a", "normal")]);
		renderLane();
		await userEvent.click(await screen.findByRole("button", { name: "Actions for Do a" }));
		await userEvent.click(screen.getByRole("menuitem", { name: "Move to front" }));
		await waitFor(() => expect(POST).toHaveBeenCalledWith("/api/v1/backlog/{taskId}/bump", { params: { path: { taskId: "a" } }, body: { priority: undefined } }));

		await userEvent.click(screen.getByRole("button", { name: "Actions for Do a" }));
		await userEvent.click(screen.getByRole("menuitem", { name: "Remove from queue" }));
		expect(DELETE).not.toHaveBeenCalled();
		await userEvent.click(within(screen.getByRole("dialog")).getByRole("button", { name: "Remove" }));
		await waitFor(() => expect(DELETE).toHaveBeenCalledWith("/api/v1/backlog/{taskId}", { params: { path: { taskId: "a" } } }));
	});

	it("queues a written task", async () => {
		serve([task("a", "normal")]);
		renderLane();
		await userEvent.click(await screen.findByRole("button", { name: "Add" }));
		await userEvent.click(screen.getByRole("tab", { name: "Write one" }));
		await userEvent.type(screen.getByRole("textbox", { name: "Task" }), "Fix the flaky test");
		await userEvent.click(screen.getByRole("button", { name: "Queue task" }));
		await waitFor(() =>
			expect(POST).toHaveBeenCalledWith("/api/v1/projects/{id}/backlog", {
				params: { path: { id: "demo" } },
				body: { prompt: "Fix the flaky test", priority: "normal" },
			}),
		);
	});

	it("raises the limit without dropping the rest of the project's settings", async () => {
		serve([task("a", "normal")]);
		renderLane();
		await userEvent.click(await screen.findByRole("button", { name: "Raise the limit" }));
		await waitFor(() =>
			expect(PUT).toHaveBeenCalledWith("/api/v1/projects/{id}", {
				params: { path: { id: "demo" } },
				body: { displayName: "Demo", baseRevision: "r2", config: { defaultBranch: "develop", concurrency: { maxStartsPerPass: 1, maxConcurrent: 4 } } },
			}),
		);
	});

	it("starts folded while nothing waits, and remembers that it was opened", async () => {
		serve([]);
		const view = renderLane();
		await userEvent.click(await screen.findByRole("button", { name: "Show the Queued lane" }));
		expect(screen.getByText("Nothing queued")).toBeInTheDocument();
		view.unmount();
		renderLane();
		expect(await screen.findByText("Nothing queued")).toBeInTheDocument();
	});

	// Work started straight from the queue fills slots while nothing waits.
	it("shows the slots in use on the folded strip", async () => {
		serve([], { used: 2, limit: 3 });
		renderLane();
		const strip = await screen.findByRole("button", { name: "Show the Queued lane" });
		await waitFor(() => expect(strip).toHaveTextContent("2/3"));
		expect(strip).toHaveAccessibleDescription("2 of 3 slots");
	});

	it("keeps the folded strip quiet while no slot is used", async () => {
		serve([], { used: 0, limit: 3 });
		renderLane();
		const strip = await screen.findByRole("button", { name: "Show the Queued lane" });
		await waitFor(() => expect(strip).toHaveTextContent("0"));
		expect(strip).not.toHaveTextContent("0/3");
		expect(strip).not.toHaveAccessibleDescription();
	});

	it("keeps what is being typed when another task arrives and unfolds the lane", async () => {
		serve([]);
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		render(
			<QueryClientProvider client={client}>
				<Lane />
			</QueryClientProvider>,
		);
		await screen.findByRole("button", { name: "Show the Queued lane" });
		await userEvent.click(screen.getByRole("button", { name: "Add a task" }));
		await userEvent.click(screen.getByRole("tab", { name: "Write one" }));
		await userEvent.type(screen.getByRole("textbox", { name: "Task" }), "Half written");
		serve([task("from-elsewhere", "normal")]);
		await client.refetchQueries();
		await screen.findByText("Do from-elsewhere");
		expect(screen.getByRole("textbox", { name: "Task" })).toHaveValue("Half written");
	});

	const endedTasks = [
		task("broke", "high", { status: "failed", errorMessage: "Workspace could not be created.", harness: "codex" }),
		task("done", "normal", { status: "finished" }),
		task("old", "normal", { status: "expired", updatedAt: new Date(Date.now() - 8 * 24 * 3_600_000).toISOString() }),
	];
	/** The live queue, and each ended status on its own, as the daemon answers. */
	const serveWithHistory = (live: BacklogTask[]) =>
		GET.mockImplementation(async (path: string, options: { params: { query?: { status?: string } } }) => {
			const status = options.params.query?.status;
			const tasks = status ? endedTasks.filter((candidate) => candidate.status === status) : live;
			return path === "/api/v1/backlog" ? { data: { tasks, projects: [{ projectId: "demo", slots: { used: 0, limit: 3 } }] }, response: { status: 200 } } : { data: undefined };
		});

	it("keeps the week's ended tasks folded under the queue, and queues one again as it was", async () => {
		serveWithHistory([task("a", "normal")]);
		renderLane();
		const toggle = await screen.findByRole("button", { name: /Ended in the last 7 days/ });
		expect(toggle).toHaveTextContent("2");
		expect(screen.queryByText("Do broke")).not.toBeInTheDocument();

		await userEvent.click(toggle);
		expect(screen.getByText("Workspace could not be created.")).toBeInTheDocument();
		expect(screen.getByText("Finished")).toBeInTheDocument();
		expect(screen.queryByText("Do old")).not.toBeInTheDocument();
		// A finished task is not offered again.
		expect(screen.getAllByRole("button", { name: /^Queue again/ })).toHaveLength(1);
		await userEvent.click(screen.getByRole("button", { name: "Queue again: Do broke" }));
		await waitFor(() =>
			expect(POST).toHaveBeenCalledWith("/api/v1/projects/{id}/backlog", {
				params: { path: { id: "demo" } },
				body: { prompt: "Do broke\nwith details", priority: "high", harness: "codex" },
			}),
		);
	});

	it("reads the ended tasks only once the lane is open", async () => {
		serveWithHistory([]);
		renderLane();
		await userEvent.click(await screen.findByRole("button", { name: "Show the Queued lane" }));
		expect(GET.mock.calls.filter(([, options]) => options.params.query?.status)).not.toHaveLength(0);
		await screen.findByRole("button", { name: /Ended in the last 7 days/ });
	});

	it("asks nothing about ended tasks while folded", async () => {
		serveWithHistory([]);
		renderLane();
		await screen.findByRole("button", { name: "Show the Queued lane" });
		expect(GET.mock.calls.filter(([, options]) => options.params.query?.status)).toHaveLength(0);
	});

	it("shows no counts for a machine that is not connected", () => {
		renderLane({ offlineHost: "M4" });
		expect(screen.getByText("Connect to M4 to see its queue.")).toBeInTheDocument();
		expect(screen.queryByText(/slots/)).not.toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Add" })).toBeDisabled();
		expect(GET).not.toHaveBeenCalled();
	});
});
