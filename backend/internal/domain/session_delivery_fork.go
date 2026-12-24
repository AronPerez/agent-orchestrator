package domain

import "strings"

// HasSessionSenderHeader reports a message that opens with the header naming the
// session or tool that sent it, whatever its text ends with.
func HasSessionSenderHeader(message string) bool {
	return sessionSenderHeader.MatchString(strings.TrimSpace(message))
}

// WordsFollowSessionDelivery reports a prompt that opens with a session delivery
// and goes on after its closing tag, which makes the prompt the person's. Another
// Orchestrator envelope after it is not the person's words.
func WordsFollowSessionDelivery(message string) bool {
	const closing = "</ao-session-delivery>"
	message = strings.TrimSpace(unwrapPastedContent(message))
	i := strings.LastIndex(message, closing)
	if i < 0 || !strings.HasPrefix(message, sessionDeliveryPrefix) {
		return false
	}
	rest := strings.TrimSpace(message[i+len(closing):])
	return rest != "" && !strings.HasPrefix(rest, "<ao-")
}

// WithoutPasteMarkup drops Claude Code's paste tags and the newlines around them.
func WithoutPasteMarkup(message string) string {
	return unwrapPastedContent(message)
}
