import * as React from "react";
import { cn } from "@/lib/utils";
import { HoverCardContent } from "./hover-card";

export function PreviewHoverCardContent({ className, onClick, ...props }: React.ComponentProps<typeof HoverCardContent>) {
	return <HoverCardContent className={cn("p-2", onClick && "transition-colors hover:bg-accent", className)} onClick={onClick} {...props} />;
}
