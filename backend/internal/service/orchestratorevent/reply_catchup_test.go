package orchestratorevent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// hookStore is the outcome store with one step failing, or with something
// happening between reading the open follow-ups and writing them.
type hookStore struct {
	OutcomeStore
	failOnce bool
	failing  bool
	after    func()
}

func (s *hookStore) ListOpenUserFollowUps(ctx context.Context) ([]domain.OrchestratorFollowUp, error) {
	if s.failOnce || s.failing {
		s.failOnce = false
		return nil, errors.Errorf("database is locked")
	}
	open, err := s.OutcomeStore.ListOpenUserFollowUps(ctx)
	if after := s.after; after != nil {
		s.after = nil
		after()
	}
	return open, err
}

func (r *outcomeRig) hook() *hookStore {
	h := &hookStore{OutcomeStore: r.o.d.Store}
	r.o.d.Store = h
	return h
}

// restart drops everything the process held in memory and keeps the database.
func (r *outcomeRig) restart() {
	r.wireDelivery()
	r.wireOutcomes()
}

// chat is the project's orchestrator chat.
func (r *outcomeRig) chat() string {
	r.t.Helper()
	if conv, err := r.store.ProjectConversation(r.ctx, "proj"); err == nil {
		return conv.ID
	}
	orchestrator := r.orchestratorID()
	conv, err := r.store.CreateConversation(r.ctx, "conv-proj", domain.ConversationScopeProject, "proj", orchestrator, r.now)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.store.ClaimChatControllerGeneration(r.ctx, orchestrator, "gen-1"); err != nil {
		r.t.Fatal(err)
	}
	return conv.ID
}

// record stores msg in the orchestrator's chat a second later, as a chat send does.
func (r *outcomeRig) record(id string, msg domain.ConversationMessage) time.Time {
	r.t.Helper()
	chat := r.chat()
	r.now = r.now.Add(time.Second)
	msg.ID, msg.Role = "msg-"+id, domain.MessageRoleUser
	if _, err := r.store.AppendUserMessage(r.ctx, chat, r.orchestratorID(), "gen-1", msg, "reply-turn-"+id, r.now); err != nil {
		r.t.Fatal(err)
	}
	return r.now
}

// stored records msg as one that reached the agent.
func (r *outcomeRig) stored(id string, msg domain.ConversationMessage) time.Time {
	r.t.Helper()
	at := r.record(id, msg)
	if err := r.store.MarkTurnProviderDeliveryAccepted(r.ctx, "reply-turn-"+id); err != nil {
		r.t.Fatal(err)
	}
	return at
}

func fromUser(id string) domain.ConversationMessage {
	return domain.ConversationMessage{Text: "yes, go on", Origin: domain.MessageOriginHuman, ClientMessageID: "client-" + id}
}

func decisionCopy(entry string) domain.ConversationMessage {
	return domain.ConversationMessage{Text: "Decision on your call", Origin: domain.MessageOriginAutomation, AuthoredByUser: true, ClientMessageID: "decision:" + entry}
}

// steered records a reply added to a running turn, which makes no message row. An accepted one leaves an activity
// that says who sent it, as the request does.
func (r *outcomeRig) steered(id, request string, accept bool) time.Time {
	r.t.Helper()
	chat := r.chat()
	r.now = r.now.Add(time.Second)
	if _, _, err := r.store.ReserveSteerDelivery(r.ctx, chat, "steer-"+id, request, r.now); err != nil {
		r.t.Fatal(err)
	}
	var err error
	if accept {
		err = r.store.CompleteSteerDelivery(r.ctx, chat, "steer-"+id, "provider-"+id, domain.ConversationActivity{
			ID: "activity-" + id, Kind: domain.ActivityKindSystem, Status: domain.ActivityStatusCompleted,
			Detail: []byte(`{"event":"steer",` + strings.TrimPrefix(request, "{")),
		}, r.now)
	} else {
		err = r.store.RejectSteerDelivery(r.ctx, chat, "steer-"+id, domain.ConversationSteerRejectionKind("refused"), "no running turn", r.now)
	}
	if err != nil {
		r.t.Fatal(err)
	}
	return r.now
}

func (r *outcomeRig) watchUser() string {
	r.t.Helper()
	r.now = r.now.Add(time.Second)
	f, err := r.followUps().Create(r.ctx, CreateFollowUpInput{
		SessionID: r.orchestratorID(), User: true, State: string(domain.FollowUpUserReplied), Instruction: "open the release PR",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return f.ID
}

func (r *outcomeRig) wantStatus(id string, want domain.FollowUpStatus) {
	r.t.Helper()
	if got := r.followUp(id); got.Status != want {
		r.t.Errorf("follow-up %q = %s, want %s", got.Instruction, got.Status, want)
	}
}

func (r *outcomeRig) wantArmed(id string, at time.Time) {
	r.t.Helper()
	if got := r.followUp(id); got.Status != domain.FollowUpOpen || got.Attempts != 1 || !got.DueAt.Equal(at) {
		r.t.Errorf("watch = %s, attempts %d, due %v; want open, 1, %v", got.Status, got.Attempts, got.DueAt, at)
	}
}

func TestReplyUpdatesWaitingFollowUpsAfterAFailedFirstTry(t *testing.T) {
	paths := map[string]func(r *outcomeRig) (at time.Time, firstTry func()){
		"chat message": func(r *outcomeRig) (time.Time, func()) {
			return r.stored("1", fromUser("1")), r.userWrites
		},
		"decision answer": func(r *outcomeRig) (time.Time, func()) {
			at := r.stored("1", decisionCopy("ent-1"))
			return at, func() { r.o.DecisionArrived(r.ctx, r.orchestratorID(), at) }
		},
	}
	for name, path := range paths {
		t.Run(name, func(t *testing.T) {
			r := newOutcomeRig(t)
			replied, answered, watch := r.nudge(domain.FollowUpUserReplied), r.nudge(domain.FollowUpQuestionAnswered), r.watchUser()
			at, firstTry := path(r)
			r.hook().failOnce = true

			firstTry()
			r.wantStatus(replied, domain.FollowUpOpen)
			r.wantStatus(answered, domain.FollowUpOpen)

			r.tick(r.h)
			r.wantStatus(replied, domain.FollowUpSatisfied)
			r.wantStatus(answered, domain.FollowUpSatisfied)
			r.wantArmed(watch, at)
		})
	}
}

func TestReplyIsCaughtUpAfterARestartBeforeAnOverdueReminder(t *testing.T) {
	for name, reply := range map[string]domain.ConversationMessage{
		"chat message":    fromUser("1"),
		"decision answer": decisionCopy("ent-1"),
	} {
		t.Run(name+" keeps the reminder from firing", func(t *testing.T) {
			r := newOutcomeRig(t)
			reminder := r.nudge(domain.FollowUpUserReplied)
			// The process ends here: the reply is stored and nothing else ran.
			r.stored("1", reply)
			r.now = r.now.Add(3 * time.Hour)
			r.restart()
			// The health loop alone: the wake filter catches up too, which the next case covers.
			r.filter.SetReplyCatchUp(func(context.Context, domain.ProjectID) error { return nil })

			r.tick(r.h)

			r.wantStatus(reminder, domain.FollowUpSatisfied)
			if len(r.delivery.sent) != 0 {
				t.Errorf("reminded after the reply: %+v", r.delivery.sent)
			}
		})
		t.Run(name+" keeps the reminder out of the next wake", func(t *testing.T) {
			r := newOutcomeRig(t)
			reminder := r.nudge(domain.FollowUpUserReplied)
			r.stored("1", reply)
			r.now = r.now.Add(3 * time.Hour)
			r.restart()

			events, err := r.filter.DueEvents(r.ctx, "proj", r.now)

			if err != nil || len(events) != 0 {
				t.Errorf("due events = %+v, %v; want none", events, err)
			}
			r.wantStatus(reminder, domain.FollowUpSatisfied)
		})
	}
	t.Run("a reminder out of attempts is not listed for the user", func(t *testing.T) {
		r := newOutcomeRig(t)
		reminder := r.nudge(domain.FollowUpUserReplied)
		r.now = r.now.Add(2*time.Hour + domain.WakeGatherWindow)
		r.tick(r.h)
		r.stored("1", fromUser("1"))
		r.now = r.now.Add(3 * time.Hour)
		r.restart()

		r.tick(r.h)

		r.wantStatus(reminder, domain.FollowUpSatisfied)
		if texts := r.pendingDigestTexts(); len(texts) != 0 {
			t.Errorf("digest = %v, want nothing still waiting", texts)
		}
	})
}

func TestReplyArmsAWatchOnce(t *testing.T) {
	r := newOutcomeRig(t)
	watch := r.watchUser()
	at := r.stored("1", fromUser("1"))

	r.tick(r.h)
	later := r.watchUser()
	r.tick(r.h)
	r.wantArmed(watch, at)

	r.now = r.now.Add(domain.WakeGatherWindow)
	r.tick(r.h)
	r.restart()
	r.tick(r.h)
	r.runDue()

	r.wantStatus(watch, domain.FollowUpFired)
	if len(r.delivery.sent) != 1 {
		t.Errorf("submissions = %+v, want the watch to run once", r.delivery.sent)
	}
	if got := r.followUp(later); got.Status != domain.FollowUpOpen || !got.DueAt.IsZero() {
		t.Errorf("a watch set after the reply was armed: %+v", got)
	}
}

func TestSlowFirstTryAndItsRetryArmAWatchOnce(t *testing.T) {
	r := newOutcomeRig(t)
	watch := r.watchUser()
	at := r.stored("1", fromUser("1"))
	// The first try has read the open follow-ups when the retry runs to the end.
	r.hook().after = func() {
		if err := r.o.CatchUpReplies(r.ctx, "proj"); err != nil {
			t.Error(err)
		}
	}

	r.userWrites()

	r.wantArmed(watch, at)
}

func TestReplyFromOtherRoutesIsCaughtUp(t *testing.T) {
	routes := map[string]func(r *outcomeRig){
		"added to a running turn": func(r *outcomeRig) {
			r.steered("1", `{"text":"yes","origin":"human","settings":{}}`, true)
		},
		"queued, then sent along with a running turn": func(r *outcomeRig) {
			r.stored("running", domain.ConversationMessage{Text: "wake", Origin: domain.MessageOriginAutomation})
			if err := r.store.BindTurnToProvider(r.ctx, "reply-turn-running", "provider-running", r.now); err != nil {
				r.t.Fatal(err)
			}
			r.record("1", fromUser("1"))
			if _, err := r.store.ReserveQueuedTurnForPromotion(r.ctx, r.chat(), "reply-turn-1", r.now); err != nil {
				r.t.Fatal(err)
			}
			if err := r.store.CompleteQueuedTurnPromotion(r.ctx, r.chat(), "reply-turn-1", "provider-running", domain.ConversationActivity{
				ID: "activity-1", Kind: domain.ActivityKindSystem, Status: domain.ActivityStatusCompleted,
			}, r.now); err != nil {
				r.t.Fatal(err)
			}
		},
	}
	for name, send := range routes {
		t.Run(name, func(t *testing.T) {
			r := newOutcomeRig(t)
			reminder := r.nudge(domain.FollowUpUserReplied)
			send(r)

			r.tick(r.h)

			r.wantStatus(reminder, domain.FollowUpSatisfied)
		})
	}
}

func TestOnlyTheUsersOwnDeliveredReplyIsCaughtUp(t *testing.T) {
	automation := func(client string, authored bool) domain.ConversationMessage {
		return domain.ConversationMessage{Text: "news", Origin: domain.MessageOriginAutomation, AuthoredByUser: authored, ClientMessageID: client}
	}
	with := func(change func(*domain.ConversationMessage)) func(*outcomeRig) {
		return func(r *outcomeRig) {
			msg := fromUser("1")
			change(&msg)
			r.stored("1", msg)
		}
	}
	notReplies := map[string]func(r *outcomeRig){
		"another session's message": with(func(m *domain.ConversationMessage) { m.SenderSessionID = "proj-9" }),
		"a session brief":           with(func(m *domain.ConversationMessage) { m.ClientMessageID = domain.SessionBriefClientIDPrefix + "1" }),
		"a retried turn":            with(func(m *domain.ConversationMessage) { m.ClientMessageID = "retry-attempt/1" }),
		"an imported transcript": func(r *outcomeRig) {
			chat := r.chat()
			r.now = r.now.Add(time.Second)
			if err := r.store.AdoptProviderTurn(r.ctx, chat, r.orchestratorID(), "gen-1", "reply-turn-1", "provider-1", r.now); err != nil {
				r.t.Fatal(err)
			}
			if err := r.store.AppendImportedUserMessage(r.ctx, chat, "provider-1", domain.ConversationMessage{
				ID: "msg-1", Text: "yes", Origin: domain.MessageOriginHuman, ProviderItemID: "item-1",
			}, r.now); err != nil {
				r.t.Fatal(err)
			}
			if err := r.store.MarkTurnProviderDeliveryAccepted(r.ctx, "reply-turn-1"); err != nil {
				r.t.Fatal(err)
			}
		},
		"a wake from AO":         func(r *outcomeRig) { r.stored("1", automation("report-1", false)) },
		"a relayed mention":      func(r *outcomeRig) { r.stored("1", automation("relay-1", true)) },
		"a message still queued": func(r *outcomeRig) { r.record("1", fromUser("1")) },
		"an overruled decision": func(r *outcomeRig) {
			if _, _, err := r.store.AppendDecisionEntry(r.ctx, domain.DecisionEntry{
				ID: "ent-1", Origin: "local", CallID: "call-1", Kind: domain.DecisionKindOverruled,
				Payload: []byte(`{}`), AuthorKind: domain.DecisionAuthorPerson, WrittenAt: r.now,
			}, r.now); err != nil {
				r.t.Fatal(err)
			}
			r.stored("1", decisionCopy("ent-1"))
		},
		"a refused addition to a turn": func(r *outcomeRig) { r.steered("1", `{"origin":"human"}`, false) },
		"another session's addition to a turn": func(r *outcomeRig) {
			r.steered("1", `{"origin":"human","senderSessionId":"proj-9"}`, true)
		},
		"AO's addition to a turn": func(r *outcomeRig) { r.steered("1", `{"origin":"automation"}`, true) },
	}
	for name, send := range notReplies {
		t.Run(name, func(t *testing.T) {
			r := newOutcomeRig(t)
			reminder := r.nudge(domain.FollowUpUserReplied)
			send(r)
			r.now = r.now.Add(3 * time.Hour)
			r.restart()

			r.tick(r.h)

			r.wantStatus(reminder, domain.FollowUpOpen)
			if len(r.delivery.sent) != 1 {
				t.Errorf("submissions = %+v, want the reminder", r.delivery.sent)
			}
		})
	}
}

// Every way a due reminder with the user reaches the orchestrator or is given up on: none may do either while the
// replies cannot be read, the other work held with it still goes out, and it fires once they read.
func TestRemindersWaitWhileRepliesCannotBeRead(t *testing.T) {
	healthPass := func(r *outcomeRig) {
		if err := r.h.Tick(r.ctx); err == nil {
			r.t.Error("tick = nil, want the failed catch-up")
		}
		r.runDue()
	}
	for _, tc := range []struct {
		name string
		// prepare sets the path up while replies still read.
		prepare func(r *outcomeRig)
		// run takes the path.
		run func(r *outcomeRig)
		// sent is what the path must still send.
		sent string
		// gaveUp means the reminder had used its attempts, so firing it moves it to the digest.
		gaveUp bool
	}{
		{name: "a health pass", run: healthPass, sent: "fu_worker is due"},
		{
			name: "the last nudge",
			prepare: func(r *outcomeRig) {
				r.now = r.now.Add(2*time.Hour + domain.WakeGatherWindow)
				r.tick(r.h)
			},
			run: healthPass, sent: "fu_worker is due", gaveUp: true,
		},
		{
			name: "the unpause wake",
			prepare: func(r *outcomeRig) {
				r.setPaused(true)
				r.tick(r.h)
				r.setPaused(false)
			},
			run: healthPass, sent: "fu_worker came due",
		},
		{
			name: "the first scan after a start, and each report wake",
			prepare: func(r *outcomeRig) {
				r.report(r.session(domain.KindWorker), domain.ReportNeedsInput, "which region?")
				r.restart()
			},
			run: func(r *outcomeRig) { r.runDue() }, sent: "which region?",
		},
		{
			name: "a wake for something else",
			run: func(r *outcomeRig) {
				if err := r.filter.Handle(r.ctx, domain.FollowUpDueEvent(r.followUp("fu_worker"), r.now)); err != nil {
					r.t.Fatal(err)
				}
			},
			sent: "fu_worker is due",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOutcomeRig(t)
			reminder := r.nudge(domain.FollowUpUserReplied)
			if tc.prepare != nil {
				tc.prepare(r)
			}
			r.timerAt("fu_worker", r.now.Add(time.Hour))
			r.now = r.now.Add(3 * time.Hour)
			before, sentBefore := r.followUp(reminder), len(r.delivery.sent)
			store := r.hook()
			store.failing = true

			tc.run(r)

			var said strings.Builder
			for _, sent := range r.delivery.sent[sentBefore:] {
				said.WriteString(sent.message)
			}
			if got := said.String(); !strings.Contains(got, tc.sent) {
				t.Errorf("sent = %q, want %q in it", got, tc.sent)
			}
			// The status block still names the reminder as open; only these words say it is due.
			for _, due := range []string{reminder + " came due", reminder + " with the user"} {
				if got := said.String(); strings.Contains(got, due) {
					t.Errorf("sent = %q, want the reminder held", got)
				}
			}
			if got := r.followUp(reminder); got.Status != domain.FollowUpOpen || got.Attempts != before.Attempts {
				t.Errorf("reminder = %+v, want it as it was: %+v", got, before)
			}

			store.failing = false
			r.tick(r.h)
			r.runDue()
			if tc.gaveUp {
				r.wantStatus(reminder, domain.FollowUpTimedOut)
			} else if got := r.followUp(reminder); got.Attempts != before.Attempts+1 {
				t.Errorf("reminder = %+v, want it fired once the replies read", got)
			}
		})
	}
}

func TestCatchUpChangesNothingWhenV2IsSwitchedOff(t *testing.T) {
	r := newOutcomeRig(t)
	reminder, watch := r.nudge(domain.FollowUpUserReplied), r.watchUser()
	r.stored("1", fromUser("1"))
	r.mode = domain.OrchestratorModeV1

	if err := r.o.CatchUpReplies(r.ctx, ""); err != nil {
		t.Fatal(err)
	}

	r.wantStatus(reminder, domain.FollowUpOpen)
	if got := r.followUp(watch); got.Status != domain.FollowUpOpen || !got.DueAt.IsZero() {
		t.Errorf("watch = %+v, want it as it was", got)
	}
}

// A reminder that used its attempts goes to the digest after a pause, as in any other wake.
func TestUnpauseLeavesAUsedUpReminderToTheDigest(t *testing.T) {
	for name, withOthers := range map[string]bool{"held alone": false, "held with other follow-ups": true} {
		t.Run(name, func(t *testing.T) {
			r := newOutcomeRig(t)
			set := func(in CreateFollowUpInput) domain.OrchestratorFollowUp {
				t.Helper()
				in.SessionID = r.orchestratorID()
				f, err := r.followUps().Create(r.ctx, in)
				if err != nil {
					t.Fatal(err)
				}
				return f
			}
			reminder := func(attempts int, instruction string) domain.OrchestratorFollowUp {
				t.Helper()
				return set(CreateFollowUpInput{
					User: true, Delay: 2 * time.Hour, Unless: string(domain.FollowUpQuestionAnswered),
					MaxAttempts: attempts, Instruction: instruction,
				})
			}
			usedUp := reminder(1, "pick a database")
			var listed []domain.OrchestratorFollowUp
			if withOthers {
				listed = []domain.OrchestratorFollowUp{
					reminder(3, "pick a region"),
					set(CreateFollowUpInput{User: true, Delay: 4 * time.Hour, Instruction: "share the release summary"}),
					set(CreateFollowUpInput{Delay: 4 * time.Hour, Instruction: "check CI"}),
				}
			}
			r.now = r.now.Add(2*time.Hour + domain.WakeGatherWindow)
			r.tick(r.h)
			if got := r.followUp(usedUp.ID); len(r.delivery.sent) != 1 || got.Status != domain.FollowUpOpen || got.Attempts != 1 {
				t.Fatalf("last nudge: submissions = %+v, reminder = %+v", r.delivery.sent, got)
			}

			r.setPaused(true)
			r.tick(r.h)
			r.now = r.now.Add(3 * time.Hour)
			r.tick(r.h)
			r.setPaused(false)
			r.settle(r.h)
			r.settle(r.h) // later passes send nothing again

			var after strings.Builder
			for _, sent := range r.delivery.sent[1:] {
				after.WriteString(sent.message)
			}
			// The wake also names every open follow-up in its status; only these two say one is due.
			for _, due := range []string{"follow-up " + usedUp.ID + " came due", "Follow-up " + usedUp.ID + " with the user is due"} {
				if strings.Contains(after.String(), due) {
					t.Fatalf("the used-up reminder was listed as due:\n%s", after.String())
				}
			}
			// One attempt for the nudge, one counted when it is closed for the digest.
			if got := r.followUp(usedUp.ID); got.Status != domain.FollowUpTimedOut || got.Attempts != 2 {
				t.Fatalf("used-up reminder = %+v", got)
			}
			if texts := r.pendingDigestTexts(); len(texts) != 1 || texts[0] != "Still waiting on you: pick a database" {
				t.Fatalf("digest = %v", texts)
			}
			if want := min(len(listed), 1); len(r.delivery.sent)-1 != want {
				t.Fatalf("wakes after the pause = %d, want %d:\n%s", len(r.delivery.sent)-1, want, after.String())

			}
			for _, f := range listed {
				if !strings.Contains(after.String(), "follow-up "+f.ID+" came due") {
					t.Fatalf("wake lacks %q:\n%s", f.Instruction, after.String())
				}
			}
		})
	}
}
