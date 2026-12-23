package cli

import (
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// wholeSessionDelivery reports whether value is exactly one session delivery, with
// its id and where its body starts and ends. Paste markup in that body is the
// sender's own words, as it is in a report's. Words around the delivery, a quoted
// delivery or a second one mean it is not whole.
func wholeSessionDelivery(value string) (id string, bodyStart, bodyEnd int, ok bool) {
	const prefix, suffix = `<ao-session-delivery id="`, "</ao-session-delivery>"
	id, ok = domain.SessionDeliveryID(value)
	opening := prefix + id + `">`
	if !ok || !strings.HasPrefix(value, opening) || !strings.HasSuffix(value, suffix) {
		return "", 0, 0, false
	}
	bodyStart, bodyEnd = len(opening), len(value)-len(suffix)
	body := value[bodyStart:bodyEnd]
	if strings.Contains(body, prefix) && strings.Contains(body, suffix) {
		return "", 0, 0, false
	}
	return id, bodyStart, bodyEnd, true
}
