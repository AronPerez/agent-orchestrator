import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useBacklog, type BacklogTask } from "../../hooks/useBacklog";
import "../../i18n";
import type { WorkspaceSession } from "../../types/workspace";
import { BacklogView } from "./BacklogView";

const { GET, POST } = vi.hoisted(() => ({ GET: vi.fn(), POST: vi.fn() }));

vi.mock("../../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET, POST }) }));

const task = (id: string, extra: Partial<BacklogTask> = {}): BacklogTask => ({
	id,
	projectId: "demo",
	name: id,
	prompt: `Do ${id}`,
	priority: "normal",
	status: "queued",
	position: 0,
	attemptCount: 0,
	createdBy: "human",
	createdAt: new Date(Date.now() - 60_000).toISOString(),
	updatedAt: new Date().toISOString(),
	...extra,
});

const session = (id: string, issueId?: string) =>
	({ id, title: `Session ${id}`, issueId, status: "working", prs: [], provider: "claude-code", updatedAt: new Date().toISOString() }) as unknown as WorkspaceSession;

const live = [task("running-one", { status: "running", sessionId: "demo-1" }), task("waiting-one", { priority: "high" })];
const history = [
	...live,
	task("expired-one", { status: "expired", priority: "low", issueId: "github:acme/demo#4", harness: "codex", model: "gpt-x", effort: "high" }),
	task("finished-one", { status: "finished", sessionId: "demo-3" }),
	task("long-gone", { status: "failed", updatedAt: new Date(Date.now() - 30 * 24 * 3_600_000).toISOString() }),
];
const sessions = [session("demo-1"), session("demo-2", "github:acme/demo#9"), session("demo-3", "github:acme/demo#8")];

function View({ intakeOn, offlineHost }: { intakeOn?: boolean; offlineHost?: string }) {
	const backlog = useBacklog("demo", { enabled: !offlineHost });
	return <BacklogView backlog={backlog} projectId="demo" intakeOn={intakeOn} offlineHost={offlineHost} sessions={sessions} onOpenSession={() => undefined} />;
}

const renderView = (props: { intakeOn?: boolean; offlineHost?: string } = {}) =>
	render(
		<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
			<View {...props} />
		</QueryClientProvider>,
	);

describe("BacklogView", () => {
	beforeEach(() => {
		GET.mockReset().mockImplementation(async (_path: string, options: { params: { query: { status?: string } } }) => ({
			data: { tasks: options.params.query.status ? history.filter((item) => item.status === options.params.query.status) : live, projects: [{ projectId: "demo", slots: { used: 1, limit: 3 } }] },
			response: { status: 200 },
		}));
		POST.mockReset().mockResolvedValue({});
	});

	it("shows running, waiting and intake work, keeping intake out of the queue's own", async () => {
		renderView({ intakeOn: true });
		expect(await screen.findByText("Session demo-2")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "running-one" })).toBeEnabled();
		expect(screen.getByText("waiting-one")).toBeInTheDocument();
		// demo-3 carries a ticket too, but a queue task started it.
		expect(screen.queryByText("Session demo-3")).not.toBeInTheDocument();
		expect(screen.getByText("1 of 3 slots")).toBeInTheDocument();
	});

	it("lists what ended this week and queues an expired task again as it was", async () => {
		renderView();
		await userEvent.click(await screen.findByRole("button", { name: "Ended in the last 7 days" }));
		expect(screen.getByText("finished-one")).toBeInTheDocument();
		expect(screen.queryByText("long-gone")).not.toBeInTheDocument();
		expect(screen.getAllByRole("button", { name: "Queue again" })).toHaveLength(1);
		await userEvent.click(screen.getByRole("button", { name: "Queue again" }));
		await waitFor(() =>
			expect(POST).toHaveBeenCalledWith("/api/v1/projects/{id}/backlog", {
				params: { path: { id: "demo" } },
				body: { prompt: "Do expired-one", priority: "low", name: "expired-one", issueId: "github:acme/demo#4", harness: "codex", model: "gpt-x", effort: "high" },
			}),
		);
	});

	it("reads what ended on its own, however long the queue is", async () => {
		const answer = GET.getMockImplementation()!;
		GET.mockImplementation(async (path: string, options: { params: { query: { status?: string } } }) => {
			// Live rows fill every page of the unfiltered list.
			if (!options.params.query.status) return { data: { tasks: live, nextOffset: 500 }, response: { status: 200 } };
			return answer(path, options);
		});
		renderView();
		await userEvent.click(await screen.findByRole("button", { name: "Ended in the last 7 days" }));
		expect(screen.getByText("finished-one")).toBeInTheDocument();
		expect(GET).not.toHaveBeenCalledWith("/api/v1/backlog", { params: { query: expect.objectContaining({ all: true }) } });
		expect(screen.queryByText("Older tasks are not shown.")).not.toBeInTheDocument();
	});

	it("says so when there are more ended tasks than one read returns", async () => {
		const answer = GET.getMockImplementation()!;
		GET.mockImplementation(async (path: string, options: { params: { query: { status?: string } } }) => {
			const reply = await answer(path, options);
			return options.params.query.status === "finished" ? { ...reply, data: { ...reply.data, nextOffset: 500 } } : reply;
		});
		renderView();
		await userEvent.click(await screen.findByRole("button", { name: "Ended in the last 7 days" }));
		expect(screen.getByText("Older tasks are not shown.")).toBeInTheDocument();
	});

	it("reads nothing from a machine that is not connected", () => {
		renderView({ offlineHost: "M4" });
		expect(screen.getByText("Connect to M4 to see its queue.")).toBeInTheDocument();
		expect(GET).not.toHaveBeenCalled();
	});
});
