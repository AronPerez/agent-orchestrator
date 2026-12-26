package domain

import "strings"

const (
	mentionNoteLead = "The user mentioned "
	mentionNoteEnd  = "if the message was only for them, just say you are passing it on."
)

// MentionNote tells an orchestrator that its message is also being sent to the
// orchestrators named. It is one line of the message's hidden block.
func MentionNote(names []string) string {
	return mentionNoteLead + strings.Join(names, ", ") + " (their other orchestrators), so AO is also sending this message there. " +
		"Their replies, or a notice that it did not reach them, will appear in this chat and be given to you with the user's next message. " +
		"Do not do the same work unless the user also asked you to; " + mentionNoteEnd
}

// IsMentionNote reports whether a line of a hidden block is a MentionNote. It
// is about that message alone.
func IsMentionNote(line string) bool {
	return strings.HasPrefix(line, mentionNoteLead) && strings.HasSuffix(line, mentionNoteEnd)
}
