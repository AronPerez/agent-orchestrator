package session

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// A task preparation holds a workspace before anything is sent: naming it would
// tell the person a task started that did not.
func TestFindByClientRequest(t *testing.T) {
	st := newFakeStore()
	st.sessions["mer-1"] = domain.SessionRecord{ID: "mer-1", ProjectID: "mer", Kind: domain.KindWorker, ClientRequestID: "sent"}
	st.sessions["mer-2"] = domain.SessionRecord{ID: "mer-2", ProjectID: "mer", Kind: domain.KindWorker, ClientRequestID: "prepared", IsTaskPreparation: true}
	svc := &Service{store: st}
	for request, want := range map[string]domain.SessionID{"sent": "mer-1", "prepared": "", "never-arrived": ""} {
		session, found, err := svc.FindByClientRequest(context.Background(), request)
		if err != nil || found != (want != "") || session.ID != want {
			t.Fatalf("%s: session %q, found %v, err %v; want %q", request, session.ID, found, err, want)
		}
	}
}
