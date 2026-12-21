package chat_test

import (
	"context"
	"errors"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

type handoverTry struct {
	text string
	err  error
}

// handoverMessenger refuses the owner as told and sends to the orchestrator's
// real chat the way the session manager's DeliverDecisionAnswer does.
type handoverMessenger struct {
	svc      *chatsvc.Service
	ownerErr error
	tries    []handoverTry
}

func (m *handoverMessenger) DeliverAsPerson(ctx context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	if id != testSession {
		return m.ownerErr
	}
	sent, err := m.svc.SendIfIdle(ctx, id, ports.ChatUserMessage{
		Text: message, ClientMessageID: "decision:" + deliveryID,
		Origin: domain.MessageOriginAutomation, AuthoredByUser: true, InteractionAt: at,
	})
	m.tries = append(m.tries, handoverTry{message, err})
	if err == nil && !sent {
		return ports.ErrDeliveryUnconfirmed
	}
	return err
}

// The chat refuses a repeated delivery id with other words. A hand-over whose
// reason changed after an unconfirmed first attempt must still find that
// attempt, and the orchestrator must hold one message.
func TestDecisionHandoverSettlesInARealChatWhenItsReasonChanges(t *testing.T) {
	const limit = 10 * time.Minute
	type pass struct {
		wait     time.Duration
		ownerErr error
	}
	for _, tt := range []struct {
		name          string
		first, second decisionsvc.Handover
		passes        []pass
	}{
		{"busy then ended", decisionsvc.OwnerBusy, decisionsvc.OwnerEnded, []pass{
			{0, decisionsvc.ErrSessionBusy}, {limit, decisionsvc.ErrSessionBusy}, {time.Minute, decisionsvc.ErrSessionEnded},
		}},
		{"ended then busy", decisionsvc.OwnerEnded, decisionsvc.OwnerBusy, []pass{
			{0, decisionsvc.ErrSessionEnded}, {time.Minute, decisionsvc.ErrSessionBusy}, {limit, decisionsvc.ErrSessionBusy},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarnessWithConversationAndStore(t, nil, func(st *store.Store) chatsvc.Store {
				return &enospcBindStore{Store: st}
			})
			owner, err := h.st.CreateSession(ctx, domain.SessionRecord{
				ProjectID: testProject, Kind: domain.KindWorker, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
				DisplayName: "Proxy worker", CreatedAt: h.now(), UpdatedAt: h.now(),
			})
			if err != nil {
				t.Fatal(err)
			}
			ledger := decisionsvc.New(decisionsvc.Deps{Store: h.st, HostID: "h_a"})
			raised, err := ledger.Raise(ctx, decisionsvc.Actor{Session: owner.ID}, decisionsvc.RaiseInput{
				Title: "Which auth scheme should the proxy use?", Context: "The connector calls the proxy for each tenant.",
				Options: []domain.DecisionOption{
					{Label: "OAuth client credentials", Consequence: "One app registration per tenant.", Recommended: true},
					{Label: "Per-tenant API keys", Consequence: "Customers rotate keys by hand."},
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			call, err := ledger.Answer(ctx, decisionsvc.Actor{Surface: domain.RequestSurfaceCLI}, raised.ID, decisionsvc.AnswerInput{
				Choice: domain.DecisionChoiceOption, Option: 1,
			})
			if err != nil {
				t.Fatal(err)
			}

			messenger := &handoverMessenger{svc: h.svc}
			deliverer := decisionsvc.NewDeliverer(decisionsvc.DelivererDeps{
				Store: h.st, Messenger: messenger, HostID: "h_a", Now: h.now,
			})
			pending := 0
			for _, p := range tt.passes {
				h.advance(p.wait)
				messenger.ownerErr = p.ownerErr
				if pending, err = deliverer.RunDue(ctx); err != nil {
					t.Fatal(err)
				}
			}

			first, second := decisionsvc.DeliveryMessage(call, tt.first), decisionsvc.DeliveryMessage(call, tt.second)
			want := []handoverTry{{first, syscall.ENOSPC}, {second, domain.ErrClientMessageConflict}, {first, nil}}
			for i, try := range messenger.tries {
				if i >= len(want) || try.text != want[i].text || !errors.Is(try.err, want[i].err) {
					t.Fatalf("try %d = %+v, want the tries %+v", i+1, try, want)
				}
			}
			if len(messenger.tries) != len(want) || pending != 0 {
				t.Fatalf("pending = %d after %d tries, want 0 after %d; last = %+v", pending, len(messenger.tries), len(want), messenger.tries[len(messenger.tries)-1])
			}
			snapshot, err := h.st.LoadConversationSnapshot(ctx, h.ctrl.ConversationID())
			if err != nil {
				t.Fatal(err)
			}
			if len(snapshot.Messages) != 1 || snapshot.Messages[0].Text != first || h.conv.sendCallCount() != 1 {
				t.Fatalf("chat holds %+v after %d provider sends, want the first message once", snapshot.Messages, h.conv.sendCallCount())
			}
		})
	}
}
