package daemon

import (
	"context"
	"log/slog"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
)

// startDecisionNotifications runs the decision notification projector for the
// daemon's lifetime. Its first pass repairs any call that entered Needs you
// before a crash without a notification; it never blocks startup.
func startDecisionNotifications(
	ctx context.Context,
	ledger decisionsvc.NotificationLedger,
	writer decisionsvc.NotificationWriter,
	hostID string,
	log *slog.Logger,
) (*decisionsvc.NotificationProjector, <-chan struct{}) {
	projector := decisionsvc.NewNotificationProjector(decisionsvc.NotificationProjectorDeps{
		Store: ledger, Writer: writer, HostID: hostID, Log: log,
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		projector.Run(ctx)
	}()
	return projector, done
}

// startDecisionCards runs the projector that shows each waiting call raised
// here as a question card in its asking session's chat, so the phone app can
// answer it.
func startDecisionCards(ctx context.Context, store decisionsvc.CardStore, hostID string, log *slog.Logger) (*decisionsvc.CardProjector, <-chan struct{}) {
	projector := decisionsvc.NewCardProjector(decisionsvc.CardProjectorDeps{Store: store, HostID: hostID, Log: log})
	done := make(chan struct{})
	go func() {
		defer close(done)
		projector.Run(ctx)
	}()
	return projector, done
}

// decisionAppendHook fans one committed ledger append out to the background
// consumers. Each wake is non-blocking, so the person's or session's request
// never waits on answer delivery or notification I/O.
func decisionAppendHook(wakes ...func()) func(domain.DecisionEntry) {
	return func(domain.DecisionEntry) {
		for _, wake := range wakes {
			wake()
		}
	}
}
