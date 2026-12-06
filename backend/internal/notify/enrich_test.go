package notify

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func TestEnrichReadyToMergePrioritizesPRContext(t *testing.T) {
	t.Parallel()

	rec, err := enrich(Intent{
		Type:               domain.NotificationReadyToMerge,
		SessionID:          "sess-1",
		ProjectID:          "proj-1",
		PRURL:              "https://github.com/acme/app/pull/67",
		SessionDisplayName: "Checkout flow",
		PRNumber:           67,
		PRTitle:            "Fix checkout totals",
		CreatedAt:          time.Date(2026, 8, 5, 4, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("enrich ready notification: %v", err)
	}

	if want := "Fix checkout totals · PR #67"; rec.Title != want {
		t.Fatalf("title = %q, want %q", rec.Title, want)
	}
	if want := "PR from session Checkout flow is ready to merge. CI passed with no blocking review feedback."; rec.Body != want {
		t.Fatalf("body = %q, want %q", rec.Body, want)
	}
}

func TestEnrichReadyToMergeFallsBackWithoutPRTitle(t *testing.T) {
	t.Parallel()

	rec, err := enrich(Intent{
		Type:      domain.NotificationReadyToMerge,
		SessionID: "sess-1",
		ProjectID: "proj-1",
		PRURL:     "https://github.com/acme/app/pull/67",
		PRNumber:  67,
		CreatedAt: time.Date(2026, 8, 5, 4, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("enrich ready notification: %v", err)
	}

	if want := "PR #67 is ready to merge"; rec.Title != want {
		t.Fatalf("title = %q, want %q", rec.Title, want)
	}
}

func TestEnrichSessionStalledUsesSessionContextWithoutPR(t *testing.T) {
	t.Parallel()

	rec, err := enrich(Intent{
		Type: domain.NotificationSessionStalled, SessionID: "sess-1", ProjectID: "proj-1",
		SessionDisplayName: "Checkout flow", SourceKey: "session-contract-stall:sess-1:1",
		CreatedAt: time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("enrich stalled notification: %v", err)
	}
	if rec.Title != "Checkout flow stalled" {
		t.Fatalf("title = %q", rec.Title)
	}
	if rec.Body != "Your worker stopped without reporting after one automatic nudge." || rec.PRURL != "" {
		t.Fatalf("record = %+v", rec)
	}
}

func decisionIntent() Intent {
	return Intent{
		Type:                 domain.NotificationDecisionNeeded,
		DecisionCallID:       "dec_1",
		DecisionOriginHostID: "h_origin",
		DecisionProjectName:  "agent-orchestrator",
		DecisionTitle:        "Ship the bell badge now?",
		CreatedAt:            time.Date(2026, 11, 18, 12, 0, 0, 0, time.UTC),
	}
}

func TestEnrichDecisionProjectOnly(t *testing.T) {
	t.Parallel()
	rec, err := enrich(decisionIntent())
	if err != nil {
		t.Fatalf("enrich decision: %v", err)
	}
	if rec.Title != "Decision needed · agent-orchestrator" || rec.Body != "Ship the bell badge now?" {
		t.Fatalf("copy title=%q body=%q", rec.Title, rec.Body)
	}
	if rec.SourceKey != "decision:dec_1" || rec.DecisionCallID != "dec_1" || rec.DecisionOriginHostID != "h_origin" {
		t.Fatalf("identity = %+v", rec)
	}
	if rec.SessionID != "" || rec.ProjectID != "" || rec.PRURL != "" {
		t.Fatalf("decision notification carried a local target: %+v", rec)
	}
}

func TestEnrichDecisionProjectAndStream(t *testing.T) {
	t.Parallel()
	intent := decisionIntent()
	intent.DecisionStreamName = "Bell work"
	rec, err := enrich(intent)
	if err != nil {
		t.Fatalf("enrich decision: %v", err)
	}
	if rec.Title != "Decision needed · agent-orchestrator · Bell work" {
		t.Fatalf("title = %q", rec.Title)
	}
}

func TestEnrichDecisionNoProject(t *testing.T) {
	t.Parallel()
	intent := decisionIntent()
	intent.DecisionProjectName = ""
	rec, err := enrich(intent)
	if err != nil || rec.Title != "Decision needed · No project" {
		t.Fatalf("title=%q err=%v", rec.Title, err)
	}
	intent.ProjectID = "proj-remote"
	rec, err = enrich(intent)
	if err != nil || rec.Title != "Decision needed · proj-remote" || rec.ProjectID != "" {
		t.Fatalf("project id fallback title=%q project=%q err=%v", rec.Title, rec.ProjectID, err)
	}
}

func TestEnrichDecisionNormalizesLabelsToOneLine(t *testing.T) {
	t.Parallel()
	intent := decisionIntent()
	intent.DecisionProjectName = "agent\n orchestrator\u202e"
	intent.DecisionStreamName = "bell\twork"
	rec, err := enrich(intent)
	if err != nil {
		t.Fatalf("enrich decision: %v", err)
	}
	if rec.Title != "Decision needed · agent orchestrator · bell work" {
		t.Fatalf("title = %q", rec.Title)
	}
}

func TestEnrichDecisionRejectsMissingIdentityOrTitle(t *testing.T) {
	t.Parallel()
	for name, mutate := range map[string]func(*Intent){
		"call":   func(i *Intent) { i.DecisionCallID = "" },
		"origin": func(i *Intent) { i.DecisionOriginHostID = "" },
		"title":  func(i *Intent) { i.DecisionTitle = " " },
		"long":   func(i *Intent) { i.DecisionTitle = strings.Repeat("x", domain.MaxDecisionTitle+1) },
	} {
		intent := decisionIntent()
		mutate(&intent)
		if _, err := enrich(intent); err == nil {
			t.Fatalf("%s: enrich accepted an invalid decision intent", name)
		}
	}
}

func TestEnrichDecisionCopyNeverCarriesContext(t *testing.T) {
	t.Parallel()
	// The intent has no context/options field at all; the copy is exactly the
	// recorded labels and title, so nothing else can reach a lock screen.
	rec, err := enrich(decisionIntent())
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"context", "option", "recommend"} {
		if strings.Contains(strings.ToLower(rec.Title+rec.Body), leak) {
			t.Fatalf("copy contains %q: %q / %q", leak, rec.Title, rec.Body)
		}
	}
}

func TestEnrichDecisionKeepsJoinersInValidTitles(t *testing.T) {
	t.Parallel()
	// A ZWJ emoji sequence and a Persian word written with a ZWNJ are valid
	// titles; the notification must carry them exactly.
	for _, title := range []string{"Ship the \U0001F469\u200D\U0001F4BB build?", "Publish می\u200Cخواهم copy?"} {
		intent := decisionIntent()
		intent.DecisionTitle = title
		intent.DecisionProjectName = "team\u200Dname"
		rec, err := enrich(intent)
		if err != nil {
			t.Fatalf("enrich %q: %v", title, err)
		}
		if rec.Body != title {
			t.Fatalf("body = %q, want the exact title %q", rec.Body, title)
		}
		if rec.Title != "Decision needed · team\u200Dname" {
			t.Fatalf("title = %q", rec.Title)
		}
	}
}

func TestEnrichDecisionStripsBidiControls(t *testing.T) {
	t.Parallel()
	intent := decisionIntent()
	intent.DecisionTitle = "Approve \u202Etxt.exe\u202C now?"
	intent.DecisionStreamName = "a\u2066b\u2069"
	rec, err := enrich(intent)
	if err != nil {
		t.Fatal(err)
	}
	if rec.Body != "Approve txt.exe now?" || rec.Title != "Decision needed · agent-orchestrator · a b" {
		t.Fatalf("title=%q body=%q", rec.Title, rec.Body)
	}
}

func TestEnrichDecisionStripsBidiMarks(t *testing.T) {
	t.Parallel()
	// U+061C, U+200E and U+200F are invisible bidi marks that can move
	// neighbouring text in a banner; joiners are kept.
	for _, mark := range []string{"\u061C", "\u200E", "\u200F"} {
		intent := decisionIntent()
		intent.DecisionTitle = "Keep " + mark + "(v2)" + mark + " keys?"
		intent.DecisionProjectName = "pay" + mark + "ments"
		intent.DecisionStreamName = "team\u200Dname"
		rec, err := enrich(intent)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(rec.Body+rec.Title, mark) {
			t.Fatalf("mark %U survived: title=%q body=%q", []rune(mark)[0], rec.Title, rec.Body)
		}
		if rec.Body != "Keep (v2) keys?" || rec.Title != "Decision needed · pay ments · team\u200Dname" {
			t.Fatalf("title=%q body=%q", rec.Title, rec.Body)
		}
	}
}

// A failed Chat turn says so, and why, in fixed words: the provider's own error
// text never reaches a notification that may show on a lock screen.
func TestEnrichNeedsInputNamesAFailedTurn(t *testing.T) {
	t.Parallel()

	at := time.Date(2026, 11, 30, 17, 44, 13, 0, time.UTC)
	rec, err := enrich(Intent{
		Type: domain.NotificationNeedsInput, SessionID: "sess-1", ProjectID: "proj-1",
		SessionDisplayName: "a2ui-codex", CreatedAt: at,
		TurnFailure: domain.TurnFailureSummary(domain.ConversationFailureModelUnavailable, false),
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := "a2ui-codex: a turn failed"; rec.Title != want {
		t.Fatalf("title = %q, want %q", rec.Title, want)
	}
	if want := "The model is not available on this account. Open the session to see the error and continue."; rec.Body != want {
		t.Fatalf("body = %q, want %q", rec.Body, want)
	}

	plain, err := enrich(Intent{Type: domain.NotificationNeedsInput, SessionID: "sess-1", SessionDisplayName: "a2ui-codex", CreatedAt: at})
	if err != nil {
		t.Fatal(err)
	}
	if plain.Title != "a2ui-codex needs your input" || plain.Body != "Your agent is waiting on you to continue." {
		t.Fatalf("plain pause = %q / %q", plain.Title, plain.Body)
	}
}

func TestEnrichBrowserApproval(t *testing.T) {
	t.Parallel()

	rec, err := enrich(Intent{
		Type:               domain.NotificationBrowserApproval,
		SessionID:          "sess-1",
		SessionDisplayName: "Checkout flow",
		SourceKey:          "browser_approval:apr_1",
		ApprovalCategory:   "payment",
		ApprovalSite:       "https://shop.example",
		CreatedAt:          time.Date(2026, 11, 23, 4, 0, 0, 0, time.UTC),
	})
	if err != nil {
		t.Fatalf("enrich approval: %v", err)
	}
	if want := "Approval needed"; rec.Title != want {
		t.Fatalf("title = %q, want %q", rec.Title, want)
	}
	if want := "Checkout flow wants to make a payment on shop.example"; rec.Body != want {
		t.Fatalf("body = %q, want %q", rec.Body, want)
	}
	if rec.SourceKey != "browser_approval:apr_1" || rec.PRURL != "" {
		t.Fatalf("record = %+v", rec)
	}
}

// The push reaches a lock screen, so it names only the kind of action and
// the host: never the agent's summary, which can carry typed text.
func TestEnrichBrowserApprovalCarriesNoAgentText(t *testing.T) {
	t.Parallel()

	for _, category := range []string{"payment", "message", "publish", "delete", "security", "account", "submit", "credential", "script", "unknown-kind", ""} {
		rec, err := enrich(Intent{
			Type: domain.NotificationBrowserApproval, SessionID: "sess-1", SourceKey: "browser_approval:apr_1",
			ApprovalCategory: category, ApprovalSite: "https://mail.example:8443/inbox?q=hunter2", CreatedAt: time.Now(),
		})
		if err != nil {
			t.Fatalf("enrich %q: %v", category, err)
		}
		if !strings.HasPrefix(rec.Body, "sess-1 wants to ") || !strings.HasSuffix(rec.Body, " on mail.example:8443") {
			t.Fatalf("category %q body = %q", category, rec.Body)
		}
		if strings.Contains(rec.Title+rec.Body, "hunter2") || utf8.RuneCountInString(rec.Body) > 140 {
			t.Fatalf("category %q leaked or overflowed: %q / %q", category, rec.Title, rec.Body)
		}
	}
}

func TestEnrichBrowserApprovalNeedsSourceKey(t *testing.T) {
	t.Parallel()

	if _, err := enrich(Intent{Type: domain.NotificationBrowserApproval, SessionID: "sess-1", ApprovalCategory: "payment", CreatedAt: time.Now()}); err == nil {
		t.Fatal("an approval notification without its approval id must be refused")
	}
}
