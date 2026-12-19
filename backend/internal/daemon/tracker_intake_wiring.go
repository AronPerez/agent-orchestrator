package daemon

import (
	"context"
	"log/slog"

	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	trackerintake "github.com/aoagents/agent-orchestrator/backend/internal/observe/trackerintake"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func startTrackerIntake(ctx context.Context, cfg config.Config, store *sqlite.Store, sessions trackerintake.Spawner, tracker ports.Tracker, logger *slog.Logger, startGate <-chan struct{}, beforePoll ...func(context.Context) error) <-chan struct{} {
	if !cfg.TrackerIntake {
		logGatedOffIntake(ctx, store, logger)
		if len(beforePoll) > 0 {
			return startTrackerIntakeStartupRetry(ctx, startGate, beforePoll[0], logger)
		}
		return nil
	}
	// SingleTrackerResolver with an empty Provider matches any provider,
	// letting the multi-tracker dispatch based on each project's configured
	// provider. A nil tracker (no credentials) causes Resolve to return an
	// error for every project, which triggers backoff — correct behavior.
	resolver := trackerintake.SingleTrackerResolver{
		Adapter: tracker,
	}
	observerConfig := trackerintake.Config{Logger: logger, StartGate: startGate}
	if len(beforePoll) > 0 {
		observerConfig.BeforePoll = beforePoll[0]
	}
	observer := trackerintake.New(resolver, store, sessions, observerConfig)
	return observer.Start(ctx)
}

func logGatedOffIntake(ctx context.Context, store *sqlite.Store, logger *slog.Logger) {
	const hint = "tracker intake: gated off, set AO_TRACKER_INTAKE=on to enable"
	projects, err := store.ListProjects(ctx)
	if err != nil {
		if ctx.Err() != nil {
			// Boot was interrupted; the scan failed because the daemon is
			// shutting down, not because projects are unreadable.
			return
		}
		logger.Warn(hint, "projectScanErr", err)
		return
	}
	stranded := 0
	for _, project := range projects {
		if project.Config.TrackerIntake.Enabled {
			stranded++
		}
	}
	if stranded == 0 {
		logger.Info(hint)
		return
	}
	logger.Warn(hint, "projectsWithIntakeEnabled", stranded)
}
