import { AoError } from "../../../../../packages/shared/telemetry/ao-error";
import { RefreshCw } from "@/components/app-icons";
import { useCallback, useEffect, useId, useState } from "react";
import { useTranslation } from "react-i18next";
import { aoBridge } from "../../lib/bridge";
import { endSwitchLink, fetchDecisionPeers, rememberSwitchLink, startSwitchLink, type DecisionPeer } from "../../lib/decision-sync";
import { Switch } from "../ui/switch";
import { SettingsRow } from "./SettingsRow";

/**
 * The "Sync decisions" switch for one saved host. Turning it on links the host
 * with the credential already saved for it; the renderer never sees that
 * credential or the sync token.
 */
export function DecisionSyncRow({ host, peers, onChanged }: {
	host: { hostId: string; label: string; url: string };
	peers: DecisionPeer[] | undefined;
	onChanged: () => void;
}) {
	const { t } = useTranslation();
	const [busy, setBusy] = useState(false);
	const [error, setError] = useState("");
	const [warnings, setWarnings] = useState<string[]>([]);
	const peer = peers?.find((item) => item.hostId === host.hostId);
	const linked = peer?.direction === "outbound";
	const notEncrypted = linked && peer?.unencrypted === true;
	const notEncryptedId = useId();
	const toggle = async (next: boolean) => {
		setBusy(true);
		setError("");
		setWarnings([]);
		// Set before the call: its sync event can arrive first.
		if (next) startSwitchLink(host.hostId);
		try {
			const result = await aoBridge.remotes.setDecisionSync(host.url, next);
			if (!result.ok) throw new AoError("DECISION_SYNC_CHANGE_FAILED", result.code);
			setWarnings(result.warnings.map((warning) => `ao://decisions/${warning.callId}`));
			onChanged();
			if (next) await rememberSwitchLink(host.hostId);
		} catch {
			setError(t("settings.remoteHosts.syncFailed"));
		} finally {
			if (next) endSwitchLink(host.hostId);
			setBusy(false);
		}
	};
	const description = !host.hostId
		? t("settings.remoteHosts.syncNeedsHostId")
		: peer ? t(`decisions.peerState.${peer.state}`) : undefined;
	return (
		<>
			<SettingsRow icon={RefreshCw} label={t("settings.remoteHosts.syncDecisions")} description={description}>
				<Switch
					aria-label={`${t("settings.remoteHosts.syncDecisions")} · ${host.label}`}
					checked={linked}
					aria-describedby={notEncrypted ? notEncryptedId : undefined}
					disabled={!host.hostId || busy || peers === undefined}
					onCheckedChange={(next) => void toggle(next)}
				/>
			</SettingsRow>
			{notEncrypted ? <p id={notEncryptedId} className="px-3 py-1 text-xs text-status-in-review-text">{t("settings.remoteHosts.notEncrypted")}</p> : null}
			{error ? <p className="px-3 py-1 text-xs text-error" role="alert">{error}</p> : null}
			{warnings.length > 0 ? (
				<div className="px-3 py-1 text-xs text-status-in-review-text" role="status">
					<p>{t("settings.remoteHosts.syncWarnings")}</p>
					<ul className="mt-1 flex flex-col gap-0.5 font-mono">{warnings.map((link) => <li key={link}>{link}</li>)}</ul>
				</div>
			) : null}
		</>
	);
}

/** Loads the peer list once per Settings view and on demand. */
export function useDecisionPeers() {
	const [peers, setPeers] = useState<DecisionPeer[] | undefined>(undefined);
	const reload = useCallback(() => {
		fetchDecisionPeers().then(setPeers, () => setPeers([]));
	}, []);
	useEffect(() => { reload(); }, [reload]);
	return { peers, reload };
}
