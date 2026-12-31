package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// The rows a live agent is still at stay as they are. Without any, every row of an
// ended turn closes, as before.
func TestSettleStrandedActivitiesLeavesTheRowsStillRunning(t *testing.T) {
	for name, tc := range map[string]struct {
		stillRunning []string
		want         map[string]domain.ActivityStatus
	}{
		"no list":        {nil, map[string]domain.ActivityStatus{"one": domain.ActivityStatusCompleted, "two": domain.ActivityStatusCompleted}},
		"an empty list":  {[]string{}, map[string]domain.ActivityStatus{"one": domain.ActivityStatusCompleted, "two": domain.ActivityStatusCompleted}},
		"an unknown row": {[]string{"three"}, map[string]domain.ActivityStatus{"one": domain.ActivityStatusCompleted, "two": domain.ActivityStatusCompleted}},
		"one row":        {[]string{"one"}, map[string]domain.ActivityStatus{"one": domain.ActivityStatusRunning, "two": domain.ActivityStatusCompleted}},
		"both rows":      {[]string{"one", "two"}, map[string]domain.ActivityStatus{"one": domain.ActivityStatusRunning, "two": domain.ActivityStatusRunning}},
	} {
		t.Run(name, func(t *testing.T) {
			s, session, conversation := conversationFixture(t)
			ctx := context.Background()
			if created, err := s.AppendUserMessage(ctx, conversation, session, "gen-1", domain.ConversationMessage{
				ID: "message", Text: "do the work", Origin: domain.MessageOriginHuman,
			}, "turn", histClock); err != nil || !created {
				t.Fatalf("append prompt: created=%v err=%v", created, err)
			}
			if err := s.BindTurnToProvider(ctx, "turn", "provider-turn", histClock); err != nil {
				t.Fatal(err)
			}
			if err := s.SettleTurn(ctx, conversation, "provider-turn", domain.TurnStateCompleted, "", histClock); err != nil {
				t.Fatal(err)
			}
			for _, id := range []string{"one", "two"} {
				if err := s.UpsertActivity(ctx, conversation, "provider-turn", domain.ConversationActivity{
					ID: id, Kind: domain.ActivityKindCommand, Status: domain.ActivityStatusRunning, Summary: "run checks", ProviderItemID: "item-" + id,
				}, histClock.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			before := activitiesByID(t, s, conversation)
			if err := s.SettleStrandedActivities(ctx, conversation, histClock.Add(time.Hour), tc.stillRunning...); err != nil {
				t.Fatal(err)
			}
			after := activitiesByID(t, s, conversation)
			for id, want := range tc.want {
				if got := after[id].Status; got != want {
					t.Errorf("row %s = %s, want %s", id, got, want)
				}
				if want == domain.ActivityStatusRunning && (after[id].Revision != before[id].Revision || !after[id].UpdatedAt.Equal(before[id].UpdatedAt)) {
					t.Errorf("row %s was rewritten", id)
				}
			}
		})
	}
}
