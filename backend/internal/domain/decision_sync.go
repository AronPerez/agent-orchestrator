package domain

import (
	"bytes"
	"encoding/json"
	"regexp"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// Limits for decision ledger replication between machines.
const (
	// DecisionSyncProtocol is the version of the sync exchange this build speaks.
	DecisionSyncProtocol = 1
	// MaxDecisionSyncPayloadBytes caps one received entry's payload.
	MaxDecisionSyncPayloadBytes = 64 << 10
	// MaxDecisionSyncPageEntries caps the entries in one exchanged page.
	MaxDecisionSyncPageEntries = 500
	// MaxDecisionSyncPageBytes caps the payload bytes in one exchanged page.
	// A page always holds at least one entry, whatever its size.
	MaxDecisionSyncPageBytes = 1 << 20
	// MaxDecisionSyncIDLength caps every identity field of a received entry.
	MaxDecisionSyncIDLength = 128
)

// DecisionVector maps an origin host id to the highest origin_seq held for it.
// Because apply refuses gaps, the highest held is also the contiguous prefix.
type DecisionVector map[string]int64

// Covers reports whether v holds at least everything other holds, origin by
// origin. An origin absent from v counts as 0.
func (v DecisionVector) Covers(other DecisionVector) bool {
	for origin, seq := range other {
		if v[origin] < seq {
			return false
		}
	}
	return true
}

// Clone returns an independent copy of v.
func (v DecisionVector) Clone() DecisionVector {
	out := make(DecisionVector, len(v))
	for origin, seq := range v {
		out[origin] = seq
	}
	return out
}

// Equal reports whether v and other hold the same sequences, treating an
// absent origin as 0.
func (v DecisionVector) Equal(other DecisionVector) bool {
	return v.Covers(other) && other.Covers(v)
}

var decisionSyncKindPattern = regexp.MustCompile(`^[a-z][a-z_]{0,31}$`)

// ValidateDecisionSyncEntry checks a received entry's shape and size only. It
// never looks inside the payload beyond requiring a JSON object, so entry kinds
// and payload fields from newer machines are stored and relayed unchanged.
func ValidateDecisionSyncEntry(e DecisionEntry) error {
	for _, f := range []struct {
		name, value string
		required    bool
	}{
		{"id", e.ID, true},
		{"origin", e.Origin, true},
		{"call id", e.CallID, true},
		{"kind", string(e.Kind), true},
		{"author kind", string(e.AuthorKind), true},
		{"author surface", string(e.AuthorSurface), false},
		{"author session", string(e.AuthorSession), false},
	} {
		if err := validateDecisionSyncField(f.name, f.value, f.required); err != nil {
			return err
		}
	}
	if !decisionSyncKindPattern.MatchString(string(e.Kind)) {
		return errors.Errorf("%w: kind %q is not a lowercase identifier", ErrDecisionEntryInvalid, e.Kind)
	}
	if !decisionSyncKindPattern.MatchString(string(e.AuthorKind)) {
		return errors.Errorf("%w: author kind %q is not a lowercase identifier", ErrDecisionEntryInvalid, e.AuthorKind)
	}
	if e.OriginSeq < 1 {
		return errors.Errorf("%w: origin sequence %d is below 1", ErrDecisionEntryInvalid, e.OriginSeq)
	}
	if e.Stamp.WallMS <= 0 || e.Stamp.Counter < 0 {
		return errors.Errorf("%w: stamp %d/%d is out of range", ErrDecisionEntryInvalid, e.Stamp.WallMS, e.Stamp.Counter)
	}
	if e.WrittenAt.IsZero() {
		return errors.Errorf("%w: written-at is missing", ErrDecisionEntryInvalid)
	}
	if len(e.Payload) > MaxDecisionSyncPayloadBytes {
		return errors.Errorf("%w: payload is %d bytes, over %d", ErrDecisionEntryInvalid, len(e.Payload), MaxDecisionSyncPayloadBytes)
	}
	// Invalid UTF-8 would not survive a JSON round trip byte-for-byte, so it is
	// refused here rather than drifting on the next relay.
	if !utf8.Valid(e.Payload) || !json.Valid(e.Payload) {
		return errors.Errorf("%w: payload is not valid JSON", ErrDecisionEntryInvalid)
	}
	if trimmed := bytes.TrimLeft(e.Payload, " \t\r\n"); len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.Errorf("%w: payload is not a JSON object", ErrDecisionEntryInvalid)
	}
	return nil
}

func validateDecisionSyncField(name, value string, required bool) error {
	if value == "" {
		if required {
			return errors.Errorf("%w: %s is missing", ErrDecisionEntryInvalid, name)
		}
		return nil
	}
	if len(value) > MaxDecisionSyncIDLength {
		return errors.Errorf("%w: %s is %d bytes, over %d", ErrDecisionEntryInvalid, name, len(value), MaxDecisionSyncIDLength)
	}
	if !utf8.ValidString(value) {
		return errors.Errorf("%w: %s is not valid UTF-8", ErrDecisionEntryInvalid, name)
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return errors.Errorf("%w: %s contains a control character", ErrDecisionEntryInvalid, name)
		}
	}
	return nil
}

// SameDecisionEntry reports whether a and b are the same stored entry: every
// column equal, the payload byte-for-byte, and WrittenAt the same instant.
func SameDecisionEntry(a, b DecisionEntry) bool {
	return a.ID == b.ID &&
		a.Origin == b.Origin &&
		a.OriginSeq == b.OriginSeq &&
		a.Stamp == b.Stamp &&
		a.CallID == b.CallID &&
		a.Kind == b.Kind &&
		bytes.Equal(a.Payload, b.Payload) &&
		a.WrittenAt.Equal(b.WrittenAt) &&
		a.AuthorKind == b.AuthorKind &&
		a.AuthorSurface == b.AuthorSurface &&
		a.AuthorSession == b.AuthorSession
}

// DecisionSyncGap reports a received entry whose sequence did not follow the
// highest held for its origin. Nothing past the gap was stored.
type DecisionSyncGap struct {
	Origin string
	Have   int64
	Got    int64
}

// DecisionSyncConflict records two different entries claiming one identity:
// the same id with different contents, or the same origin and sequence with
// another id. The origin stops syncing past OriginSeq on this machine.
type DecisionSyncConflict struct {
	Origin        string
	OriginSeq     int64
	LocalEntryID  string
	RemoteEntryID string
	PeerHostID    string
	DetectedAt    time.Time
}

// DecisionApplyResult is what applying one batch of received entries did.
type DecisionApplyResult struct {
	Applied    int
	Duplicates int
	Gaps       []DecisionSyncGap
	Conflicts  []DecisionSyncConflict
	// Calls are the recomputed calls, one per affected call id that has a
	// raised or decided entry, in call id order.
	Calls []DecisionCall
}

// DecisionHead is the newest entry a ledger holds for one origin. Exchanges
// carry heads so each side can compare the other's newest entry with its own
// entry at that sequence: a different id there is a forked origin, which a
// sequence-only vector cannot see.
type DecisionHead struct {
	Seq       int64
	ID        string
	WrittenAt time.Time
	// Stopped is true when this ledger recorded a conflict for the origin. It
	// neither applies nor serves that origin past the conflict, so the other
	// side should not send it.
	Stopped bool
}

// DecisionHeads maps an origin host id to its head on one ledger.
type DecisionHeads map[string]DecisionHead

// Vector returns the highest sequence held for every origin in h.
func (h DecisionHeads) Vector() DecisionVector {
	v := make(DecisionVector, len(h))
	for origin, head := range h {
		v[origin] = head.Seq
	}
	return v
}

// Stopped returns the origins h marks as stopped.
func (h DecisionHeads) Stopped() []string {
	var out []string
	for origin, head := range h {
		if head.Stopped {
			out = append(out, origin)
		}
	}
	return out
}

// DecisionSyncDirection says which side configured a sync link.
type DecisionSyncDirection string

// DecisionSyncOutbound is a link this machine initiates; DecisionSyncInbound a
// peer that initiates exchanges with this machine and is not linked from here.
const (
	DecisionSyncOutbound DecisionSyncDirection = "outbound"
	DecisionSyncInbound  DecisionSyncDirection = "inbound"
)

// DecisionSyncPeer is the operational status of one machine this one syncs
// with. It holds no secrets; bearer tokens live outside the database.
type DecisionSyncPeer struct {
	HostID        string
	Label         string
	URL           string
	Direction     DecisionSyncDirection
	DeviceID      string
	CreatedAt     time.Time
	LastAttemptAt time.Time
	LastSuccessAt time.Time
	// LastErrorCode is empty after a successful exchange.
	LastErrorCode string
	InSync        bool
	PeerVector    DecisionVector
	ClockAheadMS  int64
	PeerProtocol  int
}

// DecisionSyncAttempt is the result of one exchange with a peer, as recorded
// in its status row. An empty ErrorCode is a success.
type DecisionSyncAttempt struct {
	At           time.Time
	ErrorCode    string
	InSync       bool
	PeerLabel    string
	PeerVector   DecisionVector
	ClockAheadMS int64
	PeerProtocol int
}
