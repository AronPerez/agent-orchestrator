//go:build !windows

package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reviewsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/review"
)

type reviewAnswer struct {
	Status  int    `json:"status"`
	Error   string `json:"error"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// request asks for a review of head through the service's API, as the app does.
func (p *reviewPasses) request(head string) (answer reviewAnswer) {
	p.t.Helper()
	p.head = head
	srv := httptest.NewServer(httpd.NewRouterWithControl(config.Config{}, slog.New(slog.NewTextHandler(io.Discard, nil)), nil,
		httpd.APIDeps{Reviews: reviewsvc.New(p.engine, p.st)}, httpd.ControlDeps{}))
	defer srv.Close()
	resp, err := http.Post(srv.URL+"/api/v1/sessions/"+string(p.session)+"/reviews/trigger", "application/json", nil)
	if err != nil {
		p.t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
		p.t.Fatal(err)
	}
	answer.Status = resp.StatusCode
	return answer
}

// wantAnswer compares answer with the one of that name in the file the app's own test
// shows a person (SessionInspector.review-answer.test.tsx).
func wantAnswer(t *testing.T, name string, answer reviewAnswer) {
	t.Helper()
	raw, err := os.ReadFile("../../../../frontend/src/renderer/test/review-start-answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var answers map[string]reviewAnswer
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatal(err)
	}
	if answer != answers[name] {
		t.Fatalf("the answer is %+v, want %+v", answer, answers[name])
	}
}

// A person hears which model the agent refused, and a review on another one runs.
func TestReviewAnswerNamesTheModelRefusedAtTheStart(t *testing.T) {
	p := newModelPasses(t)
	p.model = refusedModel
	wantAnswer(t, "refusedModel", p.request("sha1"))
	if run := p.runOf("sha1"); run.Status != domain.ReviewRunFailed || run.FailureReason != domain.ReviewFailureLaunchFailed {
		t.Fatalf("the refused review is %s (%s), want failed at its launch", run.Status, run.FailureReason)
	}
	p.model = "model-a"
	if answer := p.request("sha2"); answer.Status != http.StatusCreated {
		t.Fatalf("a review on another model got %+v, want it started", answer)
	}
}

// A model or effort saved for a reviewer that has its chat already is refused with the
// review itself. The person hears that too, also when the old model cannot be put back.
func TestReviewAnswerNamesTheSettingRefusedInItsChat(t *testing.T) {
	for name, tc := range map[string]struct {
		model, effort, answer string
		keepsRefused          bool
	}{
		"model":                           {model: refusedModel, answer: "refusedModel"},
		"effort":                          {model: "model-a", effort: refusedModel, answer: "refusedEffort"},
		"model, and no way back from it":  {model: refusedModel, answer: "refusedModel", keepsRefused: true},
		"effort, and no way back from it": {model: "model-a", effort: refusedModel, answer: "refusedEffort", keepsRefused: true},
	} {
		t.Run(name, func(t *testing.T) {
			p := newModelPasses(t)
			var noWayBack atomic.Bool
			p.config.ValidateTurnSettings = func(_ ports.PermissionMode, settings ports.ChatTurnSettings) error {
				if noWayBack.Load() && settings.Model != refusedModel && settings.Effort != refusedModel {
					return errors.New("no way back")
				}
				return nil
			}
			p.stop()
			p.start()
			p.model = "model-a"
			p.review("sha1", 1)
			had := p.chatIsOn(testReview)
			p.model, p.effort = tc.model, tc.effort
			p.sending = func() { noWayBack.Store(tc.keepsRefused) }
			wantAnswer(t, tc.answer, p.request("sha2"))
			if run := p.runOf("sha2"); run.Status != domain.ReviewRunFailed || run.FailureReason != domain.ReviewFailureLaunchFailed {
				t.Errorf("the refused review is %s (%s), want failed at its launch", run.Status, run.FailureReason)
			}
			if kept := p.chatIsOn(testReview) != had; kept != tc.keepsRefused {
				t.Errorf("the chat is on %q and was on %q, want it put back: %v", p.chatIsOn(testReview), had, !tc.keepsRefused)
			}
			noWayBack.Store(false)
			p.sending, p.model, p.effort = nil, "model-b", ""
			if answer := p.request("sha3"); answer.Status != http.StatusCreated {
				t.Errorf("a review on another model got %+v, want it started", answer)
			}
		})
	}
}

// A signed-out agent says so in two ways: its own check before a start, and an answer
// to a model change in the chat it has. The person hears about the sign-in both times,
// and the next review runs once that is done.
func TestReviewAnswerAsksForTheSignIn(t *testing.T) {
	t.Run("before its start", func(t *testing.T) {
		p := newModelPasses(t)
		var signedIn atomic.Bool
		launch := p.config.Launch
		p.config.Launch = func(ctx context.Context, cfg LaunchConfig) (Launch, error) {
			if !signedIn.Load() {
				return Launch{}, ports.ErrAgentAuthRequired
			}
			return launch(ctx, cfg)
		}
		p.stop()
		p.start()
		p.model = "model-a"
		wantAnswer(t, "signedOut", p.request("sha1"))
		signedIn.Store(true)
		if answer := p.request("sha2"); answer.Status != http.StatusCreated {
			t.Errorf("a review after the sign-in got %+v, want it started", answer)
		}
	})
	t.Run("when its model changes", func(t *testing.T) {
		p := newModelPasses(t)
		p.model = "model-a"
		p.review("sha1", 1)
		p.model = signInModel
		wantAnswer(t, "signedOut", p.request("sha2"))
		p.model = "model-b"
		if answer := p.request("sha3"); answer.Status != http.StatusCreated {
			t.Errorf("a review on another model got %+v, want it started", answer)
		}
	})
}

// The sign-in is a label for the service: what the agent said stays as it was.
func TestSignInOnASettingKeepsTheAgentsText(t *testing.T) {
	driver, agent := rejectsModelOption(t)
	agent.configErr = acpsdk.NewAuthRequired(nil)
	_, err := driver.Start(t.Context(), ports.ChatStartConfig{SessionID: "worker-1", WorkspacePath: t.TempDir(), Model: "gpt-5.6-terra"})
	if !errors.Is(err, ports.ErrChatAuthRequired) {
		t.Fatalf("the start failed with %v, want it to ask for a sign-in", err)
	}
	if !strings.HasPrefix(err.Error(), `configure ACP session: set ACP session option "model": `) {
		t.Errorf("the start failed with %v, want the agent's own text", err)
	}
	if _, _, refused := ports.RefusedChatSetting(err); refused {
		t.Errorf("the start failed with %v, want no refused setting", err)
	}
}

// Only a review's answer has its own words: a worker's start still fails with the
// agent's own.
func TestRefusedStartReadsAsBefore(t *testing.T) {
	driver, agent := rejectsModelOption(t)
	agent.configErr = acpsdk.NewInvalidParams("Invalid value for config option model: gpt-5.6-terra")
	_, err := driver.Start(t.Context(), ports.ChatStartConfig{SessionID: "worker-1", WorkspacePath: t.TempDir(), Model: "gpt-5.6-terra"})
	if setting, value, refused := ports.RefusedChatSetting(err); !refused || setting != "model" || value != "gpt-5.6-terra" {
		t.Errorf("the start was refused on %q %q, %v; want the model", setting, value, refused)
	}
	if err == nil || !strings.HasPrefix(err.Error(), `configure ACP session: set ACP session option "model": `) {
		t.Errorf("the start failed with %v, want the technical text first", err)
	}
	if err != nil && strings.Contains(err.Error(), "Choose another one") {
		t.Errorf("the start failed with %v, want no advice about a message or a review", err)
	}
}

// A reviewer whose process hangs is not started again. The person hears why, and the
// next review runs once the process answers.
func TestReviewAnswerSaysTheReviewersProcessDoesNotRespond(t *testing.T) {
	p := newModelPasses(t)
	p.model = "model-a"
	p.review("sha1", 1)
	p.stop()
	host := p.hostRecord().pid("pid")
	if err := syscall.Kill(host, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = syscall.Kill(host, syscall.SIGCONT) })
	p.start()
	wantAnswer(t, "silentProcess", p.request("sha2"))
	if run := p.runOf("sha2"); run.Status != domain.ReviewRunFailed || run.FailureReason != domain.ReviewFailureLaunchFailed {
		t.Errorf("the review is %s (%s), want failed at its launch", run.Status, run.FailureReason)
	}
	if err := syscall.Kill(host, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	if answer := p.request("sha3"); answer.Status != http.StatusCreated {
		t.Errorf("a review after the process answers again got %+v, want it started", answer)
	}
}

// After a killed host whose agent may still run, only a restart helps. A host that
// cannot be judged for another reason keeps the plain answer.
func TestReviewAnswerAsksForARestartOnlyWhenThatHelps(t *testing.T) {
	for name, tc := range map[string]struct {
		lose func(hostRecord)
		want string
	}{
		"killed, its agent not proven gone": {want: "restartNeeded", lose: func(host hostRecord) {
			agent := host.pid("providerPid")
			host.t.Cleanup(func() { _ = syscall.Kill(-agent, syscall.SIGKILL) })
			host.fromAnOlderVersion()
			host.kill()
		}},
		"a damaged record": {lose: func(host hostRecord) {
			whole, err := os.ReadFile(host.path)
			if err != nil {
				host.t.Fatal(err)
			}
			if err := os.WriteFile(host.path, []byte("{"), 0o600); err != nil {
				host.t.Fatal(err)
			}
			host.t.Cleanup(func() { _ = os.WriteFile(host.path, whole, 0o600) })
		}},
	} {
		t.Run(name, func(t *testing.T) {
			p := newModelPasses(t)
			p.model = "model-a"
			p.review("sha1", 1)
			p.stop()
			host := p.hostRecord()
			host.t = t
			tc.lose(host)
			p.start()
			answer := p.request("sha2")
			if tc.want != "" {
				wantAnswer(t, tc.want, answer)
			} else if answer.Status != http.StatusInternalServerError || answer.Code != "REVIEW_OPERATION_FAILED" {
				t.Errorf("the answer is %+v, want the plain internal one", answer)
			}
		})
	}
}
