package review

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const reviewerIdleBeforeStop = 30 * time.Minute

type idleReviewChatStopper interface {
	StopIdleReviewChat(context.Context, domain.Review, time.Time, time.Time) error
}

func (e *Engine) stopIdleReviewers(ctx context.Context) error {
	stopper, ok := e.launcher.(idleReviewChatStopper)
	if !ok {
		return nil
	}
	handles, err := e.store.ListLiveReviewerHandles(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, handle := range handles {
		if handle.HandleID != reviewerChatHandlePrefix+handle.ReviewID {
			continue
		}
		unlock, ok := e.tryLockWorker(handle.SessionID)
		if !ok {
			continue
		}
		err := e.stopIdleReviewerLocked(ctx, stopper, handle)
		unlock()
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (e *Engine) stopIdleReviewerLocked(ctx context.Context, stopper idleReviewChatStopper, handle domain.ReviewerHandle) error {
	review, found, err := e.store.GetReviewBySessionAndHarness(ctx, handle.SessionID, handle.Harness)
	if err != nil || !found {
		return err
	}
	if review.ID != handle.ReviewID || review.ReviewerHandleID != handle.HandleID ||
		review.ReviewerLaunchID != handle.LaunchID || review.IsArchived ||
		review.InterfaceMode != domain.ReviewerInterfaceChat || review.ControllerGeneration == "" ||
		review.ProviderConversationID == "" {
		return nil
	}
	for _, stop := range e.pendingStops() {
		if stop.review.ID == review.ID {
			return nil
		}
	}
	runs, err := e.store.ListReviewRunsBySession(ctx, review.SessionID)
	if err != nil {
		return err
	}
	settledAt := reviewerRunSettlement(review, runs, e.runs.startedAt)
	now := e.clock()
	cutoff := now.Add(-reviewerIdleBeforeStop)
	if settledAt.IsZero() || settledAt.After(cutoff) {
		return nil
	}
	if err := stopper.StopIdleReviewChat(ctx, review, cutoff, settledAt); err != nil {
		return errors.Errorf("stop idle reviewer %s: %w", review.ID, err)
	}
	return nil
}

func reviewerRunSettlement(review domain.Review, runs []domain.ReviewRun, startedAt time.Time) time.Time {
	var latest time.Time
	for _, run := range runs {
		if !runMatchesReviewer(run, review) {
			continue
		}
		if !run.Status.IsFinal() || run.WorkerNotice == domain.ReviewWorkerNoticePending {
			return time.Time{}
		}
		// Legacy final runs and notices can have settled any time before startup.
		settledAt := startedAt
		if run.EndedAt != nil {
			settledAt = *run.EndedAt
		} else if !run.CreatedAt.Before(startedAt) {
			return time.Time{}
		}
		if run.WorkerNotice == domain.ReviewWorkerNoticeSent && run.DeliveredAt == nil && startedAt.After(settledAt) {
			settledAt = startedAt
		}
		for _, at := range []*time.Time{run.DeliveredAt, run.WorkerNoticeAttemptedAt} {
			if at != nil && at.After(settledAt) {
				settledAt = *at
			}
		}
		if settledAt.After(latest) {
			latest = settledAt
		}
	}
	return latest
}

func (l *agentLauncher) StopIdleReviewChat(ctx context.Context, review domain.Review, cutoff, runSettledAt time.Time) error {
	stopper, ok := l.chat.(idleReviewChatStopper)
	if !ok {
		return nil
	}
	return stopper.StopIdleReviewChat(ctx, review, cutoff, runSettledAt)
}
