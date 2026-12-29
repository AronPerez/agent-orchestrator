package session

import (
	"context"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// The app gives up its copy of the text once a task started, so a launch that may
// still fail, or did, must not read as one. Nor must a task preparation, which
// holds a workspace before anything is sent.
func TestFindByClientRequest(t *testing.T) {
	st := newFakeStore()
	for id, rec := range map[domain.SessionID]domain.SessionRecord{
		"mer-1": {ClientRequestID: "sent", ClientRequestCommitted: true},
		"mer-2": {ClientRequestID: "prepared", IsTaskPreparation: true},
		"mer-3": {ClientRequestID: "launching"},
		"mer-4": {ClientRequestID: "rolled-back", IsTerminated: true},
		"mer-5": {ClientRequestID: "over", ClientRequestCommitted: true, IsTerminated: true},
	} {
		rec.ID, rec.ProjectID, rec.Kind = id, "mer", domain.KindWorker
		st.sessions[id] = rec
	}
	svc := &Service{store: st}
	for request, want := range map[string]struct {
		state   ClientRequestState
		session domain.SessionID
	}{
		"sent": {ClientRequestStarted, "mer-1"}, "over": {ClientRequestStarted, "mer-5"},
		"launching": {ClientRequestStarting, ""}, "rolled-back": {ClientRequestFailed, ""},
		"prepared": {ClientRequestNone, ""}, "never-arrived": {ClientRequestNone, ""},
	} {
		session, state, err := svc.FindByClientRequest(context.Background(), request)
		if err != nil || state != want.state || session.ID != want.session {
			t.Fatalf("%s: %s %q, err %v; want %s %q", request, state, session.ID, err, want.state, want.session)
		}
	}
}
