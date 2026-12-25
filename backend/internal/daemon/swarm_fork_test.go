package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	swarmsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/swarm"
)

type apiFailure string

func (f apiFailure) Error() string { return string(f) }
func (f apiFailure) APIError() (int, string, string) {
	return http.StatusNotFound, string(f), string(f)
}

func TestSwarmReader(t *testing.T) {
	reader := &swarmReader{read: func(r *http.Request, _ http.Handler, session, turn string, _ domain.StaffingReader, _ domain.QueuedWorkReader) (domain.TaskStatus, error) {
		if session == "live" {
			return domain.TaskStatus{Phase: turn, Harness: map[bool]string{true: "worker", false: "goal"}[domain.IsWorkerRead(r.Context())]}, nil
		}
		return domain.TaskStatus{}, apiFailure(session)
	}}
	ctx := context.Background()

	if got, err := reader.Goal(ctx, "live", "turn-1"); err != nil || got.Harness != "goal" || got.Phase != "turn-1" {
		t.Fatalf("goal read = %+v, %v", got, err)
	}
	if got, err := reader.Worker(ctx, "live"); err != nil || got.Harness != "worker" {
		t.Fatalf("worker read = %+v, %v", got, err)
	}
	if _, err := reader.Worker(ctx, "SESSION_NOT_FOUND"); !errors.Is(err, swarmsvc.ErrSessionGone) {
		t.Fatalf("deleted session = %v", err)
	}
	if _, err := reader.Goal(ctx, "CHAT_NOT_FOUND", "turn-1"); err == nil || errors.Is(err, swarmsvc.ErrSessionGone) {
		t.Fatalf("another failure = %v", err)
	}
}
