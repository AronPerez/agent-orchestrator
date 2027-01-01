package chat

import (
	"context"
	"slices"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// reviewerLookInterval spaces the looks for a reviewer that is not proven gone.
const reviewerLookInterval = time.Minute

// reviewerLooks are the looks that go on, at most one for each review.
type reviewerLooks struct {
	every   time.Duration
	mu      sync.Mutex
	open    map[string]*reviewerLook
	running sync.WaitGroup
}

type reviewerLook struct {
	stop       context.CancelFunc
	generation string
	proven     bool
}

func (l *reviewerLook) hasProofFor(generation string) bool {
	return l.proven && generation != "" && l.generation == generation
}

func (l *reviewerLooks) stopAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, look := range l.open {
		look.stop()
	}
}

func (s *Service) keepLookingForReviewer(owner domain.ConversationOwner, host domain.SessionID, generation string, proven bool) {
	looks := &s.reviewerLooks
	looks.mu.Lock()
	defer looks.mu.Unlock()
	if s.undelivered.closing.Load() {
		return
	}
	if previous := looks.open[owner.ID]; previous != nil {
		if previous.hasProofFor(generation) {
			return
		}
		previous.stop()
	}
	lookCtx, stop := context.WithCancel(context.Background())
	look := &reviewerLook{stop: stop, generation: generation, proven: proven}
	looks.open[owner.ID] = look
	looks.running.Go(func() {
		defer stop()
		s.lookUntilReviewerSettles(lookCtx, owner, host, look)
		looks.mu.Lock()
		defer looks.mu.Unlock()
		if looks.open[owner.ID] == look {
			delete(looks.open, owner.ID)
		}
	})
}

func (s *Service) lookUntilReviewerSettles(ctx context.Context, owner domain.ConversationOwner, host domain.SessionID, look *reviewerLook) {
	ticker := time.NewTicker(s.reviewerLooks.every)
	defer ticker.Stop()
	reported := look.proven
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
		done, err := s.lookForReviewer(ctx, owner, host, look)
		if done || ctx.Err() != nil {
			return
		}
		if err != nil && !reported {
			s.log.Error("look for a lost reviewer", "review", owner.ID, "error", err)
			reported = true
		}
	}
}

// lookForReviewer looks once, and reports whether to stop looking: the work is
// closed, or a newer connection or reviewer has taken the review on. A review
// without a generation has no owner: a failed restore leaves it like that.
func (s *Service) lookForReviewer(ctx context.Context, owner domain.ConversationOwner, host domain.SessionID, look *reviewerLook) (done bool, err error) {
	ctx, cancel := context.WithTimeout(ctx, lostAgentSettleLimit)
	defer cancel()
	conversationID, current, err := s.reviewerChat(ctx, owner.ID)
	if err != nil {
		return false, err
	}
	if conversationID == "" || (current != "" && current != look.generation) {
		return true, nil
	}
	rows, err := s.reader.LoadConversationSnapshot(ctx, conversationID)
	if err != nil {
		return false, err
	}
	if !hasOpenWork(rows) {
		return true, nil
	}
	reuseProof := look.hasProofFor(current)
	if !reuseProof && s.providerHostGone == nil {
		return true, nil
	}
	if !reuseProof && !s.providerHostGone(host) {
		return false, nil
	}
	gate := s.controllerGate(owner)
	if err := gate.lock(ctx); err != nil {
		return false, err
	}
	defer gate.unlock()
	// Another agent can have started while this waited for the gate.
	if !reuseProof && !s.providerHostGone(host) {
		return false, nil
	}
	owned, err := s.store.CleanupOwnedReviewControllerWork(ctx, owner.ID, conversationID, current, s.now())
	return owned && err == nil, err
}

func hasOpenWork(rows ConversationRows) bool {
	return slices.ContainsFunc(rows.Turns, func(turn domain.ConversationTurn) bool { return !turn.State.Terminal() }) ||
		slices.ContainsFunc(rows.Activities, func(item domain.ConversationActivity) bool { return item.Status == domain.ActivityStatusRunning })
}
