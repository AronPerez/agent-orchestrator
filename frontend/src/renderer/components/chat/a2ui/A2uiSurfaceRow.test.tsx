import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { A2UI_CHAT_CATALOG_ID, readA2uiRef } from "../../../lib/a2ui";
import type { A2uiRef } from "../../../types/conversation";
import A2uiSurfaceRow, { processA2uiSurface } from "./A2uiSurfaceRow";
import { A2UI_CATALOG_ID } from "./catalog-views";

const surfaceId = "open-prs";
function surface(components: unknown[], extra: unknown[] = []): A2uiRef {
	return {
		title: "Open pull requests",
		surfaceId,
		catalogId: A2UI_CHAT_CATALOG_ID,
		messages: [
			{ version: "1.0", createSurface: { surfaceId, catalogId: A2UI_CHAT_CATALOG_ID } },
			{ version: "1.0", updateComponents: { surfaceId, components } },
			...extra,
		],
	};
}

const prTable = surface([
	{ id: "root", component: "Column", gap: "normal", children: ["summary", "prs"] },
	{ id: "summary", component: "Status", state: "needsYou", label: "One pull request needs you" },
	{
		id: "prs",
		component: "Table",
		columns: [
			{ key: "pr", label: "Pull request", kind: "entity" },
			{ key: "ci", label: "CI", kind: "status" },
			{ key: "note", label: "Note" },
			{ key: "files", label: "Files", kind: "number" },
		],
		rows: [
			{
				pr: { kind: "pullRequest", ref: "acme/app#331", label: "#331 Fix cache lock" },
				ci: { state: "passed", label: "Passed" },
				note: "<img src=x onerror=alert(1)> **not markdown** https://example.test",
				files: 4,
			},
			{ pr: { kind: "pullRequest", ref: "acme/app#334" }, ci: { state: "failed", label: "2 checks failed" }, note: "", files: 12 },
		],
	},
]);

describe("A2UI chat surface", () => {
	it("draws a surface with the app's primitives and nothing to click", async () => {
		const { container } = render(<A2uiSurfaceRow activityId="act-1" surface={prTable} />);
		expect(await screen.findByText("#331 Fix cache lock")).toBeInTheDocument();
		expect(screen.getByRole("region", { name: "Open pull requests" })).toBeInTheDocument();
		expect(screen.getByText("One pull request needs you")).toBeInTheDocument();
		expect(screen.getByText("acme/app#334")).toBeInTheDocument();
		expect(screen.getByRole("columnheader", { name: "Pull request" })).toBeInTheDocument();
		expect(container.querySelector('[data-a2ui-status="passed"]')).not.toBeNull();
		expect(container.querySelector('[data-a2ui-status="failed"]')).not.toBeNull();
		// Read-only: no control, link or anything focusable is drawn.
		expect(screen.queryAllByRole("button")).toHaveLength(0);
		expect(screen.queryAllByRole("link")).toHaveLength(0);
		expect(container.querySelectorAll("a, button, input, [tabindex], [onclick]")).toHaveLength(0);
	});

	it("draws agent text as text, never as HTML, Markdown or a link", async () => {
		const { container } = render(<A2uiSurfaceRow activityId="act-1" surface={prTable} />);
		expect(await screen.findByText("<img src=x onerror=alert(1)> **not markdown** https://example.test")).toBeInTheDocument();
		expect(container.querySelector("img, strong, a, iframe, script")).toBeNull();
	});

	it("puts wide tables in their own scroll container and wraps prose cells", async () => {
		const { container } = render(<A2uiSurfaceRow activityId="act-1" surface={prTable} />);
		await screen.findByText("#331 Fix cache lock");
		const table = container.querySelector("[data-a2ui-table] table");
		expect(table?.parentElement?.className).toContain("overflow-x-auto");
		const prose = screen.getByText("<img src=x onerror=alert(1)> **not markdown** https://example.test").closest("td");
		expect(prose?.className).toContain("whitespace-normal");
	});

	it("resolves data bindings", async () => {
		render(
			<A2uiSurfaceRow
				activityId="act-1"
				surface={surface([{ id: "root", component: "Text", text: { "@path": "/greeting" } }], [
					{ version: "1.0", updateDataModel: { surfaceId, path: "/", value: { greeting: "Checks are green" } } },
				])}
			/>,
		);
		expect(await screen.findByText("Checks are green")).toBeInTheDocument();
	});

	it("does not draw a surface outside the catalog, even in part", async () => {
		const merge = surface([
			{ id: "root", component: "Column", children: ["note", "go"] },
			{ id: "note", component: "Text", text: "Ready" },
			{ id: "go", component: "Button", label: "Merge", action: { event: { name: "merge" } } },
		]);
		expect(processA2uiSurface(merge.messages).errors.length).toBeGreaterThan(0);
		render(<A2uiSurfaceRow activityId="act-1" surface={merge} />);
		expect(await screen.findByText("Couldn't show the surface “Open pull requests”.")).toBeInTheDocument();
		expect(screen.queryByRole("button")).toBeNull();
		expect(screen.queryByText("Ready")).toBeNull();
	});

	it("uses the catalog id the daemon stores", () => {
		expect(A2UI_CATALOG_ID).toBe(A2UI_CHAT_CATALOG_ID);
	});
});

describe("readA2uiRef", () => {
	it("reads only a2ui details for the chat catalog", () => {
		expect(readA2uiRef({ event: "a2ui", a2ui: prTable })).toEqual(prTable);
		expect(readA2uiRef({ event: "a2ui", a2ui: { ...prTable, catalogId: "https://a2ui.org/basic" } })).toBeUndefined();
		expect(readA2uiRef({ event: "a2ui", a2ui: { ...prTable, messages: [] } })).toBeUndefined();
		expect(readA2uiRef({ event: "render", a2ui: prTable })).toBeUndefined();
		expect(readA2uiRef(undefined)).toBeUndefined();
	});
});
