import { createContext, useContext, useLayoutEffect, useRef, type ReactNode } from "react";
import type { TFunction } from "i18next";
import { useTranslation } from "react-i18next";
import { FolderPlus, LayoutGrid, LoaderCircle, Monitor, MoreVertical, Plus, RotateCw, Settings2, Trash2, WifiOff } from "@/components/app-icons";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import type { WorkspaceSummary } from "../types/workspace";
import { useUiStore } from "../stores/ui-store";
import { hostConnectionState, hostStatusText, isHostPending } from "../lib/remote-host-offline";
import { MenuEntries, type MenuEntry } from "./menu-model";
import { keepFocusWhileNamingFolder } from "./SidebarProjectFolders";
import { Button } from "./ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "./ui/dropdown-menu";

export const QuietMachineContext = createContext<{ host: RemoteHost; retry: () => void; remove: () => void; retrying: boolean } | null>(null);

export function quietHostStatus(host: RemoteHost, retrying: boolean, t: TFunction): string {
	return retrying ? t("remote.connectingUnnamed") : hostStatusText(hostConnectionState(host, true), "", t);
}

export function useQuietMachineDescription(label?: string) {
	const { t } = useTranslation();
	const machine = useContext(QuietMachineContext);
	const name = label ?? machine?.host.label ?? t("remote.thisComputer");
	const status = machine ? quietHostStatus(machine.host, machine.retrying, t) : "";
	return status ? `${name} · ${status}` : name;
}

export function QuietMachineCaption({ label, host }: { label?: string; host?: RemoteHost }) {
	const { t } = useTranslation();
	const machine = useContext(QuietMachineContext);
	const currentHost = host ?? machine?.host;
	const name = label ?? currentHost?.label ?? t("remote.thisComputer");
	const pending = currentHost !== undefined && (machine?.retrying === true || isHostPending(hostConnectionState(currentHost, true)));
	const status = currentHost ? quietHostStatus(currentHost, machine?.retrying === true, t) || undefined : undefined;
	const captionRef = useRef<HTMLSpanElement>(null);
	useLayoutEffect(() => {
		const caption = captionRef.current;
		const row = caption?.closest<HTMLElement>("[data-quiet-row]");
		const machineName = caption?.querySelector<HTMLElement>("[data-quiet-machine-name]");
		if (!caption || !row || !machineName) return;
		const controls = row.querySelector<HTMLElement>('[data-project-actions], [data-quiet-controls], [data-telemetry-id="sidebar.hidden_project_show"]');
		const statusText = caption.querySelector<HTMLElement>("[data-quiet-status-label]");
		const statusIcon = caption.querySelector<HTMLElement>("[data-quiet-status-icon]");
		const measure = () => {
			if (!caption.clientWidth) return;
			const style = getComputedStyle(caption);
			const minimum = Number.parseFloat(style.getPropertyValue("--size-sidebar-project-actions"));
			const width = `${controls?.getBoundingClientRect().width || minimum}px`;
			if (caption.style.getPropertyValue("--quiet-actions-width") !== width) caption.style.setProperty("--quiet-actions-width", width);
			if (!statusText || !statusIcon) return;
			const range = caption.ownerDocument.createRange();
			range.selectNodeContents(machineName);
			const nameWidth = typeof range.getBoundingClientRect === "function" ? range.getBoundingClientRect().width : machineName.scrollWidth;
			const gap = Number.parseFloat(style.columnGap) || 0;
			const statusGap = Number.parseFloat(getComputedStyle(statusText.parentElement!).columnGap) || 0;
			const needed = Math.min(nameWidth, minimum) + gap + statusIcon.getBoundingClientRect().width + statusGap + statusText.getBoundingClientRect().width;
			const display = needed <= caption.clientWidth ? "full" : "icon";
			if (caption.dataset.quietStatusText !== display) caption.dataset.quietStatusText = display;
		};
		measure();
		const observer = new ResizeObserver(measure);
		observer.observe(caption);
		observer.observe(row);
		if (controls) observer.observe(controls);
		void caption.ownerDocument.fonts?.ready.then(() => { if (caption.isConnected) measure(); });
		return () => observer.disconnect();
	}, [name, status]);
	return <span ref={captionRef} aria-hidden="true" data-machine-caption="" data-quiet-status-text={status ? "icon" : undefined} className="pointer-events-none relative inline-flex min-w-0 items-center justify-end gap-1 text-caption text-passive group-data-[collapsible=icon]:hidden" title={[name, status].filter(Boolean).join(" · ")}><span data-quiet-machine-name="" className="min-w-0 truncate">{name}</span>{status ? <span className="inline-flex shrink-0 items-center gap-0.5"><span data-quiet-status-icon="" className="size-icon-xs shrink-0">{pending ? <LoaderCircle className="size-icon-xs!" /> : <WifiOff className="size-icon-xs!" />}</span><span data-quiet-status-label="" className="whitespace-nowrap">{status}</span></span> : null}</span>;
}

function useQuietMachineEntries(): MenuEntry[] {
	const { t } = useTranslation();
	const machine = useContext(QuietMachineContext);
	if (!machine) return [];
	const { host, retry, remove, retrying } = machine;
	return [
		{ kind: "item", id: "machine-project", label: t("remote.addProjectOn", { label: host.label, defaultValue: "New project on {{label}}" }), icon: <Plus aria-hidden="true" className="size-icon-sm" />, disabled: host.status !== "connected", onSelect: () => useUiStore.getState().requestCreateProjectOn(host.hostId) },
		{ kind: "item", id: "machine-retry", label: t("remote.retry"), icon: <RotateCw aria-hidden="true" />, disabled: host.status === "connecting" || retrying, onSelect: retry },
		{ kind: "item", id: "machine-settings", label: t("settings.remoteHosts"), icon: <Settings2 aria-hidden="true" />, onSelect: () => useUiStore.getState().openGlobalSettings("remoteHosts", { preserveProject: true }) },
		{ kind: "separator", id: "machine-remove-sep" },
		{ kind: "item", id: "machine-remove", label: t("remote.removeHost", { label: host.label }), icon: <Trash2 aria-hidden="true" />, destructive: true, onSelect: remove },
	];
}

/** A saved machine's own actions, for the row that stands for the machine. */
export function QuietMachineMenu() {
	return <MenuEntries entries={useQuietMachineEntries()} />;
}

const EVERYDAY_PROJECT_ACTIONS = new Set(["new-task", "orchestrator", "board", "archive"]);
const ORGANIZE_ORDER = ["pin", "hide", "copy-path"];
/** Known actions in their order, then any other in the order it came. */
const organizeRank = (entry: MenuEntry) => ORGANIZE_ORDER.includes(entry.id) ? ORGANIZE_ORDER.indexOf(entry.id) : ORGANIZE_ORDER.length;

/**
 * A project row's short menu, the same from its ⋮ button and a right-click:
 * the everyday actions, settings, then Organize for the rest and, on a saved
 * machine's project, the machine's own actions under its name. An action this
 * does not know lands in Organize, so one added upstream is never lost.
 */
export function QuietProjectMenu({ build }: { build: () => MenuEntry[] }) {
	const { t } = useTranslation();
	const machine = useContext(QuietMachineContext);
	const machineEntries = useQuietMachineEntries();
	const actions = build().filter((entry) => entry.kind !== "separator");
	const destructive = (entry: MenuEntry) => entry.kind === "item" && Boolean(entry.destructive);
	const everyday = actions.filter((entry) => EVERYDAY_PROJECT_ACTIONS.has(entry.id));
	const settings = actions.filter((entry) => entry.id === "settings");
	const rest = actions.filter((entry) => !EVERYDAY_PROJECT_ACTIONS.has(entry.id) && entry.id !== "settings");
	const organize: MenuEntry[] = [
		...rest.filter((entry) => !destructive(entry)).sort((a, b) => organizeRank(a) - organizeRank(b)),
		{ kind: "separator", id: "organize-remove-sep" },
		...rest.filter(destructive),
	];
	return <MenuEntries entries={[
		...everyday,
		{ kind: "separator", id: "project-sep" },
		...settings,
		...(rest.length ? [{ kind: "submenu" as const, id: "organize", label: t("shell.organizeProject"), items: organize }] : []),
		...(machine ? [{ kind: "submenu" as const, id: "machine", label: machine.host.label, items: machineEntries }] : []),
	]} />;
}

export function QuietProjectChooser({ hosts, mode, disabled, chooseLocal, children }: { hosts: RemoteHost[]; mode: "v1" | "v2"; disabled: boolean; chooseLocal: () => void; children?: ReactNode }) {
	const { t } = useTranslation();
	if (hosts.length === 0) return children;
	return <DropdownMenu>
		<DropdownMenuTrigger asChild><Button size="icon-xs" variant="quiet" disabled={disabled} aria-label={t(mode === "v2" ? "projectBots.create.title" : "shell.newProject")} data-telemetry-id="sidebar.new_project" data-ao-target="add-project"><Plus aria-hidden="true" className="size-icon-sm" /></Button></DropdownMenuTrigger>
		<DropdownMenuContent side="right" align="start">
			<DropdownMenuItem onSelect={chooseLocal}><Monitor aria-hidden="true" />{t("shell.newProjectOnThisComputer")}</DropdownMenuItem>
			{hosts.map((host) => <DropdownMenuItem key={host.hostId || host.url} disabled={host.status !== "connected"} onSelect={() => useUiStore.getState().requestCreateProjectOn(host.hostId)}><Monitor aria-hidden="true" />{t("remote.addProjectOn", { label: host.label, defaultValue: "New project on {{label}}" })}</DropdownMenuItem>)}
		</DropdownMenuContent>
	</DropdownMenu>;
}

export function quietHiddenWorkspaces(workspaces: readonly WorkspaceSummary[], hosts: readonly RemoteHost[]): WorkspaceSummary[] {
	const eligible = new Set(hosts.filter((host) => host.failureReason !== "unauthorized").map((host) => host.hostId));
	return [...workspaces.filter((workspace) => !workspace.hostId), ...hosts.filter((host) => eligible.has(host.hostId)).flatMap((host) => workspaces.filter((workspace) => workspace.hostId === host.hostId))];
}

export function QuietStandaloneActions({ name, onBoard, onNew, onNewFolder, onOpenChange }: { name: string; onBoard: () => void; onNew: () => void; onNewFolder?: () => void; onOpenChange: (open: boolean) => void }) {
	const { t } = useTranslation();
	return <div className="flex items-center justify-end gap-0.5">
		<Tooltip><TooltipTrigger asChild><Button size="icon-xs" variant="quiet" data-telemetry-id="sidebar.archived_sessions" data-project-hover-action="" aria-label={t("shell.archivedSessions")} onClick={onBoard}><LayoutGrid aria-hidden="true" className="size-icon-sm" /></Button></TooltipTrigger><TooltipContent>{t("shell.archivedSessions")}</TooltipContent></Tooltip>
		<DropdownMenu onOpenChange={onOpenChange}>
			<DropdownMenuTrigger asChild><Button size="icon-xs" variant="quiet" data-project-hover-action="" aria-label={t("shell.projectActions", { name: `${name} · ${t("remote.thisComputer")}` })}><MoreVertical aria-hidden="true" className="size-icon-sm" /></Button></DropdownMenuTrigger>
			<DropdownMenuContent side="right" align="start" onCloseAutoFocus={keepFocusWhileNamingFolder}>
				<DropdownMenuItem data-telemetry-id="sidebar.project_new_session" data-ao-target="new-session" onSelect={onNew}><Plus aria-hidden="true" className="size-icon-sm" />{t("shell.openNewAgent")}</DropdownMenuItem>
				{onNewFolder ? <DropdownMenuItem onSelect={onNewFolder}><FolderPlus aria-hidden="true" className="size-icon-sm" />{t("shell.newFolder")}</DropdownMenuItem> : null}
				<DropdownMenuItem onSelect={onBoard}><LayoutGrid aria-hidden="true" className="size-icon-sm" />{t("shell.archivedSessions")}</DropdownMenuItem>
			</DropdownMenuContent>
		</DropdownMenu>
	</div>;
}
