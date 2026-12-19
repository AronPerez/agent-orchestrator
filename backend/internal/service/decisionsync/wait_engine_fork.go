package decisionsync

import (
	"context"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type verifiedWaitResult struct {
	result    WaitResult
	state     *domain.DecisionWaitState
	local     domain.DecisionWaitState
	advanced  bool
	duplicate bool
	legacy    bool
}

func (e *Engine) waitVerified(ctx context.Context, peer string, remote Remote, after *domain.DecisionWaitState) (verifiedWaitResult, error) {
	store, ok := e.deps.Ledger.(decisionWaitLedger)
	if !ok {
		return verifiedWaitResult{}, ErrWaitUnavailable
	}
	heads, err := e.deps.Ledger.DecisionHeads(ctx)
	if err != nil {
		return verifiedWaitResult{}, err
	}
	resp, err := remote.Exchange(ctx, ExchangeRequest{
		WaitAfter: cloneWaitState(after), Protocol: domain.DecisionWaitProtocol,
		HostID: e.deps.HostID, MachineLabel: e.deps.MachineLabel(), Have: skipStopped(heads.Vector(), heads), Heads: heads, WaitSeconds: MaxWaitSeconds,
	})
	if err != nil {
		return verifiedWaitResult{}, err
	}
	if err := ctx.Err(); err != nil {
		return verifiedWaitResult{}, err
	}
	if err := validateExchangeResponse(domain.DecisionWaitProtocol, peer, resp); err != nil {
		return verifiedWaitResult{}, err
	}
	if resp.Protocol == domain.DecisionWaitProtocol && after != nil && !sameWaitVersion(after, resp.WaitState) {
		return verifiedWaitResult{}, ErrWaitHistoryReset
	}
	if len(resp.Entries) > domain.MaxDecisionSyncPageEntries {
		return verifiedWaitResult{}, ErrPageTooLarge
	}
	bytes := 0
	for _, entry := range resp.Entries {
		bytes += len(entry.Payload)
		if err := domain.ValidateDecisionSyncEntry(entry); err != nil {
			return verifiedWaitResult{}, err
		}
	}
	if bytes > domain.MaxDecisionSyncPageBytes {
		return verifiedWaitResult{}, ErrPageTooLarge
	}
	if _, err := e.deps.Ledger.CheckDecisionHeads(ctx, peer, resp.Heads, e.deps.Now()); err != nil {
		return verifiedWaitResult{}, err
	}
	var applied domain.DecisionApplyResult
	if len(resp.Entries) > 0 {
		applied, err = e.deps.Ledger.ApplyDecisionEntries(ctx, peer, resp.Entries, e.deps.Now())
		if err != nil {
			return verifiedWaitResult{}, err
		}
		if applied.Applied > 0 && e.deps.OnApplied != nil {
			e.deps.OnApplied(peer, applied)
		}
	}
	out := verifiedWaitResult{result: WaitResult{Pulled: applied.Applied, Empty: len(resp.Entries) == 0, More: resp.More || len(applied.Gaps) > 0}, legacy: resp.Protocol == domain.DecisionSyncProtocol}
	if out.legacy {
		return out, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, waitValidationBudget)
	defer cancel()
	before, err := store.DecisionWaitVersion(readCtx)
	if err != nil {
		return out, err
	}
	if !before.Available {
		return out, ErrWaitUnavailable
	}
	known, err := store.DecisionWaitKnown(readCtx, resp.Entries)
	if err != nil {
		return out, err
	}
	current, err := e.deps.Ledger.DecisionHeads(readCtx)
	if err != nil {
		return out, err
	}
	version, err := store.DecisionWaitVersion(readCtx)
	if err != nil {
		return out, err
	}
	if !version.Available || !sameWaitVersion(&before.State, &version.State) {
		return out, ErrWaitHistoryReset
	}
	out.local = version.State
	out.state = cloneWaitState(resp.WaitState)
	if after != nil {
		out.state = cloneWaitState(after)
	}
	if out.state.After == nil {
		out.state.After = map[string]domain.DecisionWaitCheckpoint{}
	}
	for origin, point := range out.state.After {
		if current[origin].Stopped || current[origin].Seq < point.Base {
			return out, ErrWaitHistoryReset
		}
		if current[origin].Seq >= point.Seq {
			delete(out.state.After, origin)
		}
	}
	for i, entry := range resp.Entries {
		if !known[i] || current[entry.Origin].Stopped || resp.Heads[entry.Origin].Stopped {
			return out, ErrWaitNoProgress
		}
		point, ok := out.state.After[entry.Origin]
		if !ok {
			point.Base, point.Seq = current[entry.Origin].Seq, current[entry.Origin].Seq
		}
		if entry.OriginSeq <= point.Seq {
			continue
		}
		if entry.OriginSeq != point.Seq+1 {
			return out, ErrWaitNoProgress
		}
		point.Seq, point.ID = entry.OriginSeq, entry.ID
		out.state.After[entry.Origin] = point
		out.advanced, out.duplicate = true, true
	}
	if err := validateWaitState(out.state); err != nil {
		return out, err
	}
	if len(applied.Gaps) > 0 || resp.More && !out.advanced && applied.Applied == 0 {
		return out, ErrWaitNoProgress
	}
	return out, nil
}
