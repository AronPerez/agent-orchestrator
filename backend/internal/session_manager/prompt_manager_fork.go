package sessionmanager

import "strings"

// reassignedWording is what sections say to a worker that a person gave another
// manager: the session that started it is not the one to ask or report to.
func reassignedWording(sections []string, startedByUser bool) []string {
	words := strings.NewReplacer(
		"Another session started you. Send your requests to that session", "You report to another session, your manager. Send your requests to it",
		"the session that started you", "your manager",
	)
	out := make([]string, 0, len(sections)+1)
	for _, section := range sections {
		out = append(out, words.Replace(section))
	}
	if startedByUser {
		out = append(out, "The user started this task themselves, so give results and questions to them in your reply. Also send your reports: they go to your manager.")
	}
	return out
}
