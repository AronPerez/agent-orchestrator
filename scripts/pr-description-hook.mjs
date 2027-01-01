// Claude Code PreToolUse hook (.claude/settings.json): refuses a `gh pr create` whose description lacks a
// template heading, before anything is public. It only judges a body it can read for certain and lets the
// rest through, because the PR description workflow checks every pull request anyway.

import { readFileSync } from "node:fs";
import { basename, resolve } from "node:path";
import { fileURLToPath } from "node:url";

import { ENFORCED_FROM, findProblems, readTemplate } from "./check-pr-description.mjs";

const HEREDOC = /\$\(\s*cat\s+<<-?\s*(['"]?)(\w+)\1[ \t]*\n([\s\S]*?)\n[ \t]*\2[ \t]*\n?\s*\)/g;
const MARK = "\u0000";

// Splits a command line into commands of words. Returns [] when a quote is left open.
function parse(line) {
	const commands = [[]];
	const token = /\\\n|\s*(?:&&|\|\||[;|&\n()])\s*|[ \t]+|((?:"(?:\\[\s\S]|[^"\\])*"|'[^']*'|\\[^\n]|[^\s;|&()"'\\])+)/gy;
	while (token.lastIndex < line.length) {
		const match = token.exec(line);
		if (!match) return [];
		if (match[1] !== undefined) {
			const word = match[1].replace(
				/"((?:\\[\s\S]|[^"\\])*)"|'([^']*)'|\\([\s\S])/g,
				(_, double, single, escaped) => double?.replace(/\\(["\\$`])/g, "$1") ?? single ?? escaped,
			);
			commands.at(-1).push({ word, raw: match[1] });
		} else if (!/^(?:[ \t]+|\\\n)$/.test(match[0])) {
			commands.push([]); // an operator or a line end, not just a space or a continued line
		}
	}
	return commands;
}

// True when the shell would still change the word, so its final text is unknown here.
const unresolved = (raw) => {
	const expandable = raw.replace(/"((?:\\[\s\S]|[^"\\])*)"|'[^']*'|\\[\s\S]/g, (_, double) =>
		(double ?? "").replace(/\\[\s\S]/g, ""),
	);
	return /[$`]/.test(expandable);
};

export function createdBodies(command, cwd) {
	const heredocs = [];
	const line = command.replace(HEREDOC, (_, _quote, _tag, text) => `${MARK}${heredocs.push(text) - 1}${MARK}`);
	const bodies = [];
	for (const words of parse(line)) {
		const start = words.findIndex(({ word }) => !/^\w+=/.test(word));
		const [gh, pr, create, ...args] = words.slice(Math.max(start, 0));
		if (!gh || basename(gh.word) !== "gh" || pr?.word !== "pr" || create?.word !== "create") continue;

		const option = (long, short) => {
			let found;
			args.forEach(({ word, raw }, i) => {
				if (word === long || word === short) found = args[i + 1];
				else if (word.startsWith(`${long}=`)) found = { word: word.slice(long.length + 1), raw };
			});
			return found;
		};
		if (option("--repo", "-R") || (option("--base", "-B")?.word ?? "develop") !== "develop") continue;

		const body = option("--body", "-b");
		const file = option("--body-file", "-F");
		if (body && !unresolved(body.raw)) {
			bodies.push(body.word.replace(new RegExp(`${MARK}(\\d+)${MARK}`, "g"), (_, i) => heredocs[i]));
		} else if (file && file.word !== "-" && !unresolved(file.raw)) {
			// Named twice means this same command may still write it, so what is on disk now proves nothing.
			if (command.split(basename(file.word)).length > 2) continue;
			try {
				bodies.push(readFileSync(resolve(cwd, file.word), "utf8"));
			} catch {
				// Not readable from here: the workflow judges it.
			}
		}
	}
	return bodies;
}

function main() {
	if (Date.now() < Date.parse(ENFORCED_FROM)) return;
	const { tool_input: input, cwd } = JSON.parse(readFileSync(0, "utf8"));
	const template = readTemplate();
	const problems = createdBodies(input?.command ?? "", cwd ?? process.cwd()).flatMap((body) =>
		findProblems({ template, body, title: "", files: [] }),
	);
	if (problems.length === 0) return;
	const permissionDecisionReason = [
		"This pull request description would fail the PR description check:",
		...problems.map(({ message }) => `- ${message}`),
		"The headings are in .github/pull_request_template.md.",
	].join("\n");
	console.log(
		JSON.stringify({
			hookSpecificOutput: { hookEventName: "PreToolUse", permissionDecision: "deny", permissionDecisionReason },
		}),
	);
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main();
