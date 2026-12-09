import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { useBacklog } from "../../hooks/useBacklog";
import "../../i18n";
import { useUiStore } from "../../stores/ui-store";
import { AddToQueue, AddToQueueDialog, ticketPrompt } from "./AddToQueue";

const { GET, POST } = vi.hoisted(() => ({ GET: vi.fn(), POST: vi.fn() }));

vi.mock("../../lib/host-clients", () => ({ clientForSessionHost: () => ({ GET, POST }) }));

const ticket = (ref: string, extra: Record<string, unknown> = {}) => ({
	id: `github:acme/demo${ref}`,
	ref,
	title: `Ticket ${ref}`,
	url: `https://example.test/${ref}`,
	labels: [],
	assignees: [],
	...extra,
});

const tickets = [ticket("#1", { priority: "urgent" }), ticket("#2"), ticket("#3"), ticket("#4")];

function serve(ticketAnswer: unknown = { data: { provider: "github", repo: "acme/demo", tickets } }) {
	GET.mockImplementation(async (path: string) =>
		path === "/api/v1/projects/{id}/tickets"
			? ticketAnswer
			: { data: { tasks: [{ id: "t", issueId: "github:acme/demo#3", status: "queued" }], projects: [] }, response: { status: 200 } },
	);
}

let running = new Set<string>(["github:acme/demo#4"]);

function Picker({ mode, onDone }: { mode: "dialog" | "panel"; onDone?: () => void }) {
	const backlog = useBacklog("demo", { enabled: true });
	return <AddToQueue backlog={backlog} projectId="demo" mode={mode} onDone={onDone} runningIssues={running} />;
}

const renderPicker = (mode: "dialog" | "panel" = "dialog", onDone?: () => void) => {
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	const tree = () => (
		<QueryClientProvider client={client}>
			<Picker mode={mode} onDone={onDone} />
		</QueryClientProvider>
	);
	const view = render(tree());
	return { ...view, rerenderPicker: () => view.rerender(tree()) };
};

const queued = () => POST.mock.calls.map(([, options]) => options.body);

describe("AddToQueue", () => {
	beforeEach(() => {
		window.localStorage.clear();
		GET.mockReset();
		POST.mockReset().mockResolvedValue({});
		running = new Set(["github:acme/demo#4"]);
		serve();
	});

	it("queues the picked tickets with their own priority, without their text in the prompt", async () => {
		const done = vi.fn();
		renderPicker("dialog", done);
		await userEvent.click(await screen.findByRole("checkbox", { name: "#1 Ticket #1" }));
		await userEvent.click(screen.getByRole("checkbox", { name: "#2 Ticket #2" }));
		await userEvent.click(screen.getByRole("button", { name: "Queue selected (2)" }));
		await waitFor(() => expect(done).toHaveBeenCalled());
		expect(queued()).toEqual([
			{ prompt: ticketPrompt(tickets[0]), name: "Ticket #1", issueId: "github:acme/demo#1", priority: "urgent" },
			{ prompt: ticketPrompt(tickets[1]), name: "Ticket #2", issueId: "github:acme/demo#2", priority: "normal" },
		]);
		expect(queued()[0].prompt).not.toContain("Ticket #1");
	});

	it("does not offer a ticket that is already queued or running", async () => {
		renderPicker();
		expect(await screen.findByRole("checkbox", { name: "#3 Ticket #3" })).toBeDisabled();
		expect(screen.getByRole("checkbox", { name: "#4 Ticket #4" })).toBeDisabled();
		expect(screen.getByText("Running")).toBeInTheDocument();
		expect(screen.getByText("Queued")).toBeInTheDocument();
	});

	it("recognises a ticket worked under its short number", async () => {
		running = new Set(["2", "#4"]);
		renderPicker();
		expect(await screen.findByRole("checkbox", { name: "#2 Ticket #2" })).toBeDisabled();
		expect(screen.getByRole("checkbox", { name: "#4 Ticket #4" })).toBeDisabled();
		expect(screen.getByRole("checkbox", { name: "#1 Ticket #1" })).toBeEnabled();
	});

	it("does not send a pick that someone else queued meanwhile", async () => {
		const view = renderPicker();
		await userEvent.click(await screen.findByRole("checkbox", { name: "#1 Ticket #1" }));
		await userEvent.click(screen.getByRole("checkbox", { name: "#2 Ticket #2" }));
		running = new Set(["github:acme/demo#2"]);
		view.rerenderPicker();
		await userEvent.click(screen.getByRole("button", { name: "Queue selected (1)" }));
		await waitFor(() => expect(queued()).toHaveLength(1));
		expect(queued()[0].issueId).toBe("github:acme/demo#1");
	});

	it("stops sending the rest once it is closed", async () => {
		let release = () => {};
		POST.mockImplementationOnce(() => new Promise((resolve) => { release = () => resolve({}); }));
		const view = renderPicker();
		await userEvent.click(await screen.findByRole("checkbox", { name: "#1 Ticket #1" }));
		await userEvent.click(screen.getByRole("checkbox", { name: "#2 Ticket #2" }));
		await userEvent.click(screen.getByRole("button", { name: "Queue selected (2)" }));
		view.unmount();
		release();
		await new Promise((resolve) => setTimeout(resolve, 20));
		expect(queued()).toHaveLength(1);
	});

	it("rechecks each pick before sending it, for one queued while the batch was going out", async () => {
		POST.mockImplementationOnce(async () => {
			GET.mockImplementation(async (path: string) =>
				path === "/api/v1/projects/{id}/tickets"
					? { data: { provider: "github", repo: "acme/demo", tickets } }
					: { data: { tasks: [{ id: "t2", issueId: "acme/demo#2", status: "queued" }], projects: [] }, response: { status: 200 } },
			);
			return {};
		});
		const done = vi.fn();
		renderPicker("dialog", done);
		await userEvent.click(await screen.findByRole("checkbox", { name: "#1 Ticket #1" }));
		await userEvent.click(screen.getByRole("checkbox", { name: "#2 Ticket #2" }));
		await userEvent.click(screen.getByRole("button", { name: "Queue selected (2)" }));
		await waitFor(() => expect(done).toHaveBeenCalled());
		expect(queued().map((body) => body.issueId)).toEqual(["github:acme/demo#1"]);
	});

	// The dialog stays mounted for its close animation, so unmounting is too late.
	it("stops sending the rest when Cancel is pressed, while the dialog is still there", async () => {
		let release = () => {};
		POST.mockImplementationOnce(() => new Promise((resolve) => { release = () => resolve({}); }));
		function Dialog() {
			const backlog = useBacklog("demo", { enabled: true });
			return <AddToQueueDialog open onOpenChange={() => undefined} where="demo" backlog={backlog} projectId="demo" />;
		}
		render(
			<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
				<Dialog />
			</QueryClientProvider>,
		);
		await userEvent.click(await screen.findByRole("checkbox", { name: "#1 Ticket #1" }));
		await userEvent.click(screen.getByRole("checkbox", { name: "#2 Ticket #2" }));
		await userEvent.click(screen.getByRole("button", { name: "Queue selected (2)" }));
		await userEvent.click(screen.getByRole("button", { name: "Cancel" }));
		release();
		await new Promise((resolve) => setTimeout(resolve, 20));
		expect(queued()).toHaveLength(1);
	});

	it("queues one ticket per press in the side panel", async () => {
		renderPicker("panel");
		await userEvent.click(await screen.findByRole("button", { name: "Queue: #2" }));
		await waitFor(() => expect(queued()).toHaveLength(1));
		expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
	});

	it("keeps what is left selected when a ticket cannot be queued", async () => {
		POST.mockResolvedValueOnce({}).mockResolvedValue({ error: { message: "Queue is full" } });
		const done = vi.fn();
		renderPicker("dialog", done);
		await userEvent.click(await screen.findByRole("checkbox", { name: "#1 Ticket #1" }));
		await userEvent.click(screen.getByRole("checkbox", { name: "#2 Ticket #2" }));
		await userEvent.click(screen.getByRole("button", { name: "Queue selected (2)" }));
		expect(await screen.findByRole("alert")).toBeInTheDocument();
		expect(screen.getByRole("button", { name: "Queue selected (1)" })).toBeEnabled();
		expect(done).not.toHaveBeenCalled();
	});

	it("reads Linear for the typed team, and points at the connector when it cannot", async () => {
		const openGlobalSettings = vi.fn();
		useUiStore.setState({ openGlobalSettings });
		serve({ error: { code: "TICKETS_LINEAR_NOT_CONNECTED", message: "Linear could not be read." } });
		renderPicker();
		await userEvent.click(screen.getByRole("tab", { name: "Linear" }));
		await userEvent.type(screen.getByRole("textbox", { name: "Team key" }), "ABC");
		await waitFor(() =>
			expect(GET).toHaveBeenCalledWith("/api/v1/projects/{id}/tickets", {
				params: { path: { id: "demo" }, query: { q: undefined, source: "linear", team: "ABC", assignee: undefined } },
			}),
		);
		await userEvent.click(await screen.findByRole("button", { name: "Open connector settings" }));
		expect(openGlobalSettings).toHaveBeenCalledWith("connectors", { hostId: undefined });
	});
});
