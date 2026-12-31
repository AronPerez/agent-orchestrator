package chat_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/botmention"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/orchestratorevent"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// The notes an orchestrator gets once, with the person's next message.
const (
	replyNote = "Bo: the build broke on login"
	repoNote  = "Your repos now: api."
)

// queuedNotes is an orchestrator at work that is owed both notes.
type queuedNotes struct {
	*queuedReports
	outcomes *orchestratorevent.Outcomes
	// accepted runs after a message was accepted, before its notes are marked given.
	accepted func(turnID string)
}

func newQueuedNotes(t *testing.T) *queuedNotes {
	t.Helper()
	return queueNotesOn(t, chatWithALastingAgent(t))
}

func queueNotesOn(t *testing.T, h *harness) *queuedNotes {
	t.Helper()
	ctx := context.Background()
	n := &queuedNotes{queuedReports: &queuedReports{harness: h}}
	n.hearUser()
	n.queuedReports = queueReportsOn(t, h) // its running turn was told there are no repos
	if err := h.st.AddWorkspaceRepo(ctx, string(testProject), domain.WorkspaceRepoRecord{
		ProjectID: testProject, Name: "api", RelativePath: "api", RepoOriginURL: "https://example.com/api.git", RegisteredAt: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	mention := domain.BotMention{
		OriginSessionID: testSession, OriginProjectID: testProject, ClientMessageID: "mention", OriginName: "Ada",
		TargetProjectID: testProject, TargetSessionID: n.worker, TargetName: "Bo", CreatedAt: time.Now(),
	}
	if _, err := h.st.InsertBotMention(ctx, mention); err != nil {
		t.Fatal(err)
	}
	if err := h.st.SettleBotMention(ctx, mention, domain.BotMentionReplied, "the build broke on login"); err != nil {
		t.Fatal(err)
	}
	return n
}

// hearUser starts the services behind the notes, as the daemon does.
func (n *queuedNotes) hearUser() {
	v2 := func(context.Context) domain.OrchestratorMode { return domain.OrchestratorModeV2 }
	n.outcomes = orchestratorevent.NewOutcomes(orchestratorevent.OutcomeDeps{Store: n.st, Mode: v2})
	n.st.OnQueuedNotesDropped(func(turnID, movedTo string) {
		n.outcomes.QueuedNotesDropped(turnID, movedTo)
		// One told before it is saved could be undone, or miss a message that is just being accepted.
		if dropped, err := n.st.QueuedTurnDropped(context.Background(), turnID); err != nil || !dropped {
			n.t.Errorf("told of dropped message %s before that was saved (err %v)", turnID, err)
		}
	})
	n.addNotes()
}

// addNotes has the chat service send the notes along with the person's messages.
func (n *queuedNotes) addNotes() {
	bots := botmention.New(botmention.Deps{Store: n.st, Chat: n.svc, Mode: func(context.Context) domain.OrchestratorMode { return domain.OrchestratorModeV2 }})
	n.svc.SetOrchestratorEditedMessage(func(ctx context.Context, orchestrator domain.SessionRecord, turnID, hidden string) {
		n.outcomes.EditedMessage(ctx, orchestrator, turnID, hidden)
		bots.EditedMessage(ctx, orchestrator, turnID, hidden)
	})
	n.svc.SetOrchestratorUserMessage(func(ctx context.Context, orchestrator domain.SessionRecord) (string, func(string)) {
		repos, reposTold := n.outcomes.UserMessage(ctx, orchestrator)
		replies, repliesTold := bots.UserMessage(ctx, orchestrator)
		return strings.TrimSpace(repos + "\n\n" + replies), func(turnID string) {
			if n.accepted != nil {
				n.accepted(turnID)
			}
			reposTold(turnID)
			repliesTold(turnID)
		}
	})
}

// restart is a new daemon with the same data and the agent that kept running.
func (n *queuedNotes) restart() {
	n.t.Helper()
	n.reopen()
	n.hearUser()
}

// reopen opens the chat again after it was closed.
func (n *queuedNotes) reopen() {
	n.t.Helper()
	h, agent := n.restartKeepingAgent(n.t)
	h.conv = agent
	n.harness = h
	n.addNotes()
}

// holdQueue ends the running turn at a usage limit, so what is queued waits for
// the person and a stop finds nothing running.
func (n *queuedNotes) holdQueue() {
	n.t.Helper()
	n.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1",
		TurnState: domain.TurnStateFailed, Err: errors.New("You've hit your usage limit")})
	n.awaitSnapshot(n.t, func(s store.ConversationSnapshot) bool { return s.Turns[0].State == domain.TurnStateFailed })
}

func (n *queuedNotes) stop(turnID string) {
	n.t.Helper()
	if err := n.svc.InterruptTurn(ports.WithQueueStop(context.Background(), domain.QueueStoppedByPerson), testSession, turnID); err != nil {
		n.t.Fatal(err)
	}
}

// has checks how often a message carries each of the two notes.
func (n *queuedNotes) has(turnID string, want int) {
	n.t.Helper()
	snapshot, err := n.st.LoadConversationSnapshot(context.Background(), n.ctrl.ConversationID())
	if err != nil {
		n.t.Fatal(err)
	}
	for _, message := range snapshot.Messages {
		if message.TurnID != turnID || message.Role != domain.MessageRoleUser {
			continue
		}
		for _, note := range []string{replyNote, repoNote} {
			if got := strings.Count(message.Text, note); got != want {
				n.t.Fatalf("%q carries %q %d times, want %d", message.Text, note, got, want)
			}
		}
		return
	}
	n.t.Fatalf("no message in turn %s", turnID)
}

// Deleting or stopping the queued message that carried the notes leaves them
// owed. They start nothing, and the person's next message brings each one once.
func TestADroppedQueuedMessageLeavesItsNotesForTheNextOne(t *testing.T) {
	for name, tc := range map[string]struct {
		running bool // the turn before still runs when the message is dropped
		restart bool
		// drop is nil when the message is deleted before its notes are marked given.
		drop func(n *queuedNotes, turnID string)
	}{
		"deleted":                   {running: true, drop: func(n *queuedNotes, turnID string) { n.delete(turnID) }},
		"deleted after a restart":   {restart: true, drop: func(n *queuedNotes, turnID string) { n.delete(turnID) }},
		"stopped with the turn":     {drop: func(n *queuedNotes, turnID string) { n.stopRunning(func() {}); n.awaitClosed(turnID) }, running: true},
		"stopped while held":        {drop: (*queuedNotes).stop},
		"stopped after a restart":   {restart: true, drop: (*queuedNotes).stop},
		"deleted before it is told": {running: true},
	} {
		t.Run(name, func(t *testing.T) {
			n := newQueuedNotes(t)
			if tc.drop == nil {
				n.accepted = func(turnID string) { n.accepted = nil; n.delete(turnID) }
			}
			first := n.send("first try")
			if tc.drop != nil {
				n.has(first, 1)
			}
			if !tc.running {
				n.holdQueue()
			}
			if tc.restart {
				n.restart()
			}
			before := len(n.conv.sentMessages())
			if tc.drop != nil {
				tc.drop(n, first)
			}

			time.Sleep(quietWait)
			if got := n.conv.sentTexts(); len(got) != before {
				t.Fatalf("sent to the agent = %q, want nothing new", got)
			}
			next := n.send("next")
			n.has(next, 1)
			n.has(n.send("and then"), 0)
			if tc.running {
				n.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1", TurnState: domain.TurnStateCompleted})
				n.awaitSnapshot(t, func(store.ConversationSnapshot) bool {
					return sentTo(replyNote, n.conv) == 1 && sentTo(repoNote, n.conv) == 1
				})
			}
		})
	}
}

// With a report on it, the whole hidden block moves to the message behind, and
// the notes stay given. They are owed again when no message is left to take them.
func TestNotesThatMoveWithAReportAreGivenOnce(t *testing.T) {
	for name, drop := range map[string]func(n *queuedNotes, turnID string){
		"deleted": func(n *queuedNotes, turnID string) { n.delete(turnID) },
		"stopped": func(n *queuedNotes, turnID string) {
			// Only what was queued before the stop is cancelled.
			n.stopQueuedAt(turnID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			n := newQueuedNotes(t)
			n.report("tests pass")
			first := n.send("first")
			n.advance(time.Second)
			second := n.send("second")
			n.has(second, 0)

			drop(n, first)
			n.owes("tests pass", second)
			n.has(second, 1)
			third := n.send("third")
			n.has(third, 0)

			n.delete(second)
			n.owes("tests pass", third)
			n.has(third, 1)
			n.delete(third)
			n.has(n.send("fourth"), 1)
		})
	}
}

// stopQueuedAt cancels the queue up to turnID, as a stop does that was pressed
// before the messages behind it were typed.
func (n *queuedNotes) stopQueuedAt(turnID string) {
	n.t.Helper()
	ctx := context.Background()
	turn, err := n.st.TurnByID(ctx, turnID)
	if err != nil {
		n.t.Fatal(err)
	}
	if err := n.st.CancelQueuedTurns(ctx, n.ctrl.ConversationID(), turn.RequestedAt, n.now(), "", domain.QueueStoppedByPerson); err != nil {
		n.t.Fatal(err)
	}
}

// Without a report nothing moves: the message behind keeps its text, and the
// notes go with the next one that is typed.
func TestNotesAloneDoNotChangeTheMessageBehind(t *testing.T) {
	n := newQueuedNotes(t)
	first := n.send("first")
	second := n.send("second")
	n.delete(first)
	n.has(second, 0)
	n.has(n.send("third"), 1)
}

// A wake can bring the repo note too. A stop of that wake leaves it owed.
func TestAStoppedWakeLeavesItsRepoNoteForTheNextMessage(t *testing.T) {
	n := newQueuedNotes(t)
	n.report("tests pass")
	wakes := newReportWakes(t, n.st, n.svc)
	wakes.reports.SetWakeComposer(n.outcomes)
	n.svc.SetReportCoordinator(wakes.reports)
	wakes.retry()
	wake := n.reportTurn("tests pass")
	n.stopRunning(func() {})
	n.awaitClosed(wake)

	n.has(n.send("next"), 1)
	n.has(n.send("and then"), 0)
}
