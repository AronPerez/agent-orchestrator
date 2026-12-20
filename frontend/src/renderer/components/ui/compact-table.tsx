import * as React from "react";
import { cn } from "@/lib/utils";
import { TableCell, TableHead, TableRow } from "./table";

export function StaticTableRow({ className, ...props }: React.ComponentProps<typeof TableRow>) {
	return <TableRow className={cn("hover:bg-transparent", className)} {...props} />;
}

export function CompactTableHead({ className, ...props }: React.ComponentProps<typeof TableHead>) {
	return <TableHead className={cn("h-8 text-caption text-muted-foreground", className)} {...props} />;
}

export function CompactTableCell({ className, numeric, ...props }: React.ComponentProps<typeof TableCell> & { numeric?: boolean }) {
	return <TableCell className={cn("py-1.5", numeric && "tabular-nums", className)} {...props} />;
}
