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
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

type swarmRecordStub struct {
	reader  domain.SessionID
	filter  domain.SwarmFilter
	presses []stopPress
}

type stopPress struct {
	by, session domain.SessionID
	press       swarmsvc.Press
	undone      bool
}

func (s *swarmRecordStub) List(_ context.Context, reader domain.SessionID, filter domain.SwarmFilter) ([]domain.Swarm, error) {
	s.reader, s.filter = reader, filter
	return []domain.Swarm{{ID: "swarm-1", SentToSessionID: "p1-1"}}, nil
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
	for _, query := range []string{"state=finished", "limit=0", "limit=many"} {
		if status, _ := call(t, srv, http.MethodGet, "/swarms?"+query, "", ""); status != http.StatusBadRequest {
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
