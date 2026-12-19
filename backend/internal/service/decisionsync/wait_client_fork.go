package decisionsync

import (
	"net/http"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

func validateExchangeResponse(protocol int, peer string, resp ExchangeResponse) error {
	if resp.HostID != peer {
		return ErrPeerIdentityChanged
	}
	if resp.Protocol != domain.DecisionSyncProtocol && (protocol != domain.DecisionWaitProtocol || resp.Protocol != domain.DecisionWaitProtocol) {
		return ErrWaitProtocol
	}
	if resp.Protocol == domain.DecisionWaitProtocol {
		if len(resp.Entries) > domain.MaxDecisionSyncPageEntries {
			return ErrPageTooLarge
		}
		bytes := 0
		for _, entry := range resp.Entries {
			bytes += len(entry.Payload)
		}
		if bytes > domain.MaxDecisionSyncPageBytes {
			return ErrPageTooLarge
		}
		if resp.WaitState == nil || len(resp.WaitState.After) != 0 {
			return ErrWaitStateInvalid
		}
		return validateWaitState(resp.WaitState)
	}
	return nil
}

func decisionWaitRemoteError(err error) error {
	var remote *RemoteError
	if !errors.As(err, &remote) {
		return err
	}
	switch {
	case remote.Status == http.StatusConflict && remote.APICode == "DECISION_SYNC_WAIT_RESET":
		return ErrWaitHistoryReset
	case remote.Status == http.StatusBadRequest && remote.APICode == "DECISION_SYNC_WAIT_INVALID":
		return ErrWaitStateInvalid
	case remote.Status == http.StatusServiceUnavailable && remote.APICode == "DECISION_SYNC_WAIT_UNAVAILABLE":
		return ErrWaitUnavailable
	default:
		return err
	}
}

func decisionWaitUnsupported(err error) bool {
	var remote *RemoteError
	return errors.As(err, &remote) && remote.Status == http.StatusBadRequest && remote.APICode == "DECISION_SYNC_UNSUPPORTED_PROTOCOL"
}
