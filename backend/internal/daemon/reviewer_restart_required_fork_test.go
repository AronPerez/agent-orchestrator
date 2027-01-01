package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reviewcore "github.com/aoagents/agent-orchestrator/backend/internal/review"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

type lostHostDriver struct {
	refusingDriver
	err error
}

func (d lostHostDriver) Driver(domain.AgentHarness) (ports.ChatDriver, error) { return d, nil }
func (d lostHostDriver) Start(context.Context, ports.ChatStartConfig) (ports.ChatConversation, error) {
	return nil, d.err
}

// The review's answer asks for a restart only when nothing else failed, and only the
// daemon can still tell: later the error has no chain.
func TestReviewerChatNeedsARestartOnlyWhenNothingElseFailed(t *testing.T) {
	unclean := &persistenthost.RestartRequiredError{Err: errors.New("killed on this boot")}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"an unclean end":                  {unclean, true},
		"an unclean end and a full disk":  {errors.Join(unclean, errors.New("disk full")), false},
		"an end that could not be judged": {errors.New("boot identity unreadable"), false},
	} {
		t.Run(name, func(t *testing.T) {
			store, workers := newSleepingChatWorkers(t)
			now := time.Now().UTC()
			if err := store.UpsertReview(t.Context(), domain.Review{
				ID: "review-1", SessionID: workers[0].ID, ProjectID: "shop", Harness: domain.ReviewerCodex,
				InterfaceMode: domain.ReviewerInterfaceChat, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			chat := chatLauncher{svc: chatsvc.New(chatsvc.Options{
				Store: store, Sessions: store, NewID: uuid.NewString, Drivers: lostHostDriver{err: errors.Join(ports.ErrChatRecoveryInconclusive, tc.err)},
			})}
			_, err := chat.RestoreReviewChat(t.Context(), reviewcore.ReviewerChatStart{
				ReviewID: "review-1", WorkerID: workers[0].ID, ProjectID: "shop", Harness: domain.HarnessCodex, WorkspacePath: workers[0].Metadata.WorkspacePath,
			})
			if !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
				t.Fatalf("RestoreReviewChat = %v, want the driver's failure", err)
			}
			if got := errors.Is(err, ports.ErrChatRestartRequired); got != tc.want {
				t.Errorf("needs a restart = %v, want %v (%v)", got, tc.want, err)
			}
		})
	}
}
