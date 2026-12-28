package store_test

import (
	"context"
	"strings"
	"sync"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func managed(t *testing.T, s *sqlite.Store, project string, edit func(*domain.SessionRecord)) domain.SessionID {
	t.Helper()
	rec := sampleRecord(project)
	if edit != nil {
		edit(&rec)
	}
	created, err := s.CreateSession(context.Background(), rec)
	if err != nil {
		t.Fatal(err)
	}
	return created.ID
}

func startedBy(parent domain.SessionID) func(*domain.SessionRecord) {
	return func(rec *domain.SessionRecord) { rec.ParentSessionID = parent }
}

func change(t *testing.T, s *sqlite.Store, worker, manager domain.SessionID) domain.ManagerChanged {
	t.Helper()
	changed, err := s.ChangeSessionManager(context.Background(), domain.ManagerChange{Worker: worker, Manager: manager, At: testNow, NoticeID: string("change-" + worker + "-" + manager)})
	if err != nil {
		t.Fatalf("change %s to %q: %v", worker, manager, err)
	}
	return changed
}

func TestAManagerChangeIsStoredOnceAndSaysWhatWasThere(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	starter, other := managed(t, s, "p", nil), managed(t, s, "p", nil)
	worker := managed(t, s, "p", startedBy(starter))
	updates := func() int {
		t.Helper()
		events, err := s.EventsAfter(ctx, 0, 1000)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, event := range events {
			if event.SessionID == string(worker) && event.Type == "session_updated" {
				n++
			}
		}
		return n
	}
	for i, step := range []struct {
		to, stored, previous domain.SessionID
		told                 domain.SessionID // the last change that sent notices
		updates, notices     int
	}{
		{to: other, stored: other, told: other, updates: 1, notices: 2},
		{to: other, stored: other, previous: other, told: other, updates: 1, notices: 2},
		{to: "", previous: other, updates: 2, notices: 2},
		{to: "", updates: 2, notices: 2},
		{to: starter, stored: starter, updates: 3, notices: 2}, // The same manager by name: nobody is told.
	} {
		if got := change(t, s, worker, step.to); got.Manager != step.stored || got.Previous != step.previous {
			t.Errorf("step %d: changed = %+v", i, got)
		}
		rec, _, err := s.GetSession(ctx, worker)
		if err != nil || rec.ManagerSessionID != step.stored || rec.ParentSessionID != starter {
			t.Errorf("step %d: stored manager %q, starter %q, %v", i, rec.ManagerSessionID, rec.ParentSessionID, err)
		}
		if got := updates(); got != step.updates {
			t.Errorf("step %d: %d change notifications, want %d", i, got, step.updates)
		}
		notices, err := s.ListManagerChangeNotices(ctx)
		if err != nil || len(notices) != step.notices {
			t.Errorf("step %d: notices = %+v, %v", i, notices, err)
		}
		for _, notice := range notices {
			if want := string("change-" + worker + "-" + step.told + ":"); !strings.HasPrefix(notice.ID, want) {
				t.Errorf("step %d: notice %s, want one of %s", i, notice.ID, want)
			}
		}
	}
	list, err := s.ListSessions(ctx, "p")
	if err != nil {
		t.Fatal(err)
	}
	for _, rec := range list {
		if want := map[bool]domain.SessionID{true: starter}[rec.ID == worker]; rec.ManagerSessionID != want {
			t.Errorf("listed %s with manager %q, want %q", rec.ID, rec.ManagerSessionID, want)
		}
	}
}

func TestManagerChangeRefusals(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	seedProject(t, s, "q")
	closed := func(rec *domain.SessionRecord) { rec.IsTerminated = true }
	hidden := func(rec *domain.SessionRecord) { rec.RequestedOutput = domain.RequestedOutputRoutine }
	manager := managed(t, s, "p", nil)
	worker := managed(t, s, "p", startedBy(manager))
	away := managed(t, s, "p", closed)
	if err := s.RecordPendingTransfer(ctx, away, domain.SessionMovedTo{TransferID: "tr-first00", HostID: "b", Label: "B"}, testNow); err != nil {
		t.Fatal(err)
	}
	subagent := managed(t, s, "p", func(rec *domain.SessionRecord) { rec.Kind, rec.ParentSessionID = domain.KindSubagent, manager })
	orchestrator := managed(t, s, "p", func(rec *domain.SessionRecord) { rec.Kind = domain.KindOrchestrator })
	for name, tc := range map[string]struct {
		worker, manager domain.SessionID
		want            domain.ManagerRefusal
	}{
		"unknown session":           {"p-99", manager, domain.ManagerRefusedUnknownSession},
		"an orchestrator":           {orchestrator, manager, domain.ManagerRefusedNotWorker},
		"a subagent":                {subagent, manager, domain.ManagerRefusedNotWorker},
		"a routine's worker":        {managed(t, s, "p", hidden), manager, domain.ManagerRefusedNotWorker},
		"a closed worker":           {managed(t, s, "p", closed), manager, domain.ManagerRefusedWorkerClosed},
		"an unknown manager":        {worker, "p-99", domain.ManagerRefusedUnknown},
		"a closed manager":          {worker, managed(t, s, "p", closed), domain.ManagerRefusedClosed},
		"a manager moved away":      {worker, away, domain.ManagerRefusedMoved},
		"a routine's manager":       {worker, managed(t, s, "p", hidden), domain.ManagerRefusedHidden},
		"a subagent as manager":     {worker, subagent, domain.ManagerRefusedHidden},
		"a manager in another":      {worker, managed(t, s, "q", nil), domain.ManagerRefusedOtherProject},
		"itself":                    {worker, worker, domain.ManagerRefusedSelf},
		"its own worker":            {manager, worker, domain.ManagerRefusedLoop},
		"its own worker's worker":   {manager, managed(t, s, "p", startedBy(worker)), domain.ManagerRefusedLoop},
		"a closed worker, unchosen": {managed(t, s, "p", closed), "", domain.ManagerRefusedWorkerClosed},
	} {
		_, err := s.ChangeSessionManager(ctx, domain.ManagerChange{Worker: tc.worker, Manager: tc.manager, At: testNow, NoticeID: "n"})
		var refused *domain.ManagerChangeRefusedError
		if !errors.As(err, &refused) || refused.Reason != tc.want {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestGoingBackToTheStarterNeverMakesALoop(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	a, x := managed(t, s, "p", nil), managed(t, s, "p", nil)
	b := managed(t, s, "p", startedBy(a))
	change(t, s, b, x)
	change(t, s, a, b)
	_, err := s.ChangeSessionManager(context.Background(), domain.ManagerChange{Worker: b, At: testNow, NoticeID: "n"})
	var refused *domain.ManagerChangeRefusedError
	if !errors.As(err, &refused) || refused.Reason != domain.ManagerRefusedLoop {
		t.Fatalf("err = %v, want a loop", err)
	}
}

func TestTwoChangesAtOnceNeverMakeALoop(t *testing.T) {
	s := newTestStore(t)
	seedProject(t, s, "p")
	a, b := managed(t, s, "p", nil), managed(t, s, "p", nil)
	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i, pair := range [][2]domain.SessionID{{a, b}, {b, a}} {
		wg.Go(func() {
			_, errs[i] = s.ChangeSessionManager(context.Background(), domain.ManagerChange{Worker: pair[0], Manager: pair[1], At: testNow, NoticeID: "n"})
		})
	}
	wg.Wait()
	if (errs[0] == nil) == (errs[1] == nil) {
		t.Fatalf("errors = %v, want exactly one refusal", errs)
	}
}

func fileReport(t *testing.T, s *sqlite.Store, worker, target domain.SessionID, id string, edit func(*domain.ReportRecord)) {
	t.Helper()
	rec := domain.ReportRecord{
		ID: id, SessionID: worker, ProjectID: "p", TargetSessionID: target, State: domain.ReportCheckpoint, Note: id,
		CreatedAt: testNow, AvailableAt: testNow.Add(domain.ReportBatchFallback), DeliveryState: domain.ReportPending, RepeatCount: 1,
	}
	if edit != nil {
		edit(&rec)
	}
	if _, err := s.CreateReport(context.Background(), rec); err != nil {
		t.Fatal(err)
	}
}

func lane(target domain.SessionID) domain.ReportLane {
	return domain.ReportLane{ProjectID: "p", Target: target}
}

func claimed(t *testing.T, s *sqlite.Store, target domain.SessionID, token string) []domain.ReportRecord {
	t.Helper()
	batch, err := s.ClaimPendingReportBatch(context.Background(), lane(target), token, testNow)
	if err != nil {
		t.Fatal(err)
	}
	return batch
}

// Whatever kept a report from its old recipient is nothing to the new one.
func TestWaitingAndHeldReportsMoveAsIfTheyJustArrived(t *testing.T) {
	ctx := context.Background()
	type hold func(*testing.T, *sqlite.Store)
	filtered := func(reason string) hold {
		return func(t *testing.T, s *sqlite.Store) {
			if _, err := s.SetReportFilterDecision(ctx, "r", domain.ReportFilterRideAlong, reason, domain.ReportHeldUntil); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, park := range map[string]hold{
		"waiting":                 func(*testing.T, *sqlite.Store) {},
		"started by the user":     filtered(domain.ReportReasonUserStarted),
		"after a Stop":            filtered(domain.ReportHeldStopped),
		"behind a paused project": filtered(domain.ReportHeldPaused),
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			seedProject(t, s, "p")
			manager, worker := managed(t, s, "p", nil), managed(t, s, "p", nil)
			fileReport(t, s, worker, "", "r", nil)
			park(t, s)
			s.OnReportsMoved(func() {})
			check := func(want domain.SessionID) {
				t.Helper()
				if _, err := s.ClaimPendingReportBatch(ctx, lane(want), "early", testNow); !errors.Is(err, domain.ErrMovedReportsUnrouted) {
					t.Fatalf("claim before the report was routed: %v", err)
				}
				if moved, err := s.TakeMovedReports(ctx); err != nil || len(moved) != 1 || moved[0].TargetSessionID != want {
					t.Fatalf("moved = %+v, %v", moved, err)
				}
				rec, _, err := s.GetReport(ctx, "r")
				if err != nil || rec.TargetSessionID != want || rec.FilterDecision != "" || rec.FilterReason != "" ||
					rec.DeliveryBatchID != "" || !rec.AvailableAt.Equal(testNow.Add(domain.ReportBatchFallback)) || !rec.MovedAt.Equal(testNow) {
					t.Fatalf("report = %+v, %v", rec, err)
				}
			}
			change(t, s, worker, manager)
			check(manager)
			park(t, s)
			change(t, s, worker, "")
			check("")
		})
	}
}

func TestAReportInDeliveryFollowsTheManagerOnlyWhenNothingWasHandedOver(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		end   func(*sqlite.Store) error
		moves bool
		state domain.ReportDeliveryState
	}{
		"delivered": {state: domain.ReportAcknowledged, end: func(s *sqlite.Store) error {
			_, err := s.AcknowledgeReportBatch(ctx, "p", "t", testNow, "")
			return err
		}},
		"released": {moves: true, state: domain.ReportPending, end: func(s *sqlite.Store) error {
			_, err := s.ReleaseReportBatch(ctx, "p", "t", testNow, "no")
			return err
		}},
		"put off": {moves: true, state: domain.ReportPending, end: func(s *sqlite.Store) error {
			_, err := s.DeferReportBatch(ctx, "p", "t", testNow, "busy")
			return err
		}},
		"behind held messages": {moves: true, state: domain.ReportPending, end: func(s *sqlite.Store) error {
			_, err := s.HoldReportBatch(ctx, "p", "t", testNow, "held")
			return err
		}},
		"out of tries": {moves: true, state: domain.ReportPending, end: func(s *sqlite.Store) error {
			n, err := s.FailReportBatch(ctx, "p", "t", testNow, "expired")
			if n != 0 {
				t.Errorf("%d reports failed", n)
			}
			return err
		}},
		"unconfirmed": {state: domain.ReportPending, end: func(s *sqlite.Store) error {
			if err := s.KeepReportBatchWithRecipient(ctx, "p", "t"); err != nil {
				return err
			}
			_, err := s.RetryUnacknowledgedReportBatch(ctx, "p", "t", testNow, 5, "not observed")
			return err
		}},
		"cut off by a restart": {state: domain.ReportPending, end: func(s *sqlite.Store) error {
			_, err := s.RequeueClaimedReports(ctx)
			return err
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTestStore(t)
			seedProject(t, s, "p")
			before, after := managed(t, s, "p", nil), managed(t, s, "p", nil)
			worker := managed(t, s, "p", startedBy(before))
			fileReport(t, s, worker, before, "r", nil)
			if got := claimed(t, s, before, "t"); len(got) != 1 {
				t.Fatalf("claimed = %+v", got)
			}
			change(t, s, worker, after)
			if rec, _, _ := s.GetReport(ctx, "r"); rec.TargetSessionID != before {
				t.Fatalf("the report left while it was delivered: %+v", rec)
			}
			if err := tc.end(s); err != nil {
				t.Fatal(err)
			}
			want := before
			if tc.moves {
				want = after
			}
			if rec, _, _ := s.GetReport(ctx, "r"); rec.TargetSessionID != want || rec.DeliveryState != tc.state {
				t.Fatalf("report = %+v, want %s for %s", rec, tc.state, want)
			}
			if tc.state != domain.ReportPending {
				return
			}
			// A later change does not take it from a manager who may have it.
			other := managed(t, s, "p", nil)
			change(t, s, worker, other)
			if tc.moves {
				want = other
			}
			if got := claimed(t, s, want, "t2"); len(got) != 1 {
				t.Fatalf("claimed for %s = %+v", want, got)
			}
			if tc.moves {
				return
			}
			if _, err := s.DeferReportBatch(ctx, "p", "t2", testNow, "busy"); err != nil {
				t.Fatal(err)
			}
			change(t, s, worker, after)
			if rec, _, _ := s.GetReport(ctx, "r"); rec.TargetSessionID != before {
				t.Fatalf("after another try: %+v", rec)
			}
		})
	}
}

// The chat keeps a message that was cancelled, so the report needs a new key to be sent there again.
func TestAReportThatComesBackToAManagerIsNotTakenForItsOldMessage(t *testing.T) {
	ctx := context.Background()
	s, manager, conversation := seededChatConversation(t)
	rec := sampleRecord("branches")
	rec.ParentSessionID = manager.ID
	worker, err := s.CreateSession(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	other := managed(t, s, "branches", nil)
	fileReport(t, s, worker.ID, manager.ID, "r", func(r *domain.ReportRecord) { r.ProjectID = "branches" })
	claim := func(target domain.SessionID, token string) domain.ReportRecord {
		t.Helper()
		batch, err := s.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: "branches", Target: target}, token, testNow)
		if err != nil || len(batch) != 1 {
			t.Fatalf("claim for %s = %+v, %v", target, batch, err)
		}
		return batch[0]
	}
	first := claim(manager.ID, "t")
	appendBranchPrompt(t, s, manager, conversation, "generation-root", "a", "the report")
	if _, err := s.AcknowledgeReportBatch(ctx, "branches", "t", testNow, "turn-a"); err != nil {
		t.Fatal(err)
	}
	change(t, s, worker.ID, other)
	if err := s.CancelQueuedTurns(ctx, conversation.ID, testNow, testNow, "", domain.QueueStoppedByPerson); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetReport(ctx, "r"); got.TargetSessionID != other || got.DeliveryState != domain.ReportPending || got.FilterReason != "" {
		t.Fatalf("after the message was cancelled: %+v", got)
	}
	change(t, s, worker.ID, "")
	if again := claim(manager.ID, "t2"); again.DeliveryBatchID == first.DeliveryBatchID {
		t.Fatalf("both messages have the key %q", again.DeliveryBatchID)
	}
}

func TestWhatOnlyTheOrchestratorAskedForStaysWithIt(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	manager, worker := managed(t, s, "p", nil), managed(t, s, "p", nil)
	watch := domain.OrchestratorFollowUp{
		ID: "watch", ProjectID: "p", Kind: domain.FollowUpEventWatch, TargetSessionID: worker, MatchState: string(domain.ReportDone),
		Instruction: "tell me", Status: domain.FollowUpOpen, CreatedAt: testNow,
	}.WithDefaults()
	if _, err := s.CreateOrchestratorFollowUp(ctx, watch); err != nil {
		t.Fatal(err)
	}
	fileReport(t, s, worker, "", "silent", func(r *domain.ReportRecord) { r.State, r.Message = domain.ReportSilent, "" })
	fileReport(t, s, worker, "", "answer", func(r *domain.ReportRecord) {
		r.State, r.FollowUpID, r.SettlementDeadline = domain.ReportDone, "x", testNow
	})
	fileReport(t, s, worker, "", "own", nil)
	change(t, s, worker, manager)
	for id, want := range map[string]domain.SessionID{"silent": "", "answer": "", "own": manager} {
		if rec, _, err := s.GetReport(ctx, id); err != nil || rec.TargetSessionID != want {
			t.Errorf("%s goes to %q, want %q (%v)", id, rec.TargetSessionID, want, err)
		}
	}
	if got, _, err := s.GetOrchestratorFollowUp(ctx, "watch"); err != nil || !got.DueAt.Equal(testNow.Add(domain.DefaultWatchTimeout)) {
		t.Errorf("the watch is due at %v, %v", got.DueAt, err)
	}
}

func TestAReportFiledDuringAChangeGoesToTheNewManager(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	before, after := managed(t, s, "p", nil), managed(t, s, "p", nil)
	worker := managed(t, s, "p", startedBy(before))
	change(t, s, worker, after)
	seen := domain.SessionID("")
	for _, once := range []bool{false, true} {
		rec := domain.ReportRecord{
			FiledUnder: &seen, ID: map[bool]string{false: "r", true: "once"}[once], SessionID: worker, ProjectID: "p", TargetSessionID: before,
			State: domain.ReportStuck, Note: "stuck", CreatedAt: testNow, AvailableAt: testNow, DeliveryState: domain.ReportPending, RepeatCount: 1,
		}
		var created domain.ReportRecord
		var err error
		if once {
			created, _, err = s.CreateReportWithContractOutcomeOnce(ctx, rec, domain.SessionContractOutcomeNone)
		} else {
			created, err = s.CreateReport(ctx, rec)
		}
		if err != nil || created.TargetSessionID != after {
			t.Errorf("once %v: report goes to %q, %v; want %q", once, created.TargetSessionID, err, after)
		}
	}
}

// The report did not move when the write that closed its message is taken back.
func TestOnlyACommittedMoveIsAnnounced(t *testing.T) {
	ctx := context.Background()
	s, manager, conversation := seededChatConversation(t)
	rec := sampleRecord("branches")
	rec.ParentSessionID = manager.ID
	worker, err := s.CreateSession(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	other := managed(t, s, "branches", nil)
	fileReport(t, s, worker.ID, manager.ID, "r", func(r *domain.ReportRecord) { r.ProjectID = "branches" })
	if batch, err := s.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: "branches", Target: manager.ID}, "t", testNow); err != nil || len(batch) != 1 {
		t.Fatalf("claim = %+v, %v", batch, err)
	}
	appendBranchPrompt(t, s, manager, conversation, "generation-root", "a", "the report")
	if _, err := s.AcknowledgeReportBatch(ctx, "branches", "t", testNow, "turn-a"); err != nil {
		t.Fatal(err)
	}
	change(t, s, worker.ID, other)
	announced := 0
	s.OnReportsMoved(func() { announced++ })
	settle := func(eventID string, after error) error {
		_, err := s.ProjectProviderEvent(ctx, conversation.ID, manager.ID, "generation-root", eventID, "session.ended", `{}`, testNow, func(txCtx context.Context) error {
			if err := s.SettleOrphanedTurns(txCtx, manager.ID, "", testNow); err != nil {
				return err
			}
			return after
		})
		return err
	}
	undone := errors.New("undone")
	if err := settle("one", undone); !errors.Is(err, undone) {
		t.Fatalf("settle = %v", err)
	}
	if got, _, _ := s.GetReport(ctx, "r"); got.TargetSessionID != manager.ID || announced != 0 {
		t.Fatalf("after the undone write: announced %d times, report %+v", announced, got)
	}
	if err := settle("two", nil); err != nil {
		t.Fatal(err)
	}
	if got, _, _ := s.GetReport(ctx, "r"); got.TargetSessionID != other || announced != 1 {
		t.Fatalf("after the write: announced %d times, report %+v", announced, got)
	}
}

func TestAWorkerStartsUnderTheManagerItNames(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t)
	seedProject(t, s, "p")
	seedProject(t, s, "q")
	end := func(rec *domain.SessionRecord) { rec.IsTerminated = true }
	starter, manager := managed(t, s, "p", nil), managed(t, s, "p", nil)
	orchestrator := managed(t, s, "p", func(rec *domain.SessionRecord) { rec.Kind = domain.KindOrchestrator })
	subagent := managed(t, s, "p", func(rec *domain.SessionRecord) { rec.Kind, rec.ParentSessionID = domain.KindSubagent, starter })
	routine := managed(t, s, "p", func(rec *domain.SessionRecord) { rec.RequestedOutput = domain.RequestedOutputRoutine })
	closed, elsewhere := managed(t, s, "p", end), managed(t, s, "q", nil)

	asWorker := func(*domain.SessionRecord) {}
	for name, tc := range map[string]struct {
		manager domain.SessionID
		edit    func(*domain.SessionRecord)
		reason  domain.ManagerRefusal // empty when the start is allowed
	}{
		"a worker":            {manager, asWorker, ""},
		"the orchestrator":    {orchestrator, asWorker, ""},
		"an unknown session":  {"p-99", asWorker, domain.ManagerRefusedUnknown},
		"a closed one":        {closed, asWorker, domain.ManagerRefusedClosed},
		"another project's":   {elsewhere, asWorker, domain.ManagerRefusedOtherProject},
		"a subagent":          {subagent, asWorker, domain.ManagerRefusedHidden},
		"a routine":           {routine, asWorker, domain.ManagerRefusedHidden},
		"for an orchestrator": {manager, func(rec *domain.SessionRecord) { rec.Kind = domain.KindOrchestrator }, domain.ManagerRefusedNotWorker},
		"for a subagent":      {manager, func(rec *domain.SessionRecord) { rec.Kind = domain.KindSubagent }, domain.ManagerRefusedNotWorker},
		"for a routine":       {manager, func(rec *domain.SessionRecord) { rec.RequestedOutput = domain.RequestedOutputRoutine }, domain.ManagerRefusedNotWorker},
	} {
		// Every write that makes a worker checks the manager itself.
		for path, start := range map[string]func(domain.SessionRecord) (domain.SessionID, error){
			"plain": func(rec domain.SessionRecord) (domain.SessionID, error) {
				rec, err := s.CreateSession(ctx, rec)
				return rec.ID, err
			},
			"retryable": func(rec domain.SessionRecord) (domain.SessionID, error) {
				rec.ClientRequestID, rec.ClientRequestHash = name, "v1:"+name
				rec, _, err := s.CreateClientRequestSession(ctx, rec)
				return rec.ID, err
			},
			"prepared": func(rec domain.SessionRecord) (domain.SessionID, error) {
				prep := managed(t, s, "p", func(rec *domain.SessionRecord) { rec.IsTaskPreparation = true })
				_, err := s.PromoteTaskPreparation(ctx, prep, rec)
				if err == nil {
					return prep, nil
				}
				if left, _, readErr := s.GetSession(ctx, prep); readErr != nil || !left.IsTaskPreparation {
					t.Errorf("%s: a refused start left %+v, %v", name, left, readErr)
				}
				_, deleteErr := s.DeleteTaskPreparation(ctx, prep)
				return "", errors.Join(err, deleteErr)
			},
		} {
			before, err := s.ListSessions(ctx, "p")
			if err != nil {
				t.Fatal(err)
			}
			rec := sampleRecord("p")
			rec.ParentSessionID, rec.ManagerSessionID = starter, tc.manager
			tc.edit(&rec)
			id, err := start(rec)
			if tc.reason == "" {
				got, _, readErr := s.GetSession(ctx, id)
				if err != nil || readErr != nil || got.ManagerSessionID != tc.manager || got.ParentSessionID != starter {
					t.Errorf("%s, %s: started %+v, %v, %v", name, path, got, err, readErr)
				}
				continue
			}
			var refused *domain.ManagerChangeRefusedError
			if !errors.As(err, &refused) || refused.Reason != tc.reason {
				t.Errorf("%s, %s: err = %v, want %q", name, path, err, tc.reason)
			}
			if after, err := s.ListSessions(ctx, "p"); err != nil || len(after) != len(before) {
				t.Errorf("%s, %s: %d sessions after a refused start, want %d, %v", name, path, len(after), len(before), err)
			}
		}
	}
	if notices, err := s.ListManagerChangeNotices(ctx); err != nil || len(notices) != 0 {
		t.Errorf("a start is no change, but stored %+v, %v", notices, err)
	}
}
