import { useState, type ComponentType, type ReactNode } from "react";
import { useNavigate, useRouterState } from "@tanstack/react-router";
import { useTranslation } from "react-i18next";
import { AlertCircle, ArrowDown, ArrowUp, ChevronDown, ChevronRight, FolderTree, GripVertical, Layers, ListChecks, Search, SlidersHorizontal } from "@/components/app-icons";
import { effectiveShortcutBindings, shortcutBindingKeys } from "../../shared/shortcuts";
import { useDecisionBoard } from "../hooks/useDecisionInbox";
import { formatDecisionCount } from "../lib/decisions-route";
import { isMacPlatform } from "../lib/platform";
import { cn } from "../lib/utils";
import { useKeybindingsStore } from "../stores/keybindings-store";
import { useUiStore } from "../stores/ui-store";
import { Button } from "./ui/button";
import { Checkbox } from "./ui/checkbox";
import { Popover, PopoverContent, PopoverTrigger } from "./ui/popover";
import { SidebarMenuItem, useSidebar } from "./ui/sidebar";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";

const storageKey = "ao.sidebar.shortcuts";
const shortcutIds = ["search", "automations", "decisions", "artifacts", "fleet", "backlog"] as const;
type ShortcutId = typeof shortcutIds[number];
type Shortcut = {
	active?: boolean;
	ariaLabel?: string;
	icon: ReactNode;
	label: string;
	onClick: () => void;
	trailing?: ReactNode;
	trailingTone?: "needs-you" | "shortcut";
};
type Preferences = { order: ShortcutId[]; hidden: ShortcutId[] };
const defaults: Preferences = { order: [...shortcutIds], hidden: [] };

function readPreferences(): Preferences {
	try {
		const saved = JSON.parse(localStorage.getItem(storageKey) ?? "null");
		if (!Array.isArray(saved?.order) || !Array.isArray(saved?.hidden)) return defaults;
		const order = new Set<ShortcutId>();
		for (const id of saved.order) {
			if (shortcutIds.includes(id)) order.add(id);
		}
		for (const id of shortcutIds) order.add(id);
		return { order: [...order], hidden: shortcutIds.filter((id) => saved.hidden.includes(id)) };
	} catch {
		return defaults;
	}
}

function ShortcutEditor({ items, preferences, onChange }: {
	items: Record<ShortcutId, Shortcut>;
	preferences: Preferences;
	onChange: (next: Preferences) => boolean;
}) {
	const { t } = useTranslation();
	const { order, hidden } = preferences;
	const [open, setOpen] = useState(false);
	const [failed, setFailed] = useState(false);
	const [dragged, setDragged] = useState<ShortcutId>();
	const [target, setTarget] = useState<ShortcutId>();
	const save = (next: Preferences) => setFailed(!onChange(next));
	const move = (id: ShortcutId, index: number, button?: HTMLButtonElement) => {
		const next = order.filter((entry) => entry !== id);
		next.splice(index, 0, id);
		save({ order: next, hidden });
		if (button?.matches(":focus-visible")) {
			requestAnimationFrame(() => {
				if (button.disabled) button.closest("li")?.querySelector<HTMLElement>('[role="checkbox"]')?.focus();
				else button.focus();
			});
		}
	};
	const endDrag = () => {
		setDragged(undefined);
		setTarget(undefined);
	};
	const title = t("shell.shortcuts.edit");
	return (
		<Popover open={open} onOpenChange={(next) => {
			if (!next) endDrag();
			setOpen(next);
		}}>
			<Tooltip>
				<TooltipTrigger asChild>
					<PopoverTrigger asChild>
						<Button type="button" variant="quiet" size="icon-sm" aria-label={title}>
							<SlidersHorizontal aria-hidden="true" className="size-icon-sm" />
						</Button>
					</PopoverTrigger>
				</TooltipTrigger>
				<TooltipContent>{title}</TooltipContent>
			</Tooltip>
			<PopoverContent side="right" align="start" collisionPadding={8} aria-label={title} className="w-80 max-h-(--radix-popover-content-available-height) overflow-y-auto">
				<div className="p-2">
					<div className="flex items-center justify-between gap-2 px-2 pt-1">
						<h2 className="text-sm font-medium">{title}</h2>
						<span className="text-caption text-muted-foreground">{t("shell.shortcuts.visible", { visible: order.length - hidden.length, total: order.length })}</span>
					</div>
					<p className="px-2 py-2 text-xs text-muted-foreground">{t("shell.shortcuts.hint")}</p>
					<ol>
						{order.map((id, index) => {
							const { label, icon } = items[id];
							return (
								<li
									key={id}
									className={cn("flex cursor-grab items-center gap-1 rounded-md py-1 active:cursor-grabbing", target === id ? "bg-interactive-active" : "hover:bg-interactive-hover")}
									draggable
									onDragStart={(event) => {
										event.dataTransfer.effectAllowed = "move";
										event.dataTransfer.setData("text/plain", label);
										setDragged(id);
									}}
									onDragEnd={endDrag}
									onDragOver={(event) => {
										if (!dragged) return;
										event.preventDefault();
										setTarget(id);
									}}
									onDrop={(event) => {
										if (!dragged) return;
										event.preventDefault();
										event.stopPropagation();
										if (dragged !== id) move(dragged, index);
										endDrag();
									}}
								>
									<span aria-hidden="true" className="p-1 text-muted-foreground">
										<GripVertical className="size-icon-sm" />
									</span>
									<label className="flex min-w-0 flex-1 items-center gap-2 self-stretch rounded-sm text-sm has-focus-visible:bg-interactive-active [&_svg]:size-icon-sm">
										<Checkbox
											checked={!hidden.includes(id)}
											onCheckedChange={(checked) => save({ order, hidden: checked ? hidden.filter((item) => item !== id) : [...hidden, id] })}
										/>
										{icon}
										<span className="truncate">{label}</span>
									</label>
									<Button type="button" size="icon-sm" variant="quiet" disabled={index === 0} aria-label={t("shell.shortcuts.up", { label })} onClick={(event) => move(id, index - 1, event.currentTarget)}>
										<ArrowUp aria-hidden="true" className="size-icon-sm" />
									</Button>
									<Button type="button" size="icon-sm" variant="quiet" disabled={index === order.length - 1} aria-label={t("shell.shortcuts.down", { label })} onClick={(event) => move(id, index + 1, event.currentTarget)}>
										<ArrowDown aria-hidden="true" className="size-icon-sm" />
									</Button>
								</li>
							);
						})}
					</ol>
					{failed && (
						<p role="alert" className="flex items-center gap-2 p-2 text-xs text-foreground">
							<AlertCircle aria-hidden="true" className="size-icon-sm shrink-0 text-destructive" />
							{t("shell.shortcuts.failed")}
						</p>
					)}
					<div className="mt-2 flex items-center justify-between gap-2 border-t border-border pt-2">
						<Button type="button" variant="quiet" size="sm" onClick={() => save(defaults)}>{t("shell.shortcuts.restore")}</Button>
						<Button type="button" variant="primary" size="sm" onClick={() => setOpen(false)}>{t("shell.shortcuts.done")}</Button>
					</div>
				</div>
			</PopoverContent>
		</Popover>
	);
}

export function SidebarForkNav({ Row, automations, artifacts }: {
	Row: ComponentType<Shortcut & { tooltip?: string; expanded?: boolean }>;
	automations: Shortcut;
	artifacts: Shortcut;
}) {
	const { t } = useTranslation();
	const navigate = useNavigate();
	const pathname = useRouterState({ select: (state) => state.location.pathname });
	const { state } = useSidebar();
	const collapsed = state === "collapsed";
	const [preferences, setPreferences] = useState(readPreferences);
	const [moreOpen, setMoreOpen] = useState(false);
	const overrides = useKeybindingsStore((store) => store.overrides);
	const isMac = isMacPlatform();
	const binding = effectiveShortcutBindings("command-palette", isMac, overrides)[0];
	const setCommandPaletteOpen = useUiStore((s) => s.setCommandPaletteOpen);
	const board = useDecisionBoard();
	const waiting = board.isError ? undefined : board.data?.needsYouCount;
	const badge = typeof waiting === "number" ? formatDecisionCount(waiting) : undefined;
	const items: Record<ShortcutId, Shortcut> = {
		search: {
			label: t("shell.search"),
			icon: <Search aria-hidden="true" />,
			onClick: () => queueMicrotask(() => setCommandPaletteOpen(true)),
			trailing: binding ? shortcutBindingKeys(binding, isMac).join(isMac ? " " : "+") : t("shortcut.unassigned"),
			trailingTone: "shortcut",
		},
		automations,
		decisions: {
			active: pathname === "/decisions",
			ariaLabel: badge ? t("decisions.navNeedsYou", { count: waiting }) : undefined,
			icon: collapsed && badge ? (
				<span className="relative inline-flex">
					<ListChecks aria-hidden="true" />
					<span aria-hidden="true" className="absolute -right-1 -top-1 flex h-3.5 min-w-3.5 items-center justify-center rounded-full bg-status-needs-you px-0.5 font-sans text-glyph font-semibold leading-none text-on-foreground">{badge}</span>
				</span>
			) : <ListChecks aria-hidden="true" />,
			label: t("decisions.title"),
			onClick: () => void navigate({ to: "/decisions", search: waiting === undefined ? { view: "auto" } : waiting > 0 ? { view: "needs" } : {} }),
			trailing: badge,
			trailingTone: "needs-you",
		},
		artifacts,
		fleet: {
			active: pathname === "/fleet",
			ariaLabel: t("fleet.title"),
			icon: <FolderTree aria-hidden="true" />,
			label: t("fleet.tab"),
			onClick: () => void navigate({ to: "/fleet" }),
		},
		backlog: {
			active: pathname === "/backlog",
			icon: <Layers aria-hidden="true" />,
			label: t("backlog.tab"),
			onClick: () => void navigate({ to: "/backlog" }),
		},
	};
	const update = (next: Preferences) => {
		try {
			localStorage.setItem(storageKey, JSON.stringify(next));
		} catch {
			return false;
		}
		setPreferences(next);
		setMoreOpen(false);
		return true;
	};
	const { order, hidden } = preferences;
	const visible = order.filter((id) => !hidden.includes(id));
	const overflow = collapsed ? [] : order.filter((id) => hidden.includes(id));
	const showPending = !moreOpen && hidden.includes("decisions") && badge;
	const more = t("shell.shortcuts.more");
	const editor = !collapsed && <ShortcutEditor items={items} preferences={preferences} onChange={update} />;
	const links: (ShortcutId | "more")[] = [...visible];
	if (overflow.length) links.push("more");
	if (moreOpen) links.push(...overflow);
	return links.map((id, index) => (
		<SidebarMenuItem key={index === 0 ? "first" : id} className={cn("flex items-center", id === "more" && "@container", index > visible.length && "ml-4")}>
			{id === "more" ? (
				<Row
					active={!moreOpen && overflow.some((id) => items[id].active)}
					expanded={moreOpen}
					label={more}
					icon={moreOpen ? <ChevronDown aria-hidden="true" /> : <ChevronRight aria-hidden="true" />}
					onClick={() => setMoreOpen(!moreOpen)}
					trailing={showPending && (
						<span className="inline-flex items-center gap-1" title={items.decisions.ariaLabel}>
							<ListChecks aria-hidden="true" className="size-icon-xs @3xs:hidden" />
							<span className="hidden @3xs:inline">{items.decisions.label}</span>
							{badge}
						</span>
					)}
					trailingTone="needs-you"
					ariaLabel={showPending ? `${more}, ${items.decisions.ariaLabel}` : more}
				/>
			) : (
				<Row {...items[id]} tooltip={items[id].label} />
			)}
			{index === 0 && editor}
		</SidebarMenuItem>
	));
}
