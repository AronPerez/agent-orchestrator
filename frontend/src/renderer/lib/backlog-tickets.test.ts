import { describe, expect, it } from "vitest";
import { namesTicket } from "./backlog-tickets";

describe("namesTicket", () => {
	const github = { id: "github:acme/web#9" };
	const gitlab = { id: "gitlab:group/sub/web#9" };
	const enterprise = { id: "github:acme/web#9@git.acme.dev" };
	const linear = { id: "linear:ABC-7" };

	it.each([
		[github, "github:acme/web#9"],
		[github, "acme/web#9"],
		[github, "Acme/Web#9"],
		[github, "https://github.com/acme/web/issues/9"],
		[github, "#9"],
		[github, "9"],
		[gitlab, "group/sub/web#9"],
		[gitlab, "https://gitlab.com/group/sub/web/-/issues/9"],
		[enterprise, "https://git.acme.dev/acme/web/issues/9"],
		[enterprise, "acme/web#9"],
		[linear, "linear:ABC-7"],
		[linear, "abc-7"],
		[linear, "https://linear.app/acme/issue/ABC-7/fix-the-thing"],
	])("%o is named by %s", (ticket, issueId) => {
		expect(namesTicket(ticket, issueId)).toBe(true);
	});

	it.each([
		[github, undefined],
		[github, ""],
		[github, "acme/web#90"],
		[github, "other/web#9"],
		[github, "https://gitlab.com/acme/web/-/issues/9"],
		[github, "https://github.com/acme/web/pull/9"],
		[enterprise, "https://github.com/acme/web/issues/9"],
		[linear, "ABC-70"],
		[linear, "9"],
	])("%o is not named by %s", (ticket, issueId) => {
		expect(namesTicket(ticket, issueId)).toBe(false);
	});
});
