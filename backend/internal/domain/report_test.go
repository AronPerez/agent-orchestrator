package domain

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestReportVerificationValidation(t *testing.T) {
	started := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	base := ReportRecord{
		ID: "rpt_1", SessionID: "worker", ProjectID: "ao", State: ReportDone, Note: "done",
		CreatedAt: started, DeliveryState: ReportPending, AvailableAt: started.Add(5 * time.Minute),
		SettlementDeadline: started.Add(5 * time.Minute), RepeatCount: 1,
	}
	for _, state := range []ReportVerificationState{ReportVerificationPassed, ReportVerificationFailed} {
		report := base
		report.Verification = &ReportVerification{
			State: state, Evidence: "verification/rpt_1.txt",
			StartedAt: started, CompletedAt: started.Add(time.Second),
			WorkspaceRevision: "head-1", InteractionAt: started.Add(-time.Minute),
		}
		if err := report.Validate(); err != nil {
			t.Fatalf("%s verification rejected: %v", state, err)
		}
	}

	invalid := base
	invalid.Verification = &ReportVerification{State: ReportVerificationPassed, Evidence: "verification/rpt_1.txt", StartedAt: started}
	if err := invalid.Validate(); err == nil {
		t.Fatal("verification without completion time was accepted")
	}
	invalid = base
	invalid.State = ReportCheckpoint
	invalid.SettlementDeadline = time.Time{}
	invalid.Verification = &ReportVerification{State: ReportVerificationFailed, Evidence: "verification/rpt_1.txt", StartedAt: started, CompletedAt: started}
	if err := invalid.Validate(); err == nil {
		t.Fatal("non-done report with verification was accepted")
	}
}

func TestReportDeliveryEnvelopeRoundTrip(t *testing.T) {
	message := WrapReportDelivery("report-batch:abc_123", "Reports since your previous turn:\ncomplete")
	if got, ok := ReportDeliveryID(message); !ok || got != "report-batch:abc_123" {
		t.Fatalf("ReportDeliveryID() = %q, %v", got, ok)
	}
	for _, invalid := range []string{
		`<ao-report-delivery id="bad value">x`,
		`<ao-report-delivery id="bad\"value">x`,
		"ordinary prompt",
	} {
		if got, ok := ReportDeliveryID(invalid); ok {
			t.Fatalf("ReportDeliveryID(%q) = %q, true", invalid, got)
		}
	}
}

// Claude Code can drop the head of a large typed delivery or wrap arbitrary
// slices of it in <pasted_content> blocks. A paste-wrapped envelope is still
// complete and is acknowledged; a head-less one must not be, because the
// reports in the lost head never reached the orchestrator.
func TestReportDeliveryIDSurvivesTUIInputMangling(t *testing.T) {
	const id = "report-batch:rpt_92472097-ef55-4e90-81dd-92b5b443f178"
	message := WrapReportDelivery(id, "Reports since your previous turn:\n"+strings.Repeat("[checkpoint] worker detail\n", 200))
	wrap := func(s string) string {
		return "<pasted_content id=\"8437\">\n" + s + "\n</pasted_content id=\"8437\">\n\n\n"
	}
	footer := strings.LastIndex(message, "<ao-report-delivery-end")
	for name, observed := range map[string]string{
		"head paste wrapped":        wrap(message[:1536]) + message[1536:],
		"opening id split by paste": message[:30] + "\n\n" + wrap(message[30:]),
		"whole message pasted":      wrap(message),
	} {
		if got, ok := ReportDeliveryID(observed); !ok || got != id {
			t.Errorf("%s: ReportDeliveryID() = %q, %v", name, got, ok)
		}
		if got, ok := CoordinationDeliveryID(observed); !ok || got != id {
			t.Errorf("%s: CoordinationDeliveryID() = %q, %v", name, got, ok)
		}
	}
	for name, observed := range map[string]string{
		"head truncated":              message[1081:],
		"head truncated, tail pasted": message[1081:2000] + "\n\n" + wrap(message[2000:]),
		"footer id split by paste":    message[1081:footer+40] + "\n\n" + wrap(message[footer+40:]),
	} {
		if got, ok := ReportDeliveryID(observed); ok {
			t.Errorf("%s: head-less delivery acknowledged as %q", name, got)
		}
		// Still AO coordination, under a turn id that never acknowledges the batch.
		if got, ok := CoordinationDeliveryID(observed); !ok || got != TruncatedReportDeliveryTurnID(id) || got == id {
			t.Errorf("%s: CoordinationDeliveryID() = %q, %v", name, got, ok)
		}
	}
	for name, observed := range map[string]string{
		// A human quoting a delivery for diagnosis keeps their instruction.
		"human quote":           "Please explain this failure:\n" + WrapReportDelivery("report-batch:abc123", "worker failed"),
		"footer not at end":     message[1081:] + "\nthanks",
		"footer cut":            message[1081 : len(message)-3],
		"markup in footer id":   `tail <ao-report-delivery-end id="abc">junk"/>`,
		"empty footer id":       `tail <ao-report-delivery-end id=""/>`,
		"footer prefix overlap": `<ao-report-delivery-end id="/>`,
	} {
		if got, ok := CoordinationDeliveryID(observed); ok {
			t.Errorf("%s: classified as coordination %q", name, got)
		}
	}
}

// A TUI can also cut the middle or tail out of a delivery and keep its head
// (report-batch:rpt_7cf9cdf4: report 1, the start of report 2 and the tail of
// report 9 arrived, and all 9 were acknowledged). The opening tag alone must
// not acknowledge the batch; the footer checksum proves the body arrived.
func TestReportDeliveryIDRejectsHeadIntactCuts(t *testing.T) {
	const id = "report-batch:rpt_7cf9cdf4-2cc4-4798-a780-57156207836b"
	var body strings.Builder
	body.WriteString("Reports since your previous turn:")
	for i := 1; i <= 9; i++ {
		fmt.Fprintf(&body, "\n\n[done] [worker-%d](ao://sessions/p/w%d)\n%s", i, i, strings.Repeat(fmt.Sprintf("report %d detail ", i), 20))
	}
	message := WrapReportDelivery(id, body.String())
	wrap := func(s string) string {
		return "<pasted_content id=\"8437\">\n" + s + "\n</pasted_content id=\"8437\">\n\n\n"
	}
	report2 := strings.Index(message, "[worker-2]")
	report9 := strings.Index(message, "[worker-9]")
	footer := strings.LastIndex(message, "<ao-report-delivery-end")

	// Whitespace reflow and paste wrappers lose nothing, so the batch is intact.
	for name, observed := range map[string]string{
		"intact":             message,
		"whitespace reflow":  strings.ReplaceAll(strings.ReplaceAll(message, "\n\n", "\n"), " detail", "\tdetail"),
		"body paste wrapped": message[:report2] + wrap(message[report2:report9]) + message[report9:],
	} {
		if got, ok := CoordinationDeliveryID(observed); !ok || got != id {
			t.Errorf("%s: CoordinationDeliveryID() = %q, %v", name, got, ok)
		}
	}

	for name, observed := range map[string]string{
		"middle cut":            message[:report2+40] + message[report9+300:],
		"tail cut":              message[:report9+100],
		"tail cut in footer":    message[:footer+40],
		"one character cut":     message[:report2] + message[report2+1:],
		"middle cut, pasted":    wrap(message[:report2+40]) + message[report9+300:],
		"middle and footer cut": message[:report2+40] + message[report9+300:footer+40],
		"footer from other id":  message[:footer] + `<ao-report-delivery-end id="report-batch:other" sum="00"/>`,
	} {
		if got, ok := ReportDeliveryID(observed); ok {
			t.Errorf("%s: cut delivery acknowledged as %q", name, got)
		}
		// Still AO coordination, under the turn id that triggers recovery.
		if got, ok := CoordinationDeliveryID(observed); !ok || got != TruncatedReportDeliveryTurnID(id) {
			t.Errorf("%s: CoordinationDeliveryID() = %q, %v", name, got, ok)
		}
	}

	// Head and middle both cut: the head-less path still recovers it.
	if got, ok := CoordinationDeliveryID(message[report2:report2+200] + message[report9:]); !ok || got != TruncatedReportDeliveryTurnID(id) {
		t.Errorf("head and middle cut: CoordinationDeliveryID() = %q, %v", got, ok)
	}
}

func TestSessionDeliveryID(t *testing.T) {
	message := WrapSessionDelivery("session-send:abc123", "orchestrator direction")
	if got, ok := SessionDeliveryID(message); !ok || got != "session-send:abc123" {
		t.Fatalf("SessionDeliveryID() = %q, %v", got, ok)
	}
	if _, ok := SessionDeliveryID(WrapReportDelivery("report-batch:abc123", "report")); ok {
		t.Fatal("SessionDeliveryID() recognized a report delivery")
	}
}

func TestSessionDeliveryRequest(t *testing.T) {
	const closing = "</ao-session-delivery>"
	const opening = `<ao-session-delivery id="session-send:2">`
	wrap := func(text string) string { return WrapSessionDelivery("session-send:1", text) }

	recorded := map[string]string{
		"plain":                     "[from repo-2] add a retry",
		"closing tag in the text":   "[from repo-2] the log ends " + closing + " and then stops",
		"closing tag several times": "[from repo-2] " + closing + "\n" + closing + "\nthen " + closing,
		"ends with the closing tag": "[from repo-2] explain " + closing,
		"opening tag only":          "[from repo-2] what writes " + opening + " lines?",
		"from another machine":      "[via repo-2 on studio] drop " + closing,
		"closing tag in quotes":     "[from repo-2] \"" + closing + "\" is what closes it",
	}
	for name, text := range recorded {
		if got, ok := SessionDeliveryRequest(wrap(text)); !ok || got != text {
			t.Errorf("%s: SessionDeliveryRequest() = %q, %v; want the sender's text", name, got, ok)
		}
	}

	whole := wrap("[from repo-2] one")
	refused := map[string]string{
		"two deliveries":                         whole + "\n" + WrapSessionDelivery("session-send:2", "[from repo-3] two"),
		"two deliveries with nothing between":    whole + WrapSessionDelivery("session-send:2", "[from repo-3] two"),
		"two deliveries, tag in the second":      whole + "\n" + WrapSessionDelivery("session-send:2", "[from repo-3] two "+closing),
		"a quoted delivery":                      wrap("[from repo-2] look:\n" + WrapSessionDelivery("session-send:2", "[from repo-3] old")),
		"a quoted delivery with words after it":  wrap("[from repo-2] look:\n" + WrapSessionDelivery("session-send:2", "[from repo-3] old") + "\nwhy?"),
		"text after a delivery":                  whole + "\nand also this",
		"text before a delivery":                 "and also this\n" + whole,
		"tail cut off":                           strings.TrimSuffix(wrap("[from repo-2] read the importer"), "\n"+closing),
		"head cut off":                           wrap("[from repo-2] see " + closing + " and more")[20:],
		"Orchestrator's note":                    wrap("Your pull request is merged."),
		"Orchestrator's note that names the tag": wrap("The log shows " + closing),
	}
	for name, message := range refused {
		if got, ok := SessionDeliveryRequest(message); ok {
			t.Errorf("%s: SessionDeliveryRequest() = %q, want nothing", name, got)
		}
	}
}

func TestValidateReportContent(t *testing.T) {
	pr := "https://github.com/owner/repo/pull/42"
	tests := []struct {
		name          string
		state         ReportState
		note, message string
		outputs       []ReportOutput
		wantErr       bool
	}{
		{name: "free form", message: strings.Repeat("界", 1000)},
		{name: "output only", outputs: []ReportOutput{{Kind: ReportOutputArtifact, Reference: "opaque://anything"}, {Kind: ReportOutputPRCreated, Reference: pr}, {Kind: ReportOutputPRReviewed, Reference: pr}}},
		{name: "state only", state: ReportCheckpoint, note: "checkpoint"},
		{name: "state and outputs", state: ReportDone, note: "finished", outputs: []ReportOutput{{Kind: ReportOutputArtifact, Reference: "result"}}},
		{name: "empty", wantErr: true},
		{name: "message with output", message: "message", outputs: []ReportOutput{{Kind: ReportOutputArtifact, Reference: "result"}}, wantErr: true},
		{name: "note without state", note: "note", outputs: []ReportOutput{{Kind: ReportOutputArtifact, Reference: "result"}}, wantErr: true},
		{name: "state missing note", state: ReportDone, wantErr: true},
		{name: "unknown state", state: "working", note: "note", wantErr: true},
		{name: "waiting", state: ReportWaiting, note: "CI running"},
		{name: "silent is Orchestrator's own", state: ReportSilent, note: "stopped", wantErr: true},
		{name: "long message", message: strings.Repeat("x", 1001), wantErr: true},
		{name: "long note", state: ReportStuck, note: strings.Repeat("x", 1001), wantErr: true},
		{name: "empty artifact", outputs: []ReportOutput{{Kind: ReportOutputArtifact}}, wantErr: true},
		{name: "invalid created PR", outputs: []ReportOutput{{Kind: ReportOutputPRCreated, Reference: "https://example.com/o/r/pull/1"}}, wantErr: true},
		{name: "invalid reviewed PR", outputs: []ReportOutput{{Kind: ReportOutputPRReviewed, Reference: "git://github.com/o/r/pull/1"}}, wantErr: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateReportContent(tc.state, tc.note, tc.message, tc.outputs)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v wantErr=%v", err, tc.wantErr)
			}
		})
	}
}

func TestReportRecordValidatesSettlementDeadline(t *testing.T) {
	now := time.Date(2026, 9, 7, 1, 2, 3, 0, time.UTC)
	rec := ReportRecord{ID: "rpt_1", SessionID: "worker", ProjectID: "ao", State: ReportDone, Note: "done", CreatedAt: now, DeliveryState: ReportPending, AvailableAt: now.Add(ReportSettlementWindow), SettlementDeadline: now.Add(ReportSettlementWindow), RepeatCount: 1}
	if err := rec.Validate(); err != nil {
		t.Fatal(err)
	}
	rec.SettlementDeadline = time.Time{}
	if err := rec.Validate(); err == nil {
		t.Fatal("expected missing settlement deadline to fail")
	}
}

func TestIsCoordinationMessage(t *testing.T) {
	tests := []struct {
		message string
		want    bool
	}{
		{message: WrapReportDelivery("report-1", "worker finished"), want: true},
		{message: "  " + WrapSessionDelivery("send-1", "hello"), want: true},
		{message: `<ao-handoff-request id="1">`, want: true},
		{message: "AO transferred the previous agent's context in hidden system instructions. Continue.", want: true},
		{message: WrapReportDelivery("report-2", "worker finished") + "\nalso fix the login bug"},
		// A TUI cut the middle of the batch: still AO's own (truncated) delivery.
		{message: strings.Replace(WrapReportDelivery("report-3", "worker finished\nsecond report"), "second report", "", 1), want: true},
		// A TUI dropped the head: the footer alone still marks AO's delivery.
		{message: WrapReportDelivery("report-4", "worker finished")[len(`<ao-report-delivery id="report-4">`):], want: true},
		// Typed text ending like a footer lacks the closing line a cut delivery keeps.
		{message: `why is <ao-report-delivery-end id="report-4" sum="00"/>`},
		{message: WrapSessionDelivery("send-1", "hello") + "\nalso fix the login bug"},
		{message: "fix the login bug"},
		{message: "please mention <ao-handoff-request in the docs"},
		{message: ""},
	}
	for _, tt := range tests {
		if got := IsCoordinationMessage(tt.message); got != tt.want {
			t.Errorf("IsCoordinationMessage(%q) = %v, want %v", tt.message, got, tt.want)
		}
	}
}

func TestEventFromReportKindDedupeAndPayload(t *testing.T) {
	base := ReportRecord{
		ID: "rpt_1", SessionID: "worker-1", ProjectID: "proj", State: ReportCheckpoint, Note: "tests pass",
		Outputs:   []ReportOutput{{Kind: ReportOutputPRCreated, Reference: "https://github.com/o/r/pull/1"}},
		CreatedAt: time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
	}
	event := func(rec ReportRecord) OrchestratorEvent {
		t.Helper()
		e, err := EventFromReport(rec)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	got := event(base)
	var payload ReportEventPayload
	if err := json.Unmarshal(got.Payload, &payload); err != nil || payload.ReportID != "rpt_1" || payload.Outputs[0].Reference != base.Outputs[0].Reference {
		t.Fatalf("payload = %s (%v)", got.Payload, err)
	}
	if got.Source != OrchestratorEventSourceWorkerReport || got.ProjectID != "proj" || !got.OccurredAt.Equal(base.CreatedAt) {
		t.Fatalf("event = %+v", got)
	}

	for state, want := range map[ReportState]OrchestratorEventKind{
		ReportCheckpoint: OrchestratorEventCheckpoint, ReportNeedsInput: OrchestratorEventNeedsInput,
		ReportStuck: OrchestratorEventStuck, ReportDone: OrchestratorEventDone, "": OrchestratorEventCheckpoint,
	} {
		if kind := ReportEventKind(state); kind != want {
			t.Errorf("ReportEventKind(%q) = %q, want %q", state, kind, want)
		}
	}

	repeat := base
	repeat.ID, repeat.CreatedAt = "rpt_2", base.CreatedAt.Add(time.Minute)
	if event(repeat).DedupeKey != got.DedupeKey {
		t.Fatal("an exact repeat got a different dedupe key")
	}
	noOutputs, stored := base, base
	noOutputs.Outputs, stored.Outputs = nil, []ReportOutput{}
	if event(noOutputs).DedupeKey != event(stored).DedupeKey {
		t.Fatal("a stored report without outputs got a different key from a new one")
	}
	for name, change := range map[string]func(*ReportRecord){
		"state":  func(r *ReportRecord) { r.State = ReportDone },
		"output": func(r *ReportRecord) { r.Outputs = nil },
		"split":  func(r *ReportRecord) { r.Note, r.Message = "tests", " pass" },
		"watch":  func(r *ReportRecord) { r.FollowUpID = "fu_1" },
		"waits":  func(r *ReportRecord) { r.WaitingOnSessionID = "worker-2" },
	} {
		changed := base
		change(&changed)
		if event(changed).DedupeKey == got.DedupeKey {
			t.Errorf("%s: a different report got the same dedupe key", name)
		}
	}
}
