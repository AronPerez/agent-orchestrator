import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useTranslation } from "react-i18next";
import { Globe, Loader2, LogOut, MoreHorizontal, Pencil, Plus, RefreshCw, Search, Terminal, Trash2 } from "@/components/app-icons";
import {
	classifyConnectorError,
	HOST_OUTDATED_CODE,
	connectorKeyFrom,
	connectorsApi,
	connectorsQueryKeyForHost,
	useConnectors,
	useRemoveConnector,
	useSignOutConnector,
	useTestConnector,
	useUpdateConnector,
	type Connector,
} from "../../hooks/useConnectors";
import { useConnectedHosts } from "../../hooks/useHostConnection";
import type { RemoteHost } from "../../hooks/useRemoteHosts";
import { labelForHost } from "../../lib/host-clients";
import { hostErrorCode } from "../../lib/host-error";
import { LOCAL_HOST } from "../../lib/hosts";
import { useShellMaybe } from "../../lib/shell-context";
import { ConfirmDialog } from "../ConfirmDialog";
import { HostStatusNotice } from "../HostStatusNotice";
import { EmptyState } from "../EmptyState";
import { Button } from "../ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "../ui/dropdown-menu";
import { Switch } from "../ui/switch";
import { connectorPresets, connectorShelves, type ConnectorPreset } from "./connectorCatalog";
import { ConnectorDialog } from "./ConnectorDialog";
import { ConnectorIcon } from "./ConnectorIcon";
import { ConnectorSignInDialog } from "./ConnectorSignInDialog";
import { SettingsOptionMenu } from "./SettingsOptionMenu";
import { SettingsRow } from "./SettingsRow";
import { SettingsSection } from "./SettingsSection";

const NO_HOSTS: RemoteHost[] = [];

const stepKeys = {
	reach: "settings.connectors.status.reach",
	start: "settings.connectors.status.start",
	"sign-in": "settings.connectors.status.signIn",
	initialize: "settings.connectors.status.initialize",
	"list tools": "settings.connectors.status.listTools",
} as const;

export function connectorTarget(connector: Pick<Connector, "transport" | "url" | "command" | "args">): string {
	if (connector.transport === "http") return (connector.url ?? "").replace(/^https?:\/\//, "");
	return [connector.command, ...connector.args].filter(Boolean).join(" ");
}

export function needsSignIn(connector: Pick<Connector, "auth" | "signedIn" | "status" | "transport">): boolean {
	return connector.transport === "http" && connector.auth === "oauth" && (connector.status === "needs_signin" || (!connector.signedIn && connector.status === "unchecked"));
}

export function ConnectorsSection({ titleHidden, hostId }: { titleHidden?: boolean; hostId?: string }) {
	const { t } = useTranslation();
	const queryClient = useQueryClient();
	const savedHosts = useShellMaybe()?.remoteHosts ?? NO_HOSTS;
	const connectedHosts = useConnectedHosts();
	// One host at a time, as in Settings → Agents: this computer, or a connected host.
	const [selectedHostId, setSelectedHostId] = useState(hostId ?? LOCAL_HOST);
	useEffect(() => setSelectedHostId(hostId ?? LOCAL_HOST), [hostId]);
	const remote = selectedHostId === LOCAL_HOST ? undefined : selectedHostId;
	const remoteOffline = remote !== undefined && !connectedHosts.includes(remote);
	const savedHost = savedHosts.find((host) => host.hostId === remote);
	const hostName = remote === undefined ? t("settings.connectors.thisComputer") : savedHost?.label ?? labelForHost(remote) ?? remote;
	const query = useConnectors(remote);
	const readFailure = remote !== undefined && query.isError;
	// A host that cannot be read now may have changed: show what was last read, and change nothing.
	const writesBlocked = remote !== undefined && (remoteOffline || readFailure);
	const [editing, setEditing] = useState<Connector | ConnectorPreset | "new" | null>(null);
	const [search, setSearch] = useState("");
	const [signingIn, setSigningIn] = useState<Connector | null>(null);
	const [removing, setRemoving] = useState<Connector | null>(null);
	const [signingOut, setSigningOut] = useState<Connector | null>(null);
	const update = useUpdateConnector();
	const test = useTestConnector();
	const signOut = useSignOutConnector();
	const removal = useRemoveConnector();
	const { reset: resetUpdate } = update;
	const { reset: resetTest } = test;
	const { reset: resetSignOut } = signOut;
	const { reset: resetRemoval } = removal;
	useEffect(() => {
		setEditing(null);
		setSigningIn(null);
		setRemoving(null);
		setSigningOut(null);
		// A change that failed on another host is not this host's to report.
		resetUpdate();
		resetTest();
		resetSignOut();
		resetRemoval();
	}, [selectedHostId, resetUpdate, resetTest, resetSignOut, resetRemoval]);
	const refresh = () => queryClient.invalidateQueries({ queryKey: connectorsQueryKeyForHost(remote) });

	// Only a change started for the host shown speaks here, so a failure on one host is never worded with another's name.
	const actions = [update, test, signOut, removal].filter((action) => action.variables?.hostId === remote);
	const busyId = actions.find((action) => action.isPending)?.variables?.id ?? null;
	const actionError = actions.find((action) => action.error)?.error ?? null;
	const removalError = removing && actions.includes(removal) ? removal.error : null;
	const signOutError = signingOut && actions.includes(signOut) ? signOut.error : null;
	const failureText = (error: Error) => {
		const kind = classifyConnectorError(error);
		if (remote !== undefined && kind === "offline") return t("settings.connectors.host.writeOffline", { host: hostName });
		if (remote !== undefined && kind === "unauthorized") return t("settings.connectors.host.writeUnauthorized", { host: hostName });
		return error.message;
	};
	const settled = { onSettled: () => void refresh() };
	const all = query.data ?? [];
	const words = search.trim().toLowerCase();
	const matches = (...texts: (string | undefined)[]) => !words || texts.some((text) => text?.toLowerCase().includes(words));
	const connectors = all.filter((connector) => matches(connector.name, connector.key, connector.url, connector.command));
	const taken = new Set(all.flatMap((connector) => [connector.key, connector.presetId ?? ""]));
	const offered = query.data === undefined ? [] : connectorPresets.filter((preset) =>
		!taken.has(preset.id) && !taken.has(connectorKeyFrom(preset.name)) && matches(preset.name, preset.url, t(`settings.connectors.catalog.${preset.id}`)));
	const statusLine = (connector: Connector) => {
		if (!connector.enabled) return t("settings.connectors.status.off");
		if (needsSignIn(connector)) return t("settings.connectors.status.needsSignIn");
		if (connector.status === "needs_signin") return t("settings.connectors.status.signIn");
		if (connector.status === "connected") {
			return `${t("settings.connectors.status.connected")} · ${t("settings.connectors.status.tools", { count: connector.tools.length })}`;
		}
		if (connector.status === "unavailable") {
			const step = connector.statusDetail?.step as keyof typeof stepKeys | undefined;
			return step && stepKeys[step] ? t(stepKeys[step]) : t("settings.connectors.status.unavailable");
		}
		return t("settings.connectors.status.unchecked");
	};

	const hostOptions = [
		{ value: LOCAL_HOST, label: t("settings.connectors.thisComputer") },
		...connectedHosts.map((id) => ({ value: id, label: savedHosts.find((host) => host.hostId === id)?.label ?? labelForHost(id) ?? id })),
		...(remoteOffline && remote !== undefined ? [{ value: remote, label: hostName }] : []),
	];
	const hostMenu = connectedHosts.length > 0 || remoteOffline ? (
		<SettingsOptionMenu aria-label={t("remote.host")} value={selectedHostId} options={hostOptions} onChange={setSelectedHostId} triggerClassName="w-fit max-w-full" />
	) : null;
	const readKind = query.error ? classifyConnectorError(query.error) : undefined;
	const hostNotice = remote !== undefined && (remoteOffline || readFailure) ? (
		<HostStatusNotice
			label={hostName}
			saved={savedHost}
			kind={readKind === "onHostOnly" ? "other" : readKind}
			updatedAt={query.dataUpdatedAt}
			unsupportedText={t(hostErrorCode(query.error) === HOST_OUTDATED_CODE ? "settings.connectors.host.outdated" : "settings.connectors.host.unsupported", { host: hostName })}
			failedText={t("settings.connectors.host.loadFailed", { host: hostName })}
		/>
	) : null;
	// A host that was never read and cannot be now has nothing to list; its notice says why.
	const unreadable = remote !== undefined && query.data === undefined && (remoteOffline || readFailure);

	return (
		<>
			<SettingsSection
				title={t("settings.connectors")}
				titleHidden={titleHidden}
				sectionId="connectors"
				grouped
				toolbar={(
					<div className="flex shrink-0 flex-col pb-3">
						<div className="flex items-center gap-2">
							<label className="field-edge-focus-within flex h-9! min-w-0 flex-1 items-center gap-2 rounded-md border border-(--color-border-settings-input) bg-(--color-bg-settings-input) px-3">
								<Search aria-hidden="true" className="size-icon-md shrink-0 text-settings-muted" />
								<input
									aria-label={t("settings.connectors.search")}
									className="min-w-0 flex-1 bg-transparent text-sm text-settings-label outline-none placeholder:text-settings-muted"
									placeholder={t("settings.connectors.search")}
									value={search}
									onChange={(event) => setSearch(event.target.value)}
								/>
							</label>
							{hostMenu}
						</div>
						{hostNotice ? <div className="pt-2">{hostNotice}</div> : null}
					</div>
				)}
				action={(
					<Button type="button" variant="ghost" size="sm" disabled={writesBlocked} onClick={() => setEditing("new")}>
						<Plus aria-hidden="true" />
						{t("settings.connectors.add")}
					</Button>
				)}
			>
				{query.isLoading ? (
					<div className="settings-row-bar text-caption text-settings-muted">
						<span className="flex items-center gap-2"><Loader2 className="size-icon-xs animate-spin" aria-hidden="true" /> {t("settings.connectors.loading")}</span>
					</div>
				) : query.error && query.data === undefined && remote === undefined ? (
					<div className="settings-row-bar text-caption text-error" role="alert">{query.error.message}</div>
				) : unreadable ? null : connectors.length === 0 ? (
					all.length === 0 ? (
						<EmptyState className="px-6 py-8" scene="connectors" size="panel" title={t("settings.connectors.empty")} />
					) : (
						<div className="settings-row-bar text-caption text-settings-muted">{t("settings.connectors.noMatch")}</div>
					)
				) : (
					<div role="list" className="divide-y divide-border">
						{connectors.map((connector) => {
							const failed = connector.enabled && connector.status === "unavailable";
							const preset = connectorPresets.find((one) => one.id === connector.presetId || (connector.transport === "http" && one.url === connector.url));
							const tone = failed ? "text-error" : connector.enabled && (needsSignIn(connector) || connector.status === "needs_signin") ? "text-warning" : undefined;
							// A command runs on its own machine, and the host refuses to start or test one for another machine.
							const hostCommand = remote !== undefined && connector.transport === "stdio";
							const locked = writesBlocked || busyId === connector.id;
							return (
								<SettingsRow
									key={connector.id}
									role="listitem"
									data-connector={connector.key}
									icon={preset ? undefined : connector.transport === "http" ? Globe : Terminal}
									leading={preset ? <ConnectorIcon presetId={preset.id} name={connector.name} /> : undefined}
									label={connector.name}
									description={(
										<>
											<span className="break-all font-mono text-xs">{connectorTarget(connector)}</span>
											<span className={tone} title={failed ? connector.statusDetail?.error : undefined}>{` · ${statusLine(connector)}`}</span>
											{hostCommand ? <span className="block">{t("settings.connectors.host.command", { host: hostName })}</span> : null}
										</>
									)}
								>
									<div className="flex items-center gap-2">
									{needsSignIn(connector) && connector.enabled && !hostCommand ? (
										<Button type="button" variant="secondary" size="sm" className="mr-1.5" disabled={writesBlocked} onClick={() => setSigningIn(connector)}>
											{t("settings.connectors.signIn")}
										</Button>
									) : null}
									<Switch
										aria-label={t("settings.connectors.enabledAria", { name: connector.name })}
										checked={connector.enabled}
										disabled={locked || (hostCommand && !connector.enabled)}
										onCheckedChange={(enabled) => update.mutate({ hostId: remote, id: connector.id, body: { enabled } }, settled)}
									/>
									{hostCommand ? <span aria-hidden="true" className="size-control-form shrink-0" /> : (
										<DropdownMenu>
											<DropdownMenuTrigger asChild>
												<Button type="button" variant="quiet" size="icon" className="shrink-0" aria-label={t("settings.connectors.actions", { name: connector.name })} disabled={writesBlocked}>
													{busyId === connector.id ? <Loader2 className="size-icon-md animate-spin" aria-hidden="true" /> : <MoreHorizontal className="size-icon-md" aria-hidden="true" />}
												</Button>
											</DropdownMenuTrigger>
											<DropdownMenuContent align="end" className="min-w-40">
												<DropdownMenuItem onSelect={() => test.mutate({ hostId: remote, id: connector.id }, settled)}>
													<RefreshCw aria-hidden="true" />
													{t("settings.connectors.test")}
												</DropdownMenuItem>
												<DropdownMenuItem onSelect={() => setEditing(connector)}>
													<Pencil aria-hidden="true" />
													{t("settings.connectors.edit")}
												</DropdownMenuItem>
												{connector.signedIn ? (
													<DropdownMenuItem onSelect={() => (remote === undefined ? signOut.mutate({ id: connector.id }, settled) : setSigningOut(connector))}>
														<LogOut aria-hidden="true" />
														{t("settings.connectors.signOut")}
													</DropdownMenuItem>
												) : null}
												<DropdownMenuSeparator />
												<DropdownMenuItem
													className="text-destructive focus:text-destructive [&_svg]:text-destructive focus:[&_svg]:text-destructive"
													onSelect={() => setRemoving(connector)}
												>
													<Trash2 aria-hidden="true" />
													{t("settings.connectors.remove")}
												</DropdownMenuItem>
											</DropdownMenuContent>
										</DropdownMenu>
									)}
									</div>
								</SettingsRow>
							);
						})}
					</div>
				)}
				{actionError && !removing && !signingOut ? <div className="settings-row-bar text-caption text-error" role="alert">{failureText(actionError)}</div> : null}
			</SettingsSection>
			<p className="px-(--settings-row-inset) text-control leading-4 text-settings-muted">{remote === undefined ? t("settings.connectors.note") : t("settings.connectors.host.note", { host: hostName })}</p>
			{writesBlocked ? null : connectorShelves.map((shelf) => {
				const presets = offered.filter((preset) => preset.shelf === shelf);
				if (presets.length === 0) return null;
				return (
					<SettingsSection key={shelf} title={t(`settings.connectors.shelf.${shelf}`)} grouped>
						<div role="list" aria-label={t(`settings.connectors.shelf.${shelf}`)} className="divide-y divide-border">
							{presets.map((preset) => (
								<SettingsRow
									key={preset.id}
									role="listitem"
									data-connector-preset={preset.id}
									leading={<ConnectorIcon presetId={preset.id} name={preset.name} />}
									label={preset.name}
									description={t(`settings.connectors.catalog.${preset.id}`)}
								>
									<Button type="button" variant="ghost" size="sm" aria-label={t("settings.connectors.catalogAddAria", { name: preset.name })} onClick={() => setEditing(preset)}>
										<Plus aria-hidden="true" />
										{t("settings.connectors.catalogAdd")}
									</Button>
								</SettingsRow>
							))}
						</div>
					</SettingsSection>
				);
			})}
			{editing ? (
				<ConnectorDialog
					connector={editing !== "new" && "key" in editing ? editing : undefined}
					preset={editing !== "new" && "shelf" in editing ? editing : undefined}
					hostId={remote}
					hostName={remote === undefined ? undefined : hostName}
					onClose={() => setEditing(null)}
					onSaved={(saved) => {
						setEditing(null);
						void refresh();
						const first = saved[0];
						if (saved.length === 1 && first && needsSignIn(first)) setSigningIn(first);
						else void Promise.allSettled(saved.map((connector) => connectorsApi.test(connector.id, remote))).then(refresh);
					}}
				/>
			) : null}
			{signingIn ? (
				<ConnectorSignInDialog
					connector={all.find((connector) => connector.id === signingIn.id) ?? signingIn}
					hostId={remote}
					hostName={remote === undefined ? undefined : hostName}
					onClose={() => {
						setSigningIn(null);
						void refresh();
					}}
				/>
			) : null}
			<ConfirmDialog
				open={removing !== null}
				title={remote === undefined ? t("settings.connectors.removeTitle", { name: removing?.name ?? "" }) : t("settings.connectors.host.removeTitle", { name: removing?.name ?? "", host: hostName })}
				description={t("settings.connectors.removeBody")}
				confirmLabel={t("settings.connectors.remove")}
				destructive
				busy={removal.isPending}
				error={removalError ? failureText(removalError) : null}
				onConfirm={() => {
					if (removing) removal.mutate({ hostId: remote, id: removing.id }, { onSuccess: () => setRemoving(null), ...settled });
				}}
				onOpenChange={(open) => {
					if (!open) setRemoving(null);
				}}
			/>
			<ConfirmDialog
				open={signingOut !== null}
				title={t("settings.connectors.host.signOutTitle", { name: signingOut?.name ?? "", host: hostName })}
				description={t("settings.connectors.host.signOutBody", { host: hostName })}
				confirmLabel={t("settings.connectors.signOut")}
				busy={signOut.isPending}
				error={signOutError ? failureText(signOutError) : null}
				onConfirm={() => {
					if (signingOut) signOut.mutate({ hostId: remote, id: signingOut.id }, { onSuccess: () => setSigningOut(null), ...settled });
				}}
				onOpenChange={(open) => {
					if (!open) setSigningOut(null);
				}}
			/>
		</>
	);
}
