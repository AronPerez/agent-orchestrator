import { render } from "@testing-library/react";
import { expect, it } from "vitest";
import { CompactBadge, CompactDialogHeading, PanelSkeleton } from "./compact-content";
import { Badge } from "./badge";
import { Dialog, DialogDescription, DialogTitle } from "./dialog";
import { Skeleton } from "./skeleton";

it("matches the existing content primitives with compact classes", () => {
	const actual = render(<PanelSkeleton className="h-9 w-full" aria-busy />);
	const expected = render(<Skeleton className="rounded-lg h-9 w-full" aria-busy />);
	expect(actual.container.innerHTML).toBe(expected.container.innerHTML);
	const badge = render(<CompactBadge variant="outline" className="min-w-0">Host</CompactBadge>);
	const original = render(<Badge variant="outline" className="h-4 px-1.5 text-caption min-w-0">Host</Badge>);
	expect(badge.container.innerHTML).toBe(original.container.innerHTML);
	const heading = render(<Dialog><CompactDialogHeading title="Title" description="Description" /></Dialog>);
	const expectedHeading = render(<Dialog><div className="flex flex-col gap-1"><DialogTitle className="text-subtitle">Title</DialogTitle><DialogDescription className="text-xs">Description</DialogDescription></div></Dialog>);
	expect(heading.container.firstChild?.textContent).toBe(expectedHeading.container.firstChild?.textContent);
	expect(heading.container.querySelector("h2")!.className).toBe(expectedHeading.container.querySelector("h2")!.className);
	expect(heading.container.querySelector("p")!.className).toBe(expectedHeading.container.querySelector("p")!.className);
});
