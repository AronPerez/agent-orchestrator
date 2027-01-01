package prwatch

import (
	"context"
	"encoding/json"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	rules "github.com/aoagents/agent-orchestrator/backend/pkg/prwatch"
)

// alreadyTold is the baseline of a watch on CI or on the PR needing the user that counts only from now: what it would say
// of the PR as it is counts as said.
func (w *Watcher) alreadyTold(ctx context.Context, ref domain.PRWatchRef, event domain.FollowUpEvent, now time.Time) (string, error) {
	tracked, err := w.d.Store.ListTrackedPRs(ctx)
	if err != nil {
		return "", err
	}
	t, ok := tracked[ref.Key()]
	pr, threads := t.PR, ports.WatchedThreads{}
	if !ok || !rules.StoredDecides(string(event), pr) {
		if !w.allowed(ctx, now, 1) {
			return "", errors.New("PR watching is temporarily paused")
		}
		ctx, cancel := context.WithTimeout(ctx, passTimeout)
		defer cancel()
		prs, err := w.d.Provider.FetchWatchedPRs(ctx, []domain.PRWatchRef{ref}, w.spender(ctx, now))
		if err != nil {
			w.pause(err, now)
			return "", err
		}
		if pr = prs[ref.Key()]; pr.Read != ports.WatchedPRFound || pr.HeadSHA == "" {
			return "", errors.New("GitHub did not return the PR head")
		}
		pr.Needs.CommentsUnread = false
		if event == domain.PRWatchNeedsUser && w.allowed(ctx, now, 1) {
			if read, cost, err := w.d.Provider.FetchWatchedThreads(ctx, []domain.PRWatchRef{ref}, ""); err != nil {
				w.pause(err, now)
			} else {
				w.count(cost, now)
				threads = read[ref.Key()]
				pr.Needs.OpenComments = threads.Actionable > 0
			}
		}
	}
	base := rules.Judge(string(event), seen{}, pr, threads, false, now).Seen
	base.Looked, base.Head, base.ReviewRequest = true, pr.HeadSHA, pr.ReviewRequestID
	data, err := json.Marshal(base)
	return string(data), err
}
