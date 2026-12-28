import { ChevronRightIcon } from "@/components/app-icons";
import * as React from "react";
import { useTranslation } from "react-i18next";

import { cn } from "@/lib/utils";

/** `sm` is for a long path inside a panel: caption-sized, and it wraps. */
function Breadcrumb({ size = "default", className, ...props }: React.ComponentProps<"nav"> & { size?: "default" | "sm" }) {
	const { t } = useTranslation();
	return (
		<nav
			aria-label={t("common.breadcrumb")}
			data-slot="breadcrumb"
			data-size={size}
			className={cn("group/breadcrumb", size === "sm" && "text-xs", className)}
			{...props}
		/>
	);
}

function BreadcrumbList({ className, ...props }: React.ComponentProps<"ol">) {
	return <ol data-slot="breadcrumb-list" className={cn("flex min-w-0 items-baseline gap-2 group-data-[size=sm]/breadcrumb:flex-wrap group-data-[size=sm]/breadcrumb:items-center group-data-[size=sm]/breadcrumb:gap-x-1 group-data-[size=sm]/breadcrumb:gap-y-0.5", className)} {...props} />;
}

function BreadcrumbItem({ className, ...props }: React.ComponentProps<"li">) {
	return <li data-slot="breadcrumb-item" className={cn("inline-flex min-w-0 max-w-full items-baseline", className)} {...props} />;
}

function BreadcrumbPage({ className, ...props }: React.ComponentProps<"span">) {
	return (
		<span
			aria-current="page"
			data-slot="breadcrumb-page"
			className={cn("truncate font-bold text-foreground group-data-[size=sm]/breadcrumb:font-medium", className)}
			{...props}
		/>
	);
}

function BreadcrumbSeparator({ children, className, ...props }: React.ComponentProps<"li">) {
	return (
		<li
			aria-hidden="true"
			data-slot="breadcrumb-separator"
			className={cn("inline-flex shrink-0 items-center text-passive [&>svg]:size-icon-sm", className)}
			{...props}
		>
			{children ?? <ChevronRightIcon />}
		</li>
	);
}

export { Breadcrumb, BreadcrumbItem, BreadcrumbList, BreadcrumbPage, BreadcrumbSeparator };
