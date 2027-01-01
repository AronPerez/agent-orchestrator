// Run by Claude Code (.claude/settings.json) and Codex (.codex/hooks.json) before a shell command.
// Refuses `gh pr create --body-file <file>` when the file does not follow the template.
//
// Exit code 2 refuses the command. Any other ending, a crash included, lets it run: CI checks it later.

import { readFileSync } from "node:fs";
import { resolve } from "node:path";

import { BLOCKS_FROM, findProblems } from "./rules.mjs";

const { cwd, tool_input } = JSON.parse(readFileSync(0, "utf8"));
const command = tool_input.command;

const createsPullRequest = command.startsWith("gh pr create ");
const goesElsewhere = ["--base main", "-B main", "OrchestratorInc/"].some((text) => command.includes(text));
const file = command.match(/ (?:--body-file|-F)[ =]["']?([^\s"']+)/)?.[1];

if (createsPullRequest && !goesElsewhere && file && new Date() >= BLOCKS_FROM) {
	const problems = findProblems(readFileSync(resolve(cwd, file), "utf8"));
	if (problems.length > 0) {
		console.error(`Not created. Fix ${file} first:\n${problems.join("\n")}`);
		process.exitCode = 2;
	}
}
