package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
)

type hostSweepStore struct {
	sessions []domain.SessionRecord
	reviews  []domain.Review
	err      error
}

func (s hostSweepStore) GetSession(_ context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	if s.err != nil {
		return domain.SessionRecord{}, false, s.err
	}
	for _, rec := range s.sessions {
		if rec.ID == id {
			return rec, true, nil
		}
	}
	return domain.SessionRecord{}, false, nil
}

func (s hostSweepStore) GetReviewByID(_ context.Context, id string) (domain.Review, bool, error) {
	for _, review := range s.reviews {
		if review.ID == id {
			return review, true, nil
		}
	}
	return domain.Review{}, false, nil
}

func TestStartupRemovesOnlyUnownedChatHostFolders(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(data, "chat-hosts")
	now := time.Now()
	store := hostSweepStore{
		sessions: []domain.SessionRecord{{ID: "asleep", Mode: domain.SessionModeChat, HibernatedAt: &now}},
		reviews:  []domain.Review{{ID: "paused", ReviewerActivityState: domain.ActivityIdle}, {ID: "parked", ReviewerActivityState: domain.ActivityExited}},
	}
	for _, id := range []string{"orphan", "asleep", "review-paused", "review-parked"} {
		dir := filepath.Join(root, id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"acp-prompt.journal", "background-tasks.json"} {
			if err := os.WriteFile(filepath.Join(dir, name), []byte("fixture"), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := reconcilePersistentChatHosts(t.Context(), data, store, "current", slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "orphan")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("ownerless folder still present or inaccessible: %v", err)
	}
	for _, id := range []string{"asleep", "review-paused", "review-parked"} {
		for _, name := range []string{"acp-prompt.journal", "background-tasks.json"} {
			b, err := os.ReadFile(filepath.Join(root, id, name))
			if err != nil || string(b) != "fixture" {
				t.Errorf("%s recovery file %s: got %q, %v", id, name, b, err)
			}
		}
	}
}

func TestCurrentDesktopLaunchProtectsSideHostFolders(t *testing.T) {
	data := t.TempDir()
	for _, id := range []string{"btw-current-one", "btw-previous-one"} {
		if err := os.MkdirAll(filepath.Join(data, "chat-hosts", id), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := reconcilePersistentChatHosts(t.Context(), data, hostSweepStore{}, "current", slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "chat-hosts", "btw-current-one")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(data, "chat-hosts", "btw-previous-one")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("previous launch host folder: %v", err)
	}
}

func TestStartupRetiresAbandonedProviderHosts(t *testing.T) {
	if _, err := os.Stat("/bin/cat"); err != nil {
		t.Skipf("host process fixture unavailable: %v", err)
	}
	now := time.Now()
	for _, tc := range []struct {
		id         string
		store      hostSweepStore
		keepFolder bool
	}{
		{id: "btw-previous-unregistered"},
		{id: "hibernated", store: hostSweepStore{sessions: []domain.SessionRecord{
			{ID: "hibernated", Mode: domain.SessionModeChat, HibernatedAt: &now},
		}}, keepFolder: true},
		{id: "review-launch-interrupted", store: hostSweepStore{reviews: []domain.Review{
			{ID: "launch-interrupted", InterfaceMode: domain.ReviewerInterfaceChat},
		}}, keepFolder: true},
	} {
		t.Run(tc.id, func(t *testing.T) {
			assertStartupHostRetirement(t, tc.id, tc.store, tc.keepFolder)
		})
	}
}

func assertStartupHostRetirement(t *testing.T, id string, store hostSweepStore, keepFolder bool) {
	t.Helper()
	data := t.TempDir()
	workspace := t.TempDir()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	var hostErr error
	go func() {
		defer close(done)
		hostErr = persistenthost.Run(ctx, persistenthost.Config{
			SessionID: id, DataDir: data, Workdir: workspace, Argv: []string{"/bin/cat"},
		})
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("isolated host did not exit")
		}
	})
	deadline := time.After(5 * time.Second)
	timer := time.NewTicker(10 * time.Millisecond)
	defer timer.Stop()
	for {
		if _, found := persistenthost.HostPID(data, id); found {
			break
		}
		select {
		case <-deadline:
			t.Fatal("host did not publish its descriptor")
		case <-done:
			t.Fatalf("host exited before reconciliation: %v", hostErr)
		case <-timer.C:
		}
	}
	log := slog.New(slog.DiscardHandler)
	if err := retirePersistentChatHosts(t.Context(), data, store, "current", log); err != nil {
		t.Fatal(err)
	}
	if err := reconcilePersistentChatHosts(t.Context(), data, store, "current", log); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
		if hostErr != nil {
			t.Fatal(hostErr)
		}
	case <-time.After(2 * time.Second):
		t.Error("abandoned host survived startup reconciliation")
	}
	_, err := os.Stat(filepath.Join(data, "chat-hosts", id))
	if keepFolder {
		if err != nil {
			t.Errorf("durably owned host folder: %v, want retained after retirement", err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("abandoned host folder: %v, want removed after retirement", err)
	}
}

func TestPersistentHostSweepKeepsResumableHistoryAndSearch(t *testing.T) {
	ctx := t.Context()
	store, workers := newSleepingChatWorkers(t)
	worker := workers[0]
	data := t.TempDir()
	log := slog.New(slog.DiscardHandler)
	agent := &answeringChat{}
	newChat := func() *chatsvc.Service {
		return chatsvc.New(chatsvc.Options{Store: store, Sessions: store, NewID: uuid.NewString, Drivers: agent, Log: log})
	}
	cfg := chatsvc.StartConfig{
		SessionID: worker.ID, ProjectID: worker.ProjectID, Harness: worker.Harness,
		WorkspacePath: worker.Metadata.WorkspacePath,
	}
	first := newChat()
	t.Cleanup(func() { first.StopAll(context.Background()) })
	controller, err := first.Start(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	conversationID := controller.ConversationID()
	message := ports.ChatUserMessage{Text: "orchid fixture transcript", ClientMessageID: "one-prompt"}
	turn, err := first.Send(ctx, worker.ID, message)
	if err != nil {
		t.Fatal(err)
	}
	if err := first.Stop(ctx, worker.ID); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(data, "chat-hosts", string(worker.ID))
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"acp-prompt.journal", "background-tasks.json"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("resume fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := reconcilePersistentChatHosts(ctx, data, store, "current", log); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"acp-prompt.journal", "background-tasks.json"} {
		if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != "resume fixture" {
			t.Fatalf("preserved %s: %q, %v", name, b, err)
		}
	}
	second := newChat()
	t.Cleanup(func() { second.StopAll(context.Background()) })
	cfg.ProviderConversationID = "provider-thread"
	resumed, err := second.Start(ctx, cfg)
	if err != nil || resumed.ConversationID() != conversationID {
		t.Fatalf("resume lost the existing conversation: %v", err)
	}
	retry, err := second.Send(ctx, worker.ID, message)
	if err != nil || (retry.ID != "" && retry.ID != turn.ID) {
		t.Fatalf("retry of an old message returned %s, %v; want %s", retry.ID, err, turn.ID)
	}
	snapshot, err := store.LoadConversationSnapshot(ctx, conversationID)
	if err != nil || len(snapshot.Messages) != 1 || snapshot.Messages[0].Text != message.Text {
		t.Fatalf("restored transcript: %v, %v", snapshot.Messages, err)
	}
	hits, err := store.SearchConversationMessages(ctx, "orchid fixture")
	if err != nil || len(hits) != 1 || hits[0].MessageID != snapshot.Messages[0].ID {
		t.Fatalf("restored search: %v, %v", hits, err)
	}
	if len(agent.messages()) != 1 {
		t.Fatalf("provider received the prompt %d times", len(agent.messages()))
	}
}

func TestPersistentHostSweepRetainsFoldersWhenStoreIsUnavailable(t *testing.T) {
	data := t.TempDir()
	root := filepath.Join(data, "chat-hosts")
	for _, name := range []string{"unknown-owner", "orphan"} {
		if err := os.MkdirAll(filepath.Join(root, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	log := slog.New(slog.DiscardHandler)
	if err := reconcilePersistentChatHosts(t.Context(), data, hostSweepStore{err: errors.New("store unavailable")}, "", log); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "unknown-owner")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "orphan")); err != nil {
		t.Fatal(err)
	}
}
