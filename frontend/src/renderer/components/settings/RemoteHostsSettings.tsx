import { listRemoteHosts } from "../../lib/remote-host-list";
import { LoaderCircle, Pencil, Plug, Server, Trash2 } from "@/components/app-icons";
import { useEffect, useRef, useState, type FormEvent } from "react";
import { useTranslation } from "react-i18next";
import { aoBridge } from "../../lib/bridge";
import { disconnectHost } from "../../lib/host-clients";
import { requestRemoteHostsRefresh, type RemoteHost } from "../../hooks/useRemoteHosts";
import { compareVersions, hostUpdateAction, hostUpdateError, startHostUpdate, useHostUpdateStore } from "../../hooks/useHostUpdates";
import { useUpdateStatus } from "../../hooks/useUpdateStatus";
import { useCloudSession } from "../../lib/cloud-session";
import { removeRemoteHost } from "../../lib/remote-host-removal";
import { useSettings } from "../../hooks/useSettings";
import type { MessageKey } from "../../i18n";
import { useShellMaybe } from "../../lib/shell-context";
import { useUiStore } from "../../stores/ui-store";
import { ConfirmDialog } from "../ConfirmDialog";
import { Button } from "../ui/button";
import { Input } from "../ui/input";
import { Switch } from "../ui/switch";
import { SettingsRow } from "./SettingsRow";
import { SettingsSection } from "./SettingsSection";
import { DecisionSyncRow, useDecisionPeers } from "./DecisionSyncRow";
import { HarnessStateText, type HarnessTone } from "./harness/harness-ui";

type SavedHost = { hostId: string; label: string; url: string };
type Replacement = { label: string; url: string; lent: boolean; nextUrl: string };

/**
 * What a saved host's row says about its connection: a state word, the sentence
 * behind it for a problem, and the one thing to do about it. The words are the
 * sidebar's, so a host reads the same in both places.
 */
function hostConnectionState(live: RemoteHost): { tone: HarnessTone; word: MessageKey; reason?: MessageKey; action?: "retry" | "pair" } {
	if (live.status === "connected") return { tone: "ok", word: "remote.connected" };
	if (live.status === "connecting") return { tone: "off", word: "terminal.connecting" };
	if (live.failureReason === "unauthorized") return { tone: "error", word: "remote.passwordRejected", reason: "remote.hostUnauthorized", action: "pair" };
	if (live.failureReason === "incompatible") return { tone: "error", word: "remote.incompatible", reason: "remote.hostIncompatible" };
	return { tone: "off", word: "remote.offline", reason: "remote.hostOffline", action: "retry" };
}

export function RemoteHostsSettings({ titleHidden }: { titleHidden?: boolean }) {
	const { t } = useTranslation();
	const enabled = useUiStore((state) => state.remoteHosts);
	const setEnabled = useUiStore((state) => state.setRemoteHosts);
	const developerMode = useUiStore((state) => state.developerMode);
	const autoUpdate = useUiStore((state) => state.autoUpdateRemoteHosts);
	const setAutoUpdate = useUiStore((state) => state.setAutoUpdateRemoteHosts);
	const syncHarnessUpdates = useUiStore((state) => state.syncHarnessUpdates);
	const setSyncHarnessUpdates = useUiStore((state) => state.setSyncHarnessUpdates);
	const { status, session } = useCloudSession();
	const { settings } = useSettings();
	const cloudBaseUrl = status === "authenticated" ? (settings?.cloudControlPlaneUrl ?? "") : "";
	const [saved, setSaved] = useState<SavedHost[]>([]);
	const [loading, setLoading] = useState(true);
	const [loadError, setLoadError] = useState("");
	const [label, setLabel] = useState("");
	const [url, setUrl] = useState("");
	const [password, setPassword] = useState("");
	const [editing, setEditing] = useState<SavedHost | null>(null);
	const [busy, setBusy] = useState(false);
	const [formError, setFormError] = useState("");
	const [confirmingRemoval, setConfirmingRemoval] = useState<SavedHost | null>(null);
	const [confirmingUpdate, setConfirmingUpdate] = useState<(SavedHost & { version: string }) | null>(null);
	const [askingUpdate, setAskingUpdate] = useState("");
	const [replacing, setReplacing] = useState<Replacement | null>(null);
	const [removeBusy, setRemoveBusy] = useState(false);
	const [removeError, setRemoveError] = useState("");
	const formRef = useRef<HTMLFormElement>(null);
	const passwordRef = useRef<HTMLInputElement>(null);
	const shell = useShellMaybe();
	const decisionPeers = useDecisionPeers();
	const loadGeneration = useRef(0);
	const localVersion = useHostUpdateStore((state) => state.localVersion);
	const hostUpdates = useHostUpdateStore((state) => state.byUrl);
	const localUpdate = useUpdateStatus();
	const newest = (localUpdate.version && localVersion && ["available", "downloading", "preparing", "downloaded"].includes(localUpdate.state) && (compareVersions(localUpdate.version, localVersion) ?? 0) > 0 ? localUpdate.version : localVersion)?.replace(/^v/i, "");

	const load = async () => {
		const generation = ++loadGeneration.current;
		setLoading(true);
		setLoadError("");
		try {
			const hosts = await listRemoteHosts();
			if (generation === loadGeneration.current) setSaved(hosts);
		} catch (cause) {
			if (generation === loadGeneration.current) setLoadError(cause instanceof Error ? cause.message : t("remote.loadHostsFailed"));
		} finally {
			if (generation === loadGeneration.current) setLoading(false);
		}
	};

	useEffect(() => {
		setSaved([]);
		void load();
		return () => { loadGeneration.current++; };
		// The bridge is fixed for the lifetime of this Settings page.
		// eslint-disable-next-line react-hooks/exhaustive-deps
	}, [status, session?.user.id]);

	const askAppHost = async (host: SavedHost) => {
		if (askingUpdate) return;
		setAskingUpdate(host.url);
		useHostUpdateStore.getState().patch(host.url, { error: undefined, unconfirmed: undefined });
		try {
			const version = (await aoBridge.remotes.checkHostUpdate(host.url)).replace(/^v/i, "");
			setConfirmingUpdate((open) => open ?? { ...host, version });
		} catch (cause) {
			useHostUpdateStore.getState().patch(host.url, { error: hostUpdateError(cause) });
		} finally {
			setAskingUpdate("");
		}
	};

	const startEditing = (host: SavedHost) => {
		setEditing(host);
		setLabel(host.label);
		setUrl(host.url);
		setPassword("");
		setFormError("");
		formRef.current?.scrollIntoView?.({ block: "nearest" });
	};

	const resetForm = () => {
		setEditing(null);
		setLabel("");
		setUrl("");
		setPassword("");
		setFormError("");
	};

	const save = async (replaceUrl?: string) => {
		const nextLabel = label.trim();
		const nextUrl = url.trim();
		if (!nextLabel || !nextUrl || (!editing?.hostId && !password)) return;
		setBusy(true);
		setFormError("");
		try {
			const onlyRenamed = editing?.hostId && cloudBaseUrl && !password && nextUrl === editing.url && nextLabel !== editing.label;
			if (onlyRenamed && await aoBridge.remotes.rename(editing.url, nextLabel)) {
				await load();
				resetForm();
				requestRemoteHostsRefresh();
				return;
			}
			// Old saved records have no identity, so re-pair them through add.
			const health = editing?.hostId
				? await aoBridge.remotes.update(editing.url, {
					label: nextLabel,
					url: nextUrl,
					...(password ? { password } : {}),
				})
				: await aoBridge.remotes.add({ label: nextLabel, url: nextUrl, password }, ...(replaceUrl ? [replaceUrl] : []));
			if (typeof health === "object") {
				setReplacing({ ...health.savedElsewhere, nextUrl });
				return;
			}
			if (health === "offline") throw new Error(t("remote.hostOffline"));
			if (health === "unauthorized") throw new Error(t("remote.hostUnauthorized"));
			if (health === "not-a-daemon") throw new Error(t("remote.hostNotDaemon"));
			if (health === "incompatible") throw new Error(t("remote.hostIncompatible"));
			if (editing?.hostId) await disconnectHost(editing.hostId);
			if (editing && !editing.hostId && editing.url !== nextUrl) await aoBridge.remotes.remove(editing.url);
			const current = (await listRemoteHosts()).find((item) => item.url === nextUrl);
			if (status === "authenticated" && current?.hostId && cloudBaseUrl) await aoBridge.remotes.linkAccountHost(current.url);
			await load();
			resetForm();
			if (!enabled) setEnabled(true);
			requestRemoteHostsRefresh();
		} catch (cause) {
			setFormError(cause instanceof Error ? cause.message : t("remote.addHostFailed"));
		} finally {
			setBusy(false);
		}
	};

	const remove = async () => {
		if (!confirmingRemoval) return;
		setRemoveBusy(true);
		setRemoveError("");
		try {
			await removeRemoteHost(confirmingRemoval, cloudBaseUrl);
			await load();
			setConfirmingRemoval(null);
		} catch (cause) {
			setRemoveError(cause instanceof Error ? cause.message : t("remote.removeHostFailed"));
		} finally {
			setRemoveBusy(false);
		}
	};

	return <>
		<SettingsSection title={t("settings.remoteHosts")} sectionId="remoteHosts" titleHidden={titleHidden} grouped>
			<SettingsRow label={t("remote.enable")} description={t("remote.enableDescription")}>
				<Switch aria-label={t("remote.enable")} checked={enabled} onCheckedChange={setEnabled} />
			</SettingsRow>
			<p className="px-3 text-pretty text-xs leading-relaxed text-settings-muted">{t("remote.connectionDescription")}</p>
		</SettingsSection>

		<SettingsSection title={t("remote.savedHosts")} grouped>
			{loading && saved.length === 0 ? <p className="px-3 py-2 text-xs text-settings-muted" role="status">{t("remote.loadingHosts")}</p> : null}
			{!loading && saved.length === 0 && !loadError ? <p className="px-3 py-2 text-pretty text-xs text-settings-muted">{t("remote.emptyHosts")}</p> : null}
			{saved.length > 0 ? (
				<SettingsRow label={t("remote.autoUpdateHosts")} description={t("remote.autoUpdateHostsDescription")}>
					<Switch aria-label={t("remote.autoUpdateHosts")} checked={autoUpdate} onCheckedChange={setAutoUpdate} />
				</SettingsRow>
			) : null}
			{saved.length > 0 ? (
				<SettingsRow label={t("remote.syncHarnessUpdates")} description={t("remote.syncHarnessUpdatesDescription")}>
					<Switch aria-label={t("remote.syncHarnessUpdates")} checked={syncHarnessUpdates} onCheckedChange={setSyncHarnessUpdates} />
				</SettingsRow>
			) : null}
			{saved.map((host) => {
				const version = hostUpdates[host.url]?.view?.version;
				const update = hostUpdateAction(hostUpdates[host.url], localVersion);
				const appHost = hostUpdates[host.url]?.view?.method === "app";
				const target = version && localVersion && (compareVersions(version, localVersion) ?? 0) < 0 ? newest : undefined;
				// Nothing is connecting while remote hosts are off, so there is no state to say.
				const live = enabled && host.hostId ? shell?.remoteHosts?.find((item) => item.hostId === host.hostId) : undefined;
				const connection = live ? hostConnectionState(live) : undefined;
				return <div key={host.url}>
				<SettingsRow icon={Server} label={host.label} description={<>
					{host.url}
					{version ? <span className="tabular-nums">{` · v${version.replace(/^v/i, "")}`}{target && appHost ? ` · ${t("remote.thisComputerVersion", { version: localVersion?.replace(/^v/i, "") })}` : null}{target && !appHost ? <>{" → "}<span className="text-foreground">{`v${target}`}</span></> : null}</span> : null}
					{update?.kind === "manual" ? <span className="mt-0.5 block text-warning">{t("shell.updateOnThatComputer")}</span> : null}
					{update?.kind === "failed" ? <span className="mt-0.5 block text-error" role="alert">{update.error || (update.unconfirmed ? t("remote.updateUnconfirmed") : t("shell.updateFailed"))}</span> : null}
				</>}>
					<div className="flex items-center gap-1">
						{connection ? <span className="px-2" title={connection.reason ? t(connection.reason) : undefined}><HarnessStateText tone={connection.tone}>{t(connection.word)}</HarnessStateText></span> : null}
						{connection?.action === "retry" ? <Button aria-label={t("remote.retryHost", { label: host.label })} disabled={!shell?.retryRemoteHosts} onClick={() => shell?.retryRemoteHosts?.()} size="sm" type="button" variant="quiet">{t("remote.retry")}</Button> : null}
						{connection?.action === "pair" ? <Button aria-label={t("remote.pairHostAgain", { label: host.label })} disabled={busy || removeBusy} onClick={() => { startEditing(host); passwordRef.current?.focus(); }} size="sm" type="button" variant="quiet">{t("remote.pairAgain")}</Button> : null}
						{update?.kind === "updating" ? <span className="flex items-center gap-1.5 px-2 text-xs text-settings-muted" role="status"><LoaderCircle aria-hidden="true" className="size-icon-sm animate-spin" />{t("shell.updating")}</span> : null}
						{askingUpdate === host.url ? <span className="flex items-center gap-1.5 px-2 text-xs text-settings-muted" role="status"><LoaderCircle aria-hidden="true" className="size-icon-sm animate-spin" />{t("session.statusChecking")}</span> : null}
						{askingUpdate !== host.url && (update?.kind === "update" || update?.kind === "failed") ? (
							<Button aria-label={t("shell.updateMachine", { name: host.label })} disabled={appHost && askingUpdate !== ""} onClick={() => { if (appHost) void askAppHost(host); else void startHostUpdate(host.url); }} size="sm" type="button" variant="quiet">
								{update.kind === "failed" ? t("notify.retry") : t("shell.update")}
							</Button>
						) : null}
						{developerMode && host.hostId ? (
							<Button aria-label={t("remote.connectors", { label: host.label })} onClick={() => useUiStore.getState().openGlobalSettings("connectors", { hostId: host.hostId })} size="icon-sm" type="button" variant="ghost"><Plug aria-hidden="true" className="size-icon-md" /></Button>
						) : null}
						<Button aria-label={t("remote.editHost", { label: host.label })} disabled={busy || removeBusy} onClick={() => startEditing(host)} size="icon-sm" type="button" variant="ghost"><Pencil aria-hidden="true" className="size-icon-md" /></Button>
						<Button aria-label={t("remote.removeHost", { label: host.label })} disabled={busy || removeBusy} onClick={() => {
							setConfirmingRemoval(host);
							setRemoveError("");
						}} size="icon-sm" type="button" variant="ghost"><Trash2 aria-hidden="true" className="size-icon-md" /></Button>
					</div>
				</SettingsRow>
				{!host.hostId ? <p className="px-3 py-1 text-xs text-settings-muted">{t("remote.repairRequired")}</p> : null}
				<DecisionSyncRow host={host} peers={decisionPeers.peers} onChanged={decisionPeers.reload} />
			</div>;
			})}
			{loadError ? <div className="flex items-center gap-2 px-3 py-2 text-xs text-error" role="alert">{loadError}<Button onClick={() => void load()} size="sm" type="button" variant="outline">{t("notify.retry")}</Button></div> : null}
		</SettingsSection>

		<SettingsSection title={editing ? t("remote.editHost", { label: editing.label }) : t("remote.addHost")} grouped>
			<p className="px-3 text-pretty text-xs leading-relaxed text-settings-muted">{t("remote.setupHint")}</p>
			<form className="flex flex-col gap-1.5" onSubmit={(event: FormEvent<HTMLFormElement>) => { event.preventDefault(); void save(); }} ref={formRef}>
				<SettingsRow label={t("remote.name")}><Input aria-label={t("remote.name")} className="w-80 max-w-full" disabled={busy} maxLength={64} onChange={(event) => setLabel(event.target.value)} required value={label} /></SettingsRow>
				<SettingsRow label={t("mobile.address")}><Input aria-label={t("mobile.address")} className="w-80 max-w-full" disabled={busy} inputMode="url" onChange={(event) => setUrl(event.target.value)} placeholder={t("remote.addressPlaceholder")} required value={url} /></SettingsRow>
				<SettingsRow label={t("remote.connectionPassword")}><Input aria-label={t("remote.connectionPassword")} autoComplete="off" className="w-80 max-w-full" disabled={busy} onChange={(event) => setPassword(event.target.value)} placeholder={editing?.hostId ? t("remote.keepPassword") : undefined} ref={passwordRef} required={!editing?.hostId} type="password" value={password} /></SettingsRow>
				{formError ? <p className="px-3 text-xs text-error" role="alert">{formError}</p> : null}
				<div className="flex justify-end gap-2 px-3 pt-1">
					{editing ? <Button disabled={busy} onClick={resetForm} size="sm" type="button" variant="outline">{t("confirm.cancel")}</Button> : null}
					<Button loading={busy} loadingLabel={t("remote.saving")} disabled={!label.trim() || !url.trim() || (!editing?.hostId && !password)} size="sm" type="submit">{editing ? t("remote.saveHost") : t("remote.addHost")}</Button>
				</div>
			</form>
		</SettingsSection>

		<ConfirmDialog
			confirmLabel={t("shell.update")}
			description={t("remote.updateAppDescription")}
			onConfirm={() => {
				if (confirmingUpdate) void startHostUpdate(confirmingUpdate.url, confirmingUpdate.version);
				setConfirmingUpdate(null);
			}}
			onOpenChange={(open) => { if (!open) setConfirmingUpdate(null); }}
			open={confirmingUpdate !== null}
			title={t("remote.updateAppTitle", { label: confirmingUpdate?.label, version: confirmingUpdate?.version })}
		/>
		<ConfirmDialog
			confirmLabel={t("remote.replace")}
			description={<>
				<span className="block break-all">{t("remote.replaceSaved", { url: replacing?.url })}</span>
				<span className="block break-all">{t("remote.replaceNew", { url: replacing?.nextUrl })}</span>
				<span className="mt-2 block">{t("remote.replaceHint", { label: replacing?.label })}{replacing?.lent ? ` ${t("remote.replaceStopsLend")}` : ""}</span>
			</>}
			initialFocus="cancel"
			onConfirm={() => {
				setReplacing(null);
				void save(replacing?.url);
			}}
			onOpenChange={(open) => { if (!open) setReplacing(null); }}
			open={replacing !== null}
			title={t("remote.replaceTitle", { label: replacing?.label })}
		/>
		<ConfirmDialog
			busy={removeBusy}
			confirmLabel={t("shell.remove")}
			description={confirmingRemoval?.hostId && cloudBaseUrl ? t("remote.removeAccountDescription", { label: confirmingRemoval.label }) : t("remote.removeDescription")}
			destructive
			error={removeError || null}
			onConfirm={() => void remove()}
			onOpenChange={(open) => { if (!open && !removeBusy) setConfirmingRemoval(null); }}
			open={confirmingRemoval !== null}
			title={t("remote.removeTitle", { label: confirmingRemoval?.label })}
		/>
	</>;
}
