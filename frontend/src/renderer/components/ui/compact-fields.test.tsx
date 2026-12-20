import { render } from "@testing-library/react";
import { expect, it } from "vitest";
import { MutedLabel, TabularInput, CompactSelectTrigger } from "./compact-fields";
import { Label } from "./label";
import { Input } from "./input";
import { Select, SelectTrigger } from "./select";

it("matches the existing field primitives with their compact classes", () => {
	for (const size of ["caption", "xs"] as const) {
		const actual = render(<MutedLabel size={size} htmlFor="field" className="mb-1.5">Field</MutedLabel>);
		const expected = render(<Label htmlFor="field" className={`text-${size} text-muted-foreground mb-1.5`}>Field</Label>);
		expect(actual.container.innerHTML).toBe(expected.container.innerHTML);
	}
	const actual = render(<TabularInput id="field" inputMode="numeric" className="w-full" />);
	const expected = render(<Input id="field" inputMode="numeric" className="tabular-nums w-full" />);
	expect(actual.container.innerHTML).toBe(expected.container.innerHTML);
	const trigger = render(<Select><CompactSelectTrigger className="w-full">Value</CompactSelectTrigger></Select>);
	const original = render(<Select><SelectTrigger size="sm" className="text-control w-full">Value</SelectTrigger></Select>);
	expect(trigger.container.querySelector("button")!.className).toBe(original.container.querySelector("button")!.className);
});
