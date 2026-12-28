import { Fragment, type ReactNode, type Ref } from "react";
import { useFleetListEntries, type FleetListEvents } from "../hooks/useFleetListEntries";
import { cn } from "../lib/utils";
import type { FleetCanvasHandle } from "./FleetCanvas";
import { Pressable } from "./ui/pressable";

export type FleetTeamEntry = {
	key: string;
	title: string;
	icon: ReactNode;
	/** Its role, who it reports to when the heading does not say so, and its status. */
	details: string;
	alert?: string;
};

export type FleetTeamSection = {
	key: string;
	/** Drawn above the first team of each machine and project. */
	place?: string;
	/** Its manager, picked like any session. */
	lead?: FleetTeamEntry;
	/** Names the group when it has no manager to draw. */
	heading?: string;
	members: readonly FleetTeamEntry[];
};

/** Team list: every worker under its manager, whose row stays in view while its workers scroll. */
export function FleetTeamList({ sections, otherMachines, viewKey, selectedKey, ref, ...events }: FleetListEvents & {
	sections: readonly FleetTeamSection[];
	/** Saved machines with no sessions cached, said here as the map says them. */
	otherMachines: readonly { machineId: string; text: string }[];
	viewKey: string;
	selectedKey?: string;
	ref?: Ref<FleetCanvasHandle>;
}) {
	const keys = sections.flatMap(({ lead, members }) => [...(lead ? [lead] : []), ...members].map((entry) => entry.key));
	const entryProps = useFleetListEntries({ keys, viewKey, ref, ...events });
	const draw = (entry: FleetTeamEntry) => (
		<Pressable
			aria-pressed={entry.key === selectedKey}
			className={cn(
				// A row the keyboard scrolls to stops below its manager's row, not under it.
				"flex w-full min-w-0 scroll-mt-18 items-start gap-1.5 rounded-md px-2 py-1.5 text-left text-control hover:bg-interactive-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring",
				entry.key === selectedKey && "bg-interactive-hover",
			)}
			{...entryProps(entry.key)}
		>
			{entry.icon}
			<span className="flex min-w-0 flex-1 flex-col">
				<span className="truncate font-medium">{entry.title}</span>
				<span className="text-xs text-muted-foreground">
					{entry.details}
					{entry.alert ? <span className="text-destructive">{` · ${entry.alert}`}</span> : null}
				</span>
			</span>
		</Pressable>
	);
	return (
		<div className="isolate min-h-0 flex-1 overflow-y-auto p-3">
			{sections.map(({ key, place, lead, heading, members }) => (
				<Fragment key={key}>
					{place ? <p className="px-2 pb-2 text-xs text-muted-foreground">{place}</p> : null}
					<section className="mb-3">
						{lead ? (
							<h3 className="sticky -top-3 z-10 bg-background in-data-[window-translucent=true]:bg-(--solid-bg-primary)">{draw(lead)}</h3>
						) : <h3 className="px-2 pb-1 text-xs text-muted-foreground">{heading}</h3>}
						{members.length ? (
							<ul className={lead ? "pl-6" : undefined}>
								{members.map((entry) => <li key={entry.key}>{draw(entry)}</li>)}
							</ul>
						) : null}
					</section>
				</Fragment>
			))}
			{otherMachines.map(({ machineId, text }) => <p className="px-2 py-1 text-xs text-muted-foreground" key={machineId}>{text}</p>)}
		</div>
	);
}
