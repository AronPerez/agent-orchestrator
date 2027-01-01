package sessionmanager

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// lostAgentRuntime is a runtime whose terminal hosts are gone. It notes who asks
// it to end the agents they left.
type lostAgentRuntime struct {
	*fakeRestartRuntime
	asked []string
	err   error
}

func (r *lostAgentRuntime) DestroyWithLostAgent(_ context.Context, handle ports.RuntimeHandle) error {
	r.asked = append(r.asked, handle.ID)
	return r.err
}

func TestOnlyACancelledMoveEndsALostAgent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		run    func(*Manager, *fakeStore) error
		starts int
		asked  []string
	}{
		{"cancelled move", func(m *Manager, _ *fakeStore) error { return m.StopUnrecordedAgent(ctx, "mer-1") }, 0, []string{"mer-1"}},
		{"archive", func(m *Manager, _ *fakeStore) error { _, err := m.Kill(ctx, "mer-1"); return err }, 0, nil},
		{"restore", func(m *Manager, st *fakeStore) error {
			rec := st.sessions["mer-1"]
			rec.IsTerminated = true
			st.sessions["mer-1"] = rec
			_, err := m.RestoreWithMode(ctx, "mer-1")
			return err
		}, 1, nil},
		{"resume", func(m *Manager, _ *fakeStore) error { _, err := m.ResumeAgentWithMode(ctx, "mer-1"); return err }, 1, nil},
		{"start after a quit", func(m *Manager, _ *fakeStore) error {
			if err := m.noteResumeAfterQuit("mer-1"); err != nil {
				return err
			}
			return m.ResumeAfterQuit(ctx)
		}, 1, nil},
		{"start after an agent update", func(m *Manager, st *fakeStore) error {
			rec := st.sessions["mer-1"]
			rec.Activity.State = domain.ActivityIdle
			rec.StaleBinary = &domain.SessionStaleBinary{Version: "new", Since: time.Now()}
			st.sessions["mer-1"] = rec
			m.store = &versionRecoveryStore{refreshTestStore: &refreshTestStore{fakeStore: st}}
			if err := m.beginVersionMove(ctx, rec); err != nil {
				return err
			}
			if err := m.releaseTerminalRuntime(ctx, rec); err != nil {
				return err
			}
			if err := m.versionMoveStage(ctx, rec.ID, domain.VersionMoveStopping); err != nil {
				return err
			}
			return m.RetryVersionMoves(ctx)
		}, 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := &lostAgentRuntime{fakeRestartRuntime: &fakeRestartRuntime{fakeRuntime: &fakeRuntime{aliveByHandle: map[string]bool{}}}}
			m, st, _ := newExitedResumeManager(t, rt, supervisedLaunchAgent{launchArgvAgent{argv: []string{"codex", "resume", "agent-x"}}})
			if err := tc.run(m, st); err != nil {
				t.Fatal(err)
			}
			if rt.created != tc.starts || !reflect.DeepEqual(rt.asked, tc.asked) {
				t.Fatalf("started %d agents and ended the lost agents of %q, want %d and %q", rt.created, rt.asked, tc.starts, tc.asked)
			}
		})
	}
}

func TestACancelledMoveFailsWhileItsLostAgentRuns(t *testing.T) {
	rt := &lostAgentRuntime{fakeRestartRuntime: &fakeRestartRuntime{fakeRuntime: &fakeRuntime{}}, err: ports.ErrRuntimeProbeInconclusive}
	m, _, _ := newExitedResumeManager(t, rt, supervisedLaunchAgent{})
	if err := m.StopUnrecordedAgent(ctx, "mer-1"); err == nil || rt.destroyed != 0 {
		t.Fatalf("StopUnrecordedAgent = %v after %d further stops, want the refusal", err, rt.destroyed)
	}
}
