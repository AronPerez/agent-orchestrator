/** A message that was closed before its agent received it, and the note telling its sender. */

/** The turn error the daemon stores for such a message. */
export const UNDELIVERED_ERROR = "controller ended before the message was delivered";

/** The receiver a daemon note names, or nothing for any other message. */
export function undeliveredReceiver(clientMessageId: string | undefined, text: string): { name: string; href: string } | undefined {
	if (!clientMessageId?.startsWith("ao-undelivered-")) return undefined;
	const link = /^Your message to \[([^\]]*)\]\((ao:\/\/sessions\/[^)\s]+)\) was not delivered/.exec(text);
	return link ? { name: link[1], href: link[2] } : undefined;
}
