//go:build !windows

package acp

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

// hostRecord is what the reviewer's host wrote about itself and its agent.
type hostRecord struct {
	t      *testing.T
	path   string
	fields map[string]any
}

func (c *reviewedChat) hostRecord() hostRecord {
	c.t.Helper()
	r := hostRecord{t: c.t, path: filepath.Join(c.folder, "chat-hosts", string(c.reviewer.session), "host.json"), fields: map[string]any{}}
	b, err := os.ReadFile(r.path)
	if err != nil {
		c.t.Fatal(err)
	}
	if err := json.Unmarshal(b, &r.fields); err != nil {
		c.t.Fatal(err)
	}
	return r
}

func (r hostRecord) pid(field string) int {
	r.t.Helper()
	pid, _ := r.fields[field].(float64)
	if pid <= 1 {
		r.t.Fatalf("%s of the host = %v", field, r.fields[field])
	}
	return int(pid)
}

// fromAnOlderVersion drops what older hosts did not write about their agent.
func (r hostRecord) fromAnOlderVersion() {
	r.t.Helper()
	delete(r.fields, "providerPid")
	delete(r.fields, "providerStart")
	b, err := json.Marshal(r.fields)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(r.path, b, 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r hostRecord) kill() {
	r.t.Helper()
	pid := r.pid("pid")
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		r.t.Fatal(err)
	}
	eventually(r.t, "the killed host still runs", func() bool { return processalive.Exited(pid) })
}

// shareReviewersAgent puts the detached reviewer on an agent process that
// another chat uses too.
func (c *reviewedChat) shareReviewersAgent() {
	c.t.Helper()
	if err := persistenthost.Shutdown(c.t.Context(), c.folder, string(c.reviewer.session)); err != nil {
		c.t.Fatal(err)
	}
	for _, id := range []string{"another-chat", string(c.reviewer.session)} {
		transport, err := persistenthost.ConnectOrStart(c.t.Context(), persistenthost.Config{
			SessionID: id, DataDir: c.folder, Workdir: c.folder, ShareCodex: true,
			Env: os.Environ(), Argv: []string{"/bin/sh", "-c", "exec sleep 600"},
		})
		if err != nil {
			c.t.Fatal(err)
		}
		c.t.Cleanup(func() { _ = transport.Stdin.Close() })
	}
	record := c.hostRecord()
	host, agent := record.pid("pid"), record.pid("providerPid")
	c.t.Cleanup(func() {
		_ = syscall.Kill(host, syscall.SIGKILL)
		_ = syscall.Kill(-agent, syscall.SIGKILL)
	})
}

// A stop that finds the host killed and its agent gone ends the turn. The block
// on another agent for that chat stays until the computer restarts.
func TestStoppingAReviewerWhoseHostWasKilledEndsItsTurn(t *testing.T) {
	chat := newReviewedChat(t)
	stopped := chat.detachReviewer()
	host := chat.hostRecord()
	agent := host.pid("providerPid")
	host.kill()
	chat.expectReview("once its host was killed", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)

	if err := chat.svc.StopForOwner(t.Context(), chat.owner()); err != nil {
		t.Fatal(err)
	}

	if !processalive.Exited(agent) {
		t.Fatal("the reviewer's agent still runs")
	}
	chat.expectReview("once the reviewer was stopped", domain.TurnStateFailed, "The change", domain.ActivityStatusFailed)
	if len(*stopped) != 1 || (*stopped)[0] != chat.reviewer.session {
		t.Fatalf("hosts told to stop = %q, want only the reviewer's", *stopped)
	}
	chat.expectAnswer("once its reviewer was stopped", domain.TurnStateRunning, "The build", true)
	_, err := chat.svc.Start(t.Context(), chatsvc.StartConfig{
		Owner: chat.owner(), SessionID: chat.session, ProjectID: testReviewProject, Harness: chat.config.Harness,
		WorkspacePath: chat.folder, DataDir: chat.folder, ProviderConversationID: "provider-session",
	})
	if !errors.Is(err, persistenthost.ErrOwnershipInconclusive) {
		t.Fatalf("starting another agent = %v, want it refused until the computer restarts", err)
	}
}

// Only the end of the reviewer's own agent ends its turn. One that may still
// work keeps it.
func TestStoppingAReviewerWhoseAgentMayStillWorkKeepsItsTurn(t *testing.T) {
	for name, tc := range map[string]struct {
		shared bool
		lose   func(host hostRecord)
	}{
		"its host was killed and never recorded its agent": {
			lose: func(host hostRecord) { host.fromAnOlderVersion(); host.kill() },
		},
		"its shared host was killed and never recorded its agent": {
			shared: true,
			lose:   func(host hostRecord) { host.fromAnOlderVersion(); host.kill() },
		},
		"its shared host does not answer": {
			shared: true,
			lose: func(host hostRecord) {
				if err := syscall.Kill(host.pid("pid"), syscall.SIGSTOP); err != nil {
					host.t.Fatal(err)
				}
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			chat := newReviewedChat(t)
			chat.detachReviewer()
			if tc.shared {
				chat.shareReviewersAgent()
			}
			host := chat.hostRecord()
			agent := host.pid("providerPid")
			t.Cleanup(func() { _ = syscall.Kill(-agent, syscall.SIGKILL) })
			tc.lose(host)
			var answer error
			stop := chat.stopHost
			chat.stopHost = func(ctx context.Context, id domain.SessionID) error {
				answer = stop(ctx, id)
				return answer
			}
			chat.stop()
			chat.start()

			if err := chat.svc.StopForOwner(t.Context(), chat.owner()); err != nil {
				t.Fatal(err)
			}

			t.Logf("the stop answers: %v", answer)
			if answer == nil {
				t.Fatal("the stop passed")
			}
			if tc.shared && !processalive.Alive(agent) {
				t.Fatal("the agent of another chat was ended")
			}
			chat.expectReview("after the stop", domain.TurnStateRunning, "The change", domain.ActivityStatusRunning)
		})
	}
}
