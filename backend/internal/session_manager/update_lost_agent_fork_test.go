package sessionmanager

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Only a chat that reads stopped is looked at, and only an update of its own
// agent waits for it. Every session here has the record of a host that runs.
func TestAnUpdateCountsAStoppedChatWhoseAgentMayRun(t *testing.T) {
	now := time.Now()
	for name, tc := range map[string]struct {
		change func(*domain.SessionRecord)
		want   bool
	}{
		"a stopped chat":             {func(*domain.SessionRecord) {}, true},
		"a chat of another agent":    {func(r *domain.SessionRecord) { r.Harness = domain.HarnessCodex }, false},
		"a chat put to sleep":        {func(r *domain.SessionRecord) { r.HibernatedAt = &now }, false},
		"an archived chat":           {func(r *domain.SessionRecord) { r.IsTerminated = true }, false},
		"a task that is prepared":    {func(r *domain.SessionRecord) { r.IsTaskPreparation = true }, false},
		"a stopped terminal":         {func(r *domain.SessionRecord) { r.Mode = domain.SessionModeTUI }, false},
		"a chat whose agent is idle": {func(r *domain.SessionRecord) { r.Activity.State = domain.ActivityIdle }, false},
	} {
		t.Run(name, func(t *testing.T) {
			m, st, _, _ := newManager()
			m.dataDir = t.TempDir()
			rec := domain.SessionRecord{
				ID: "chat", ProjectID: "mer", Kind: domain.KindWorker, Harness: domain.HarnessClaudeCode, Mode: domain.SessionModeChat,
				Activity: domain.Activity{State: domain.ActivityExited},
			}
			tc.change(&rec)
			st.sessions[rec.ID] = rec
			dir := filepath.Join(m.dataDir, "chat-hosts", "chat")
			b, err := json.Marshal(persistenthost.Descriptor{
				Version: persistenthost.ProtocolVersion, SessionID: "chat", Address: "127.0.0.1:1", Token: "t", PID: os.Getpid(),
			})
			if err := errors.Join(err, os.MkdirAll(dir, 0o700), os.WriteFile(filepath.Join(dir, "host.json"), b, 0o600)); err != nil {
				t.Fatal(err)
			}
			var want []domain.SessionWait
			if tc.want {
				want = []domain.SessionWait{{SessionID: "chat", Reason: domain.SessionWaitWorking}}
			}
			if got, err := m.BusyHarnessSessions(ctx, domain.HarnessClaudeCode); err != nil || !slices.Equal(got, want) {
				t.Fatalf("the update waits for %v (%v), want %v", got, err, want)
			}
		})
	}
}
