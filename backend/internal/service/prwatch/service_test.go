package prwatch_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/prwatch"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

const prURL = "https://github.com/acme/widgets/pull/7"

type sent struct {
	session domain.SessionID
	key     string
	message string
}

type fakeNudger struct {
	mu    sync.Mutex
	sends []sent
	err   error
}

func (n *fakeNudger) NudgeSession(_ context.Context, id domain.SessionID, key, message string) (bool, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.err != nil {
		return false, n.err
	}
	n.sends = append(n.sends, sent{id, key, message})
	return true, nil
}

func (n *fakeNudger) all() []sent {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]sent(nil), n.sends...)
}

type fixture struct {
	store   *sqlite.Store
	now     time.Time
	owner   domain.SessionRecord
	watcher domain.SessionRecord
}

func newFixture(t *testing.T, withOrchestrator bool) *fixture {
	t.Helper()
	ctx := context.Background()
	s := sqlitetest.MustOpen(t)
	now := time.Date(2026, time.December, 16, 12, 0, 0, 0, time.UTC)
	if err := s.UpsertProject(ctx, domain.ProjectRecord{ID: "widgets", Path: "/tmp/widgets", RepoOriginURL: "https://github.com/acme/widgets.git", RegisteredAt: now}); err != nil {
		t.Fatal(err)
	}
	f := &fixture{store: s, now: now}
	f.owner = f.session(t, domain.KindWorker, "owner")
	f.watcher = f.session(t, domain.KindWorker, "watcher")
	if withOrchestrator {
		f.session(t, domain.KindOrchestrator, "orchestrator")
	}
	f.writePR(t, false, false)
	return f
}

func (f *fixture) session(t *testing.T, kind domain.SessionKind, name string) domain.SessionRecord {
	t.Helper()
	rec, err := f.store.CreateSession(context.Background(), domain.SessionRecord{
		ProjectID: "widgets", Kind: kind, Harness: domain.HarnessClaudeCode, DisplayName: name,
		Activity:  domain.Activity{State: domain.ActivityIdle, LastActivityAt: f.now},
		Metadata:  domain.SessionMetadata{Branch: "feat/" + name, WorkspacePath: "/ws/" + name},
		CreatedAt: f.now, UpdatedAt: f.now,
	})
	if err != nil {
		t.Fatal(err)
	}
	return rec
}

func (f *fixture) writePR(t *testing.T, merged, closed bool) {
	t.Helper()
	if err := f.store.WritePR(context.Background(), domain.PullRequest{
		URL: prURL, SessionID: f.owner.ID, Number: 7, Merged: merged, Closed: closed, UpdatedAt: f.now,
	}, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) end(t *testing.T, rec domain.SessionRecord) {
	t.Helper()
	rec, _, err := f.store.GetSession(context.Background(), rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.IsTerminated = true
	if err := f.store.UpdateSession(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) setActivity(t *testing.T, state domain.ActivityState) {
	t.Helper()
	rec, _, err := f.store.GetSession(context.Background(), f.watcher.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Activity.State = state
	if err := f.store.UpdateSession(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) service(n *fakeNudger) *prwatch.Service {
	return prwatch.New(prwatch.Deps{Store: f.store, Nudger: n, Now: func() time.Time { return f.now }})
}

func (f *fixture) watch(t *testing.T, svc *prwatch.Service, ref string) domain.PRWatch {
	t.Helper()
	res, err := svc.Watch(context.Background(), f.watcher.ID, ref, "Start the follow-up PR")
	if err != nil || res.Watch == nil || res.State != prwatch.PROpen {
		t.Fatalf("watch = %+v, %v; want an open watch", res, err)
	}
	return *res.Watch
}

func runDue(t *testing.T, svc *prwatch.Service) int {
	t.Helper()
	pending, err := svc.RunDue(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return pending
}

func TestWatchFiresOnceAcrossRepeatedFactsAndRestart(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	nudger := &fakeNudger{}
	svc := f.service(nudger)
	watch := f.watch(t, svc, "#7")

	f.writePR(t, true, false)
	svc.PRSettled(ctx, prURL, true)
	svc.PRSettled(ctx, prURL, true)
	runDue(t, svc)
	svc.PRSettled(ctx, prURL, true)
	runDue(t, svc)
	runDue(t, f.service(nudger))

	sends := nudger.all()
	if len(sends) != 1 {
		t.Fatalf("sends = %+v, want exactly one", sends)
	}
	got := sends[0]
	if got.session != f.watcher.ID || got.key != "pr-watch:"+watch.ID ||
		!strings.Contains(got.message, "PR #7 has merged.") || !strings.Contains(got.message, "Start the follow-up PR") {
		t.Fatalf("send = %+v", got)
	}
	if again, err := f.store.FirePRWatch(ctx, watch.ID, domain.PRWatchClosed, f.now); err != nil || again {
		t.Fatalf("second claim = %v, %v; want refused", again, err)
	}
	stored, _, err := f.store.GetPRWatch(ctx, watch.ID)
	if err != nil || stored.Outcome != domain.PRWatchMerged || stored.Delivery != domain.PRWatchDeliverySent || stored.DeliveredTo != f.watcher.ID || stored.DeliveryFallback {
		t.Fatalf("stored = %+v, %v", stored, err)
	}
}

func TestWatchDeliveryOwedAcrossRestartIsSentOnceWithTheSameKey(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	failing := &fakeNudger{err: errors.New("composer busy")}
	svc := f.service(failing)
	watch := f.watch(t, svc, prURL)
	f.writePR(t, false, true)
	svc.PRSettled(ctx, prURL, false)
	if pending := runDue(t, svc); pending != 1 {
		t.Fatalf("pending after a refused send = %d, want 1", pending)
	}

	working := &fakeNudger{}
	restarted := f.service(working)
	runDue(t, restarted)
	runDue(t, restarted)
	sends := working.all()
	if len(sends) != 1 || sends[0].key != "pr-watch:"+watch.ID || !strings.Contains(sends[0].message, "closed without merging") {
		t.Fatalf("sends after restart = %+v", sends)
	}
}

func TestWatchOutcomes(t *testing.T) {
	ctx := context.Background()
	t.Run("owner ends before the merge", func(t *testing.T) {
		f := newFixture(t, true)
		nudger := &fakeNudger{}
		svc := f.service(nudger)
		f.watch(t, svc, prURL)
		f.end(t, f.owner)
		runDue(t, svc)
		if sends := nudger.all(); len(sends) != 1 || sends[0].session != f.watcher.ID || !strings.Contains(sends[0].message, "no longer tracked") || !strings.Contains(sends[0].message, "Check it by hand") {
			t.Fatalf("sends = %+v", sends)
		}
	})
	t.Run("merge beats an ended owner", func(t *testing.T) {
		f := newFixture(t, true)
		nudger := &fakeNudger{}
		svc := f.service(nudger)
		f.watch(t, svc, prURL)
		f.writePR(t, true, false)
		f.end(t, f.owner)
		runDue(t, svc)
		if sends := nudger.all(); len(sends) != 1 || !strings.Contains(sends[0].message, "has merged") {
			t.Fatalf("sends = %+v", sends)
		}
	})
	t.Run("still open after 14 days", func(t *testing.T) {
		f := newFixture(t, true)
		nudger := &fakeNudger{}
		svc := f.service(nudger)
		f.watch(t, svc, prURL)
		f.now = f.now.Add(domain.PRWatchTTL - time.Minute)
		runDue(t, svc)
		if sends := nudger.all(); len(sends) != 0 {
			t.Fatalf("sends before expiry = %+v", sends)
		}
		f.now = f.now.Add(time.Minute)
		runDue(t, svc)
		if sends := nudger.all(); len(sends) != 1 || !strings.Contains(sends[0].message, "still open after 14 days") {
			t.Fatalf("sends = %+v", sends)
		}
	})
	t.Run("watcher ended goes to the orchestrator", func(t *testing.T) {
		f := newFixture(t, true)
		nudger := &fakeNudger{}
		svc := f.service(nudger)
		watch := f.watch(t, svc, prURL)
		f.end(t, f.watcher)
		f.writePR(t, true, false)
		svc.PRSettled(ctx, prURL, true)
		runDue(t, svc)
		sends := nudger.all()
		if len(sends) != 1 || sends[0].session == f.watcher.ID || !strings.Contains(sends[0].message, "which has ended") ||
			!strings.Contains(sends[0].message, "not the person") || !strings.Contains(sends[0].message, "Start the follow-up PR") {
			t.Fatalf("sends = %+v", sends)
		}
		stored, _, _ := f.store.GetPRWatch(ctx, watch.ID)
		if !stored.DeliveryFallback || stored.DeliveredTo != sends[0].session {
			t.Fatalf("stored = %+v", stored)
		}
	})
	t.Run("watcher ended and no orchestrator", func(t *testing.T) {
		f := newFixture(t, false)
		nudger := &fakeNudger{}
		svc := f.service(nudger)
		watch := f.watch(t, svc, prURL)
		f.end(t, f.watcher)
		f.writePR(t, true, false)
		svc.PRSettled(ctx, prURL, true)
		if pending := runDue(t, svc); pending != 0 || len(nudger.all()) != 0 {
			t.Fatalf("pending = %d, sends = %+v", pending, nudger.all())
		}
		stored, _, _ := f.store.GetPRWatch(ctx, watch.ID)
		if stored.Delivery != domain.PRWatchDeliveryNoSession {
			t.Fatalf("stored = %+v", stored)
		}
	})
}

type heldWatcher struct {
	*fixture
	nudger *fakeNudger
	held   bool
	err    error
	svc    *prwatch.Service
}

// newHeldWatcher has a fired watch whose watcher reads exited while an operation holds it.
func newHeldWatcher(t *testing.T) *heldWatcher {
	t.Helper()
	h := &heldWatcher{fixture: newFixture(t, true), nudger: &fakeNudger{}, held: true}
	h.restart()
	h.watch(t, h.svc, prURL)
	h.setActivity(t, domain.ActivityExited)
	h.writePR(t, true, false)
	h.svc.PRSettled(context.Background(), prURL, true)
	return h
}

func (h *heldWatcher) restart() {
	h.svc = prwatch.New(prwatch.Deps{
		Store: h.store, Nudger: h.nudger, Now: func() time.Time { return h.now }, HeldLimit: 10 * time.Minute,
		Held: func(context.Context, domain.SessionID) (bool, error) { return h.held, h.err },
	})
}

func (h *heldWatcher) pass(t *testing.T, after time.Duration, wantPending, wantSends int) {
	t.Helper()
	h.now = h.now.Add(after)
	if pending := runDue(t, h.svc); pending != wantPending || len(h.nudger.all()) != wantSends {
		t.Fatalf("pending = %d, sends = %+v; want %d pending and %d sends", pending, h.nudger.all(), wantPending, wantSends)
	}
}

func (h *heldWatcher) wantHandedOver(t *testing.T) {
	t.Helper()
	got := h.nudger.all()[0]
	if got.session == h.watcher.ID || !strings.HasSuffix(got.key, ":orchestrator") || !strings.Contains(got.message, "which has ended") {
		t.Fatalf("send = %+v, want it handed over", got)
	}
}

func TestWatchWithNobodyToTakeItIsKeptAndLoggedOnce(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, false)
	nudger := &fakeNudger{}
	var logs bytes.Buffer
	svc := prwatch.New(prwatch.Deps{Store: f.store, Nudger: nudger, Log: slog.New(slog.NewTextHandler(&logs, nil))})
	f.watch(t, svc, prURL)
	f.setActivity(t, domain.ActivityExited)
	f.writePR(t, true, false)
	svc.PRSettled(ctx, prURL, true)
	for range 3 {
		if pending := runDue(t, svc); pending != 1 || len(nudger.all()) != 0 {
			t.Fatalf("pending = %d, sends = %+v; want it kept", pending, nudger.all())
		}
	}
	if got := strings.Count(logs.String(), "kept until"); got != 1 {
		t.Fatalf("logged %d times, want once:\n%s", got, logs.String())
	}
	f.setActivity(t, domain.ActivityIdle)
	if pending := runDue(t, svc); pending != 0 || len(nudger.all()) != 1 || nudger.all()[0].session != f.watcher.ID {
		t.Fatalf("pending = %d, sends = %+v", pending, nudger.all())
	}
}

func TestWatchWaitsForAnOperationHoldingTheWatcher(t *testing.T) {
	t.Run("past the limit it goes to the orchestrator, and not again to a watcher that comes back", func(t *testing.T) {
		h := newHeldWatcher(t)
		h.pass(t, 0, 1, 0)
		h.pass(t, 10*time.Minute-time.Second, 1, 0)
		h.pass(t, time.Second, 0, 1)
		h.wantHandedOver(t)
		h.held = false
		h.setActivity(t, domain.ActivityIdle)
		h.pass(t, time.Minute, 0, 1)
		h.restart()
		h.pass(t, time.Minute, 0, 1)
	})
	t.Run("an exited watcher no operation holds is handed over at once", func(t *testing.T) {
		h := newHeldWatcher(t)
		h.held = false
		h.pass(t, 0, 0, 1)
		h.wantHandedOver(t)
	})
	t.Run("the wait ends with the operation", func(t *testing.T) {
		h := newHeldWatcher(t)
		h.pass(t, 0, 1, 0)
		h.held = false
		h.pass(t, time.Minute, 0, 1)
		h.wantHandedOver(t)
	})
	t.Run("a watcher terminated while it waits is handed over on the next pass", func(t *testing.T) {
		h := newHeldWatcher(t)
		h.pass(t, 0, 1, 0)
		h.end(t, h.watcher)
		h.pass(t, time.Minute, 0, 1)
		h.wantHandedOver(t)
	})
	t.Run("a daemon restart starts the limit again and it is sent once", func(t *testing.T) {
		h := newHeldWatcher(t)
		h.pass(t, 0, 1, 0)
		h.restart()
		h.pass(t, 11*time.Minute, 1, 0)
		h.held = false
		h.setActivity(t, domain.ActivityIdle)
		h.pass(t, time.Minute, 0, 1)
		h.restart()
		h.pass(t, time.Minute, 0, 1)
		if got := h.nudger.all()[0]; got.session != h.watcher.ID {
			t.Fatalf("send = %+v", got)
		}
	})
	t.Run("a watcher that came back starts the limit again", func(t *testing.T) {
		h := newHeldWatcher(t)
		h.pass(t, 0, 1, 0)
		h.setActivity(t, domain.ActivityIdle)
		h.nudger.err = errors.New("composer busy")
		h.pass(t, 9*time.Minute, 1, 0)
		h.setActivity(t, domain.ActivityExited)
		h.pass(t, 9*time.Minute, 1, 0)
	})
	t.Run("a failed operation check keeps it", func(t *testing.T) {
		h := newHeldWatcher(t)
		h.held, h.err = false, errors.New("read failed")
		h.pass(t, time.Hour, 1, 0)
	})
	t.Run("an operation that ends before the read is not an ended session", func(t *testing.T) {
		h := newHeldWatcher(t)
		h.svc = prwatch.New(prwatch.Deps{
			Store: h.store, Nudger: h.nudger,
			Held: func(context.Context, domain.SessionID) (bool, error) {
				h.setActivity(t, domain.ActivityIdle)
				return false, nil
			},
		})
		h.pass(t, 0, 0, 1)
		if got := h.nudger.all()[0]; got.session != h.watcher.ID {
			t.Fatalf("send = %+v", got)
		}
	})
}

func TestWatchRefusesUntrackedAndReportsSettledPRs(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	svc := f.service(&fakeNudger{})
	for _, ref := range []string{"https://github.com/acme/widgets/pull/99", "#99"} {
		if _, err := svc.Watch(ctx, f.watcher.ID, ref, "x"); !isCode(err, "PR_NOT_TRACKED") {
			t.Fatalf("watch %s = %v, want PR_NOT_TRACKED", ref, err)
		}
	}
	f.end(t, f.owner)
	if _, err := svc.Watch(ctx, f.watcher.ID, prURL, "x"); !isCode(err, "PR_NOT_TRACKED") || !strings.Contains(err.Error(), "has ended") {
		t.Fatalf("watch with ended owner = %v, want PR_NOT_TRACKED", err)
	}
	f.writePR(t, true, false)
	res, err := svc.Watch(ctx, f.watcher.ID, prURL+"/", "x")
	if err != nil || res.State != prwatch.PRMerged || res.Watch != nil {
		t.Fatalf("watch on merged = %+v, %v", res, err)
	}
	if watches, err := svc.List(ctx, f.watcher.ID, true); err != nil || len(watches) != 0 {
		t.Fatalf("watches = %+v, %v; want none stored", watches, err)
	}
}

func TestWatchReplaceListAndRemove(t *testing.T) {
	ctx := context.Background()
	f := newFixture(t, true)
	svc := f.service(&fakeNudger{})
	first := f.watch(t, svc, prURL)
	res, err := svc.Watch(ctx, f.watcher.ID, "7", "New text")
	if err != nil || !res.Replaced || res.Watch.ID != first.ID || res.Watch.Say != "New text" {
		t.Fatalf("second watch = %+v, %v; want the first replaced", res, err)
	}
	if err := svc.Remove(ctx, f.owner.ID, first.ID); !isCode(err, "PR_WATCH_NOT_FOUND") {
		t.Fatalf("remove by another session = %v", err)
	}
	if err := svc.Remove(ctx, f.watcher.ID, first.ID); err != nil {
		t.Fatal(err)
	}
	second := f.watch(t, svc, prURL)
	f.writePR(t, true, false)
	svc.PRSettled(ctx, prURL, true)
	if err := svc.Remove(ctx, f.watcher.ID, second.ID); !isCode(err, "PR_WATCH_FIRED") {
		t.Fatalf("remove fired = %v", err)
	}
	if pending, _ := svc.List(ctx, f.watcher.ID, false); len(pending) != 0 {
		t.Fatalf("pending = %+v", pending)
	}
	if all, _ := svc.List(ctx, f.watcher.ID, true); len(all) != 1 || all[0].Outcome != domain.PRWatchMerged {
		t.Fatalf("all = %+v", all)
	}
}

func isCode(err error, code string) bool {
	var apiErr *apierr.Error
	return errors.As(err, &apiErr) && apiErr.Code == code
}
