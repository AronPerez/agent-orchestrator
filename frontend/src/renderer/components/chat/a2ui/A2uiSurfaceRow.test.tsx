import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { A2UI_CHAT_CATALOG_ID, readA2uiRef } from "../../../lib/a2ui";
import type { A2uiRef } from "../../../types/conversation";
import A2uiSurfaceRow, { processA2uiSurface } from "./A2uiSurfaceRow";
import { A2UI_CATALOG_ID } from "./catalog-views";
import { EntityOpenContext } from "./entity-open";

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
		expect(processA2uiSurface(merge.messages, A2UI_CHAT_CATALOG_ID).errors.length).toBeGreaterThan(0);
		render(<A2uiSurfaceRow activityId="act-1" surface={merge} />);
		expect(await screen.findByText("Couldn't show the surface “Open pull requests”.")).toBeInTheDocument();
		expect(screen.queryByRole("button")).toBeNull();
		expect(screen.queryByText("Ready")).toBeNull();
	});

	it("draws a surface stored without a catalog on createSurface", async () => {
		const bare: A2uiRef = {
			...prTable,
			messages: [{ version: "1.0", createSurface: { surfaceId } }, ...prTable.messages.slice(1)],
		};
		render(<A2uiSurfaceRow activityId="act-1" surface={bare} />);
		expect(await screen.findByText("#331 Fix cache lock")).toBeInTheDocument();
	});

	it("applies weights to the flex items a Row sizes", async () => {
		const { container } = render(
			<EntityOpenContext.Provider value={(kind) => kind === "file" ? () => {} : undefined}>
			<A2uiSurfaceRow
				activityId="act-1"
				surface={surface([
					{ id: "root", component: "Row", children: ["a", "b", "c", "d", "e"] },
					{ id: "a", component: "Text", text: "Narrow", weight: 1 },
					{ id: "b", component: "Status", state: "idle", label: "Wide", weight: 2 },
					{ id: "c", component: "Text", text: "Unweighted" },
					{ id: "d", component: "EntityLink", kind: "file", ref: "clickable", weight: 1 },
					{ id: "e", component: "EntityLink", kind: "branch", ref: "plain", weight: 2 },
				])}
			/>
			</EntityOpenContext.Provider>,
		);
		const narrow = await screen.findByText("Narrow");
		const wide = container.querySelector('[data-a2ui-status="idle"]') as HTMLElement;
		expect(narrow.style.getPropertyValue("--a2ui-flex")).toBe("1 1 0%");
		expect(wide.style.getPropertyValue("--a2ui-flex")).toBe("2 1 0%");
		expect(narrow).toHaveAttribute("data-a2ui-weighted", "");
		expect(wide).toHaveAttribute("data-a2ui-weighted", "");
		const unweighted = screen.getByText("Unweighted");
		expect(unweighted).not.toHaveAttribute("data-a2ui-weighted");
		expect(unweighted.style.getPropertyValue("--a2ui-flex")).toBe("");
		const clickable = screen.getByRole("button", { name: "clickable" });
		const plain = container.querySelector('[data-a2ui-entity="branch"]') as HTMLElement;
		expect(plain.tagName).toBe("SPAN");
		expect(clickable).toHaveAttribute("data-a2ui-weighted", "");
		expect(plain).toHaveAttribute("data-a2ui-weighted", "");
		expect(clickable.style.getPropertyValue("--a2ui-flex")).toBe("1 1 0%");
		expect(plain.style.getPropertyValue("--a2ui-flex")).toBe("2 1 0%");
	});

	it("wraps bare and labelled references, naming the reference on hover", async () => {
		const { container } = render(
			<A2uiSurfaceRow
				activityId="act-1"
				surface={surface([
					{ id: "root", component: "Column", children: ["a", "b"] },
					{ id: "a", component: "EntityLink", kind: "file", ref: "backend/internal/a2ui/testdata/replies/a-very-long-file-name.json" },
					{ id: "b", component: "EntityLink", kind: "branch", ref: "feat/cache-lock", label: "Cache lock branch" },
				])}
			/>,
		);
		const bare = await screen.findByText("backend/internal/a2ui/testdata/replies/a-very-long-file-name.json");
		expect(bare.className).toContain("break-all");
		expect(bare.className).toContain("whitespace-normal");
		const labelled = screen.getByText("Cache lock branch");
		expect(labelled.className).toContain("whitespace-normal");
		expect(labelled.className).not.toContain("truncate");
		expect(container.querySelector('[data-a2ui-entity="branch"]')?.getAttribute("title")).toBe("feat/cache-lock");
	});

	it("wraps references inside table cells, which keep other values on one line", async () => {
		const long = "frontend/src/renderer/components/chat/a2ui/a-very-long-generated-file-name.test.tsx";
		render(
			<A2uiSurfaceRow
				activityId="act-1"
				surface={surface([
					{
						id: "root",
						component: "Table",
						columns: [{ key: "f", label: "File", kind: "entity" }, { key: "pr", label: "Pull request", kind: "entity" }],
						rows: [{ f: { kind: "file", ref: long }, pr: { kind: "pullRequest", ref: "acme/app#9", label: "A descriptive pull request title that is longer than its column" } }],
					},
				])}
			/>,
		);
		const bare = await screen.findByText(long);
		expect(bare.closest("td")?.className).toContain("whitespace-nowrap");
		// The reference's own whitespace-normal overrides the cell's nowrap.
		expect(bare.className).toContain("whitespace-normal");
		expect(screen.getByText("A descriptive pull request title that is longer than its column").className).toContain("whitespace-normal");
	});

	it("keeps protocol accessibility on the rendered component", async () => {
		const { container } = render(<A2uiSurfaceRow activityId="act-1" surface={surface([
			{ id: "root", component: "Text", text: "Visible text", "@accessibility": { label: "Accessible name", live: "polite", hidden: true } },
		])} />);
		await screen.findByText("Visible text");
		const host = container.querySelector("a2ui-react-text");
		expect(host).toHaveAttribute("aria-label", "Accessible name");
		expect(host).toHaveAttribute("aria-live", "polite");
		expect(host).toHaveAttribute("aria-hidden", "true");
		expect(host).toHaveAttribute("inert");
	});

	it("renders null and empty table cells blank", async () => {
		const { container } = render(<A2uiSurfaceRow activityId="act-1" surface={surface([
			{ id: "root", component: "Table", columns: [{ key: "a", label: "A" }, { key: "b", label: "B" }], rows: [{ a: null, b: "" }] },
		])} />);
		await screen.findByRole("columnheader", { name: "A" });
		expect([...container.querySelectorAll("tbody td")].map((cell) => cell.textContent)).toEqual(["", ""]);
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
