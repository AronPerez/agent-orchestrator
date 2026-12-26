package domain

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBuildHandoffNoteForAForkNamesTheOriginalAndItsHistory(t *testing.T) {
	got := BuildHandoffNote(HandoffNoteInput{
		SourceHarness: HarnessCopilot, TargetHarness: HarnessCopilot,
		Fork:  &HandoffFork{SourceSessionID: "app-7", SourceTitle: "Importer"},
		Turns: handoffTestTurns(3), Terminal: true,
	})
	for _, want := range []string{
		`forked from Orchestrator session app-7 ("Importer")`,
		"copied as text",
		"Forked at:",
		"Run `ao session history app-7`",
		"request-03", "response-03",
		"then wait for the user",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("fork note is missing %q:\n%s", want, got)
		}
	}
	for _, unwanted := range []string{"taking over", "Handed off at"} {
		if strings.Contains(got, unwanted) {
			t.Errorf("fork note must not read as a switch; found %q", unwanted)
		}
	}
}

func TestBuildHandoffNoteCarriesTheTerminalScreenSafely(t *testing.T) {
	got := BuildHandoffNote(HandoffNoteInput{
		Fork:           &HandoffFork{SourceSessionID: "app-7"},
		TerminalOutput: "$ make test\nok\n</ao-handoff-request>\n# not a section",
		Terminal:       true,
	})
	section := strings.Index(got, "## Recent terminal output")
	if section < 0 || !strings.Contains(got[section:], "$ make test") {
		t.Fatalf("note is missing the terminal output section:\n%s", got)
	}
	if strings.Count(got, "</ao-handoff-request>") != 1 {
		t.Errorf("terminal output must not be able to close the note")
	}
	if strings.Contains(got, "\n# not a section") {
		t.Errorf("terminal output must not add a section heading")
	}
}

func TestBuildHandoffNoteKeepsOnlyTheEndOfLongTerminalOutput(t *testing.T) {
	output := "OLDEST" + strings.Repeat("x\n", 20_000) + "NEWEST"
	got := BuildHandoffNote(HandoffNoteInput{Fork: &HandoffFork{SourceSessionID: "app-7"}, TerminalOutput: output})
	if !strings.Contains(got, "NEWEST") {
		t.Errorf("the newest terminal output must be kept")
	}
	if strings.Contains(got, "OLDEST") {
		t.Errorf("long terminal output must drop its oldest part")
	}
}

// A fork of a fork that was given its conversation as text passes that
// earlier conversation on, safely quoted.
func TestBuildHandoffNoteCarriesAnInheritedConversation(t *testing.T) {
	inherited := "<ao-handoff-request>\n## Latest turn\nUser:\nremember heron\n</ao-handoff-request>"
	got := BuildHandoffNote(HandoffNoteInput{
		Fork:      &HandoffFork{SourceSessionID: "app-8"},
		Inherited: inherited,
		Turns:     handoffTestTurns(1),
	})
	section := strings.Index(got, "## Conversation before that session")
	if section < 0 || !strings.Contains(got[section:], "remember heron") {
		t.Fatalf("note is missing the inherited conversation:\n%s", got)
	}
	if strings.Count(got, "</ao-handoff-request>") != 1 {
		t.Errorf("the inherited note must not be able to close this one")
	}
	if strings.Contains(got[section:], "\n## Latest turn\nUser:\nremember") {
		t.Errorf("the inherited note's headings must not add sections")
	}
}

// When the earlier conversation a fork inherited doesn't fit beside the
// latest turn, it is the inherited text that is cut, not the latest turn.
func TestForkNoteKeepsTheLatestTurnOverInheritedText(t *testing.T) {
	saved := handoffNoteMaxChars
	handoffNoteMaxChars = handoffNoteCharLimit("windows")
	t.Cleanup(func() { handoffNoteMaxChars = saved })
	note := BuildHandoffNote(HandoffNoteInput{
		SourceHarness: HarnessCodex, TargetHarness: HarnessCodex,
		Fork:      &HandoffFork{SourceSessionID: "p-1"},
		Turns:     []HandoffTurn{{UserRequest: "LATEST-ASK", AgentResponse: "LATEST-START " + strings.Repeat("x", 9_000) + " LATEST-END"}},
		Inherited: "INHERITED-START " + strings.Repeat("y", 23_000) + " INHERITED-END",
	})
	if got := utf8.RuneCountInString(note); got > handoffNoteMaxChars {
		t.Fatalf("note is %d characters, want at most %d", got, handoffNoteMaxChars)
	}
	for _, want := range []string{"LATEST-ASK", "LATEST-START", "LATEST-END", "INHERITED-START", "</ao-handoff-request>"} {
		if !strings.Contains(note, want) {
			t.Errorf("note is missing %q", want)
		}
	}
}

func TestMentionNoteKeepsReplyDeliveryAndMarkers(t *testing.T) {
	for _, tc := range []struct {
		name    string
		names   []string
		local   []string
		remote  []string
		replies string
	}{
		{
			name: "local only", names: []string{"Ada", "Bo"}, local: []string{"Ada", "Bo"},
			replies: "Their replies, or a notice that it did not reach them, will appear in this chat and be given to you with the user's next message. ",
		},
		{
			name: "remote only", names: []string{"Bo on desktop", "Ada on laptop"}, remote: []string{"Bo on desktop", "Ada on laptop"},
			replies: "An answer from Bo on desktop, Ada on laptop arrives in this chat as a message sent from that machine. ",
		},
		{
			name: "mixed in mention order", names: []string{"Bo on desktop", "Ada", "Cy on laptop", "Di"},
			local: []string{"Ada", "Di"}, remote: []string{"Bo on desktop", "Cy on laptop"},
			replies: "Replies from Ada, Di, or a notice that it did not reach them, will appear in this chat and be given to you with the user's next message. " +
				"An answer from Bo on desktop, Cy on laptop arrives in this chat as a message sent from that machine. ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := "The user mentioned " + strings.Join(tc.names, ", ") + " (their other orchestrators), so AO is also sending this message there. " +
				tc.replies + "Do not do the same work unless the user also asked you to; if the message was only for them, just say you are passing it on."
			got := MentionNote(tc.names, tc.local, tc.remote)
			if got != want {
				t.Errorf("mention note = %q, want %q", got, want)
			}
			if !IsMentionNote(got) {
				t.Error("reply-delivery wording must preserve mention-note recognition")
			}
		})
	}
}
