import { createContext } from "react";

/**
 * Whether an inspector panel is on screen. A hidden panel stays mounted to keep
 * its state, so a panel that polls reads this.
 */
export const InspectorPanelVisibleContext = createContext(true);
