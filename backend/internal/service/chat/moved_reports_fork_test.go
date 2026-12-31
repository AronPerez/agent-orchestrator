package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

const moveID = "trmoved000"

// movingChat is the part of the daemon's chat that a move needs.
type movingChat struct{ relayedChat }

func (c movingChat) ChatMidTurn(ctx context.Context, id domain.SessionID) (bool, error) {
	return c.svc.ChatMidTurn(ctx, id)
}

func (c movingChat) HoldChatForMove(ctx context.Context, id domain.SessionID, stopTurn bool, keep func([]domain.SessionTransferMessage) error) error {
	return c.svc.HoldChatForMove(ctx, id, stopTurn, keep)
}

func (c movingChat) AbortChatHandoff(id domain.SessionID) { c.svc.AbortChatHandoff(id) }

func (c movingChat) HasChatMessage(ctx context.Context, id domain.SessionID, clientMessageID string) (bool, error) {
	return c.svc.HasChatMessage(ctx, id, clientMessageID)
}

func (c movingChat) NoteUnsentForMove(ctx context.Context, id domain.SessionID, key string, message domain.SessionTransferMessage) error {
	return c.svc.NoteUnsentForMove(ctx, id, key, message)
}

func (c movingChat) SettleMovedReports(ctx context.Context, id domain.SessionID, turnID, clientMessageID string, sent bool) error {
	return c.svc.SettleMovedReports(ctx, id, turnID, clientMessageID, sent)
}

// movingReports is an orchestrator with a worker report in its queue that is
// moved to another computer.
type movingReports struct {
	*queuedReports
	dataDir string
	kept    []domain.SessionTransferMessage
}

// movedCarriers are the queued messages that can hold a worker report.
var movedCarriers = map[string]func(q *queuedReports){
	"a typed message": func(q *queuedReports) {
		q.report("tests pass")
		q.send("fix the login")
	},
	"a report by itself": func(q *queuedReports) {
		q.report("tests pass")
		q.startWakes().retry()
	},
}

func newMovingReports(t *testing.T, carrier string) *movingReports {
	t.Helper()
	q := newQueuedReports(t)
	movedCarriers[carrier](q)
	q.reportTurn("tests pass")
	return &movingReports{queuedReports: q, dataDir: t.TempDir()}
}

// saveQueue writes the file a move keeps the queue in.
func (m *movingReports) saveQueue(messages []domain.SessionTransferMessage) error {
	m.kept = messages
	saved := struct {
		Key         string
		Messages    []domain.SessionTransferMessage
		SourceTurns []string
		// The file has one of these for each message.
		SourceDeliveryContent []string
	}{Key: "move", Messages: messages, SourceDeliveryContent: make([]string, len(messages))}
	for _, message := range messages {
		saved.SourceTurns = append(saved.SourceTurns, message.SourceTurnID)
	}
	raw, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	dir := filepath.Join(m.dataDir, "transfer-queues")
	return errors.Join(os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, string(testSession)+".json"), raw, 0o600))
}

// open starts the move: it stops the running turn and takes the queue.
func (m *movingReports) open() {
	m.t.Helper()
	ctx := context.Background()
	if err := m.st.RecordPendingTransfer(ctx, testSession, domain.SessionMovedTo{TransferID: moveID, HostID: "h_b"}, time.Now().UTC()); err != nil {
		m.t.Fatal(err)
	}
	if err := m.svc.HoldChatForMove(ctx, testSession, true, m.saveQueue); err != nil {
		m.t.Fatal(err)
	}
	if len(m.kept) != 1 {
		m.t.Fatalf("kept %+v, want the queued message", m.kept)
	}
}

// giveUp ends the move here, and returns what is queued in the chat after it.
func (m *movingReports) giveUp() string {
	m.t.Helper()
	ctx := context.Background()
	m.svc.AbortChatHandoff(testSession)
	manager := sessionmanager.New(sessionmanager.Deps{Store: m.st, Chat: movingChat{relayedChat{svc: m.svc}}, DataDir: m.dataDir})
	if err := manager.CancelTransfer(ctx, testSession, moveID); err != nil {
		m.t.Fatal(err)
	}
	if err := manager.WaitBackgroundWorkers(ctx); err != nil {
		m.t.Fatal(err)
	}
	next, err := m.st.NextQueuedTurn(ctx, m.ctrl.ConversationID())
	if err != nil {
		return ""
	}
	return next.TurnID
}

// stopped has the agent confirm that the turn the move stopped is over.
func (m *movingReports) stopped() {
	m.t.Helper()
	m.endRunningTurn(domain.TurnStateInterrupted)
	// The move recorded that before the agent did, so wait for the chat to hear it.
	m.awaitSnapshot(m.t, func(store.ConversationSnapshot) bool { return m.ctrl.State() == ports.ChatControllerReady })
}

// once sends one more message, lets the agent finish everything and checks that
// it was told of the report once.
func (m *movingReports) once() {
	m.t.Helper()
	m.send("go on")
	m.comesOnce("tests pass", []string{"provider-turn-2", "provider-turn-3", "provider-turn-4", "provider-turn-5"})
}

func (m *movingReports) state(want domain.ReportDeliveryState) {
	m.t.Helper()
	got, found, err := m.st.GetReport(context.Background(), "tests pass")
	if err != nil || !found || got.DeliveryState != want {
		m.t.Fatalf("the report is %s, want %s (found %v, err %v)", got.DeliveryState, want, found, err)
	}
}

func (m *movingReports) session(change func(*domain.SessionRecord)) {
	m.t.Helper()
	record, _, err := m.st.GetSession(context.Background(), testSession)
	if err != nil {
		m.t.Fatal(err)
	}
	change(&record)
	if err := m.st.UpdateSession(context.Background(), record); err != nil {
		m.t.Fatal(err)
	}
}

// restart is what a start of the service does to reports that were being delivered.
func (m *movingReports) restart() {
	m.t.Helper()
	if _, err := m.st.RequeueClaimedReports(context.Background()); err != nil {
		m.t.Fatal(err)
	}
}

// ended is what ending the session does.
func (m *movingReports) ended() {
	m.session(func(record *domain.SessionRecord) { record.IsTerminated = true })
	if err := m.st.AbandonSubagentReports(context.Background(), testSession); err != nil {
		m.t.Fatal(err)
	}
}

// nextOrchestrator returns what the project's next orchestrator is woken with.
func (m *movingReports) nextOrchestrator() []string {
	m.t.Helper()
	ctx := context.Background()
	if _, err := m.st.CreateSession(ctx, domain.SessionRecord{
		ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
	}); err != nil {
		m.t.Fatal(err)
	}
	wakes := newReportWakes(m.t, m.st, m.svc)
	wakes.reports = reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: m.st, Delivery: m.wakes, Now: func() time.Time { return wakes.now }})
	for range 3 {
		wakes.retry()
	}
	var got []string
	for len(m.wakes) > 0 {
		got = append(got, <-m.wakes)
	}
	return got
}

// A move that is given up gives the chat its message back with the worker report
// in it, so the next message does not bring the report again.
func TestAReportComesOnceWhenAMoveIsGivenUp(t *testing.T) {
	for carrier := range movedCarriers {
		for name, next := range nextMessages {
			t.Run(carrier+", then "+name, func(t *testing.T) {
				m := newMovingReports(t, carrier)
				m.open()
				m.giveUp()
				m.stopped()
				next(m.queuedReports)
				m.once()
			})
		}
	}
}

// A move that succeeds takes the report along in the message, so the project it
// left does not send it to its next orchestrator again.
func TestAReportThatMovedDoesNotGoOutInTheOldProject(t *testing.T) {
	for carrier := range movedCarriers {
		for _, restarted := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, service restarted %v", carrier, restarted), func(t *testing.T) {
				m := newMovingReports(t, carrier)
				m.open()
				if restarted {
					m.restart()
				}
				if err := m.svc.SettleMovedReports(context.Background(), testSession, m.kept[0].SourceTurnID, "", true); err != nil {
					t.Fatal(err)
				}
				m.ended()
				if got := m.nextOrchestrator(); len(got) != 0 {
					t.Fatalf("the next orchestrator is told %q", got)
				}
			})
		}
	}
}

// The agent never gets the message that came back. The report in it is still
// owed and goes with the next one.
func TestAReportIsOwedWhenTheReturnedMessageIsNotSent(t *testing.T) {
	for name, drop := range map[string]func(m *movingReports, back string){
		"deleted": func(m *movingReports, back string) {
			m.delete(back)
			m.stopped()
		},
		"stopped": func(m *movingReports, back string) {
			m.stopRunning(func() {})
			m.awaitClosed(back)
		},
		"refused": func(m *movingReports, back string) {
			m.refuseSends(errRefused)
			m.stopped()
			_, _ = m.svc.Send(context.Background(), testSession, ports.ChatUserMessage{Text: "now", Origin: domain.MessageOriginHuman})
			m.awaitFailed(back)
			m.refuseSends(nil)
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.open()
			back := m.giveUp()
			m.owes("tests pass", back)
			drop(m, back)
			m.once()
		})
	}
}

// The other agent a message was for is not told by a move, and the report in it
// goes with the next message. One that may have been typed is not sent again.
func TestAReportInAMessageThatIsOnlyNoted(t *testing.T) {
	for name, want := range map[string]domain.ReportDeliveryState{"for another agent": domain.ReportPending, "unsure": domain.ReportAcknowledged} {
		t.Run(name, func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.open()
			m.kept[0].Unsure = name == "unsure"
			if !m.kept[0].Unsure {
				m.kept[0].ForAgent = domain.HarnessClaudeCode
			}
			if err := m.saveQueue(m.kept); err != nil {
				t.Fatal(err)
			}
			if back := m.giveUp(); back != "" {
				t.Fatalf("%s was sent", back)
			}
			m.state(want)
		})
	}
}

// A report filed while the move is open is not part of it.
func TestAReportFiledDuringAMoveGoesItsOwnWay(t *testing.T) {
	m := newMovingReports(t, "a typed message")
	m.open()
	m.report("ready to merge")
	m.owes("ready to merge", "")
	m.giveUp()
	m.owes("ready to merge", "")
	m.stopped()
	m.once()
	m.got(1, "ready to merge")
}

// While the agent stays stopped after a move was given up, its message waits and
// the report waits in it. Whatever ends that wait ends the hold.
func TestAMoveDoesNotHoldAReportForGood(t *testing.T) {
	ctx := context.Background()
	for name, end := range map[string]func(m *movingReports){
		"the message is back": func(m *movingReports) {
			m.session(func(record *domain.SessionRecord) { record.Activity.State = domain.ActivityIdle })
			m.owes("tests pass", m.giveUp())
			m.stopped()
			m.once()
		},
		"the session ends": func(m *movingReports) {
			m.ended()
			m.state(domain.ReportPending)
		},
		"the session is deleted": func(m *movingReports) {
			m.session(func(record *domain.SessionRecord) { record.IsTerminated = true })
			if deleted, err := m.st.DeleteTerminatedSession(ctx, testSession); err != nil || !deleted {
				m.t.Fatalf("deleted %v, %v", deleted, err)
			}
			m.state(domain.ReportPending)
		},
		"the service starts": func(m *movingReports) {
			m.restart()
			m.state(domain.ReportPending)
			m.ended()
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.open()
			m.session(func(record *domain.SessionRecord) {
				record.Activity = domain.Activity{State: domain.ActivityExited, LastActivityAt: time.Now().UTC()}
			})
			if back := m.giveUp(); back != "" {
				t.Fatalf("%s went to a stopped agent", back)
			}
			m.state(domain.ReportClaimed)
			if err := m.st.AbandonSubagentReports(ctx, testSession); err != nil { // a Stop does this too
				t.Fatal(err)
			}
			m.state(domain.ReportClaimed)
			end(m)
			if name == "the message is back" {
				return
			}
			if got := m.nextOrchestrator(); len(got) != 1 {
				t.Fatalf("the next orchestrator is told %q, want the report once", got)
			}
		})
	}
}

// The service quits at each step of a move that is then given up.
func TestAReportIsNotLostWhenTheServiceQuitsDuringAMove(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		quit func(m *movingReports)
		want int
	}{
		// The queue still has the whole message, and the file has it too.
		"queue saved": {want: 2, quit: func(m *movingReports) {
			err := m.svc.HoldChatForMove(ctx, testSession, true, func(messages []domain.SessionTransferMessage) error {
				if err := m.saveQueue(messages); err != nil {
					return err
				}
				return errRefused
			})
			if err == nil {
				m.t.Fatal("the queue was cancelled")
			}
		}},
		"queue cancelled": {want: 1, quit: (*movingReports).open},
		"message back, report not yet": {want: 1, quit: func(m *movingReports) {
			m.open()
			m.svc.AbortChatHandoff(testSession)
			if _, err := m.svc.RelaySessionChatTurn(ctx, testSession, m.kept[0].Text, "transfer:move:returned:1", ports.MessageDeliveryOptions{AuthoredByUser: true}); err != nil {
				m.t.Fatal(err)
			}
		}},
		// The next message takes the report before the one in the file is back.
		"queue cancelled, a message first": {want: 2, quit: func(m *movingReports) {
			m.open()
			m.svc.AbortChatHandoff(testSession)
			m.restart()
			m.send("before")
		}},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			tc.quit(m)
			m.restart()
			m.giveUp()
			m.stopped()
			m.send("go on")
			wakes := m.startWakes()
			for _, turn := range []string{"provider-turn-2", "provider-turn-3"} {
				wakes.now = wakes.now.Add(time.Hour)
				wakes.retry()
				if m.atWork("") == turn {
					m.finishTurn(turn, 1)
					m.atWork(turn)
				}
			}
			m.got(tc.want, "tests pass")
		})
	}
}

// The wake with the report is in the chat, but not yet marked as delivered, when
// a move takes it. The mark that comes late does not touch the move's hold.
func TestALateAcknowledgementLeavesAMovedReportHeld(t *testing.T) {
	ctx := context.Background()
	q := newQueuedReports(t)
	q.report("tests pass")
	now := time.Now().UTC().Add(time.Second)
	if claimed, err := q.st.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: testProject}, "claim", now); err != nil || len(claimed) != 1 {
		t.Fatalf("claimed %+v, %v", claimed, err)
	}
	turnID, err := q.svc.RelaySessionChatTurn(ports.WithReportClaim(ctx, "claim"), testSession, "Reports: tests pass", "wake", ports.MessageDeliveryOptions{})
	if err != nil || turnID == "" {
		t.Fatalf("queued as %q, %v", turnID, err)
	}
	m := &movingReports{queuedReports: q, dataDir: t.TempDir()}
	m.state(domain.ReportClaimed)
	m.open()
	if n, err := q.st.AcknowledgeReportBatch(ctx, testProject, "claim", time.Now().UTC(), turnID); err != nil || n != 0 {
		t.Fatalf("acknowledged %d, %v", n, err)
	}
	if n, err := q.st.ReleaseReportBatch(ctx, testProject, "claim", time.Now().UTC(), "late"); err != nil || n != 0 {
		t.Fatalf("released %d, %v", n, err)
	}
	m.state(domain.ReportClaimed)
	m.giveUp()
	m.stopped()
	m.once()
}
