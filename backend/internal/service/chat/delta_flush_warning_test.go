package chat_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

type lockedLog struct {
	mu   sync.Mutex
	text bytes.Buffer
}

func (l *lockedLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(p)
}

func (l *lockedLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// lastWriteStore fails or holds up streamed-delta writes once told to.
type lastWriteStore struct {
	*sqlite.Store
	fail atomic.Bool
	hold atomic.Pointer[chan struct{}]
	held chan struct{} // receives once a write is being held up
}

func (s *lastWriteStore) ProjectProviderEvent(
	ctx context.Context, conversationID string, session domain.SessionID,
	generation, providerEventID, method, payloadJSON string, now time.Time,
	project func(context.Context) error,
) (bool, error) {
	if isDeltaMethod(method) {
		if release := s.hold.Load(); release != nil {
			select {
			case s.held <- struct{}{}:
			default:
			}
			<-*release
		}
		if s.fail.Load() {
			return false, errors.New("disk is full")
		}
	}
	return s.Store.ProjectProviderEvent(ctx, conversationID, session, generation,
		providerEventID, method, payloadJSON, now, project)
}

const (
	savedText = "this opening is long enough to be saved at once. "
	lastText  = "these last words wait in the batch"
)

// startWithBatchedText starts a chat that has one saved delta and a second one
// still waiting in the batch.
func startWithBatchedText(t *testing.T) (*harness, *lastWriteStore, *lockedLog) {
	t.Helper()
	t.Cleanup(chatsvc.SetDeltaFlushInterval(time.Hour))
	st := openStore(t)
	conv := newFakeConversation()
	// Unbuffered, so a sent event is already with the projector.
	conv.events = make(chan ports.ChatEvent)
	h := &harness{st: st, conv: conv, activity: &recordingActivity{}, clock: time.Date(2026, 8, 2, 10, 0, 0, 0, time.UTC)}
	writes := &lastWriteStore{Store: st, held: make(chan struct{}, 1)}
	logs := &lockedLog{}
	var ids atomic.Int32
	h.svc = chatsvc.New(chatsvc.Options{
		Store:            writes,
		Reader:           fullSnapshotReader(st),
		Sessions:         st,
		StopProviderHost: func(context.Context, domain.SessionID) error { return nil },
		Drivers:          fakeRegistry{driver: fakeDriver{conv: conv}},
		Activity:         h.activity,
		Log:              slog.New(slog.NewTextHandler(logs, nil)),
		NewID:            func() string { return fmt.Sprintf("id-%03d", ids.Add(1)) },
		Now:              h.now,
	})
	ctrl, err := h.svc.Start(context.Background(), chatsvc.StartConfig{
		SessionID: testSession, ProjectID: testProject, Harness: domain.HarnessCodex, WorkspacePath: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	h.ctrl = ctrl
	t.Cleanup(func() { _ = h.svc.Stop(context.Background(), testSession) })

	conv.emit(
		ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: "pt-flush"},
		ports.ChatEvent{Kind: ports.ChatEventMessageDelta, ProviderTurnID: "pt-flush", ProviderItemID: "msg", Delta: savedText},
	)
	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return len(s.Messages) == 1 && s.Messages[0].Text == savedText
	})
	conv.emit(ports.ChatEvent{Kind: ports.ChatEventMessageDelta, ProviderTurnID: "pt-flush", ProviderItemID: "msg", Delta: lastText})
	return h, writes, logs
}

func flushWarnings(logs *lockedLog) []string {
	var found []string
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, "level=WARN") && strings.Contains(line, "last streamed text") {
			found = append(found, line)
		}
	}
	return found
}

func requireOneFlushWarning(t *testing.T, logs *lockedLog, reason string) {
	t.Helper()
	found := flushWarnings(logs)
	if len(found) != 1 || !strings.Contains(found[0], "session="+string(testSession)) || !strings.Contains(found[0], reason) {
		t.Fatalf("warnings = %q, want one naming the session and %q", found, reason)
	}
	if strings.Contains(logs.String(), lastText) {
		t.Fatalf("log holds the text:\n%s", logs.String())
	}
}

func TestFlushOutputWarnsWhenTheLastWriteFails(t *testing.T) {
	h, writes, logs := startWithBatchedText(t)
	writes.fail.Store(true)

	h.svc.FlushOutput(context.Background(), testSession)

	requireOneFlushWarning(t, logs, "disk is full")
}

func TestFlushOutputWarnsWhenTheLastWriteOutlastsItsBudget(t *testing.T) {
	h, writes, logs := startWithBatchedText(t)
	release := make(chan struct{})
	writes.hold.Store(&release)
	// Before the chat stops, which waits for the write.
	t.Cleanup(func() { close(release) })
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	h.svc.FlushOutput(ctx, testSession)

	requireOneFlushWarning(t, logs, context.DeadlineExceeded.Error())
}

// A second flush that gives up first must not take the first one's report with it.
func TestFlushOutputWarnsForEveryOverlappingWait(t *testing.T) {
	h, writes, logs := startWithBatchedText(t)
	release := make(chan struct{})
	writes.hold.Store(&release)
	writes.fail.Store(true)
	releaseWrite := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseWrite)
	first := make(chan struct{})
	go func() {
		defer close(first)
		h.svc.FlushOutput(context.Background(), testSession)
	}()
	<-writes.held
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	h.svc.FlushOutput(ctx, testSession)
	releaseWrite()
	<-first

	found := flushWarnings(logs)
	if len(found) != 2 || !strings.Contains(found[0], context.DeadlineExceeded.Error()) || !strings.Contains(found[1], "disk is full") {
		t.Fatalf("warnings = %q, want the second flush's timeout, then the first's failed write", found)
	}
}

// Stop flushes the batch too, but archives and restarts nothing.
func TestStopDoesNotWarnAboutAnArchiveWhenItsFlushFails(t *testing.T) {
	h, writes, logs := startWithBatchedText(t)
	writes.fail.Store(true)

	_ = h.svc.Interrupt(context.Background(), testSession)

	if found := flushWarnings(logs); len(found) != 0 {
		t.Fatalf("warnings = %q, want none", found)
	}
}

func TestFlushOutputIsQuietWhenTheLastTextIsSaved(t *testing.T) {
	h, _, logs := startWithBatchedText(t)

	h.svc.FlushOutput(context.Background(), testSession)

	h.awaitSnapshot(t, func(s store.ConversationSnapshot) bool {
		return len(s.Messages) == 1 && s.Messages[0].Text == savedText+lastText
	})
	if found := flushWarnings(logs); len(found) != 0 {
		t.Fatalf("warnings = %q, want none", found)
	}
}
