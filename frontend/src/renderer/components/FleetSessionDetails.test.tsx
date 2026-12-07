import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { appI18n } from "../i18n";
import { FleetSessionDetails } from "./FleetSessionDetails";
import type { WorkspaceSession } from "../types/workspace";

const { get, resolveHost } = vi.hoisted(() => ({ get: vi.fn(), resolveHost: vi.fn() }));
// The block must not read anything: both ways to reach a daemon are watched.
vi.mock("../lib/api-client", () => ({ apiClient: { GET: get } }));
vi.mock("../lib/host-clients", () => ({
	clientForSessionHost: (hostId?: string) => {
		resolveHost(hostId);
		return { GET: get };
	},
}));

const orchestrator: WorkspaceSession = {
	id: "orch",
	workspaceId: "p",
	updatedAt: "2026-11-03T00:00:00Z",
	prs: [],
	workspaceName: "P",
	title: "Orchestrator",
	kind: "orchestrator",
	provider: "codex",
	status: "working",
};
const worker: WorkspaceSession = {
	...orchestrator,
	id: "worker",
	parentSessionId: "manager",
	title: "Implement login",
	kind: "worker",
	issueId: "TASK-1",
};

function renderDetails(session = orchestrator, parentName?: string) {
	const open = vi.fn();
	const close = vi.fn();
	const rendered = render(
		<FleetSessionDetails
			onClose={close}
			onOpen={open}
			parentName={parentName}
			roleLabel="Worker"
			session={session}
			statusLabel="Working"
		/>,
	);
	return { ...rendered, open, close };
}

beforeEach(() => {
	get.mockReset();
	resolveHost.mockClear();
});
afterEach(cleanup);

describe("FleetSessionDetails", () => {
	it("localizes its labels", async () => {
		await appI18n.changeLanguage("es");
		try {
			renderDetails();
			expect(screen.getByRole("group", { name: appI18n.t("fleet.selected") })).toBeInTheDocument();
			expect(screen.getByText(appI18n.t("fleet.work"))).toBeInTheDocument();
		} finally {
			await appI18n.changeLanguage("en");
		}
	});

	it("shows the session's work and parent, opens it and closes on Escape", () => {
		const { open, close } = renderDetails(worker, "Release coordination");
		expect(screen.getByText("TASK-1")).toBeInTheDocument();
		expect(screen.getByText("Worker · Working")).toBeInTheDocument();
		expect(screen.getByText("Spawned by Release coordination")).toBeInTheDocument();
		fireEvent.click(screen.getByRole("button", { name: "Open session" }));
		expect(open).toHaveBeenCalledTimes(1);
		fireEvent.keyDown(screen.getByRole("button", { name: "Open session" }), { key: "Escape" });
		expect(close).toHaveBeenCalledTimes(1);
	});

	it("says when no parent is recorded", () => {
		renderDetails(worker);
		expect(screen.getByText("No recorded parent. Older sessions may predate lineage tracking.")).toBeInTheDocument();
	});

	it("shows PR, checks and artifact details", () => {
		renderDetails({
			...worker,
			prs: [{ url: "https://example.test/pr/44", number: 44, state: "open", ci: "passing", review: "approved", mergeability: "clean", reviewComments: false, updatedAt: worker.updatedAt }],
			artifactFiles: [{ kind: "file", name: "evidence.txt", path: "evidence.txt", size: 12, updatedAt: worker.updatedAt }],
		});
		expect(screen.getByRole("link", { name: "PR #44" })).toHaveAttribute("href", "https://example.test/pr/44");
		expect(screen.getByText("CI: passing · Review: approved")).toBeVisible();
		expect(screen.getByText("Artifacts: 1 · Open session to inspect")).toBeVisible();
	});

	it("lists no reports or messages and reads nothing from a daemon", async () => {
		renderDetails(worker, "Release coordination");
		// Give any stray request a turn to start before checking that none did.
		await new Promise((resolve) => setTimeout(resolve, 0));
		expect(screen.queryByText("Communication")).not.toBeInTheDocument();
		expect(screen.queryByRole("list")).not.toBeInTheDocument();
		expect(get).not.toHaveBeenCalled();
		expect(resolveHost).not.toHaveBeenCalled();
	});
});
