package review

import (
	"context"
	"fmt"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const reviewerIdleBeforeStop = 30 * time.Minute

type idleReviewChatStopper interface {
	StopIdleReviewChat(context.Context, domain.Review, time.Time, time.Time) error
}

type reviewNoticeChatDeliveryReader interface {
	ReviewNoticeChatDelivery(context.Context, domain.SessionID, string) (domain.TurnState, string, bool, bool, error)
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
	settledAt, err := e.reviewerRunSettlement(ctx, review, runs)
	if err != nil {
		return err
	}
	now := e.clock()
	cutoff := now.Add(-reviewerIdleBeforeStop)
	if err := stopper.StopIdleReviewChat(ctx, review, cutoff, settledAt); err != nil {
		return errors.Errorf("stop idle reviewer %s: %w", review.ID, err)
	}
	return nil
}

func (e *Engine) reviewerRunSettlement(ctx context.Context, review domain.Review, runs []domain.ReviewRun) (time.Time, error) {
	startedAt := e.runs.startedAt
	var latest time.Time
	for _, run := range runs {
		if !runMatchesReviewer(run, review) {
			continue
		}
		if !run.Status.IsFinal() {
			return time.Time{}, nil
		}
		// Legacy final runs and notices can have settled any time before startup.
		settledAt := startedAt
		if run.EndedAt != nil {
			settledAt = *run.EndedAt
		} else if !run.CreatedAt.Before(startedAt) {
			return time.Time{}, nil
		}
		if run.WorkerNotice == domain.ReviewWorkerNoticePending {
			waiting, err := e.pendingNoticeKeepsReviewer(ctx, run)
			if err != nil || waiting {
				return time.Time{}, err
			}
		} else if idleDeadline := settledAt.Add(reviewerIdleBeforeStop); run.DeliveredAt == nil || run.DeliveredAt.Before(idleDeadline) {
			if run.WorkerNotice == domain.ReviewWorkerNoticeSent && run.DeliveredAt == nil && startedAt.After(settledAt) {
				settledAt = startedAt
			}
			for _, at := range []*time.Time{run.DeliveredAt, run.WorkerNoticeAttemptedAt} {
				if at != nil && at.After(settledAt) && at.Before(idleDeadline) {
					settledAt = *at
				}
			}
		}
		if settledAt.After(latest) {
			latest = settledAt
		}
	}
	return latest, nil
}

func (e *Engine) pendingNoticeKeepsReviewer(ctx context.Context, run domain.ReviewRun) (bool, error) {
	if run.RequesterSessionID == "" || e.sessions == nil {
		return true, nil
	}
	requester, found, err := e.sessions.GetSession(ctx, run.RequesterSessionID)
	if err != nil {
		return true, err
	}
	if found && !requester.IsTerminated && requester.Activity.State != domain.ActivityExited && requester.HibernatedAt == nil &&
		(e.requesterUnreachable == nil || !e.requesterUnreachable(run.RequesterSessionID)) {
		return true, nil
	}
	if found && domain.NormalizeSessionMode(requester.Mode) != domain.SessionModeChat {
		return false, nil
	}
	chat, ok := e.store.(reviewNoticeChatDeliveryReader)
	if !ok {
		return true, nil
	}
	for attempt := 0; attempt <= run.WorkerNoticeAttempts; attempt++ {
		clientID := fmt.Sprintf(domain.ReviewDoneClientIDPrefix+"%s:%d", run.ID, attempt)
		state, _, _, found, err := chat.ReviewNoticeChatDelivery(ctx, run.RequesterSessionID, clientID)
		if err != nil || (found && (state == domain.TurnStateQueued || state == domain.TurnStateRunning)) {
			return true, err
		}
	}
	return false, nil
}

func (l *agentLauncher) StopIdleReviewChat(ctx context.Context, review domain.Review, cutoff, runSettledAt time.Time) error {
	stopper, ok := l.chat.(idleReviewChatStopper)
	if !ok {
		return nil
	}
	return stopper.StopIdleReviewChat(ctx, review, cutoff, runSettledAt)
}
