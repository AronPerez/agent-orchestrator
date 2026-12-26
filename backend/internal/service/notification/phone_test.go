package notification

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

type fakeOwners struct {
	owners map[string]domain.SessionID
	err    error
	asked  []string
}

func (f *fakeOwners) DecisionOwnerSession(_ context.Context, callID string) (domain.SessionID, error) {
	f.asked = append(f.asked, callID)
	return f.owners[callID], f.err
}

func phoneTestRows() []domain.NotificationRecord {
	at := time.Date(2026, 12, 2, 21, 12, 0, 0, time.UTC)
	return []domain.NotificationRecord{
		{ID: "n_dec", Type: domain.NotificationDecisionNeeded, Title: "Decision needed · skyvern-cloud",
			Body: "Keep or revert the merge?", Status: domain.NotificationUnread, CreatedAt: at,
			DecisionCallID: "dec_1", DecisionOriginHostID: "h_here"},
		{ID: "n_input", SessionID: "ao-7", ProjectID: "ao", Type: domain.NotificationNeedsInput,
			Title: "ao-7 needs your input", Status: domain.NotificationUnread, CreatedAt: at.Add(-time.Minute)},
		{ID: "n_ready", SessionID: "ao-8", ProjectID: "ao", PRURL: "https://github.com/o/r/pull/1",
			Type: domain.NotificationReadyToMerge, Title: "PR #1", Status: domain.NotificationRead, CreatedAt: at.Add(-2 * time.Minute)},
		{ID: "n_review", SessionID: "ao-9", ProjectID: "ao", PRURL: "https://github.com/o/r/pull/2",
			Type: domain.NotificationReviewChangesRequested, Title: "Review found changes for PR #2",
			Status: domain.NotificationUnread, CreatedAt: at.Add(-3 * time.Minute)},
	}
}

// The shipped phone app has no decision_needed case and opens the Pull
// Requests list for any type it does not know. It is sent the needs_input shape
// it does know, naming the session that asked, and only this machine's calls.
func TestPhoneListShowsThisMachinesDecisionsAsNeedsInputForTheAskingSession(t *testing.T) {
	st := &fakeStore{rows: phoneTestRows(), unreadCount: 3, unresolvedCount: 2}
	owners := &fakeOwners{owners: map[string]domain.SessionID{"dec_1": "ao-5"}}
	m := New(Deps{Store: st})
	m.SetPhoneScope("h_here", owners)

	got, err := m.List(context.Background(), ListFilter{Status: ListAll, Limit: 10, Phone: true})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if st.listOnlyFrom != "h_here" || !reflect.DeepEqual(st.countOnlyFrom, []string{"h_here", "h_here"}) {
		t.Fatalf("store scope list=%q counts=%v, want h_here everywhere", st.listOnlyFrom, st.countOnlyFrom)
	}
	if got.UnreadCount != 3 || got.UnresolvedCount != 2 {
		t.Fatalf("counts = %d/%d", got.UnreadCount, got.UnresolvedCount)
	}
	if len(got.Notifications) != 4 {
		t.Fatalf("notifications = %+v", got.Notifications)
	}
	dec := got.Notifications[0]
	if dec.Type != domain.NotificationNeedsInput || dec.SessionID != "ao-5" ||
		dec.Target != (Target{Kind: TargetSession, SessionID: "ao-5"}) {
		t.Fatalf("phone decision = %+v", dec)
	}
	if dec.ID != "n_dec" || dec.Title != "Decision needed · skyvern-cloud" || dec.Body != "Keep or revert the merge?" ||
		dec.Status != domain.NotificationUnread || dec.PRURL != "" {
		t.Fatalf("phone decision lost its identity or copy: %+v", dec)
	}
	if !reflect.DeepEqual(owners.asked, []string{"dec_1"}) {
		t.Fatalf("owner lookups = %v, want only the decision call", owners.asked)
	}
}

// Every other kind (needs input, PR, review) reaches the phone exactly as it
// reaches the desktop.
func TestPhoneListLeavesEveryOtherKindUnchanged(t *testing.T) {
	m := New(Deps{Store: &fakeStore{rows: phoneTestRows()}})
	m.SetPhoneScope("h_here", &fakeOwners{owners: map[string]domain.SessionID{"dec_1": "ao-5"}})
	phone, err := m.List(context.Background(), ListFilter{Status: ListAll, Limit: 10, Phone: true})
	if err != nil {
		t.Fatalf("phone List: %v", err)
	}
	desktop, err := m.List(context.Background(), ListFilter{Status: ListAll, Limit: 10})
	if err != nil {
		t.Fatalf("desktop List: %v", err)
	}
	if !reflect.DeepEqual(phone.Notifications[1:], desktop.Notifications[1:]) {
		t.Fatalf("other kinds differ:\nphone   %+v\ndesktop %+v", phone.Notifications[1:], desktop.Notifications[1:])
	}
	for _, n := range phone.Notifications[1:] {
		if n.Target != TargetForRecord(n.NotificationRecord) {
			t.Fatalf("target changed for %s: %+v", n.ID, n.Target)
		}
	}
}

// The shipped phone app has no swarm_ended case and would label the row with
// that raw word. It is sent as the orchestrator message the app knows.
func TestPhoneListShowsASwarmsEndingAsAnOrchestratorMessage(t *testing.T) {
	at := time.Date(2026, 12, 2, 21, 12, 0, 0, time.UTC)
	st := &fakeStore{unreadCount: 2, rows: []domain.NotificationRecord{
		{ID: "n_swarm", SessionID: "ao-5", ProjectID: "ao", Type: domain.NotificationSwarmEnded, SwarmID: "swarm-1",
			SwarmState: domain.SwarmDone, Title: "Write the notes", Body: "Finished\nnotes.md", Status: domain.NotificationUnread, CreatedAt: at},
		// The goal's session was deleted, so there is no chat to open.
		{ID: "n_gone", ProjectID: "ao", Type: domain.NotificationSwarmEnded, SwarmID: "swarm-2",
			SwarmState: domain.SwarmFailed, Title: "Move the report", Body: "Failed\nSession deleted", Status: domain.NotificationUnread, CreatedAt: at.Add(-time.Minute)},
	}}
	m := New(Deps{Store: st})
	m.SetPhoneScope("h_here", &fakeOwners{})

	got, err := m.List(context.Background(), ListFilter{Status: ListAll, Limit: 10, Phone: true})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got.Notifications) != 2 || got.UnreadCount != 2 {
		t.Fatalf("list = %+v", got)
	}
	for i, session := range []domain.SessionID{"ao-5", ""} {
		n := got.Notifications[i]
		if n.Type != domain.NotificationOrchestratorMessage || n.SessionID != session ||
			n.Target != (Target{Kind: TargetSession, SessionID: session}) {
			t.Fatalf("phone swarm row = %+v, want an orchestrator message for %q", n, session)
		}
		if n.ID != st.rows[i].ID || n.Title != st.rows[i].Title || n.Body != st.rows[i].Body {
			t.Fatalf("phone swarm row lost its identity or copy: %+v", n)
		}
	}

	desktop, err := m.List(context.Background(), ListFilter{Status: ListAll, Limit: 10})
	if err != nil {
		t.Fatalf("desktop List: %v", err)
	}
	if n := desktop.Notifications[0]; n.Type != domain.NotificationSwarmEnded || n.Target.Kind != TargetSwarm {
		t.Fatalf("desktop swarm row = %+v", n)
	}
}

// The desktop and the CLI keep every machine's copy and the real decision
// shape: the bell merges copies by call id and answers in place.
func TestDesktopListKeepsEveryDecisionCopyAndItsShape(t *testing.T) {
	st := &fakeStore{rows: phoneTestRows()}
	owners := &fakeOwners{owners: map[string]domain.SessionID{"dec_1": "ao-5"}}
	m := New(Deps{Store: st})
	m.SetPhoneScope("h_here", owners)
	got, err := m.List(context.Background(), ListFilter{Status: ListAll, Limit: 10})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if st.listOnlyFrom != "" || !reflect.DeepEqual(st.countOnlyFrom, []string{"", ""}) {
		t.Fatalf("desktop scope list=%q counts=%v, want empty", st.listOnlyFrom, st.countOnlyFrom)
	}
	dec := got.Notifications[0]
	if dec.Type != domain.NotificationDecisionNeeded || dec.SessionID != "" ||
		dec.Target != (Target{Kind: TargetDecision, CallID: "dec_1", OriginHostID: "h_here"}) {
		t.Fatalf("desktop decision = %+v", dec)
	}
	if len(owners.asked) != 0 {
		t.Fatalf("desktop listing looked up owners: %v", owners.asked)
	}
}

// Without a session to open, the row still reads as needs input. The phone
// then says the session is not available instead of opening Pull Requests.
func TestPhoneDecisionWithoutAnOwnerSessionNamesNoSession(t *testing.T) {
	var logs bytes.Buffer
	for name, owners := range map[string]*fakeOwners{
		"no owner":      {owners: map[string]domain.SessionID{}},
		"lookup failed": {err: errors.New("ledger unavailable")},
	} {
		t.Run(name, func(t *testing.T) {
			m := New(Deps{Store: &fakeStore{rows: phoneTestRows()[:1]}, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
			m.SetPhoneScope("h_here", owners)
			got, err := m.List(context.Background(), ListFilter{Status: ListAll, Limit: 10, Phone: true})
			if err != nil {
				t.Fatalf("List: %v", err)
			}
			dec := got.Notifications[0]
			if dec.Type != domain.NotificationNeedsInput || dec.SessionID != "" || dec.Target != (Target{Kind: TargetSession}) {
				t.Fatalf("phone decision = %+v", dec)
			}
		})
	}
	// The call id and the error are logged; the question text never is.
	if !strings.Contains(logs.String(), "dec_1") || !strings.Contains(logs.String(), "ledger unavailable") ||
		strings.Contains(logs.String(), "Keep or revert") {
		t.Fatalf("lookup failure log = %q", logs.String())
	}
}

// Before the host identity is known nothing can be scoped, but a phone still
// never receives a type it would route to Pull Requests.
func TestPhoneListBeforeScopeIsSetStillSendsNeedsInput(t *testing.T) {
	st := &fakeStore{rows: phoneTestRows()[:1]}
	got, err := New(Deps{Store: st}).List(context.Background(), ListFilter{Status: ListAll, Limit: 10, Phone: true})
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if st.listOnlyFrom != "" || got.Notifications[0].Type != domain.NotificationNeedsInput || got.Notifications[0].SessionID != "" {
		t.Fatalf("scope=%q decision=%+v", st.listOnlyFrom, got.Notifications[0])
	}
}

type fakeCalls struct {
	calls map[string]domain.DecisionCall
	err   error
}

func (f fakeCalls) GetDecisionCall(_ context.Context, id string) (domain.DecisionCall, bool, error) {
	call, ok := f.calls[id]
	return call, ok, f.err
}

type fakeSessions struct {
	ids   map[domain.SessionID]bool
	err   error
	asked []domain.SessionID
}

func (f *fakeSessions) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	f.asked = append(f.asked, id)
	return domain.SessionRecord{ID: id}, f.ids[id], f.err
}

func ownedCall(origin string, owner domain.SessionID) domain.DecisionCall {
	return domain.DecisionCall{ID: "dec_1", Origin: origin, Raised: domain.DecisionRaisedPayload{OwnerSessionID: owner}}
}

func TestStoreDecisionOwnersResolvesOnlyThisMachinesLiveOwner(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name     string
		calls    fakeCalls
		sessions map[domain.SessionID]bool
		want     domain.SessionID
		asked    bool
	}{
		{"raised here, session present", fakeCalls{calls: map[string]domain.DecisionCall{"dec_1": ownedCall("h_here", "ao-5")}}, map[domain.SessionID]bool{"ao-5": true}, "ao-5", true},
		// Session ids are per machine: another machine's ao-5 is not this one's.
		{"raised elsewhere", fakeCalls{calls: map[string]domain.DecisionCall{"dec_1": ownedCall("h_other", "ao-5")}}, map[domain.SessionID]bool{"ao-5": true}, "", false},
		{"session deleted", fakeCalls{calls: map[string]domain.DecisionCall{"dec_1": ownedCall("h_here", "ao-5")}}, map[domain.SessionID]bool{}, "", true},
		{"no owner recorded", fakeCalls{calls: map[string]domain.DecisionCall{"dec_1": ownedCall("h_here", "")}}, map[domain.SessionID]bool{}, "", false},
		{"unknown call", fakeCalls{calls: map[string]domain.DecisionCall{}}, map[domain.SessionID]bool{}, "", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sessions := &fakeSessions{ids: tc.sessions}
			got, err := StoreDecisionOwners{HostID: "h_here", Calls: tc.calls, Sessions: sessions}.DecisionOwnerSession(ctx, "dec_1")
			if err != nil || got != tc.want {
				t.Fatalf("owner = %q err=%v, want %q", got, err, tc.want)
			}
			if (len(sessions.asked) > 0) != tc.asked {
				t.Fatalf("session lookups = %v, want asked=%v", sessions.asked, tc.asked)
			}
		})
	}
}

func TestStoreDecisionOwnersWithoutHostIdentityResolvesNothing(t *testing.T) {
	sessions := &fakeSessions{ids: map[domain.SessionID]bool{"ao-5": true}}
	got, err := StoreDecisionOwners{Calls: fakeCalls{calls: map[string]domain.DecisionCall{"dec_1": ownedCall("", "ao-5")}}, Sessions: sessions}.
		DecisionOwnerSession(context.Background(), "dec_1")
	if err != nil || got != "" {
		t.Fatalf("owner = %q err=%v, want none", got, err)
	}
}

func TestStoreDecisionOwnersReportsReadErrors(t *testing.T) {
	ctx := context.Background()
	callErr := errors.New("calls down")
	if _, err := (StoreDecisionOwners{HostID: "h_here", Calls: fakeCalls{err: callErr}, Sessions: &fakeSessions{}}).DecisionOwnerSession(ctx, "dec_1"); !errors.Is(err, callErr) {
		t.Fatalf("call read err = %v", err)
	}
	sessErr := errors.New("sessions down")
	calls := fakeCalls{calls: map[string]domain.DecisionCall{"dec_1": ownedCall("h_here", "ao-5")}}
	if _, err := (StoreDecisionOwners{HostID: "h_here", Calls: calls, Sessions: &fakeSessions{err: sessErr}}).DecisionOwnerSession(ctx, "dec_1"); !errors.Is(err, sessErr) {
		t.Fatalf("session read err = %v", err)
	}
}
