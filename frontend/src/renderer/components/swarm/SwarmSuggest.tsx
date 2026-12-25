import { useEffect, useRef } from "react";
import { useTranslation } from "react-i18next";
import { useProjectSettingsQuery } from "../../hooks/useProjectSettingsQuery";
import { useLatestCallback } from "../../hooks/useStable";
import { LoaderCircle, WandSparkles } from "../app-icons";
import { Button } from "../ui/button";
import { useSwarmStore, type SwarmWorker } from "./swarm-request";
import { disarmSuggestions, stopSuggesting, SUGGEST_AFTER_MS, suggestionGoal, suggestWorkers, useSuggestionStore } from "./worker-suggestions";

const NO_WORKERS: SwarmWorker[] = [];

/**
 * The suggestion control beside Add worker. It also starts the run a turn-on of
 * Swarm gets by itself, so it is mounted exactly while there is a box to read.
 */
export function SwarmSuggest({ draftId, hostId, projectId, limited, editingRow, onDone }: {
	draftId: string;
	hostId?: string;
	projectId: string;
	/** The orchestrator is at its usage limit. */
	limited: boolean;
	/** The worker row being written in, or -1. */
	editingRow: () => number;
	/** Back to the goal, when the control goes while it has the focus. */
	onDone: () => void;
}) {
	const { t } = useTranslation();
	// Only a service that can be asked, for this project, says so.
	const offered = Boolean(useProjectSettingsQuery(projectId, hostId).query.data?.workerSuggestions);
	const workers = useSwarmStore((state) => state.workers[draftId]) ?? NO_WORKERS;
	const suggestedFor = useSwarmStore((state) => state.suggestedFor[draftId]);
	const text = useSuggestionStore((state) => state.texts[draftId]) ?? "";
	const armed = useSuggestionStore((state) => Boolean(state.armed[draftId]));
	const running = useSuggestionStore((state) => Boolean(state.running[draftId]));
	const ended = useSuggestionStore((state) => Boolean(state.ended[draftId]));
	const refused = useSuggestionStore((state) => state.failures[draftId]?.code === "CHAT_USAGE_LIMITED");
	const landed = useSuggestionStore((state) => state.landed[draftId]);
	const button = useRef<HTMLButtonElement>(null);

	const goal = suggestionGoal(text);
	// Rows added or edited by hand leave the next run to the button.
	const own = workers.some((worker) => !worker.suggested);
	const usable = offered && !limited && !refused;
	const coming = usable && armed && !own && goal !== "";

	const run = useLatestCallback(() => void suggestWorkers(draftId, {
		hostId,
		projectId,
		editingRow,
		// The control goes once the rows are in, so its focus is handed back first.
		onLanding: () => {
			if (button.current && document.activeElement === button.current) onDone();
		},
	}));
	useEffect(() => {
		if (armed && own) disarmSuggestions(draftId);
	}, [armed, own, draftId]);
	useEffect(() => {
		if (!coming) return;
		const timer = window.setTimeout(run, SUGGEST_AFTER_MS);
		return () => window.clearTimeout(timer);
		// The text, so that every key starts the wait over.
	}, [coming, text, draftId, run]);

	// Nothing shows ahead of a run by itself, nor over rows that still fit the goal.
	const shown = usable && (running || (goal !== "" && !coming && (workers.length === 0 || ended || suggestedFor !== goal)));
	const again = suggestedFor !== undefined && workers.length > 0;
	return (
		<>
			<span className="sr-only" role="status">{landed ? t("chat.background.workers", { count: landed }) : ""}</span>
			{shown ? (
				<Button ref={button} type="button" variant="quiet" size="sm" onClick={running ? () => stopSuggesting(draftId) : run}>
					{running ? <LoaderCircle aria-hidden="true" className="size-icon-sm animate-spin" /> : <WandSparkles aria-hidden="true" className="size-icon-sm" />}
					{running ? t("swarm.stopSuggesting") : again ? t("swarm.suggestAgain") : t("swarm.suggestWorkers")}
				</Button>
			) : null}
		</>
	);
}
