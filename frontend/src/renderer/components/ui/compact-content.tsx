import * as React from "react";
import { cn } from "@/lib/utils";
import { Badge } from "./badge";
import { DialogDescription, DialogTitle } from "./dialog";
import { Skeleton } from "./skeleton";

export function CompactDialogHeading({ title, description }: { title: React.ReactNode; description: React.ReactNode }) {
	return <div className="flex flex-col gap-1"><DialogTitle className="text-subtitle">{title}</DialogTitle><DialogDescription className="text-xs">{description}</DialogDescription></div>;
}

export function PanelSkeleton({ className, ...props }: React.ComponentProps<typeof Skeleton>) {
	return <Skeleton className={cn("rounded-lg", className)} {...props} />;
}

export function CompactBadge({ className, ...props }: React.ComponentProps<typeof Badge>) {
	return <Badge className={cn("h-4 px-1.5 text-caption", className)} {...props} />;
}
