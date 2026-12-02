import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { A2UI_CHAT_CATALOG_ID } from "../../../lib/a2ui";
import type { ConversationActivity } from "../../../types/conversation";
import { TooltipProvider } from "../../ui/tooltip";
import { ActivityRow } from "../ChatTimelineItems";

function a2uiActivity(catalogId = A2UI_CHAT_CATALOG_ID): ConversationActivity {
	return {
		kind: "activity",
		id: "act-a2ui",
		sequence: 8,
		revision: 0,
		activityKind: "system",
		status: "completed",
		summary: "Sessions waiting on you",
		createdAt: "2026-12-01T10:00:00Z",
		detail: {
			event: "a2ui",
			a2ui: {
				title: "Sessions waiting on you",
				surfaceId: "waiting",
				catalogId,
				messages: [
					{ version: "1.0", createSurface: { surfaceId: "waiting", catalogId } },
					{
						version: "1.0",
						updateComponents: {
							surfaceId: "waiting",
							components: [
								{ id: "root", component: "Column", divided: true, children: ["a", "b"] },
								{ id: "a", component: "EntityLink", kind: "session", ref: "docs-site-3" },
								{ id: "b", component: "EntityLink", kind: "decision", ref: "dec_1a2b", label: "Pick the cache strategy" },
							],
						},
					},
				],
			},
		},
	};
}

describe("ActivityRow with an A2UI surface", () => {
	it("draws the surface in place of the generic system row", async () => {
		render(
			<TooltipProvider>
				<ActivityRow activity={a2uiActivity()} />
			</TooltipProvider>,
		);
		expect(await screen.findByRole("region", { name: "Sessions waiting on you" })).toBeInTheDocument();
		expect(screen.getByText("docs-site-3")).toBeInTheDocument();
		expect(screen.getByText("Pick the cache strategy")).toBeInTheDocument();
		expect(screen.queryAllByRole("button")).toHaveLength(0);
	});

	it("leaves a surface from another catalog to the generic row", () => {
		render(
			<TooltipProvider>
				<ActivityRow activity={a2uiActivity("https://a2ui.org/basic")} />
			</TooltipProvider>,
		);
		expect(screen.queryByRole("region", { name: "Sessions waiting on you" })).toBeNull();
	});
});
