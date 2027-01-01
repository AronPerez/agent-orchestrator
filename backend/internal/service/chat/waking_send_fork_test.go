package chat_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

const (
	onceTheMarkIsGone  = "the chat no longer counts as asleep"
	whileTheAgentLoads = "the agent is loading"
)

// newSlowStart is a waking chat as the daemon wakes it: the sleep mark goes
// first, and the agent takes its time after that. The wake is held at point.
func newSlowStart(t *testing.T, point string) *wakingChat {
	t.Helper()
	w := newWakingChat(t)
	w.holds[point] = newWakeHold()
	hold := func(ctx context.Context, at string) error {
		held := w.holds[at]
		if held == nil {
			return nil
		}
		close(held.reached)
		select {
		case <-held.passed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	w.resuming = func() error { return hold(context.Background(), whileTheAgentLoads) }
	w.svc.SetWakeCallback(func(ctx context.Context, id domain.SessionID) error {
		record, _, err := w.st.GetSession(ctx, id)
		if err != nil {
			return err
		}
		if cleared, err := w.st.SetSessionHibernated(ctx, id, record.Revision, nil); err != nil || !cleared {
			return fmt.Errorf("clear hibernation = %v, %w", cleared, err)
		}
		if err := hold(ctx, onceTheMarkIsGone); err != nil {
			return err
		}
		_, err = w.svc.Start(ctx, chatsvc.StartConfig{
			SessionID: id, ProjectID: testProject, Harness: domain.HarnessCodex,
			WorkspacePath: t.TempDir(), ProviderConversationID: w.nativeID,
		})
		return err
	})
	return w
}

// sends is a message the app sends and waits for. It returns once the message
// is saved, or after the time a person would need to press Stop.
func (w *wakingChat) sends(text string) <-chan error {
	w.t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := w.svc.Send(context.Background(), testSession, ports.ChatUserMessage{Text: text, Origin: domain.MessageOriginHuman})
		done <- err
	}()
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) && !slices.Contains(w.savedTexts(), text) {
		time.Sleep(5 * time.Millisecond)
	}
	if !slices.Contains(w.savedTexts(), text) {
		w.t.Logf("%q is not saved 300 ms after it was sent", text)
	}
	return done
}

func (w *wakingChat) savedTexts() []string {
	w.t.Helper()
	snapshot, err := w.svc.Snapshot(context.Background(), testSession)
	if err != nil {
		w.t.Fatal(err)
	}
	var texts []string
	for _, message := range snapshot.Messages {
		texts = append(texts, message.Text)
	}
	return texts
}

func TestAStopDuringASlowStartStopsEveryMessageSentBeforeIt(t *testing.T) {
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoads} {
		t.Run(point, func(t *testing.T) {
			w := newSlowStart(t, point)
			first := w.send("first")
			w.awaitHeld(point)
			second := w.sends("second")
			if err := w.press(first); err != nil {
				t.Errorf("stop: %v", err)
			}
			w.advance(time.Second)
			after := w.sends("typed after the stop")
			w.release()
			for _, sent := range []<-chan error{second, after} {
				if err := <-sent; err != nil {
					t.Errorf("send: %v", err)
				}
			}
			w.gets("typed after the stop")
			if state := w.stateOf("second"); state != domain.TurnStateInterrupted {
				t.Errorf("the message sent before the stop is %s, want interrupted", state)
			}
		})
	}
}

// stateOf is what became of the message with this text.
func (w *wakingChat) stateOf(text string) domain.TurnState {
	w.t.Helper()
	snapshot, err := w.svc.Snapshot(context.Background(), testSession)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, message := range snapshot.Messages {
		if message.Text != text {
			continue
		}
		for _, turn := range snapshot.Turns {
			if turn.ID == message.TurnID {
				return turn.State
			}
		}
	}
	return "in no record"
}

func TestAMessageSentAfterAStopDuringASlowStartIsSent(t *testing.T) {
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoads} {
		t.Run(point, func(t *testing.T) {
			w := newSlowStart(t, point)
			first := w.send("first")
			w.awaitHeld(point)
			if err := w.press(first); err != nil {
				t.Errorf("stop: %v", err)
			}
			w.advance(time.Second)
			second := w.sends("second")
			w.gets("second")
			if err := <-second; err != nil {
				t.Errorf("send: %v", err)
			}
		})
	}
}

// getsInOrder checks that the agent is sent each text once, in this order,
// however many turns carry them.
func (w *wakingChat) getsInOrder(want ...string) {
	w.t.Helper()
	w.release()
	last := want[len(want)-1]
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !strings.Contains(strings.Join(w.agent.sentTexts(), "\n"), last) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	sent, after := strings.Join(w.agent.sentTexts(), "\n"), -1
	for _, text := range want {
		at := strings.Index(sent, text)
		if strings.Count(sent, text) != 1 || at < after {
			w.t.Errorf("the agent was sent %q, want each of %q once and in this order", sent, want)
			return
		}
		after = at
	}
}

func TestMessagesSentDuringASlowStartKeepTheirOrder(t *testing.T) {
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoads} {
		t.Run(point, func(t *testing.T) {
			w := newSlowStart(t, point)
			w.send("first")
			w.awaitHeld(point)
			second, third := w.sends("second"), w.sends("third")
			w.getsInOrder("first", "second", "third")
			if err := errors.Join(<-second, <-third); err != nil {
				t.Errorf("send: %v", err)
			}
			texts := w.savedTexts()
			if got := texts[len(texts)-3:]; !slices.Equal(got, []string{"first", "second", "third"}) {
				t.Errorf("the chat shows %q, want each message as its own, in the order sent", got)
			}
		})
	}
}

// Opening a sleeping chat wakes its agent too, and has no message to send.
func TestAMessageSentWhileAnOpenedChatStartsSlowlyIsSent(t *testing.T) {
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoads} {
		t.Run(point, func(t *testing.T) {
			w := newSlowStart(t, point)
			opened := make(chan error, 1)
			go func() { opened <- w.svc.SetChatView(context.Background(), testSession, "view-1", true) }()
			w.awaitHeld(point)
			sent := w.sends("typed while it opens")
			select {
			case err := <-sent:
				if err != nil {
					t.Errorf("send: %v", err)
				}
			case <-time.After(time.Second):
				t.Error("the send waits for the agent")
			}
			w.gets("typed while it opens")
			if err := <-opened; err != nil {
				t.Errorf("open: %v", err)
			}
		})
	}
}

func TestARelayedMessageDuringASlowStartIsSavedAtOnce(t *testing.T) {
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoads} {
		t.Run(point, func(t *testing.T) {
			w := newSlowStart(t, point)
			w.send("first")
			w.awaitHeld(point)
			relay := func() string {
				ctx, cancel := context.WithTimeout(context.Background(), time.Second)
				defer cancel()
				turn, err := w.svc.RelayChatTurnWithID(ctx, testSession, "relayed", "relay-1")
				if err != nil {
					t.Errorf("relay: %v", err)
				}
				return turn
			}
			if turn, retried := relay(), relay(); turn == "" || retried != turn {
				t.Errorf("the relay is turn %q and its retry %q, want the same one", turn, retried)
			}
			w.getsInOrder("first", "relayed")
		})
	}
}

func TestAMessageSentDuringASlowStartWaitsForASendHold(t *testing.T) {
	w := newSlowStart(t, whileTheAgentLoads)
	w.send("first")
	w.awaitHeld(whileTheAgentLoads)
	releaseSends := w.svc.HoldSends(testSession)
	second := w.sends("second")
	if slices.Contains(w.savedTexts(), "second") {
		t.Error("the message did not wait for the hold")
	}
	w.gets("first")
	releaseSends()
	if err := <-second; err != nil {
		t.Errorf("send: %v", err)
	}
	if !slices.Contains(w.savedTexts(), "second") {
		t.Error("the message is in no record after the hold")
	}
}

// The start fails and its queue is emptied, and only then is a message saved
// that was sent while it still ran.
func TestAMessageSavedAsASlowStartFailsIsNotLeftWaiting(t *testing.T) {
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoads} {
		t.Run(point, func(t *testing.T) {
			w := newSlowStart(t, point)
			load := w.resuming
			w.resuming = func() error { return errors.Join(load(), errors.New("the agent did not start")) }
			w.send("first")
			w.awaitHeld(point)

			saving, goOn := make(chan struct{}), make(chan struct{})
			w.saving = func(text string) {
				if text == "second" {
					close(saving)
					<-goOn
				}
			}
			second := make(chan error, 1)
			go func() {
				_, err := w.svc.Send(context.Background(), testSession, ports.ChatUserMessage{Text: "second", Origin: domain.MessageOriginHuman})
				second <- err
			}()
			select {
			case <-saving:
			case <-time.After(time.Second):
				t.Error("the message is not being saved while the agent starts")
			}
			w.emptied = sync.OnceFunc(func() {
				close(goOn)
				select {
				case err := <-second:
					if err != nil {
						t.Errorf("send: %v", err)
					}
				case <-time.After(5 * time.Second):
					t.Error("the send did not end")
				}
			})
			w.release()

			deadline := time.Now().Add(2 * time.Second)
			for time.Now().Before(deadline) && w.stateOf("second") != domain.TurnStateFailed {
				time.Sleep(5 * time.Millisecond)
			}
			for _, text := range []string{"first", "second"} {
				if state := w.stateOf(text); state != domain.TurnStateFailed {
					t.Errorf("%q is %s, want failed", text, state)
				}
			}
			w.gets()
		})
	}
}

func TestAServiceStopDuringASlowStartKeepsARecordOfEveryMessage(t *testing.T) {
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoads} {
		t.Run(point, func(t *testing.T) {
			w := newSlowStart(t, point)
			w.send("first")
			w.awaitHeld(point)
			w.sends("second")
			w.svc.StopAll(context.Background())

			restarted := nextDaemon(t, w.st, &noteBox{})
			if err := restarted.SettleLostAgent(context.Background(), testSession); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"first", "second"} {
				if state := w.stateOf(text); state != domain.TurnStateFailed {
					t.Errorf("%q is %s, want failed", text, state)
				}
			}
		})
	}
}
