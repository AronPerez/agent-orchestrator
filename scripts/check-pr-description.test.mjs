import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { test } from "node:test";
import { fileURLToPath } from "node:url";

import { checkPullRequest, ENFORCED_FROM, findProblems } from "./check-pr-description.mjs";
import { findDescriptions } from "./pr-description-hook.mjs";

const template = readFileSync(new URL("../.github/pull_request_template.md", import.meta.url), "utf8");
const good = [
	"One line on who benefits.",
	"## Ticket\nNone",
	"## What changes\n### Today\nIt waits.",
	"## Would I merge it?\nYes.",
	"## Proof\n```\n# not a heading\nok\n```",
].join("\n\n");
const screen = ["frontend/src/renderer/components/Sidebar.tsx"];
const picture = "\n![After](https://github.com/user-attachments/assets/1b2c)";
const problems = (body, extra = {}) => findProblems({ template, body, title: "fix: x", files: [], ...extra });
const texts = (body, extra) => problems(body, extra).map((problem) => problem.message);

test("a filled-in description passes, with extra headings, other case and CRLF", () => {
	assert.deepEqual(problems(good), []);
	assert.deepEqual(problems(good.replaceAll("\n", "\r\n")), []);
	assert.deepEqual(problems(good.replace("## Would I merge it?", "## would I merge it")), []);
	assert.deepEqual(problems(`${good}\n\n## Limits\nNone known.`), []);
});

test("the untouched template and an empty body fail on every heading", () => {
	assert.equal(problems(template).length, 4);
	assert.equal(problems(null).length, 4);
	assert.match(texts(template)[0], /"## Ticket" is empty/);
	assert.match(texts("")[0], /"## Ticket" is missing/);
});

test("a heading inside code or a comment does not count", () => {
	const body = good.replace("## Ticket\nNone", "```\n## Ticket\nNone\n```\n<!--\n## Ticket\nNone\n-->");
	assert.match(texts(body).join(), /"## Ticket" is missing/);
});

test("a screen change needs a picture reviewers can open, or a reason", () => {
	assert.match(texts(good, { files: screen })[0], /Sidebar\.tsx/);
	assert.deepEqual(problems(good + picture, { files: screen }), []);
	assert.deepEqual(problems(`${good}\n\nhttps://github.com/user-attachments/assets/1b2c`, { files: screen }), []);
	assert.deepEqual(problems(`${good}\n\n- **No visible change:** types only`, { files: screen }), []);
	for (const line of [
		"![After](./after.png)",
		"![After](https://example.com/after.png)",
		`\`${picture.trim()}\``,
		"No visible change:",
	]) {
		assert.equal(problems(`${good}\n\n${line}`, { files: screen }).length, 1, line);
	}
});

test("tests, logic files and branch syncs need no picture", () => {
	assert.deepEqual(problems(good, { files: ["frontend/src/renderer/lib/a.ts", "frontend/src/renderer/a.test.tsx"] }), []);
	assert.deepEqual(problems(good, { files: screen, title: "chore: sync develop with main" }), []);
	assert.equal(problems(good, { files: screen, title: "fix: sync the sidebar" }).length, 1);
});

test("only ready pull requests opened after the start are blocked", () => {
	const pr = (extra) => ({ title: "fix: x", body: good, created_at: ENFORCED_FROM, user: { type: "User" }, ...extra });
	const run = (extra, files = []) => {
		const { blocking, warnings } = checkPullRequest({ template, files, pr: pr(extra) });
		return [blocking.length, warnings.length];
	};
	assert.deepEqual(run({ body: "" }), [4, 0]);
	assert.deepEqual(run({ body: "", draft: true }), [4, 0]);
	assert.deepEqual(run({ body: "", created_at: "2026-12-31T00:00:00Z" }), [0, 4]);
	assert.deepEqual(run({ body: "", user: { type: "Bot" } }), [0, 0]);
	assert.deepEqual(run({ draft: true }, screen), [0, 1]);
	assert.deepEqual(run({ draft: false }, screen), [1, 0]);
});

test("the command exits 1 only for a blocking problem and keeps file names out of workflow commands", () => {
	const dir = mkdtempSync(join(tmpdir(), "pr-description-"));
	try {
		const files = join(dir, "files");
		const event = join(dir, "event.json");
		const run = (pr) => {
			writeFileSync(event, JSON.stringify({ pull_request: { title: "fix: x", user: { type: "User" }, ...pr } }));
			return spawnSync(process.execPath, [fileURLToPath(new URL("./check-pr-description.mjs", import.meta.url)), event, files], {
				encoding: "utf8",
			});
		};
		writeFileSync(files, "frontend/src/renderer/a%0A::x.tsx\n");
		const bad = run({ body: good, created_at: ENFORCED_FROM });
		assert.equal(bad.status, 1);
		assert.match(bad.stdout, /^::error title=PR description::.*a%250A::x\.tsx/m);
		const old = run({ body: "", created_at: "2026-12-31T00:00:00Z" });
		assert.equal(old.status, 0);
		assert.match(old.stdout, /^::warning title=PR description::/m);
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
});

test("the session hook finds the description in gh pr create and edit, and nothing else", () => {
	const dir = mkdtempSync(join(tmpdir(), "pr-description-"));
	try {
		writeFileSync(join(dir, "body.md"), "from file");
		const find = (command) => findDescriptions(command, dir);
		const create = (body, cwd = dir) => [{ action: "create", body, cwd, selector: undefined }];
		assert.deepEqual(find(`gh pr create --draft --title "a b" --body "it's here"`), create("it's here"));
		assert.deepEqual(find("cd sub && GH_TOKEN=y gh pr create -F ../body.md"), create("from file", join(dir, "sub")));
		assert.deepEqual(find("gh pr create --body-file=body.md --base develop"), create("from file"));
		assert.deepEqual(
			find(`gh pr create --body "$(cat <<'EOF'\n## Ticket\nsays "hi" && more\nEOF\n)" --draft`),
			create('## Ticket\nsays "hi" && more'),
		);
		assert.deepEqual(find("gh pr edit 12 --body x"), [{ action: "edit", body: "x", cwd: dir, selector: "12" }]);
		for (const command of [
			'gh pr create --body "$BODY"',
			`gh pr create --body "it's $BODY's"`,
			"gh pr create -F -",
			"gh pr create -F missing.md",
			"echo new > body.md && gh pr create -F body.md",
			'cd "$OTHER" && gh pr create --body x',
			"gh pr create --base main --body x",
			"gh pr create -R someone/else --body x",
			"gh pr create --help",
			"gh pr create --fill",
			"gh pr edit 12 --add-label x",
			"gh pr edit --body x 12",
			"gh pr edit --body=x 12",
			"gh pr comment 12 --body x",
			'git commit -m "gh pr create --body x"',
			'echo "unclosed',
		]) {
			assert.deepEqual(find(command), [], command);
		}
	} finally {
		rmSync(dir, { recursive: true, force: true });
	}
});
