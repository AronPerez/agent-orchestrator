package decisionsync

import (
	"context"
	"encoding/json"
	"time"
	"unicode/utf8"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const (
	maxWaitAcknowledgementBytes = 256 << 10
	waitValidationBudget        = time.Second
	maxWaitContinuationPages    = 8
)

var (
	// ErrWaitHistoryReset requests one retry from actual stored history.
	ErrWaitHistoryReset = errors.New("decision wait history changed")
	// ErrWaitStateInvalid rejects an invalid or oversized acknowledgement.
	ErrWaitStateInvalid = errors.New("invalid decision wait acknowledgement")
	// ErrWaitUnavailable refuses history suppression without exclusive ownership.
	ErrWaitUnavailable = errors.New("decision wait ownership unavailable")
	// ErrWaitProtocol rejects missing or unexpected exchange response versions.
	ErrWaitProtocol = errors.New("unexpected decision exchange protocol")
	// ErrWaitNoProgress stops an unverified or gapped waiting page.
	ErrWaitNoProgress = errors.New("decision wait made no verified progress")
)

type decisionWaitLedger interface {
	DecisionWaitVersion(context.Context) (domain.DecisionWaitSnapshot, error)
	DecisionWaitPage(context.Context, string, domain.DecisionVector, domain.DecisionHeads, *domain.DecisionWaitState, int, int, time.Time) (domain.DecisionWaitSnapshot, error)
	DecisionWaitKnown(context.Context, []domain.DecisionEntry) ([]bool, error)
}

func validateWaitState(state *domain.DecisionWaitState) error {
	if state == nil {
		return nil
	}
	if state.Epoch == "" || len(state.Epoch) > 64 || !utf8.ValidString(state.Epoch) || state.Revision < 0 || len(state.After) > domain.MaxDecisionSyncPageEntries {
		return ErrWaitStateInvalid
	}
	for origin, checkpoint := range state.After {
		if origin == "" || len(origin) > domain.MaxDecisionSyncIDLength || !utf8.ValidString(origin) || checkpoint.Base < 0 || checkpoint.Seq <= checkpoint.Base || checkpoint.ID == "" || len(checkpoint.ID) > domain.MaxDecisionSyncIDLength || !utf8.ValidString(checkpoint.ID) {
			return ErrWaitStateInvalid
		}
	}
	raw, err := json.Marshal(state)
	if err != nil || len(raw) > maxWaitAcknowledgementBytes {
		return ErrWaitStateInvalid
	}
	return nil
}

func cloneWaitState(state *domain.DecisionWaitState) *domain.DecisionWaitState {
	if state == nil {
		return nil
	}
	out := &domain.DecisionWaitState{Epoch: state.Epoch, Revision: state.Revision, After: map[string]domain.DecisionWaitCheckpoint{}}
	for origin, checkpoint := range state.After {
		out.After[origin] = checkpoint
	}
	return out
}

func sameWaitVersion(a, b *domain.DecisionWaitState) bool {
	return a != nil && b != nil && a.Epoch == b.Epoch && a.Revision == b.Revision
}

func decisionWaitAvailable(ctx context.Context, ledger Ledger) (bool, error) {
	store, ok := ledger.(decisionWaitLedger)
	if !ok {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, waitValidationBudget)
	defer cancel()
	version, err := store.DecisionWaitVersion(readCtx)
	return version.Available, err
}

func (s *Server) exchangeWaitV2(ctx context.Context, peer string, req ExchangeRequest) (ExchangeResponse, error) {
	if err := validateWaitState(req.WaitAfter); err != nil {
		return ExchangeResponse{}, err
	}
	store, ok := s.deps.Ledger.(decisionWaitLedger)
	if !ok {
		return ExchangeResponse{}, ErrWaitUnavailable
	}
	s.recordInbound(ctx, peer, req.MachineLabel, req.Protocol)
	wait := min(max(req.WaitSeconds, 0), MaxWaitSeconds)
	var timeout <-chan time.Time
	if wait > 0 {
		timeout = s.deps.After(time.Duration(wait) * time.Second)
	}
	timedOut := false
	for {
		if err := s.checkPeer(peer, req.HostID); err != nil {
			return ExchangeResponse{}, err
		}
		changed := s.changes()
		readCtx, cancel := context.WithTimeout(ctx, waitValidationBudget)
		var page domain.DecisionWaitSnapshot
		err := RunGuarded(readCtx, func() error {
			var err error
			page, err = store.DecisionWaitPage(readCtx, peer, req.Have, req.Heads, req.WaitAfter, s.deps.PageEntries, domain.MaxDecisionSyncPageBytes, s.deps.Now())
			return err
		})
		cancel()
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return ExchangeResponse{}, ctxErr
			}
			return ExchangeResponse{}, err
		}
		if !page.Available {
			return ExchangeResponse{}, ErrWaitUnavailable
		}
		if page.Reset {
			return ExchangeResponse{}, ErrWaitHistoryReset
		}
		resp := ExchangeResponse{
			WaitState: &page.State, Protocol: domain.DecisionWaitProtocol, HostID: s.deps.HostID, MachineLabel: s.deps.MachineLabel(),
			Entries: page.Entries, More: page.More, Have: page.Heads.Vector(), Heads: page.Heads, ServerTime: s.deps.Now(),
		}
		if wait == 0 || len(resp.Entries) > 0 || timedOut {
			if err := s.ValidateDecisionWait(ctx, resp.WaitState); err != nil {
				return ExchangeResponse{}, err
			}
			return resp, nil
		}
		select {
		case <-changed:
		case <-page.Invalidated:
		case <-timeout:
			timedOut = true
		case <-s.stop:
			return ExchangeResponse{}, ErrWaitUnavailable
		case <-ctx.Done():
			return ExchangeResponse{}, ctx.Err()
		}
	}
}

// ValidateDecisionWait checks ownership and revision again at the response boundary.
func (s *Server) ValidateDecisionWait(ctx context.Context, state *domain.DecisionWaitState) error {
	store, ok := s.deps.Ledger.(decisionWaitLedger)
	if !ok {
		return ErrWaitUnavailable
	}
	readCtx, cancel := context.WithTimeout(ctx, waitValidationBudget)
	defer cancel()
	version, err := store.DecisionWaitVersion(readCtx)
	if err != nil {
		return err
	}
	if !version.Available {
		return ErrWaitUnavailable
	}
	if !sameWaitVersion(state, &version.State) {
		return ErrWaitHistoryReset
	}
	return ctx.Err()
}

func (s *Server) disableDecisionWait() {
	if store, ok := s.deps.Ledger.(interface{ SetDecisionWaitAvailable(bool) }); ok {
		store.SetDecisionWaitAvailable(false)
	}
}
