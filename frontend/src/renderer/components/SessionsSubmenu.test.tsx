import { render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { WorkspaceSession } from "../types/workspace";
import { SessionMenuItem } from "./SessionsSubmenu";
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "./ui/dropdown-menu";

it("shows the sidebar's red alert for a session whose start failed", () => {
	const failed: WorkspaceSession = {
		id: "w1", workspaceId: "p", workspaceName: "p", kind: "worker", title: "Fix login", provider: "codex",
		status: "idle", displayStatus: "Idle", provisionState: "failed", updatedAt: "2026-12-09T00:00:00Z", prs: [],
	};
	render(
		<DropdownMenu open>
			<DropdownMenuTrigger>New tab</DropdownMenuTrigger>
			<DropdownMenuContent><SessionMenuItem onOpen={vi.fn()} session={failed} /></DropdownMenuContent>
		</DropdownMenu>,
	);
	expect(screen.getByRole("menuitem", { name: /Fix login/ }).querySelector("[data-session-marker]")).toHaveAttribute("data-session-marker", "attention");
});
