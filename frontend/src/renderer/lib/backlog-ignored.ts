// Tickets the person dismissed from the Backlog page's New tickets. The list is
// kept on this computer: it is a preference about what to look at, not a fact
// the daemon needs.
const STORAGE_KEY = "ao.backlog.ignored.v1";
const MAX_PER_PROJECT = 500;

type Stored = Record<string, string[]>;

const scope = (hostId: string | undefined, projectId: string) => `${hostId ?? "local"}|${projectId}`;

function read(): Stored {
	try {
		const parsed: unknown = JSON.parse(window.localStorage.getItem(STORAGE_KEY) ?? "{}");
		return parsed && typeof parsed === "object" && !Array.isArray(parsed) ? (parsed as Stored) : {};
	} catch {
		return {};
	}
}

export function ignoredTickets(hostId: string | undefined, projectId: string): ReadonlySet<string> {
	const ids = read()[scope(hostId, projectId)];
	return new Set(Array.isArray(ids) ? ids.filter((id) => typeof id === "string") : []);
}

/** Dismisses a ticket. The oldest dismissals are forgotten past a limit. */
export function ignoreTicket(hostId: string | undefined, projectId: string, ticketId: string): void {
	const stored = read();
	const key = scope(hostId, projectId);
	const current = (stored[key] ?? []).filter((id) => id !== ticketId);
	stored[key] = [...current, ticketId].slice(-MAX_PER_PROJECT);
	window.localStorage.setItem(STORAGE_KEY, JSON.stringify(stored));
}

export function clearIgnoredTickets(hostId: string | undefined, projectId: string): void {
	const stored = read();
	delete stored[scope(hostId, projectId)];
	window.localStorage.setItem(STORAGE_KEY, JSON.stringify(stored));
}
