// Package workersuggest proposes workers for a goal; it starts and saves nothing.
package workersuggest

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	agentsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/agent"
)

// runLimit ends a run before the request limit does.
const runLimit = 45 * time.Second

var errSuperseded = errors.New("a newer request replaced this one")

// Worker is one suggested worker.
type Worker struct {
	Agent string `json:"agent"`
	Task  string `json:"task"`
}

// ProjectStore reads project records.
type ProjectStore interface {
	GetProject(ctx context.Context, id string) (domain.ProjectRecord, bool, error)
}

// Planner runs one-off turns as a project's orchestrator agent.
type Planner interface {
	ProjectOrchestratorAgent(ctx context.Context, id domain.ProjectID) (ports.ProjectAgent, error)
	ProjectInstructions(ctx context.Context, id domain.ProjectID) (string, error)
	RunProjectBackgroundTask(ctx context.Context, agent ports.ProjectAgent, systemPrompt, prompt string) (string, error)
}

// AgentReadiness reports which agents are installed and signed in.
type AgentReadiness interface {
	EnsureInstallationReadiness(ctx context.Context) (agentsvc.Readiness, error)
}

// Deps are the collaborators of a Service.
type Deps struct {
	Projects ProjectStore
	Planner  Planner
	Agents   AgentReadiness
	// SupportsChat reports whether an agent can run a chat session.
	SupportsChat func(domain.AgentHarness) bool
}

// Service suggests workers, one run per project at a time.
type Service struct {
	deps    Deps
	timeout time.Duration

	mu   sync.Mutex
	runs map[domain.ProjectID]*activeRun
}

type activeRun struct {
	cancel context.CancelCauseFunc
	done   chan struct{}
}

// New returns a Service.
func New(deps Deps) *Service {
	return &Service{deps: deps, timeout: runLimit, runs: map[domain.ProjectID]*activeRun{}}
}

// Available reports whether the project can get suggestions.
func (s *Service) Available(ctx context.Context, id domain.ProjectID) bool {
	agent, err := s.deps.Planner.ProjectOrchestratorAgent(ctx, id)
	return err == nil && supported(agent)
}

// Suggest returns the workers the project's orchestrator agent proposes for
// goal. A newer call for the same project ends an older one.
func (s *Service) Suggest(ctx context.Context, id domain.ProjectID, goal string) ([]Worker, error) {
	goal = clip(strings.TrimSpace(goal), maxGoalRunes)
	if goal == "" {
		return nil, apierr.Invalid("GOAL_REQUIRED", "A goal is required", nil)
	}
	project, ok, err := s.deps.Projects.GetProject(ctx, string(id))
	if err != nil {
		return nil, errors.Errorf("get project: %w", err)
	}
	if !ok || !project.ArchivedAt.IsZero() {
		return nil, apierr.NotFound("PROJECT_NOT_FOUND", "Unknown project")
	}
	agent, err := s.deps.Planner.ProjectOrchestratorAgent(ctx, id)
	if err != nil {
		return nil, errors.Errorf("resolve orchestrator agent: %w", err)
	}
	if !supported(agent) {
		return nil, unsupported()
	}

	ctx, cancelLimit := context.WithTimeout(ctx, s.timeout)
	defer cancelLimit()
	ctx, finish := s.begin(ctx, id)
	defer finish()

	workers, err := s.run(ctx, project, agent, goal)
	// A run that was ended answers for why it ended, even if a reply arrived.
	if err != nil || ctx.Err() != nil {
		return nil, failure(ctx, agent, err)
	}
	return workers, nil
}

func (s *Service) run(ctx context.Context, project domain.ProjectRecord, agent ports.ProjectAgent, goal string) ([]Worker, error) {
	readiness, err := s.deps.Agents.EnsureInstallationReadiness(ctx)
	if err != nil {
		return nil, errors.Errorf("check agents: %w", err)
	}
	notes, err := s.deps.Planner.ProjectInstructions(ctx, agent.ProjectID)
	if err != nil {
		return nil, errors.Errorf("read project instructions: %w", err)
	}
	agents := s.startable(project.Config, readiness.Agents)
	prompt, err := buildPrompt(goal, notes, agents)
	if err != nil {
		return nil, err
	}
	raw, err := s.deps.Planner.RunProjectBackgroundTask(ctx, agent, systemPrompt, prompt)
	if err != nil {
		return nil, err
	}
	return readWorkers(raw, agents)
}

// startable lists the agents a new worker in the project could run on.
func (s *Service) startable(config domain.ProjectConfig, snapshots []domain.AgentReadinessSnapshot) []promptAgent {
	agents := []promptAgent{}
	for _, snapshot := range snapshots {
		harness := domain.AgentHarness(snapshot.ID)
		if snapshot.Installation.State != domain.AgentInstallationInstalled || snapshot.EffectiveReadiness == domain.AgentReadinessNotReady {
			continue
		}
		if config.SessionInterface == domain.SessionModeChat && !s.deps.SupportsChat(harness) {
			continue
		}
		agents = append(agents, promptAgent{ID: snapshot.ID, Name: snapshot.Label, Usual: harness == config.Worker.Harness})
	}
	return agents
}

// begin ends the project's earlier run and waits for it: one turn at a time.
func (s *Service) begin(ctx context.Context, id domain.ProjectID) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	current := &activeRun{cancel: cancel, done: make(chan struct{})}
	s.mu.Lock()
	older := s.runs[id]
	s.runs[id] = current
	s.mu.Unlock()
	if older != nil {
		older.cancel(errSuperseded)
		<-older.done
	}
	return ctx, func() {
		s.mu.Lock()
		if s.runs[id] == current {
			delete(s.runs, id)
		}
		s.mu.Unlock()
		cancel(nil)
		close(current.done)
	}
}

func supported(agent ports.ProjectAgent) bool {
	return !agent.OwnSettings && (agent.Harness == domain.HarnessClaudeCode || agent.Harness == domain.HarnessCodex)
}

func unsupported() error {
	return apierr.Conflict("WORKER_SUGGESTIONS_UNSUPPORTED", "This project's agent cannot suggest workers", nil)
}

// failure gives a run error a code the app can tell apart; provider text is only logged.
func failure(ctx context.Context, agent ports.ProjectAgent, err error) error {
	switch {
	case errors.Is(context.Cause(ctx), errSuperseded):
		return apierr.Conflict("WORKER_SUGGESTIONS_SUPERSEDED", "A newer request for this project replaced this one", nil)
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return apierr.Unavailable("WORKER_SUGGESTIONS_TIMED_OUT", "Suggesting workers took too long")
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, errUnreadable):
		return apierr.Unavailable("WORKER_SUGGESTIONS_UNREADABLE", "The agent's reply could not be read")
	case errors.Is(err, ports.ErrChatAuthRequired), errors.Is(err, ports.ErrAgentAuthRequired),
		errors.Is(err, ports.ErrAgentAccountDefaultUnusable), errors.Is(err, ports.ErrAgentAccountSignedOut):
		return apierr.Conflict("CHAT_AUTH_REQUIRED", "The agent is signed out", map[string]any{"harness": string(agent.Harness)})
	case errors.Is(err, ports.ErrChatUsageLimited):
		return apierr.Conflict("CHAT_USAGE_LIMITED", "The agent's account is at its usage limit", map[string]any{"harness": string(agent.Harness)})
	case errors.Is(err, ports.ErrChatUnsupported):
		return unsupported()
	default:
		slog.Warn("suggest workers", "project", agent.ProjectID, "error", err)
		return apierr.Unavailable("WORKER_SUGGESTIONS_FAILED", "Could not suggest workers")
	}
}
