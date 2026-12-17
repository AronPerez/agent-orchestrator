package lifecycle

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

type prSettledSink interface {
	PRSettled(ctx context.Context, prURL string, merged bool)
}

// SetPRSettledSink wires the merge alerts that sessions set on pull requests.
func (m *Manager) SetPRSettledSink(sink prSettledSink) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.prSettled = sink
}

func (m *Manager) notePRSettled(ctx context.Context, o ports.SCMObservation) {
	if !o.PR.Merged && !o.PR.Closed {
		return
	}
	m.mu.Lock()
	sink := m.prSettled
	m.mu.Unlock()
	if sink != nil {
		sink.PRSettled(ctx, firstSCMNonEmpty(o.PR.URL, o.PR.HTMLURL), o.PR.Merged)
	}
}
