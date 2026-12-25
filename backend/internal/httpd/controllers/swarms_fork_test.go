package controllers_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/caller"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

type swarmRecordStub struct {
	reader       domain.SessionID
	filter       domain.SwarmFilter
	cursor, next string
	total        int64
	feedLimit    int64
	presses      []stopPress
}

type stopPress struct {
	by, session domain.SessionID
	press       swarmsvc.Press
	undone      bool
}

func (s *swarmRecordStub) List(_ context.Context, reader domain.SessionID, filter domain.SwarmFilter, cursor string) (domain.SwarmPage, error) {
	s.reader, s.filter, s.cursor = reader, filter, cursor
	return domain.SwarmPage{Swarms: []domain.Swarm{{ID: "swarm-1", SentToSessionID: "p1-1"}}, NextCursor: s.next, Total: s.total}, nil
}

func (s *swarmRecordStub) Get(_ context.Context, reader domain.SessionID, project domain.ProjectID, id string) (domain.Swarm, error) {
	s.reader, s.filter = reader, domain.SwarmFilter{ID: id, ProjectID: project}
	if id != "swarm-1" {
		return domain.Swarm{}, apierr.NotFound("SWARM_NOT_FOUND", "no such swarm")
	}
	return domain.Swarm{ID: id}, nil
}

func (s *swarmRecordStub) Feed(_ context.Context, reader domain.SessionID, project domain.ProjectID, id, cursor string, limit int64) (domain.SwarmFeed, error) {
	s.reader, s.filter, s.cursor, s.feedLimit = reader, domain.SwarmFilter{ID: id, ProjectID: project}, cursor, limit
	return domain.SwarmFeed{Entries: []domain.SwarmFeedEntry{{ID: "report:r1"}}, NextCursor: s.next,
		Gaps: domain.SwarmFeedGaps{DeletedSessions: []domain.SessionID{}}}, nil
}

func (s *swarmRecordStub) TurnlessWork(context.Context, []string) (domain.TurnlessWork, error) {
	return domain.TurnlessWork{}, nil
}

func (s *swarmRecordStub) Press(_ context.Context, by, session domain.SessionID, press swarmsvc.Press) func() {
	i := len(s.presses)
	s.presses = append(s.presses, stopPress{by: by, session: session, press: press})
	return func() { s.presses[i].undone = true }
}

type stoppableStub struct {
	*cancelQueuedStub
	stopErr error
}

func (s *stoppableStub) StopTurn(context.Context, domain.SessionID, string) error { return s.stopErr }

type refusingKills struct{ *fakeSessionService }

func (f refusingKills) RequestKill(ctx context.Context, id domain.SessionID) (sessionmanager.KillResult, error) {
	if id == "no-such" {
		return sessionmanager.KillResult{}, errors.New("refused")
	}
	return f.fakeSessionService.RequestKill(ctx, id)
}

func swarmServer(t *testing.T, record *swarmRecordStub, conversations *stoppableStub) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, httpd.APIDeps{
		Sessions:      refusingKills{newFakeSessionService()},
		Conversations: conversations,
		Swarms:        record,
	}, httpd.ControlDeps{}))
	t.Cleanup(srv.Close)
	return srv
}

func call(t *testing.T, srv *httptest.Server, method, path, body, session string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), method, srv.URL+"/api/v1"+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if session != "" {
		req.Header.Set(caller.Header, session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(raw)
}

func TestSwarmList(t *testing.T) {
	record := &swarmRecordStub{}
	srv := swarmServer(t, record, &stoppableStub{cancelQueuedStub: &cancelQueuedStub{fakeConversationService: &fakeConversationService{}}})

	status, body := call(t, srv, http.MethodGet, "/swarms?projectId=p1&sessionId=p1-2&clientMessageId=ao-task-1&state=done&limit=3", "", "p1-9")
	want := domain.SwarmFilter{ProjectID: "p1", SessionID: "p1-2", ClientMessageID: "ao-task-1", State: domain.SwarmDone, Limit: 3}
	if status != http.StatusOK || record.reader != "p1-9" || record.filter != want {
		t.Fatalf("status=%d reader=%q filter=%+v", status, record.reader, record.filter)
	}
	var got struct {
		Swarms []domain.Swarm `json:"swarms"`
	}
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got.Swarms) != 1 || got.Swarms[0].SentToSessionID != "p1-1" {
		t.Fatalf("body = %s (%v)", body, err)
	}
	if !strings.Contains(body, `"total":0`) || strings.Contains(body, "nextCursor") {
		t.Fatalf("an empty last page = %s", body)
	}

	record.next, record.total = "page-2", 7
	_, body = call(t, srv, http.MethodGet, "/swarms?q=50%25+off&cursor=page-1&state=active&workerSessionId=p1-3", "", "")
	want = domain.SwarmFilter{State: domain.SwarmActive, Query: "50% off", WorkerSessionID: "p1-3"}
	if record.filter != want || record.cursor != "page-1" || !strings.Contains(body, `"total":7`) || !strings.Contains(body, `"nextCursor":"page-2"`) {
		t.Fatalf("filter=%+v cursor=%q body=%s", record.filter, record.cursor, body)
	}

	status, body = call(t, srv, http.MethodGet, "/swarms/swarm-1?projectId=p1", "", "p1-9")
	want = domain.SwarmFilter{ID: "swarm-1", ProjectID: "p1"}
	if status != http.StatusOK || record.reader != "p1-9" || record.filter != want || !strings.Contains(body, `"swarm":{"id":"swarm-1"`) {
		t.Fatalf("one swarm = %d %s, filter %+v", status, body, record.filter)
	}
	// An older service answers ROUTE_NOT_FOUND, so an unknown id must not.
	if status, body := call(t, srv, http.MethodGet, "/swarms/swarm-9", "", ""); status != http.StatusNotFound || !strings.Contains(body, "SWARM_NOT_FOUND") {
		t.Fatalf("unknown swarm = %d %s", status, body)
	}

	for _, query := range []string{"state=finished", "limit=0", "limit=many"} {
		if status, _ := call(t, srv, http.MethodGet, "/swarms?"+query, "", ""); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", query, status)
		}
	}
}

func TestSwarmFeed(t *testing.T) {
	record := &swarmRecordStub{next: "page-2"}
	srv := swarmServer(t, record, &stoppableStub{cancelQueuedStub: &cancelQueuedStub{fakeConversationService: &fakeConversationService{}}})

	status, body := call(t, srv, http.MethodGet, "/swarms/swarm-1/feed?projectId=p1&cursor=page-1&limit=200", "", "p1-9")
	want := domain.SwarmFilter{ID: "swarm-1", ProjectID: "p1"}
	if status != http.StatusOK || record.reader != "p1-9" || record.filter != want || record.cursor != "page-1" || record.feedLimit != 200 {
		t.Fatalf("status=%d reader=%q filter=%+v cursor=%q limit=%d", status, record.reader, record.filter, record.cursor, record.feedLimit)
	}
	for _, part := range []string{`"entries":[{"id":"report:r1"`, `"nextCursor":"page-2"`, `"gaps":{"deletedSessions":[],"reportsMayBeMissing":false}`} {
		if !strings.Contains(body, part) {
			t.Errorf("body = %s, want %s", body, part)
		}
	}
	for _, query := range []string{"limit=0", "limit=201", "limit=many"} {
		if status, _ := call(t, srv, http.MethodGet, "/swarms/swarm-1/feed?"+query, "", ""); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", query, status)
		}
	}
}

func TestAStopIsNotedOnlyWhenItWorks(t *testing.T) {
	record := &swarmRecordStub{}
	cancel := &cancelQueuedStub{fakeConversationService: &fakeConversationService{}}
	conversations := &stoppableStub{cancelQueuedStub: cancel}
	srv := swarmServer(t, record, conversations)

	for _, c := range []struct{ path, by string }{
		{"/sessions/p1-1/conversation/interrupt", ""},
		{"/sessions/p1-1/stop-turn", "p1-9"},
		{"/sessions/p1-1/conversation/turns/turn-2/cancel", ""},
		{"/sessions/ao-1/kill", "p1-9"},
	} {
		if status, body := call(t, srv, http.MethodPost, c.path, "", c.by); status >= 300 {
			t.Fatalf("%s: %d %s", c.path, status, body)
		}
	}
	want := []stopPress{
		{session: "p1-1"},
		{by: "p1-9", session: "p1-1"},
		{session: "p1-1", press: swarmsvc.Press{Turn: "turn-2"}},
		{by: "p1-9", session: "ao-1", press: swarmsvc.Press{RunningOnly: true}},
	}
	if !slices.Equal(record.presses, want) {
		t.Fatalf("presses = %+v", record.presses)
	}

	record.presses = nil
	cancel.err, conversations.stopErr = errors.New("refused"), errors.New("refused")
	for _, path := range []string{"/sessions/p1-1/stop-turn", "/sessions/p1-1/conversation/turns/turn-2/cancel", "/sessions/no-such/kill"} {
		if status, _ := call(t, srv, http.MethodPost, path, "", ""); status < 400 {
			t.Fatalf("%s: status %d, want a failure", path, status)
		}
	}
	if len(record.presses) != 3 {
		t.Fatalf("refused presses = %+v", record.presses)
	}
	for _, press := range record.presses {
		if !press.undone {
			t.Fatalf("a refused press kept its mark: %+v", press)
		}
	}
}

func TestAGoalSendCarriesWhereItWasAsked(t *testing.T) {
	record := &swarmRecordStub{}
	conversations := &fakeConversationService{}
	srv := swarmServer(t, record, &stoppableStub{cancelQueuedStub: &cancelQueuedStub{fakeConversationService: conversations}})

	status, body := call(t, srv, http.MethodPost, "/sessions/p1-1/conversation/messages",
		`{"text":"ship it","clientMessageId":"ao-task-1","startedInSessionId":"p1-2","startedFrom":"new_task"}`, "")
	if status != http.StatusAccepted || conversations.sent.StartedInSessionID != "p1-2" || conversations.sent.StartedFrom != domain.SwarmFromNewTask {
		t.Fatalf("status=%d %s sent=%+v", status, body, conversations.sent)
	}
}
