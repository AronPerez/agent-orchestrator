package review

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/reaper"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

// scriptedStopLauncher's force-stop fails with err, and is confirmed once err
// is nil.
type scriptedStopLauncher struct {
	*fakeLauncher
	err   error
	calls int
}

func (l *scriptedStopLauncher) ForceStop(context.Context, string) (bool, error) {
	l.calls++
	return l.err == nil, l.err
}

type reportTransport struct{ events chan *sentry.Event }

func (*reportTransport) Configure(sentry.ClientOptions)        {}
func (*reportTransport) Flush(time.Duration) bool              { return true }
func (*reportTransport) FlushWithContext(context.Context) bool { return true }
func (*reportTransport) Close()                                {}
func (r *reportTransport) SendEvent(event *sentry.Event)       { r.events <- event }

// wantStopOwed fails unless the reviewer is still to be stopped: the request is
// pending, its handle is kept, and the reply a caller reads says its run failed
// for reason, not that the reviewer was stopped.
func wantStopOwed(t *testing.T, s *lifecycleEngine, reason domain.ReviewFailureReason) {
	t.Helper()
	res, err := s.List(context.Background(), s.worker.ID)
	if err != nil || len(res.Runs) != 1 {
		t.Fatalf("List = %+v, %v; want the one run", res.Runs, err)
	}
	wantRun(t, res.Runs[0], domain.ReviewRunFailed, reason)
	if handle, stops := s.review(t).ReviewerHandleID, s.pendingStops(); handle == "" || len(stops) != 1 {
		t.Fatalf("stop treated as done: handle=%q stops=%+v", handle, stops)
	}
}

// A refused force-stop is tried again on every pass, but the same refusal does
// not fail every pass: the reaper logs and reports whatever a pass returns.
func TestRefusedReviewerStopIsLoggedPerReasonAndReportedOnce(t *testing.T) {
	// Each sets up a reviewer that the next passes have to force-stop, and
	// returns why its run ends.
	paths := map[string]func(*testing.T, *lifecycleEngine, *scriptedStopLauncher) domain.ReviewFailureReason{
		"after a cancel": func(t *testing.T, s *lifecycleEngine, launcher *scriptedStopLauncher) domain.ReviewFailureReason {
			s.restart(t, launcher.fakeLauncher, RunLifecycleConfig{})
			s.launcher = launcher
			s.trigger(t)
			if _, err := s.Cancel(context.Background(), s.worker.ID); err != nil {
				t.Fatal(err)
			}
			// The kill that follows the cancel timeout is the first one refused,
			// here inside a List call, whose reply must not call it cancelled.
			s.advance(DefaultRunLifecycleConfig().CancelTimeout)
			wantStopOwed(t, s, domain.ReviewFailureCancelUnconfirmed)
			return domain.ReviewFailureCancelUnconfirmed
		},
		"left by a previous daemon": func(t *testing.T, s *lifecycleEngine, launcher *scriptedStopLauncher) domain.ReviewFailureReason {
			s.trigger(t)
			launcher.spawned = false
			s.restartBeforeBoot(t, launcher.fakeLauncher, RunLifecycleConfig{})
			s.launcher = launcher
			return domain.ReviewFailureDaemonRestarted
		},
	}
	for name, arrange := range paths {
		t.Run(name, func(t *testing.T) {
			transport := &reportTransport{events: make(chan *sentry.Event, 10)}
			if err := sentryobs.Init(sentryobs.Config{
				DSN: "https://public@example.com/1", InstallID: "ins_sampled_5", Release: "1.0.0", Environment: "development", Transport: transport,
			}); err != nil {
				t.Fatal(err)
			}
			sentryobs.SetPolicyCheck(func(context.Context) bool { return true })
			var logs bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() {
				slog.SetDefault(previous)
				sentryobs.SetPolicyCheck(nil)
				_ = sentryobs.Init(sentryobs.Config{})
			})

			launcher := &scriptedStopLauncher{fakeLauncher: &fakeLauncher{handle: "review-mer-1"}, err: proctree.ErrHoldsSelf}
			s := newLifecycleEngine(t, launcher.fakeLauncher)
			reason := arrange(t, &s, launcher)

			// passes runs three reaper cycles, each of which must try the stop
			// again and hand the reaper want to log, then counts the log lines
			// that name the refusal.
			passes := func(when string, want error, refusalLines int) {
				t.Helper()
				for range 3 {
					before := launcher.calls
					s.advance(reaper.DefaultTickInterval)
					err := s.reaper.Tick(context.Background())
					if want == nil && err != nil || want != nil && !errors.Is(err, want) {
						t.Fatalf("%s: pass error = %v, want %v", when, err, want)
					}
					if launcher.calls <= before {
						t.Fatalf("%s: the stop was not tried again", when)
					}
				}
				if got := strings.Count(logs.String(), proctree.ErrHoldsSelf.Error()); got != refusalLines {
					t.Fatalf("%s: refusal logged %d times, want %d:\n%s", when, got, refusalLines, logs.String())
				}
				wantStopOwed(t, &s, reason)
			}

			passes("first refusal", nil, 1)
			launcher.err = fmt.Errorf("hold reviewer process tree: %w", proctree.ErrHoldsSelf)
			passes("another reason", nil, 2)
			other := errors.New("read process identities: no reading")
			launcher.err = other
			passes("another failure", other, 2)
			launcher.err = proctree.ErrHoldsSelf
			passes("refused again", nil, 3)

			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := sentryobs.Drain(ctx); err != nil {
				t.Fatal(err)
			}
			if got := len(transport.events); got != 1 {
				t.Fatalf("refusal reported %d times, want 1", got)
			}

			launcher.err = nil
			s.pass(t)
			if s.review(t).ReviewerHandleID != "" || len(s.pendingStops()) != 0 {
				t.Fatalf("confirmed stop did not release the reviewer: handle=%q stops=%+v", s.review(t).ReviewerHandleID, s.pendingStops())
			}
		})
	}
}
