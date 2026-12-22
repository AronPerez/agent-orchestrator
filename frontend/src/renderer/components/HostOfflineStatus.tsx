import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { RotateCw, WifiOff } from "@/components/app-icons";
import { Button } from "./ui/button";
import { Tooltip, TooltipContent, TooltipTrigger } from "./ui/tooltip";
import { noDragStyle } from "./PageTopbar";
import { formatTimeCompact } from "../lib/format-time";
import { useShellMaybe } from "../lib/shell-context";
import { useUiStore } from "../stores/ui-store";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import { offlineReason, retryWithFeedback } from "../lib/remote-host-offline";
import { cn } from "../lib/utils";

export function HostOfflineStatus({ host, label, updatedAt, wrap = false }: { host: RemoteHost | undefined; label: string; updatedAt?: number; wrap?: boolean }) {
	const { t } = useTranslation();
	const shell = useShellMaybe();
	// A dead tunnel refuses within milliseconds; the click still shows it ran,
	// and once it failed the reason shows beside the button.
	const [retrying, setRetrying] = useState(false);
	const [retried, setRetried] = useState(false);
	const mounted = useRef(true);
	useEffect(() => () => { mounted.current = false; }, []);
	useEffect(() => { if (host?.status === "connected" || !host) setRetried(false); }, [host]);
	const retry = async () => {
		if (retrying || !shell?.retryRemoteHosts) return;
		setRetrying(true);
		setRetried(false);
		await retryWithFeedback(shell.retryRemoteHosts);
		if (!mounted.current) return;
		setRetrying(false);
		setRetried(true);
	};
	const reason = offlineReason(host, t);
	const busy = host?.status === "connecting" || retrying;
	const action = busy
		? <Button type="button" size="sm" variant="secondary" aria-busy="true" disabled focusableWhenDisabled>{t("terminal.connecting")}</Button>
		: host?.failureReason === "unauthorized"
			? <Button type="button" size="sm" variant="secondary" className={wrap ? "max-w-full" : undefined} onClick={() => useUiStore.getState().openGlobalSettings("remoteHosts", { preserveProject: true })}><span className={wrap ? "truncate" : undefined}>{t("remote.editHost", { label })}</span></Button>
			: <Button type="button" size="sm" variant="secondary" aria-label={t("remote.retryHost", { label })} disabled={!shell?.retryRemoteHosts} onClick={() => void retry()}>
				<RotateCw className="size-icon-sm" aria-hidden="true" />
				{t("remote.retry")}
			</Button>;
	return (
		<div className={cn("flex min-w-0 items-center gap-2 text-xs", wrap && "flex-wrap")} data-testid="host-offline" role="status" style={noDragStyle}>
			<Tooltip>
				<TooltipTrigger asChild>
					<span className="inline-flex shrink-0 items-center gap-1.5 text-warning" tabIndex={0}>
						<WifiOff className="size-icon-sm" aria-hidden="true" />
						{t("remote.offline")}
					</span>
				</TooltipTrigger>
				<TooltipContent className="max-w-72">{reason}{updatedAt ? ` ${t("remote.offlineCopy")}` : ""}</TooltipContent>
			</Tooltip>
			{updatedAt ? <span className={cn("text-muted-foreground", wrap ? "min-w-0 break-words" : "truncate")}>· {t("shell.updatedAt", { time: formatTimeCompact(new Date(updatedAt).toISOString()) })}</span> : null}
			<span className="inline-flex min-w-0 max-w-full rounded-(--radius-control) has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-ring">{action}</span>
			{retried && host?.status === "offline" && !retrying ? <span className={cn("min-w-0 text-muted-foreground", wrap ? "basis-full break-words" : "truncate")} data-testid="host-offline-reason" title={reason}>{reason}</span> : null}
		</div>
	);
}

export function HostAwayBanner({ hostId }: { hostId: string }) {
	const host = useShellMaybe()?.remoteHosts?.find((candidate) => candidate.hostId === hostId);
	return (
		<div className="flex shrink-0 items-center border-b border-border bg-surface px-4 py-2">
			<HostOfflineStatus host={host} label={host?.label ?? hostId} />
		</div>
	);
}
