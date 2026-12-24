package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

type movedSessions map[domain.SessionID]domain.SessionRecord

func (s movedSessions) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	rec, ok := s[id]
	return rec, ok, nil
}

// A Chat notice can be closed before the agent reads it, so it is sent under an
// id the lifecycle can read its delivery back from.
func TestPRMovedNoticeIsTrackedForAChat(t *testing.T) {
	const url = "https://github.com/acme/repo/pull/7"
	sendFailed := errors.New("send failed")
	for _, tc := range []struct {
		name    string
		mode    domain.SessionMode
		sendErr error
		queued  bool
		tracked bool
	}{
		{name: "running chat", mode: domain.SessionModeChat, tracked: true},
		{name: "sleeping chat", mode: domain.SessionModeChat, sendErr: chatsvc.ErrNoController, queued: true, tracked: true},
		{name: "failed send", mode: domain.SessionModeChat, sendErr: sendFailed},
		{name: "terminal", mode: domain.SessionModeTUI},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sentID, queuedID, trackedID string
			notice := prMovedNotice{
				sessions: movedSessions{"w-0": {ID: "w-0", Mode: tc.mode}},
				log:      slog.Default(),
				send: func(ctx context.Context, _ domain.SessionID, _ string) error {
					sentID = ports.ClientMessageIDFromContext(ctx)
					return tc.sendErr
				},
				queue: func(ctx context.Context, _ domain.SessionID, _ string) error {
					queuedID = ports.ClientMessageIDFromContext(ctx)
					return nil
				},
				track: func(_ context.Context, prURL string, from, to domain.SessionID, clientID string) error {
					if prURL != url || from != "w-0" || to != "w-1" {
						t.Fatalf("tracked %s from %s to %s", prURL, from, to)
					}
					trackedID = clientID
					return nil
				},
			}
			notice.tell(context.Background(), "w-0", "w-1", domain.PullRequest{URL: url, Number: 7})

			chat := tc.mode == domain.SessionModeChat
			if strings.HasPrefix(sentID, "pr-moved:") != chat || (!chat && sentID != "") {
				t.Fatalf("sent under %q in %s mode", sentID, tc.mode)
			}
			if tc.queued && queuedID != sentID {
				t.Fatalf("queued under %q, sent under %q", queuedID, sentID)
			}
			if tc.tracked != (trackedID != "") || (tc.tracked && trackedID != sentID) {
				t.Fatalf("tracked %q, sent %q", trackedID, sentID)
			}
		})
	}
}
