import { SidebarProvider } from "@/components/ui/sidebar";
import { TooltipProvider } from "@/components/ui/tooltip";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { Sidebar } from "./Sidebar";
import { STANDALONE_PROJECT_KIND, STANDALONE_WORKSPACE_ID, type WorkspaceSession, type WorkspaceSummary } from "../types/workspace";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { useSidebarOrderStore } from "../stores/sidebar-order-store";

// Real DndContext (Sidebar.test.tsx mocks it): proves session rows are wired to
// dnd-kit's KeyboardSensor with Space only, leaving Enter and F2 to the row.

const { getMock, navigateMock } = vi.hoisted(() => ({ getMock: vi.fn(), navigateMock: vi.fn() }));

vi.mock("./NotificationCenter", () => ({ NotificationCenter: () => <button type="button" aria-label="Notifications" /> }));
vi.mock("motion/react", async (importOriginal) => {
	const actual = await importOriginal<typeof import("motion/react")>();
	return { ...actual, AnimatePresence: ({ children }: { children: React.ReactNode }) => children };
});
vi.mock("../lib/cloud-session", () => ({
	useCloudSession: () => ({ configured: false, session: null, status: "unauthenticated", signIn: vi.fn(), signOut: vi.fn() }),
}));
vi.mock("../hooks/useCloudGate", () => ({ useCloudGate: () => ({ cloudEnabled: true, localEnabled: true, client: "" }) }));
vi.mock("../hooks/useSettings", () => ({
	useSettings: () => ({ settings: { trackerIntakeEnabled: true }, isLoading: false, error: undefined }),
}));
vi.mock("../lib/api-client", () => ({
	apiClient: { GET: getMock, POST: vi.fn() },
	hasTrustedApiBaseUrl: () => false,
	apiErrorMessage: () => "Request failed",
}));
vi.mock("@tanstack/react-router", async (importOriginal) => {
	const actual = await importOriginal<typeof import("@tanstack/react-router")>();
	return {
		...actual,
		useNavigate: () => navigateMock,
		useParams: () => ({}),
		useRouterState: ({ select }: { select: (state: { location: { pathname: string } }) => unknown }) =>
			select({ location: { pathname: "/" } }),
	};
});

const session = (id: string, title: string): WorkspaceSession => ({
	id,
	workspaceId: "proj-1",
	workspaceName: "Project One",
	title,
	provider: "claude-code",
	kind: "worker",
	branch: `session/${id}`,
	status: "working",
	updatedAt: "2026-06-30T00:00:00Z",
	prs: [],
});

const workspace: WorkspaceSummary = {
	id: "proj-1",
	name: "Project One",
	path: "/repo/project-one",
	orchestratorAgent: "claude-code",
	sessions: [session("proj-1-1", "fix login"), session("proj-1-2", "second task")],
};

beforeEach(() => {
	navigateMock.mockReset();
	getMock.mockReset().mockResolvedValue({ data: undefined, error: undefined });
	window.localStorage.setItem("ao.sidebar.expanded-projects", JSON.stringify([workspace.id]));
});

function renderSidebar(workspaces: WorkspaceSummary[] = [workspace], remoteHosts: RemoteHost[] = [], remoteWorkspaces: WorkspaceSummary[] = []) {
	const noop = () => vi.fn().mockResolvedValue(undefined);
	const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
	render(
		<QueryClientProvider client={client}>
			<TooltipProvider>
				<SidebarProvider>
					<Sidebar
						workspaces={workspaces}
						remoteHosts={remoteHosts}
						remoteWorkspaces={remoteWorkspaces}
						onCloneProject={noop()}
						onCreateProject={noop()}
						onInitializeProject={noop()}
						onRemoveProject={noop()}
						onCreateRemoteProject={noop()}
						onInitializeRemoteProject={noop()}
					/>
				</SidebarProvider>
			</TooltipProvider>
		</QueryClientProvider>,
	);
}

describe("Sidebar session rows with the real DndContext", () => {
	it("starts a keyboard drag on Space and cancels on Escape without opening the session", async () => {
		const user = userEvent.setup();
		renderSidebar();
		const row = screen.getByLabelText("Open fix login");
		row.focus();
		await user.keyboard(" ");
		await waitFor(() => expect(screen.getAllByRole("status").some((el) => /fix login|proj-1-1/.test(el.textContent ?? ""))).toBe(true));
		await user.keyboard("{Escape}");
		await waitFor(() => expect(screen.getAllByRole("status").some((el) => /cancelled/i.test(el.textContent ?? ""))).toBe(true));
		expect(navigateMock).not.toHaveBeenCalled();
	});

	it("leaves Enter to open the row and F2 to rename it", async () => {
		const user = userEvent.setup();
		renderSidebar();
		const row = screen.getByLabelText("Open fix login");
		row.focus();
		await user.keyboard("{Enter}");
		expect(navigateMock).toHaveBeenCalledTimes(1);
		expect(screen.getAllByRole("status").every((el) => !/picked up|cancelled|moved/i.test(el.textContent ?? ""))).toBe(true);
		await user.keyboard("{F2}");
		expect(screen.getByLabelText("Rename fix login")).toHaveFocus();
	});
});

describe("Sidebar hierarchy", () => {
	it("exposes project groups and removes collapsed sessions", async () => {
		const user = userEvent.setup();
		renderSidebar();
		const tree = screen.getByRole("tree", { name: "Sidebar" });
		const projects = screen.getByRole("treeitem", { name: "Projects" });
		const project = screen.getByRole("treeitem", { name: /Project One/ });
		const task = screen.getByRole("treeitem", { name: "Open fix login" });
		expect(tree.getAttribute("aria-owns")?.split(" ")).toContain(projects.id);
		expect(projects).toHaveAttribute("aria-level", "1");
		expect(document.getElementById(projects.getAttribute("aria-owns")!)?.getAttribute("aria-owns")?.split(" ")).toContain(project.id);
		expect(project).toHaveAttribute("aria-expanded", "true");
		expect(project).toHaveAttribute("aria-level", "2");
		const group = document.getElementById(project.getAttribute("aria-owns")!);
		expect(group).toHaveAttribute("role", "group");
		expect(group?.getAttribute("aria-owns")?.split(" ")).toContain(task.id);
		expect(task).toHaveAttribute("aria-level", "3");
		expect(task).not.toHaveAttribute("aria-expanded");
		expect(project.closest("[data-sidebar-nav-box]")!.querySelectorAll("[data-project-actions] button").length).toBeGreaterThan(0);
		project.focus();
		await user.keyboard("{ArrowLeft}");
		expect(project).toHaveAttribute("aria-expanded", "false");
		expect(project).not.toHaveAttribute("aria-owns");
		expect(screen.queryByRole("treeitem", { name: "Open fix login" })).toBeNull();
	});

	it("does not expose an empty project as expandable", () => {
		renderSidebar([{ ...workspace, sessions: [] }]);
		expect(screen.getByRole("treeitem", { name: /Project One/ })).not.toHaveAttribute("aria-expanded");
		expect(document.querySelector("[data-project-folder]")).not.toHaveAttribute("aria-expanded");
	});

	it("does not expose empty sections as expanded", () => {
		renderSidebar([]);
		expect(screen.getByRole("treeitem", { name: "Projects" })).not.toHaveAttribute("aria-expanded");
		expect(screen.getByRole("treeitem", { name: "Sessions" })).not.toHaveAttribute("aria-expanded");
	});

	it("keeps a hidden project node separate from its Show button", async () => {
		const user = userEvent.setup();
		useSidebarOrderStore.setState({ hiddenProjectKeys: ["hidden"] });
		renderSidebar([workspace, { ...workspace, id: "hidden", name: "Hidden project" }]);
		const toggle = screen.getByRole("treeitem", { name: "Hidden projects: 1" });
		await user.click(toggle);
		const hidden = screen.getByRole("treeitem", { name: "Hidden project" });
		const show = screen.getByRole("button", { name: "Show Hidden project" });
		expect(document.getElementById(toggle.getAttribute("aria-owns")!)?.getAttribute("aria-owns")?.split(" ")).toContain(hidden.id);
		expect(hidden).not.toHaveAttribute("aria-expanded");
		hidden.focus();
		await user.tab();
		expect(show).toHaveFocus();
		await user.tab({ shift: true });
		expect(hidden).toHaveFocus();
		await user.keyboard("{ArrowLeft}");
		expect(toggle).toHaveFocus();
		useSidebarOrderStore.setState({ hiddenProjectKeys: [] });
	});

	it("exposes remote projects and standalone sessions while excluding hidden projects", async () => {
		const user = userEvent.setup();
		useSidebarOrderStore.setState({ hiddenProjectKeys: ["hidden"] });
		const standalone: WorkspaceSummary = { id: STANDALONE_WORKSPACE_ID, name: "Scratchpad", kind: STANDALONE_PROJECT_KIND, path: "", sessions: [{ ...session("adhoc", "standalone task"), workspaceId: STANDALONE_WORKSPACE_ID }] };
		const remote = { ...workspace, id: "remote", name: "Remote project", hostId: "host", sessions: [{ ...session("remote-task", "remote task"), workspaceId: "remote", hostId: "host" }] };
		window.localStorage.setItem("ao.sidebar.expanded-projects", JSON.stringify([workspace.id, "remote"]));
		renderSidebar([workspace, standalone, { ...workspace, id: "hidden", name: "Hidden project" }], [{ hostId: "host", label: "Remote host", url: "http://example.test", status: "connected" }], [remote]);
		const remoteRow = screen.getByRole("treeitem", { name: /Remote project/ });
		expect(remoteRow).toHaveAttribute("aria-level", "2");
		expect(remoteRow).toHaveAttribute("aria-expanded", "true");
		const remoteTask = screen.getByRole("treeitem", { name: /Open remote task/ });
		expect(remoteTask).toHaveAttribute("aria-level", "3");
		expect(document.getElementById(remoteRow.getAttribute("aria-owns")!)?.getAttribute("aria-owns")?.split(" ")).toContain(remoteTask.id);
		const scratchpad = screen.getByRole("treeitem", { name: "Scratchpad" });
		const task = screen.getByRole("treeitem", { name: "Open standalone task" });
		expect(scratchpad).toHaveAttribute("aria-level", "2");
		expect(task).toHaveAttribute("aria-level", "3");
		expect(document.getElementById(scratchpad.getAttribute("aria-owns")!)?.getAttribute("aria-owns")?.split(" ")).toContain(task.id);
		expect(screen.queryByRole("treeitem", { name: "Hidden project" })).toBeNull();
		remoteRow.focus();
		await user.keyboard("{ArrowLeft}");
		expect(remoteRow).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByRole("treeitem", { name: /Open remote task/ })).toBeNull();
		useSidebarOrderStore.setState({ hiddenProjectKeys: [] });
	});
});

describe("Sidebar tree keyboard: one Tab stop, arrow keys between rows", () => {
	const sections = () => document.querySelector("[data-sidebar-sections]") as HTMLElement;
	const projectRow = () => document.querySelector<HTMLElement>('[data-sidebar-nav-row="project"]')!;
	const label = () => (document.activeElement as HTMLElement | null)?.getAttribute("aria-label") ?? document.activeElement?.textContent;
	// Session rows in the order the list shows them.
	const sessionRows = () => Array.from(document.querySelectorAll<HTMLElement>('[data-sidebar-nav-row="session"]'));

	it("moves between rows with Up, Down, Home and End", async () => {
		const user = userEvent.setup();
		renderSidebar();
		projectRow().focus();
		const [first, second] = sessionRows();
		await user.keyboard("{ArrowDown}");
		expect(first).toHaveFocus();
		await user.keyboard("{ArrowDown}");
		expect(second).toHaveFocus();
		await user.keyboard("{ArrowUp}{ArrowUp}");
		expect(projectRow()).toHaveFocus();
		await user.keyboard("{Home}");
		expect(label()).toBe("Projects");
		await user.keyboard("{End}");
		expect(second).toHaveFocus();
	});

	it("goes from a session to its project with Left, folds it with Left and opens it with Right", async () => {
		const user = userEvent.setup();
		renderSidebar();
		screen.getByLabelText("Open second task").focus();
		await user.keyboard("{ArrowLeft}");
		expect(projectRow()).toHaveFocus();
		expect(projectRow()).toHaveAttribute("aria-expanded", "true");

		await user.keyboard("{ArrowLeft}");
		expect(projectRow()).toHaveAttribute("aria-expanded", "false");
		expect(screen.queryByLabelText("Open fix login")).toBeNull();
		expect(projectRow()).toHaveFocus();
		expect(navigateMock).not.toHaveBeenCalled();

		await user.keyboard("{ArrowRight}");
		expect(projectRow()).toHaveAttribute("aria-expanded", "true");
		await user.keyboard("{ArrowRight}");
		expect(sessionRows()[0]).toHaveFocus();
	});

	it("tabs through the row's own buttons, then out of the tree", async () => {
		const user = userEvent.setup();
		renderSidebar();
		projectRow().focus();
		const buttons = Array.from(projectRow().closest("[data-sidebar-nav-box]")!.querySelectorAll("[data-project-actions] button"));
		expect(buttons.length).toBeGreaterThan(0);
		for (const button of buttons) {
			await user.tab();
			expect(button).toHaveFocus();
		}
		await user.tab();
		expect(sections().contains(document.activeElement)).toBe(false);
		// The session rows below were never Tab stops.
		expect(screen.getByLabelText("Open fix login")).not.toHaveFocus();
	});

	it("comes back in with Shift+Tab on the row last used", async () => {
		const user = userEvent.setup();
		renderSidebar();
		screen.getByLabelText("Open fix login").focus();
		// Through this row's pin and archive, then out.
		for (let index = 0; index < 10 && sections().contains(document.activeElement); index++) await user.tab();
		expect(sections().contains(document.activeElement)).toBe(false);

		await user.tab({ shift: true });
		expect(screen.getByLabelText("Open fix login")).toHaveFocus();
	});
});
