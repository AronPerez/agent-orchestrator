package prwatch

import (
	"fmt"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Message is the text a fired watch sends. fallback is true when it goes to
// the project's orchestrator because the watching session has ended.
func Message(w domain.PRWatch, fallback bool) string {
	var b strings.Builder
	if fallback {
		fmt.Fprintf(&b, "Merge watch set by %s, which has ended: %s\n", watcherLabel(w), event(w))
	} else {
		fmt.Fprintf(&b, "Merge watch: %s\n", event(w))
	}
	fmt.Fprintf(&b, "%s\n\n", w.PRURL)
	if fallback {
		fmt.Fprintf(&b, "It asked to be sent this note, which that session wrote, not the person:\n%s\n\n", w.Say)
		b.WriteString("Decide whether it still needs doing, and do it or hand it to a worker.\n")
		return b.String()
	}
	fmt.Fprintf(&b, "Your note from when you set this watch:\n%s\n", w.Say)
	return b.String()
}

func event(w domain.PRWatch) string {
	pr := "The pull request"
	if w.PRNumber > 0 {
		pr = fmt.Sprintf("PR #%d", w.PRNumber)
	}
	switch w.Outcome {
	case domain.PRWatchMerged:
		return pr + " has merged."
	case domain.PRWatchClosed:
		return pr + " was closed without merging."
	case domain.PRWatchUntracked:
		return pr + " is no longer tracked: the session that owned it has ended, so Orchestrator cannot see whether it merges. Check it by hand."
	case domain.PRWatchExpired:
		return fmt.Sprintf("%s is still open after %d days, so this watch has ended. Set a new one if you still need it.", pr, int(domain.PRWatchTTL/(24*time.Hour)))
	}
	return pr + " changed."
}

func watcherLabel(w domain.PRWatch) string {
	if w.SessionName == "" || w.SessionName == string(w.SessionID) {
		return string(w.SessionID)
	}
	return fmt.Sprintf("%s (%q)", w.SessionID, w.SessionName)
}
