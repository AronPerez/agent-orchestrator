import { useTranslation } from "react-i18next";
import { Users } from "../app-icons";
import { ComposerMenuRow } from "../chat/TurnSettingsBar";

/** The composer's + menu row that turns Swarm mode on and off, the same on New task and in a chat. */
export function StartSwarmMenuItem({ on, disabled, onSelect }: { on: boolean; disabled: boolean; onSelect: () => void }) {
	const { t } = useTranslation();
	return (
		<ComposerMenuRow
			icon={Users}
			title={t("swarm.start")}
			description={t(on ? "swarm.turnOff" : "swarm.turnOn")}
			checked={on}
			disabled={disabled}
			onSelect={onSelect}
		/>
	);
}
