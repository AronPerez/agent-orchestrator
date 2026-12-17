import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { dropdownMenuKit, MenuKitContext, type MenuEntry } from "./menu-model";
import { QuietMachineContext, QuietProjectMenu } from "./QuietRows.fork";
import { ContextMenu, ContextMenuContent, ContextMenuTrigger } from "./ui/context-menu";
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "./ui/dropdown-menu";

const host: RemoteHost = { hostId: "host-b", label: "Box B", url: "http://box-b", status: "connected" };

const item = (id: string, label: string, more: Partial<Extract<MenuEntry, { kind: "item" }>> = {}): MenuEntry =>
	({ kind: "item", id, label, onSelect: vi.fn(), ...more });

const projectEntries = (): MenuEntry[] => [
	item("new-task", "New task", { accelerator: "n" }),
	item("orchestrator", "Open orchestrator"),
	item("board", "Open board"),
	item("archive", "Archived sessions", { count: 3 }),
	{ kind: "separator", id: "path-sep" },
	item("copy-path", "Copy path"),
	item("pin", "Pin to top", { accelerator: "p" }),
	item("hide", "Hide project"),
	item("settings", "Project settings"),
	item("remove", "Remove project", { destructive: true }),
];

/** One project row with both ways in, as the sidebar mounts them. */
function renderRow(entries: MenuEntry[], remove?: () => void) {
	const row = (
		<ContextMenu>
			<ContextMenuTrigger asChild>
				<div data-testid="row">
					<DropdownMenu>
						<DropdownMenuTrigger>Actions</DropdownMenuTrigger>
						<DropdownMenuContent>
							<MenuKitContext.Provider value={dropdownMenuKit}><QuietProjectMenu build={() => entries} /></MenuKitContext.Provider>
						</DropdownMenuContent>
					</DropdownMenu>
				</div>
			</ContextMenuTrigger>
			<ContextMenuContent><QuietProjectMenu build={() => entries} /></ContextMenuContent>
		</ContextMenu>
	);
	return render(remove ? <QuietMachineContext.Provider value={{ host, retry: vi.fn(), remove, retrying: false }}>{row}</QuietMachineContext.Provider> : row);
}

/** A menu's rows in order, with its dividers as "-" and without key hints. */
const rows = (menu: HTMLElement) =>
	[...menu.querySelectorAll('[role="menuitem"], [role="separator"]')].map((row) => row.getAttribute("role") === "separator"
		? "-"
		: [...row.childNodes].filter((node) => !(node instanceof Element && node.matches('[data-slot="menu-shortcut"]'))).map((node) => node.textContent).join(""));

const submenuOf = async (name: string) => (await screen.findByRole("menuitem", { name })).closest<HTMLElement>('[role="menu"]')!;

describe("QuietProjectMenu", () => {
	it("opens the same short menu from the ⋮ button and a right-click", async () => {
		const user = userEvent.setup();
		const expected = ["New task", "Open orchestrator", "Open board", "Archived sessions", "-", "Project settings", "Organize"];
		renderRow(projectEntries());

		await user.click(screen.getByRole("button", { name: "Actions" }));
		expect(rows(await screen.findByRole("menu"))).toEqual(expected);
		await user.keyboard("{Escape}");
		await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());

		await user.pointer({ keys: "[MouseRight]", target: screen.getByTestId("row") });
		expect(rows(await screen.findByRole("menu"))).toEqual(expected);
	});

	it("folds the other actions into Organize, with removing behind a divider", async () => {
		const user = userEvent.setup();
		renderRow(projectEntries());
		await user.click(screen.getByRole("button", { name: "Actions" }));
		await user.click(await screen.findByRole("menuitem", { name: "Organize" }));

		expect(rows(await submenuOf("Remove project"))).toEqual(["Pin to top", "Hide project", "Copy path", "-", "Remove project"]);
	});

	it("reaches Organize by keyboard, where its rows keep their letters", async () => {
		const user = userEvent.setup();
		const entries = projectEntries();
		const pin = entries.find((entry) => entry.id === "pin") as Extract<MenuEntry, { kind: "item" }>;
		renderRow(entries);
		screen.getByRole("button", { name: "Actions" }).focus();
		await user.keyboard("{Enter}");
		const organize = await screen.findByRole("menuitem", { name: "Organize" });
		await user.keyboard("p");
		expect(pin.onSelect).not.toHaveBeenCalled();
		await user.keyboard("{End}");
		await waitFor(() => expect(organize).toHaveFocus());
		await user.keyboard("{ArrowRight}");
		const submenu = await submenuOf("Remove project");
		await waitFor(() => expect(submenu).toContainElement(document.activeElement as HTMLElement));
		await user.keyboard("p");
		expect(pin.onSelect).toHaveBeenCalledOnce();
	});

	it("keeps the menu's own letters working after Organize was opened and closed", async () => {
		const user = userEvent.setup();
		const entries = projectEntries();
		const newTask = entries[0] as Extract<MenuEntry, { kind: "item" }>;
		renderRow(entries);
		screen.getByRole("button", { name: "Actions" }).focus();
		await user.keyboard("{Enter}");
		const organize = await screen.findByRole("menuitem", { name: "Organize" });
		await user.keyboard("{End}{ArrowRight}");
		await submenuOf("Remove project");
		await user.keyboard("{ArrowLeft}");
		await waitFor(() => expect(screen.queryByRole("menuitem", { name: "Remove project" })).not.toBeInTheDocument());
		expect(organize).toHaveFocus();
		await user.keyboard("n");
		expect(newTask.onSelect).toHaveBeenCalledOnce();
	});

	it("puts a saved machine's actions under its name, with removing it behind a divider", async () => {
		const user = userEvent.setup();
		const remove = vi.fn();
		renderRow(projectEntries(), remove);
		await user.click(screen.getByRole("button", { name: "Actions" }));
		const menu = await screen.findByRole("menu");
		expect(rows(menu).slice(-3)).toEqual(["Project settings", "Organize", "Box B"]);
		await user.click(within(menu).getByRole("menuitem", { name: "Box B" }));

		const removeRow = await screen.findByRole("menuitem", { name: "Remove Box B" });
		expect(rows(removeRow.closest<HTMLElement>('[role="menu"]')!)).toEqual(["New project on Box B", "Retry", "Remote hosts", "-", "Remove Box B"]);
		// jsdom has no layout, so a simulated pointer path out of the parent row would close the submenu.
		fireEvent.click(removeRow);
		expect(remove).toHaveBeenCalledOnce();
	});

	it("keeps even a lone action in Organize, and one it does not know", async () => {
		const user = userEvent.setup();
		const view = renderRow([item("new-task", "New task"), item("hide", "Hide project")]);
		await user.click(screen.getByRole("button", { name: "Actions" }));
		expect(rows(await screen.findByRole("menu"))).toEqual(["New task", "-", "Organize"]);
		await user.click(screen.getByRole("menuitem", { name: "Organize" }));
		expect(rows(await submenuOf("Hide project"))).toEqual(["Hide project"]);
		view.unmount();

		renderRow([...projectEntries(), item("brand-new", "Brand new")]);
		await user.click(screen.getByRole("button", { name: "Actions" }));
		await user.click(await screen.findByRole("menuitem", { name: "Organize" }));
		expect(await screen.findByRole("menuitem", { name: "Brand new" })).toBeInTheDocument();
	});
});
