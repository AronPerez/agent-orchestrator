import { useTranslation } from "react-i18next";
import { Users } from "../app-icons";
import { ComposerMenuRow } from "../chat/TurnSettingsBar";

/** The composer's + menu row that turns Swarm mode on and off, the same on New task and in a chat. */
export function StartSwarmMenuItem({ on, disabled, reason, onSelect }: {
	on: boolean;
	disabled: boolean;
	/** Why it cannot be chosen, said in place of what it does. */
	reason?: string;
	onSelect: () => void;
}) {
	const { t } = useTranslation();
	return (
		<ComposerMenuRow
			icon={Users}
			title={t("swarm.start")}
			description={reason ?? t(on ? "swarm.turnOff" : "swarm.turnOn")}
			checked={on}
			disabled={disabled}
			onSelect={onSelect}
		/>
	);
}
