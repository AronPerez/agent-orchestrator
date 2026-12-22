package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestListSessionWaits(t *testing.T) {
	base := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	wait := func(id, on, note string) domain.ReportRecord {
		return domain.ReportRecord{ID: id, State: domain.ReportWaiting, Note: note, WaitingOnSessionID: domain.SessionID(on)}
	}
	state := func(id string, state domain.ReportState) domain.ReportRecord {
		return domain.ReportRecord{ID: id, State: state, Note: "next"}
	}
	for _, tt := range []struct {
		name    string
		reports []domain.ReportRecord
		want    domain.SessionWaitingOn
		at      time.Duration
	}{
		{name: "a wait", reports: []domain.ReportRecord{wait("rpt_1", "b", "needs the schema")},
			want: domain.SessionWaitingOn{SessionID: "b", ReportID: "rpt_1", Note: "needs the schema"}},
		{name: "a waiting report without a session", reports: []domain.ReportRecord{wait("rpt_1", "", "CI")}},
		{name: "replaced by a newer wait", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), wait("rpt_2", "c", "x")},
			want: domain.SessionWaitingOn{SessionID: "c", ReportID: "rpt_2", Note: "x"}, at: time.Minute},
		{name: "replaced by a new note", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), wait("rpt_2", "b", "y")},
			want: domain.SessionWaitingOn{SessionID: "b", ReportID: "rpt_2", Note: "y"}, at: time.Minute},
		{name: "the same wait reported again", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), wait("rpt_2", "b", "x")},
			want: domain.SessionWaitingOn{SessionID: "b", ReportID: "rpt_1", Note: "x"}},
		{name: "the same wait after another report", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), state("rpt_2", domain.ReportCheckpoint), wait("rpt_3", "b", "x")},
			want: domain.SessionWaitingOn{SessionID: "b", ReportID: "rpt_3", Note: "x"}, at: 2 * time.Minute},
		{name: "replaced by a wait without a session", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), wait("rpt_2", "", "x")}},
		{name: "ended by checkpoint", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), state("rpt_2", domain.ReportCheckpoint)}},
		{name: "ended by needs_input", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), state("rpt_2", domain.ReportNeedsInput)}},
		{name: "ended by stuck", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), state("rpt_2", domain.ReportStuck)}},
		{name: "ended by blocked", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), state("rpt_2", domain.ReportBlocked)}},
		{name: "ended by done", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), state("rpt_2", domain.ReportDone)}},
		{name: "ended by free text", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), {ID: "rpt_2", Message: "moving on"}}},
		{name: "kept after a silent report", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), state("rpt_2", domain.ReportSilent)},
			want: domain.SessionWaitingOn{SessionID: "b", ReportID: "rpt_1", Note: "x"}},
		{name: "kept after a contract report", reports: []domain.ReportRecord{wait("rpt_1", "b", "x"), {ID: "rpt_contract_1", Message: "past its timebox"}},
			want: domain.SessionWaitingOn{SessionID: "b", ReportID: "rpt_1", Note: "x"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newTestStore(t)
			ctx := context.Background()
			seedProject(t, s, "ao")
			worker, err := s.CreateSession(ctx, sampleRecord("ao"))
			if err != nil {
				t.Fatal(err)
			}
			for i, rec := range tt.reports {
				rec.SessionID, rec.ProjectID = worker.ID, "ao"
				rec.CreatedAt = base.Add(time.Duration(i) * time.Minute)
				createWaitReport(t, s, rec)
			}
			got, err := s.ListSessionWaits(ctx, []domain.SessionID{worker.ID, "missing"})
			if err != nil {
				t.Fatal(err)
			}
			if tt.want.ReportID == "" {
				if len(got) != 0 {
					t.Fatalf("waits = %+v, want none", got)
				}
				return
			}
			tt.want.Since = base.Add(tt.at)
			if len(got) != 1 || got[worker.ID] != tt.want {
				t.Fatalf("waits = %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestListSessionWaitsOrdersSameTimeReportsByID(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedProject(t, s, "ao")
	one, err := s.CreateSession(ctx, sampleRecord("ao"))
	if err != nil {
		t.Fatal(err)
	}
	two, err := s.CreateSession(ctx, sampleRecord("ao"))
	if err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	for _, rec := range []domain.ReportRecord{
		{ID: "rpt_2", SessionID: one.ID, State: domain.ReportWaiting, Note: "x", WaitingOnSessionID: "c"},
		{ID: "rpt_1", SessionID: one.ID, State: domain.ReportWaiting, Note: "x", WaitingOnSessionID: "b"},
		{ID: "rpt_4", SessionID: two.ID, State: domain.ReportCheckpoint, Note: "x"},
		{ID: "rpt_3", SessionID: two.ID, State: domain.ReportWaiting, Note: "x", WaitingOnSessionID: "b"},
	} {
		rec.ProjectID, rec.CreatedAt = "ao", at
		createWaitReport(t, s, rec)
	}
	got, err := s.ListSessionWaits(ctx, []domain.SessionID{one.ID, two.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[one.ID].ReportID != "rpt_2" || got[one.ID].SessionID != "c" {
		t.Fatalf("waits = %+v, want only %s on c from rpt_2", got, one.ID)
	}
}

func TestReportStoreKeepsTheAwaitedSession(t *testing.T) {
	s := newTestStore(t)
	ctx := context.Background()
	seedProject(t, s, "ao")
	worker, err := s.CreateSession(ctx, sampleRecord("ao"))
	if err != nil {
		t.Fatal(err)
	}
	rec := domain.ReportRecord{ID: "rpt_1", SessionID: worker.ID, ProjectID: "ao", State: domain.ReportWaiting, Note: "x", WaitingOnSessionID: "b", CreatedAt: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	createWaitReport(t, s, rec)
	got, ok, err := s.GetReport(ctx, "rpt_1")
	if err != nil || !ok || got.WaitingOnSessionID != "b" {
		t.Fatalf("report = %+v, %v, %v; want it waiting on b", got, ok, err)
	}
	rec.ID, rec.State = "rpt_2", domain.ReportCheckpoint
	rec.DeliveryState, rec.AvailableAt, rec.RepeatCount = domain.ReportPending, rec.CreatedAt, 1
	if _, err := s.CreateReport(ctx, rec); err == nil {
		t.Fatal("a checkpoint that waits on a session was stored")
	}
}

func createWaitReport(t *testing.T, s interface {
	CreateReport(context.Context, domain.ReportRecord) (domain.ReportRecord, error)
}, rec domain.ReportRecord) {
	t.Helper()
	rec.DeliveryState, rec.AvailableAt, rec.RepeatCount = domain.ReportPending, rec.CreatedAt, 1
	if rec.State == domain.ReportDone {
		rec.SettlementDeadline = rec.CreatedAt.Add(domain.ReportSettlementWindow)
	}
	if _, err := s.CreateReport(context.Background(), rec); err != nil {
		t.Fatalf("create %s: %v", rec.ID, err)
	}
}
