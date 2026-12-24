package domain

import "strings"

// HasSessionSenderHeader reports a message that opens with the header naming the
// session or tool that sent it, whatever its text ends with.
func HasSessionSenderHeader(message string) bool {
	return sessionSenderHeader.MatchString(strings.TrimSpace(message))
}

// WithoutPasteMarkup drops Claude Code's paste tags and the newlines around them.
func WithoutPasteMarkup(message string) string {
	return unwrapPastedContent(message)
}
