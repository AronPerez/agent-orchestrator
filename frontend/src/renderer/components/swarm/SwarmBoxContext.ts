import { createContext, type RefObject, type ReactNode } from "react";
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
};

/** A message box's Swarm mode. While it is on, Send hands the box to the project's orchestrator. */
export type SwarmBox = {
	/** The draft it belongs to: any other message box near by is left alone. */
	draftSessionId: string;
	on: boolean;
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
	/** Why the last send was refused, said where the box's own refusals are. */
	error?: string;
	/** Puts that reason away; the box keeps what it holds. */
	dismissError: () => void;
	/** What Send does with Swarm on, or why it is off. */
	sendTitle: string;
	/** A row has no task yet, or the orchestrator cannot take a swarm. */
	sendOff: boolean;
	cards: SwarmCardView[];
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
export const SwarmModeContext = createContext<(Pick<SwarmBox, "on" | "turnOff"> & {
	/** Put there by the settings row while Plan is on, for Start swarm to switch it off. */
	leavePlan: RefObject<(() => void) | undefined>;
}) | undefined>(undefined);
