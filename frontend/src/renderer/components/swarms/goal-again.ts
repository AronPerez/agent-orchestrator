import { readAttachmentNames } from "../../lib/chat-attachment-names";
import { attachmentName, attachmentURL, IMAGE_ATTACHMENT_PATH, splitInlineImagePaths } from "../chat/messageAttachments";
import { splitRecordedGoal, type Swarm } from "../swarm/swarm-record";

/** A file of an old goal, read back to be attached again; `path` is where the goal had it. */
export type GoalFile = { path: string; file: File };

/** An old goal ready to be sent again: its words, the files that could be read, and the paths of those that could not. */
export type GoalAgain = { text: string; files: GoalFile[]; missing: string[] };

/** The name the file was attached under, where this app knows it; else the staged one. */
export const goalFileName = (path: string) => readAttachmentNames()[path] ?? attachmentName(path);

/**
 * The service saves a file under the type it is attached with. For a file it has
 * no type for it answers with a guess, which would save the copy as .txt or .bin,
 * so the type then names the old extension.
 */
function goalFileType(path: string, served: string) {
	const type = served.split(";")[0];
	const extension = /\.([^./]+)$/.exec(path)?.[1];
	const guessed = type === "text/plain" || type === "application/octet-stream";
	return guessed && extension && extension !== "txt" ? `${type.split("/")[0]}/${extension}` : type;
}

/** Undefined when the chat is gone, the file is gone, or the service cannot be reached. */
async function readGoalFile(origin: string, sessionId: string, path: string): Promise<File | undefined> {
	if (!sessionId) return undefined;
	try {
		// Raw, or the service answers for a Markdown file with a page made from it.
		const response = await fetch(`${attachmentURL(origin, sessionId, path)}?raw=true`);
		if (!response.ok) return undefined;
		const blob = await response.blob();
		return new File([blob], goalFileName(path), { type: goalFileType(path, blob.type) });
	} catch {
		return undefined;
	}
}

/**
 * Reads an old goal back from its record. The files belong to the session the goal
 * was first sent to; the recipient moves when an orchestrator is replaced.
 */
export async function readGoalAgain(swarm: Pick<Swarm, "goal" | "sentToSessionId">, origin: string): Promise<GoalAgain> {
	const { words, attachments } = splitRecordedGoal(swarm.goal);
	const read = await Promise.all(attachments.map(async (path) => ({ path, file: await readGoalFile(origin, swarm.sentToSessionId, path) })));
	return {
		// A goal that was only pictures has them as its words.
		text: words.trim() ? words : attachments.filter((path) => IMAGE_ATTACHMENT_PATH.test(path)).join(" "),
		files: read.flatMap(({ path, file }) => (file ? [{ path, file }] : [])),
		missing: read.flatMap(({ path, file }) => (file ? [] : [path])),
	};
}

/** The words with each picture's old path moved to its new copy. One with no copy is named by number. */
export function placeGoalPictures(text: string, attachments: readonly string[], moved: ReadonlyMap<string, string>): string {
	const images = attachments.filter((path) => IMAGE_ATTACHMENT_PATH.test(path));
	return splitInlineImagePaths(text, (path) => images.includes(path))
		.map((segment) => segment.path === undefined ? segment.text : moved.get(segment.path) ?? `[Image ${images.indexOf(segment.path) + 1}]`)
		.join("");
}
