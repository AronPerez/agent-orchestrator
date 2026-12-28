package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/claudecode"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/opencodev2"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reportsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// deliveredChats records which chats a message reached.
type deliveredChats struct {
	sessionmanager.ChatLauncher
	got []domain.SessionID
}

func (c *deliveredChats) RelaySessionChatTurn(_ context.Context, id domain.SessionID, _, _ string, _ ports.MessageDeliveryOptions) (string, error) {
	c.got = append(c.got, id)
	return "turn", nil
}

func (*deliveredChats) HasLiveChatController(domain.SessionID) bool { return true }

// Whoever a session says it reports to is who a report filed at that moment reaches.
func TestASessionNamesWhoGetsItsReport(t *testing.T) {
	const newest, manager, nobody = "newest orchestrator", "manager", ""
	terminal := func(harness domain.AgentHarness, launch string) func(*domain.SessionRecord) {
		return func(rec *domain.SessionRecord) {
			rec.Mode, rec.Harness, rec.Metadata.RuntimeLaunchID = domain.SessionModeTUI, harness, launch
		}
	}
	closed := func(rec *domain.SessionRecord) { rec.IsTerminated = true }
	exited := func(rec *domain.SessionRecord) { rec.Activity.State = domain.ActivityExited }
	subagent := func(rec *domain.SessionRecord) { rec.Kind = domain.KindSubagent }
	for name, tc := range map[string]struct {
		manager        func(*domain.SessionRecord)
		worker         func(*domain.SessionRecord)
		noOrchestrator bool
		want           string
	}{
		"a manager in a chat":                           {want: manager},
		"a manager in another project":                  {manager: func(rec *domain.SessionRecord) { rec.ProjectID = "q" }, want: manager},
		"a terminal that cannot confirm":                {manager: terminal(domain.HarnessOpenCodeV2, "launch"), want: newest},
		"a terminal that is starting":                   {manager: terminal(domain.HarnessClaudeCode, ""), want: newest},
		"a manager that has exited":                     {manager: exited, want: newest},
		"a closed manager":                              {manager: closed, want: newest},
		"a manager that no longer exists":               {worker: func(rec *domain.SessionRecord) { rec.ParentSessionID = "p-99" }, want: newest},
		"an older orchestrator":                         {manager: func(rec *domain.SessionRecord) { rec.Kind = domain.KindOrchestrator }, want: newest},
		"nobody started it":                             {worker: func(rec *domain.SessionRecord) { rec.ParentSessionID = "" }, want: newest},
		"started from another computer":                 {worker: func(rec *domain.SessionRecord) { rec.ParentHostID = "h" }, want: newest},
		"a closed manager and no orchestrator":          {manager: closed, noOrchestrator: true, want: nobody},
		"a subagent":                                    {worker: subagent, want: manager},
		"a subagent of a session that no longer exists": {worker: func(rec *domain.SessionRecord) { subagent(rec); rec.ParentSessionID = "p-99" }, want: newest},
		"a subagent of a closed session":                {manager: closed, worker: subagent, want: nobody},
		"a subagent of a session that exited":           {manager: exited, worker: subagent, want: nobody},
		"a subagent of a terminal that cannot confirm":  {manager: terminal(domain.HarnessOpenCodeV2, "launch"), worker: subagent, want: nobody},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			store, _ := managerChangeStore(t)
			now := time.Now().UTC()
			if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "q", Path: t.TempDir(), RegisteredAt: now}); err != nil {
				t.Fatal(err)
			}
			names := map[domain.SessionID]string{}
			create := func(name string, age time.Duration, edits ...func(*domain.SessionRecord)) domain.SessionID {
				rec := domain.SessionRecord{
					ProjectID: "p", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat, DisplayName: name,
					Activity: domain.Activity{State: domain.ActivityIdle, LastActivityAt: now}, CreatedAt: now.Add(-age), UpdatedAt: now,
				}
				for _, edit := range edits {
					if edit != nil {
						edit(&rec)
					}
				}
				created, err := store.CreateSession(ctx, rec)
				if err != nil {
					t.Fatal(err)
				}
				names[created.ID] = name
				return created.ID
			}
			orchestrator := func(rec *domain.SessionRecord) {
				rec.Kind, rec.IsTerminated = domain.KindOrchestrator, tc.noOrchestrator
			}
			create(newest, time.Hour, orchestrator)
			starter := create(manager, 2*time.Hour, tc.manager)
			worker := create("worker", 0, func(rec *domain.SessionRecord) { rec.ParentSessionID = starter }, tc.worker)

			chats := &deliveredChats{}
			sessions := sessionmanager.New(sessionmanager.Deps{Store: store, Chat: chats, Logger: slog.New(slog.DiscardHandler), Agents: cachedBinaryAgents{
				domain.HarnessClaudeCode: claudecode.New(), domain.HarnessOpenCodeV2: opencodev2.New(),
			}})
			service := sessionsvc.NewWithDeps(sessionsvc.Deps{Manager: sessions, Store: store})
			rec, _, err := store.GetSession(ctx, worker)
			if err != nil {
				t.Fatal(err)
			}
			kind, open := rec.Kind, true
			for view, filter := range map[string]sessionsvc.ListFilter{
				"the project's list": {ProjectID: "p", Kind: kind}, "the open sessions": {Active: &open, Kind: kind}, "all sessions": {Kind: kind},
			} {
				listed, err := service.List(ctx, filter)
				if err != nil {
					t.Fatal(err)
				}
				found := false
				for _, session := range listed {
					if session.ID == worker {
						found = true
						wantReportsTo(t, view, session, names, tc.want)
					}
				}
				if !found {
					t.Errorf("%s: the worker is missing", view)
				}
			}
			single, err := service.Get(ctx, worker)
			if err != nil {
				t.Fatal(err)
			}
			wantReportsTo(t, "the session", single, names, tc.want)

			reports := reportsvc.New(reportsvc.Deps{Store: store})
			if kind == domain.KindSubagent {
				err = reports.FileForSubagent(ctx, rec, reportsvc.SubagentReport{ID: "ask", State: domain.ReportNeedsInput, Note: "Which one?"})
			} else {
				_, err = reports.Create(ctx, reportsvc.CreateInput{SessionID: worker, State: domain.ReportNeedsInput, Note: "Which one?"})
			}
			if err != nil {
				t.Fatal(err)
			}
			coordinator := reportsvc.NewCoordinator(reportsvc.CoordinatorDeps{Store: store, Delivery: reportSemanticDelivery{sessions: sessions, store: store}})
			if _, err := coordinator.RunDue(ctx); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, id := range chats.got {
				got = append(got, names[id])
			}
			if tc.want == nobody && len(got) != 0 || tc.want != nobody && (len(got) != 1 || got[0] != tc.want) {
				t.Errorf("the report reached %q, want %q", got, tc.want)
			}
		})
	}
}

func wantReportsTo(t *testing.T, view string, session domain.Session, names map[domain.SessionID]string, want string) {
	t.Helper()
	switch to := session.ReportsTo; {
	case to == nil:
		t.Errorf("%s does not say who gets the reports", view)
	case names[to.SessionID] != want || (want == "") != (to.SessionID == ""):
		t.Errorf("%s names %q (%s), want %q", view, names[to.SessionID], to.SessionID, want)
	}
}
