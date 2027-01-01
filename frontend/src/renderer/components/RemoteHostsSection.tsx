import { dropdownMenuKit, MenuKitContext } from "./menu-model";
import { QuietMachineContext, QuietMachineMenu } from "./QuietRows.fork";
import { Fragment, useEffect, useRef, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";
import { AlertTriangle, Folder, MoreVertical } from "@/components/app-icons";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { useSettings } from "../hooks/useSettings";
import { useCloudSession } from "../lib/cloud-session";
import { removeRemoteHost } from "../lib/remote-host-removal";
import { hostConnectionState, hostStatusText, isHostPending, offlineReason, retryWithFeedback } from "../lib/remote-host-offline";
import { useUiStore } from "../stores/ui-store";
import type { WorkspaceSummary } from "../types/workspace";
import { ConfirmDialog } from "./ConfirmDialog";
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "./ui/dropdown-menu";
import { SidebarMenuAction, SidebarMenuButton, SidebarMenuItem } from "./ui/sidebar";

type Props = {
	hosts: RemoteHost[];
	workspaces: WorkspaceSummary[];
	failedHostIds?: string[];
	renderProject: (host: RemoteHost, workspace: WorkspaceSummary) => ReactNode;
	onRetry: () => Promise<void> | void;

};

/** Only host-specific chrome lives here; project and session rows are shared. */
export function RemoteHostsSection({ hosts, workspaces, failedHostIds = [], renderProject, onRetry }: Props) {
	const { t } = useTranslation();
	const { settings } = useSettings();
	const { status } = useCloudSession();
	const cloudBaseUrl = status === "authenticated" ? (settings?.cloudControlPlaneUrl ?? "") : "";
	// Hosts whose Retry the user clicked and that are still showing its feedback.
	const [retrying, setRetrying] = useState<ReadonlySet<string>>(() => new Set());
	// Hosts whose last Retry the user clicked failed: their reason shows under the row.
	const [retried, setRetried] = useState<ReadonlySet<string>>(() => new Set());
	const [removing, setRemoving] = useState<RemoteHost | null>(null);
	const [removeBusy, setRemoveBusy] = useState(false);
	const [removeError, setRemoveError] = useState("");
	const mounted = useRef(true);
	useEffect(() => () => { mounted.current = false; }, []);
	// The list as last rendered: a Retry that ends after the host connected or
	// left must not leave a failure line behind for a later offline state.
	const latestHosts = useRef(hosts);
	latestHosts.current = hosts;
	// Hosts whose Retry is in flight, and those among them that connected or left
	// the list before it ended: that Retry says nothing, even if the host dropped
	// again or came back under the same ID before its feedback ended.
	const pendingRetries = useRef(new Set<string>());
	const settledDuringRetry = useRef(new Set<string>());
	for (const hostId of pendingRetries.current) {
		const current = hosts.find((host) => host.hostId === hostId);
		if (!current || current.status === "connected") settledDuringRetry.current.add(hostId);
	}

	// A host that connected, or left the list, drops its stale failure line. One
	// still connecting keeps it: a newer refresh may have taken over the Retry,
	// and the line shows once that attempt leaves the host offline.
	useEffect(() => {
		setRetried((previous) => {
			const next = new Set([...previous].filter((hostId) => hosts.some((host) => host.hostId === hostId && host.status !== "connected")));
			return next.size === previous.size ? previous : next;
		});
	}, [hosts]);

	const retry = async (host: RemoteHost) => {
		if (retrying.has(host.hostId)) return;
		pendingRetries.current.add(host.hostId);
		settledDuringRetry.current.delete(host.hostId);
		setRetrying((previous) => new Set(previous).add(host.hostId));
		setRetried((previous) => {
			const next = new Set(previous);
			next.delete(host.hostId);
			return next;
		});
		try {
			await retryWithFeedback(onRetry);
		} finally {
			pendingRetries.current.delete(host.hostId);
			const settled = settledDuringRetry.current.delete(host.hostId);
			if (mounted.current) {
				setRetrying((previous) => {
					const next = new Set(previous);
					next.delete(host.hostId);
					return next;
				});
				const now = latestHosts.current.find((entry) => entry.hostId === host.hostId);
				if (now && now.status !== "connected" && !settled) setRetried((previous) => new Set(previous).add(host.hostId));
			}
		}
	};

	const remove = async () => {
		if (!removing) return;
		setRemoveBusy(true);
		setRemoveError("");
		try {
			await removeRemoteHost(removing, cloudBaseUrl);
			if (mounted.current) setRemoving(null);
		} catch (cause) {
			if (mounted.current) setRemoveError(cause instanceof Error ? cause.message : t("remote.removeHostFailed"));
		} finally {
			if (mounted.current) setRemoveBusy(false);
		}
	};

	return <>
		{hosts.map((host) => {
			const projects = host.failureReason === "unauthorized" ? [] : workspaces.filter((workspace) => workspace.hostId === host.hostId);
			const state = hostConnectionState(host, true);
			const attempting = host.status === "connecting" || retrying.has(host.hostId);
			const connecting = attempting || host.missedCheck !== undefined;
			const offline = host.status === "offline" && !connecting;
			const failed = failedHostIds.includes(host.hostId);
			const reason = offline ? offlineReason(host, t) : failed ? t("remoteHosts.loadFailed") : undefined;
			const showReason = offline && (state === "unreachable" || retried.has(host.hostId));
			return <Fragment key={host.url}>
				{projects.length === 0 ? <SidebarMenuItem role="presentation" data-host-id={host.hostId} data-sidebar-nav-box="">
					<SidebarMenuButton
						aria-label={offline || failed ? t("remote.retryHost", { label: host.label }) : undefined}
						aria-busy={connecting || undefined}
						data-sidebar-nav-row="recovery"
						className="peer/menu-button h-9 gap-2 rounded-lg px-2.5 text-sm text-muted-foreground hover:bg-interactive-hover group-hover/menu-item:pr-8 group-focus-within/menu-item:pr-8 [&_svg]:size-icon-sm"
						disabled={attempting}
						onClick={() => host.status === "connected" && !failed ? useUiStore.getState().requestCreateProjectOn(host.hostId) : void retry(host)}
						title={reason}
					>
						{failed || (state !== "connected" && !isHostPending(state)) ? <AlertTriangle aria-hidden="true" /> : <Folder aria-hidden="true" />}
						<span className="truncate">{host.label}</span>
						<span className="ml-auto text-xs">{retrying.has(host.hostId) ? t("remote.connectingUnnamed") : isHostPending(state) || host.failureReason ? hostStatusText(state, "", t) : host.status === "connected" && !failed ? t("shell.newProject") : t("remote.retryNow")}</span>
					</SidebarMenuButton>
					{host.status !== "connecting" ? <DropdownMenu>
						<DropdownMenuTrigger asChild>
							<SidebarMenuAction aria-label={t("remote.hostActions", { label: host.label })} showOnHover type="button"><MoreVertical aria-hidden="true" className="size-icon-sm" /></SidebarMenuAction>
						</DropdownMenuTrigger>
						<DropdownMenuContent side="right" align="start" className="min-w-44">
							<MenuKitContext.Provider value={dropdownMenuKit}><QuietMachineContext.Provider value={{ host, retry: () => void retry(host), remove: () => { setRemoveError(""); setRemoving(host); }, retrying: attempting }}><QuietMachineMenu /></QuietMachineContext.Provider></MenuKitContext.Provider>
						</DropdownMenuContent>
					</DropdownMenu> : null}
				</SidebarMenuItem> : null}
				{projects.map((workspace) => <QuietMachineContext.Provider key={`${host.hostId}:${workspace.id}`} value={{ host, retry: () => void retry(host), remove: () => { setRemoveError(""); setRemoving(host); }, retrying: attempting }}>{renderProject(host, workspace)}</QuietMachineContext.Provider>)}
				{showReason ? <SidebarMenuItem><p className="px-2.5 pb-1 text-xs text-muted-foreground group-data-[collapsible=icon]:hidden" data-testid="remote-host-failure" role="status">{host.failureReason || host.localNotReady ? reason : t("remote.retryFailed", { label: host.label, reason })}</p></SidebarMenuItem> : null}
				{failed && host.status === "connected" ? <SidebarMenuItem><SidebarMenuButton className="h-8 rounded-lg px-2.5 text-left text-xs text-destructive hover:bg-interactive-hover" onClick={() => void retry(host)}>{t("remoteHosts.loadFailed")}</SidebarMenuButton></SidebarMenuItem> : null}
			</Fragment>;
		})}
		<ConfirmDialog
			busy={removeBusy}
			confirmLabel={t("shell.remove")}
			description={removing?.hostId && cloudBaseUrl ? t("remote.removeAccountDescription", { label: removing.label }) : t("remote.removeDescription")}
			destructive
			error={removeError || null}
			onConfirm={() => void remove()}
			onOpenChange={(open) => { if (!open && !removeBusy) setRemoving(null); }}
			open={removing !== null}
			title={t("remote.removeTitle", { label: removing?.label })}
		/>
	</>;
}
