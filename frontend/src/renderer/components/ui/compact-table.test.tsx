import { render } from "@testing-library/react";
import { expect, it } from "vitest";
import { CompactTableCell, CompactTableHead, StaticTableRow } from "./compact-table";
import { TableCell, TableHead, TableRow } from "./table";

it("matches read-only rows and compact cells", () => {
	for (const numeric of [false, true]) {
		const actual = render(<table><tbody><StaticTableRow><CompactTableHead className="text-right">Head</CompactTableHead><CompactTableCell numeric={numeric} className="text-right">Cell</CompactTableCell></StaticTableRow></tbody></table>);
		const expected = render(<table><tbody><TableRow className="hover:bg-transparent"><TableHead className="h-8 text-caption text-muted-foreground text-right">Head</TableHead><TableCell className={`py-1.5 ${numeric ? "tabular-nums" : ""} text-right`}>Cell</TableCell></TableRow></tbody></table>);
		expect(actual.container.innerHTML).toBe(expected.container.innerHTML);
	}
});
