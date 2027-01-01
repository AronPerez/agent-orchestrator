package chat_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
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
	return moving(t, q)
}

// moving waits for the chat to hear that its turn runs. Until then it looks as
// ready as after that turn.
func moving(t *testing.T, q *queuedReports) *movingReports {
	t.Helper()
	q.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return q.ctrl.State() == ports.ChatControllerBusy })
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

// comesBack is giveUp up to where the chat has saved the message.
func (m *movingReports) comesBack() string {
	m.t.Helper()
	m.svc.AbortChatHandoff(testSession)
	back, err := m.svc.RelaySessionChatTurn(context.Background(), testSession, m.kept[0].Text, "transfer:move:returned:1",
		ports.MessageDeliveryOptions{AuthoredByUser: true, MovedFromTurnID: m.kept[0].SourceTurnID})
	if err != nil {
		m.t.Fatal(err)
	}
	return back
}

// failed is the only message the chat shows as failed.
func (m *movingReports) failed() string {
	m.t.Helper()
	snapshot, err := m.st.LoadConversationSnapshot(context.Background(), m.ctrl.ConversationID())
	if err != nil {
		m.t.Fatal(err)
	}
	var failed []string
	for _, turn := range snapshot.Turns {
		if turn.State == domain.TurnStateFailed {
			failed = append(failed, turn.ID)
		}
	}
	if len(failed) != 1 {
		m.t.Fatalf("failed messages %q, want one", failed)
	}
	return failed[0]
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
	m := moving(t, q)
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

// Nothing runs when the move is given up, so the message goes to the agent at
// once. A refused one is tried again after two seconds and found in the chat.
func TestAReportComesOnceWhenItsMessageReturnsToAnIdleChat(t *testing.T) {
	for carrier := range movedCarriers {
		for name, next := range nextMessages {
			for answer, sendErr := range map[string]error{"taken": nil, "refused": errRefused, "connection lost": errors.New("connection reset")} {
				t.Run(fmt.Sprintf("%s, %s, then %s", carrier, answer, name), func(t *testing.T) {
					t.Parallel()
					m := newMovingReports(t, carrier)
					m.open()
					m.stopped()
					m.refuseSends(sendErr)
					if back := m.giveUp(); back != "" {
						t.Fatalf("%s waits in an idle chat", back)
					}
					m.refuseSends(nil)
					switch answer {
					case "refused":
						m.staysHeld(1, "tests pass")
					case "connection lost": // The agent may have it.
						m.owes("tests pass", m.failed())
						m.staysHeld(1)
						next(m.queuedReports)
						m.send("go on")
						m.got(0, "tests pass")
						return
					}
					next(m.queuedReports)
					m.once()
				})
			}
		}
	}
}

// Retry stays refused for a returned message the agent refused.
func TestRetryDoesNotBringAReturnedReportASecondTime(t *testing.T) {
	m := newMovingReports(t, "a typed message")
	m.open()
	m.stopped()
	m.refuseSends(errRefused)
	m.giveUp()
	m.refuseSends(nil)
	failed := m.failed()
	retry := func() {
		t.Helper()
		if _, err := m.svc.RetryTurn(context.Background(), testSession, failed); !errors.Is(err, chatsvc.ErrRetryDeliveryUncertain) {
			t.Fatalf("retry = %v, want %v", err, chatsvc.ErrRetryDeliveryUncertain)
		}
	}
	retry()
	m.send("go on")
	m.finishTurn("provider-turn-2", 2)
	m.atWork("provider-turn-2")
	retry()
	m.comesOnce("tests pass", []string{"provider-turn-3"})
}

// The agent takes the returned message and then fails to start on it. As for any
// message, Retry brings the report and no other message does.
func TestARetriedReturnedMessageBringsItsReportItself(t *testing.T) {
	agent := newFakeConversation()
	var broken bool
	var started []string
	h := newHarnessWithConversation(t, &deferredConversation{fakeConversation: agent, start: func(string) error {
		if broken {
			return errors.New("the agent did not start")
		}
		sent := agent.sentTexts()
		started = append(started, sent[len(sent)-1])
		return nil
	}})
	h.conv = agent
	m := moving(t, queueReportsOn(t, h))
	movedCarriers["a typed message"](m.queuedReports)
	m.open()
	m.stopped()
	broken = true
	m.giveUp()
	broken = false
	failed := m.failed()
	m.staysHeld(1)
	m.owes("tests pass", failed)

	m.send("go on")
	m.conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "provider-turn-3"},
		ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-3", TurnState: domain.TurnStateCompleted})
	m.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return s.Turns[len(s.Turns)-1].State == domain.TurnStateCompleted
	})
	if _, err := m.svc.RetryTurn(context.Background(), testSession, failed); err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(strings.Join(started, "\n"), "tests pass"); got != 1 {
		t.Fatalf("the agent started with the report %d times: %q", got, started)
	}
}

// A usage limit holds the queue of the idle chat, and another message waits in
// it. The returned one is the person's, so it joins the queue and starts it.
func TestAReportReturnsToAHeldQueue(t *testing.T) {
	ctx := context.Background()
	for answer, sendErr := range map[string]error{"taken": nil, "refused": errRefused} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			m := newMovingReports(t, "a typed message")
			m.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-1",
				TurnState: domain.TurnStateFailed, Err: errors.New(timedUsageLimit)})
			m.awaitSnapshot(t, func(store.ConversationSnapshot) bool { return m.ctrl.State() == ports.ChatControllerReady })
			m.open()
			m.svc.AbortChatHandoff(testSession)
			if _, err := m.svc.RelayChatTurn(ctx, testSession, "CI failed"); err != nil {
				t.Fatal(err)
			}
			if _, err := m.st.NextQueuedTurn(ctx, m.ctrl.ConversationID()); err != nil {
				t.Fatalf("the other message does not wait: %v", err)
			}
			m.refuseSends(sendErr)
			m.giveUp()
			m.refuseSends(nil)
			if answer == "refused" {
				m.owes("tests pass", "")
			}
			m.once()
		})
	}
}

// A sleeping chat keeps the returned message until it is awake.
func TestAReportReturnsToASleepingChat(t *testing.T) {
	ctx := context.Background()
	for name, wakeErr := range map[string]error{"it wakes": nil, "it cannot wake": ports.ErrChatAuthRequired} {
		t.Run(name, func(t *testing.T) {
			resumed := newFakeConversation()
			resumed.turnSeq = 1
			h, asleep := hibernationHarnessWith(t, "", func(opts *chatsvc.Options) {
				driver := opts.Drivers.(fakeRegistry).driver.(fakeDriver)
				driver.resume = func(ports.ChatResumeConfig) (ports.ChatConversation, error) { return resumed, nil }
				opts.Drivers = fakeRegistry{driver: driver}
			})
			makeOrchestrator(t, h)
			m := moving(t, queueReportsOn(t, h))
			movedCarriers["a typed message"](m.queuedReports)
			m.open()
			m.stopped()
			m.svc.AbortChatHandoff(testSession)
			awaitWake := func() {
				if err := m.svc.WaitForWake(ctx, testSession); err != nil {
					t.Fatal(err)
				}
			}
			wakeOnNewRelease(t, h, asleep, ports.ErrChatAuthRequired)
			m.session(func(record *domain.SessionRecord) { // Quiet by the clock of this chat.
				record.Activity = domain.Activity{State: domain.ActivityIdle, LastActivityAt: m.now().Add(-time.Hour)}
			})
			// Giving a move up looks at the queue once more, and the chat stays awake for that.
			m.awaitSnapshot(t, func(store.ConversationSnapshot) bool {
				stopped, err := m.svc.RestartForNewPrompt(ctx, testSession)
				return err == nil && stopped
			})
			awaitWake()

			before := m.conv
			m.conv = resumed
			wakeOnNewRelease(t, h, asleep, wakeErr)
			m.giveUp()
			awaitWake()
			if wakeErr != nil {
				m.awaitFailed(m.failed())
				m.staysHeld(1, "tests pass")
				wakeOnNewRelease(t, h, asleep, nil)
			}
			m.send("go on")
			awaitWake()
			m.comesOnce("tests pass", []string{"provider-turn-2", "provider-turn-3"}, before)
		})
	}
}

// The report is with the returned message from the moment the chat has it. What
// happens to either before the move is done with them changes nothing.
func TestAReportIsBoundWhenItsMessageIsBack(t *testing.T) {
	for name, then := range map[string]func(m *movingReports){
		"the service quits": func(m *movingReports) {
			m.owes("tests pass", m.comesBack())
			m.restart()
			m.startWakes().retry()
			m.giveUp()
			m.stopped()
		},
		"the service quits after it was sent": func(m *movingReports) {
			m.stopped()
			m.owes("tests pass", m.comesBack())
			m.restart()
			m.startWakes().retry()
			m.giveUp()
		},
		"deleted": func(m *movingReports) {
			m.delete(m.comesBack())
			m.owes("tests pass", "")
			m.giveUp()
			m.owes("tests pass", "")
			m.stopped()
		},
		"stopped": func(m *movingReports) {
			back := m.comesBack()
			m.stopRunning(func() {})
			m.awaitClosed(back)
			m.giveUp()
			m.owes("tests pass", "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.open()
			then(m)
			m.once()
		})
	}
}

// Without a report in it, a refused message that came back fails like any other
// relayed one. Its one-time notes stay given, as they do when it is taken.
func TestAReturnedMessageWithoutAReportIsRefusedLikeAnyOther(t *testing.T) {
	refused := func(returned bool) string {
		n := newQueuedNotes(t)
		n.send("first try")
		m := moving(t, n.queuedReports)
		m.open()
		m.stopped()
		m.svc.AbortChatHandoff(testSession)
		options := ports.MessageDeliveryOptions{AuthoredByUser: true}
		if returned {
			options.MovedFromTurnID = m.kept[0].SourceTurnID
		}
		m.refuseSends(errRefused)
		turnID, err := m.svc.RelaySessionChatTurn(context.Background(), testSession, m.kept[0].Text, "back", options)
		m.refuseSends(nil)
		if !errors.Is(err, errRefused) {
			t.Fatalf("answered %v, want the refusal", err)
		}
		n.has(m.failed(), 1)
		n.has(n.send("next"), 0)
		snapshot, readErr := m.st.LoadConversationSnapshot(context.Background(), m.ctrl.ConversationID())
		if readErr != nil {
			t.Fatal(readErr)
		}
		rows := fmt.Sprintf("answer %q %v", turnID, err)
		for _, turn := range snapshot.Turns {
			rows += fmt.Sprintf("\n%s %q %q %s", turn.State, turn.ErrorMessage, turn.ProviderTurnID, turn.ProviderDeliveryState)
		}
		return rows
	}
	if got, want := refused(true), refused(false); got != want {
		t.Fatalf("returned:\n%s\nany other:\n%s", got, want)
	}
}

func (m *movingReports) restartRetainingMove() {
	m.t.Helper()
	_, err := m.st.RecoverReportClaims(context.Background(), m.now().Add(time.Second), func(id domain.SessionID, turn string) bool {
		return sessionmanager.MovedQueueHasTurn(m.dataDir, id, turn)
	})
	if err != nil {
		m.t.Fatal(err)
	}
}

func TestReportRemainsWithMovingMessageAfterRestartDeliveryPass(t *testing.T) {
	for _, outcome := range []string{"succeeds", "given up"} {
		t.Run(outcome, func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.open()
			m.session(func(record *domain.SessionRecord) { record.Activity.State = domain.ActivityExited })
			m.restartRetainingMove()
			wakes := newReportWakes(t, m.st, m.svc)
			wakes.now = m.now().Add(2 * time.Second)
			wakes.retry()
			report, found, err := m.st.GetReport(context.Background(), "tests pass")
			if err != nil || !found {
				t.Fatalf("report: found=%v err=%v", found, err)
			}
			if report.DeliveryState != domain.ReportClaimed || report.ClaimToken != "moved:"+string(testSession) {
				t.Fatalf("after restart and delivery pass, report = %+v; want it held by the move", report)
			}
			if outcome == "succeeds" {
				if err := m.svc.SettleMovedReports(context.Background(), testSession, m.kept[0].SourceTurnID, "", true); err != nil {
					t.Fatal(err)
				}
				m.ended()
				if got := m.nextOrchestrator(); len(got) != 0 {
					t.Fatalf("next orchestrator received %q", got)
				}
			} else {
				m.session(func(record *domain.SessionRecord) { record.Activity.State = domain.ActivityIdle })
				m.giveUp()
				m.stopped()
				m.once()
			}
		})
	}
}

func TestReportForMovingManagerDoesNotReachOrchestratorDuringMove(t *testing.T) {
	q := newQueuedReports(t)
	m := moving(t, q)
	m.session(func(record *domain.SessionRecord) { record.Kind = domain.KindWorker })
	now := time.Now().UTC()
	if _, err := m.st.CreateReport(context.Background(), domain.ReportRecord{ID: "tests pass", SessionID: m.worker, ProjectID: testProject, TargetSessionID: testSession, State: domain.ReportCheckpoint, Note: "tests pass", CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1}); err != nil {
		t.Fatal(err)
	}
	m.startWakes().retry()
	m.reportTurn("tests pass")
	m.open()
	m.session(func(record *domain.SessionRecord) { record.Activity.State = domain.ActivityExited })
	if _, err := m.st.CreateSession(context.Background(), domain.SessionRecord{ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat}); err != nil {
		t.Fatal(err)
	}
	m.restartRetainingMove()
	wakes := newReportWakes(t, m.st, m.svc)
	wakes.now = m.now().Add(2 * time.Second)
	wakes.reports = reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: m.st, Delivery: m.wakes, Now: func() time.Time { return wakes.now }})
	wakes.retry()
	select {
	case got := <-m.wakes:
		t.Fatalf("orchestrator received %q while its manager was moving", got)
	default:
	}
	report, found, err := m.st.GetReport(context.Background(), "tests pass")
	if err != nil || !found || report.DeliveryState != domain.ReportClaimed || report.ClaimToken != "moved:"+string(testSession) {
		t.Fatalf("report after pass: %+v, found=%v err=%v", report, found, err)
	}
}

func TestRecoveredMoveWithUnreadableQueueReleasesReport(t *testing.T) {
	for _, kind := range []string{"missing", "unreadable", "older"} {
		t.Run(kind, func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.open()
			path := filepath.Join(m.dataDir, "transfer-queues", string(testSession)+".json")
			var err error
			switch kind {
			case "missing":
				err = os.Remove(path)
			case "unreadable":
				err = os.WriteFile(path, []byte("{"), 0o600)
			case "older":
				err = os.WriteFile(path, []byte(`{"Key":"old","Messages":[{"Text":"fix the login"}]}`), 0o600)
			}
			if err != nil {
				t.Fatal(err)
			}
			m.restartRetainingMove()
			m.state(domain.ReportPending)
			m.ended()
			if got := m.nextOrchestrator(); len(got) != 1 || !strings.Contains(got[0], "tests pass") {
				t.Fatalf("next orchestrator got %q, want report once", got)
			}
		})
	}
}

func TestRecoveryReleasesOldOrCompletedMoves(t *testing.T) {
	for _, kind := range []string{"old", "completed"} {
		t.Run(kind, func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.open()
			if kind == "old" {
				m.advance(time.Hour + time.Second)
			} else {
				ok, err := m.st.FinishPendingTransfer(context.Background(), testSession, domain.SessionMovedTo{TransferID: moveID, HostID: "h_b", SessionID: "destination"}, m.now())
				if err != nil || !ok {
					t.Fatalf("finish transfer: %v, %v", ok, err)
				}
			}
			m.restartRetainingMove()
			m.state(domain.ReportPending)
		})
	}
}

func TestRecoverySecondStartDoesNotExtendExpiry(t *testing.T) {
	m := newMovingReports(t, "a typed message")
	m.open()
	claimed := m.now()
	m.restartRetainingMove()
	m.advance(40 * time.Minute)
	m.restartRetainingMove()
	m.state(domain.ReportClaimed)
	if _, err := m.st.ExpireRecoveredMovedReports(context.Background(), m.now().Add(time.Second), claimed.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	m.state(domain.ReportPending)
}

func TestRecoveredMoveExpiryWakesAndDelivers(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		t.Run(fmt.Sprintf("given up while stopped %v", cancelled), func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.advance(time.Since(m.now()))
			m.open()
			m.session(func(record *domain.SessionRecord) { record.Activity.State = domain.ActivityExited })
			started := m.now().Add(time.Second)
			m.restartRetainingMove()
			if cancelled {
				if back := m.giveUp(); back != "" {
					t.Fatalf("returned to stopped agent: %q", back)
				}
			}
			if _, err := m.st.CreateSession(context.Background(), domain.SessionRecord{ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat}); err != nil {
				t.Fatal(err)
			}
			now := started
			coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: m.st, Delivery: m.wakes, Now: func() time.Time { return now }, ServiceStartedAt: started})
			delay, err := coordinator.RunDue(context.Background())
			if err != nil || delay <= 0 || delay > time.Hour {
				t.Fatalf("next wake = %v, err=%v", delay, err)
			}
			now = now.Add(delay + time.Second)
			if _, err := coordinator.RunDue(context.Background()); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-m.wakes:
				if strings.Count(got, "tests pass") != 1 {
					t.Fatalf("delivered %q", got)
				}
			default:
				t.Fatal("report was not delivered after the hour")
			}
			select {
			case got := <-m.wakes:
				t.Fatalf("delivered twice: %q", got)
			default:
			}
		})
	}
}

func TestMoveWithoutRestartRemainsHeldPastHour(t *testing.T) {
	m := newMovingReports(t, "a typed message")
	m.advance(time.Since(m.now()))
	started := m.now().Add(-time.Second)
	m.open()
	now := m.now().Add(2 * time.Hour)
	coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: m.st, Delivery: m.wakes, Now: func() time.Time { return now }, ServiceStartedAt: started})
	if _, err := coordinator.RunDue(context.Background()); err != nil {
		t.Fatal(err)
	}
	m.state(domain.ReportClaimed)
	select {
	case got := <-m.wakes:
		t.Fatalf("delivered without a restart: %q", got)
	default:
	}
}

func TestMoveExpiryAndSettlementOrder(t *testing.T) {
	for _, settleFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("settle before claim %v", settleFirst), func(t *testing.T) {
			m := newMovingReports(t, "a typed message")
			m.advance(time.Since(m.now()))
			m.open()
			m.session(func(record *domain.SessionRecord) { record.Activity.State = domain.ActivityExited })
			started := m.now().Add(time.Second)
			m.restartRetainingMove()
			now := started.Add(time.Hour)
			if _, err := m.st.ExpireRecoveredMovedReports(context.Background(), started, now); err != nil {
				t.Fatal(err)
			}
			if settleFirst {
				if err := m.svc.SettleMovedReports(context.Background(), testSession, m.kept[0].SourceTurnID, "", true); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := m.st.CreateSession(context.Background(), domain.SessionRecord{ProjectID: testProject, Kind: domain.KindOrchestrator, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat}); err != nil {
				t.Fatal(err)
			}
			coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: m.st, Delivery: m.wakes, Now: func() time.Time { return now }, ServiceStartedAt: started})
			if _, err := coordinator.RunDue(context.Background()); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-m.wakes:
				if settleFirst || strings.Count(got, "tests pass") != 1 {
					t.Fatalf("unexpected delivery: %q", got)
				}
			default:
				if !settleFirst {
					t.Fatal("expired report was not delivered")
				}
			}
			if !settleFirst {
				if err := m.svc.SettleMovedReports(context.Background(), testSession, m.kept[0].SourceTurnID, "", true); err != nil {
					t.Fatal(err)
				}
			}
			if strings.Count(m.kept[0].Text, "tests pass") != 1 {
				t.Fatalf("moved message did not retain its report: %q", m.kept[0].Text)
			}
		})
	}
}
