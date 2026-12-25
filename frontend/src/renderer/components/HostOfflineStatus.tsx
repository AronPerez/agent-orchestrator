import { useQueryClient } from "@tanstack/react-query";
import type { TFunction } from "i18next";
import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { RotateCw, WifiOff } from "@/components/app-icons";
import { Button } from "./ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";
import { EmptyState } from "./EmptyState";
import { noDragStyle } from "./PageTopbar";
import { formatTimeCompact } from "../lib/format-time";
import { useShellMaybe } from "../lib/shell-context";
import { useUiStore } from "../stores/ui-store";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { offlineReason, retryWithFeedback } from "../lib/remote-host-offline";
import { cn } from "../lib/utils";

/** Still being tried on its own: not listed yet, connecting, or not answering (retried with backoff). */
function hostReconnecting(host: RemoteHost | undefined, listSettled: boolean): boolean {
	if (!host) return !listSettled;
	return host.status === "connecting" || (host.status === "offline" && host.unreachable === true);
}

function reconnectingText(label: string, t: TFunction): string {
	return label ? t("remote.reconnecting", { label }) : t("remote.reconnectingUnnamed");
}

function useHostRetry(host: RemoteHost | undefined) {
	const shell = useShellMaybe();
	// A dead tunnel refuses within milliseconds; the click still shows it ran,
	// and once it failed the reason shows beside the button.
	const [retrying, setRetrying] = useState(false);
	const [retried, setRetried] = useState(false);
	const mounted = useRef(true);
	useEffect(() => () => { mounted.current = false; }, []);
	useEffect(() => { if (host?.status === "connected" || !host) setRetried(false); }, [host]);
	const retryRemoteHosts = shell?.retryRemoteHosts;
	const retry = async () => {
		if (retrying || !retryRemoteHosts) return;
		setRetrying(true);
		setRetried(false);
		await retryWithFeedback(retryRemoteHosts);
		if (!mounted.current) return;
		setRetrying(false);
		setRetried(true);
	};
	return { retrying, retried, retry, canRetry: Boolean(retryRemoteHosts) };
}

function HostOfflineAction({ host, hostId, label, retry, variant, wrap = false }: { host: RemoteHost | undefined; hostId?: string; label: string; retry: ReturnType<typeof useHostRetry>; variant: "primary" | "secondary"; wrap?: boolean }) {
	const name = label || host?.hostId || hostId;
	const { t } = useTranslation();
	if (host?.status === "connecting" || retry.retrying) return <Button type="button" size="sm" variant={variant} aria-busy="true" disabled focusableWhenDisabled>{t("terminal.connecting")}</Button>;
	if (host?.failureReason === "unauthorized") {
		return <Button type="button" size="sm" variant={variant} className={wrap ? "max-w-full" : undefined} onClick={() => useUiStore.getState().openGlobalSettings("remoteHosts", { preserveProject: true })}><span className={wrap ? "truncate" : undefined}>{t("remote.editHost", { label })}</span></Button>;
	}
	return (
		<Button type="button" size="sm" variant={variant} aria-label={name ? t("remote.retryHost", { label: name }) : undefined} disabled={!retry.canRetry} onClick={() => void retry.retry()}>
			<RotateCw className="size-icon-sm" aria-hidden="true" />
			{t("remote.retry")}
		</Button>
	);
}

export function HostOfflineStatus({ host, hostId, label, updatedAt, wrap = false }: { host: RemoteHost | undefined; hostId?: string; label: string; updatedAt?: number; wrap?: boolean }) {
	const { t } = useTranslation();
	const retry = useHostRetry(host);
	const reason = offlineReason(host, t);
	const reconnecting = hostReconnecting(host, useShellMaybe()?.remoteHostsSettled === true);
	return (
		<div className={cn("flex min-w-0 items-center gap-2 text-xs", wrap && "flex-wrap")} data-testid="host-offline" role="status" style={noDragStyle}>
			<Tooltip>
				<TooltipTrigger asChild>
					<span className={cn("inline-flex min-w-0 items-center gap-1.5", reconnecting ? "text-muted-foreground" : "shrink-0 text-warning")} tabIndex={0}>
						<WifiOff className="size-icon-sm shrink-0" aria-hidden="true" />
						<span className="truncate">{reconnecting ? reconnectingText(label, t) : t("remote.offline")}</span>
					</span>
				</TooltipTrigger>
				<TooltipContent className="max-w-72">{reason}{updatedAt ? ` ${t("remote.offlineCopy")}` : ""}</TooltipContent>
			</Tooltip>
			{updatedAt ? <span className={cn("text-muted-foreground", wrap ? "min-w-0 break-words" : "truncate")}>· {t("shell.updatedAt", { time: formatTimeCompact(new Date(updatedAt).toISOString()) })}</span> : null}
			<span className="inline-flex min-w-0 max-w-full rounded-(--radius-control) has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-ring"><HostOfflineAction host={host} hostId={hostId} label={label} retry={retry} variant="secondary" wrap={wrap} /></span>
			{retry.retried && host?.status === "offline" && !retry.retrying ? <span className={cn("min-w-0 text-muted-foreground", wrap ? "basis-full break-words" : "truncate")} data-testid="host-offline-reason" title={reason}>{reason}</span> : null}
		</div>
	);
}

/** When the host last answered: the newest read of its project or session lists. */
function useHostLastSeenAt(hostId: string): number | undefined {
	const queryClient = useQueryClient();
	const seen = Math.max(0, ...queryClient.getQueryCache().findAll({ queryKey: ["remote-workspaces", hostId] }).map((query) => query.state.dataUpdatedAt));
	return seen || undefined;
}

export function HostAwayBanner({ hostId }: { hostId: string }) {
	const host = useShellMaybe()?.remoteHosts?.find((candidate) => candidate.hostId === hostId);
	const lastSeenAt = useHostLastSeenAt(hostId);
	return (
		<div className="flex shrink-0 items-center border-b border-border bg-surface px-4 py-2">
			<HostOfflineStatus host={host} hostId={hostId} label={host?.label ?? ""} updatedAt={lastSeenAt} />
		</div>
	);
}

/** A host's page with nothing kept from its last visit, while the host is away. */
export function HostReconnectingEmpty({ hostId, description }: { hostId: string; description: string }) {
	const { t } = useTranslation();
	const shell = useShellMaybe();
	const host = shell?.remoteHosts?.find((candidate) => candidate.hostId === hostId);
	const label = host?.label ?? "";
	const retry = useHostRetry(host);
	const reconnecting = hostReconnecting(host, shell?.remoteHostsSettled === true);
	return (
		<div className="flex h-full min-h-0 items-center justify-center overflow-y-auto p-6" data-testid="host-reconnecting">
			<EmptyState
				role="status"
				title={reconnecting ? reconnectingText(label, t) : label || t("remote.offline")}
				description={reconnecting ? description : offlineReason(host, t)}
				actions={<HostOfflineAction host={host} hostId={hostId} label={label} retry={retry} variant="primary" />}
			/>
		</div>
	);
}
