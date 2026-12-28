import { useRef, useState } from "react";
import { Platform } from "react-native";
import { fleetManagerChoices } from "../../product-ui/src/fleet-teams";
import { ComposerSearchField } from "./chat/ComposerSearchField";
import { allLiveOrchestrators, mobileFleetNames, mobileFleetSessions, mobileFleetStateLabel, type MobileFleetSession } from "./fleet-tree-model";
import { haptics } from "./haptics";
import { hostedRowKey, type HostedOrchestrator, type HostedSession } from "./hostedRows";
import { NativePickerList } from "./NativePickerList";
import type { ManagerChoice } from "./sheetResult";
import { useTheme } from "./ThemeProvider";
import { SheetHeader } from "./ui";

/** Picks who a session reports to. iOS titles the sheet, and holds its search, in the native bar. */
export function ManagerPickerSheet({ sessionId, sessions, orchestrators, onClose, onSelect, refreshing, onRefresh }: {
	sessionId: string;
	/** Every session of its project on its computer, with the closed ones that are known. */
	sessions: readonly HostedSession[];
	orchestrators: readonly HostedOrchestrator[];
	/** Dismisses the sheet route. */
	onClose(): void;
	onSelect(choice: ManagerChoice): void;
	refreshing: boolean;
	onRefresh(): Promise<void>;
}) {
	const theme = useTheme();
	const [query, setQuery] = useState("");
	const leads = allLiveOrchestrators(orchestrators);
	const rows = mobileFleetSessions(sessions, leads);
	const names = mobileFleetNames(sessions, leads);
	const { managerId, choices, comingAlong } = fleetManagerChoices(sessionId, rows);
	const moved = rows.find((row) => row.id === sessionId);
	const words = query.toLowerCase().split(/\s+/).filter(Boolean);
	// Titles the rows rather than the sheet: iOS lays the bar with its search over anything above the list.
	const section = [
		moved?.title,
		comingAlong ? `${comingAlong} ${comingAlong === 1 ? "session comes" : "sessions come"} along` : undefined,
	].filter(Boolean).join(" · ");
	// An orchestrator without a title of its own is titled by its ID.
	const titleOf = ({ id, kind, title }: MobileFleetSession) => kind === "orchestrator" && title === id ? "Orchestrator" : title;
	const options = choices.map(({ session, manages }) => {
		const title = titleOf(session);
		const sameTitle = choices.some((other) => other.session !== session && titleOf(other.session) === title);
		return {
			id: session.id,
			section,
			title,
			detail: [
				session.kind === "orchestrator" ? undefined : manages ? "Manager" : "Worker",
				mobileFleetStateLabel(session, theme),
				sameTitle ? session.id : undefined,
			].filter(Boolean).join(" · "),
		};
	}).filter(({ id, title, detail }) => {
		const text = [title, id, detail].join("\n").toLowerCase();
		return words.every((word) => text.includes(word));
	});
	/** The sheet still takes taps while it closes. */
	const closing = useRef(false);
	const choose = (id: string) => {
		if (closing.current) return;
		closing.current = true;
		haptics.select();
		onClose();
		const chosen = rows.find((row) => row.id === id);
		if (!chosen || id === managerId) return;
		const startedIt = moved?.source.parentSessionId === id && !moved.source.parentHostId;
		onSelect({ managerSessionId: startedIt ? null : id, name: names.get(hostedRowKey(chosen.hostId, id))!.full });
	};
	return (
		<NativePickerList
			header={<>
				{Platform.OS === "ios" ? null : <SheetHeader title="Change manager" />}
				<ComposerSearchField initialQuery="" placeholder="Search workers" onQuery={setQuery} />
			</>}
			empty="No matches"
			options={options}
			selected={managerId ?? ""}
			onSelect={choose}
			refreshing={refreshing}
			onRefresh={onRefresh}
		/>
	);
}
