import * as React from "react";
import { cn } from "@/lib/utils";
import { Label } from "./label";
import { Input } from "./input";
import { SelectTrigger } from "./select";

export function MutedLabel({ size, weight = "medium", className, ...props }: React.ComponentProps<typeof Label> & { size: "caption" | "xs"; weight?: "normal" | "medium" }) {
	return <Label className={cn(size === "caption" ? "text-caption text-muted-foreground" : "text-xs text-muted-foreground", weight === "normal" && "font-normal", className)} {...props} />;
}

export function CodeInput({ className, ...props }: React.ComponentProps<typeof Input>) {
	return <Input className={cn("font-mono", className)} {...props} />;
}

export function TabularInput({ className, ...props }: React.ComponentProps<typeof Input>) {
	return <Input className={cn("tabular-nums", className)} {...props} />;
}

export function CompactSelectTrigger({ className, ...props }: Omit<React.ComponentProps<typeof SelectTrigger>, "size">) {
	return <SelectTrigger size="sm" className={cn("text-control", className)} {...props} />;
}
