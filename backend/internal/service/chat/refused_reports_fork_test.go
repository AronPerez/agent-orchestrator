package chat_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// refuseSends has the agent answer every send with err, nil to take them again.
func (q *queuedReports) refuseSends(err error) {
	q.conv.mu.Lock()
	defer q.conv.mu.Unlock()
	q.conv.sendErr = err
}

func (q *queuedReports) awaitFailed(turnID string) {
	q.t.Helper()
	q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool {
		turn, err := q.st.TurnByID(context.Background(), turnID)
		return err == nil && turn.State == domain.TurnStateFailed
	})
	// The reports come back right after the message is marked failed.
	time.Sleep(quietWait)
}

// comesAfterTheRefusal lets the agent take messages again and gives the report
// every chance to be sent.
func (q *queuedReports) comesAfterTheRefusal(want int, wakes *reportWakes) {
	q.t.Helper()
	q.refuseSends(nil)
	for range 3 {
		wakes.now = wakes.now.Add(10 * time.Minute)
		wakes.retry()
	}
	q.send("go on")
	q.awaitSnapshot(q.t, func(store.ConversationSnapshot) bool { return len(q.conv.sentTexts()) > 1 })
	time.Sleep(quietWait)
	q.got(want, "tests pass")
}

// A report counts as delivered once its message waits in the queue. The agent can
// still refuse that message when its turn comes. The report is sent again only
// when the agent certainly got none of it: otherwise it could be told twice, and
// the chat shows the message as failed.
func TestAReportOfAMessageRefusedInTheQueue(t *testing.T) {
	for name, tc := range map[string]struct {
		err  error
		want int
	}{
		"refused":            {err: refusedError{msg: "not now"}, want: 1},
		"it may have got it": {err: errors.New("connection reset"), want: 0},
	} {
		for carrier, send := range carriers {
			for start, restarted := range map[string]bool{"": false, ", after a restart": true} {
				t.Run(name+" "+carrier+start, func(t *testing.T) {
					var q *queuedReports
					var wakes *reportWakes
					if restarted {
						q, wakes = savedBeforeARestart(t, send)
						wakes.retry()
					} else {
						q = newQueuedReports(t)
						wakes = newReportWakes(t, q.st, q.svc)
						q.svc.SetReportCoordinator(wakes.reports)
						q.report("tests pass")
						if err := send(q, wakes); err != nil {
							t.Fatal(err)
						}
					}
					saved := q.nextQueued()
					q.owes("tests pass", saved)
					var woken atomic.Bool
					q.st.OnMessagesUndelivered(func(domain.SessionID, time.Time) { woken.Store(true) })
					q.refuseSends(tc.err)
					q.endRunningTurn(domain.TurnStateCompleted)
					q.awaitFailed(saved)

					if woken.Load() != (tc.want == 1) {
						t.Fatalf("delivery woken = %v", woken.Load())
					}
					q.comesAfterTheRefusal(tc.want, wakes)
				})
			}
		}
	}
}

// Sending now takes the queue along. When the agent refuses that, the queued
// messages fail with it.
func TestAReportTakenAlongByARefusedSendNowComesBack(t *testing.T) {
	h, provider := steerHarness(t)
	q := queueReportsOn(t, h)
	q.conv = provider.fakeConversation
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	q.report("tests pass")
	q.owes("tests pass", q.send("first try"))
	provider.failWith(ports.ErrChatNoSteerableTurn)
	q.refuseSends(refusedError{msg: "not now"})
	if _, err := q.svc.SteerOrSend(context.Background(), testSession, ports.ChatUserMessage{
		Text: "now", ClientMessageID: "now", Origin: domain.MessageOriginHuman,
	}, false); err == nil {
		t.Fatal("the agent took the message")
	}
	q.comesAfterTheRefusal(1, wakes)
}

// A chat with nothing running hands a wake to the agent at once.
func TestAWakeRefusedByAnIdleAgentIsSentAgain(t *testing.T) {
	q := newQueuedReports(t)
	wakes := newReportWakes(t, q.st, q.svc)
	q.svc.SetReportCoordinator(wakes.reports)
	q.endRunningTurn(domain.TurnStateCompleted)
	q.report("tests pass")
	q.refuseSends(refusedError{msg: "not now"})
	if _, err := wakes.reports.RunDue(context.Background()); err == nil {
		t.Fatal("the agent took the wake")
	}
	q.comesAfterTheRefusal(1, wakes)
}
