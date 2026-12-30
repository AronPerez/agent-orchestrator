package chat_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// editedChat is a chat whose messages can be edited: an edit starts a new agent.
type editedChat struct {
	*queuedNotes
	driver *editDriverState
	news   bool // reports are written as an Orchestrator V2 gets them
	source *fakeConversation
}

func newEditedChat(t *testing.T, news bool) *editedChat {
	t.Helper()
	h, _, driver := newEditHarness(t, true)
	e := &editedChat{queuedNotes: queueNotesOn(t, h), driver: driver, news: news, source: h.conv}
	e.wakesOn()
	return e
}

// wakesOn has due reports sent into the chat from here on.
func (e *editedChat) wakesOn() *reportWakes {
	e.t.Helper()
	wakes := e.startWakes()
	if e.news {
		wakes.reports.SetWakeComposer(e.outcomes)
	}
	return wakes
}

// refuse has the agent refuse everything that waits, and the reports come back.
func (e *editedChat) refuse(turnID string, notes ...string) {
	e.t.Helper()
	e.refuseSends(errRefused)
	e.endRunningTurn(domain.TurnStateCompleted)
	e.awaitFailed(turnID)
	for _, note := range notes {
		e.awaitBack(note)
	}
	e.refuseSends(nil)
}

// edit changes the message turnID. Some clients send its hidden block back.
func (e *editedChat) edit(turnID string, withBlock bool) (domain.ConversationTurn, error) {
	e.t.Helper()
	ctx := context.Background()
	text := "fix the parser"
	e.awaitSnapshot(e.t, func(s store.ConversationSnapshot) bool {
		if controller, err := e.svc.Controller(testSession); err != nil || controller.State() != ports.ChatControllerReady {
			return false
		}
		for _, message := range s.Messages {
			if withBlock && message.TurnID == turnID && message.Role == domain.MessageRoleUser {
				text = "fix the parser" + message.Text[len(domain.TypedText(message.Text)):]
			}
		}
		return true
	})
	result, err := e.svc.EditMessage(ctx, testSession, turnID, ports.ChatUserMessage{Text: text, ClientMessageID: "edit", Origin: domain.MessageOriginHuman})
	e.driver.mu.Lock()
	e.conv = e.driver.fresh
	e.driver.mu.Unlock()
	return result.Turn, err
}

func (e *editedChat) mustEdit(turnID string, withBlock bool) string {
	e.t.Helper()
	turn, err := e.edit(turnID, withBlock)
	if err != nil {
		e.t.Fatalf("edit: %v", err)
	}
	return turn.ID
}

var editClients = map[string]bool{"typed text only": false, "the hidden block sent back": true}

// The report of a refused message follows an edit of it, which is the person's
// next message: once, with nothing else typed. The edit keeps the notes.
func TestAnEditOfARefusedMessageIsFollowedByItsReportOnce(t *testing.T) {
	for format, news := range map[string]bool{"reports": false, "news": true} {
		for client, withBlock := range editClients {
			t.Run(format+", "+client, func(t *testing.T) {
				e := newEditedChat(t, news)
				e.report("tests pass")
				refused := e.send("fix it")
				e.refuse(refused, "tests pass")

				e.mustEdit(refused, withBlock)
				edited := e.conv.sentTexts()[0]
				if !strings.HasPrefix(edited, "fix the parser\n\n<ao-worker-reports>\n") || strings.Count(edited, replyNote) != 1 ||
					strings.Contains(edited, "tests pass") || news && strings.Count(edited, repoNote) != 1 {
					t.Fatalf("the edit = %q, want its notes and no report", edited)
				}
				e.comesOnce("tests pass", []string{"provider-turn-101", "provider-turn-102"}, e.source)
			})
		}
	}
}

func TestAnEditAfterARestartIsFollowedByTheRefusedReportOnce(t *testing.T) {
	for client, withBlock := range editClients {
		t.Run(client, func(t *testing.T) {
			e := newEditedChat(t, false)
			e.report("tests pass")
			refused := e.send("fix it")
			e.refuse(refused, "tests pass")

			e.svc.StopAll(context.Background())
			kept := keptAgent().fakeConversation
			kept.setCapabilities(e.driver.fresh.Capabilities())
			var ids atomic.Int32
			e.svc = chatsvc.New(chatsvc.Options{
				Store: e.st, Reader: fullSnapshotReader(e.st), Sessions: e.st, Log: slog.New(slog.DiscardHandler), Activity: e.activity,
				NewID: func() string { return fmt.Sprintf("after-restart-%d", ids.Add(1)) },
				Drivers: fakeRegistry{driver: fakeDriver{
					resume: func(ports.ChatResumeConfig) (ports.ChatConversation, error) { return kept, nil },
					start:  func(ports.ChatStartConfig) (ports.ChatConversation, error) { return e.driver.fresh, nil },
				}},
			})
			t.Cleanup(func() { e.svc.StopAll(context.Background()) })
			if _, err := e.svc.Start(context.Background(), chatsvc.StartConfig{
				SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex,
				WorkspacePath: t.TempDir(), ProviderConversationID: "thread-1",
			}); err != nil {
				t.Fatal(err)
			}
			e.addNotes()
			e.wakesOn()

			e.mustEdit(refused, withBlock)
			if edited := e.conv.sentTexts()[0]; strings.Contains(edited, "tests pass") {
				t.Fatalf("the edit = %q, want no report in it", edited)
			}
			e.comesOnce("tests pass", []string{"provider-turn-101", "provider-turn-102"}, e.source, kept)
		})
	}
}

// Another message can bring the report before the edit.
func TestAnEditDoesNotRepeatAReportAnotherMessageBrought(t *testing.T) {
	for client, withBlock := range editClients {
		t.Run(client, func(t *testing.T) {
			e := newEditedChat(t, false)
			e.report("tests pass")
			refused := e.send("fix it")
			e.refuse(refused, "tests pass")
			next := e.send("go on")
			e.owes("tests pass", next)
			e.finishTurn("provider-turn-2", 2)

			e.mustEdit(refused, withBlock)
			e.comesOnce("tests pass", []string{"provider-turn-101", "provider-turn-102"}, e.source)
			e.owes("tests pass", next)
		})
	}
}

// A message can take over the hidden block of one that was deleted before it.
func TestAnEditOfAMessageThatTookOverAReportIsFollowedByItOnce(t *testing.T) {
	for format, news := range map[string]bool{"reports": false, "news": true} {
		for carrier, send := range carriers {
			for client, withBlock := range editClients {
				t.Run(format+", "+carrier+", "+client, func(t *testing.T) {
					e := newEditedChat(t, news)
					e.report("tests pass")
					if err := send(e.queuedReports, e.wakesOn()); err != nil {
						t.Fatal(err)
					}
					first := e.reportTurn("tests pass")
					e.report("ready to merge")
					second := e.send("fix it")
					e.delete(first)
					e.owes("tests pass", second)
					e.owes("ready to merge", second)
					e.refuse(second, "tests pass", "ready to merge")

					e.mustEdit(second, withBlock)
					edited := e.conv.sentTexts()[0]
					if strings.Contains(edited, "tests pass") || strings.Contains(edited, "ready to merge") || strings.Count(edited, replyNote) != 1 {
						t.Fatalf("the edit = %q, want its note and no report", edited)
					}
					e.comesOnce("tests pass", []string{"provider-turn-101", "provider-turn-102", "provider-turn-103"}, e.source)
					if got := sentTo("ready to merge", e.source, e.conv); got != 1 {
						t.Fatalf("the agent got the second report %d times", got)
					}
					if strings.Contains(edited, repoNote) {
						return
					}
					// It was part of what brought the report, and is owed again.
					next := e.send("go on")
					e.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
						return slices.ContainsFunc(s.Messages, func(m domain.ConversationMessage) bool {
							return m.TurnID == next && strings.Count(m.Text, repoNote) == 1
						})
					})
				})
			}
		}
	}
}

// An edit that is refused too, or does not get that far, leaves the report
// waiting for the next message.
func TestAnEditThatFailsLeavesTheReportWaiting(t *testing.T) {
	for name, fail := range map[string]func(e *editedChat){
		"refused":           func(e *editedChat) { e.driver.fresh.sendErr = errRefused },
		"its agent is gone": func(e *editedChat) { e.driver.startErr = errors.New("no such agent") },
	} {
		t.Run(name, func(t *testing.T) {
			e := newEditedChat(t, false)
			e.report("tests pass")
			refused := e.send("fix it")
			e.refuse(refused, "tests pass")
			fail(e)
			if _, err := e.edit(refused, false); err == nil {
				t.Fatal("the edit was taken")
			}
			before := e.conv
			e.conv = e.driver.resumed["thread-1"]
			e.staysHeld(1, "tests pass")

			e.send("go on")
			e.comesOnce("tests pass", []string{"provider-turn-301", "provider-turn-302"}, e.source, before)
		})
	}
}

// Nobody knows whether a message arrived when the connection dropped. It keeps
// its report, and an edit takes that along as before.
func TestAnEditOfAMessageThatMayHaveArrivedKeepsItsReport(t *testing.T) {
	for client, withBlock := range editClients {
		t.Run(client, func(t *testing.T) {
			e := newEditedChat(t, false)
			e.report("tests pass")
			failed := e.send("fix it")
			e.refuseSends(errors.New("connection reset"))
			e.endRunningTurn(domain.TurnStateCompleted)
			e.awaitFailed(failed)
			e.refuseSends(nil)

			e.mustEdit(failed, withBlock)
			if got := strings.Count(e.conv.sentTexts()[0], "tests pass"); got != 1 {
				t.Fatalf("the edit = %q, want the report in it", e.conv.sentTexts()[0])
			}
			e.comesOnce("tests pass", []string{"provider-turn-101", "provider-turn-102"}, e.source)
		})
	}
}

// A worker's own messages take no reports along. One that was refused with the
// message about its worker's report is followed by it once edited.
func TestInAWorkersChatARefusedReportFollowsAnEdit(t *testing.T) {
	e := newEditedChat(t, false)
	e.asWorker()
	e.reportTo("tests pass", testSession)
	e.wakesOn().retry()
	wake := e.reportTurn("tests pass")
	typed := e.send("fix it")
	e.refuseSends(errRefused)
	e.endRunningTurn(domain.TurnStateCompleted)
	e.awaitFailed(wake)
	e.awaitFailed(typed)
	e.awaitBack("tests pass")
	e.refuseSends(nil)

	e.mustEdit(typed, false)
	e.comesOnce("tests pass", []string{"provider-turn-101", "provider-turn-102"}, e.source)
}
