import { useId } from "react";
import { useTranslation } from "react-i18next";
import { useDecisionAppearance } from "../../stores/decision-appearance-store";
import { Switch } from "../ui/switch";
import { SettingsRow } from "./SettingsRow";

export function DecisionRecommendationRow() {
	const { t } = useTranslation();
	const label = t("settings.decisionSparkle");
	const descriptionId = useId();
	const { sparkle, saveFailed, setSparkle } = useDecisionAppearance();
	return (
		<SettingsRow
			label={label}
			description={
				<span id={descriptionId}>
					{t("settings.decisionSparkle.description", { label: t("decisionInbox.recommended") })}
					{saveFailed ? <span className="block text-destructive" role="alert">{t("settings.decisionSparkle.saveFailed")}</span> : null}
				</span>
			}
		>
			<span className="inline-flex rounded-full has-focus-visible:outline-2 has-focus-visible:outline-offset-2 has-focus-visible:outline-ring">
				<Switch aria-label={label} aria-describedby={descriptionId} checked={sparkle} onCheckedChange={setSparkle} />
			</span>
		</SettingsRow>
	);
}
