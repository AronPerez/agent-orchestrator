package domain

import "strings"

const (
	mentionNoteLead = "The user mentioned "
	mentionNoteEnd  = "if the message was only for them, just say you are passing it on."
)

// BotRepliesLead heads the replies of mentioned orchestrators in a message's
// hidden block, on a line of its own.
const BotRepliesLead = "Replies from orchestrators the user mentioned, which this chat has shown since your last message:"

// MentionNote tells an orchestrator that its message is also being sent to the
// orchestrators named. It is one line of the message's hidden block.
func MentionNote(names, local, remote []string) string {
	replies := "Their replies, or a notice that it did not reach them, will appear in this chat and be given to you with the user's next message. "
	if len(remote) > 0 {
		replies = "An answer from " + strings.Join(remote, ", ") + " arrives in this chat as a message sent from that machine. "
		if len(local) > 0 {
			replies = "Replies from " + strings.Join(local, ", ") + ", or a notice that it did not reach them, will appear in this chat and be given to you with the user's next message. " + replies
		}
	}
	return mentionNoteLead + strings.Join(names, ", ") + " (their other orchestrators), so AO is also sending this message there. " +
		replies +
		"Do not do the same work unless the user also asked you to; " + mentionNoteEnd
}

// IsMentionNote reports whether a line of a hidden block is a MentionNote. It
// is about that message alone.
func IsMentionNote(line string) bool {
	return strings.HasPrefix(line, mentionNoteLead) && strings.HasSuffix(line, mentionNoteEnd)
}
