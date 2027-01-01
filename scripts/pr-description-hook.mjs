// Claude Code PreToolUse hook (.claude/settings.json): tells an agent that the description in its
// `gh pr create` or `gh pr edit` would fail the PR description check, before the text is public. It warns
// about pull requests the check only warns about, and refuses the rest. It judges only what it can read for
// certain: anything else, and any fault in here, lets the command run, because CI checks every pull request.

import { execFileSync } from "node:child_process";
import { readFileSync, realpathSync } from "node:fs";
import { basename, resolve, sep } from "node:path";
import { fileURLToPath } from "node:url";

import { findProblems, isEnforced, readTemplate } from "./check-pr-description.mjs";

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

// The descriptions a command line would publish: [{ action, body, cwd, selector }].
export function findDescriptions(command, cwd) {
	const heredocs = [];
	const line = command.replace(HEREDOC, (_, _quote, _tag, text) => `${MARK}${heredocs.push(text) - 1}${MARK}`);
	const found = [];
	for (const words of parse(line)) {
		const start = words.findIndex(({ word }) => !/^\w+=/.test(word));
		const [program, group, action, ...args] = words.slice(Math.max(start, 0));
		if (program?.word === "cd") {
			if (!group || unresolved(group.raw) || group.word.startsWith("~")) return found;
			cwd = resolve(cwd, group.word);
			continue;
		}
		if (!program || basename(program.word) !== "gh" || group?.word !== "pr") continue;
		if (action?.word !== "create" && action?.word !== "edit") continue;

		const option = (long, short) => {
			let value;
			args.forEach(({ word, raw }, i) => {
				if (word === long || word === short) value = args[i + 1];
				else if (word.startsWith(`${long}=`)) value = { word: word.slice(long.length + 1), raw };
			});
			return value;
		};
		if (option("--repo", "-R") || (option("--base", "-B")?.word ?? "develop") !== "develop") continue;

		// A word that belongs to no option, after the options, may name another pull request than we would look up.
		const stray = ({ word }, i) => i > 0 && !word.startsWith("-") && !/^-[^=]*$/.test(args[i - 1].word);
		if (action.word === "edit" && args.some(stray)) continue;

		const publishes = (body) =>
			// gh takes the pull request to edit as its first argument, or the current branch's without one.
			found.push({ action: action.word, body, cwd, selector: args[0]?.word.startsWith("-") ? undefined : args[0]?.word });
		const body = option("--body", "-b");
		const file = option("--body-file", "-F");
		if (body && !unresolved(body.raw)) {
			publishes(body.word.replace(new RegExp(`${MARK}(\\d+)${MARK}`, "g"), (_, i) => heredocs[i]));
		} else if (file && file.word !== "-" && !unresolved(file.raw)) {
			// Named twice means this same command may still write it, so what is on disk now proves nothing.
			if (command.split(basename(file.word)).length > 2) continue;
			try {
				publishes(readFileSync(resolve(cwd, file.word), "utf8"));
			} catch {
				// Not readable from here: CI judges it.
			}
		}
	}
	return found;
}

// The pull request as the check will see it. Throws when GitHub cannot be asked, which lets the command run.
function pullRequest({ action, cwd, selector }) {
	if (action === "create") return { createdAt: new Date().toISOString(), baseRefName: "develop" };
	const args = ["pr", "view", ...(selector ? [selector] : []), "--json", "createdAt,baseRefName"];
	return JSON.parse(execFileSync("gh", args, { cwd, encoding: "utf8", timeout: 5000, stdio: ["ignore", "pipe", "ignore"] }));
}

function main() {
	const { tool_input: input, cwd } = JSON.parse(readFileSync(0, "utf8"));
	const root = realpathSync(fileURLToPath(new URL("..", import.meta.url)));
	const template = readTemplate();
	for (const description of findDescriptions(input.command, cwd)) {
		// Another repository has its own template.
		if (!`${realpathSync(description.cwd)}${sep}`.startsWith(`${root}${sep}`)) continue;
		const problems = findProblems({ template, body: description.body, title: "", files: [] });
		if (problems.length === 0) continue;
		const { createdAt, baseRefName } = pullRequest(description);
		if (baseRefName !== "develop") continue;
		const refuse = isEnforced(createdAt);
		const message = [
			`This pull request description ${refuse ? "would fail" : "gets warnings from"} the PR description check:`,
			...problems.map((problem) => `- ${problem.message}`),
			"The headings are in .github/pull_request_template.md.",
		].join("\n");
		const answer = refuse
			? { permissionDecision: "deny", permissionDecisionReason: message }
			: { additionalContext: message };
		console.log(JSON.stringify({ hookSpecificOutput: { hookEventName: "PreToolUse", ...answer } }));
		return;
	}
}

if (process.argv[1] && realpathSync(process.argv[1]) === realpathSync(fileURLToPath(import.meta.url))) main();
