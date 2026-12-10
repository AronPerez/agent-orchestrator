package backlog

import (
	"context"
	"fmt"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// Capacity says when the machine or an account has no room for another start.
type Capacity interface {
	// MemoryCritical reports critical memory pressure on this machine.
	MemoryCritical(context.Context) bool
	// AccountFull reports whether the account a new session of harness would
	// start on has used up a limit that model draws on. With read, a stale
	// reading may be refreshed, which can be slow.
	AccountFull(ctx context.Context, harness domain.AgentHarness, model string, read bool) (bool, *time.Time)
}

// Hold says why project's next queued task would not start now, or nil. It uses
// only readings already taken, so it never waits on a provider.
func (s *Service) Hold(ctx context.Context, project domain.ProjectID) (*domain.BacklogHold, error) {
	record, ok, err := s.store.GetProject(ctx, string(project))
	if err != nil || !ok || !record.ArchivedAt.IsZero() {
		return nil, err
	}
	return s.holdNext(ctx, record, false)
}

// holdNext judges the task at the head of the project's queue.
func (s *Service) holdNext(ctx context.Context, record domain.ProjectRecord, read bool) (*domain.BacklogHold, error) {
	if s.capacity == nil {
		return nil, nil
	}
	project, queued := domain.ProjectID(record.ID), domain.BacklogQueued
	tasks, err := s.store.ListBacklogTasks(ctx, domain.BacklogFilter{ProjectID: &project, Status: &queued, Limit: 1})
	if err != nil || len(tasks) == 0 {
		return nil, err
	}
	return s.holdTask(ctx, record, tasks[0], read), nil
}

func (s *Service) holdTask(ctx context.Context, record domain.ProjectRecord, task domain.BacklogTask, read bool) *domain.BacklogHold {
	if s.capacity == nil {
		return nil
	}
	if s.capacity.MemoryCritical(ctx) {
		return &domain.BacklogHold{Reason: domain.BacklogHoldMemory, Message: "This computer is critically low on memory."}
	}
	// As the spawn resolves them: the task's own agent and model, else the
	// project's worker, whose model belongs to the worker's agent only.
	worker := record.Config.Worker
	harness, model := task.Harness, task.Model
	if harness == "" {
		harness = worker.Harness
	}
	if model == "" && (worker.Harness == "" || worker.Harness == harness) {
		if model = worker.AgentConfig.Model; model == "" {
			model = record.Config.AgentConfig.Model
		}
	}
	full, resetsAt := s.capacity.AccountFull(ctx, harness, model, read)
	if !full {
		return nil
	}
	return &domain.BacklogHold{
		Reason: domain.BacklogHoldAccount, Harness: harness, ResetsAt: resetsAt,
		Message: fmt.Sprintf("The account new %s sessions start on has used its limit; change the default account or wait for the reset.", harness),
	}
}
