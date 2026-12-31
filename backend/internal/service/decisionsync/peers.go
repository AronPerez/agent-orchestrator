package decisionsync

import (
	"context"
	"encoding/json"
	"net/url"
	"runtime"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// unlinkRevokeTimeout bounds the best-effort revoke on the peer.
const unlinkRevokeTimeout = 5 * time.Second

// Link errors. Their messages are safe to show: they never carry a
// credential, a token or text from the peer.
var (
	ErrLinkSelf          = errors.New("that address is this machine")
	ErrLinkHostChanged   = errors.New("that address now belongs to a different machine than expected")
	ErrPeerNotLinked     = errors.New("no linked machine has that host id")
	ErrPeerInboundOnly   = errors.New("that machine links to this one; turn off its link on that machine, or revoke its \"Decision sync from\" device on this one")
	ErrLinkCredentialBad = errors.New("the machine refused the credential")
	ErrLinkUnreachable   = errors.New("could not reach the machine")
	ErrLinkIncompatible  = errors.New("the machine needs a newer Orchestrator to sync decisions")
	ErrLinkFailed        = errors.New("could not link the machine")
	ErrLocalOnly         = errors.New("decision sync is unavailable while Local only is on")
)

// PeerStore is the status table the link manager keeps in step with the
// token file.
type PeerStore interface {
	StatusSource
	UpsertDecisionSyncPeer(context.Context, domain.DecisionSyncPeer) error
	GetDecisionSyncPeer(context.Context, string) (domain.DecisionSyncPeer, bool, error)
	DeleteDecisionSyncPeer(context.Context, string) (bool, error)
}

// PeerAPI is what linking asks of a peer over the network.
type PeerAPI interface {
	Identity(ctx context.Context, baseURL string) (string, error)
	MintToken(ctx context.Context, baseURL, expectedHostID, credential string, in MintRequest) (MintResult, error)
	RevokeOwnToken(ctx context.Context, peer StoredPeer) error
}

// IssuedCredentials is this machine's own record of the sync credentials it
// issued to other machines.
type IssuedCredentials interface {
	// RevokeDecisionSyncDevicesFor removes every decision sync credential
	// issued to hostID and returns how many it removed.
	RevokeDecisionSyncDevicesFor(ctx context.Context, hostID string) (int, error)
}

// PeersDeps configures the link manager.
type PeersDeps struct {
	Secrets   *PeerSecrets
	Store     PeerStore
	API       PeerAPI
	LocalOnly bool
	// Issued, when set, lets Unlink revoke the credentials this machine
	// issued to the other one, which stops a link that machine made here.
	Issued       IssuedCredentials
	HostID       string
	MachineLabel func() string
	Now          func() time.Time
	// OnChange runs after a link is added or removed.
	OnChange func()
	// Entries, when set, is scanned after a link for existing entries whose
	// text looks like a credential: they are about to be copied to the peer.
	Entries interface {
		ListDecisionEntriesAfter(context.Context, domain.DecisionVector, int, int) ([]domain.DecisionEntry, bool, error)
	}
}

// Peers links and unlinks machines. It holds each link's scoped token in the
// owner-only token file and its status in the store.
type Peers struct {
	deps PeersDeps
}

// NewPeers returns a link manager over deps.
func NewPeers(deps PeersDeps) *Peers {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.MachineLabel == nil {
		deps.MachineLabel = func() string { return deps.HostID }
	}
	return &Peers{deps: deps}
}

// LinkInput is what the person gives to link a machine. Credential is a full
// credential for that machine (its password, an account token or a device
// token). It is presented once to mint a scoped token and then dropped.
type LinkInput struct {
	URL            string
	ExpectedHostID string
	Label          string
	Credential     string
}

// SecretWarning names an existing entry that looks like it holds a
// credential: the call and the payload field, never the text.
type SecretWarning struct {
	CallID string
	Field  string
}

// Link probes the machine's identity, refuses this machine itself or a host id
// other than expected, asks the machine to mint a decision-sync token bound
// to this machine's host id, and stores only that token.
func (m *Peers) Link(ctx context.Context, in LinkInput) (PeerStatus, []SecretWarning, error) {
	if m.deps.LocalOnly {
		return PeerStatus{}, nil, ErrLocalOnly
	}
	base, err := NormalizePeerURL(in.URL)
	if err != nil {
		return PeerStatus{}, nil, err
	}
	hostID, err := m.deps.API.Identity(ctx, base)
	if err != nil {
		return PeerStatus{}, nil, linkError(err)
	}
	if hostID == m.deps.HostID {
		return PeerStatus{}, nil, ErrLinkSelf
	}
	if expected := strings.TrimSpace(in.ExpectedHostID); expected != "" && expected != hostID {
		return PeerStatus{}, nil, ErrLinkHostChanged
	}
	minted, err := m.deps.API.MintToken(ctx, base, hostID, in.Credential, MintRequest{
		Name: "Decision sync from " + m.deps.MachineLabel(), Platform: runtime.GOOS, ClientID: m.deps.HostID,
	})
	if err != nil {
		return PeerStatus{}, nil, linkError(err)
	}
	// An empty label is filled with the machine's own name on its first sync.
	label := strings.TrimSpace(in.Label)
	if existing, ok := m.deps.Secrets.Get(hostID); ok && label == "" {
		label = existing.Label
	}
	stored := StoredPeer{HostID: hostID, URL: base, Label: label, DeviceID: minted.DeviceID, Token: minted.Token}
	previous, hadPrevious := m.deps.Secrets.Get(hostID)
	// From here a failure undoes everything: the token file, the status row
	// and the token minted on the peer, so a failed link never syncs later.
	rollback := func() {
		undo := context.WithoutCancel(ctx)
		if hadPrevious {
			_ = m.deps.Secrets.Put(previous)
		} else {
			_, _, _ = m.deps.Secrets.Delete(hostID)
		}
		revokeCtx, cancel := context.WithTimeout(undo, unlinkRevokeTimeout)
		defer cancel()
		_ = m.deps.API.RevokeOwnToken(revokeCtx, stored)
	}
	if err := m.deps.Secrets.Put(stored); err != nil {
		rollback()
		return PeerStatus{}, nil, ErrLinkFailed
	}
	peer := domain.DecisionSyncPeer{
		HostID: hostID, Label: label, URL: base, Direction: domain.DecisionSyncOutbound,
		DeviceID: minted.DeviceID, CreatedAt: m.deps.Now(),
	}
	if err := m.deps.Store.UpsertDecisionSyncPeer(context.WithoutCancel(ctx), peer); err != nil {
		rollback()
		return PeerStatus{}, nil, ErrLinkFailed
	}
	if m.deps.OnChange != nil {
		m.deps.OnChange()
	}
	if peer.Label == "" {
		peer.Label = defaultPeerLabel(base)
	}
	var warnings []SecretWarning
	if m.deps.Entries != nil {
		// A scan failure must not undo a working link; it only loses the warning.
		warnings, _ = ScanSecretWarnings(ctx, m.deps.Entries)
	}
	return PeerStatus{DecisionSyncPeer: peer, State: PeerLinkedBehind}, warnings, nil
}

// ScanSecretWarnings pages through every entry and names each call field
// whose text looks like a credential, once per call and field.
func ScanSecretWarnings(ctx context.Context, entries interface {
	ListDecisionEntriesAfter(context.Context, domain.DecisionVector, int, int) ([]domain.DecisionEntry, bool, error)
}) ([]SecretWarning, error) {
	var out []SecretWarning
	seen := map[SecretWarning]bool{}
	have := domain.DecisionVector{}
	for {
		page, more, err := entries.ListDecisionEntriesAfter(ctx, have, domain.MaxDecisionSyncPageEntries, domain.MaxDecisionSyncPageBytes)
		if err != nil {
			return out, err
		}
		for _, e := range page {
			have[e.Origin] = e.OriginSeq
			var payload any
			if json.Unmarshal(e.Payload, &payload) != nil {
				continue
			}
			walkStrings(payload, "", func(field, text string) {
				if _, found := domain.FindDecisionSecret(text); found {
					w := SecretWarning{CallID: e.CallID, Field: field}
					if !seen[w] {
						seen[w] = true
						out = append(out, w)
					}
				}
			})
		}
		if !more || len(page) == 0 {
			return out, nil
		}
	}
}

func walkStrings(v any, path string, visit func(field, text string)) {
	switch t := v.(type) {
	case string:
		visit(path, t)
	case map[string]any:
		for key, child := range t {
			next := key
			if path != "" {
				next = path + "." + key
			}
			walkStrings(child, next, visit)
		}
	case []any:
		for _, child := range t {
			walkStrings(child, path, visit)
		}
	}
}

// Unlink stops syncing with a machine in both directions: it revokes every
// sync credential this machine issued to it (a link that machine made here,
// even one not used yet), removes the link's status row and token here, then
// asks the machine to revoke that token, giving up after a few seconds.
// Every entry stays on both machines.
func (m *Peers) Unlink(ctx context.Context, hostID string) error {
	stored, hadToken := m.deps.Secrets.Get(hostID)
	issued := 0
	if m.deps.Issued != nil {
		n, err := m.deps.Issued.RevokeDecisionSyncDevicesFor(ctx, hostID)
		if err != nil {
			return ErrLinkFailed
		}
		issued = n
	}
	if !hadToken && m.deps.Issued == nil {
		// A peer that only links to this machine holds a token this machine
		// issued; deleting its row here would leave that access in place.
		row, found, err := m.deps.Store.GetDecisionSyncPeer(ctx, hostID)
		if err != nil {
			return ErrLinkFailed
		}
		if found && row.Direction == domain.DecisionSyncInbound {
			return ErrPeerInboundOnly
		}
	}
	hadRow, err := m.deps.Store.DeleteDecisionSyncPeer(ctx, hostID)
	if err != nil {
		return ErrLinkFailed
	}
	if hadToken {
		if _, _, err := m.deps.Secrets.Delete(hostID); err != nil {
			return ErrLinkFailed
		}
	}
	if !hadToken && !hadRow && issued == 0 {
		return ErrPeerNotLinked
	}
	if m.deps.OnChange != nil {
		m.deps.OnChange()
	}
	revoke := hadToken
	if m.deps.LocalOnly {
		target, err := url.Parse(stored.URL)
		revoke = err == nil && (target.Scheme == "http" || target.Scheme == "https") && ownNetworkPeer(target.Hostname())
	}
	if revoke {
		revokeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), unlinkRevokeTimeout)
		defer cancel()
		_ = m.deps.API.RevokeOwnToken(revokeCtx, stored)
	}
	return nil
}

// List returns every peer with its derived state.
func (m *Peers) List(ctx context.Context) ([]PeerStatus, error) {
	status, err := ReadStatus(ctx, m.deps.Store, m.deps.HostID, m.deps.MachineLabel())
	if err != nil {
		return nil, err
	}
	return status.Peers, nil
}

// Linked returns every outbound link with its token, for the scheduler.
func (m *Peers) Linked() []StoredPeer {
	return m.deps.Secrets.List()
}

// Get returns one outbound link with its token.
func (m *Peers) Get(hostID string) (StoredPeer, bool) {
	return m.deps.Secrets.Get(hostID)
}

func defaultPeerLabel(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Hostname() == "" {
		return base
	}
	return u.Hostname()
}

// linkError turns a peer failure into a fixed, credential-free error.
func linkError(err error) error {
	switch ErrorCode(err) {
	case ErrorUnauthorized, ErrorRevoked:
		return ErrLinkCredentialBad
	case ErrorUnreachable:
		return ErrLinkUnreachable
	case ErrorIncompatible:
		return ErrLinkIncompatible
	case ErrorIdentityChanged:
		return ErrLinkHostChanged
	default:
		return ErrLinkFailed
	}
}

// PeerService is the peer routes' surface: the link manager plus on-demand
// sync from the scheduler.
type PeerService struct {
	*Peers
	*Scheduler
}

// SyncNow runs an on-demand exchange unless Local only disabled the scheduler.
func (s PeerService) SyncNow(ctx context.Context, hostID string) ([]SyncResult, error) {
	if s.Scheduler == nil {
		return nil, ErrLocalOnly
	}
	return s.Scheduler.SyncNow(ctx, hostID)
}
