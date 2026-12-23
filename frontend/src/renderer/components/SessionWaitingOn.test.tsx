import { render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { WorkspaceSession } from "../types/workspace";

const { workspaces } = vi.hoisted(() => ({
	workspaces: [{
		id: "paperkite",
		sessions: [
			{ id: "moss", title: "Moss", waitingOn: { sessionId: "finch-2", reportId: "report-moss", note: "Moss needs the font list.", since: "2026-12-20T16:40:00.000Z" } },
			{ id: "finch", title: "Finch" },
			{ id: "finch-2", title: "Finch" },
		],
	}],
}));
vi.mock("../hooks/useWorkspaceQuery", () => ({
	useWorkspaceQuery: () => ({ data: workspaces }),
	useCachedRemoteWorkspaces: () => [],
}));

import { SessionWaitingOn } from "./SessionWaitingOn";

describe("SessionWaitingOn", () => {
	// Approved for AO-308 (dec_eb39f81f): the heading reads "Waiting for <name> · <id>".
	it("names the awaited session by name and id, so two with one name can be told apart", () => {
		render(<SessionWaitingOn session={workspaces[0]!.sessions[0] as unknown as WorkspaceSession} />);
		expect(screen.getByRole("button", { name: "Waiting for Finch · finch-2" })).toBeInTheDocument();
	});
});
