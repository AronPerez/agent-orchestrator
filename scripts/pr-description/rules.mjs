// What a pull request description needs. CONTRIBUTING.md explains it under "The PR description check".

import { readFileSync } from "node:fs";

const template = readFileSync(new URL("../../.github/pull_request_template.md", import.meta.url), "utf8");

// Midnight in Chicago. Pull requests opened before this only get warnings. Move the date here.
export const BLOCKS_FROM = new Date("2027-01-03T00:00:00-06:00");

// What the character limits leave out, removed in this order.
const NOT_COUNTED = {
	diagrams: /^```mermaid.*?^```/gms,
	pictures: /!\[.*?\]\(.*?\)/g,
	attachedVideos: /^https:\/\/github\.com\/user-attachments\/\S+/gm,
	closingLine: /^.*Generated with \[Claude Code\].*$/gm,
	linkAddresses: /(?<=\])\(.*?\)/g,
	htmlTags: /<[^>]+>/g,
	tableRules: /^\|[ :|-]*$/gm,
	marks: /[*`|[\]]/g,
};

function withoutComments(text) {
	return text.replace(/<!--.*?-->/gs, "");
}

function countCharacters(text) {
	for (const pattern of Object.values(NOT_COUNTED)) text = text.replace(pattern, "");
	return text.trim().replace(/\s+/g, " ").length;
}

// { "## Ticket": "the text under it", ... }
function readSections(text) {
	const sections = {};
	let heading;
	for (const line of text.split("\n")) {
		if (line.startsWith("## ")) {
			heading = line.trim();
			sections[heading] = "";
		} else if (heading) {
			sections[heading] += `${line}\n`;
		}
	}
	return sections;
}

// One sentence for each template heading that is missing, empty or over its limit.
export function findProblems(description) {
	const written = readSections(withoutComments(description));
	const problems = [];

	for (const [heading, instructions] of Object.entries(readSections(template))) {
		const text = written[heading] ?? "";
		const limit = Number(instructions.match(/max-chars: (\d+)/)?.[1] ?? Infinity);
		const length = countCharacters(text);

		if (text.trim() === "") problems.push(`Add "${heading}" and write something under it.`);
		if (length > limit) {
			problems.push(`"${heading}" has ${length} characters, max ${limit}. Move the rest into a mermaid diagram, which is not counted.`);
		}
	}
	return problems;
}

export function isScreen(file) {
	const folders = ["frontend/src/renderer/", "packages/mobile/", "packages/product-ui/"];
	const inApp = folders.some((folder) => file.startsWith(folder));
	const isStyledPart = file.endsWith(".tsx") || file.endsWith(".css");
	const isTest = [".test.", "/test/", "/tests/", "/__tests__/"].some((part) => file.includes(part));
	return inApp && isStyledPart && !isTest;
}

export function showsScreens(description) {
	const proofs = ["https://github.com/user-attachments/", "https://raw.githubusercontent.com/", "No visible change: "];
	return proofs.some((proof) => withoutComments(description).includes(proof));
}
