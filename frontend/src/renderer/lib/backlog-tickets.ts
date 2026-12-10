import { trackerIssueLink } from "../types/workspace";

const LINEAR_KEY = /^(?:linear:)?([a-z][a-z0-9]*-\d+)$/i;
const LINEAR_URL = /^https:\/\/linear\.app\/[^/]+\/issue\/([a-z][a-z0-9]*-\d+)(?:[/?#]|$)/i;

/**
 * Whether a session's or queued task's issue id names this ticket. A worker keeps
 * the reference it was started with: the full id, an issue URL, "owner/repo#12",
 * or the bare number of the project's own repository.
 */
export function namesTicket(ticket: { id: string }, issueId: string | undefined): boolean {
	const named = issueId?.trim();
	if (!named) return false;
	if (named === ticket.id) return true;
	if (ticket.id.startsWith("linear:")) {
		const key = LINEAR_KEY.exec(named)?.[1] ?? LINEAR_URL.exec(named)?.[1];
		return key?.toUpperCase() === ticket.id.slice("linear:".length).toUpperCase();
	}
	const issue = trackerIssueLink(ticket.id);
	if (!issue) return false;
	const bare = /^#?(\d+)$/.exec(named)?.[1];
	if (bare) return Number(bare) === issue.number;
	// "owner/repo#12" and a self-hosted forge's URL are read against the ticket's own repository.
	const repository = new URL(`/${issue.repo}`, issue.url).href;
	const other = trackerIssueLink(named, repository, ticket.id.startsWith("gitlab:") ? "gitlab" : "github");
	return other?.url.toLowerCase() === issue.url.toLowerCase();
}
