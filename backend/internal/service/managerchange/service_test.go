package managerchange

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/httpd/apierr"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

type fakeStore struct {
	changed  domain.ManagerChanged
	err      error
	asked    []domain.ManagerChange
	sessions map[domain.SessionID]domain.SessionRecord
	notices  []domain.ManagerChangeNotice
}

func (f *fakeStore) ChangeSessionManager(_ context.Context, change domain.ManagerChange) (domain.ManagerChanged, error) {
	f.asked = append(f.asked, change)
	return f.changed, f.err
}

func (f *fakeStore) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	rec, ok := f.sessions[id]
	return rec, ok, nil
}

func (f *fakeStore) ListManagerChangeNotices(context.Context) ([]domain.ManagerChangeNotice, error) {
	return append([]domain.ManagerChangeNotice(nil), f.notices...), nil
}

func (f *fakeStore) SetManagerChangeNoticeSending(_ context.Context, id string, sending bool) (bool, error) {
	for i := range f.notices {
		if f.notices[i].ID == id {
			f.notices[i].Sending = sending
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeStore) DeleteManagerChangeNotice(_ context.Context, id string) error {
	for i := range f.notices {
		if f.notices[i].ID == id {
			f.notices = append(f.notices[:i], f.notices[i+1:]...)
			return nil
		}
	}
	return nil
}

type sent struct {
	to       domain.SessionID
	text, id string
}

type fixture struct {
	store *fakeStore
	sent  []sent
	fail  error
	now   time.Time
	svc   *Service
}

func newFixture(mode domain.SessionMode, notices ...domain.ManagerChangeNotice) *fixture {
	f := &fixture{now: time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)}
	f.store = &fakeStore{sessions: map[domain.SessionID]domain.SessionRecord{}, notices: notices}
	for i := range f.store.notices {
		if f.store.notices[i].CreatedAt.IsZero() {
			f.store.notices[i].CreatedAt = f.now
		}
		id := f.store.notices[i].Receiver
		f.store.sessions[id] = domain.SessionRecord{ID: id, Mode: mode}
	}
	f.svc = New(Deps{
		Store: f.store,
		Send: func(_ context.Context, id domain.SessionID, text, messageID string) error {
			f.sent = append(f.sent, sent{id, text, messageID})
			return f.fail
		},
		Now: func() time.Time { return f.now },
	})
	return f
}

func note(id string, to domain.SessionID) domain.ManagerChangeNotice {
	return domain.ManagerChangeNotice{ID: id, Worker: "w", Receiver: to, Message: "text of " + id}
}

func TestEachNoticeIsSentOnce(t *testing.T) {
	f := newFixture(domain.SessionModeChat, note("n:worker", "w"), note("n:manager", "m"))
	for range 2 {
		if err := f.svc.Deliver(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	want := []sent{{"w", "text of n:worker", "n:worker"}, {"m", "text of n:manager", "n:manager"}}
	if len(f.sent) != 2 || f.sent[0] != want[0] || f.sent[1] != want[1] {
		t.Fatalf("sent %+v, want %+v", f.sent, want)
	}
}

func TestABusySessionGetsItsNoticeLater(t *testing.T) {
	f := newFixture(domain.SessionModeTUI, note("n:worker", "w"))
	f.fail = sessionmanager.ErrComposerBusy
	_ = f.svc.Deliver(context.Background())
	f.fail = nil
	f.now = f.now.Add(time.Minute)
	if err := f.svc.Deliver(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.sent) != 2 || len(f.store.notices) != 0 {
		t.Fatalf("sent %d times, %d notices left; want a second try that ends it", len(f.sent), len(f.store.notices))
	}
}

func TestANoticeNobodyCanReceiveEnds(t *testing.T) {
	for name, tc := range map[string]struct {
		fail error
		age  time.Duration
		want int
	}{
		"may have arrived": {fail: sessionmanager.ErrDeliveryUnconfirmed, want: 1},
		"agent exited":     {fail: sessionmanager.ErrAgentExited, want: 1},
		"closed":           {fail: sessionmanager.ErrTerminated, want: 1},
		"too old":          {fail: sessionmanager.ErrComposerBusy, age: noticeLifetime + time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(domain.SessionModeTUI, note("n:worker", "w"))
			f.fail = tc.fail
			f.now = f.now.Add(tc.age)
			_ = f.svc.Deliver(context.Background())
			_ = f.svc.Deliver(context.Background())
			if len(f.sent) != tc.want || len(f.store.notices) != 0 {
				t.Fatalf("sent %d times, %d notices left", len(f.sent), len(f.store.notices))
			}
		})
	}
}

func TestACrashDuringTheSendNeverRepeatsTheNotice(t *testing.T) {
	for mode, want := range map[domain.SessionMode]int{
		domain.SessionModeChat: 1, // The chat knows the message by its id.
		domain.SessionModeTUI:  0,
	} {
		n := note("n:worker", "w")
		n.Sending = true
		f := newFixture(mode, n)
		if err := f.svc.Deliver(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(f.sent) != want || len(f.store.notices) != 0 {
			t.Fatalf("%s: sent %d times, want %d; %d notices left", mode, len(f.sent), want, len(f.store.notices))
		}
	}
}

func TestANoticeIsMarkedBeforeItIsSent(t *testing.T) {
	f := newFixture(domain.SessionModeTUI, note("n:worker", "w"))
	f.svc.d.Send = func(context.Context, domain.SessionID, string, string) error {
		if !f.store.notices[0].Sending {
			t.Error("sent before it was marked, so a crash here would send it twice")
		}
		return nil
	}
	if err := f.svc.Deliver(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestChangeReportsTheStoredValuesAndNamesItsNotices(t *testing.T) {
	f := newFixture(domain.SessionModeChat)
	f.store.changed = domain.ManagerChanged{Manager: "m", Previous: "old"}
	for range 2 {
		got, err := f.svc.Change(context.Background(), "w", "m")
		if err != nil || got != f.store.changed {
			t.Fatalf("Change = %+v, %v", got, err)
		}
	}
	first, second := f.store.asked[0], f.store.asked[1]
	if first.Worker != "w" || first.Manager != "m" || !first.At.Equal(f.now) {
		t.Fatalf("asked %+v", first)
	}
	if first.NoticeID == "" || first.NoticeID == second.NoticeID {
		t.Fatalf("notice ids %q and %q, want one of its own for each change", first.NoticeID, second.NoticeID)
	}
}

func TestEveryRefusalHasItsOwnCodeAndASentence(t *testing.T) {
	codes := map[string]domain.ManagerRefusal{}
	for reason, want := range map[domain.ManagerRefusal]struct {
		kind apierr.Kind
		code string
		text string
	}{
		domain.ManagerRefusedUnknownSession: {apierr.KindNotFound, "SESSION_NOT_FOUND", "x"},
		domain.ManagerRefusedNotWorker:      {apierr.KindInvalid, "MANAGER_WORKERS_ONLY", "x"},
		domain.ManagerRefusedWorkerClosed:   {apierr.KindConflict, "SESSION_CLOSED", "x"},
		domain.ManagerRefusedUnknown:        {apierr.KindNotFound, "MANAGER_NOT_FOUND", "x"},
		domain.ManagerRefusedClosed:         {apierr.KindConflict, "MANAGER_CLOSED", "Session x is closed. Name an open manager."},
		domain.ManagerRefusedMoved:          {apierr.KindConflict, "MANAGER_MOVED", "x"},
		domain.ManagerRefusedElsewhere:      {apierr.KindInvalid, "MANAGER_ON_OTHER_COMPUTER", "Session x is on another computer. Name a manager on this one."},
		domain.ManagerRefusedHidden:         {apierr.KindInvalid, "MANAGER_NOT_ALLOWED", "x"},
		domain.ManagerRefusedOtherProject:   {apierr.KindInvalid, "MANAGER_IN_OTHER_PROJECT", "x"},
		domain.ManagerRefusedSelf:           {apierr.KindInvalid, "MANAGER_IS_SELF", "x"},
		domain.ManagerRefusedLoop:           {apierr.KindConflict, "MANAGER_LOOP", "x"},
	} {
		f := newFixture(domain.SessionModeChat)
		f.store.err = &domain.ManagerChangeRefusedError{Reason: reason, Session: "x"}
		_, err := f.svc.Change(context.Background(), "w", "m")
		var api *apierr.Error
		if !errors.As(err, &api) {
			t.Errorf("%s: %v, want a refusal for the app", reason, err)
			continue
		}
		if api.Kind != want.kind || api.Code != want.code || !strings.Contains(api.Message, want.text) || !strings.HasSuffix(api.Message, ".") {
			t.Errorf("%s = %v %s %q", reason, api.Kind, api.Code, api.Message)
		}
		if other, taken := codes[api.Code]; taken {
			t.Errorf("%s and %s share the code %s", reason, other, api.Code)
		}
		codes[api.Code] = reason
	}
}

func TestMovedQuestionsAreAnnouncedOnceSaved(t *testing.T) {
	for name, tc := range map[string]struct {
		moved int
		err   error
		want  int
	}{
		"some moved": {moved: 2, want: 1},
		"none moved": {},
		"refused":    {moved: 2, err: errors.New("no")},
	} {
		f := newFixture(domain.SessionModeChat)
		f.store.changed, f.store.err = domain.ManagerChanged{MovedQuestions: tc.moved}, tc.err
		f.svc.d.LedgerOrigin = "h_a"
		told := 0
		f.svc.OnQuestionsMoved(func() { told++ })
		_, _ = f.svc.Change(context.Background(), "w", "m")
		if told != tc.want || len(f.store.asked) != 1 || f.store.asked[0].LedgerOrigin != "h_a" {
			t.Errorf("%s: told %d times, want %d; asked %+v", name, told, tc.want, f.store.asked)
		}
	}
}
