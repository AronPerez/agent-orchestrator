package daemon

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	agyagent "github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/agy"
	"github.com/aoagents/agent-orchestrator/backend/internal/cdc"
	"github.com/aoagents/agent-orchestrator/backend/internal/config"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/observe/sentryobs"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/providerkeys"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	decisionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/decision"
	sessionsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/session"
	usagesvc "github.com/aoagents/agent-orchestrator/backend/internal/service/usage"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/workersuggest"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

func restoreForkDecisions(ctx context.Context, dataDir string, store *sqlite.Store, log *slog.Logger) {
	// A staged decision identity repair changes the host identity, so it
	// finishes before the identity is read.
	resumeDecisionRepair(ctx, dataDir, store, log)
	// A call synced to this machine before it understood the reason for a
	// recommendation was stored without it; read it again from its entries.
	if n, err := store.BackfillDecisionRecommendWhy(ctx); err != nil {
		log.Warn("could not restore the reason on older decision calls", "restored", n, "err", err)
	} else if n > 0 {
		log.Info("restored the reason on older decision calls", "restored", n)
	}
	if _, err := store.BackfillDecisionStreams(ctx); err != nil {
		log.Warn("could not restore the stream of moved decision calls", "err", err)
	}
}

// moveWaitingDecisions catches up with manager changes made before waiting
// questions moved along.
func moveWaitingDecisions(ctx context.Context, store *sqlite.Store, hostID string, log *slog.Logger) {
	if n, err := store.MoveWaitingDecisions(ctx, hostID, time.Now()); err != nil {
		log.Warn("could not move waiting questions to their stream", "err", err)
	} else if n > 0 {
		log.Info("moved waiting questions to their stream", "moved", n)
	}
}

func wireForkExitInspection(sessMgr sessionLifecycle, lcStack *lifecycleStack) {
	// #114 effects 3+4: lifecycle verifies a hook-reported exit against the
	// supervisor before believing it, and delivery heals a stale exited state.
	// A runtime without the strict inspector simply leaves both unprobed.
	sessMgr.SetStaleExitClearer(lcStack.LCM)
	if insp, ok := sessMgr.RuntimeExactInspector(); ok {
		lcStack.LCM.SetExitInspector(insp)
	}
}

func startForkOverlapRadar(ctx context.Context, done <-chan struct{}, broadcaster *cdc.Broadcaster, sessionSvc *sessionsvc.Service) {
	go func() {
		defer sentryobs.RecoverBackground()
		select {
		case <-done:
		case <-ctx.Done():
			return
		}
		unsubscribe := broadcaster.Subscribe(func(event cdc.Event) {
			if event.Type != cdc.EventSessionCreated && event.Type != cdc.EventSessionUpdated {
				return
			}
			sessionSvc.SignalProjectOverlapRadarSession(domain.ProjectID(event.ProjectID))
		})
		defer unsubscribe()
		sessionSvc.RunProjectOverlapNoticeRadar(ctx)
	}()
}

func (a reportEvidenceArtifacts) Register(ctx context.Context, id domain.SessionID, reference string) error {
	return a.register(ctx, id, reference)
}

func (a reportEvidenceArtifacts) Unregister(ctx context.Context, id domain.SessionID, reference string) error {
	return a.unregister(ctx, id, reference)
}

func (m decisionMessenger) DeliverAsPerson(ctx context.Context, id domain.SessionID, message, deliveryID string, at time.Time) error {
	err := m.sessions.DeliverDecisionAnswer(ctx, id, message, deliveryID, at)
	if errors.Is(err, sessionmanager.ErrNotFound) || errors.Is(err, sessionmanager.ErrTerminated) || errors.Is(err, sessionmanager.ErrAgentExited) {
		return errors.Errorf("%w: %w", decisionsvc.ErrSessionEnded, err)
	}
	held, lookupErr := m.heldByOperation(ctx, id, message, deliveryID, err)
	// A failed read is never proof of busy.
	if lookupErr != nil {
		return errors.Join(err, lookupErr)
	}
	if held {
		return errors.Errorf("%w: %w", decisionsvc.ErrSessionBusy, err)
	}
	return err
}

type decisionSessionOperations interface {
	DecisionAnswerHeld(context.Context, domain.SessionID) (bool, error)
	DecisionAnswerUnsent(context.Context, domain.SessionID, string, string) (bool, error)
}

var _ decisionSessionOperations = (*sessionmanager.Manager)(nil)

var _ workersuggest.Planner = (*sessionmanager.Manager)(nil)

func (m decisionMessenger) heldByOperation(ctx context.Context, id domain.SessionID, message, deliveryID string, err error) (bool, error) {
	if errors.Is(err, sessionmanager.ErrOperationInProgress) || errors.Is(err, sessionmanager.ErrResumeInProgress) {
		return true, nil
	}
	timedOut := errors.Is(err, context.DeadlineExceeded)
	refused := timedOut || errors.Is(err, chatsvc.ErrNoController) || errors.Is(err, chatsvc.ErrControllerHandoff)
	if !refused || errors.Is(err, ports.ErrDeliveryUnconfirmed) {
		return false, nil
	}
	operations, ok := m.sessions.(decisionSessionOperations)
	if !ok {
		return false, nil
	}
	// The refusal can be the attempt's own deadline, so the lookups cannot share it.
	lookup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	held, lookupErr := operations.DecisionAnswerHeld(lookup, id)
	if lookupErr != nil || !held || !timedOut {
		return held, lookupErr
	}
	// A timeout can also come from the provider send itself.
	return operations.DecisionAnswerUnsent(lookup, id, message, deliveryID)
}

// Not ConfirmSessionChatTurn: a decision answer is recorded as authored by the person.
func (c chatLauncher) DecisionAnswerReceipt(ctx context.Context, id domain.SessionID, message, clientMessageID string) (bool, error) {
	return c.svc.ConfirmSessionChatTurn(ctx, id, message, clientMessageID, ports.MessageDeliveryOptions{AuthoredByUser: true})
}

// codexAccountRoots resolves a relocated AO home (for example ~/.ao symlinked
// to another directory) once here, because Codex credential storage rejects
// every symlinked ancestor and would otherwise block Codex launches for good.
// Symlinks below the state directory are still rejected.
func codexAccountRoots(stateDir string) (accounts, pending, staging string) {
	if resolved, err := filepath.EvalSymlinks(stateDir); err == nil {
		stateDir = resolved
	}
	base := filepath.Join(stateDir, "harnesses", "codex")
	return filepath.Join(base, "accounts"), filepath.Join(base, "pending-accounts"), filepath.Join(base, "switch-staging")
}

// newProviderLimits reads the limits of Agy, which keeps one sign-in per
// computer user and so has no saved accounts.
func newProviderLimits(cfg config.Config) *usagesvc.ProviderLimitsReader {
	return usagesvc.NewProviderLimitsReader(&agyagent.Quota{
		// Looked up on every check, so an agy installed or updated since
		// the daemon started is the one asked.
		Binary: agyagent.ResolveAgyBinary,
		Dir:    filepath.Join(cfg.DataDir, "agy-quota"),
		Env: func(ctx context.Context) map[string]string {
			return providerkeys.HoldBack(ctx, nil, cfg.DataDir, "agy")
		},
	})
}
