export function quietProjectsParent(row: HTMLElement, rows: HTMLElement[]): HTMLElement | null {
	const sessionsSection = row.dataset.sidebarNavRow === "more" ? row.closest("[data-scratchpad-section]") : null;
	if (sessionsSection) return sessionsSection.querySelector<HTMLElement>('[data-sidebar-nav-row="section"]');
	if (!["project", "toggle", "more", "recovery"].includes(row.dataset.sidebarNavRow ?? "") && !(row.dataset.sidebarNavRow === "section" && row.closest("[data-quiet-projects-list]"))) return null;
	return rows.find((candidate) => candidate.closest("[data-quiet-projects-header]")) ?? null;
}
