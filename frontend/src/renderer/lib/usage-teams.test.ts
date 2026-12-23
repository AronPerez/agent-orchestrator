// @vitest-environment node
import { describe, expect, it } from "vitest";
import type { UsageReport, UsageReportSession } from "./usage-report";
import { groupUsageByTeam, type TeamSession, usageRowsNeedingId, type UsageSessionRow } from "./usage-teams";

const IN_PERIOD = "2026-12-20T10:00:00Z";
const BEFORE = "2026-12-01T10:00:00Z";
const AFTER = "2026-12-22T10:00:00Z";

function used(sessionId: string, costNanos: number, overrides: Partial<UsageReportSession> = {}): UsageReportSession {
	return { sessionId, projectId: "shop", harness: "codex", title: `${sessionId} title`, events: 1, pricedEvents: 1, tokens: costNanos * 10, costNanos, lastUsedAt: IN_PERIOD, ...overrides };
}

function report(...sessions: UsageReportSession[]): Pick<UsageReport, "sessions" | "since" | "until"> {
	return { since: "2026-12-14T00:00:00Z", until: "2026-12-21T00:00:00Z", sessions };
}

function known(id: string, overrides: Partial<TeamSession> = {}): TeamSession {
	return { id, title: `${id} title`, provider: "codex", kind: "worker", workspaceId: "shop", replyAt: IN_PERIOD, ...overrides };
}

const lead = (id = "lead", overrides: Partial<TeamSession> = {}) => known(id, { kind: "orchestrator", ...overrides });
const under = (parentSessionId: string, id: string, overrides: Partial<TeamSession> = {}) => known(id, { parentSessionId, ...overrides });

function shape(rows: UsageSessionRow[]) {
	return rows.map((row) => (row.type === "session" ? row.session.sessionId : { [row.team.orchestratorId]: row.team.members.map((member) => (member.usage ? member.sessionId : `${member.sessionId}?`)) }));
}

function teamOf(rows: UsageSessionRow[]) {
	const row = rows.find((item) => item.type === "team");
	if (row?.type !== "team") throw new Error("no team");
	return row.team;
}

describe("groupUsageByTeam", () => {
	it("puts a team in one row, its orchestrator first, and leaves the rest as they are", () => {
		const rows = groupUsageByTeam(report(used("form", 36), used("solo", 12), used("search", 7)), [lead(), under("lead", "form"), under("lead", "copy"), known("solo"), known("search")], "cost");
		expect(shape(rows)).toEqual([{ lead: ["lead?", "form", "copy?"] }, "solo", "search"]);
		expect(teamOf(rows)).toMatchObject({ title: "lead title", projectId: "shop", reported: 1, costNanos: 36, tokens: 360, pricedEvents: 1 });
	});

	it("ranks a team by its sum, in the chosen unit", () => {
		const sessions = [lead(), under("lead", "form"), known("solo")];
		const data = report(used("solo", 50, { tokens: 1 }), used("lead", 30, { tokens: 5 }), used("form", 25, { tokens: 9 }));
		expect(shape(groupUsageByTeam(data, sessions, "cost"))).toEqual([{ lead: ["lead", "form"] }, "solo"]);
		expect(shape(groupUsageByTeam(report(used("solo", 1, { tokens: 20 }), used("lead", 30, { tokens: 5 }), used("form", 25, { tokens: 9 })), sessions, "tokens"))).toEqual(["solo", { lead: ["lead", "form"] }]);
	});

	it("adds up priced and unpriced usage without inventing a cost for a missing report", () => {
		const team = teamOf(groupUsageByTeam(report(used("form", 36), used("stock", 0, { pricedEvents: 0, tokens: 7 })), [lead(), under("lead", "form"), under("lead", "stock"), under("lead", "copy")], "cost"));
		expect(team).toMatchObject({ reported: 2, costNanos: 36, tokens: 367, pricedEvents: 1 });
		expect(team.members.map((member) => member.sessionId)).toEqual(["lead", "form", "stock", "copy"]);
	});

	it("keeps an archived worker in its team", () => {
		const rows = groupUsageByTeam(report(used("form", 36)), [lead(), under("lead", "form", { isTerminated: true })], "cost");
		expect(shape(rows)).toEqual([{ lead: ["lead?", "form"] }]);
	});

	it("gathers a nested manager's sessions under the topmost orchestrator, each once", () => {
		const sessions = [lead(), under("lead", "manager", { kind: "orchestrator" }), under("manager", "form"), under("form", "copy")];
		expect(shape(groupUsageByTeam(report(used("manager", 5), used("form", 36), used("copy", 1)), sessions, "cost"))).toEqual([{ lead: ["lead?", "form", "manager", "copy"] }]);
	});

	it("stops at a loop, a missing parent, a parent on another computer and a chain without an orchestrator", () => {
		const sessions = [
			lead("loop-a", { parentSessionId: "loop-b" }), lead("loop-b", { parentSessionId: "loop-a" }),
			under("gone", "orphan"), lead(), under("lead", "elsewhere", { parentHostId: "h_other" }),
			known("root"), under("root", "child"),
		];
		const data = report(used("loop-a", 6), used("loop-b", 5), used("orphan", 4), used("elsewhere", 3), used("root", 2), used("child", 1));
		expect(shape(groupUsageByTeam(data, sessions, "cost"))).toEqual(["loop-a", "loop-b", "orphan", "elsewhere", "root", "child"]);
	});

	it("keeps every reported session exactly once, so the total does not change", () => {
		const data = report(used("form", 36), used("deleted", 30), used("lead", 9), used("solo", 12));
		const rows = groupUsageByTeam(data, [lead(), under("lead", "form"), known("solo")], "cost");
		const ids = rows.flatMap((row) => (row.type === "session" ? [row.session] : row.team.members.flatMap((member) => member.usage ?? [])));
		expect(ids.map((session) => session.sessionId).sort()).toEqual(["deleted", "form", "lead", "solo"]);
		expect(rows.reduce((sum, row) => sum + (row.type === "session" ? row.session.costNanos : row.team.costNanos), 0)).toBe(87);
	});

	it("applies the project filter to the team", () => {
		const sessions = [lead(), under("lead", "form"), under("lead", "copy", { workspaceId: "web" }), under("copy", "stock")];
		expect(shape(groupUsageByTeam(report(used("form", 36)), sessions, "cost", "shop"))).toEqual([{ lead: ["lead?", "form", "stock?"] }]);
		expect(shape(groupUsageByTeam(report(used("copy", 5, { projectId: "web" })), sessions, "cost", "web"))).toEqual(["copy"]);
	});

	it("lists a session without a report only when a stored time falls inside the period", () => {
		const sessions = [
			lead(), under("lead", "form"),
			under("lead", "old", { replyAt: BEFORE, lastInteractionAt: BEFORE }),
			under("lead", "never", { replyAt: undefined }),
			under("lead", "prompted", { replyAt: undefined, lastInteractionAt: IN_PERIOD }),
			under("lead", "later", { replyAt: AFTER, lastInteractionAt: IN_PERIOD }),
		];
		expect(shape(groupUsageByTeam(report(used("form", 36)), sessions, "cost"))).toEqual([{ lead: ["lead?", "form", "later?", "prompted?"] }]);
	});

	describe("whether a team is complete", () => {
		const complete = (...extra: TeamSession[]) => teamOf(groupUsageByTeam(report(used("lead", 9), used("form", 36)), [lead(), under("lead", "form"), ...extra], "cost", "shop")).complete;

		it("is complete when every listed session reported", () => {
			expect(complete()).toBe(true);
		});

		it("is not while a listed session has no report", () => {
			expect(complete(under("lead", "copy"))).toBe(false);
		});

		it.each([
			["created before the period and used again after it", { createdAt: BEFORE, replyAt: AFTER }],
			["created inside the period, where nothing says it was given work, and used after it", { createdAt: IN_PERIOD, replyAt: undefined, lastInteractionAt: AFTER }],
			["used after the period, with no creation time", { replyAt: AFTER }],
		] as const)("is not while a session may have been active: %s", (_, times) => {
			const extra = under("lead", "doubt", times);
			expect(complete(extra)).toBe(false);
			expect(shape(groupUsageByTeam(report(used("lead", 9), used("form", 36)), [lead(), under("lead", "form"), extra], "cost"))).toEqual([{ lead: ["lead", "form"] }]);
		});

		it.each([
			["created after the period", { createdAt: AFTER, replyAt: AFTER }],
			["last used before the period", { createdAt: BEFORE, replyAt: BEFORE, lastInteractionAt: BEFORE }],
			["never given work", { createdAt: IN_PERIOD, replyAt: undefined }],
			["in a project the filter leaves out", { createdAt: BEFORE, replyAt: AFTER, workspaceId: "web" }],
		] as const)("ignores a session that is not in doubt: %s", (_, times) => {
			expect(complete(under("lead", "clear", times))).toBe(true);
		});

		it("counts a doubtful orchestrator too", () => {
			const rows = groupUsageByTeam(report(used("form", 36)), [lead("lead", { createdAt: BEFORE, replyAt: AFTER }), under("lead", "form")], "cost");
			expect(shape(rows)).toEqual([{ lead: ["form"] }]);
			expect(teamOf(rows).complete).toBe(false);
		});
	});

	it("keeps a session from another project in the team when there is no filter", () => {
		const team = teamOf(groupUsageByTeam(report(used("form", 36), used("copy", 5, { projectId: "web" })), [lead(), under("lead", "form"), under("lead", "copy", { workspaceId: "web" })], "cost"));
		expect(team.costNanos).toBe(41);
		expect(team.members.map((member) => [member.sessionId, member.projectId])).toEqual([["lead", "shop"], ["form", "shop"], ["copy", "web"]]);
	});

	it("shows no team when nobody in it reported", () => {
		expect(shape(groupUsageByTeam(report(used("solo", 12)), [lead(), under("lead", "form"), known("solo")], "cost"))).toEqual(["solo"]);
	});

	it("keeps an orchestrator with no other session to show as an ordinary row", () => {
		const sessions = [lead(), under("lead", "old", { replyAt: BEFORE })];
		expect(shape(groupUsageByTeam(report(used("lead", 9)), sessions, "cost"))).toEqual(["lead"]);
	});

	it("keeps an incomplete team whose only listed session is its orchestrator, ranked and summed as a team", () => {
		const sessions = [lead(), under("lead", "doubt", { createdAt: BEFORE, replyAt: AFTER }), known("low"), known("high")];
		const data = report(used("low", 2, { tokens: 500 }), used("lead", 9), used("high", 36));
		const rows = groupUsageByTeam(data, sessions, "cost");
		expect(shape(rows)).toEqual(["high", { lead: ["lead"] }, "low"]);
		expect(teamOf(rows)).toMatchObject({ complete: false, reported: 1, costNanos: 9, tokens: 90, pricedEvents: 1 });
		expect(rows.reduce((sum, row) => sum + (row.type === "session" ? row.session.costNanos : row.team.costNanos), 0)).toBe(47);
		expect(shape(groupUsageByTeam(data, sessions, "tokens"))).toEqual(["low", "high", { lead: ["lead"] }]);
	});

	it("keeps that one-session team only while the doubtful session is inside the project filter", () => {
		const data = report(used("lead", 9));
		const doubtIn = (workspaceId: string) => [lead(), under("lead", "doubt", { createdAt: BEFORE, replyAt: AFTER, workspaceId })];
		expect(shape(groupUsageByTeam(data, doubtIn("shop"), "cost", "shop"))).toEqual([{ lead: ["lead"] }]);
		expect(shape(groupUsageByTeam(data, doubtIn("web"), "cost", "shop"))).toEqual(["lead"]);
	});

	it("keeps today's order when there is no team", () => {
		expect(shape(groupUsageByTeam(report(used("a", 5), used("b", 5), used("c", 9)), [], "cost"))).toEqual(["c", "a", "b"]);
	});
});

describe("usageRowsNeedingId", () => {
	const needing = (rows: UsageSessionRow[], names: Record<string, string> = {}) => {
		const { sessions, teams } = usageRowsNeedingId(rows, (projectId) => names[projectId ?? ""] ?? projectId ?? "No project");
		return { sessions: [...sessions].sort(), teams: [...teams].sort() };
	};
	const titled = (sessionId: string, title: string, overrides: Partial<UsageReportSession> = {}) => used(sessionId, 1, { title, ...overrides });

	it("asks for nothing while every name appears once", () => {
		const rows = groupUsageByTeam(report(titled("form", "Labels"), titled("solo", "Stock count")), [lead(), under("lead", "form")], "cost");
		expect(needing(rows)).toEqual({ sessions: [], teams: [] });
	});

	it("marks every session outside a team that shares a name, comparing trimmed and otherwise exact", () => {
		const rows = groupUsageByTeam(report(titled("a", "Labels"), titled("b", " Labels "), titled("c", "labels"), titled("d", "Labels 2")), [], "cost");
		expect(needing(rows)).toEqual({ sessions: ["a", "b"], teams: [] });
	});

	it("marks the session outside a team, not the team's own, when they share a name", () => {
		const rows = groupUsageByTeam(report(titled("form", "Labels"), titled("solo", "Labels")), [lead(), under("lead", "form")], "cost");
		expect(needing(rows)).toEqual({ sessions: ["solo"], teams: [] });
	});

	it("marks both sessions of a name that repeats inside one team", () => {
		const rows = groupUsageByTeam(report(titled("form", "Labels"), titled("copy", "Labels")), [lead(), under("lead", "form"), under("lead", "copy")], "cost");
		expect(needing(rows)).toEqual({ sessions: ["copy", "form"], teams: [] });
	});

	it("leaves a name that two teams each use once", () => {
		const sessions = [lead("one", { title: "North lead" }), under("one", "form"), lead("two", { title: "South lead" }), under("two", "copy")];
		const rows = groupUsageByTeam(report(titled("form", "Labels"), titled("copy", "Labels")), sessions, "cost");
		expect(needing(rows)).toEqual({ sessions: [], teams: [] });
	});

	it("marks the team rows of two replaced orchestrators of one project, and not their own rows", () => {
		const sessions = [lead("old", { title: "Lead" }), under("old", "form"), lead("new", { title: "Lead" }), under("new", "copy")];
		const rows = groupUsageByTeam(report(titled("old", "Lead"), titled("form", "Labels"), titled("new", "Lead"), titled("copy", "Stock count")), sessions, "cost");
		expect(needing(rows)).toEqual({ sessions: [], teams: ["new", "old"] });
	});

	it("goes by the project name a team row shows, not by the project", () => {
		const sessions = [lead("one", { title: "Lead" }), under("one", "form"), lead("two", { title: "Lead", workspaceId: "web" }), under("two", "copy", { workspaceId: "web" })];
		const rows = groupUsageByTeam(report(titled("form", "Labels"), titled("copy", "Stock count", { projectId: "web" })), sessions, "cost");
		expect(needing(rows, { shop: "storefront", web: "storefront" })).toEqual({ sessions: [], teams: ["one", "two"] });
		expect(needing(rows, { shop: "storefront", web: "website" })).toEqual({ sessions: [], teams: [] });
	});

	it("counts every row it is given, however far apart", () => {
		const between = Array.from({ length: 30 }, (_, index) => titled(`other-${index}`, `Other ${index}`));
		const rows = groupUsageByTeam(report(titled("first", "Labels"), ...between, titled("last", "Labels")), [], "cost");
		expect(needing(rows)).toEqual({ sessions: ["first", "last"], teams: [] });
	});
});
