import { createContext, useContext, useLayoutEffect, useRef, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { LayoutGrid, LoaderCircle, Monitor, MoreVertical, Plus, RotateCw, Settings2, Trash2, WifiOff } from "@/components/app-icons";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import type { WorkspaceSummary } from "../types/workspace";
import { useUiStore } from "../stores/ui-store";
import { MenuEntries, type MenuEntry } from "./menu-model";
import { Button } from "./ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from "./ui/dropdown-menu";

export const QuietMachineContext = createContext<{ host: RemoteHost; retry: () => void; remove: () => void; retrying: boolean } | null>(null);

export function useQuietMachineDescription(label?: string) {
	const { t } = useTranslation();
	const machine = useContext(QuietMachineContext);
	const name = label ?? machine?.host.label ?? t("remote.thisComputer");
	const state = machine?.host.status;
	return state && state !== "connected" ? `${name} · ${t(state === "connecting" || machine?.retrying ? "terminal.connecting" : "remote.offline")}` : name;
}

export function QuietMachineCaption({ label, host }: { label?: string; host?: RemoteHost }) {
	const { t } = useTranslation();
	const machine = useContext(QuietMachineContext);
	const currentHost = host ?? machine?.host;
	const name = label ?? currentHost?.label ?? t("remote.thisComputer");
	const state = currentHost?.status;
	const status = state && state !== "connected" ? t(state === "connecting" || machine?.retrying ? "terminal.connecting" : "remote.offline") : undefined;
	const captionRef = useRef<HTMLSpanElement>(null);
	useLayoutEffect(() => {
		const caption = captionRef.current;
		const row = caption?.closest<HTMLElement>("[data-quiet-row]");
		const machineName = caption?.querySelector<HTMLElement>("[data-quiet-machine-name]");
		if (!caption || !row || !machineName) return;
		const controls = row.querySelector<HTMLElement>('[data-project-actions], [data-quiet-controls], [data-sidebar-nav-row="show"]');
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
	return <span ref={captionRef} aria-hidden="true" data-machine-caption="" data-quiet-status-text={status ? "icon" : undefined} className="pointer-events-none relative inline-flex min-w-0 items-center justify-end gap-1 text-caption text-passive group-data-[collapsible=icon]:hidden" title={[name, status].filter(Boolean).join(" · ")}><span data-quiet-machine-name="" className="min-w-0 truncate">{name}</span>{status ? <span className="inline-flex shrink-0 items-center gap-0.5"><span data-quiet-status-icon="" className="size-icon-xs shrink-0">{state === "connecting" || machine?.retrying ? <LoaderCircle className="size-icon-xs!" /> : <WifiOff className="size-icon-xs!" />}</span><span data-quiet-status-label="" className="whitespace-nowrap">{status}</span></span> : null}</span>;
}

export function QuietMachineMenu() {
	const { t } = useTranslation();
	const machine = useContext(QuietMachineContext);
	if (!machine) return null;
	const { host, retry, remove, retrying } = machine;
	const entries: MenuEntry[] = [
		{ kind: "separator", id: "machine-actions" },
		{ kind: "item", id: "machine-project", label: t("remote.addProjectOn", { label: host.label, defaultValue: "New project on {{label}}" }), icon: <Plus aria-hidden="true" className="size-icon-sm" />, disabled: host.status !== "connected", onSelect: () => useUiStore.getState().requestCreateProjectOn(host.hostId) },
		{ kind: "item", id: "machine-retry", label: t("remote.retry"), icon: <RotateCw aria-hidden="true" />, disabled: host.status === "connecting" || retrying, onSelect: retry },
		{ kind: "item", id: "machine-settings", label: t("settings.remoteHosts"), icon: <Settings2 aria-hidden="true" />, onSelect: () => useUiStore.getState().openGlobalSettings("remoteHosts", { preserveProject: true }) },
		{ kind: "item", id: "machine-remove", label: t("remote.removeHost", { label: host.label }), icon: <Trash2 aria-hidden="true" />, destructive: true, onSelect: remove },
	];
	return <MenuEntries entries={entries} />;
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

export function QuietStandaloneActions({ name, onBoard, onNew, onOpenChange }: { name: string; onBoard: () => void; onNew: () => void; onOpenChange: (open: boolean) => void }) {
	const { t } = useTranslation();
	return <div className="flex items-center justify-end gap-0.5">
		<Tooltip><TooltipTrigger asChild><Button size="icon-xs" variant="quiet" data-telemetry-id="sidebar.archived_sessions" data-project-hover-action="" aria-label={t("shell.archivedSessions")} onClick={onBoard}><LayoutGrid aria-hidden="true" className="size-icon-sm" /></Button></TooltipTrigger><TooltipContent>{t("shell.archivedSessions")}</TooltipContent></Tooltip>
		<DropdownMenu onOpenChange={onOpenChange}>
			<DropdownMenuTrigger asChild><Button size="icon-xs" variant="quiet" data-project-hover-action="" aria-label={t("shell.projectActions", { name: `${name} · ${t("remote.thisComputer")}` })}><MoreVertical aria-hidden="true" className="size-icon-sm" /></Button></DropdownMenuTrigger>
			<DropdownMenuContent side="right" align="start">
				<DropdownMenuItem data-telemetry-id="sidebar.project_new_session" data-ao-target="new-session" onSelect={onNew}><Plus aria-hidden="true" className="size-icon-sm" />{t("shell.openNewAgent")}</DropdownMenuItem>
				<DropdownMenuItem onSelect={onBoard}><LayoutGrid aria-hidden="true" className="size-icon-sm" />{t("shell.archivedSessions")}</DropdownMenuItem>
			</DropdownMenuContent>
		</DropdownMenu>
	</div>;
}
