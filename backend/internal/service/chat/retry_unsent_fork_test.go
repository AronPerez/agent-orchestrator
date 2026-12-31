package chat_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

var agentAfterRestart = map[string]func() (ports.ChatConversation, *fakeConversation){
	"the agent is gone": func() (ports.ChatConversation, *fakeConversation) {
		agent := newFakeConversation()
		agent.turnSeq = 10
		return agent, agent
	},
	"the agent kept running": func() (ports.ChatConversation, *fakeConversation) {
		agent := keptAgent()
		return agent, agent.fakeConversation
	},
}

// stoppedDuringASend is a service that stopped with two waiting messages, after
// before did to them what it had got to, and started again.
func stoppedDuringASend(t *testing.T, agent ports.ChatConversation, before func(ctx context.Context, st *store.Store, conversation, second, third string) error) (h *harness, second, third string) {
	t.Helper()
	ctx := context.Background()
	w := leaveMessagesWaiting(t, &ports.ChatEvent{TurnState: domain.TurnStateCompleted})
	waiting, err := w.st.ListQueuedBatch(ctx, w.running.ConversationID, 0)
	if err != nil || len(waiting) != 2 {
		t.Fatalf("waiting = %+v, %v, want two messages", waiting, err)
	}
	second, third = waiting[0].TurnID, waiting[1].TurnID
	if err := before(ctx, w.st, w.running.ConversationID, second, third); err != nil {
		t.Fatal(err)
	}
	return w.reconnect(t, agent), second, third
}

func take(ctx context.Context, st *store.Store, conversation string, dispatch bool, limit int) error {
	_, err := st.ClaimQueuedBatch(ctx, conversation, dispatch, limit, time.Now().UTC())
	return err
}

// sendsToday moves the chat's fixed clock to now, after the service began to save attempts.
func sendsToday(h *harness) { h.advance(time.Since(h.now())) }

// requireOffered checks whether the chat that the apps read says Retry may send turnID.
func requireOffered(t *testing.T, svc *chatsvc.Service, turnID string, want bool) {
	t.Helper()
	chat, err := svc.Snapshot(context.Background(), testSession)
	if err != nil {
		t.Fatal(err)
	}
	if turn, ok := turnByID(store.ConversationSnapshot{Turns: chat.Turns}, turnID); !ok || turn.NeverSent != want {
		t.Fatalf("the chat says never sent = %v (found %v), want %v", turn.NeverSent, ok, want)
	}
}

func requireRetryRefused(t *testing.T, h *harness, turnID string) {
	t.Helper()
	failedTurnSnapshot(t, h, turnID)
	requireOffered(t, h.svc, turnID, false)
	if turn, err := h.svc.RetryTurn(context.Background(), testSession, turnID); !errors.Is(err, chatsvc.ErrRetryDeliveryUncertain) {
		t.Fatalf("Retry = %+v, %v, want %v", turn, err, chatsvc.ErrRetryDeliveryUncertain)
	}
}

// Nobody knows whether the agent has these, so Retry must not send them again.
func TestRetryRefusesAMessageThatMayHaveBeenSentBeforeAStop(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(ctx context.Context, st *store.Store, conversation, second, third string) error
		both   bool
	}{
		"its send was tried": {before: func(ctx context.Context, st *store.Store, conversation, second, _ string) error {
			return errors.Join(take(ctx, st, conversation, true, 1), st.MarkTurnProviderDeliveryAttempted(ctx, second))
		}},
		"the send of the first of its group was tried": {both: true, before: func(ctx context.Context, st *store.Store, conversation, second, _ string) error {
			return errors.Join(take(ctx, st, conversation, true, 0), st.MarkTurnProviderDeliveryAttempted(ctx, second))
		}},
		"it was on its way into a running turn": {before: func(ctx context.Context, st *store.Store, conversation, second, _ string) error {
			_, err := st.ReserveQueuedTurnForPromotion(ctx, conversation, second, time.Now().UTC())
			return err
		}},
		"its group was on its way into a running turn": {both: true, before: func(ctx context.Context, st *store.Store, conversation, _, _ string) error {
			return take(ctx, st, conversation, false, 0)
		}},
	} {
		for after, agent := range agentAfterRestart {
			t.Run(name+", "+after, func(t *testing.T) {
				conv, fake := agent()
				h, second, third := stoppedDuringASend(t, conv, tc.before)
				requireRetryRefused(t, h, second)
				if tc.both {
					requireRetryRefused(t, h, third)
				}
				time.Sleep(quietWait)
				sent := fake.sentTexts()
				if slices.Contains(sent, "second") || tc.both && len(sent) != 0 {
					t.Fatalf("the agent got %q", sent)
				}
			})
		}
	}
}

// Its report goes with another message, so sending the text again repeats it.
func TestRetryRefusesAnUnsentMessageThatGaveItsReportBack(t *testing.T) {
	for name, taken := range map[string]bool{"it only waited": false, "it was taken": true} {
		for carrier, send := range carriers {
			for format, news := range map[string]bool{"reports": false, "news": true} {
				t.Run(name+", "+carrier+", as "+format, func(t *testing.T) {
					n := newQueuedNotes(t)
					sendsToday(n.harness)
					n.report("tests pass")
					wakes := n.startWakes()
					if news {
						wakes.reports.SetWakeComposer(n.outcomes)
					}
					if err := send(n.queuedReports, wakes); err != nil {
						t.Fatal(err)
					}
					message := n.reportTurn("tests pass")
					if taken {
						if err := take(context.Background(), n.st, n.ctrl.ConversationID(), true, 0); err != nil {
							t.Fatal(err)
						}
					}
					agent := n.restarted(false)
					n.awaitBack("tests pass")
					requireRetryRefused(t, n.harness, message)
					if got := sentTo("tests pass", agent); got != 0 {
						t.Fatalf("the agent got the report %d times", got)
					}
				})
			}
		}
	}
}

// A retry repeats the reports that the agent got with its message, so none of them
// went back when the retry itself never left.
func TestRetrySendsARetryThatNeverLeftWithTheReportsItRepeats(t *testing.T) {
	ctx := context.Background()
	q := newQueuedReports(t)
	sendsToday(q.harness)
	q.report("tests pass")
	message := q.send("and then this")
	text := q.queued(message).Text
	q.finishRunningTurn()
	q.conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: "provider-turn-2", TurnState: domain.TurnStateFailed})
	q.awaitFailed(message)
	session, _, err := q.st.GetSession(ctx, testSession)
	if err != nil {
		t.Fatal(err)
	}
	if created, err := q.st.AppendRetryUserMessage(ctx, q.ctrl.ConversationID(), testSession, session.Metadata.ControllerGeneration, domain.ConversationMessage{
		ID: "message-again", Origin: domain.MessageOriginHuman, Text: text, ClientMessageID: "again",
	}, "turn-again", message, time.Now().UTC()); err != nil || !created {
		t.Fatalf("save the retry: %v, %v", created, err)
	}
	agent := q.restarted(false)

	failedTurnSnapshot(t, q.harness, "turn-again")
	requireOffered(t, q.svc, "turn-again", true)
	if _, err := q.svc.RetryTurn(ctx, testSession, "turn-again"); err != nil {
		t.Fatal(err)
	}
	if sent := agent.sentTexts(); !slices.Equal(sent, []string{text}) {
		t.Fatalf("the agent got %q, want the message with its report once", sent)
	}
}

// A message of before the update that made the service save each attempt can have
// been sent, although it looks like one that never left.
func TestRetryRefusesAMessageFromBeforeAttemptsWereSaved(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	for turnID, requested := range map[string]time.Time{"old": time.Date(2026, 11, 18, 19, 0, 0, 0, time.UTC), "new": time.Now().UTC()} {
		if _, err := h.st.AppendUserMessage(ctx, h.ctrl.ConversationID(), testSession, "before-the-update",
			domain.ConversationMessage{ID: "message-" + turnID, ClientMessageID: turnID, Text: turnID, Origin: domain.MessageOriginHuman}, turnID, requested); err != nil {
			t.Fatal(err)
		}
		if err := h.st.SettleTurnByID(ctx, turnID, domain.TurnStateFailed, "controller ended before the turn completed", time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	requireRetryRefused(t, h, "old")
	if _, err := h.svc.RetryTurn(ctx, testSession, "new"); err != nil {
		t.Fatalf("Retry of the same message from after the update = %v", err)
	}
	if sent := h.conv.sentTexts(); !slices.Equal(sent, []string{"new"}) {
		t.Fatalf("the agent got %q", sent)
	}
}

// The chat failed these before it gave them to an agent.
func TestRetrySendsAMessageWhoseAgentCouldNotWakeOnce(t *testing.T) {
	retriesOnce(t, func(ctx context.Context, st *store.Store, _, second, third string) error {
		return st.FailUnsentTurns(ctx, []string{second, third}, "could not wake the agent: provider exited", time.Now().UTC())
	})
}

// The notes of a message that never left are owed again. Retry takes them along,
// so no later message tells them a second time.
func TestARetryTellsTheNotesOfItsMessageOnce(t *testing.T) {
	ctx := context.Background()
	n := newQueuedNotes(t)
	sendsToday(n.harness)
	message := n.send("fix it")
	if err := n.st.SettleOrphanedTurns(ctx, testSession, "", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	n.restart()
	retry, err := n.svc.RetryTurn(ctx, testSession, message)
	if err != nil {
		t.Fatal(err)
	}
	n.has(retry.ID, 1)
	n.has(n.send("and then"), 0)
}

// The sender is told only once its own chat starts. By then Retry has brought the
// message, so asking to send it again would bring it twice.
func TestTheSenderOfARetriedMessageIsNotToldItNeverArrived(t *testing.T) {
	for name, retried := range map[string]bool{"retried": true, "left alone": false} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			sendsToday(h)
			sender := otherSession(t, h.st, "Builder", domain.SessionModeChat)
			waiting := queueBehindWork(t, h, relayed(sender, "please check"))
			h.svc.StopAll(context.Background())
			agent := newFakeConversation()
			agent.turnSeq = 10
			next := nextDaemon(t, h.st, &noteBox{}, agent, newFakeConversation())
			startChat(t, next, testSession)
			if retried {
				if _, err := next.RetryTurn(context.Background(), testSession, waiting[0]); err != nil {
					t.Fatal(err)
				}
			}
			startChat(t, next, sender)
			if got := notesIn(t, h.st, sender); (len(got) == 0) != retried {
				t.Fatalf("the sender was told %+v", got)
			}
		})
	}
}

// An answer to a decision is sent again until the chat says that it arrived. Once
// Retry has brought it, asking again must not send it a second time.
func TestAnAnswerDeliveredByRetryIsNotSentAgain(t *testing.T) {
	ctx := context.Background()
	h := newHarness(t)
	sendsToday(h)
	answer := ports.ChatUserMessage{
		Text: "Approved", ClientMessageID: "decision:entry", Origin: domain.MessageOriginAutomation, AuthoredByUser: true,
	}
	waiting := queueBehindWork(t, h, answer)
	h.svc.StopAll(ctx)
	agent := newFakeConversation()
	agent.turnSeq = 10
	h.svc = nextDaemon(t, h.st, &noteBox{}, agent)
	startChat(t, h.svc, testSession)
	arrived := func() (bool, error) {
		return h.svc.ConfirmSessionChatTurn(ctx, testSession, answer.Text, answer.ClientMessageID, ports.MessageDeliveryOptions{AuthoredByUser: true})
	}
	if got, err := arrived(); err != nil || got {
		t.Fatalf("arrived before Retry = %v, %v", got, err)
	}

	retry, err := h.svc.RetryTurn(ctx, testSession, waiting[0])
	if err != nil {
		t.Fatal(err)
	}
	agent.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: retry.ProviderTurnID, TurnState: domain.TurnStateCompleted})
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		turn, ok := turnByID(s, retry.ID)
		return ok && turn.State == domain.TurnStateCompleted
	})

	if got, err := arrived(); err != nil || !got {
		t.Errorf("arrived after Retry = %v, %v", got, err)
	}
	if sent, err := h.svc.SendIfIdle(ctx, testSession, answer); err != nil || !sent {
		t.Errorf("the same answer again = %v, %v, want it reported as delivered", sent, err)
	}
	if sent := agent.sentTexts(); !slices.Equal(sent, []string{"Approved"}) {
		t.Fatalf("the agent got %q, want the answer once", sent)
	}
}

// A note that says a message did not arrive is written again when it is lost.
func TestRetryRefusesALostNoteAboutAnUndeliveredMessage(t *testing.T) {
	h := newHarness(t)
	sendsToday(h)
	waiting := queueBehindWork(t, h, ports.ChatUserMessage{
		Text: "Your message was not delivered.", ClientMessageID: domain.UndeliveredNoticePrefix + "turn", Origin: domain.MessageOriginAutomation,
	})
	h.svc.StopAll(context.Background())
	h.svc = nextDaemon(t, h.st, &noteBox{}, newFakeConversation())
	startChat(t, h.svc, testSession)
	requireRetryRefused(t, h, waiting[0])
}

// The service saves the attempt before it asks the agent anything, so these were
// never sent. However often Retry is pressed, the agent gets each once.
func TestRetrySendsAMessageThatWasNeverSentBeforeAStopOnce(t *testing.T) {
	for name, before := range map[string]func(ctx context.Context, st *store.Store, conversation, second, third string) error{
		"both were taken": func(ctx context.Context, st *store.Store, conversation, _, _ string) error {
			return take(ctx, st, conversation, true, 0)
		},
		"both were taken and put together": func(ctx context.Context, st *store.Store, conversation, second, _ string) error {
			return errors.Join(take(ctx, st, conversation, true, 0), st.RecordProviderInput(ctx, second, "second\n\nthird"))
		},
		"both only waited": func(ctx context.Context, st *store.Store, _, _, _ string) error {
			return st.SettleOrphanedTurns(ctx, testSession, "", time.Now().UTC())
		},
	} {
		t.Run(name, func(t *testing.T) { retriesOnce(t, before) })
	}
}

// retriesOnce stops the service after before, starts it again, and presses Retry
// twice on each of two messages.
func retriesOnce(t *testing.T, before func(ctx context.Context, st *store.Store, conversation, second, third string) error) {
	t.Helper()
	for after, agent := range agentAfterRestart {
		t.Run(after, func(t *testing.T) {
			conv, fake := agent()
			h, second, third := stoppedDuringASend(t, conv, before)
			h.conv = fake
			time.Sleep(quietWait)
			if sent := fake.sentTexts(); len(sent) != 0 {
				t.Fatalf("the agent got %q before anyone pressed Retry", sent)
			}
			for _, turnID := range []string{second, third} {
				failedTurnSnapshot(t, h, turnID)
				requireOffered(t, h.svc, turnID, true)
				retry, err := h.svc.RetryTurn(context.Background(), testSession, turnID)
				if err != nil {
					t.Fatalf("Retry = %v", err)
				}
				again, err := h.svc.RetryTurn(context.Background(), testSession, turnID)
				if err != nil || again.ID != retry.ID {
					t.Fatalf("second Retry = %s, %v, want the first one, %s", again.ID, err, retry.ID)
				}
				fake.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: retry.ProviderTurnID, TurnState: domain.TurnStateCompleted})
				h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
					turn, ok := turnByID(s, retry.ID)
					return ok && turn.State == domain.TurnStateCompleted
				})
			}
			if sent := fake.sentTexts(); !slices.Equal(sent, []string{"second", "third"}) {
				t.Fatalf("the agent got %q, want each message once", sent)
			}
		})
	}
}

// countingStore counts the reads behind NeverSent.
type countingStore struct {
	*store.Store
	reads int
}

func (s *countingStore) NeverSentMessages(ctx context.Context, turnIDs []string) ([]domain.ConversationMessage, error) {
	s.reads++
	return s.Store.NeverSentMessages(ctx, turnIDs)
}

func (s *countingStore) TurnsThatGaveReportsBack(ctx context.Context, turnIDs []string) ([]string, error) {
	s.reads++
	return s.Store.TurnsThatGaveReportsBack(ctx, turnIDs)
}

// A chat is read over and over, so many failed messages must not mean many reads. A
// reviewer's chat has the same button.
func TestEveryReadOfAChatSaysWhatWasNeverSentWithoutAReadPerMessage(t *testing.T) {
	ctx := context.Background()
	r := newUnprovenReviewer(t)
	reports := reportsvc.AppendNoteToUserMessage("look", reportsvc.PreparedBatch{Reports: []domain.ReportRecord{{Note: "tests pass"}}}.Render())
	session, err := r.st.CreateConversation(ctx, "session-chat", domain.ConversationScopeSession, testProject, testSession, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	review, err := r.st.ConversationForReview(ctx, lostReview)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.st.ClaimChatControllerGeneration(ctx, testSession, "generation"); err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{}
	for i := range 10 {
		for _, chat := range []string{"session", "review"} {
			message := domain.ConversationMessage{ID: fmt.Sprint(chat, "-message-", i), ClientMessageID: fmt.Sprint(i), Text: "look", Origin: domain.MessageOriginHuman}
			if i%2 == 1 {
				message.Text = reports
			}
			turnID := fmt.Sprint(chat, "-", i)
			if chat == "session" {
				_, err = r.st.AppendUserMessage(ctx, session.ID, testSession, "generation", message, turnID, time.Now().UTC())
			} else {
				_, err = r.st.AppendReviewUserMessage(ctx, review.ID, testSession, lostReview, r.generation(), message, turnID, time.Now().UTC())
			}
			if err := errors.Join(err, r.st.FailUnsentTurns(ctx, []string{turnID}, "could not wake the agent", time.Now().UTC())); err != nil {
				t.Fatal(err)
			}
			want[turnID] = i%2 == 0
		}
	}
	counted := &countingStore{Store: r.st}
	whole := chatsvc.New(chatsvc.Options{Store: counted, Sessions: r.st, Reader: fullSnapshotReader(r.st), Log: slog.New(slog.DiscardHandler)})
	paged := chatsvc.New(chatsvc.Options{Store: counted, Sessions: r.st, PageReader: boundedSnapshotReader(r.st), Log: slog.New(slog.DiscardHandler)})
	for name, read := range map[string]func() (chatsvc.Snapshot, error){
		"session, whole":     func() (chatsvc.Snapshot, error) { return whole.Snapshot(ctx, testSession) },
		"session, one page":  func() (chatsvc.Snapshot, error) { return paged.SnapshotPage(ctx, testSession, 0, 0, 100) },
		"reviewer, whole":    func() (chatsvc.Snapshot, error) { return whole.SnapshotForReview(ctx, lostReview) },
		"reviewer, one page": func() (chatsvc.Snapshot, error) { return paged.SnapshotPageForReview(ctx, lostReview, 0, 100) },
	} {
		t.Run(name, func(t *testing.T) {
			counted.reads = 0
			chat, err := read()
			if err != nil {
				t.Fatal(err)
			}
			failed := 0
			for _, turn := range chat.Turns {
				if turn.State != domain.TurnStateFailed {
					continue
				}
				failed++
				if turn.NeverSent != want[turn.ID] {
					t.Errorf("%s never sent = %v, want %v", turn.ID, turn.NeverSent, want[turn.ID])
				}
			}
			if failed != 10 || counted.reads != 2 {
				t.Errorf("%d failed messages took %d reads, want 10 and 2", failed, counted.reads)
			}
		})
	}
}
