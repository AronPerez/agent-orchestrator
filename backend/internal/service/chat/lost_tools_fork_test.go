package chat_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestACommandOutsideATurnEndsOnlyWithItsAgent(t *testing.T) {
	for name, tc := range map[string]struct {
		stop func(*testing.T, *busyChat)
		want domain.ActivityStatus
	}{
		"the agent is gone": {want: domain.ActivityStatusFailed, stop: func(t *testing.T, b *busyChat) {
			b.hostGoneAfter(1)
			loseAgent(t, b.harness)
		}},
		"nobody can tell": {want: domain.ActivityStatusRunning, stop: func(t *testing.T, b *busyChat) {
			b.hostGoneAfter(100)
			loseAgent(t, b.harness)
		}},
		"the service stops": {want: domain.ActivityStatusRunning, stop: func(_ *testing.T, b *busyChat) {
			b.hostGoneAfter(1)
			b.svc.StopAll(context.Background())
		}},
		"the service stops, and the next one finds no agent": {want: domain.ActivityStatusFailed, stop: func(t *testing.T, b *busyChat) {
			b.svc.StopAll(context.Background())
			if err := nextDaemon(t, b.st, b.box).SettleLostAgent(context.Background(), testSession); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			conv := newFakeConversation()
			b := newBusyChat(t, detachingConversation{conv}, conv)
			if err := b.st.UpsertActivity(context.Background(), b.ctrl.ConversationID(), "", domain.ConversationActivity{
				ID: "tests", ProviderItemID: "tests", Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning, Summary: "npm test",
			}, time.Now()); err != nil {
				t.Fatal(err)
			}
			tc.stop(t, b)
			b.settle()
			got, found, err := b.st.ActivityStatusByProviderItem(context.Background(), b.ctrl.ConversationID(), "tests")
			if err != nil || !found || got != tc.want {
				t.Fatalf("the command = %q (found %v, %v), want %q", got, found, err, tc.want)
			}
		})
	}
}
