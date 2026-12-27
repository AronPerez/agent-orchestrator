package store_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func TestSessionParentSurvivesRestartAndUpdates(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	s, err := sqlite.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	seedProject(t, s, "fleet")
	parent, err := s.CreateSession(ctx, sampleRecord("fleet"))
	if err != nil {
		t.Fatal(err)
	}
	child := sampleRecord("fleet")
	child.ParentSessionID = parent.ID
	child.ParentHostID = "h_source"
	child, err = s.CreateSession(ctx, child)
	if err != nil {
		t.Fatal(err)
	}
	child.ParentSessionID = "attempted-reparent"
	child.ParentHostID = "h_attempted"
	if err := s.UpdateSession(ctx, child); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RenameSession(ctx, child.ID, "Renamed worker", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = sqlite.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, ok, err := s.GetSession(ctx, child.ID)
	if err != nil || !ok || got.ParentSessionID != parent.ID || got.ParentHostID != "h_source" {
		t.Fatalf("child=%+v ok=%v err=%v", got, ok, err)
	}
	rows, err := s.ListSessions(ctx, "fleet")
	if err != nil || len(rows) != 2 || rows[1].ParentSessionID != parent.ID || rows[1].ParentHostID != "h_source" || rows[0].ParentSessionID != "" || rows[0].ParentHostID != "" {
		t.Fatalf("rows=%+v err=%v", rows, err)
	}
}

func TestFolderMembershipKeepsRemoteParentsHostQualified(t *testing.T) {
	ctx := t.Context()
	s := newTestStore(t)
	seedProject(t, s, "parent")
	seedProject(t, s, "worker")
	rec := sampleRecord("parent")
	rec.Kind = domain.KindOrchestrator
	parent, err := s.CreateSession(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, host, listed, refused string
	}{
		{"local", "", "parent", "worker"},
		{"remote", "other-computer", "worker", "parent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := sampleRecord("worker")
			rec.ParentSessionID, rec.ParentHostID = parent.ID, tc.host
			worker, err := s.CreateSession(ctx, rec)
			if err != nil {
				t.Fatal(err)
			}
			for _, project := range []string{tc.refused, tc.listed} {
				folder := domain.SessionFolder{ID: "fld-" + tc.name + "-" + project, ProjectID: domain.ProjectID(project), Name: tc.name, CreatedAt: time.Now(), SessionIDs: []domain.SessionID{worker.ID}}
				id, created, refused, err := s.CreateSessionFolder(ctx, folder)
				if err != nil {
					t.Fatal(err)
				}
				if project == tc.refused {
					if id != "" || created || refused != worker.ID {
						t.Fatalf("file in wrong project %s: id=%q created=%v refused=%q", project, id, created, refused)
					}
				} else if id != folder.ID || !created || refused != "" {
					t.Fatalf("file in listed project %s: id=%q created=%v refused=%q", project, id, created, refused)
				}
			}
		})
	}
}

func TestSessionCoordinationBoundedAndAttributed(t *testing.T) {
	s, receiver, conversation := conversationFixture(t)
	ctx := context.Background()
	rec, _, err := s.GetSession(ctx, receiver)
	if err != nil {
		t.Fatal(err)
	}
	sender, err := s.CreateSession(ctx, sampleRecord(string(rec.ProjectID)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 55; i++ {
		id := fmt.Sprintf("msg-%02d", i)
		_, err := s.AppendUserMessage(ctx, conversation, receiver, "gen-1", domain.ConversationMessage{ID: id, Origin: domain.MessageOriginAutomation, SenderSessionID: string(sender.ID), Text: strings.Repeat("界", 260)}, "turn-"+id, histClock.Add(time.Duration(i)*time.Minute))
		if err != nil {
			t.Fatal(err)
		}
	}
	_, err = s.AppendUserMessage(ctx, conversation, receiver, "gen-1", domain.ConversationMessage{ID: "human", Origin: domain.MessageOriginHuman, Text: "[from fake] not attribution"}, "turn-human", histClock.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.CreateReport(ctx, domain.ReportRecord{ID: "report", SessionID: sender.ID, ProjectID: sender.ProjectID, State: domain.ReportState("checkpoint"), Note: "Verified focused tests", CreatedAt: histClock.Add(2 * time.Hour), AvailableAt: histClock.Add(2 * time.Hour), DeliveryState: domain.ReportPending, RepeatCount: 1})
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []domain.SessionID{sender.ID, receiver} {
		events, err := s.ListSessionCoordination(ctx, id)
		if err != nil || len(events) != 51 {
			t.Fatalf("events=%d err=%v", len(events), err)
		}
		if id == sender.ID && (events[0].Kind != "report" || events[0].TargetSessionID != "" || events[0].State != "pending") {
			t.Fatalf("report=%+v", events[0])
		}
		for _, event := range events {
			if event.Kind == "message" && (event.SourceSessionID != string(sender.ID) || event.TargetSessionID != string(receiver) || len([]rune(event.Summary)) != 240 || event.State != "recorded") {
				t.Fatalf("message=%+v", event)
			}
		}
	}
	unrelated, err := s.CreateSession(ctx, sampleRecord(string(rec.ProjectID)))
	if err != nil {
		t.Fatal(err)
	}
	events, err := s.ListSessionCoordination(ctx, unrelated.ID)
	if err != nil || len(events) != 0 {
		t.Fatalf("unrelated=%+v err=%v", events, err)
	}
}
