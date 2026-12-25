package cli

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

func TestDecisionAnswerSendsSeveralPicks(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "")
	var body string
	deps := decisionCLIServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/v1/decisions/") {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read body: %v", err)
		}
		body = strings.TrimSpace(string(raw))
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"dec_1","chosenLabel":"Unit; Load"}`)
	}))
	for _, args := range [][]string{
		{"decision", "answer", "dec_1", "--pick", "1", "--pick", "3"},
		{"decision", "answer", "dec_1", "--pick", "1,3"},
	} {
		out, _, err := executeCLI(t, deps, args...)
		if err != nil || out != "Answered dec_1: Unit; Load\n" {
			t.Fatalf("%v: out=%q err=%v", args, out, err)
		}
		assertDecisionJSONBody(t, body, `{"choice":"several","options":[1,3]}`)
	}
}

func TestDecisionRaiseSaysHowManyOptionsFit(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "w-1")
	var got decisionRaiseAPIRequest
	deps := decisionCLIServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/decisions" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		got = decisionRaiseAPIRequest{}
		if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
			t.Errorf("decode body: %v", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"id":"dec_1","link":"ao://decisions/dec_1"}`)
	}))
	flags := []string{"decision", "raise", "--title", "Which?", "--context", "c", "--option", "A :: a", "--option", "B :: b", "--recommend", "1"}
	for _, choose := range []string{"", "several"} {
		args := flags
		if choose != "" {
			args = append(append([]string{}, flags...), "--choose", choose)
		}
		if _, _, err := executeCLI(t, deps, args...); err != nil || got.Choose != choose {
			t.Fatalf("choose %q: sent %q err=%v", choose, got.Choose, err)
		}
	}
	for _, value := range []string{"one", "both", ""} {
		_, _, err := executeCLI(t, deps, append(append([]string{}, flags...), "--choose", value)...)
		if err == nil || ExitCode(err) != 2 || !strings.Contains(err.Error(), "--choose takes several") {
			t.Fatalf("value %q: exit=%d err=%v", value, ExitCode(err), err)
		}
	}

	path := filepath.Join(t.TempDir(), "call.json")
	if err := os.WriteFile(path, []byte(`{"title":"Which?","context":"c","options":[],"choose":"several"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := executeCLI(t, deps, "decision", "raise", "--file", path); err != nil || got.Choose != "several" {
		t.Fatalf("file: sent %q err=%v", got.Choose, err)
	}
	if _, _, err := executeCLI(t, deps, "decision", "raise", "--file", path, "--choose", "several"); err == nil || !strings.Contains(err.Error(), "--file cannot be combined") {
		t.Fatalf("file with --choose: err=%v", err)
	}
}

func TestDecisionShowNamesEveryPick(t *testing.T) {
	call := decisionCallAPI{ID: "dec_1", Choice: "several", ChosenOptions: []int{1, 3}, ChosenLabel: "Unit; Load"}
	var out strings.Builder
	if err := writeDecisionDetail(&out, decisionDetailAPIResponse{
		Call:    call,
		History: []decisionEntryAPI{{Kind: "answered", Choice: "several", Options: []int{1, 3}}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Chose: Unit; Load", "Choice: several", "Options: 1, 3", "several 1, 3"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("show misses %q:\n%s", want, out.String())
		}
	}
	if strings.Contains(out.String(), "Option: 0") {
		t.Errorf("show reports option 0:\n%s", out.String())
	}
}

// Through the real route and ledger: a call raised the ordinary way takes one
// option, however the second one is sent.
func TestOrdinaryCallRefusesSeveralOverCLIAndHTTP(t *testing.T) {
	ctx := context.Background()
	store := sqlitetest.MustOpen(t)
	at := time.Now().UTC().Truncate(time.Second)
	if err := store.UpsertProject(ctx, domain.ProjectRecord{ID: "shop", Path: t.TempDir(), DisplayName: "Shop", RegisteredAt: at}); err != nil {
		t.Fatal(err)
	}
	session, err := store.CreateSession(ctx, domain.SessionRecord{
		ProjectID: "shop", Kind: domain.KindWorker, Harness: domain.HarnessFake, DisplayName: "worker",
		Activity:  domain.Activity{State: domain.ActivityActive, LastActivityAt: at},
		CreatedAt: at, UpdatedAt: at,
	})
	if err != nil {
		t.Fatal(err)
	}
	ledger := decisionsvc.New(decisionsvc.Deps{Store: store, HostID: "h_here"})
	router := httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil, httpd.APIDeps{Decisions: ledger}, httpd.ControlDeps{})
	deps := decisionCLIServer(t, router)
	t.Setenv("AO_SESSION_ID", string(session.ID))
	if _, _, err := executeCLI(t, deps, "decision", "raise", "--title", "Which check?", "--context", "c", "--option", "Unit :: fast", "--option", "Load :: slow", "--recommend", "1"); err != nil {
		t.Fatalf("raise: %v", err)
	}
	calls, err := ledger.List(ctx, decisionsvc.Actor{}, decisionsvc.ScopeNeedsYou)
	if err != nil || len(calls) != 1 {
		t.Fatalf("calls = %v err=%v", calls, err)
	}
	id := calls[0].ID

	// The person answers, not a session.
	t.Setenv("AO_SESSION_ID", "")
	const refusal = "This call takes one answer. Pick one option."
	if _, _, err := executeCLI(t, deps, "decision", "answer", id, "--pick", "1", "--pick", "2"); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("CLI: err = %v", err)
	}
	server := httptest.NewServer(router)
	t.Cleanup(server.Close)
	resp, err := server.Client().Post(server.URL+"/api/v1/decisions/"+id+"/answer", "application/json", strings.NewReader(`{"choice":"several","options":[1,2]}`))
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), refusal) {
		t.Fatalf("HTTP: status=%d body=%s err=%v", resp.StatusCode, body, err)
	}
	if out, _, err := executeCLI(t, deps, "decision", "answer", id, "--pick", "2"); err != nil || !strings.Contains(out, "Load") {
		t.Fatalf("one pick: out=%q err=%v", out, err)
	}
}
