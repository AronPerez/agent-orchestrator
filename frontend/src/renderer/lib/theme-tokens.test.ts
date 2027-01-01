// @vitest-environment node
import { readFileSync } from "node:fs";
import { resolve } from "node:path";
import { compile } from "tailwindcss";
import { describe, expect, it } from "vitest";
import { contrastRatio, overlay, withAlpha } from "./theme-color";
import { THEMES } from "./theme-palettes";
import { buildThemeStylesheet, deriveThemeTokens } from "./theme-tokens";

const tokensCss = readFileSync(resolve(__dirname, "../../styles/tokens.css"), "utf8");
const stylesCss = readFileSync(resolve(__dirname, "../styles.css"), "utf8");

describe("theme tokens", () => {
	it.each([
		["#0078d4", "#ffffff"],
		["#4493f8", "#ffffff"],
		["#cba6f7", "#000000"],
		["#ffdf60", "#000000"],
		["#000000", "#ffffff"],
		["#ffffff", "#000000"],
	])("uses the selected lighter label preference on %s", (fill, label) => {
		for (const mode of ["dark", "light"] as const) {
			const tokens = deriveThemeTokens({ ...THEMES[0][mode], primary: fill, accent: fill }, mode);
			expect(tokens["--primary-foreground"]).toBe(label);
			expect(tokens["--color-brand-logo-foreground"]).toBe(label);
		}
	});

	it("gives each theme its own user bubble, readable in both modes", () => {
		const css = buildThemeStylesheet();
		const bubble = (selector: string) => {
			const block = css.slice(css.indexOf(`${selector} {`));
			return [/--color-chat-user-bubble: (#\w+);/, /--color-chat-user-bubble-foreground: (#\w+);/].map((line) => block.match(line)![1]);
		};
		for (const theme of THEMES.slice(1)) {
			for (const selector of [`:root[data-style-theme="${theme.id}"]`, `:root[data-style-theme="${theme.id}"][data-theme="light"]`]) {
				const [fill, text] = bubble(selector);
				expect(contrastRatio(fill, text), selector).toBeGreaterThanOrEqual(4.5);
			}
		}
		// Dark themes take their accent, but for the two picked as inverted text.
		expect(bubble(':root[data-style-theme="one"]')[0]).toBe(THEMES[3].dark.accent);
		// GitHub dark alone also moves the agent's bubble onto its card colour.
		expect(css.match(/--color-chat-reply-bubble: #/g)).toHaveLength(1);
		expect(css.slice(css.indexOf(':root[data-style-theme="github"] {'))).toContain(`--color-chat-reply-bubble: ${THEMES[2].dark.panel};`);
		expect(bubble(':root[data-style-theme="vercel"]')[1]).toBe(THEMES[1].dark.bg);
		expect(bubble(':root[data-style-theme="catppuccin"][data-theme="light"]')[1]).toBe(THEMES[4].light.text);
	});

	it("only derives tokens that tokens.css defines", () => {
		const unknown = Object.keys(deriveThemeTokens(THEMES[1].dark, "dark")).filter(
			(name) => !tokensCss.includes(`${name}:`),
		);
		expect(unknown).toEqual([]);
	});

	it("emits a dark and a light block for every named theme, never for Orchestrate", () => {
		const css = buildThemeStylesheet();
		for (const theme of THEMES.slice(1)) {
			expect(css).toContain(`:root[data-style-theme="${theme.id}"] {`);
			expect(css).toContain(`:root[data-style-theme="${theme.id}"][data-theme="light"] {`);
		}
		expect(css).not.toContain('"orchestrate"');
	});

	it("keeps the Validating lane off the yellow that In review already uses", () => {
		for (const theme of THEMES.slice(1)) {
			for (const mode of ["dark", "light"] as const) {
				const tokens = deriveThemeTokens(theme[mode], mode);
				const validating = tokens["--color-status-validating"];
				expect(validating, `${theme.id}/${mode}`).not.toBe(theme[mode].yellow);
				expect(validating, `${theme.id}/${mode}`).not.toBe(tokens["--color-status-in-review"]);
				expect(validating, `${theme.id}/${mode}`).not.toBe(tokens["--color-status-working"]);
				expect(validating, `${theme.id}/${mode}`).not.toBe(tokens["--color-status-ready"]);
			}
		}
	});

	// Add project, Clone repository and their pickers paint fields with the
	// import-card surface on the import-modal surface. Dark lifts the field
	// above the dialog; light must not paint both the same white, or the
	// fields (folder, owner, repository URL) have no visible edge.
	it("keeps light-theme import fields off the dialog surface", () => {
		const block = tokensCss.match(/:root\[data-theme="light"\]\s*\{([\s\S]*?)\n\}/)?.[1] ?? "";
		const declared = new Map([...block.matchAll(/(--[\w-]+):\s*([^;]+);/g)].map(([, name, value]) => [name, value.trim()]));
		const resolve = (value: string, seen = new Set<string>()): string => {
			const reference = value.match(/^var\((--[\w-]+)\)$/)?.[1];
			if (!reference || seen.has(reference) || !declared.has(reference)) return value;
			return resolve(declared.get(reference)!, new Set(seen).add(reference));
		};
		const field = resolve("var(--color-bg-import-card)");
		const dialog = resolve("var(--color-bg-import-modal)");
		expect(field).not.toBe("var(--color-bg-import-card)");
		expect(field).not.toBe(dialog);
	});

	it("keeps merged readable as text on every surface that carries it, and leaves passing purples alone", () => {
		for (const theme of THEMES) {
			for (const mode of ["dark", "light"] as const) {
				const p = theme[mode];
				const tokens = deriveThemeTokens(p, mode);
				const merged = tokens["--color-status-merged"];
				const [row, panel] = mode === "dark" ? [p.bg, p.sidebar] : [p.sidebar, p.bg];
				const worst = (color: string) => Math.min(...[
					p.panel, p.element, tokens["--popover"], row,
					overlay(withAlpha(p.text, mode === "dark" ? 0.11 : 0.07), row),
					overlay(withAlpha(color, 0.15), panel),
				].map((surface) => contrastRatio(color, surface)));
				expect(worst(merged), `${theme.id}/${mode}`).toBeGreaterThanOrEqual(4.5);
				if (worst(p.purple) >= 4.5) expect(merged, `${theme.id}/${mode}`).toBe(p.purple);
			}
		}
		// Orchestrate's own values are written out in tokens.css.
		expect([...tokensCss.matchAll(/--color-status-merged: (#\w+);/g)].map((match) => match[1])).toEqual(
			(["dark", "light"] as const).map((mode) => deriveThemeTokens(THEMES[0][mode], mode)["--color-status-merged"]),
		);
	});

	it("gives amber words their own readable shade in Orchestrate's light mode, and today's amber everywhere else", async () => {
		// The variable the class reads, compiled from the app's own @theme block.
		const theme = stylesCss.match(/@theme inline \{[\s\S]*?\n\}/)![0];
		const utility = (await compile(`${theme}\n@tailwind utilities;`)).build(["text-status-in-review-text"]);
		const variable = utility.match(/color: var\((--[\w-]+)\)/)?.[1] ?? "no such class";
		const values = [...tokensCss.matchAll(new RegExp(`${variable}: ([^;]+);`, "g"))].map((match) => match[1]);
		const [dark, light] = values;
		expect(values).toHaveLength(2);
		expect(dark).toBe("var(--color-status-in-review)");

		const p = THEMES[0].light;
		const amber = tokensCss.match(/data-theme="light"\] \{[\s\S]*?--color-status-in-review: (#\w+);/)![1];
		const pressed = (surface: string) => overlay(withAlpha(p.text, 0.07), surface);
		const surfaces = {
			page: p.bg, card: p.panel, raised: p.element, sidebar: p.sidebar,
			hovered: overlay(withAlpha(p.text, 0.04), p.sidebar), pressed: pressed(p.sidebar),
			pickedAndHovered: overlay(withAlpha(p.text, 0.04), pressed(p.bg)),
			tintOnPage: overlay(withAlpha(amber, 0.1), p.bg), tintOnCard: overlay(withAlpha(amber, 0.1), p.panel),
		};
		for (const [name, surface] of Object.entries(surfaces)) {
			expect(contrastRatio(light, surface), name).toBeGreaterThanOrEqual(4.5);
		}

		for (const named of THEMES.slice(1)) {
			for (const mode of ["dark", "light"] as const) {
				const tokens = deriveThemeTokens(named[mode], mode);
				expect(tokens[variable], `${named.id}/${mode}`).toBe(tokens["--color-status-in-review"]);
			}
		}
		// The setup preview is drawn in one colour, so its words must not turn amber.
		expect(stylesCss.match(/\.onboarding-preview-stage \{\n\t--schematic-[\s\S]*?\n\}/)![0]).toContain(`${variable}: var(--schematic-text);`);
	});

	it("gives caution words a shade that reads better than the amber in every light theme, and today's amber in dark", async () => {
		const theme = stylesCss.match(/@theme inline \{[\s\S]*?\n\}/)![0];
		const utility = (await compile(`${theme}\n@tailwind utilities;`)).build(["text-caution-text"]);
		expect(utility).toContain("color: var(--caution-text)");
		const valuesOf = (name: string) => [...tokensCss.matchAll(new RegExp(`\\t${name}: ([^;]+);`, "g"))].map((match) => match[1]!);
		const [dark, words] = valuesOf("--caution-text");
		const [, amber] = valuesOf("--caution");
		expect(dark).toBe("var(--caution)");
		const selected = stylesCss.match(/\[data-slot="command"\] \[role="option"\]\[aria-selected="true"\] \{\s*background-color: color-mix\(in oklab, var\(--foreground\) (\d+)%/);
		expect(selected).not.toBeNull();
		const searchSelectedStrength = Number(selected![1]) / 100;

		for (const { id, light: p } of THEMES) {
			expect(deriveThemeTokens(p, "light"), id).not.toHaveProperty("--caution-text");
			const over = (strength: number, surface: string) => overlay(withAlpha(p.text, strength), surface);
			const surfaces = {
				page: p.bg, card: p.panel, raised: p.element, sidebar: p.sidebar,
				hovered: over(0.04, p.bg), hoveredInSidebar: over(0.04, p.sidebar),
				searchSelected: over(searchSelectedStrength, p.element),
				pressed: over(0.07, p.sidebar), picked: over(0.07, p.bg), pickedAndHovered: over(0.04, over(0.07, p.bg)),
				tint: overlay(withAlpha(amber!, 0.1), p.bg),
			};
			for (const [name, surface] of Object.entries(surfaces)) {
				const contrast = contrastRatio(words!, surface);
				expect(contrast, `${id}/${name}`).toBeGreaterThan(contrastRatio(amber!, surface));
				if (id === THEMES[0].id) expect(contrast, name).toBeGreaterThanOrEqual(4.5);
			}
		}
	});

	it("resolves every derived value to a concrete hex color for xterm", () => {
		for (const theme of THEMES) {
			for (const mode of ["dark", "light"] as const) {
				for (const value of Object.values(deriveThemeTokens(theme[mode], mode))) {
					expect(value).toMatch(/^#[0-9a-f]{6}([0-9a-f]{2})?$/);
				}
			}
		}
	});
});
