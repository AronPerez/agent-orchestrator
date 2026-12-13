// @vitest-environment node
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import { fileIconColor } from "./ChatFileIcon";

// The Files tree colours its icons inside a shadow root, so chat keeps its own
// copy of that palette. Read the installed package's stylesheet so a version
// bump that adds or recolours an icon fails here instead of drifting.
const treeStyles = readFileSync(new URL("../../../../node_modules/@pierre/trees/dist/style.js", import.meta.url), "utf8").replaceAll("\\n", "\n");
const palette = Object.fromEntries([...treeStyles.matchAll(/--trees-icon-([a-z]+):\s*(light-dark\([^;]+\));/g)].map((match) => [match[1], match[2]]));
const tokenColors = [...treeStyles.matchAll(/--trees-file-icon-color-([a-z0-9-]+):\s*var\(--trees-file-icon-color,\s*var\(--trees-icon-([a-z]+)\)\)/g)].map((match) => [match[1], match[2]] as const);

describe("fileIconColor", () => {
	it("reads the tree's colours", () => {
		expect(Object.keys(palette).length).toBeGreaterThan(10);
		expect(tokenColors.length).toBeGreaterThan(40);
	});

	it.each(tokenColors)("gives %s the tree's %s", (token, color) => {
		expect(fileIconColor(token)).toBe(palette[color]);
	});
});
