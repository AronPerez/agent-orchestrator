package domain

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const (
	reportDeliveryPrefix  = `<ao-report-delivery id="`
	reportDeliveryFooter  = `<ao-report-delivery-end id="`
	sessionDeliveryPrefix = `<ao-session-delivery id="`
)

// pastedContentMarkup matches the wrapper Claude Code inserts when it collapses
// bursts of typed PTY input into paste blocks. Wrappers land at arbitrary byte
// offsets (mid-word, mid-id), so they are removed before ids are matched.
var pastedContentMarkup = regexp.MustCompile(`\n*</?pasted_content(?: id="[^"\n]*")?>\n*`)

var sessionSenderHeader = regexp.MustCompile(`^\[(from|via) [^\]\n]+\]`)

// WrapReportDelivery marks an AO-authored report batch so provider prompt
// hooks can correlate semantic acceptance with its durable delivery identity.
// The footer repeats the id so a delivery whose head a TUI dropped is still
// recognised as AO coordination (see CoordinationDeliveryID) and the sender can
// tell it from one that never arrived. It also carries a checksum of the body,
// because a TUI can cut the middle or tail out while leaving the head intact.
func WrapReportDelivery(id, message string) string {
	return fmt.Sprintf("%s%s\">\n%s\n</ao-report-delivery>\n%s%s\" sum=%q/>", reportDeliveryPrefix, id, message, reportDeliveryFooter, id, reportDeliverySum(message))
}

// reportDeliverySum ignores whitespace and paste wrappers: TUIs reflow both
// without losing content, while any dropped text changes the sum.
func reportDeliverySum(body string) string {
	sum := sha256.Sum256([]byte(strings.Join(strings.Fields(unwrapPastedContent(body)), "")))
	return hex.EncodeToString(sum[:8])
}

// ReportDeliveryID returns the durable identity from an AO report envelope.
// Only an intact envelope counts: its opening tag, its footer, and a body
// matching the footer checksum. A tail alone is not proof the whole batch
// arrived, and is indistinguishable from quoted text; a head with a cut body
// lost every report in the cut.
// Delivery ids are generated internally and deliberately restricted so a
// malformed prompt cannot manufacture markup or an unbounded correlation key.
func ReportDeliveryID(message string) (string, bool) {
	message = unwrapPastedContent(message)
	id, ok := deliveryID(message, reportDeliveryPrefix)
	if !ok || !reportDeliveryIntact(message, id) {
		return "", false
	}
	return id, true
}

// reportDeliveryIntact checks that a delivery opening with id ends with its
// footer and that the body between them matches the footer checksum.
func reportDeliveryIntact(message, id string) bool {
	message = strings.TrimSpace(message)
	i, footerID, sum := reportDeliveryFooterOf(message)
	start := len(reportDeliveryPrefix) + len(id) + len(`">`)
	if footerID != id || i < start {
		return false
	}
	body, ok := strings.CutSuffix(strings.TrimSpace(message[start:i]), "</ao-report-delivery>")
	return ok && sum == reportDeliverySum(body)
}

// reportDeliveryFooterOf parses the footer that ends message, returning its
// offset (-1 when absent), id, and body checksum.
func reportDeliveryFooterOf(message string) (int, string, string) {
	rest, ok := strings.CutSuffix(message, `"/>`)
	i := strings.LastIndex(rest, reportDeliveryFooter)
	if !ok || i < 0 {
		return -1, "", ""
	}
	id, sum, _ := strings.Cut(rest[i+len(reportDeliveryFooter):], `" sum="`)
	if !validDeliveryID(id) {
		return -1, "", ""
	}
	return i, id, sum
}

// ErrReportDeliveryTruncated reports that an awaited report envelope arrived
// without its head, so the target saw only part of the batch.
var ErrReportDeliveryTruncated = errors.New("report delivery arrived truncated")

// truncatedDeliverySuffix marks the coordination turn of a head-less delivery.
// It never equals the delivery id, so the batch is not acknowledged, but the
// sender awaiting that id can recognise it with TruncatedReportDeliveryTurnID.
const truncatedDeliverySuffix = ":truncated"

// TruncatedReportDeliveryTurnID is the coordination turn id recorded when the
// envelope for id arrives with its head dropped.
func TruncatedReportDeliveryTurnID(id string) string {
	return id + truncatedDeliverySuffix
}

// truncatedReportDeliveryID recognises an AO envelope whose head a TUI dropped:
// it ends with the closing tag and the id footer, and no opening tag for that id
// appears anywhere. Typed text that only ends like a footer stays the person's.
// A human quoting a whole delivery after their own text keeps the opening tag,
// so their prompt stays human.
func truncatedReportDeliveryID(message string) (string, bool) {
	message = strings.TrimSpace(unwrapPastedContent(message))
	i, id, _ := reportDeliveryFooterOf(message)
	if i < 0 || strings.Contains(message, reportDeliveryPrefix+id+`">`) ||
		!strings.HasSuffix(strings.TrimSpace(message[:i]), "</ao-report-delivery>") {
		return "", false
	}
	return id, true
}

func unwrapPastedContent(message string) string {
	if !strings.Contains(message, "pasted_content") {
		return message
	}
	return pastedContentMarkup.ReplaceAllString(message, "")
}

func deliveryID(message, prefix string) (string, bool) {
	message = strings.TrimSpace(message)
	if !strings.HasPrefix(message, prefix) {
		return "", false
	}
	rest := strings.TrimPrefix(message, prefix)
	end := strings.Index(rest, `">`)
	if end < 0 || !validDeliveryID(rest[:end]) {
		return "", false
	}
	return rest[:end], true
}

func validDeliveryID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') &&
			(r < '0' || r > '9') && r != ':' && r != '-' && r != '_' {
			return false
		}
	}
	return true
}

const (
	// MaxReportTextCharacters is the hard limit for free-form messages and structured notes.
	MaxReportTextCharacters = 1000
	// MaxReportNoteCharacters is what a stored note holds: a subagent's result, which AO writes itself.
	MaxReportNoteCharacters = 4000
	// MinReportWaitingFor is the shortest ao report --waiting --for.
	MinReportWaitingFor = time.Minute
	// MaxReportWaitingFor is the longest ao report --waiting --for.
	MaxReportWaitingFor = 24 * time.Hour
	// ReportBatchFallback is the fixed informational-report fallback deadline.
	ReportBatchFallback = time.Hour
	// ReportSettlementWindow is the upper bound a done report waits for other
	// workers of its project before its batch is delivered.
	ReportSettlementWindow = 5 * time.Minute
	// ReportEarlyFlushDebounce delays an early done-batch flush after the
	// newest done report or worker stop, so completions within seconds of each
	// other still land in one batch.
	ReportEarlyFlushDebounce = 15 * time.Second
	// SubagentFlushDebounce is the same for subagents' results, which AO files once each has settled.
	SubagentFlushDebounce = 2 * time.Second
	// WakeGatherWindow is how long a V2 wake nobody asked for waits, so events landing together go out as one.
	WakeGatherWindow = 20 * time.Second
)

// ReportState is an optional worker-originated coordination claim.
type ReportState string

// Supported report states.
const (
	ReportCheckpoint ReportState = "checkpoint"
	ReportNeedsInput ReportState = "needs_input"
	ReportStuck      ReportState = "stuck"
	ReportDone       ReportState = "done"
	// ReportWaiting says the worker's quiet spell is expected, such as CI running.
	// Its SettlementDeadline, when set, is when the wait was expected to end (ao report --waiting --for).
	ReportWaiting ReportState = "waiting"
	// ReportBlocked is Orchestrator V2's one state for a worker that has a question or cannot proceed.
	// It replaces needs_input and stuck in V2.
	ReportBlocked ReportState = "blocked"
	// ReportSilent is written by Orchestrator, never a worker: the worker's turn
	// ended mid-task without a report.
	ReportSilent ReportState = "silent"
)

// Valid reports whether s is a state a worker can report.
func (s ReportState) Valid() bool {
	switch s {
	case ReportCheckpoint, ReportNeedsInput, ReportStuck, ReportDone, ReportWaiting, ReportBlocked:
		return true
	default:
		return false
	}
}

// ReportReasonGather is the filter reason of a V2 report that wakes after the gather window.
const ReportReasonGather = "wakes after the gather window"

// Blocking reports whether s says the worker has a question or cannot proceed: V2's blocked, or V1's needs_input and stuck.
func (s ReportState) Blocking() bool {
	return s == ReportBlocked || s == ReportNeedsInput || s == ReportStuck
}

// AnswersFollowUp reports a state whose report, naming a follow-up with --follow-up, closes it:
// done or blocked (and V1's checkpoint, needs_input and stuck). A waiting report is not an answer.
func (s ReportState) AnswersFollowUp() bool {
	switch s {
	case ReportDone, ReportBlocked, ReportCheckpoint, ReportNeedsInput, ReportStuck:
		return true
	}
	return false
}

// ReportOutputKind identifies a durable output reference attached to a report.
type ReportOutputKind string

// Supported report output kinds.
const (
	ReportOutputArtifact   ReportOutputKind = "artifact"
	ReportOutputPRCreated  ReportOutputKind = "pr_created"
	ReportOutputPRReviewed ReportOutputKind = "pr_reviewed"
)

// Valid reports whether k is a supported output kind.
func (k ReportOutputKind) Valid() bool {
	switch k {
	case ReportOutputArtifact, ReportOutputPRCreated, ReportOutputPRReviewed:
		return true
	default:
		return false
	}
}

// ReportOutput is an ordered reference to work produced by a worker.
type ReportOutput struct {
	Kind      ReportOutputKind
	Reference string
	Label     string
}

// ReportDeliveryState is the durable outbox lifecycle of a report.
type ReportDeliveryState string

// Report delivery states.
const (
	ReportPending      ReportDeliveryState = "pending"
	ReportClaimed      ReportDeliveryState = "claimed"
	ReportAcknowledged ReportDeliveryState = "acknowledged"
	ReportFailed       ReportDeliveryState = "failed"
	ReportAbandoned    ReportDeliveryState = "abandoned"
)

// ReportVerificationState is the observed outcome of project-owned verify
// commands for one done report. An absent verification fact means the project
// had no configured verify commands for that report.
type ReportVerificationState string

const (
	// ReportVerificationPassed means every configured verify command completed successfully.
	ReportVerificationPassed ReportVerificationState = "passed"
	// ReportVerificationFailed means a configured verify command failed, timed out, or could not run.
	ReportVerificationFailed ReportVerificationState = "failed"
)

// Valid reports whether s is a persisted verification outcome.
func (s ReportVerificationState) Valid() bool {
	return s == ReportVerificationPassed || s == ReportVerificationFailed
}

// ReportVerification is the durable evidence fact attached to one done
// report. OutputTail is returned only to the worker that creates the report;
// the durable full bounded tail lives at Evidence.
type ReportVerification struct {
	State             ReportVerificationState
	Evidence          string
	StartedAt         time.Time
	CompletedAt       time.Time
	WorkspaceRevision string
	InteractionAt     time.Time
	OutputTail        string
}

// SessionDoneReport is the latest done report fact used by session read
// models. Its presence means the session reported done; Verification remains
// nil when that report had no configured verify commands.
type SessionDoneReport struct {
	ID           string
	Verification *ReportVerification
	// Superseded means another report of any state was created after this done
	// report, so its verification no longer describes the latest work claim.
	Superseded bool
}

// SessionWaitingOn is the session another one waits for, read from its own newest reports. It is never stored.
type SessionWaitingOn struct {
	SessionID SessionID `json:"sessionId"`
	ReportID  string    `json:"reportId"`
	Note      string    `json:"note"`
	Since     time.Time `json:"since"`
}

// SessionReportsTo is who gets the next report a session files, as delivery would decide now.
type SessionReportsTo struct {
	SessionID SessionID `json:"sessionId,omitempty" description:"Gets the next report this session files. Absent when nobody does and the report waits. A snapshot: delivery still tries, and may move on to the project's orchestrator. A worker that nobody started and that has no managerSessionId names the orchestrator here as well, though Orchestrator V2 is not woken by its reports; clients that show no manager for it must look at parentSessionId and managerSessionId."`
}

// Validate checks the persisted verification fields. OutputTail is ephemeral
// response data and is intentionally not part of the durable invariant.
func (v ReportVerification) Validate() error {
	if !v.State.Valid() || strings.TrimSpace(v.Evidence) == "" || v.StartedAt.IsZero() || v.CompletedAt.IsZero() || v.CompletedAt.Before(v.StartedAt) {
		return ErrInvalidReport
	}
	return nil
}

// ReportRecord is the durable report and outbox persistence shape. State and
// outputs are independent, and neither changes authoritative session state.
type ReportRecord struct {
	// MovedAt is when the report last went to a new manager; zero if never.
	MovedAt time.Time
	// FiledUnder is the worker's stored manager when TargetSessionID was worked
	// out. The store works it out again if the manager changed since; nil skips that.
	FiledUnder *SessionID

	// WaitingOnSessionID is the session a waiting report names with --on.
	WaitingOnSessionID SessionID

	ID        string
	SessionID SessionID
	ProjectID ProjectID
	// SessionDisplayName is resolved at delivery time for presentation. It is
	// intentionally not persisted with the durable report row.
	SessionDisplayName string
	// SessionHidden marks, at delivery time, a report from a hidden routine worker. Not persisted.
	SessionHidden bool
	// RoutineResult is, at delivery time, the text of a hidden routine worker's reported artifacts. Not persisted.
	RoutineResult      string
	State              ReportState
	Note               string
	Message            string
	Outputs            []ReportOutput
	CreatedAt          time.Time
	DeliveryState      ReportDeliveryState
	AvailableAt        time.Time
	SettlementDeadline time.Time
	RepeatCount        int64
	ClaimToken         string
	ClaimedAt          time.Time
	DeliveryAttempts   int64
	AcknowledgedAt     time.Time
	LastError          string
	DeliveryBatchID    string
	Verification       *ReportVerification
	TargetSessionID    SessionID
	DeliveredTurnID    string
	// FromSubagent is resolved at delivery time and not persisted.
	FromSubagent bool
	// FilterDecision is empty until the V2 wake filter decides.
	FilterDecision ReportFilterDecision
	FilterReason   string
	// FollowUpID is the conditional watch this report answers, sent with ao report --follow-up.
	FollowUpID string
	// WakeKey is the V2 wake that delivered the report.
	WakeKey string
}

// StallReportIDPrefix starts the ID of the alert the worker contract files for a worker that stayed idle after its nudge.
const StallReportIDPrefix = "rpt_contract_"

// IsStallAlert reports such an alert, which carries a message and no state.
func (r ReportRecord) IsStallAlert() bool { return strings.HasPrefix(r.ID, StallReportIDPrefix) }

// WaitingUntil is when a waiting report expected its wait to end, or zero when it named no duration.
func (r ReportRecord) WaitingUntil() time.Time {
	if r.State != ReportWaiting {
		return time.Time{}
	}
	return r.SettlementDeadline
}

// SubagentOutcome is one of a subagent's turns and the last thing it said in it.
type SubagentOutcome struct {
	TurnID       string
	State        TurnState
	ErrorMessage string
	FinalMessage string
	// FromUser is a turn that a person or a script asked for, not an agent.
	FromUser bool
}

// PendingInteraction is an approval or a question a chat waits on.
type PendingInteraction struct {
	ID      string
	Kind    ActivityKind
	Summary string
	Detail  json.RawMessage
}

// ReportFilterDecision is what the V2 wake filter did with a report.
type ReportFilterDecision string

// Filter decisions.
const (
	ReportFilterWake      ReportFilterDecision = "wake"
	ReportFilterRideAlong ReportFilterDecision = "ride_along"
	ReportFilterHold      ReportFilterDecision = "hold"
)

// ReportReasonUserStarted is why a report of a worker the user started themselves rides along
// on the orchestrator's next turn without waking it or reaching the user's digest.
const ReportReasonUserStarted = "the user started this task; rides along on the next turn"

// ReportReasonUserAsked is the same for a blocked report about what the user asked an orchestrator's worker themselves.
const ReportReasonUserAsked = "the user asked the worker for this themselves; rides along on the next turn"

// UserKnows reports a report that is between the user and its worker, so the orchestrator gets it as context only.
func (r ReportRecord) UserKnows() bool {
	return r.FilterReason == ReportReasonUserStarted || r.FilterReason == ReportReasonUserAsked
}

// ReportLane is the queue a report waits in.
type ReportLane struct {
	ProjectID ProjectID
	Target    SessionID
}

// Lane returns the report's queue.
func (r ReportRecord) Lane() ReportLane {
	return ReportLane{ProjectID: r.ProjectID, Target: r.TargetSessionID}
}

// ErrInvalidReport reports an invalid report or delivery transition input.
var ErrInvalidReport = errors.New("invalid report")

// Validate checks content, ownership, output, and delivery-state invariants.
func (r ReportRecord) Validate() error {
	if r.ID == "" || r.SessionID == "" || (r.ProjectID == "" && r.TargetSessionID == "") || r.CreatedAt.IsZero() || r.AvailableAt.IsZero() || r.RepeatCount < 1 {
		return ErrInvalidReport
	}
	contentState := r.State
	if contentState == ReportSilent {
		contentState = ReportCheckpoint
	}
	if err := validateReportContent(contentState, r.Note, r.Message, r.Outputs, MaxReportNoteCharacters); err != nil {
		return err
	}
	if r.State == ReportDone {
		if r.SettlementDeadline.IsZero() {
			return ErrInvalidReport
		}
	} else if !r.SettlementDeadline.IsZero() && r.State != ReportWaiting {
		return ErrInvalidReport
	}
	if r.WaitingOnSessionID != "" && r.State != ReportWaiting {
		return ErrInvalidReport
	}
	switch r.DeliveryState {
	case ReportPending:
		if r.ClaimToken != "" || !r.ClaimedAt.IsZero() || !r.AcknowledgedAt.IsZero() {
			return ErrInvalidReport
		}
	case ReportClaimed:
		if r.ClaimToken == "" || r.ClaimedAt.IsZero() || !r.AcknowledgedAt.IsZero() {
			return ErrInvalidReport
		}
	case ReportAcknowledged:
		if r.ClaimToken == "" || r.ClaimedAt.IsZero() || r.AcknowledgedAt.IsZero() {
			return ErrInvalidReport
		}
	case ReportFailed, ReportAbandoned:
		if r.ClaimToken != "" || !r.ClaimedAt.IsZero() || !r.AcknowledgedAt.IsZero() {
			return ErrInvalidReport
		}
	default:
		return ErrInvalidReport
	}
	if r.DeliveryAttempts < 0 {
		return ErrInvalidReport
	}
	if r.Verification != nil {
		if r.State != ReportDone || r.Verification.Validate() != nil {
			return ErrInvalidReport
		}
	}
	return nil
}

// ValidateReportContent checks the authoritative report payload contract.
func ValidateReportContent(state ReportState, note, message string, outputs []ReportOutput) error {
	return validateReportContent(state, note, message, outputs, MaxReportTextCharacters)
}

// ValidateRoutineReportContent checks a routine worker's report, whose done note carries its whole result.
func ValidateRoutineReportContent(state ReportState, note, message string, outputs []ReportOutput) error {
	if state != ReportDone {
		return ValidateReportContent(state, note, message, outputs)
	}
	return validateReportContent(state, note, message, outputs, MaxReportNoteCharacters)
}

func validateReportContent(state ReportState, note, message string, outputs []ReportOutput, maxNote int) error {
	if message != "" {
		if state != "" || note != "" || len(outputs) != 0 || strings.TrimSpace(message) == "" || utf8.RuneCountInString(message) > MaxReportTextCharacters {
			return ErrInvalidReport
		}
		return nil
	}
	if state == "" {
		if note != "" || len(outputs) == 0 {
			return ErrInvalidReport
		}
	} else if !state.Valid() || strings.TrimSpace(note) == "" || utf8.RuneCountInString(note) > maxNote {
		return ErrInvalidReport
	}
	for _, output := range outputs {
		if !output.Kind.Valid() || strings.TrimSpace(output.Reference) == "" {
			return ErrInvalidReport
		}
		if output.Kind == ReportOutputPRCreated || output.Kind == ReportOutputPRReviewed {
			if _, err := ParseChangeRequestURL(output.Reference); err != nil {
				return ErrInvalidReport
			}
		}
	}
	return nil
}

// WrapSessionDelivery preserves AO session-origin direction as coordination in
// terminal prompt hooks, without labeling it as a human prompt or worker report.
func WrapSessionDelivery(id, message string) string {
	return fmt.Sprintf("<ao-session-delivery id=%q>\n%s\n</ao-session-delivery>", id, message)
}

// SessionDeliveryID returns the identity from an AO session-delivery envelope.
func SessionDeliveryID(message string) (string, bool) {
	return deliveryID(unwrapPastedContent(message), sessionDeliveryPrefix)
}

// SessionDeliveryRequest returns a session's message from one intact delivery; AO's own notes name no sender.
// The message may hold the closing tag, or the opening tag, but not both: that is
// a second delivery or a quoted one, which a damaged prompt can imitate.
func SessionDeliveryRequest(message string) (string, bool) {
	message = strings.TrimSpace(message)
	id, ok := deliveryID(message, sessionDeliveryPrefix)
	if !ok {
		return "", false
	}
	body, opened := strings.CutPrefix(message, sessionDeliveryPrefix+id+`">`)
	body, closed := strings.CutSuffix(body, "</ao-session-delivery>")
	body = strings.TrimSpace(body)
	bothTags := strings.Contains(body, "</ao-session-delivery>") && strings.Contains(body, sessionDeliveryPrefix)
	if !opened || !closed || bothTags || !sessionSenderHeader.MatchString(body) {
		return "", false
	}
	return body, true
}

// CoordinationDeliveryID recognizes both durable reports and session sends.
// A report missing its head, body, or tail yields TruncatedReportDeliveryTurnID,
// never the delivery id itself, so it is coordination without acknowledging
// the batch.
func CoordinationDeliveryID(message string) (string, bool) {
	unwrapped := unwrapPastedContent(message)
	if id, ok := deliveryID(unwrapped, reportDeliveryPrefix); ok {
		if !reportDeliveryIntact(unwrapped, id) {
			return TruncatedReportDeliveryTurnID(id), true
		}
		return id, true
	}
	if id, ok := truncatedReportDeliveryID(message); ok {
		return TruncatedReportDeliveryTurnID(id), true
	}
	return SessionDeliveryID(message)
}

// IsCoordinationMessage reports a prompt AO wrote itself: a delivery, a handoff
// request, or a continuation kickoff. A report envelope followed by human text
// is not coordination. These stay in provider history but aren't
// the user's latest instruction.
func IsCoordinationMessage(message string) bool {
	message = strings.TrimSpace(message)
	unwrapped := strings.TrimSpace(unwrapPastedContent(message))
	if id, report := deliveryID(unwrapped, reportDeliveryPrefix); report {
		// A report envelope may share a prompt with a human instruction; only
		// an envelope that ends with its own footer is coordination. That
		// includes one whose middle a TUI cut (the checksum no longer matches),
		// which CoordinationDeliveryID records as truncated, but not one with
		// human text after the footer.
		_, footerID, _ := reportDeliveryFooterOf(unwrapped)
		return footerID == id
	}
	_, delivery := CoordinationDeliveryID(message)
	return delivery || strings.HasPrefix(message, "<ao-handoff-request") ||
		strings.HasPrefix(message, "AO transferred the previous agent's context in hidden system instructions.")
}
