// Checks a pull request's description against .github/pull_request_template.md.
//
//   node scripts/check-pr-description.mjs <event.json> <changed-files.txt>
//
// .github/workflows/pr-description.yml runs this, and scripts/pr-description-hook.mjs reuses it. The
// required headings are the template's own "##" headings, so the template is the only place to change them.

import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { fileURLToPath } from "node:url";

// Pull requests opened before this only get warnings: they were written before the headings existed.
// Jan 3, 2027, 12:00 AM in Chicago. This is the only place to move it; the hook follows it too.
export const ENFORCED_FROM = "2027-01-03T06:00:00Z";
export const isEnforced = (createdAt) => Date.parse(createdAt) >= Date.parse(ENFORCED_FROM);

const SCREEN_FILE = /^(?:frontend\/src\/renderer|packages\/(?:mobile|product-ui))\/.+\.(?:tsx|css)$/;
const TEST_FILE = /\.(?:test|spec)\.|\/(?:test|tests|__tests__)\//;
const SYNC_TITLE = /^(?:chore: )?sync\b/i;
const NOTHING_TO_SEE = /^[\s>*_-]*no visible change[\s*_]*:[^\p{L}\p{N}\n]*[\p{L}\p{N}]/imu;
const PICTURE_HOST = String.raw`https:\/\/(?:github\.com\/user-attachments\/assets|raw\.githubusercontent\.com)\/`;
const PICTURE = new RegExp(
	String.raw`!\[[^\]]*\]\(\s*<?${PICTURE_HOST}|<(?:img|video|source)\b[^>]*\bsrc\s*=\s*["']?${PICTURE_HOST}|^[ \t]*${PICTURE_HOST}\S+[ \t]*$`,
	"im",
);

// The text with comments removed and code replaced by a word, so neither can pass for a heading or a picture.
function readable(text) {
	return (text ?? "")
		.replaceAll("\r\n", "\n")
		.replace(/^[ \t]*(`{3,}|~{3,}).*\n(?:[\s\S]*?\n)??[ \t]*\1[`~]*[ \t]*$/gm, "code")
		.replace(/(`+)[^`\n]+\1/g, "code")
		.replace(/<!--[\s\S]*?(?:-->|$)/g, "");
}

const headingKey = (heading) => heading.toLowerCase().replace(/[^\p{L}\p{N}]+/gu, " ").trim();

function sections(text) {
	const parts = text.split(/^##[ \t]+(.+)$/m);
	const found = new Map();
	for (let i = 1; i < parts.length; i += 2) {
		const key = headingKey(parts[i]);
		const earlier = found.get(key)?.content ?? "";
		found.set(key, { heading: parts[i].trim(), content: earlier + parts[i + 1] });
	}
	return found;
}

export function findProblems({ template, body, title, files }) {
	const text = readable(body);
	const written = sections(text);
	const problems = [];
	for (const [key, { heading }] of sections(readable(template))) {
		const section = written.get(key);
		if (!section) {
			problems.push({
				kind: "heading",
				message: `"## ${heading}" is missing. Add that heading to the description and fill it in.`,
			});
		} else if (!/[\p{L}\p{N}]/u.test(section.content)) {
			problems.push({
				kind: "heading",
				message: `"## ${heading}" is empty. Write something under it; template comments do not count.`,
			});
		}
	}
	const screens = files.filter((file) => SCREEN_FILE.test(file) && !TEST_FILE.test(file));
	// A branch sync carries other people's finished screens, already shown in their own pull requests.
	if (screens.length > 0 && !SYNC_TITLE.test(title) && !PICTURE.test(text) && !NOTHING_TO_SEE.test(text)) {
		const more = screens.length > 1 ? ` and ${screens.length - 1} more` : "";
		problems.push({
			kind: "picture",
			message:
				`This changes a screen (${screens[0]}${more}) but shows no picture. Attach one with ` +
				"`gh pr edit <number> --attach ./after.png`, or write a line `No visible change: <why>`.",
		});
	}
	return problems;
}

export function checkPullRequest({ template, pr, files }) {
	if (pr.user?.type === "Bot") return { blocking: [], warnings: [] };
	const problems = findProblems({ template, body: pr.body, title: pr.title, files });
	const blocks = (problem) => isEnforced(pr.created_at) && !(pr.draft && problem.kind === "picture");
	return { blocking: problems.filter(blocks), warnings: problems.filter((problem) => !blocks(problem)) };
}

export const readTemplate = () =>
	readFileSync(new URL("../.github/pull_request_template.md", import.meta.url), "utf8");

// A file name comes from the pull request, so it must not be able to start a workflow command.
const escapeData = (text) => text.replaceAll("%", "%25").replaceAll("\r", "%0D").replaceAll("\n", "%0A");

function main([eventPath, filesPath]) {
	const pr = JSON.parse(readFileSync(eventPath, "utf8")).pull_request;
	const files = readFileSync(filesPath, "utf8").split("\n").filter(Boolean);
	const { blocking, warnings } = checkPullRequest({ template: readTemplate(), pr, files });
	for (const { message } of blocking) console.log(`::error title=PR description::${escapeData(message)}`);
	for (const { message } of warnings) console.log(`::warning title=PR description::${escapeData(message)}`);
	if (blocking.length > 0) {
		console.log("Edit the description on GitHub or with `gh pr edit`. This check then runs again by itself.");
		console.log("The headings are in .github/pull_request_template.md.");
		process.exitCode = 1;
	} else if (warnings.length > 0) {
		console.log("Warnings only: nothing here blocks this pull request now.");
	} else {
		console.log("The description is complete.");
	}
}

if (process.argv[1] && resolve(process.argv[1]) === fileURLToPath(import.meta.url)) main(process.argv.slice(2));
