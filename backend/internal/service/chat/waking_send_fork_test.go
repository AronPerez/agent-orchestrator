package chat_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

const (
	onceTheMarkIsGone = "the chat no longer counts as asleep"
	whileTheAgentLoad = "the agent is loading"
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
	w.resuming = func() { _ = hold(context.Background(), whileTheAgentLoad) }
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
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoad} {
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
			w.gets("typed after the stop")
			for _, sent := range []<-chan error{second, after} {
				if err := <-sent; err != nil {
					t.Errorf("send: %v", err)
				}
			}
		})
	}
}

func TestAMessageSentAfterAStopDuringASlowStartIsSent(t *testing.T) {
	for _, point := range []string{onceTheMarkIsGone, whileTheAgentLoad} {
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

// PROBE: what is left of message 2 when the service ends during the start.
func TestProbeServiceEndsDuringASlowStart(t *testing.T) {
	w := newSlowStart(t, onceTheMarkIsGone)
	first := w.send("first")
	w.awaitHeld(onceTheMarkIsGone)
	second := w.sends("second")
	w.svc.StopAll(context.Background())
	select {
	case err := <-second:
		t.Logf("send of message 2 ended with: %v", err)
	case <-time.After(3 * time.Second):
		t.Log("send of message 2 still open 3 s after the service stopped")
	}
	box := &noteBox{}
	restarted := nextDaemon(t, w.st, box)
	if err := restarted.SettleLostAgent(context.Background(), testSession); err != nil {
		t.Fatal(err)
	}
	restarted.WaitForUndeliveredNotices()
	turn, err := w.st.TurnByID(context.Background(), first)
	t.Logf("after the restart message 1 is %s, %+v, %v", turn.State, turn, err)
	if !slices.Contains(w.savedTexts(), "second") {
		t.Error(errors.New("message 2 is in no record after the restart"))
	}
}
