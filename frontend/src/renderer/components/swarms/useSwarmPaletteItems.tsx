import { useNavigate } from "@tanstack/react-router";
import { useMemo } from "react";
import { useTranslation } from "react-i18next";
import { swarmEntryKey, useSwarmList, useSwarmSessions } from "../../hooks/useSwarms";
import { SEARCH_GROUP_ROWS, type CommandItem } from "../../lib/command-palette";
import { FileText, Users } from "../app-icons";
import { attachmentName } from "../chat/messageAttachments";
import { ownWorkers, swarmGoalText, swarmLead, swarmRowTime } from "./swarm-history";
import { useSwarmListStore } from "./swarm-list-store";
import { SwarmStandingLabel } from "./SwarmStandingLabel";
import { openSwarmRecord, useSwarmRows } from "./SwarmRows";

const RECENT_SWARMS = 5;

/**
 * The palette's swarms: the latest ones before a query, then those the service
 * finds by goal, reply, project, worker, file or PR title. A file's name leads
 * its row. None where the service keeps no swarm list. `searchAll` leads to the
 * Swarms page once there are more than the palette shows before a query.
 */
export function useSwarmPaletteItems({ enabled, query }: { enabled: boolean; query: string }): { rows: CommandItem[]; searchAll?: CommandItem } {
	const { t, i18n } = useTranslation();
	const navigate = useNavigate();
	const { projectName } = useSwarmSessions();
	const list = useSwarmList({ filter: "all", search: query, everything: false, projectName, enabled });
	const { waiting, running, past } = useSwarmRows(list);
	const rows = [...waiting, ...running, ...past];
	// The rows are built anew on every render; this says when they changed, so
	// that the palette regroups only then.
	const stamp = rows.map((row) => `${row.entry.swarm.id}:${row.standing}:${row.project}:${row.question ?? ""}`).join();

	const items = useMemo((): CommandItem[] => {
		if (!enabled) return [];
		const wanted = query.trim().toLowerCase();
		const found = rows
			.sort((a, b) => Date.parse(b.entry.swarm.requestedAt) - Date.parse(a.entry.swarm.requestedAt))
			.map((row) => {
				const paths = wanted ? ownWorkers(row.entry.swarm).flatMap((worker) => worker.files ?? []) : [];
				return { ...row, file: paths.map(attachmentName).find((name) => name.toLowerCase().includes(wanted)) };
			})
			.sort((a, b) => Number(Boolean(b.file)) - Number(Boolean(a.file)));
		// Rows kept while a query is on its way answer an earlier one: no more of them.
		return found.slice(0, wanted && !list.stale ? SEARCH_GROUP_ROWS : RECENT_SWARMS).map(({ entry, standing, project, question, file }): CommandItem => {
			const { swarm, hostId } = entry;
			const meta = [project, swarmRowTime(swarm.requestedAt, new Date(), i18n.language, t), file ? swarmGoalText(swarm) : swarmLead(swarm, question, t)];
			const Icon = file ? FileText : Users;
			return {
				id: `swarm:${swarmEntryKey(swarm.id, hostId)}`,
				group: "swarms",
				title: file ?? swarmGoalText(swarm),
				snippet: { text: meta.filter(Boolean).join(" · "), highlights: [] },
				icon: <Icon aria-hidden="true" />,
				// The row's other parts sit at the top; the state is centred on both lines.
				trailing: (
					<span className="flex shrink-0 self-center">
						<SwarmStandingLabel standing={standing} />
					</span>
				),
				// Rows kept from an earlier query may not match what is typed now.
				disabled: list.stale,
				contentMatch: true,
				action: {
					kind: "run",
					run: () => {
						useSwarmListStore.setState({ openedSearch: query.trim() });
						openSwarmRecord(navigate, entry, "search");
					},
				},
			};
		});
		// eslint-disable-next-line react-hooks/exhaustive-deps -- `stamp` stands for the rows.
	}, [enabled, query, list.open, list.ended, list.stale, stamp, navigate, t, i18n.language]);

	const offered = enabled && query.trim() === "" && list.open.length + list.endedTotal > RECENT_SWARMS;
	const searchAll = useMemo(
		(): CommandItem | undefined =>
			offered
				? { id: "global-swarms", group: "global", title: t("swarms.searchAll"), icon: <Users aria-hidden="true" />, action: { kind: "navigate", target: { to: "/swarms" } } }
				: undefined,
		[offered, t],
	);
	return { rows: items, searchAll };
}
