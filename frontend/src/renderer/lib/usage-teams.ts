import { STANDALONE_WORKSPACE_ID, type WorkspaceSession } from "../types/workspace";
import type { UsageReport, UsageReportSession, UsageUnit } from "./usage-report";

/** What grouping reads about one session on this computer. */
export type TeamSession = Pick<
	WorkspaceSession,
	"id" | "title" | "provider" | "kind" | "workspaceId" | "parentSessionId" | "parentHostId" | "createdAt" | "replyAt" | "lastInteractionAt" | "isTerminated"
>;

export type UsageTeamMember = {
	sessionId: string;
	projectId?: string;
	harness: string;
	title: string;
	/** Absent when the session was active in the period and reported nothing. */
	usage?: UsageReportSession;
};

export type UsageTeam = {
	orchestratorId: string;
	projectId?: string;
	title: string;
	members: UsageTeamMember[];
	reported: number;
	/** Every session known or suspected to have been active reported. */
	complete: boolean;
	costNanos: number;
	tokens: number;
	pricedEvents: number;
};

export type UsageSessionRow = { type: "session"; session: UsageReportSession } | { type: "team"; team: UsageTeam };

type Activity = "active" | "inactive" | "unknown";

const projectOf = (session: TeamSession) => (session.workspaceId === STANDALONE_WORKSPACE_ID ? undefined : session.workspaceId);

/** Only the latest times are stored, so later use hides whether a session was active in an earlier period. */
function activityIn(session: TeamSession, since: number, until: number): Activity {
	const times = [session.replyAt, session.lastInteractionAt].flatMap((value) => (value ? [Date.parse(value)] : []));
	if (times.some((time) => time >= since && time < until)) return "active";
	const created = session.createdAt ? Date.parse(session.createdAt) : Number.NEGATIVE_INFINITY;
	return created < until && times.some((time) => time >= until) ? "unknown" : "inactive";
}

/** The topmost orchestrator in scope above a session, itself included; none when its parents form a loop. */
function orchestratorOf(session: TeamSession, byId: ReadonlyMap<string, TeamSession>, inScope: (session: TeamSession) => boolean): TeamSession | undefined {
	const seen = new Set<string>();
	let top: TeamSession | undefined;
	let current: TeamSession | undefined = session;
	while (current) {
		if (seen.has(current.id)) return undefined;
		seen.add(current.id);
		if (current.kind === "orchestrator" && inScope(current)) top = current;
		current = current.parentSessionId && !current.parentHostId ? byId.get(current.parentSessionId) : undefined;
	}
	return top;
}

/** The Session breakdown's rows, highest first: an orchestrator with the sessions under it is one row. */
export function groupUsageByTeam(
	report: Pick<UsageReport, "sessions" | "since" | "until">,
	sessions: readonly TeamSession[],
	unit: UsageUnit,
	projectId?: string,
): UsageSessionRow[] {
	const valueOf = (usage: { costNanos: number; tokens: number }) => (unit === "cost" ? usage.costNanos : usage.tokens);
	const since = Date.parse(report.since);
	const until = Date.parse(report.until);
	const byId = new Map(sessions.map((session) => [session.id, session]));
	const usageById = new Map(report.sessions.map((usage) => [usage.sessionId, usage]));
	const inScope = (session: TeamSession) => projectId === undefined || projectOf(session) === projectId;

	const teams = new Map<string, UsageTeam>();
	for (const session of sessions) {
		if (!inScope(session)) continue;
		const usage = usageById.get(session.id);
		const activity = usage ? "active" : activityIn(session, since, until);
		if (activity === "inactive") continue;
		const orchestrator = orchestratorOf(session, byId, inScope);
		if (!orchestrator) continue;
		let team = teams.get(orchestrator.id);
		if (!team) {
			team = {
				orchestratorId: orchestrator.id, projectId: projectOf(orchestrator), title: usageById.get(orchestrator.id)?.title ?? orchestrator.title,
				members: [], reported: 0, complete: true, costNanos: 0, tokens: 0, pricedEvents: 0,
			};
			teams.set(orchestrator.id, team);
		}
		if (!usage) team.complete = false;
		if (activity === "unknown") continue;
		team.members.push({ sessionId: session.id, projectId: projectOf(session), harness: usage?.harness ?? session.provider, title: usage?.title ?? session.title, usage });
		if (!usage) continue;
		team.reported += 1;
		team.costNanos += usage.costNanos;
		team.tokens += usage.tokens;
		team.pricedEvents += usage.pricedEvents;
	}

	const rows: UsageSessionRow[] = [];
	const grouped = new Set<string>();
	for (const team of teams.values()) {
		if (team.reported === 0 || (team.complete && team.members.every((member) => member.sessionId === team.orchestratorId))) continue;
		const rank = (member: UsageTeamMember) => (member.sessionId === team.orchestratorId ? 0 : member.usage ? 1 : 2);
		team.members.sort((a, b) =>
			rank(a) - rank(b) || (a.usage && b.usage ? valueOf(b.usage) - valueOf(a.usage) : 0) || a.title.localeCompare(b.title) || a.sessionId.localeCompare(b.sessionId));
		for (const member of team.members) grouped.add(member.sessionId);
		rows.push({ type: "team", team });
	}
	for (const session of report.sessions) if (!grouped.has(session.sessionId)) rows.push({ type: "session", session });
	const rowValue = (row: UsageSessionRow) => valueOf(row.type === "team" ? row.team : row.session);
	return rows.sort((a, b) => rowValue(b) - rowValue(a));
}

function sharedNames<T>(items: readonly T[], nameOf: (item: T) => string): Set<string> {
	const seen = new Set<string>();
	const shared = new Set<string>();
	for (const name of items.map(nameOf)) (seen.has(name) ? shared : seen).add(name);
	return shared;
}

/** The listed rows whose name alone does not tell them apart: sessions by session ID, teams by orchestrator ID. */
export function usageRowsNeedingId(rows: readonly UsageSessionRow[], projectName: (projectId: string | undefined) => string) {
	const outside = rows.flatMap((row) => (row.type === "session" ? [row.session] : []));
	const teams = rows.flatMap((row) => (row.type === "team" ? [row.team] : []));
	const titleOf = (session: { title: string }) => session.title.trim();
	const labelOf = (team: UsageTeam) => `${team.title.trim()} · ${projectName(team.projectId)}`;
	const anywhere = sharedNames([...outside, ...teams.flatMap((team) => team.members)], titleOf);
	const sessions = outside.filter((session) => anywhere.has(titleOf(session))).map((session) => session.sessionId);
	for (const team of teams) {
		const inside = sharedNames(team.members, titleOf);
		sessions.push(...team.members.filter((member) => inside.has(titleOf(member))).map((member) => member.sessionId));
	}
	const labels = sharedNames(teams, labelOf);
	return {
		sessions: new Set(sessions),
		teams: new Set(teams.filter((team) => labels.has(labelOf(team))).map((team) => team.orchestratorId)),
	};
}
