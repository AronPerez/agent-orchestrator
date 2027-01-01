// What a pull request description needs. CONTRIBUTING.md explains it under "The PR description check".

import { readFileSync } from "node:fs";

const template = readFileSync(new URL("../../.github/pull_request_template.md", import.meta.url), "utf8");

// Midnight in Chicago. Pull requests opened before this only get warnings. Move the date here.
export const BLOCKS_FROM = new Date("2027-01-03T00:00:00-06:00");

// UML types, made of parts and how they relate. A flowchart is not here: its boxes take whole paragraphs.
const DIAGRAM_TYPES = ["sequenceDiagram", "stateDiagram-v2", "classDiagram", "erDiagram"];
const DIAGRAM_LINE_LIMIT = 80;
const TITLE_BLOCK = /^---$.*?^---$/ms;
const NOTE = /^note (over|left|right|for|")/i;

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

function readDiagramLines(diagram) {
	const insideFence = diagram.split("\n").slice(1, -1);
	return insideFence.map((line) => line.trim()).filter((line) => line !== "" && !line.startsWith("%%"));
}

function findDiagramProblems(description) {
	const diagrams = description.match(NOT_COUNTED.diagrams) ?? [];
	const types = diagrams.map((diagram) => readDiagramLines(diagram.replace(TITLE_BLOCK, ""))[0]);
	const lines = diagrams.flatMap(readDiagramLines);
	const problems = [];

	if (types.some((type) => !DIAGRAM_TYPES.includes(type))) {
		problems.push(`Draw each mermaid diagram as one of these: ${DIAGRAM_TYPES.join(", ")}.`);
	}
	if (lines.some((line) => NOTE.test(line))) {
		problems.push("Take the notes out of the diagram and put them in one comment on the pull request.");
	}
	if (lines.some((line) => line.length > DIAGRAM_LINE_LIMIT)) {
		problems.push(`Keep each line of a diagram to ${DIAGRAM_LINE_LIMIT} characters. Explanations go in one comment on the pull request.`);
	}
	return problems;
}

// One sentence for each thing to fix in the description.
export function findProblems(description) {
	const written = readSections(withoutComments(description));
	const problems = findDiagramProblems(description);

	for (const [heading, instructions] of Object.entries(readSections(template))) {
		const text = written[heading] ?? "";
		const limit = Number(instructions.match(/max-chars: (\d+)/)?.[1] ?? Infinity);
		const length = countCharacters(text);

		if (text.trim() === "") problems.push(`Add "${heading}" and write something under it.`);
		if (length > limit) {
			problems.push(`"${heading}" has ${length} characters, max ${limit}. Move the rest into one comment on the pull request.`);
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
