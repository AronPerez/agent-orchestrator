package chat_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

const lostReview = "review-lost"

// lostReviewer is a worker and its reviewer, each working on a turn. The
// connection to the reviewer is the one that drops.
type lostReviewer struct {
	t    *testing.T
	st   *sqlite.Store
	svc  *chatsvc.Service
	log  *lockedLog
	conv *fakeConversation // the reviewer's current agent
	fail bool              // the reviewer's next agent does not start
	next int
	// stops counts the hosts the service asked to stop.
	stops atomic.Int32
	// stopErr is what those hosts answer, after onStop.
	stopErr error
	onStop  func()
	// failedCommits counts the closes of the reviewer's work that still fail.
	failedCommits atomic.Int32
	onAppend      func(stored bool)
	onProjected   func(string)
	agent         func(*fakeConversation) ports.ChatConversation
	ids           atomic.Uint64
	// onReleasedList runs once the service has read which reviewers were given up.
	onReleasedList func()
}

func (s failingCommits) ProjectReviewProviderEvent(ctx context.Context, conversationID string, session domain.SessionID, reviewID, generation, providerEventID, method, payloadJSON string, now time.Time, project func(context.Context) error) (bool, error) {
	projected, err := s.Store.ProjectReviewProviderEvent(ctx, conversationID, session, reviewID, generation, providerEventID, method, payloadJSON, now, project)
	if s.r.onProjected != nil {
		s.r.onProjected(method)
	}
	return projected, err
}

// errOnlyHostExited is a stop that found the host killed and its agent gone.
var errOnlyHostExited = errors.New("the host was killed; its agent is gone")

// failingCommits is the store with closes that fail when they are committed.
type failingCommits struct {
	*sqlite.Store
	left *atomic.Int32
	r    *lostReviewer
}

func (s failingCommits) ListReleasedReviewsWithOpenTurns(ctx context.Context) ([]string, error) {
	ids, err := s.Store.ListReleasedReviewsWithOpenTurns(ctx)
	if s.r.onReleasedList != nil {
		s.r.onReleasedList()
	}
	return ids, err
}

func (s failingCommits) CleanupOwnedReviewControllerWork(ctx context.Context, reviewID, conversationID, generation string, now time.Time) (bool, error) {
	if s.left.Add(-1) >= 0 {
		return true, errors.New("the commit failed")
	}
	return s.Store.CleanupOwnedReviewControllerWork(ctx, reviewID, conversationID, generation, now)
}

func (s failingCommits) AppendReviewUserMessage(ctx context.Context, conversationID string, sessionID domain.SessionID, reviewID, generation string,
	message domain.ConversationMessage, turnID string, now time.Time) (bool, error) {
	if s.r.onAppend == nil {
		return s.Store.AppendReviewUserMessage(ctx, conversationID, sessionID, reviewID, generation, message, turnID, now)
	}
	s.r.onAppend(false)
	defer s.r.onAppend(true)
	return s.Store.AppendReviewUserMessage(ctx, conversationID, sessionID, reviewID, generation, message, turnID, now)
}

func newLostReviewer(t *testing.T, options ...func(*lostReviewer)) *lostReviewer {
	t.Helper()
	r := &lostReviewer{t: t, st: openStore(t), log: &lockedLog{}}
	now := time.Now().UTC()
	if err := r.st.UpsertReview(t.Context(), domain.Review{ID: lostReview, SessionID: testSession, ProjectID: testProject,
		Harness: domain.ReviewerCodex, InterfaceMode: domain.ReviewerInterfaceChat, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	for _, option := range options {
		option(r)
	}
	r.serve()
	t.Cleanup(func() { r.svc.StopAll(context.Background()) })
	r.work(domain.SessionConversationOwner(testSession))
	r.work(r.owner())
	r.await(domain.TurnStateRunning)
	return r
}

// serve starts a service over the reviewer's store.
func (r *lostReviewer) serve() {
	startAgent := func(host domain.SessionID) (ports.ChatConversation, error) {
		if r.fail {
			return nil, errors.New("the agent does not start")
		}
		conv := newFakeConversation()
		conv.turnSeq = r.next
		r.next += 10
		conv.onSend = func(turn string) {
			conv.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: turn})
		}
		if host == testSession {
			return detachingConversation{conv}, nil
		}
		r.conv = conv
		if r.agent != nil {
			return r.agent(conv), nil
		}
		return conv, nil
	}
	r.svc = chatsvc.New(chatsvc.Options{Store: failingCommits{Store: r.st, left: &r.failedCommits, r: r}, Sessions: r.st, Reader: fullSnapshotReader(r.st), Log: slog.New(slog.NewTextHandler(r.log, nil)),
		NewID: func() string { return fmt.Sprintf("lost-reviewer-%d", r.ids.Add(1)) },
		StopProviderHost: func(ctx context.Context, _ domain.SessionID) error {
			if err := ctx.Err(); err != nil {
				return err // Like the real one, which then sends the host nothing.
			}
			r.stops.Add(1)
			if r.onStop != nil {
				r.onStop()
			}
			return r.stopErr
		},
		OnlyHostExited: func(err error) bool { return errors.Is(err, errOnlyHostExited) },
		Drivers: fakeRegistry{driver: fakeDriver{
			start:  func(cfg ports.ChatStartConfig) (ports.ChatConversation, error) { return startAgent(cfg.SessionID) },
			resume: func(cfg ports.ChatResumeConfig) (ports.ChatConversation, error) { return startAgent(cfg.SessionID) },
		}}})
}

func (r *lostReviewer) owner() domain.ConversationOwner {
	return domain.ReviewConversationOwner(lostReview)
}

func (r *lostReviewer) start(owner domain.ConversationOwner) error {
	_, err := r.svc.Start(context.Background(), chatsvc.StartConfig{Owner: owner, SessionID: testSession, ProjectID: testProject,
		Harness: domain.HarnessCodex, WorkspacePath: r.t.TempDir()})
	return err
}

// work starts owner's agent and gives it a turn.
func (r *lostReviewer) work(owner domain.ConversationOwner) {
	r.t.Helper()
	if err := r.start(owner); err != nil {
		r.t.Error(err)
		return
	}
	if _, err := r.svc.SendForOwner(context.Background(), owner, ports.ChatUserMessage{Text: "work"}); err != nil {
		r.t.Error(err)
	}
}

// drop loses the connection to the reviewer's current agent.
func (r *lostReviewer) drop() {
	r.t.Helper()
	ctrl, err := r.svc.ControllerForOwner(r.owner())
	if err != nil {
		r.t.Error(err)
		return
	}
	r.conv.emit(lostConnection)
	_ = r.conv.Close()
	ctrl.Wait()
}

// await waits for the states of the reviewer's turns, oldest first.
func (r *lostReviewer) await(want ...domain.TurnState) {
	r.t.Helper()
	conversation, err := r.st.ConversationForReview(context.Background(), lostReview)
	if err != nil {
		r.t.Fatal(err)
	}
	awaitStoreSnapshot(r.t, r.st, conversation.ID, func(s store.ConversationSnapshot) bool {
		if len(s.Turns) != len(want) {
			return false
		}
		for i, turn := range s.Turns {
			if turn.State != want[i] {
				return false
			}
		}
		return true
	})
}

// A reviewer's turn ends only on proof that its own agent is gone, and only
// while no newer agent has taken the review on. The service just looks: it asks
// no host to stop.
func TestALostReviewersTurn(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	for name, tc := range map[string]struct {
		// gone answers look n, counted from 1, for the reviewer's host.
		gone       func(r *lostReviewer, n int32) bool
		workerGone bool
		want       []domain.TurnState
		warned     bool
	}{
		"its host needs a moment to end": {
			gone: func(_ *lostReviewer, n int32) bool { return n >= 3 },
			want: []domain.TurnState{failed},
		},
		"no proof": {
			gone: func(*lostReviewer, int32) bool { return false },
			want: []domain.TurnState{running}, warned: true,
		},
		"its worker's host is gone, its own is not": {
			gone:       func(*lostReviewer, int32) bool { return false },
			workerGone: true,
			want:       []domain.TurnState{running}, warned: true,
		},
		"its next agent works": {
			gone: func(r *lostReviewer, n int32) bool {
				if n == 1 {
					r.work(r.owner())
				}
				return true
			},
			want: []domain.TurnState{failed, running},
		},
		"its next agent was lost too and may still work": {
			gone: func(r *lostReviewer, n int32) bool {
				if n == 1 {
					r.work(r.owner())
					r.await(failed, running)
					r.drop()
				}
				return n == 1
			},
			want: []domain.TurnState{failed, running}, warned: true,
		},
		"its next agent did not start": {
			gone: func(r *lostReviewer, n int32) bool {
				if n == 1 {
					r.fail = true
					if err := r.start(r.owner()); err == nil {
						r.t.Error("the next agent started")
					}
				}
				return true
			},
			want: []domain.TurnState{failed},
		},
		"the service stops": {
			gone: func(r *lostReviewer, _ int32) bool {
				r.svc.StopAll(context.Background())
				return false
			},
			want: []domain.TurnState{running},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newLostReviewer(t)
			var looks atomic.Int32
			var wrong atomic.Bool
			r.svc.SetLostAgentCheck(func(id domain.SessionID) bool {
				if id != "review-"+lostReview {
					t.Errorf("looked for the host of %q, want only the reviewer's", id)
					wrong.Store(true)
					return tc.workerGone
				}
				return !wrong.Load() && tc.gone(r, looks.Add(1))
			}, quickLooks...)

			r.drop()
			r.svc.WaitForLostAgentChecks()

			r.await(tc.want...)
			if warned := strings.Contains(r.log.String(), "level=WARN msg=\"reviewer not proven gone"); warned != tc.warned {
				t.Fatalf("warned = %v, want %v; log:\n%s", warned, tc.warned, r.log)
			}
			if strings.Contains(r.log.String(), "error=<nil>") {
				t.Fatalf("the warning names an error that did not happen; log:\n%s", r.log)
			}
			if stops := r.stops.Load(); stops != 0 {
				t.Fatalf("hosts told to stop = %d, want none", stops)
			}
			worker, err := r.svc.Snapshot(context.Background(), testSession)
			if err != nil || len(worker.Turns) != 1 || worker.Turns[0].State != running {
				t.Fatalf("the worker's turns = %+v, %v, want its one turn running", worker.Turns, err)
			}
		})
	}
}
