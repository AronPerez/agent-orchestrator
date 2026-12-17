import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { useSidebarTreeKeyboard } from "./useSidebarTreeKeyboard";

// Settings swaps the sidebar's tree container out and back while the sidebar
// stays mounted; the keys must follow the container that is mounted now.
function Harness() {
	const treeRef = useSidebarTreeKeyboard();
	const [settings, setSettings] = useState(false);
	return (
		<>
			<button type="button" onClick={() => setSettings((value) => !value)}>Toggle settings</button>
			{settings ? (
				<div>Settings nav</div>
			) : (
				<div ref={treeRef}>
					<button data-sidebar-nav-row="project" type="button">First</button>
					<button data-sidebar-nav-row="project" type="button">Second</button>
				</div>
			)}
		</>
	);
}

describe("useSidebarTreeKeyboard", () => {
	it("keeps arrow keys working after the tree's container is replaced", async () => {
		const user = userEvent.setup();
		render(<Harness />);
		screen.getByRole("button", { name: "First" }).focus();
		await user.keyboard("{ArrowDown}");
		expect(screen.getByRole("button", { name: "Second" })).toHaveFocus();

		await user.click(screen.getByRole("button", { name: "Toggle settings" }));
		await user.click(screen.getByRole("button", { name: "Toggle settings" }));

		screen.getByRole("button", { name: "First" }).focus();
		await user.keyboard("{ArrowDown}");
		expect(screen.getByRole("button", { name: "Second" })).toHaveFocus();
	});
});

function Tree() {
	const treeRef = useSidebarTreeKeyboard();
	return (
		<div ref={treeRef}>
			<div data-quiet-projects-header=""><button aria-expanded="true" data-sidebar-nav-row="section" type="button">Projects</button></div>
			<button data-sidebar-nav-row="project" type="button">web-app</button>
			<div data-quiet-projects-list=""><button aria-expanded="false" data-sidebar-nav-row="section" type="button">Sessions</button></div>
			<button aria-expanded="true" data-sidebar-nav-row="toggle" type="button">1 hidden</button>
			<button data-sidebar-nav-row="show" type="button">Show docs-site</button>
		</div>
	);
}

describe("useSidebarTreeKeyboard tree relationships", () => {
	const focused = () => document.activeElement?.textContent;

	it("moves from Projects to its first project with Right", async () => {
		const user = userEvent.setup();
		render(<Tree />);
		screen.getByRole("button", { name: "Projects" }).focus();
		await user.keyboard("{ArrowRight}");
		expect(focused()).toBe("web-app");
	});

	it("goes from a hidden project to its N hidden line, and from a project to Projects, with Left", async () => {
		const user = userEvent.setup();
		render(<Tree />);
		screen.getByRole("button", { name: "Show docs-site" }).focus();
		await user.keyboard("{ArrowLeft}");
		expect(focused()).toBe("1 hidden");
		screen.getByRole("button", { name: "web-app" }).focus();
		await user.keyboard("{ArrowLeft}");
		expect(focused()).toBe("Projects");
		await user.keyboard("{ArrowRight}");
		expect(focused()).toBe("web-app");
		screen.getByRole("button", { name: "Sessions" }).focus();
		await user.keyboard("{ArrowLeft}");
		expect(focused()).toBe("Projects");
	});
});

describe("useSidebarTreeKeyboard with a connecting machine", () => {
	function WithConnecting() {
		const treeRef = useSidebarTreeKeyboard();
		return (
			<div ref={treeRef}>
				<button aria-expanded="true" data-sidebar-nav-row="machine" type="button">Empty box</button>
				<button data-sidebar-nav-row="machine" disabled type="button">Test box</button>
				<button data-sidebar-nav-row="project" type="button">web-app</button>
			</div>
		);
	}
	const focused = () => document.activeElement?.textContent;

	it("keeps a connecting machine as the boundary of its rows", async () => {
		const user = userEvent.setup();
		render(<WithConnecting />);
		screen.getByRole("button", { name: "Empty box" }).focus();
		await user.keyboard("{ArrowRight}");
		expect(focused()).toBe("Empty box");
		screen.getByRole("button", { name: "web-app" }).focus();
		await user.keyboard("{ArrowLeft}");
		// Its machine is connecting and cannot take focus, so focus stays put.
		expect(focused()).toBe("web-app");
		// Down still skips the disabled label.
		screen.getByRole("button", { name: "Empty box" }).focus();
		await user.keyboard("{ArrowDown}");
		expect(focused()).toBe("web-app");
	});
});
