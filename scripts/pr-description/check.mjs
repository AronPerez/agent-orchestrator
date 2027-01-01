// Run by .github/workflows/pr-description.yml: node check.mjs <event.json> <changed-files.txt>

import { readFileSync } from "node:fs";

import { BLOCKS_FROM, findUnfilledHeadings, isScreen, showsScreens } from "./rules.mjs";

const [eventPath, changedFilesPath] = process.argv.slice(2);
const pr = JSON.parse(readFileSync(eventPath, "utf8")).pull_request;
const changedFiles = readFileSync(changedFilesPath, "utf8").split("\n");

const description = pr.body ?? "";
const canFail = new Date(pr.created_at) >= BLOCKS_FROM;

function report(message, fails) {
	console.log(`::${fails ? "error" : "warning"} title=PR description::${message}`);
	if (fails) process.exitCode = 1;
}

for (const heading of findUnfilledHeadings(description)) {
	report(`Add "${heading}" to the description and write something under it.`, canFail);
}

// A branch sync carries screens that their own pull requests already showed.
const isSync = pr.title.startsWith("chore: sync");
const screen = changedFiles.find(isScreen);
if (screen && !isSync && !showsScreens(description)) {
	const fix = "Attach a picture with `gh pr edit <number> --attach ./after.png`, or write a line `No visible change: <why>`.";
	report(`This changes a screen (${screen}). ${fix}`, canFail && !pr.draft);
}

console.log("Checked. Edit the description and this runs again by itself.");
