package decision

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const copyTurn = "copy-turn"

// newChatCopyDelivery gives the project a Chat orchestrator, the kind that keeps
// a receipt of what it was sent.
func newChatCopyDelivery(t *testing.T) *operationDelivery {
	t.Helper()
	d := newOperationDelivery(t)
	record, ok, err := d.fixture.store.GetSession(context.Background(), d.fixture.orch)
	if err != nil || !ok {
		t.Fatalf("GetSession(%s) = %v, %v", d.fixture.orch, ok, err)
	}
	terminateDecisionSession(t, d.fixture, record.ID)
	record.ID, record.Mode = "", domain.SessionModeChat
	created, err := d.fixture.store.CreateSession(context.Background(), record)
	if err != nil {
		t.Fatal(err)
	}
	d.fixture.orch = created.ID
	return d
}

// keepCopyInChat makes every send to id leave its message in the project's chat,
// as the real chat does before the agent has answered. became says what then
// happened to that turn.
func (d *operationDelivery) keepCopyInChat(id domain.SessionID, call domain.DecisionCall, became ...func() error) {
	d.t.Helper()
	ctx := context.Background()
	store := d.fixture.store
	d.messenger.before = func(to domain.SessionID) {
		if to != id {
			return
		}
		conversation, err := store.CreateConversation(ctx, "project-chat", domain.ConversationScopeProject, "shop", id, d.clock)
		if err != nil {
			d.t.Fatalf("create project chat: %v", err)
		}
		if err := store.ClaimChatControllerGeneration(ctx, id, "gen-1"); err != nil {
			d.t.Fatalf("claim chat controller: %v", err)
		}
		if _, err := store.AppendUserMessage(ctx, conversation.ID, id, "gen-1", domain.ConversationMessage{
			ID: "copy", Text: "the answer", Origin: domain.MessageOriginAutomation,
			ClientMessageID: "decision:" + call.StandingEntryID,
		}, copyTurn, d.clock); err != nil {
			d.t.Fatalf("keep copy: %v", err)
		}
		for _, step := range became {
			if err := step(); err != nil {
				d.t.Fatalf("settle copy: %v", err)
			}
		}
	}
}

// The states the orchestrator's copy can be in. A turn starts queued and unsent.
func (d *operationDelivery) running() error {
	return d.fixture.store.MarkTurnDispatching(context.Background(), copyTurn)
}

func (d *operationDelivery) attempted() error {
	return d.fixture.store.MarkTurnProviderDeliveryAttempted(context.Background(), copyTurn)
}

func (d *operationDelivery) accepted() error {
	return d.fixture.store.MarkTurnProviderDeliveryAccepted(context.Background(), copyTurn)
}

func (d *operationDelivery) settled(state domain.TurnState) func() error {
	return func() error {
		return d.fixture.store.SettleTurnByID(context.Background(), copyTurn, state, "", d.clock)
	}
}

func (d *operationDelivery) resumingAfterUsageLimit() error {
	reset := d.clock.Add(time.Hour)
	return d.fixture.store.SetTurnAutoResume(context.Background(), "project-chat", copyTurn, &reset, true, "")
}

type copySteps func(*operationDelivery) []func() error

func runningWithoutOutput(d *operationDelivery) []func() error {
	return []func() error{d.running, d.attempted}
}

// handOver stops the asking session so that its answer goes to the orchestrator,
// which does not confirm it.
func (d *operationDelivery) handOver(owner domain.SessionID, sendErr error) {
	d.t.Helper()
	d.messenger.errs[d.fixture.orch] = sendErr
	d.pass(0, owner, ErrSessionEnded, 1)
}

func (d *operationDelivery) triesOn(id domain.SessionID) int {
	tries := 0
	for _, to := range d.messenger.attempts {
		if to == id {
			tries++
		}
	}
	return tries
}

func TestDelivererHoldsAHandoverThatCanStillProduceOutput(t *testing.T) {
	for _, tt := range []struct {
		name    string
		copy    copySteps
		restart bool
	}{
		{"running without output", runningWithoutOutput, false},
		{"held across a service restart", runningWithoutOutput, true},
		// Saved but not yet sent: the chat's queue sends it by itself.
		{"queued", func(*operationDelivery) []func() error { return nil }, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newChatCopyDelivery(t)
			w1, orch := d.fixture.w1, d.fixture.orch
			call := answeredCall(t, d.fixture, w1)
			d.keepCopyInChat(orch, call, tt.copy(d)...)
			d.handOver(w1, ports.ErrDeliveryUnconfirmed)
			if tt.restart {
				d.restart()
			}

			d.pass(time.Minute, w1, nil, 1)
			d.pass(24*time.Hour, w1, nil, 1)

			d.wantSentTo()
			if got := d.triesOn(w1); got != 1 {
				t.Fatalf("tries on the asking session = %d, want only the one before the hand-over", got)
			}
			if got := getDecisionCall(t, d.fixture, call.ID).Delivery; got != domain.DecisionDeliveryPending {
				t.Fatalf("delivery = %q, want pending", got)
			}
		})
	}
}

type grantRecorder map[domain.SessionID]bool

func (g grantRecorder) AuthorizeFallbackOutcome(_, _ string, id domain.SessionID) bool {
	g[id] = true
	return true
}

func (g grantRecorder) RevokeFallbackOutcome(_, _ string, id domain.SessionID) { delete(g, id) }

func TestDelivererKeepsTheOrchestratorAllowedToRecordWhileItHoldsItsCopy(t *testing.T) {
	d := newChatCopyDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	call := answeredCall(t, d.fixture, w1)
	d.keepCopyInChat(orch, call, d.running, d.attempted)
	d.handOver(w1, ports.ErrDeliveryUnconfirmed)
	d.restart()
	grants := grantRecorder{}
	d.deliverer.fallback = grants

	d.pass(time.Minute, w1, nil, 1)
	d.pass(time.Minute, w1, nil, 1)
	if !grants[orch] {
		t.Fatalf("grants after a restart = %v, want %s", grants, orch)
	}
	const held = "decision answer waits for the orchestrator's copy"
	if got := strings.Count(d.logs.String(), held); got != 1 {
		t.Fatalf("held log lines = %d, want 1:\n%s", got, d.logs.String())
	}

	if err := d.accepted(); err != nil {
		t.Fatal(err)
	}
	d.pass(time.Minute, w1, nil, 0)
	if len(grants) != 0 {
		t.Fatalf("grants after the delivery was recorded = %v, want none", grants)
	}
}

// The orchestrator acknowledges after the pass that sent to it, and the asking
// session is back before the next one.
func TestDelivererRecordsAHandoverAcknowledgedSinceTheLastPass(t *testing.T) {
	for _, tt := range []struct {
		name     string
		copy     copySteps
		archived bool
	}{
		{"still working on it", func(d *operationDelivery) []func() error {
			return []func() error{d.running, d.attempted, d.accepted}
		}, false},
		{"finished with it", func(d *operationDelivery) []func() error {
			return []func() error{d.running, d.attempted, d.accepted, d.settled(domain.TurnStateCompleted)}
		}, false},
		{"archived since", func(d *operationDelivery) []func() error {
			return []func() error{d.running, d.attempted, d.accepted}
		}, true},
		// A queued message sent along with another one settles without a
		// delivery mark of its own.
		{"sent with another message", func(d *operationDelivery) []func() error {
			return []func() error{d.settled(domain.TurnStateCompleted)}
		}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newChatCopyDelivery(t)
			w1, orch := d.fixture.w1, d.fixture.orch
			call := answeredCall(t, d.fixture, w1)
			d.keepCopyInChat(orch, call, tt.copy(d)...)
			d.handOver(w1, ports.ErrDeliveryUnconfirmed)
			if tt.archived {
				terminateDecisionSession(t, d.fixture, orch)
			}

			d.pass(3*time.Second, w1, nil, 0)

			d.wantSentTo()
			stored := getDecisionCall(t, d.fixture, call.ID)
			if stored.Delivery != domain.DecisionDeliverySent || stored.DeliveredTo != orch || !stored.DeliveredFallback {
				t.Fatalf("stored hand-over = %+v", stored)
			}
		})
	}
}

func TestDelivererStopsHoldingWhenTheOrchestratorCanNoLongerAnswer(t *testing.T) {
	finished := func(state domain.TurnState) copySteps {
		return func(d *operationDelivery) []func() error {
			return []func() error{d.running, d.attempted, d.settled(state)}
		}
	}
	neverSent := func(state domain.TurnState) copySteps {
		return func(d *operationDelivery) []func() error { return []func() error{d.settled(state)} }
	}
	for _, tt := range []struct {
		name     string
		copy     copySteps
		archived bool
	}{
		{"failed before it was sent", neverSent(domain.TurnStateFailed), false},
		{"cancelled before it was sent", neverSent(domain.TurnStateCancelled), false},
		{"failed without output", finished(domain.TurnStateFailed), false},
		{"stopped without output", finished(domain.TurnStateInterrupted), false},
		{"usage limit with automatic resume on", func(d *operationDelivery) []func() error {
			return append(finished(domain.TurnStateFailed)(d), d.resumingAfterUsageLimit)
		}, false},
		{"orchestrator archived", runningWithoutOutput, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newChatCopyDelivery(t)
			w1, orch := d.fixture.w1, d.fixture.orch
			call := answeredCall(t, d.fixture, w1)
			d.keepCopyInChat(orch, call, tt.copy(d)...)
			d.handOver(w1, ports.ErrDeliveryUnconfirmed)
			if tt.archived {
				terminateDecisionSession(t, d.fixture, orch)
			}

			d.pass(time.Minute, w1, nil, 0)
			d.pass(time.Minute, w1, nil, 0)

			d.wantSentTo(w1)
			if stored := getDecisionCall(t, d.fixture, call.ID); stored.DeliveredTo != w1 || stored.DeliveredFallback {
				t.Fatalf("stored delivery = %+v", stored)
			}
		})
	}
}

func TestDelivererDeliversAChangedAnswerWhileTheEarlierHandoverIsUnsettled(t *testing.T) {
	d := newChatCopyDelivery(t)
	w1, orch := d.fixture.w1, d.fixture.orch
	call := answeredCall(t, d.fixture, w1)
	d.keepCopyInChat(orch, call, d.running, d.attempted)
	d.handOver(w1, ports.ErrDeliveryUnconfirmed)

	changed, err := d.fixture.service.Answer(context.Background(), Actor{Surface: domain.RequestSurfaceCLI}, call.ID, AnswerInput{
		Choice: domain.DecisionChoiceOption, Option: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	d.pass(time.Minute, w1, nil, 0)

	d.wantSentTo(w1)
	if got := d.messenger.messages[0].entryID; got != changed.StandingEntryID || got == call.StandingEntryID {
		t.Fatalf("sent entry = %s, want the changed answer %s", got, changed.StandingEntryID)
	}
}

func TestDelivererDoesNotHoldAnOrchestratorsOwnAnswerBack(t *testing.T) {
	d := newChatCopyDelivery(t)
	orch := d.fixture.orch
	call := answeredCall(t, d.fixture, orch)
	d.keepCopyInChat(orch, call, d.running, d.attempted)
	d.pass(0, orch, ports.ErrDeliveryUnconfirmed, 1)
	d.messenger.before = nil
	d.pass(time.Minute, orch, nil, 0)

	d.wantSentTo(orch)
}
