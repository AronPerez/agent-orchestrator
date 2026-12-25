import { createContext, type ReactNode } from "react";

/** A message box's Swarm mode. While it is on, Send hands the box to the project's orchestrator. */
export type SwarmBox = {
	/** The draft it belongs to: any other message box near by is left alone. */
	draftSessionId: string;
	on: boolean;
	/** A send is out or unanswered: Send does nothing. */
	blocked: boolean;
	send: () => void;
	turnOff: () => void;
	/** The box's + menu row. */
	menuItem: ReactNode;
	/** What the box says of the last send. */
	notice: ReactNode;
	/** Set while the draft has a saved Swarm mode that this box does not show. */
	dropUnshown?: () => void;
};

/** Read by the message box whose draft it names. */
export const SwarmBoxContext = createContext<SwarmBox | undefined>(undefined);

/** Set by that message box for its own settings and menu, where Plan mode is chosen. */
export const SwarmModeContext = createContext<Pick<SwarmBox, "on" | "turnOff"> | undefined>(undefined);
