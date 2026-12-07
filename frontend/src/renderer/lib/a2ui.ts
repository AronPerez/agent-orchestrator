import { createContext } from "react";
import type { A2uiRef, ConversationActivity } from "../types/conversation";
import type { WorkspaceSession } from "../types/workspace";
import type { HostId } from "./hosts";

/**
 * What a chat knows that lets a surface's references open. A surface outside one
 * draws them as labels. It only ever navigates: nothing goes back to the agent.
 */
export type A2uiChat = {
	session: WorkspaceSession;
	hostId?: HostId;
	/** The workspace's files, as far as they were listed. */
	files: { paths: readonly string[]; truncated: boolean };
	openFile?: (path: string) => void;
	/** Opens a pull request in the app; false when no session owns it. */
	openPullRequest?: (url: string) => boolean;
};

export const A2uiChatContext = createContext<A2uiChat | undefined>(undefined);

/** The catalog the daemon checks surfaces against; the renderer draws no other. */
export const A2UI_CHAT_CATALOG_ID = "https://orchestrator.local/catalogs/ao-chat/v1/catalog.json";

/**
 * Reads an A2UI surface from a system activity's detail, or undefined when the
 * detail is not one this renderer draws. It checks the shape only; the lazily
 * loaded renderer checks the messages against the catalog.
 */
export function readA2uiRef(detail: ConversationActivity["detail"]): A2uiRef | undefined {
	const a2ui = detail?.event === "a2ui" ? detail.a2ui : undefined;
	if (!a2ui || typeof a2ui !== "object") return undefined;
	const { title, surfaceId, catalogId, messages } = a2ui;
	if (typeof title !== "string" || typeof surfaceId !== "string" || catalogId !== A2UI_CHAT_CATALOG_ID) return undefined;
	if (!Array.isArray(messages) || messages.length === 0) return undefined;
	return { title, surfaceId, catalogId, messages };
}
