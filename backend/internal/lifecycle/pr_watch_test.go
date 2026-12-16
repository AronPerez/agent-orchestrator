package lifecycle

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type settledCall struct {
	url    string
	merged bool
}

type fakePRSettledSink struct{ calls []settledCall }

func (s *fakePRSettledSink) PRSettled(_ context.Context, url string, merged bool) {
	s.calls = append(s.calls, settledCall{url, merged})
}

func TestSCMObservation_SettledPRReachesWatchesAfterItsNotification(t *testing.T) {
	for _, tc := range []struct {
		name   string
		pr     ports.SCMPRObservation
		want   []settledCall
		intent domain.NotificationType
	}{
		{name: "merged", pr: ports.SCMPRObservation{URL: "https://github.com/o/r/pull/2", Number: 2, Merged: true}, want: []settledCall{{"https://github.com/o/r/pull/2", true}}, intent: domain.NotificationPRMerged},
		{name: "closed", pr: ports.SCMPRObservation{URL: "https://github.com/o/r/pull/3", Number: 3, Closed: true}, want: []settledCall{{"https://github.com/o/r/pull/3", false}}, intent: domain.NotificationPRClosedUnmerged},
		{name: "open", pr: ports.SCMPRObservation{URL: "https://github.com/o/r/pull/4", Number: 4}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := newFakeStore()
			notifications := &fakeNotificationSink{}
			watches := &fakePRSettledSink{}
			m := New(st, nil, WithNotificationSink(notifications))
			m.SetPRSettledSink(watches)
			st.sessions["mer-1"] = working("mer-1")
			if err := m.ApplySCMObservation(ctx, "mer-1", ports.SCMObservation{Fetched: true, PR: tc.pr}); err != nil {
				t.Fatal(err)
			}
			if len(watches.calls) != len(tc.want) || (len(tc.want) == 1 && watches.calls[0] != tc.want[0]) {
				t.Fatalf("settled calls = %+v, want %+v", watches.calls, tc.want)
			}
			if tc.intent != "" && (len(notifications.intents) != 1 || notifications.intents[0].Type != tc.intent) {
				t.Fatalf("notifications = %+v, want one %s", notifications.intents, tc.intent)
			}
		})
	}
}
