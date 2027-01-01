import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { WorkspaceSession } from "../../types/workspace";

type Row = { id: string; requestedBy?: string; [field: string]: unknown };
type Call = { method: string; path: string; id?: string; body?: unknown };
const api = vi.hoisted(() => ({
	capabilities: [] as string[],
	rows: [] as Row[],
	calls: [] as Call[],
	listedOwn: [] as (boolean | undefined)[],
	refuse: undefined as { code: string; message: string } | undefined,
}));

vi.mock("./BotSessionList", () => ({ BotSessionList: () => null }));
vi.mock("./BotRepoAdder", () => ({ BotRepoAdder: () => null }));
vi.mock("../../hooks/useCloudCp", () => ({ useCloudCp: () => ({ client: {}, userId: "me" }) }));
vi.mock("../../hooks/useCloudOffering", () => ({ useCloudOffering: () => ({ features: [] }) }));
vi.mock("../../lib/host-clients", () => {
	const answer = (method: string) => async (path: string, init: { params: { path: { followUpId?: string } }; body?: unknown }) => {
		api.calls.push({ method, path, id: init.params.path.followUpId, body: init.body });
		return api.refuse ? { error: api.refuse } : { data: {} };
	};
	return {
		clientForSessionHost: () => ({
			GET: async (path: string, init?: { params: { query?: { own?: boolean } } }) => {
				if (path === "/api/v1/coordination/capabilities") return { data: { capabilities: api.capabilities } };
				const own = init?.params.query?.own;
				api.listedOwn.push(own);
				return { data: { followUps: api.rows.filter((row) => own || row.requestedBy !== "orchestrator") } };
			},
			POST: answer("POST"),
			PATCH: answer("PATCH"),
		}),
	};
});

import { useOrchestratorFollowUps } from "../../hooks/useOrchestratorFollowUps";
import { TooltipProvider } from "../ui/tooltip";
import { BotPanel } from "./BotPanel";
import { BotOpsProvider, type BotView } from "./bot-ops";

const bot: BotView = { id: "proj", name: "Atlas", color: "blue", repos: [], homeSessionId: "home", orchestrator: true };
const worker = (id: string, title: string, more: Partial<WorkspaceSession> = {}) => ({ id, title, kind: "worker", prs: [], ...more }) as unknown as WorkspaceSession;
const row = (id: string, more: Partial<Row>): Row => ({
	id, kind: "timer", targetKind: "worker", instruction: id, status: "open", createdAt: "2027-01-01T08:00:00Z", dueAt: "2027-01-10T15:00:00Z", requestedBy: "user", ...more,
});

function Panel() {
	const followUps = useOrchestratorFollowUps("proj", {});
	return (
		<BotOpsProvider
			ops={{
				saveRepos: vi.fn(), savingRepos: false, reposError: null, update: vi.fn(), updating: false, updateError: null, recentRepos: [],
				sessions: { data: [worker("w1", "Fix login"), worker("w2", "Helper", { parentSessionId: "w1" })], isLoading: false, failed: false },
				followUps,
			}}
		>
			<BotPanel bot={bot} />
		</BotOpsProvider>
	);
}

function show() {
	render(
		<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
			<TooltipProvider><Panel /></TooltipProvider>
		</QueryClientProvider>,
	);
}

const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
const choose = (label: string, option: string) => {
	fireEvent.keyDown(screen.getByRole("combobox", { name: label }), { key: "Enter" });
	fireEvent.click(screen.getByRole("option", { name: option }));
};
const changes = () => api.calls.map(({ method, id, body }) => ({ method, id, body }));

beforeEach(() => {
	Object.assign(api, { capabilities: ["follow-ups-manage"], rows: [], calls: [], listedOwn: [], refuse: undefined });
	Element.prototype.scrollIntoView ??= () => undefined;
	Element.prototype.hasPointerCapture ??= () => false;
});

describe("the orchestrator panel's reminders and watches", () => {
	it("lists the user's first, then the orchestrator's own under its name, and counts one of unknown origin as the user's", async () => {
		api.rows = [row("check the queue", { requestedBy: "orchestrator" }), row("stand up", {}), row("older one", { requestedBy: undefined })];
		show();
		const yours = await screen.findByRole("list", { name: "Reminders & watches" });
		expect(within(yours).getAllByRole("listitem").map((item) => item.dataset.followUpRow)).toEqual(["stand up", "older one"]);
		const own = screen.getByRole("list", { name: "Set by Atlas" });
		expect(within(own).getAllByRole("listitem").map((item) => item.dataset.followUpRow)).toEqual(["check the queue"]);
		expect(yours.compareDocumentPosition(own) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
	});

	it("offers only the list and removal on a service that can't do more, and never asks it for the orchestrator's own", async () => {
		api.capabilities = [];
		api.rows = [row("stand up", {})];
		show();
		await screen.findByText("stand up");
		expect(screen.getByRole("button", { name: "Remove stand up" })).toBeInTheDocument();
		expect(screen.queryByRole("button", { name: "Edit stand up" })).toBeNull();
		expect(screen.queryByRole("button", { name: "Add a reminder or watch" })).toBeNull();
		expect(api.listedOwn).toEqual([undefined]);
	});

	it("says there are none, and sets a reminder in the reader's own time zone", async () => {
		show();
		await screen.findByText("No reminders or watches");
		const add = screen.getByRole("button", { name: "Add a reminder or watch" });
		add.focus();
		fireEvent.click(add);
		fireEvent.click(screen.getByRole("button", { name: "Add" }));
		expect(screen.getByRole("dialog")).toHaveTextContent("Say what it is for.");
		const at = new Date(Date.now() + 3 * 86_400_000);
		at.setHours(9, 30, 0, 0);
		const day = `${at.getFullYear()}-${String(at.getMonth() + 1).padStart(2, "0")}-${String(at.getDate()).padStart(2, "0")}`;
		type("Text", "call the bank");
		type("Date", "2020-01-01");
		type("Time", "09:30");
		fireEvent.click(screen.getByRole("button", { name: "Add" }));
		expect(screen.getByRole("dialog")).toHaveTextContent("Pick a time in the future.");
		expect(api.calls).toEqual([]);
		type("Date", day);
		fireEvent.click(screen.getByRole("button", { name: "Add" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
		await waitFor(() => expect(add).toHaveFocus());
		expect(changes()).toEqual([{ method: "POST", id: undefined, body: { instruction: "call the bank", dueAt: at.toISOString() } }]);
	});

	it("sets a PR watch and a worker watch, offering only workers that report to the orchestrator", async () => {
		show();
		const add = await screen.findByRole("button", { name: "Add a reminder or watch" });
		fireEvent.click(add);
		choose("Type", "PR watch");
		type("Pull request", "not a pr");
		fireEvent.click(screen.getByRole("button", { name: "Add" }));
		expect(screen.getByRole("dialog")).toHaveTextContent("Enter a GitHub link or owner/repo#12.");
		type("Pull request", "acme/shop#12");
		choose("Wait", "For new commits");
		fireEvent.click(screen.getByRole("button", { name: "Add" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
		fireEvent.click(add);
		choose("Type", "PR watch");
		choose("Type", "Worker watch");
		expect(screen.getByRole("combobox", { name: "Wait" })).toHaveTextContent("Until it finishes");
		fireEvent.keyDown(screen.getByRole("combobox", { name: "Worker" }), { key: "Enter" });
		expect(screen.getAllByRole("option").map((option) => option.textContent)).toEqual(["Fix login"]);
		fireEvent.click(screen.getByRole("option", { name: "Fix login" }));
		type("Then", "open the PR");
		fireEvent.click(screen.getByRole("button", { name: "Add" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
		expect(api.calls.map((call) => call.body)).toEqual([
			{ instruction: "Tell me what happened", pr: "acme/shop#12", event: "new_commits" },
			{ instruction: "open the PR", workerId: "w1", event: "done" },
		]);
	});

	it("sends only what an edit changed, and keeps the form open with the reason when it is refused", async () => {
		api.rows = [
			row("stand up", { dueAt: "2027-01-10T15:00:42Z" }),
			row("own watch", { requestedBy: "orchestrator", kind: "event_watch", targetKind: "pr", relatedRef: "acme/shop#7", event: "ci_finished", dueAt: undefined, instruction: "merge it" }),
		];
		show();
		fireEvent.click(await screen.findByRole("button", { name: "Edit stand up" }));
		type("Text", "stretch");
		fireEvent.click(screen.getByRole("button", { name: "Save" }));
		await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());

		api.refuse = { code: "FOLLOW_UP_NOT_OPEN", message: "service words" };
		fireEvent.click(screen.getByRole("button", { name: "Edit acme/shop#7" }));
		expect(screen.getByRole("dialog", { name: "Edit watch" })).toHaveAccessibleDescription("acme/shop#7");
		choose("Wait", "Until it merges or closes");
		expect(screen.getByRole("dialog")).toHaveTextContent("Only what happens after you save counts.");
		fireEvent.click(screen.getByRole("button", { name: "Save" }));
		expect(await screen.findByText("It already went off or was removed.")).toBeInTheDocument();
		expect(changes()).toEqual([
			{ method: "PATCH", id: "stand up", body: { instruction: "stretch" } },
			{ method: "PATCH", id: "own watch", body: { event: "closed" } },
		]);
	});
});
