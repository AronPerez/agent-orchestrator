import { quietProjectsParent } from "./sidebar-quiet-rows.fork";
import { useCallback, type RefCallback } from "react";

/**
 * Keyboard for the sidebar's project and session tree (DESIGN.md §4 and §11):
 * one Tab stop, arrow keys between rows, as in Fleet and the Decisions list.
 *
 * - A row is an element marked `data-sidebar-nav-row` (a project, folder, session,
 *   bot, section label, "N hidden", Show more). Its box, the nearest
 *   `data-sidebar-nav-box`, holds the row and the row's own buttons.
 * - Up and Down move between rows, Home and End to the first and last.
 *   Right opens a closed row, or moves into an open one; Left closes an open
 *   row, or moves to the row that holds it.
 * - Tab from a row goes through that row's own buttons (board, ⋯, a
 *   section's +, a session's pin and archive), then leaves the tree; Shift+Tab
 *   goes back the same way. Coming back in with Tab lands on the row last used.
 * - Shift+F10 or the context-menu key opens the row's right-click menu.
 * - Nothing here runs while a list is being dragged with the keyboard.
 */
const ROW = "[data-sidebar-nav-row]";
const BOX = "[data-sidebar-nav-box]";
let treeSequence = 0;
const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

function isShown(element: HTMLElement, root: HTMLElement): boolean {
	for (let node: HTMLElement | null = element; node && node !== root.parentElement; node = node.parentElement) {
		if (node.hidden || node.inert || node.getAttribute("aria-hidden") === "true") return false;
		if (node.ownerDocument.defaultView?.getComputedStyle(node).display === "none") return false;
	}
	return true;
}

/** Rows on screen, disabled ones too: a connecting machine's label is disabled
 *  but still bounds its rows, so parents and children are resolved on these. */
function shownRows(root: HTMLElement): HTMLElement[] {
	return Array.from(root.querySelectorAll<HTMLElement>(ROW)).filter((row) => isShown(row, root));
}

/** The rows focus moves between: the shown ones that are not disabled. */
function rowsIn(root: HTMLElement): HTMLElement[] {
	return shownRows(root).filter((row) => !(row as HTMLButtonElement).disabled);
}

const focusable = (row: HTMLElement | null) => (row && !(row as HTMLButtonElement).disabled ? row : null);

function rowOf(element: Element | null): HTMLElement | null {
	if (!(element instanceof HTMLElement)) return null;
	if (element.matches(ROW)) return element;
	return element.closest<HTMLElement>(BOX)?.querySelector<HTMLElement>(ROW) ?? null;
}

/** The row's own focusable controls, the row first, in document order. */
function boxStops(row: HTMLElement, root: HTMLElement): HTMLElement[] {
	const box = row.closest<HTMLElement>(BOX);
	if (!box) return [row];
	const stops = Array.from(box.querySelectorAll<HTMLElement>(FOCUSABLE)).filter((element) =>
		// A nested box (a project's session rows) belongs to its own rows.
		element.closest(BOX) === box && isShown(element, root) && (element === row || (element.tabIndex >= 0 && !element.matches(ROW))));
	return stops.includes(row) ? stops : [row, ...stops];
}

/** The first focusable outside the tree, after it or before it. */
function outside(root: HTMLElement, after: boolean): HTMLElement | null {
	const all = Array.from(root.ownerDocument.querySelectorAll<HTMLElement>(FOCUSABLE)).filter((element) =>
		!root.contains(element) && element.tabIndex >= 0 && !element.closest("[inert], [aria-hidden='true']"));
	const position = (element: HTMLElement) => root.compareDocumentPosition(element);
	if (after) return all.find((element) => position(element) & Node.DOCUMENT_POSITION_FOLLOWING) ?? null;
	return all.filter((element) => position(element) & Node.DOCUMENT_POSITION_PRECEDING).at(-1) ?? null;
}

/** The control that opens or closes the row: a project row's folder toggle, else the row. */
function toggleOf(row: HTMLElement): HTMLElement {
	if (row.dataset.sidebarNavRow === "project") {
		return row.parentElement?.querySelector<HTMLElement>("[data-project-folder]") ?? row;
	}
	return row;
}

/** The row that holds this one: a session's folder, project or Sessions section, a
 *  bot's Bots section, a hidden project's "N hidden" line, a project's (or a
 *  "N hidden" or Show more line's) machine or section label, a machine's
 *  Projects label. */
function parentRow(row: HTMLElement, rows: HTMLElement[]): HTMLElement | null {
	const kind = row.dataset.sidebarNavRow;
	const folder = kind === "session" ? row.closest("[data-sidebar-folder]") : null;
	if (folder) return folder.querySelector<HTMLElement>('[data-sidebar-nav-row="folder"]');
	if (kind === "session" || kind === "folder") {
		return row.closest("li[data-project-id], [data-scratchpad-section]")
			?.querySelector<HTMLElement>('[data-sidebar-nav-row="project"], [data-sidebar-nav-row="section"]') ?? null;
	}
	if (kind === "bot") return row.closest("[data-bots-section]")?.querySelector<HTMLElement>('[data-sidebar-nav-row="section"]') ?? null;
	const quietParent = quietProjectsParent(row, rows);
	if (quietParent) return quietParent;
	const holders = kind === "show" ? ["toggle"] : kind === "machine" ? ["section"] : kind === "section" ? [] : ["machine", "section"];
	for (let at = rows.indexOf(row) - 1; at >= 0; at--) {
		if (holders.includes(rows[at]!.dataset.sidebarNavRow ?? "")) return rows[at]!;
	}
	return null;
}

/** The first row an open row holds, or null when it holds none on screen. */
function firstChild(row: HTMLElement, rows: HTMLElement[]): HTMLElement | null {
	const kind = row.dataset.sidebarNavRow;
	if (kind === "project" || kind === "folder") {
		const holder = row.closest(kind === "project" ? "li[data-project-id]" : "[data-sidebar-folder]");
		return rows.find((other) => other !== row && holder?.contains(other) && ["session", "folder"].includes(other.dataset.sidebarNavRow ?? "")) ?? null;
	}
	const next = rows[rows.indexOf(row) + 1];
	if (!next) return null;
	const nextKind = next.dataset.sidebarNavRow;
	if (row.closest("[data-quiet-projects-header]") && next.closest("[data-quiet-projects-list]")) return next;
	if (kind === "toggle") return nextKind === "show" ? next : null;
	if (kind === "machine") return nextKind === "machine" || nextKind === "section" ? null : next;
	if (kind === "section") return nextKind === "section" ? null : next;
	return null;
}

/**
 * Returns a ref for the tree's container. A callback ref, not an effect on a
 * ref object: Settings swaps the container out and back, and the listeners
 * must follow the node that is mounted now (React 19 runs the returned
 * cleanup when the node goes).
 */
export function useSidebarTreeKeyboard(): RefCallback<HTMLElement> {
	return useCallback((root: HTMLElement | null) => {
		if (!root) return;
		const doc = root.ownerDocument;
		let lastRow: HTMLElement | null = null;
		let tabbing = false;

		const tree = root.querySelector<HTMLElement>("[data-sidebar-accessibility-tree]");
		const groups = root.querySelector<HTMLElement>("[data-sidebar-accessibility-groups]");
		const prefix = `sidebar-accessibility-${++treeSequence}`;
		let nextId = 0;
		const assigned = new Set<HTMLElement>();
		const managed = new Set<HTMLElement>();
		const observer = new MutationObserver(() => syncTree());
		const observe = () => observer.observe(root, { childList: true, subtree: true, attributes: true, attributeFilter: ["aria-expanded", "aria-hidden", "hidden", "inert", "disabled"] });
		const syncTree = () => {
			if (!tree || !groups) return;
			observer.disconnect();
			for (const node of managed) {
				node.removeAttribute("aria-owns");
				if (!root.contains(node)) { managed.delete(node); assigned.delete(node); }
			}
			const rows = shownRows(root);
			const nodes = rows.filter((row) => row.getAttribute("role") === "treeitem");
			const children = new Map<HTMLElement, HTMLElement[]>();
			const roots: HTMLElement[] = [];
			for (const node of nodes) {
				if (!node.id) { node.id = `${prefix}-item-${++nextId}`; assigned.add(node); }
				managed.add(node);
				const parent = parentRow(node, rows);
				if (parent && nodes.includes(parent)) {
					const siblings = children.get(parent) ?? [];
					siblings.push(node);
					children.set(parent, siblings);
				} else roots.push(node);
			}
			groups.replaceChildren();
			for (const [parent, items] of children) {
				const group = doc.createElement("div");
				group.id = `${parent.id}-group`;
				group.setAttribute("role", "group");
				group.setAttribute("aria-owns", items.map((item) => item.id).join(" "));
				groups.append(group);
				parent.setAttribute("aria-owns", group.id);
			}
			if (roots.length) tree.setAttribute("aria-owns", roots.map((node) => node.id).join(" "));
			else tree.removeAttribute("aria-owns");
			observe();
		};
		syncTree();

		const focusRow = (row: HTMLElement | undefined | null) => {
			if (!row) return;
			lastRow = row;
			row.focus();
			row.scrollIntoView?.({ block: "nearest" });
		};

		const onKeyDown = (event: KeyboardEvent) => {
			if (event.defaultPrevented || event.altKey || event.metaKey || event.ctrlKey) return;
			const active = doc.activeElement;
			if (!(active instanceof HTMLElement) || !root.contains(active)) return;
			if (active.closest('[data-list-dragging="true"]') || active.matches("input, textarea, [contenteditable='true']")) return;
			const row = rowOf(active);
			if (!row) return;

			if (event.key === "Tab") {
				const stops = boxStops(row, root);
				const at = stops.indexOf(active);
				const next = event.shiftKey ? (at > 0 ? stops[at - 1] : outside(root, false)) : (at >= 0 && at < stops.length - 1 ? stops[at + 1] : outside(root, true));
				if (!next) return;
				event.preventDefault();
				if (root.contains(next)) next.focus();
				else {
					lastRow = row;
					next.focus();
				}
				return;
			}
			if (event.key === "F10" && event.shiftKey || event.key === "ContextMenu") {
				event.preventDefault();
				const rect = row.getBoundingClientRect();
				row.dispatchEvent(new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: rect.left + Math.min(24, rect.width / 2), clientY: rect.top + rect.height / 2 }));
				return;
			}
			if (event.shiftKey || active !== row) return;
			const rows = rowsIn(root);
			const index = rows.indexOf(row);
			if (index < 0) return;
			const expanded = toggleOf(row).getAttribute("aria-expanded") ?? toggleOf(row).dataset.disclosureExpanded ?? row.getAttribute("aria-expanded") ?? row.dataset.disclosureExpanded;
			switch (event.key) {
				case "ArrowDown":
					event.preventDefault();
					focusRow(rows[index + 1]);
					return;
				case "ArrowUp":
					event.preventDefault();
					focusRow(rows[index - 1]);
					return;
				case "Home":
					event.preventDefault();
					focusRow(rows[0]);
					return;
				case "End":
					event.preventDefault();
					focusRow(rows.at(-1));
					return;
				case "ArrowRight":
					if (expanded === "false") {
						event.preventDefault();
						toggleOf(row).click();
						lastRow = row;
						row.focus();
					} else if (expanded === "true") {
						// Into its first child; an open row with nothing under it stays.
						event.preventDefault();
						focusRow(focusable(firstChild(row, shownRows(root))));
					}
					return;
				case "ArrowLeft":
					event.preventDefault();
					if (expanded === "true") {
						toggleOf(row).click();
						lastRow = row;
						row.focus();
					} else {
						focusRow(focusable(parentRow(row, shownRows(root))));
					}
					return;
			}
		};

		// Tab into the tree lands on the row last used, not on whichever button
		// happens to come first or last in the page.
		const onDocKeyDown = (event: KeyboardEvent) => {
			if (event.key !== "Tab") return;
			tabbing = true;
			requestAnimationFrame(() => { tabbing = false; });
		};
		const onFocusIn = (event: FocusEvent) => {
			const target = event.target;
			if (!(target instanceof HTMLElement)) return;
			const from = event.relatedTarget;
			const entering = tabbing && !(from instanceof Node && root.contains(from));
			if (entering) {
				const rows = rowsIn(root);
				const landing = lastRow && lastRow.isConnected && rows.includes(lastRow) ? lastRow : rows[0];
				if (landing && landing !== target) {
					landing.focus();
					return;
				}
			}
			if (target.matches(ROW)) lastRow = target;
		};

		root.addEventListener("keydown", onKeyDown);
		root.addEventListener("focusin", onFocusIn);
		doc.addEventListener("keydown", onDocKeyDown, true);
		return () => {
			observer.disconnect();
			groups?.replaceChildren();
			tree?.removeAttribute("aria-owns");
			for (const node of managed) node.removeAttribute("aria-owns");
			for (const node of assigned) node.removeAttribute("id");
			root.removeEventListener("keydown", onKeyDown);
			root.removeEventListener("focusin", onFocusIn);
			doc.removeEventListener("keydown", onDocKeyDown, true);
		};
	}, []);
}
