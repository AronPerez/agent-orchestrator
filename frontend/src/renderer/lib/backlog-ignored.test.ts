import { beforeEach, describe, expect, it } from "vitest";
import { clearIgnoredTickets, ignoredTickets, ignoreTicket } from "./backlog-ignored";

describe("ignored tickets", () => {
	beforeEach(() => window.localStorage.clear());

	it("keeps each project on each machine apart", () => {
		ignoreTicket(undefined, "web", "github:a/b#1");
		ignoreTicket("m4", "web", "github:a/b#2");
		expect([...ignoredTickets(undefined, "web")]).toEqual(["github:a/b#1"]);
		expect([...ignoredTickets("m4", "web")]).toEqual(["github:a/b#2"]);
		expect(ignoredTickets(undefined, "other").size).toBe(0);
	});

	it("restores a project's tickets without touching another's", () => {
		ignoreTicket(undefined, "web", "x");
		ignoreTicket(undefined, "api", "y");
		clearIgnoredTickets(undefined, "web");
		expect(ignoredTickets(undefined, "web").size).toBe(0);
		expect(ignoredTickets(undefined, "api").has("y")).toBe(true);
	});

	it("forgets the oldest past its limit and survives damaged storage", () => {
		for (let i = 0; i < 502; i += 1) ignoreTicket(undefined, "web", `t${i}`);
		const kept = ignoredTickets(undefined, "web");
		expect(kept.size).toBe(500);
		expect(kept.has("t0")).toBe(false);
		expect(kept.has("t501")).toBe(true);
		window.localStorage.setItem("ao.backlog.ignored.v1", "not json");
		expect(ignoredTickets(undefined, "web").size).toBe(0);
		ignoreTicket(undefined, "web", "again");
		expect(ignoredTickets(undefined, "web").has("again")).toBe(true);
	});
});
