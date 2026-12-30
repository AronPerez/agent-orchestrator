package controllers_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/access"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
)

const spawnFromLaptop = `{"projectId":"ao","kind":"worker","harness":"codex","prompt":"fix"`

func TestAStartCallNamesASenderOnAnotherComputer(t *testing.T) {
	from := domain.SenderHost{HostID: "h_laptop", SessionID: "repo-2", ProjectID: "repo"}
	for name, tc := range map[string]struct {
		fields   string
		wantName string
		wantHost domain.SenderHost
	}{
		"a session": {
			fields:   `"senderName":"  repo-2 on\n laptop ","senderHost":{"hostId":" h_laptop ","sessionId":"repo-2","projectId":"repo"}`,
			wantName: "repo-2 on laptop", wantHost: from,
		},
		"a name that is too long": {fields: `"senderName":"` + strings.Repeat("n", 61) + `"`, wantName: strings.Repeat("n", 60)},
		"a computer without a session": {
			fields: `"senderName":"repo-2 on laptop","senderHost":{"hostId":"h_laptop","sessionId":" "}`, wantName: "repo-2 on laptop",
		},
		"a computer without a name":  {fields: `"senderHost":{"hostId":"h_laptop","sessionId":"repo-2"}`},
		"a session of this computer": {fields: `"senderSessionId":"ao-1","senderName":"repo-2 on laptop","senderHost":{"hostId":"h_laptop","sessionId":"repo-2"}`},
		// This computer names its own sessions itself; a caller elsewhere cannot.
		"this computer":                   {fields: `"senderName":"ao-1 on studio","senderHost":{"hostId":" h_studio\n","sessionId":"ao-1","projectId":"ao"}`},
		"this computer without a session": {fields: `"senderName":"ao-1 on studio","senderHost":{"hostId":"h_studio","sessionId":""}`},
		"nobody":                          {fields: `"senderName":""`},
	} {
		t.Run(name, func(t *testing.T) {
			svc := newFakeSessionService()
			srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.DiscardHandler), nil, httpd.APIDeps{Sessions: svc, HostID: "h_studio"}, httpd.ControlDeps{}))
			t.Cleanup(srv.Close)
			body, status, _ := doRequest(t, srv, http.MethodPost, "/api/v1/sessions", spawnFromLaptop+","+tc.fields+"}")
			if status != http.StatusCreated {
				t.Fatalf("start = %d %s", status, body)
			}
			if svc.lastSpawn.SenderName != tc.wantName || svc.lastSpawn.SenderHost != tc.wantHost {
				t.Fatalf("sender = %q %+v, want %q %+v", svc.lastSpawn.SenderName, svc.lastSpawn.SenderHost, tc.wantName, tc.wantHost)
			}
		})
	}
}

func TestAnAccessTokenCannotNameASenderOnAnotherComputer(t *testing.T) {
	registry, err := access.LoadRegistry(access.TokensPath(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	grant, err := access.NewGrant(access.LevelOperate, nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := registry.Create("api-bot", grant, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	svc := newFakeSessionService()
	router := httpd.NewRouterWithControl(config.Config{}, slog.New(slog.DiscardHandler), nil, httpd.APIDeps{Sessions: svc, Access: registry}, httpd.ControlDeps{})
	request := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/api/v1/sessions", strings.NewReader(spawnFromLaptop+`,"senderName":"repo-2 on laptop","senderHost":{"hostId":"h_laptop","sessionId":"repo-2"}}`))
	request.Header.Set("Authorization", "Bearer "+secret)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusCreated || svc.lastSpawn.Prompt != "[via api-bot] fix" {
		t.Fatalf("start = %d %s, prompt %q; want the token's own", recorder.Code, recorder.Body, svc.lastSpawn.Prompt)
	}
	if svc.lastSpawn.SenderName != "" || svc.lastSpawn.SenderHost != (domain.SenderHost{}) {
		t.Fatalf("sender = %q %+v, want none", svc.lastSpawn.SenderName, svc.lastSpawn.SenderHost)
	}
}

// A computer renamed between two tries of one start is not another request.
func TestTheSendersNameIsNotPartOfTheRequest(t *testing.T) {
	svc := newFakeSessionService()
	srv := newSessionTestServer(t, svc)
	hashes := map[string]bool{}
	for _, sender := range []string{"", `,"senderName":"repo-2 on laptop"`, `,"senderName":"repo-2 on desk","senderHost":{"hostId":"h_laptop","sessionId":"repo-2"}`} {
		doRequest(t, srv, http.MethodPost, "/api/v1/sessions", spawnFromLaptop+`,"clientRequestId":"r1"`+sender+"}")
		hashes[svc.lastSpawn.ClientRequestHash] = true
	}
	if len(hashes) != 1 || hashes[""] {
		t.Fatalf("hashes = %v, want one", hashes)
	}
}

// Earlier versions send their session's id as senderSessionId with `--url`. It stays
// part of the request, so a retry finds the worker they started, but it is no session
// of this computer.
func TestTheSessionIDOfAnotherComputerIsOnlyPartOfTheRequest(t *testing.T) {
	const (
		parent  = `,"parentHostId":"h_laptop","parentSessionId":"repo-2"`
		sender  = `,"senderSessionId":"repo-2"`
		names   = `,"senderName":"repo-2 on laptop","senderHost":{"hostId":"h_laptop","sessionId":"repo-2"}`
		earlier = parent + sender
	)
	svc := newFakeSessionService()
	srv := newSessionTestServer(t, svc)
	start := func(fields string) (hash string) {
		t.Helper()
		body, status, _ := doRequest(t, srv, http.MethodPost, "/api/v1/sessions", spawnFromLaptop+`,"clientRequestId":"r1"`+fields+"}")
		if status != http.StatusCreated {
			t.Fatalf("start = %d %s", status, body)
		}
		return svc.lastSpawn.ClientRequestHash
	}

	want := start(earlier)
	if svc.lastSpawn.SenderSessionID != "" {
		t.Errorf("an earlier version's sender = %q, want none", svc.lastSpawn.SenderSessionID)
	}
	if got := start(earlier + names); got != want {
		t.Error("the retry of an earlier version's start is another request")
	}
	if got := svc.lastSpawn; got.SenderSessionID != "" || got.SenderName != "repo-2 on laptop" || got.SenderHost.SessionID != "repo-2" {
		t.Errorf("sender = %q %q %+v, want the session on the laptop", got.SenderSessionID, got.SenderName, got.SenderHost)
	}
	for name, fields := range map[string]string{
		"another setting": earlier + names + `,"branch":"other"`,
		"another sender":  parent + `,"senderSessionId":"repo-3"` + names,
		"no sender":       parent + names,
	} {
		if start(fields) == want {
			t.Errorf("%s: the same request, want another", name)
		}
	}
	if start(sender); svc.lastSpawn.SenderSessionID != "repo-2" {
		t.Errorf("a session of this computer = %q, want repo-2", svc.lastSpawn.SenderSessionID)
	}
}
