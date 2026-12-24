package cli

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	for _, choose := range []string{"", "one", "several"} {
		args := flags
		if choose != "" {
			args = append(append([]string{}, flags...), "--choose", choose)
		}
		if _, _, err := executeCLI(t, deps, args...); err != nil || got.Choose != choose {
			t.Fatalf("choose %q: sent %q err=%v", choose, got.Choose, err)
		}
	}
	_, _, err := executeCLI(t, deps, append(append([]string{}, flags...), "--choose", "both")...)
	if err == nil || ExitCode(err) != 2 || !strings.Contains(err.Error(), "--choose is one or several") {
		t.Fatalf("bad value: exit=%d err=%v", ExitCode(err), err)
	}

	path := filepath.Join(t.TempDir(), "call.json")
	if err := os.WriteFile(path, []byte(`{"title":"Which?","context":"c","options":[],"choose":"several"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := executeCLI(t, deps, "decision", "raise", "--file", path); err != nil || got.Choose != "several" {
		t.Fatalf("file: sent %q err=%v", got.Choose, err)
	}
	if _, _, err := executeCLI(t, deps, "decision", "raise", "--file", path, "--choose", "one"); err == nil || !strings.Contains(err.Error(), "--file cannot be combined") {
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
