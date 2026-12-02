import { render, screen } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { A2UI_CHAT_CATALOG_ID } from "../../../lib/a2ui";
import type { ConversationActivity } from "../../../types/conversation";
import { TooltipProvider } from "../../ui/tooltip";
import { ActivityRow } from "../ChatTimelineItems";

const beta = vi.hoisted(() => ({ settings: { a2uiChat: true } as { a2uiChat: boolean } | undefined }));
vi.mock("../../../hooks/useSettings", () => ({
	useSettings: () => ({ settings: beta.settings, isLoading: false, error: null }),
}));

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
	beforeEach(() => {
		beta.settings = { a2uiChat: true };
	});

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

	it("shows only the one-line row while the beta is off or settings are loading", () => {
		for (const settings of [{ a2uiChat: false }, undefined]) {
			beta.settings = settings;
			const { unmount } = render(
				<TooltipProvider>
					<ActivityRow activity={a2uiActivity()} />
				</TooltipProvider>,
			);
			expect(screen.queryByRole("region", { name: "Sessions waiting on you" })).toBeNull();
			expect(screen.queryByText("docs-site-3")).toBeNull();
			expect(screen.getByText("Sessions waiting on you")).toBeInTheDocument();
			unmount();
		}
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
