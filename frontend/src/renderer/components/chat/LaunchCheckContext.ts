import { createContext, type ReactNode } from "react";

/** New task finds out by itself what became of a send whose answer was lost, and says so over the box. */
export const LaunchCheckContext = createContext<{
	/** The page is asking, or has said it, so the box does not say "not confirmed". */
	quiet: boolean;
	/** The id of the waiting send that turned out to have started a task. */
	startedId?: string;
	strip: ReactNode;
} | undefined>(undefined);
