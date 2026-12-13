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
