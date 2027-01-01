import { createContext, type ReactNode, type RefObject } from "react";
import type { Swarm } from "./swarm-record";
import type { SwarmWorker } from "./swarm-request";

/** A goal sent from a chat, as that chat shows it. */
export type SwarmCardView = {
	/** Its delivery id. */
	id: string;
	status: "sending" | "noReply" | "notDelivered" | "sent" | "discarded";
	/** Known not to have arrived, so it may be thrown away. */
	droppable: boolean;
	goal: string;
	workers: SwarmWorker[];
	createdAt: string;
	/** The newest row of the chat at Send; the card stands after it. */
	afterSequence?: number;
	/** How the swarm record says it stands, once the service has the goal. */
	footer?: ReactNode;
};

/** A goal drawn as a swarm in a message the chat holds itself. */
export type SwarmGoalView = Pick<SwarmCardView, "workers" | "footer"> & {
	/** The service's record of it, once read. */
	swarm?: Swarm;
	hostId?: string;
};

/**
 * What a chat's message rows draw of its swarms: goals by delivery id, and the
 * records whose files go under an answer, by that message's id.
 */
export const SwarmRowsContext = createContext<{
	goals?: ReadonlyMap<string, SwarmGoalView>;
	files: ReadonlyMap<string, { swarm: Swarm; hostId?: string }>;
} | undefined>(undefined);

/** A message box's Swarm mode. While it is on, Send hands the box to the project's orchestrator. */
export type SwarmBox = {
	/** The draft it belongs to: any other message box near by is left alone. */
	draftSessionId: string;
	on: boolean;
	sendsHere: boolean;
	/** A goal is out or unanswered: Send does nothing. */
	blocked: boolean;
	send: () => void;
	turnOff: () => void;
	/** The box's + menu row. */
	menuItem: ReactNode;
	/** The worker rows, shown under a goal. */
	rows: ReactNode;
	/** Over the box: New task's unanswered goal. */
	strip: ReactNode;
	/** The orchestrator's usage limit, resting on the box as its other notices do. */
	limit: ReactNode;
	/** Why the last worker suggestion failed, in the same place. */
	suggestionNotice?: ReactNode;
	/** Why the last send was refused, said where the box's own refusals are. */
	error?: string;
	/** Puts that reason away; the box keeps what it holds. */
	dismissError: () => void;
	/** What Send does with Swarm on, or why it is off. */
	sendTitle: string;
	/** A row has no task yet, or the orchestrator cannot take a swarm. */
	sendOff: boolean;
	cards: SwarmCardView[];
	/** The answers of settled swarms this chat started, from the swarm record. */
	results?: { swarm: Swarm; hostId?: string }[];
	/** By delivery id. Absent where the service keeps no swarm record. */
	goals?: ReadonlyMap<string, SwarmGoalView>;
	/** Reads the record again, for a message that may be a goal it has not listed. */
	reread?: () => void;
	/** What could not be brought back into the box with a goal asked for again. */
	filesNotice?: ReactNode;
	/** The message box's way to this chat's swarm. */
	entry?: ReactNode;
	retry: () => void;
	discard: () => void;
	undo: () => void;
	openOrchestrator: () => void;
	/** Set while the draft has a saved Swarm mode that this box does not show. */
	dropUnshown?: () => void;
};

/** Read by the message box whose draft it names, and by the chat around it. */
export const SwarmBoxContext = createContext<SwarmBox | undefined>(undefined);

/** Set by that message box for its own settings and menu, where Plan mode is chosen. */
export const SwarmModeContext = createContext<(Pick<SwarmBox, "on" | "turnOff" | "entry"> & {
	/** Put there by the settings row while Plan is on, for Start swarm to switch it off. */
	leavePlan: RefObject<(() => void) | undefined>;
}) | undefined>(undefined);
