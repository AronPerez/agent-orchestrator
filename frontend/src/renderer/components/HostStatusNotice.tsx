import type { ReactNode } from "react";
import type { RemoteHost } from "../hooks/useRemoteHosts";
import type { HostErrorKind } from "../lib/host-error";
import { HostOfflineStatus } from "./HostOfflineStatus";

/**
 * Why a host's data may be missing or out of date, as one strip above a list: it
 * runs a build without the feature (`unsupportedText`), it is away (offline,
 * unauthorized, still connecting: the shared host status control, with its retry
 * or its fix), or the host is connected and the read failed (`failedText`). The
 * caller owns the two sentences, which name the host and the feature.
 */
export function HostStatusNotice({ label, saved, kind, updatedAt, unsupportedText, failedText }: {
	label: string;
	/** The saved host this is about, for its connection status; absent for a host the app does not list. */
	saved?: RemoteHost;
	kind: HostErrorKind | undefined;
	/** When the data shown was last read, in epoch milliseconds; 0 or absent when never. */
	updatedAt?: number;
	unsupportedText: ReactNode;
	failedText: ReactNode;
}) {
	// What the host is now outranks what it last answered: an "older build" answer is stale once the host is away.
	const away = saved !== undefined && saved.status !== "connected";
	const failed = kind === "other" && saved?.status === "connected";
	const sentence = kind === "unsupported" && !away;
	return (
		<div className="mb-2 flex min-w-0 items-center gap-2 rounded-md bg-card px-2.5 py-1.5 text-xs">
			{sentence || failed ? null : <span className="shrink-0 font-medium text-foreground">{label}</span>}
			{sentence ? (
				<p role="status" className="min-w-0 text-muted-foreground">{unsupportedText}</p>
			) : failed ? (
				<p role="alert" className="min-w-0 text-destructive">{failedText}</p>
			) : (
				<HostOfflineStatus host={saved} label={label} updatedAt={updatedAt || undefined} />
			)}
		</div>
	);
}
