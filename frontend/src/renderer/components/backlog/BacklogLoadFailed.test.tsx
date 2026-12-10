import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import "../../i18n";
import { useBacklog } from "../../hooks/useBacklog";
import type { QueueProject } from "../../hooks/useQueueProjects";
import { BacklogPage } from "./BacklogPage";
import { QueuedLane } from "./QueuedLane";

const { GET, projects } = vi.hoisted(() => ({ GET: vi.fn(), projects: { current: [] as unknown[] } }));

vi.mock("../../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET, POST: vi.fn() }), labelForHost: () => "M4" }));
vi.mock("@tanstack/react-router", () => ({ useNavigate: () => vi.fn() }));
vi.mock("../PageTopbar", () => ({ PageTopbar: () => null, PageTopbarTitle: () => null }));
vi.mock("../../hooks/useQueueProjects", () => ({ useQueueProjects: () => ({ projects: projects.current, loading: false, failed: false }) }));
vi.mock("../../hooks/useProjectSettingsQuery", () => ({
	useProjectSettingsQuery: () => ({ query: { data: { config: { trackerIntake: { assignee: "alice" } } } } }),
}));

const FAILED = { error: { message: "boom" }, response: { status: 500 } };
const task = {
	id: "t", projectId: "web", name: "Task web", prompt: "t", priority: "normal", status: "queued", position: 1, attemptCount: 0,
	createdBy: "human", createdAt: new Date().toISOString(), updatedAt: new Date().toISOString(),
};
const LOADED = { data: { tasks: [task], projects: [{ projectId: "web", slots: { used: 0, limit: 3 } }] }, response: { status: 200 } };

/** The first read of the queue fails; the next one answers only when told to. */
function failThenWait() {
	let answer: (value: unknown) => void = () => undefined;
	let reads = 0;
	GET.mockImplementation((path: string, options: { params: { query?: { status?: string } } }) => {
		if (path !== "/api/v1/backlog") return Promise.resolve({ data: { provider: "github", repo: "acme/web", tickets: [] } });
		if (options.params.query?.status) return Promise.resolve({ data: { tasks: [] }, response: { status: 200 } });
		reads += 1;
		return reads === 1 ? Promise.resolve(FAILED) : new Promise((resolve) => (answer = resolve));
	});
	return (value: unknown) => answer(value);
}

const wrap = (children: ReactNode) =>
	render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{children}</QueryClientProvider>);

function Lane() {
	const backlog = useBacklog("web", { enabled: true });
	return <QueuedLane backlog={backlog} projectId="web" scopeKey="web" where="web" onOpenSession={() => undefined} />;
}

const surfaces = [
	{ name: "the Board lane", open: async () => void wrap(<Lane />) },
	{ name: "the Backlog page", open: async () => void wrap(<BacklogPage />) },
	{
		name: "New tickets on the Backlog page",
		open: async () => {
			wrap(<BacklogPage />);
			// Switch only once the queue's read has failed on the Queues view.
			await screen.findByRole("button", { name: "Retry" });
			await userEvent.click(screen.getByRole("button", { name: "New tickets" }));
		},
	},
];

describe("a queue that cannot be read", () => {
	beforeEach(() => {
		window.localStorage.clear();
		GET.mockReset();
		projects.current = [{ key: "local:web", offline: false, hostLabel: "M4", workspace: { id: "web", name: "web", sessions: [] } } as unknown as QueueProject];
	});

	// Each refetch puts a query with no data back to pending, which hid the error.
	it.each(surfaces)("keeps the error and Retry while reading again on $name", async ({ open }) => {
		const answer = failThenWait();
		await open();
		await userEvent.click(await screen.findByRole("button", { name: "Retry" }));
		expect(screen.getByText("Couldn't load the queue.")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
		expect(document.querySelector("[aria-busy=true]")).not.toBeInTheDocument();
		answer(LOADED);
		await vi.waitFor(() => expect(screen.queryByText("Couldn't load the queue.")).not.toBeInTheDocument());
	});

	// The "no backlog" answer is data, so it outlives a later failure.
	it.each([404, 501])("shows a failure that follows a %i, on the page and in New tickets", async (status) => {
		let reads = 0;
		GET.mockImplementation(async (path: string) => {
			if (path !== "/api/v1/backlog") return { data: { provider: "github", repo: "acme/web", tickets: [] } };
			reads += 1;
			return reads === 1 ? { response: { status } } : FAILED;
		});
		const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
		render(<QueryClientProvider client={client}><BacklogPage /></QueryClientProvider>);
		await screen.findByText("Update M4 to queue work there.");

		await act(() => client.refetchQueries({ queryKey: ["backlog"] }));
		expect(await screen.findByRole("button", { name: "Retry" })).toBeInTheDocument();
		expect(screen.getByText("Couldn't load the queue.")).toBeInTheDocument();
		await userEvent.click(screen.getByRole("button", { name: "New tickets" }));
		expect(await screen.findByRole("button", { name: "Retry" })).toBeInTheDocument();
	});

	it("says so on a folded lane, which opens to the error and Retry", async () => {
		window.localStorage.setItem("ao.board.queued-lane.v1", JSON.stringify({ web: true }));
		GET.mockResolvedValue(FAILED);
		wrap(<Lane />);
		const strip = screen.getByRole("button", { name: "Show the Queued lane" });
		await vi.waitFor(() => expect(strip).toHaveAccessibleDescription("Couldn't load the queue."));
		await userEvent.click(strip);
		expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
	});

	it("drops the error when the next read finds a machine with no backlog", async () => {
		const answer = failThenWait();
		wrap(<BacklogPage />);
		await userEvent.click(await screen.findByRole("button", { name: "Retry" }));
		answer({ response: { status: 404 } });
		expect(await screen.findByText("Update M4 to queue work there.")).toBeInTheDocument();
		expect(screen.queryByText("Couldn't load the queue.")).not.toBeInTheDocument();
	});
});
