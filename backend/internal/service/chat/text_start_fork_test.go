package chat_test

import (
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const startTurn, startItem = "start-turn", "start-item"

// textKinds are the two ways a text is stored.
var textKinds = map[string]struct {
	piece, end ports.ChatEvent
}{
	"message": {
		piece: ports.ChatEvent{Kind: ports.ChatEventMessageDelta},
		end:   ports.ChatEvent{Kind: ports.ChatEventMessageCompleted},
	},
	"reasoning": {
		piece: ports.ChatEvent{Kind: ports.ChatEventReasoningDelta},
		end: ports.ChatEvent{Kind: ports.ChatEventActivityCompleted, ActivityKind: domain.ActivityKindReasoning,
			ActivityStatus: domain.ActivityStatusCompleted, Summary: "Reasoning"},
	},
}

func reasoningStart(eventID string) ports.ChatEvent {
	return ports.ChatEvent{Kind: ports.ChatEventActivityStarted, ProviderEventID: eventID, ActivityKind: domain.ActivityKindReasoning,
		ActivityStatus: domain.ActivityStatusRunning, Summary: "Reasoning"}
}

// projectedText projects events of one item and returns the text stored for it.
func projectedText(t *testing.T, events ...ports.ChatEvent) string {
	t.Helper()
	script := []ports.ChatEvent{{Kind: ports.ChatEventTurnStarted, ProviderTurnID: startTurn}}
	for _, event := range events {
		event.ProviderTurnID, event.ProviderItemID = startTurn, startItem
		script = append(script, event)
	}
	script = append(script, ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: startTurn, TurnState: domain.TurnStateCompleted})
	run := projectScript(t, time.Millisecond, script, true)
	if len(run.transcript) != 1 {
		t.Fatalf("timeline = %+v, want one text", run.transcript)
	}
	return run.transcript[0].Text + run.transcript[0].StreamedText
}

func TestEndOfATextReplacesItUnlessItsStartMayBeMissing(t *testing.T) {
	for kind, events := range textKinds {
		for name, tc := range map[string]struct {
			end    string
			marked bool
			want   string
		}{
			"the last part, marked":     {end: " finished.", marked: true, want: "Background task finished."},
			"the last part, not marked": {end: " finished.", want: " finished."},
			"another text, marked":      {end: "Something else.", marked: true, want: "Something else."},
			"more text, marked":         {end: "The Background task finished.", marked: true, want: "The Background task finished."},
			"the whole text, marked":    {end: "Background task finished.", marked: true, want: "Background task finished."},
		} {
			t.Run(kind+"/"+name, func(t *testing.T) {
				piece, end := events.piece, events.end
				piece.Delta = "Background task finished."
				end.Text, end.TextMayLackStart = tc.end, tc.marked
				script := []ports.ChatEvent{piece, end}
				if kind == "reasoning" {
					script = append([]ports.ChatEvent{reasoningStart("")}, script...)
				}
				if got := projectedText(t, script...); got != tc.want {
					t.Fatalf("stored %q, want %q", got, tc.want)
				}
			})
		}
	}
}

// A message whose pieces never arrived is stored with the text of its end.
func TestMarkedEndOfAMessageThatIsNotStoredKeepsItsText(t *testing.T) {
	end := ports.ChatEvent{Kind: ports.ChatEventMessageCompleted, Text: "Done.", TextMayLackStart: true}
	if got := projectedText(t, end); got != "Done." {
		t.Fatalf("stored %q", got)
	}
}

// A service that starts in the middle of a turn numbers a repeated piece of reasoning
// one higher than the service before it, which had seen the reasoning start.
func TestRepeatedReasoningIsStoredOnceUnderItsEarlierIdentity(t *testing.T) {
	piece := func(eventID, earlier, text string) ports.ChatEvent {
		return ports.ChatEvent{Kind: ports.ChatEventReasoningDelta, ProviderEventID: eventID, EarlierEventID: earlier, Delta: text}
	}
	for name, tc := range map[string]struct {
		before []ports.ChatEvent
		want   string
	}{
		"stored before": {
			before: []ports.ChatEvent{reasoningStart(""), piece("", "", "Background"), piece("frame-1:0", "", " task")},
			want:   "Background task finished.",
		},
		"only the start stored before": {
			before: []ports.ChatEvent{reasoningStart("frame-1:0")},
			want:   " task finished.",
		},
		"nothing stored before": {want: " task finished."},
	} {
		t.Run(name, func(t *testing.T) {
			repeated := []ports.ChatEvent{reasoningStart("frame-1:0"), piece("frame-1:1", "frame-1:0", " task")}
			script := append(tc.before, repeated...)
			script = append(script, repeated...) // a second restart
			script = append(script, piece("frame-2:0", "", " finished."))
			if got := projectedText(t, script...); got != tc.want {
				t.Fatalf("stored %q, want %q", got, tc.want)
			}
		})
	}
}
