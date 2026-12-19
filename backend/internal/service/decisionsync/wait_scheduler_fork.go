package decisionsync

import (
	"context"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

type peerWaitState struct {
	mu             sync.Mutex
	peer           StoredPeer
	capability     int
	successes      uint64
	noProgress     *domain.DecisionWaitState
	recovered      *domain.DecisionWaitState
	recoveredLocal domain.DecisionWaitState
}

type decisionWaitRemote struct {
	Remote
	worker *peerWorker
}

func sameDecisionWaitLink(a, b StoredPeer) bool {
	return a.HostID == b.HostID && a.URL == b.URL && a.DeviceID == b.DeviceID && a.Token == b.Token
}

func (w *peerWorker) waitCapability() int {
	w.waitState.mu.Lock()
	defer w.waitState.mu.Unlock()
	return w.waitState.capability
}

func (w *peerWorker) setWaitCapability(protocol int) {
	w.waitState.mu.Lock()
	defer w.waitState.mu.Unlock()
	w.waitState.capability = protocol
}

func (w *peerWorker) waitSuccess() uint64 {
	w.waitState.mu.Lock()
	defer w.waitState.mu.Unlock()
	return w.waitState.successes
}

func (w *peerWorker) noteWaitSuccess() {
	w.waitState.mu.Lock()
	defer w.waitState.mu.Unlock()
	w.waitState.successes++
}

func (w *peerWorker) waitRemote(remote Remote) Remote {
	return &decisionWaitRemote{Remote: remote, worker: w}
}

func (r *decisionWaitRemote) Exchange(ctx context.Context, req ExchangeRequest) (ExchangeResponse, error) {
	w := r.worker
	if w.waitCapability() != 0 {
		return r.Remote.Exchange(ctx, req)
	}
	available, err := decisionWaitAvailable(ctx, w.s.deps.Engine.deps.Ledger)
	if err != nil {
		return ExchangeResponse{}, err
	}
	if !available {
		w.setWaitCapability(domain.DecisionSyncProtocol)
		return r.Remote.Exchange(ctx, req)
	}
	req.Protocol = domain.DecisionWaitProtocol
	resp, err := r.Remote.Exchange(ctx, req)
	if decisionWaitUnsupported(err) {
		w.setWaitCapability(domain.DecisionSyncProtocol)
		req.Protocol = domain.DecisionSyncProtocol
		return r.Remote.Exchange(ctx, req)
	}
	if err != nil {
		return ExchangeResponse{}, err
	}
	if err := validateExchangeResponse(req.Protocol, w.hostID, resp); err != nil {
		return ExchangeResponse{}, err
	}
	w.setWaitCapability(resp.Protocol)
	return resp, nil
}

func (w *peerWorker) waitVerifiedLoop(ctx context.Context) {
	var after *domain.DecisionWaitState
	var local domain.DecisionWaitState
	resetRetry, pages := false, 0
	for ctx.Err() == nil {
		peer, ok := w.s.deps.Links.Get(w.hostID)
		if !ok || !sameDecisionWaitLink(w.waitState.peer, peer) {
			return
		}
		store, ok := w.s.deps.Engine.deps.Ledger.(decisionWaitLedger)
		if !ok {
			return
		}
		readCtx, cancel := context.WithTimeout(ctx, waitValidationBudget)
		version, err := store.DecisionWaitVersion(readCtx)
		cancel()
		if err != nil || !version.Available {
			return
		}
		if after != nil && !sameWaitVersion(&local, &version.State) {
			after = nil
		}
		started := w.s.deps.Now()
		res, err := w.s.deps.Engine.waitVerified(ctx, w.hostID, w.s.deps.Remote(peer), after)
		if err != nil {
			if (errors.Is(err, ErrWaitHistoryReset) || errors.Is(err, ErrWaitStateInvalid)) && !resetRetry {
				after, resetRetry = nil, true
				continue
			}
			if errors.Is(err, ErrWaitNoProgress) {
				w.waitState.mu.Lock()
				first := !sameWaitVersion(w.waitState.noProgress, res.state)
				w.waitState.noProgress = cloneWaitState(res.state)
				w.waitState.mu.Unlock()
				if first {
					w.pokeDecisionWait()
				}
			}
			return
		}
		if res.legacy {
			w.setWaitCapability(domain.DecisionSyncProtocol)
			w.pokeDecisionWait()
			return
		}
		if after != nil && !sameWaitVersion(&local, &res.local) {
			if resetRetry {
				return
			}
			after, resetRetry = nil, true
			continue
		}
		resetRetry = false
		after, local = res.state, res.local
		if res.duplicate {
			w.waitState.mu.Lock()
			first := !sameWaitVersion(w.waitState.recovered, after) || !sameWaitVersion(&w.waitState.recoveredLocal, &local)
			w.waitState.recovered = &domain.DecisionWaitState{Epoch: after.Epoch, Revision: after.Revision}
			w.waitState.recoveredLocal = local
			w.waitState.mu.Unlock()
			if first {
				w.pokeDecisionWait()
			}
		}
		if res.result.More {
			pages++
			if pages >= maxWaitContinuationPages {
				if !w.restDecisionWait(ctx, time.Second) {
					return
				}
				pages = 0
			}
			continue
		}
		pages = 0
		if res.result.Empty && w.s.deps.Now().Sub(started) < quickEmptyWait {
			if !w.restDecisionWait(ctx, idleInterval) {
				return
			}
		}
	}
}

func (w *peerWorker) pokeDecisionWait() {
	select {
	case w.poke <- struct{}{}:
	default:
	}
}

func (w *peerWorker) restDecisionWait(ctx context.Context, duration time.Duration) bool {
	select {
	case <-ctx.Done():
		return false
	case <-w.s.deps.After(duration):
		return true
	}
}
