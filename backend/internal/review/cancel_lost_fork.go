package review

import (
	"context"
	"slices"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// stopLostReviewers stops the worker's Chat reviewers that have a turn open but
// neither a connection nor a pass, active or cancelled by this call. Without a pass
// a cancel would miss them. It waits for the worker's lock only when there is one:
// any other cancel must not.
func (e *Engine) stopLostReviewers(ctx context.Context, workerID domain.SessionID, cancelled []domain.ReviewRun) error {
	if handles, err := e.lostReviewerHandles(ctx, workerID, cancelled); err != nil || len(handles) == 0 {
		return err
	}
	unlock := e.lockWorker(workerID)
	defer unlock()
	handles, err := e.lostReviewerHandles(ctx, workerID, cancelled)
	if err != nil {
		return err
	}
	var errs []error
	for _, handle := range handles {
		if err := e.launcher.Destroy(ctx, handle); err != nil && !errors.Is(err, ports.ErrReviewerNotProvenGone) {
			errs = append(errs, errors.Errorf("stop a reviewer that lost its connection: %w", err))
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) lostReviewerHandles(ctx context.Context, workerID domain.SessionID, cancelled []domain.ReviewRun) ([]string, error) {
	active, err := e.store.ListActiveReviewRunsBySession(ctx, workerID)
	if err != nil {
		return nil, err
	}
	reviews, err := e.store.ListReviewsBySession(ctx, workerID)
	if err != nil {
		return nil, err
	}
	lookup := newReviewLookup(reviews)
	working := make(map[string]bool, len(active)+len(cancelled))
	for _, run := range slices.Concat(active, cancelled) {
		if review, ok := lookup.find(run); ok {
			working[review.ID] = true
		}
	}
	var handles []string
	for _, review := range reviews {
		if working[review.ID] {
			continue
		}
		lost, err := e.lostWithOpenTurn(ctx, review)
		if err != nil {
			return nil, err
		}
		if lost {
			handles = append(handles, reviewerProbeHandle(review))
		}
	}
	return handles, nil
}

// lostWithOpenTurn reports whether nothing is connected to a Chat reviewer that
// still has a turn open. An archived one is left to the looks for it.
func (e *Engine) lostWithOpenTurn(ctx context.Context, review domain.Review) (bool, error) {
	if review.InterfaceMode != domain.ReviewerInterfaceChat || review.IsArchived {
		return false, nil
	}
	conversation, err := e.store.ConversationForReview(ctx, review.ID)
	if errors.Is(err, domain.ErrNoConversation) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, settled, err := e.store.ReviewerTurnSettlement(ctx, review.ID, conversation.ID); err != nil || settled {
		return false, err
	}
	alive, err := e.launcher.Alive(ctx, reviewerProbeHandle(review), review.ReviewerLaunchID)
	return err == nil && !alive, err
}
