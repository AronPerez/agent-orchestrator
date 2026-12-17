package automation

import (
	"context"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const (
	// maxOpenSessions is how many sessions a schedule that runs more than once a
	// day may leave open before it stops starting more.
	maxOpenSessions = 3

	// Skip reasons. A streak with one reason is stored as one run, so these
	// carry no times.
	skippedMissed  = "Skipped: Orchestrator was not running at the scheduled time"
	skippedBusy    = "Skipped: the previous run was still working"
	skippedOpen    = "Skipped: 3 sessions from this automation are still open"
	skippedLimited = "Skipped: the last run is stopped at a usage limit"
)

// clockShift bounds how far a stored next run can sit from the time computed
// now: the longest daylight-saving change.
const clockShift = 2 * time.Hour

// storedAcrossClockChange reconciles a next run stored when a skipped spring time
// was placed elsewhere, later in some zones and earlier in others. It reports
// whether last, the newest time due, is the run to start now; false with no
// error means the real time has not come yet.
func storedAcrossClockChange(definition domain.Automation, last time.Time) (bool, error) {
	stored := definition.NextRunAt
	if stored.Sub(last) <= clockShift && (definition.LastRunAt == nil || last.After(*definition.LastRunAt)) {
		return true, nil
	}
	upcoming, err := NextOccurrence(definition.RRuleText, definition.Timezone, stored.Add(-time.Second))
	if err == nil && upcoming.Sub(stored) <= clockShift {
		return false, nil
	}
	return false, errors.Errorf("latest occurrence precedes schedule cursor")
}

// skipReason says why a schedule that runs more than once a day passes over an
// occurrence, so it can neither pile up sessions nor burn quota. "" starts it.
func (s *Service) skipReason(ctx context.Context, store schedulerStore, id domain.AutomationID, occurrence time.Time, interval time.Duration, now time.Time) (string, error) {
	// A time missed by sleep or downtime is caught up only while it is the
	// current one.
	if now.Sub(occurrence) >= interval {
		return skippedMissed, nil
	}
	active, err := store.ListActiveAutomationRuns(ctx)
	if err != nil {
		return "", err
	}
	for _, run := range active {
		if run.AutomationID == id && run.Status == domain.AutomationRunSpawning {
			return skippedBusy, nil
		}
	}
	sessionID, found, err := store.LatestAutomationRunSessionID(ctx, id)
	if err != nil {
		return "", err
	}
	if found {
		session, found, err := store.GetSession(ctx, sessionID)
		if err != nil {
			return "", err
		}
		if found && !session.IsTerminated {
			limit, err := store.SessionUsageLimit(ctx, sessionID)
			if err != nil {
				return "", err
			}
			if limit != nil && (limit.ResetsAt == nil || limit.ResetsAt.After(now)) {
				return skippedLimited, nil
			}
			switch session.Activity.State {
			case domain.ActivityActive, domain.ActivityWaitingInput, domain.ActivityBlocked:
				return skippedBusy, nil
			}
		}
	}
	open, err := store.CountOpenAutomationSessions(ctx, id)
	if err != nil {
		return "", err
	}
	if open >= maxOpenSessions {
		return skippedOpen, nil
	}
	return "", nil
}
