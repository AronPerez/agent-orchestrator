package sessionmanager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// A session that reads stopped keeps its account when its agent is not proven
// gone. The person is told so only when no running agent is in the way too.
func TestAnAccountStaysForAStoppedChatWhoseAgentMayRun(t *testing.T) {
	stopped := func(id string, mode domain.SessionMode) domain.SessionRecord {
		return domain.SessionRecord{
			ID: domain.SessionID(id), ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: mode,
			Activity: domain.Activity{State: domain.ActivityExited},
		}
	}
	running := stopped("running", domain.SessionModeTUI)
	running.Activity.State = domain.ActivityIdle
	running.Metadata = domain.SessionMetadata{WorkspacePath: "/ws/running", RuntimeHandleID: "pane", RuntimeLaunchID: "launch"}
	chat, terminal := stopped("chat", domain.SessionModeChat), stopped("terminal", domain.SessionModeTUI)

	for name, tc := range map[string]struct {
		sessions             []domain.SessionRecord
		other, damaged       bool
		refused, onlyStopped bool
	}{
		"a stopped chat":                       {sessions: []domain.SessionRecord{chat}, refused: true, onlyStopped: true},
		"and an agent that stops":              {sessions: []domain.SessionRecord{chat, terminal}, refused: true, onlyStopped: true},
		"and a running agent that cannot stop": {sessions: []domain.SessionRecord{chat, running}, refused: true},
		"a stopped terminal":                   {sessions: []domain.SessionRecord{terminal}},
		"a stopped chat on another account":    {sessions: []domain.SessionRecord{chat}, other: true},
		"a stopped chat with a damaged record": {sessions: []domain.SessionRecord{chat}, damaged: true},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, runtime, _ := newManager()
			m.dataDir, m.chat = t.TempDir(), failingStopLauncher{}
			var warned bytes.Buffer
			m.logger = slog.New(slog.NewTextHandler(&warned, nil))
			runtime.destroyErr = errors.New("terminal is busy")
			runtime.aliveByHandle = map[string]bool{"pane": true}
			var log []string
			accounts := newTransitionAccounts(&log)
			accounts.bound = map[domain.SessionID]string{}
			for _, rec := range tc.sessions {
				st.sessions[rec.ID] = rec
				accounts.bound[rec.ID] = "acct-b"
				if tc.other {
					accounts.bound[rec.ID] = "acct-c"
				}
				// A host that runs, as this test does.
				dir := filepath.Join(m.dataDir, "chat-hosts", string(rec.ID))
				b, err := json.Marshal(persistenthost.Descriptor{
					Version: persistenthost.ProtocolVersion, SessionID: string(rec.ID), Address: "127.0.0.1:1", Token: "t", PID: os.Getpid(),
				})
				if tc.damaged {
					b = b[:len(b)/2]
				}
				if err := errors.Join(err, os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "host.json"), b, 0o600)); err != nil {
					t.Fatal(err)
				}
			}
			m.SetAgentAccounts(accounts)

			err := m.ExitAgentsOnAccount(ctx, "acct-b")
			if (err != nil) != tc.refused || errors.Is(err, ports.ErrAgentAccountStopUnproven) != tc.onlyStopped {
				t.Fatalf("ExitAgentsOnAccount = %v, want refused %v, only for stopped sessions %v", err, tc.refused, tc.onlyStopped)
			}
			if got := strings.Count(warned.String(), "record is damaged"); (got == 1) != tc.damaged || strings.Contains(warned.String(), m.dataDir) {
				t.Fatalf("logged %q, want one warning %v and no path", warned.String(), tc.damaged)
			}
			if got := st.sessions["chat"].Activity.State; got != "" && got != domain.ActivityExited {
				t.Fatalf("the stopped chat reads %s", got)
			}
		})
	}
}

// endingLauncher ends the agent of a chat, or leaves it.
type endingLauncher struct {
	settlingHealthCheckLauncher
	end func() error
}

func (l *endingLauncher) StopChat(context.Context, domain.SessionID) error { return l.end() }

// The open work of a chat is closed once its lost agent is gone, not before. A
// close that fails keeps no account, and an ordinary stop closes its own work.
func TestTheWorkOfALostAgentIsClosedOnceItIsGone(t *testing.T) {
	for name, tc := range map[string]struct {
		state                     domain.ActivityState
		stays, closed, closeFails bool
	}{
		"its agent ended":                 {state: domain.ActivityExited, closed: true},
		"its work cannot be closed":       {state: domain.ActivityExited, closed: true, closeFails: true},
		"its agent may still run":         {state: domain.ActivityExited, stays: true},
		"a running agent stopped as ever": {state: domain.ActivityActive},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _, _ := newManager()
			m.dataDir = t.TempDir()
			var warned bytes.Buffer
			m.logger = slog.New(slog.NewTextHandler(&warned, nil))
			// A host that runs, as this test does.
			dir := filepath.Join(m.dataDir, "chat-hosts", "chat")
			b, err := json.Marshal(persistenthost.Descriptor{
				Version: persistenthost.ProtocolVersion, SessionID: "chat", Address: "127.0.0.1:1", Token: "t", PID: os.Getpid(),
			})
			if err := errors.Join(err, os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "host.json"), b, 0o600)); err != nil {
				t.Fatal(err)
			}
			launcher := &endingLauncher{end: func() error { return os.RemoveAll(dir) }}
			if tc.stays {
				launcher.end = func() error { return errors.New("not proven gone") }
			}
			if tc.closeFails {
				launcher.settleErr = errors.New("busy")
			}
			m.chat = launcher
			st.sessions["chat"] = domain.SessionRecord{
				ID: "chat", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
				Activity: domain.Activity{State: tc.state},
			}
			var log []string
			accounts := newTransitionAccounts(&log)
			accounts.bound = map[domain.SessionID]string{"chat": "acct-b"}
			m.SetAgentAccounts(accounts)

			if err := m.ExitAgentsOnAccount(ctx, "acct-b"); (err != nil) != tc.stays {
				t.Fatalf("ExitAgentsOnAccount = %v, want refused %v", err, tc.stays)
			}
			if got := len(launcher.settled) == 1; got != tc.closed || len(launcher.settled) > 1 {
				t.Fatalf("closed the work of %v, want closed %v", launcher.settled, tc.closed)
			}
			if got := strings.Contains(warned.String(), "could not be closed"); got != tc.closeFails {
				t.Fatalf("logged %q, want a warning %v", warned.String(), tc.closeFails)
			}
		})
	}
}
