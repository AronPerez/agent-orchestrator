// What a pull request description needs. CONTRIBUTING.md explains it under "The PR description check".

import { readFileSync } from "node:fs";

const template = readFileSync(new URL("../../.github/pull_request_template.md", import.meta.url), "utf8");
const headings = template.split("\n").filter((line) => line.startsWith("## "));

// Midnight in Chicago. Pull requests opened before this only get warnings. Move the date here.
export const BLOCKS_FROM = new Date("2027-01-03T00:00:00-06:00");

function withoutComments(text) {
	return text.replace(/<!--.*?-->/gs, "");
}

// The template headings that are missing from the description, or have nothing under them.
export function findUnfilledHeadings(description) {
	const lines = withoutComments(description)
		.split("\n")
		.map((line) => line.trim());

	return headings.filter((heading) => {
		if (!lines.includes(heading)) return true;
		const below = lines.slice(lines.indexOf(heading) + 1);
		const firstText = below.find((line) => line !== "");
		return firstText === undefined || firstText.startsWith("## ");
	});
}

export function isScreen(file) {
	const folders = ["frontend/src/renderer/", "packages/mobile/", "packages/product-ui/"];
	const inApp = folders.some((folder) => file.startsWith(folder));
	const isStyledPart = file.endsWith(".tsx") || file.endsWith(".css");
	return inApp && isStyledPart && !file.includes(".test.");
}

export function showsScreens(description) {
	const proofs = ["https://github.com/user-attachments/", "https://raw.githubusercontent.com/", "No visible change: "];
	return proofs.some((proof) => withoutComments(description).includes(proof));
}
