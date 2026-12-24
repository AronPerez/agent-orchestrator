import * as TabsPrimitive from "@radix-ui/react-tabs";
import { createContext, useContext } from "react";
import { cn } from "../../lib/utils";

export const Tabs = TabsPrimitive.Root;

/**
 * `pill` is the rounded default. `segmented` is a square switch with control
 * corners, like the top bar's buttons, 28px tall: a 2px track whose segments take its
 * radius less that padding, the selected one a flat secondary fill.
 */
type TabsVariant = "pill" | "segmented" | "underline";

const TabsVariantContext = createContext<TabsVariant>("pill");

export function TabsList({ className, variant = "pill", ...props }: React.ComponentPropsWithoutRef<typeof TabsPrimitive.List> & { variant?: TabsVariant }) {
	return (
		<TabsVariantContext.Provider value={variant}>
			<TabsPrimitive.List
				className={cn(
					variant === "segmented"
						? "inline-flex h-7 w-fit items-center gap-0.5 rounded-(--radius-control) bg-interactive-active p-0.5 text-muted-foreground"
						: "inline-flex h-9 w-fit items-center justify-center gap-1 rounded-full bg-muted p-1 text-muted-foreground",
					variant === "underline" && "shrink-0 h-auto w-full justify-start gap-5 rounded-none border-b border-border bg-transparent p-0",
					className,
				)}
				{...props}
			/>
		</TabsVariantContext.Provider>
	);
}

export function TabsTrigger({ className, ...props }: React.ComponentPropsWithoutRef<typeof TabsPrimitive.Trigger>) {
	const variant = useContext(TabsVariantContext);
	return (
		<TabsPrimitive.Trigger
			className={cn(
				variant === "segmented"
					? "inline-flex h-6 items-center justify-center gap-1.5 whitespace-nowrap rounded-[calc(var(--radius-control)-2px)] px-2.5 text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-ring disabled:pointer-events-none disabled:opacity-50 data-[state=active]:bg-secondary data-[state=active]:text-foreground"
					: "inline-flex h-[calc(100%-1px)] flex-1 items-center justify-center gap-2 whitespace-nowrap rounded-full border border-transparent px-3 py-1 text-sm font-medium text-muted-foreground hover:text-foreground focus-visible:outline-none disabled:pointer-events-none disabled:opacity-50 data-[state=active]:bg-background data-[state=active]:text-foreground dark:text-muted-foreground dark:hover:text-foreground dark:data-[state=active]:border-input dark:data-[state=active]:bg-input/30 dark:data-[state=active]:text-foreground",
				variant === "underline" && "-mb-px h-9 flex-none rounded-none border-0 border-b-2 border-transparent bg-transparent px-0.5 shadow-none data-[state=active]:border-foreground data-[state=active]:bg-transparent dark:data-[state=active]:border-foreground dark:data-[state=active]:bg-transparent",
				className,
			)}
			{...props}
		/>
	);
}

export function TabsContent({ className, variant = "default", ...props }: React.ComponentPropsWithoutRef<typeof TabsPrimitive.Content> & { variant?: "default" | "scroll" }) {
	return <TabsPrimitive.Content className={cn("flex-1 text-sm outline-none", variant === "scroll" && "settings-thin-scrollbar min-h-0 min-w-0 flex-1 overflow-x-hidden overflow-y-auto overscroll-contain pt-4", className)} {...props} />;
}
