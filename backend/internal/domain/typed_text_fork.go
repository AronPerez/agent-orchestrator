package domain

import "strings"

// TypedText is what was typed, without the worker reports and notes added below
// it for the agent alone. It is the chat's hide rule (humanVisibleText on the
// desktop, findMessageText here), so tags typed anywhere but at the end stay.
func TypedText(text string) string {
	if !strings.HasSuffix(text, "</ao-worker-reports>") {
		return text
	}
	if index := strings.LastIndex(text, "\n\n<ao-worker-reports>\n"); index >= 0 {
		return text[:index]
	}
	return text
}
