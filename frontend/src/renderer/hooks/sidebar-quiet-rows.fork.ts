export function quietProjectsParent(row: HTMLElement, rows: HTMLElement[]): HTMLElement | null {
	if (!["project", "toggle", "more", "recovery"].includes(row.dataset.sidebarNavRow ?? "") && !(row.dataset.sidebarNavRow === "section" && row.closest("[data-quiet-projects-list]"))) return null;
	return rows.find((candidate) => candidate.closest("[data-quiet-projects-header]")) ?? null;
}
