package report

import (
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/pkg/orchestratorv2"
)

// The lines that open what reports add to a message.
const (
	WakeWhyLead  = "Why you woke: "
	WakeNewsLead = "What's new:"
	reportsLead  = "Reports since your previous turn:"
)

// WithoutReports is a message's hidden block with only its notes, or "" without any.
func WithoutReports(block string) string {
	body, opened := strings.CutPrefix(block, "\n\n"+chatReportOpen+"\n")
	body, closed := strings.CutSuffix(body, "\n"+chatReportClose)
	if !opened || !closed {
		return block
	}
	var kept []string
	for lines := strings.Split(body, "\n"); len(lines) > 0; {
		end := 1
		switch {
		case wakeLines(lines) > 0:
			end = wakeLines(lines)
		case opensReports(lines):
			for end < len(lines) && wakeLines(lines[end:]) == 0 && !opensReports(lines[end:]) {
				end++
			}
			kept = append(kept, notesBehindReports(lines[:end])...)
		default:
			kept = append(kept, lines[0])
		}
		lines = lines[end:]
	}
	return AppendNoteToUserMessage("", strings.Trim(strings.Join(kept, "\n"), "\n"))
}

// wakeLines is how many lines the wake that starts at lines has, or 0 for none.
func wakeLines(lines []string) int {
	last := orchestratorv2.UserTurnNote
	if strings.HasPrefix(lines[0], WakeWhyLead) {
		last = orchestratorv2.LocalWakeEnding
	} else if lines[0] != WakeNewsLead {
		return 0
	}
	return slices.Index(lines, last) + 1
}

// opensReports says whether what Render wrote starts at lines.
func opensReports(lines []string) bool {
	return (lines[0] == reportsLead || lines[0] == userStartedLead) &&
		len(lines) > 2 && lines[1] == "" && strings.HasPrefix(lines[2], "[")
}

// notesBehindReports looks from the end: a line of a report can look like a note.
// Replies behind a routine's result cannot be told from it, and are owed again anyway.
func notesBehindReports(lines []string) []string {
	mention := len(lines)
	if domain.IsMentionNote(lines[mention-1]) {
		mention--
	}
	replies := mention - 1
	for replies >= 0 && lines[replies] != domain.BotRepliesLead {
		replies--
	}
	if replies < 0 || slices.Contains(lines[:replies], routineResultLead) {
		return lines[mention:]
	}
	return lines[replies:]
}
