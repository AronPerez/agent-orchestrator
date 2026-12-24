package sessioncontract

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// GetLatestReportBySession is the plain fixture's answer: no report yet.
func (f *fakeStore) GetLatestReportBySession(context.Context, domain.SessionID) (domain.ReportRecord, bool, error) {
	return domain.ReportRecord{}, false, nil
}

type reportedStore struct {
	*fakeStore
	latest domain.ReportRecord
	err    error
}

func (s reportedStore) GetLatestReportBySession(context.Context, domain.SessionID) (domain.ReportRecord, bool, error) {
	return s.latest, s.err == nil, s.err
}

// waitingReport is filed 20 minutes before now; a zero length names none.
func waitingReport(now time.Time, length time.Duration) domain.ReportRecord {
	rec := domain.ReportRecord{State: domain.ReportWaiting, CreatedAt: now.Add(-20 * time.Minute)}
	if length > 0 {
		rec.SettlementDeadline = rec.CreatedAt.Add(length)
	}
	return rec
}

func TestEvaluateSessionAndTheLatestReport(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		latest domain.ReportRecord
		nudged bool // an earlier sweep already nudged, so this one would escalate
		want   Action
	}{
		{name: "running wait is not nudged", latest: waitingReport(now, time.Hour)},
		{name: "wait with no length is not nudged", latest: waitingReport(now, 0)},
		{name: "running wait is not escalated", latest: waitingReport(now, time.Hour), nudged: true},
		{name: "wait that ran out is nudged", latest: waitingReport(now, 10*time.Minute), want: ActionNudged},
		{name: "wait ending now is nudged", latest: waitingReport(now, 20*time.Minute), want: ActionNudged},
		{name: "wait that ran out is escalated", latest: waitingReport(now, 10*time.Minute), nudged: true, want: ActionEscalated},
		{name: "quiet after a checkpoint is nudged", latest: domain.ReportRecord{State: domain.ReportCheckpoint}, want: ActionNudged},
		{name: "quiet after a silent stop note is nudged", latest: domain.ReportRecord{State: domain.ReportSilent}, want: ActionNudged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, id := contractFixture(now)
			if tc.nudged {
				rec := store.sessions[id]
				nudgedAt := now.Add(-15 * time.Minute)
				rec.ContractStallNudgedAt = &nudgedAt
				store.sessions[id] = rec
			}
			nudger := &fakeNudger{sent: true}
			reporter := &fakeReporter{}
			notifier := &fakeNotifier{}
			c := New(reportedStore{fakeStore: store, latest: tc.latest}, nudger, reporter, notifier, Config{Clock: func() time.Time { return now }})

			result, err := c.EvaluateSession(context.Background(), id)
			if err != nil || result.Action != tc.want {
				t.Fatalf("result=%+v err=%v, want action %q", result, err, tc.want)
			}
			if tc.want == ActionNone && (len(nudger.calls) != 0 || len(reporter.calls) != 0 || len(notifier.intents) != 0) {
				t.Fatalf("nudges=%v reports=%v notifications=%+v, want none", nudger.calls, reporter.calls, notifier.intents)
			}
		})
	}
}

func TestEvaluateSessionTimeLimitStillExpiresDuringAWait(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	store, id := contractFixture(now)
	later := now.Add(2 * time.Hour)
	c := New(reportedStore{fakeStore: store, latest: waitingReport(now, 24*time.Hour)}, &fakeNudger{sent: true}, nil, nil, Config{Clock: func() time.Time { return later }})

	result, err := c.EvaluateSession(context.Background(), id)
	if err != nil || result.Action != ActionLimitHit {
		t.Fatalf("result=%+v err=%v", result, err)
	}
}

func TestEvaluateSessionDoesNotNudgeWhenTheReportCannotBeRead(t *testing.T) {
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	store, id := contractFixture(now)
	nudger := &fakeNudger{sent: true}
	failure := errors.New("database is closed")
	c := New(reportedStore{fakeStore: store, err: failure}, nudger, nil, nil, Config{Clock: func() time.Time { return now }})

	if _, err := c.EvaluateSession(context.Background(), id); !errors.Is(err, failure) || len(nudger.calls) != 0 {
		t.Fatalf("err=%v nudges=%v", err, nudger.calls)
	}
}
