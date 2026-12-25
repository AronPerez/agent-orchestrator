import { useTranslation } from "react-i18next";
import { Users } from "../app-icons";
import { ComposerMenuRow } from "../chat/TurnSettingsBar";

/** The composer's + menu row for a swarm, the same on New task and in a chat. */
export function StartSwarmMenuItem({ running, onSelect }: { running: boolean; onSelect: () => void }) {
	const { t } = useTranslation();
	return (
		<ComposerMenuRow
			icon={Users}
			title={t(running ? "swarm.view" : "swarm.start")}
			description={t(running ? "swarm.viewNote" : "swarm.startNote")}
			onSelect={onSelect}
		/>
	);
}
