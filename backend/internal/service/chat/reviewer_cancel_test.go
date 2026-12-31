package chat_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	reviewcore "github.com/aoagents/agent-orchestrator/backend/internal/review"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	reviewsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/review"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// Exercise the launcher boundary with real owner-scoped controllers and SQLite.
type reviewerCancelBridge struct {
	reviewcore.ReviewerChatController
	svc *chatsvc.Service
}

func (b reviewerCancelBridge) InterruptReviewChat(ctx context.Context, id string) error {
	return b.svc.InterruptForOwner(ctx, domain.ReviewConversationOwner(id))
}

func (b reviewerCancelBridge) StopReviewChat(ctx context.Context, id string) error {
	return b.svc.StopForOwner(ctx, domain.ReviewConversationOwner(id))
}

type interruptingReviewConversation struct{ *fakeConversation }

func (c interruptingReviewConversation) Interrupt(_ context.Context, turn string) error {
	c.emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: turn, TurnState: domain.TurnStateInterrupted})
	return nil
}

func TestSidebarReviewCancelKeepsChatUsableAndWorkerIsolated(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	now := time.Now().UTC()
	if err := st.UpsertReview(ctx, domain.Review{ID: "review-stop", SessionID: testSession, ProjectID: testProject,
		Harness: domain.ReviewerCodex, InterfaceMode: domain.ReviewerInterfaceChat, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	worker, reviewer := newFakeConversation(), newFakeConversation()
	for _, provider := range []*fakeConversation{worker, reviewer} {
		provider.onSend = func(turn string) {
			provider.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: turn})
		}
	}
	var closed atomic.Bool
	reviewer.onClose = func() { closed.Store(true) }
	var ids atomic.Uint64
	svc := chatsvc.New(chatsvc.Options{Store: st, Sessions: st, Reader: fullSnapshotReader(st), Log: slog.New(slog.DiscardHandler),
		NewID: func() string { return fmt.Sprintf("review-stop-%d", ids.Add(1)) },
		Drivers: fakeRegistry{driver: fakeDriver{start: func(cfg ports.ChatStartConfig) (ports.ChatConversation, error) {
			if cfg.SessionID == testSession {
				return worker, nil
			}
			return interruptingReviewConversation{reviewer}, nil
		}}}})
	t.Cleanup(func() { svc.StopAll(context.Background()) })
	owner := domain.ReviewConversationOwner("review-stop")
	for _, o := range []domain.ConversationOwner{domain.SessionConversationOwner(testSession), owner} {
		if _, err := svc.Start(ctx, chatsvc.StartConfig{Owner: o, SessionID: testSession, ProjectID: testProject,
			Harness: domain.HarnessCodex, WorkspacePath: t.TempDir()}); err != nil {
			t.Fatal(err)
		}
		if _, err := svc.SendForOwner(ctx, o, ports.ChatUserMessage{Text: "running"}); err != nil {
			t.Fatal(err)
		}
	}
	conversation, err := st.ConversationForReview(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	awaitStoreSnapshot(t, st, conversation.ID, func(s store.ConversationSnapshot) bool {
		return len(s.Turns) == 1 && s.Turns[0].State == domain.TurnStateRunning
	})
	if _, err := svc.SendForOwner(ctx, owner, ports.ChatUserMessage{Text: "queued"}); err != nil {
		t.Fatal(err)
	}
	launcher := reviewcore.NewLauncher(nil, nil, t.TempDir(), reviewcore.WithReviewerChat(reviewerCancelBridge{svc: svc}))
	if err := launcher.Cancel(ctx, "review-chat:review-stop", domain.ReviewerCodex); err != nil {
		t.Fatal(err)
	}
	snapshot := awaitStoreSnapshot(t, st, conversation.ID, func(s store.ConversationSnapshot) bool {
		return len(s.Turns) == 2 && s.Turns[0].State.Terminal() && s.Turns[1].State.Terminal()
	})
	for _, turn := range snapshot.Turns {
		if turn.State != domain.TurnStateInterrupted || turn.ErrorMessage != "" {
			t.Fatalf("cancelled turn = %+v; want interrupted without an error", turn)
		}
	}
	if closed.Load() || !svc.HasLiveControllerForOwner(owner) || len(reviewer.sentTexts()) != 1 {
		t.Fatal("Stop must retain the controller and cancel queued review work")
	}
	workerSnapshot, err := svc.Snapshot(ctx, testSession)
	if err != nil || len(workerSnapshot.Turns) != 1 || workerSnapshot.Turns[0].State != domain.TurnStateRunning {
		t.Fatalf("worker changed during reviewer cancellation: %+v, %v", workerSnapshot, err)
	}
	if _, err := svc.SendForOwner(ctx, owner, ports.ChatUserMessage{Text: "continue"}); err != nil {
		t.Fatalf("Chat unusable after Stop: %v", err)
	}
	if err := launcher.Destroy(ctx, "review-chat:review-stop"); err != nil {
		t.Fatal(err)
	}
	if !closed.Load() || svc.HasLiveControllerForOwner(owner) || !svc.HasLiveChatController(testSession) {
		t.Fatal("Archive teardown must close only the reviewer")
	}
}

// The tests below run the real review engine and Chat service over real SQLite,
// with a fake provider, so a review pass is followed from trigger to settlement.

type reviewPassBridge struct{ reviewerCancelBridge }

func (b reviewPassBridge) SupportsReviewChat(domain.AgentHarness) bool { return true }

func (b reviewPassBridge) PreflightReviewChat(ctx context.Context, harness domain.AgentHarness, workspace string) error {
	return b.svc.PreflightReviewChat(ctx, harness, workspace)
}

func (b reviewPassBridge) RestoreReviewChat(ctx context.Context, cfg reviewcore.ReviewerChatStart) (string, error) {
	started, err := b.svc.StartChat(ctx, chatsvc.StartConfig{
		Owner: domain.ReviewConversationOwner(cfg.ReviewID), SessionID: cfg.WorkerID, ProjectID: cfg.ProjectID,
		Kind: domain.KindWorker, Harness: cfg.Harness, DataDir: cfg.DataDir, WorkspacePath: cfg.WorkspacePath,
		Model: cfg.Model, Effort: cfg.Effort, SystemPrompt: cfg.SystemPrompt, ProviderConversationID: cfg.ProviderConversationID,
	})
	if err != nil {
		return "", err
	}
	return started.ProviderConversationID, nil
}

func (b reviewPassBridge) StartReviewChat(ctx context.Context, cfg reviewcore.ReviewerChatStart) (string, error) {
	providerID, err := b.RestoreReviewChat(ctx, cfg)
	if err != nil {
		return "", err
	}
	return providerID, b.SendReviewChat(ctx, cfg.ReviewID, cfg.Prompt, cfg.BatchID)
}

func (b reviewPassBridge) SendReviewChat(ctx context.Context, reviewID, message, batchID string) error {
	_, err := b.svc.SendForOwner(ctx, domain.ReviewConversationOwner(reviewID), ports.ChatUserMessage{
		Text: message, Origin: domain.MessageOriginDaemon, ClientMessageID: reviewcore.BatchMessageID(batchID),
	})
	return err
}

func (b reviewPassBridge) ReviewChatAlive(reviewID string) bool {
	return b.svc.HasLiveControllerForOwner(domain.ReviewConversationOwner(reviewID))
}

func (b reviewPassBridge) StopIdleReviewChat(ctx context.Context, review domain.Review, cutoff, runSettledAt time.Time) error {
	return b.svc.StopIdleReviewChat(ctx, review, cutoff, runSettledAt)
}

type chatOnlyReviewer struct{ ports.Reviewer }

func (chatOnlyReviewer) ReviewChatHarness() domain.AgentHarness { return domain.HarnessCodex }

func (chatOnlyReviewer) ReviewMessage(_ context.Context, inv ports.ReviewInvocation) (string, error) {
	return inv.Prompt, nil
}

type chatOnlyReviewers struct{}

func (chatOnlyReviewers) Reviewer(domain.ReviewerHarness) (ports.Reviewer, bool) {
	return chatOnlyReviewer{}, true
}

type reviewPassPRs []domain.PullRequest

func (p *reviewPassPRs) ListPRsBySession(context.Context, domain.SessionID) ([]domain.PullRequest, error) {
	return *p, nil
}

func (p *reviewPassPRs) add(number int) {
	*p = append(*p, domain.PullRequest{URL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number), Number: number, HeadSHA: fmt.Sprintf("head-%d", number)})
}

type reviewPassFixture struct {
	now       func() time.Time
	t         *testing.T
	store     *sqlite.Store
	chat      *chatsvc.Service
	engine    *reviewcore.Engine
	reviews   *reviewsvc.Service
	worker    domain.SessionID
	prs       *reviewPassPRs
	mu        sync.Mutex
	providers []*fakeConversation
	// deferred makes the reviewer's agent prepare a send and start it separately,
	// as an ACP agent does.
	deferred bool
	// hostSurvives keeps the reviewer's provider process running across a daemon restart.
	hostSurvives      bool
	ids               atomic.Uint64
	dataDir           string
	configureProvider func(*hostedReviewConversation)
	stopIdleHost      func(context.Context, domain.SessionID) error
	idleHostGone      func(domain.SessionID) bool
}

type hostedReviewConversation struct {
	interruptingReviewConversation
	survives, reconnected bool
	idleReady             func() bool
	idleStop              func() error
}

func (c hostedReviewConversation) CanHibernate(context.Context) (bool, error) {
	return c.idleReady == nil || c.idleReady(), nil
}

func (c hostedReviewConversation) Hibernate() error {
	if c.idleStop != nil {
		return c.idleStop()
	}
	return c.Close()
}

func (c hostedReviewConversation) PreservesProviderOnClose() bool { return c.survives }

func (c hostedReviewConversation) ReconnectedLive() bool { return c.reconnected }

type deferredReviewConversation struct{ interruptingReviewConversation }

func (c deferredReviewConversation) StartDeferredTurn(turn string) error {
	c.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: turn})
	return nil
}

func (deferredReviewConversation) DiscardDeferredTurn(string) {}

func newReviewPassFixture(t *testing.T) *reviewPassFixture {
	t.Helper()
	st := openStore(t)
	now := time.Now().UTC()
	worker, err := st.CreateSession(context.Background(), domain.SessionRecord{
		ProjectID: testProject, Kind: domain.KindWorker, Harness: domain.HarnessCodex, ReviewerHarness: domain.ReviewerCodex, Mode: domain.SessionModeChat,
		Metadata: domain.SessionMetadata{WorkspacePath: t.TempDir()}, AutoReviewEnabled: true,
		Activity:  domain.Activity{State: domain.ActivityIdle, LastActivityAt: now.Add(-time.Hour)},
		CreatedAt: now, UpdatedAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	f := &reviewPassFixture{t: t, store: st, worker: worker.ID, prs: &reviewPassPRs{}, dataDir: t.TempDir()}
	f.prs.add(1)
	f.connect()
	t.Cleanup(func() { f.chat.StopAll(context.Background()) })
	return f
}

// connect gives the fixture the Chat service and review engine one daemon has.
func (f *reviewPassFixture) connect() {
	st := f.store
	start := func(resumed string) (ports.ChatConversation, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		provider := newFakeConversation()
		number := len(f.providers) + 1
		provider.providerConversationID = fmt.Sprintf("review-thread-%d", number)
		if resumed != "" {
			provider.providerConversationID = resumed
		}
		provider.turnSeq = number * 100
		provider.onSend = func(turn string) {
			provider.emit(ports.ChatEvent{Kind: ports.ChatEventTurnStarted, ProviderTurnID: turn})
		}
		f.providers = append(f.providers, provider)
		if f.deferred {
			provider.onSend = nil
			return deferredReviewConversation{interruptingReviewConversation{provider}}, nil
		}
		hosted := hostedReviewConversation{interruptingReviewConversation: interruptingReviewConversation{provider},
			survives: f.hostSurvives, reconnected: f.hostSurvives && resumed != ""}
		if f.configureProvider != nil {
			f.configureProvider(&hosted)
		}
		return hosted, nil
	}
	f.chat = chatsvc.New(chatsvc.Options{Store: st, Sessions: st, Reader: fullSnapshotReader(st), Log: slog.New(slog.DiscardHandler), Now: f.now,
		StopProviderHost: f.stopIdleHost, ProviderHostGone: f.idleHostGone,
		NewID: func() string { return fmt.Sprintf("review-pass-%d", f.ids.Add(1)) },
		Drivers: fakeRegistry{driver: fakeDriver{
			start: func(ports.ChatStartConfig) (ports.ChatConversation, error) { return start("") },
			resume: func(cfg ports.ChatResumeConfig) (ports.ChatConversation, error) {
				return start(cfg.ProviderConversationID)
			},
		}}})
	bridge := reviewPassBridge{reviewerCancelBridge{svc: f.chat}}
	launcher := reviewcore.NewLauncher(chatOnlyReviewers{}, nil, f.dataDir, reviewcore.WithReviewerChat(bridge))
	f.engine = reviewcore.New(reviewcore.Deps{Store: st, Sessions: st, PRs: f.prs, Launcher: launcher, Clock: f.now})
	var opts []reviewsvc.Option
	if f.now != nil {
		opts = append(opts, reviewsvc.WithClock(f.now))
	}
	f.reviews = reviewsvc.New(f.engine, st, opts...)
}

// restartDaemon boots the next daemon through reviewer recovery and its first observations.
func (f *reviewPassFixture) restartDaemon(quit bool) {
	f.t.Helper()
	ctx := context.Background()
	if quit {
		if err := f.chat.TerminateAll(ctx); err != nil {
			f.t.Fatal(err)
		}
	} else {
		f.chat.StopAll(ctx)
	}
	f.connect()
	if err := f.engine.RecoverChatReviewers(ctx); err != nil {
		f.t.Fatal(err)
	}
	for _, boot := range []bool{true, false} {
		if err := f.engine.ApplyReviewerObservations(ctx, ports.ReviewerObservationPass{Boot: boot}); err != nil {
			f.t.Fatal(err)
		}
	}
}

func (f *reviewPassFixture) provider(i int) *fakeConversation {
	f.t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.providers) {
		f.t.Fatalf("provider %d never started", i+1)
	}
	return f.providers[i]
}

func (f *reviewPassFixture) trigger(opts reviewcore.TriggerOptions) reviewcore.TriggerResult {
	f.t.Helper()
	result, err := f.engine.TriggerWithOptions(context.Background(), f.worker, opts)
	if err != nil {
		f.t.Fatal(err)
	}
	return result
}

// queueSecondPass triggers a review of a second PR while the first is running.
func (f *reviewPassFixture) queueSecondPass() domain.ReviewRun {
	f.t.Helper()
	f.prs.add(2)
	second := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerManual})
	if len(second.CreatedRuns) != 1 {
		f.t.Fatalf("created runs = %+v", second.CreatedRuns)
	}
	f.awaitTurns(domain.TurnStateRunning, domain.TurnStateQueued)
	return second.CreatedRuns[0]
}

func (f *reviewPassFixture) reviewID() string {
	f.t.Helper()
	review, ok, err := f.store.GetReviewBySessionAndHarness(context.Background(), f.worker, domain.ReviewerCodex)
	if err != nil || !ok {
		f.t.Fatalf("review row: found=%v err=%v", ok, err)
	}
	return review.ID
}

func (f *reviewPassFixture) awaitTurns(states ...domain.TurnState) {
	f.t.Helper()
	conversation, err := f.store.ConversationForReview(context.Background(), f.reviewID())
	if err != nil {
		f.t.Fatal(err)
	}
	f.awaitConversationTurns(conversation.ID, states...)
}

func (f *reviewPassFixture) awaitConversationTurns(conversationID string, states ...domain.TurnState) {
	f.t.Helper()
	awaitStoreSnapshot(f.t, f.store, conversationID, func(s store.ConversationSnapshot) bool {
		if len(s.Turns) != len(states) {
			return false
		}
		for i, turn := range s.Turns {
			if turn.State != states[i] {
				return false
			}
		}
		return true
	})
}

func (f *reviewPassFixture) finishTurn(provider int, turn string, state domain.TurnState) {
	f.t.Helper()
	f.provider(provider).emit(ports.ChatEvent{Kind: ports.ChatEventTurnCompleted, ProviderTurnID: turn, TurnState: state})
}

func (f *reviewPassFixture) submit(runID string) {
	f.t.Helper()
	if _, err := f.reviews.Submit(context.Background(), f.worker, runID, domain.VerdictApproved, "", ""); err != nil {
		f.t.Fatal(err)
	}
}

func (f *reviewPassFixture) wantRun(id string, status domain.ReviewRunStatus, reason domain.ReviewFailureReason) {
	f.t.Helper()
	run, ok, err := f.store.GetReviewRun(context.Background(), id)
	if err != nil || !ok {
		f.t.Fatalf("run %s: found=%v err=%v", id, ok, err)
	}
	if run.Status != status || run.FailureReason != reason {
		f.t.Errorf("run for %s = %s (%q), want %s (%q)", run.PRURL, run.Status, run.FailureReason, status, reason)
	}
}

// A running Chat pass carries the time of its own turn's latest stored work,
// read from the conversation, and a pass still waiting in the queue carries none.
func TestRunningReviewPassShowsWhenItsTurnLastWorked(t *testing.T) {
	f := newReviewPassFixture(t)
	first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
	f.awaitTurns(domain.TurnStateRunning)
	second := f.queueSecondPass()

	lastActivity := func(engine *reviewcore.Engine, id string) time.Time {
		t.Helper()
		listed, err := engine.List(context.Background(), f.worker)
		if err != nil {
			t.Fatal(err)
		}
		for _, run := range listed.Runs {
			if run.ID == id && run.LastActivityAt != nil {
				return *run.LastActivityAt
			}
		}
		return time.Time{}
	}
	worksAfter := func(after time.Time) time.Time {
		t.Helper()
		var at time.Time
		deadline := time.Now().Add(5 * time.Second)
		for at = lastActivity(f.engine, first.Run.ID); !at.After(after); at = lastActivity(f.engine, first.Run.ID) {
			if time.Now().After(deadline) {
				t.Fatalf("last activity = %v, want one after %v", at, after)
			}
			time.Sleep(10 * time.Millisecond)
		}
		return at
	}

	started := worksAfter(time.Time{})
	time.Sleep(10 * time.Millisecond)
	f.provider(0).emit(ports.ChatEvent{Kind: ports.ChatEventActivityStarted, ProviderTurnID: "provider-turn-101", ProviderItemID: "item-1", ActivityKind: domain.ActivityKindCommand, ActivityStatus: domain.ActivityStatusRunning, Summary: "go test"})
	worked := worksAfter(started)
	if got := lastActivity(f.engine, second.ID); !got.IsZero() {
		t.Fatalf("queued pass shows activity at %v", got)
	}
	restarted := reviewcore.New(reviewcore.Deps{Store: f.store, Sessions: f.store, PRs: f.prs, Launcher: reviewcore.NewLauncher(chatOnlyReviewers{}, nil, t.TempDir(), reviewcore.WithReviewerChat(reviewPassBridge{reviewerCancelBridge{svc: f.chat}}))})
	if got := lastActivity(restarted, first.Run.ID); !got.Equal(worked) {
		t.Fatalf("after a restart last activity = %v, want %v", got, worked)
	}

	// Two waiting passes are sent as one turn; both show that turn's work.
	f.prs.add(3)
	third := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerManual}).CreatedRuns[0]
	f.awaitTurns(domain.TurnStateRunning, domain.TurnStateQueued, domain.TurnStateQueued)
	f.submit(first.Run.ID)
	f.finishTurn(0, "provider-turn-101", domain.TurnStateCompleted)
	// The snapshot lists the folded turn no longer.
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateRunning)
	for _, id := range []string{second.ID, third.ID} {
		deadline := time.Now().Add(5 * time.Second)
		for lastActivity(f.engine, id).IsZero() {
			if time.Now().After(deadline) {
				t.Fatalf("pass %s of the shared turn shows no activity", id)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
}

func TestQueuedReviewPassFinishesAfterTheFirst(t *testing.T) {
	f := newReviewPassFixture(t)
	first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
	f.awaitTurns(domain.TurnStateRunning)
	// The first pass has its verdict but its turn is still ending.
	f.submit(first.Run.ID)
	second := f.trigger(reviewcore.TriggerOptions{Rerun: true})
	f.awaitTurns(domain.TurnStateRunning, domain.TurnStateQueued)
	f.finishTurn(0, "provider-turn-101", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateRunning)
	f.submit(second.Run.ID)
	f.finishTurn(0, "provider-turn-102", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateCompleted)
	f.wantRun(second.Run.ID, domain.ReviewRunCompleted, "")
}

func TestQueuedReviewPassFinishesAfterOnlyTheFirstTurnIsCancelled(t *testing.T) {
	f := newReviewPassFixture(t)
	first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
	f.awaitTurns(domain.TurnStateRunning)
	second := f.queueSecondPass()
	// The provider ends the first turn on its own: nobody pressed Stop. An
	// interrupted turn does not send what is queued behind it.
	f.finishTurn(0, "provider-turn-101", domain.TurnStateInterrupted)
	f.awaitTurns(domain.TurnStateInterrupted, domain.TurnStateQueued)
	f.wantRun(first.Run.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
	f.wantRun(second.ID, domain.ReviewRunRunning, "")

	// A message in the reviewer conversation sends the waiting queue: the queued
	// pass and the message go out as one turn.
	if _, err := f.chat.SendForOwner(context.Background(), domain.ReviewConversationOwner(f.reviewID()),
		ports.ChatUserMessage{Text: "continue", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	f.awaitTurns(domain.TurnStateInterrupted, domain.TurnStateRunning)
	f.submit(second.ID)
	f.finishTurn(0, "provider-turn-102", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateInterrupted, domain.TurnStateCompleted)
	f.wantRun(second.ID, domain.ReviewRunCompleted, "")

	// A later run finishes too.
	later := f.trigger(reviewcore.TriggerOptions{Rerun: true})
	if len(later.CreatedRuns) != 2 {
		t.Fatalf("created runs = %+v", later.CreatedRuns)
	}
	f.awaitTurns(domain.TurnStateInterrupted, domain.TurnStateCompleted, domain.TurnStateRunning)
	for _, run := range later.CreatedRuns {
		f.submit(run.ID)
	}
	f.finishTurn(0, "provider-turn-103", domain.TurnStateCompleted)
	for _, run := range later.CreatedRuns {
		f.wantRun(run.ID, domain.ReviewRunCompleted, "")
	}
}

func TestStoppingReviewerConversationSettlesItsQueuedPass(t *testing.T) {
	f := newReviewPassFixture(t)
	first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
	f.awaitTurns(domain.TurnStateRunning)
	second := f.queueSecondPass()
	// Stop in the reviewer conversation cancels the running turn and the queue.
	if err := f.chat.InterruptForOwner(context.Background(), domain.ReviewConversationOwner(f.reviewID())); err != nil {
		t.Fatal(err)
	}
	f.awaitTurns(domain.TurnStateInterrupted, domain.TurnStateInterrupted)
	f.wantRun(first.Run.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
	f.wantRun(second.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
}

func TestReplacedRunningReviewerCompletesItsPasses(t *testing.T) {
	f := newReviewPassFixture(t)
	first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
	f.awaitTurns(domain.TurnStateRunning)
	second := f.queueSecondPass()
	f.prs.add(3)
	// A second configuration replaces the reviewer: one running pass, one
	// queued behind it and one new.
	replaced := f.trigger(reviewcore.TriggerOptions{Config: domain.AgentConfig{Effort: "medium"}})
	if len(replaced.CreatedRuns) != 1 {
		t.Fatalf("created runs = %+v", replaced.CreatedRuns)
	}
	if sent := f.provider(1).sentTexts(); len(sent) != 1 {
		t.Fatalf("replacement reviewer received %d tasks, want 1", len(sent))
	}
	passes := []string{first.Run.ID, second.ID, replaced.CreatedRuns[0].ID}
	for _, id := range passes {
		f.wantRun(id, domain.ReviewRunRunning, "")
		f.submit(id)
	}
	f.finishTurn(1, "provider-turn-201", domain.TurnStateCompleted)
	for _, id := range passes {
		f.wantRun(id, domain.ReviewRunCompleted, "")
	}
}

// foldThirdPass leaves passes for PRs 2 and 3, triggered separately, sharing the
// running turn provider-turn-102: PR 2's task leads it and PR 3's is folded in.
func (f *reviewPassFixture) foldThirdPass() (leader, folded domain.ReviewRun) {
	f.t.Helper()
	waiting := f.queuePasses(2)
	f.finishTurn(0, "provider-turn-101", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateRunning)
	return waiting[0], waiting[1]
}

func TestSharedReviewTurnSettlesEveryUnsubmittedPass(t *testing.T) {
	for _, tc := range []struct {
		name                       string
		submitLeader, submitFolded bool
		stop                       bool
		state                      domain.TurnState
	}{
		{name: "turn completed", state: domain.TurnStateCompleted},
		{name: "turn failed", state: domain.TurnStateFailed},
		{name: "turn interrupted", state: domain.TurnStateInterrupted},
		{name: "stopped in the reviewer chat", stop: true, state: domain.TurnStateInterrupted},
		{name: "only the leading pass submitted", submitLeader: true, state: domain.TurnStateCompleted},
		{name: "only the folded pass submitted", submitFolded: true, state: domain.TurnStateCompleted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewPassFixture(t)
			leader, folded := f.foldThirdPass()
			if tc.submitLeader {
				f.submit(leader.ID)
			}
			if tc.submitFolded {
				f.submit(folded.ID)
			}
			if tc.stop {
				if err := f.chat.InterruptForOwner(context.Background(), domain.ReviewConversationOwner(f.reviewID())); err != nil {
					t.Fatal(err)
				}
			} else {
				f.finishTurn(0, "provider-turn-102", tc.state)
			}
			f.awaitTurns(domain.TurnStateCompleted, tc.state)
			want := func(id string, submitted bool) {
				t.Helper()
				if submitted {
					f.wantRun(id, domain.ReviewRunCompleted, "")
				} else {
					f.wantRun(id, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
				}
			}
			want(leader.ID, tc.submitLeader)
			want(folded.ID, tc.submitFolded)
		})
	}
}

func TestReviewPassFoldedUnderAPersonsMessageSettlesWithItsTurn(t *testing.T) {
	f := newReviewPassFixture(t)
	f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
	f.awaitTurns(domain.TurnStateRunning)
	queued := f.queueSecondPass()
	f.finishTurn(0, "provider-turn-101", domain.TurnStateInterrupted)
	f.awaitTurns(domain.TurnStateInterrupted, domain.TurnStateQueued)
	if _, err := f.chat.SendForOwner(context.Background(), domain.ReviewConversationOwner(f.reviewID()),
		ports.ChatUserMessage{Text: "continue", Origin: domain.MessageOriginHuman}); err != nil {
		t.Fatal(err)
	}
	f.awaitTurns(domain.TurnStateInterrupted, domain.TurnStateRunning)
	f.finishTurn(0, "provider-turn-102", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateInterrupted, domain.TurnStateCompleted)
	f.wantRun(queued.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
}

func TestEndedReviewTurnLeavesThePassWaitingForAnotherTurn(t *testing.T) {
	f := newReviewPassFixture(t)
	leader, folded := f.foldThirdPass()
	f.prs.add(4)
	waiting := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerManual}).CreatedRuns[0]
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateRunning, domain.TurnStateQueued)
	// An interrupted turn does not send what is queued behind it.
	f.finishTurn(0, "provider-turn-102", domain.TurnStateInterrupted)
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateInterrupted, domain.TurnStateQueued)
	f.wantRun(leader.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
	f.wantRun(folded.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
	f.wantRun(waiting.ID, domain.ReviewRunRunning, "")
}

// queuePasses leaves count passes queued behind a submitted one whose turn still runs.
func (f *reviewPassFixture) queuePasses(count int) []domain.ReviewRun {
	f.t.Helper()
	first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
	f.awaitTurns(domain.TurnStateRunning)
	waiting := []domain.ReviewRun{f.queueSecondPass()}
	states := []domain.TurnState{domain.TurnStateRunning, domain.TurnStateQueued}
	for len(waiting) < count {
		f.prs.add(len(waiting) + 2)
		waiting = append(waiting, f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerManual}).CreatedRuns[0])
		states = append(states, domain.TurnStateQueued)
		f.awaitTurns(states...)
	}
	f.submit(first.Run.ID)
	return waiting
}

func (f *reviewPassFixture) failSends(provider int, err error) {
	p := f.provider(provider)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.sendErr = err
}

// afterFailedSend waits out the drain that hit the failing send: a send takes its lock.
func (f *reviewPassFixture) afterFailedSend(provider int, owner domain.ConversationOwner) {
	f.t.Helper()
	f.failSends(provider, nil)
	if _, err := f.chat.SendForOwner(context.Background(), owner,
		ports.ChatUserMessage{Text: "status", Origin: domain.MessageOriginHuman}); err != nil {
		f.t.Fatal(err)
	}
}

func TestRefusedQueuedReviewSendFailsItsPasses(t *testing.T) {
	refused := refusedError{msg: "provider declined the task"}
	setting := &ports.ChatSettingRefusedError{Setting: "model", Value: "Sample", Cause: ports.ErrChatConfigOptionInvalid}
	for _, tc := range []struct {
		name   string
		err    error
		passes int
	}{
		{name: "one queued pass", err: refused, passes: 1},
		{name: "two queued passes sent together", err: refused, passes: 2},
		{name: "refused setting", err: setting, passes: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewPassFixture(t)
			waiting := f.queuePasses(tc.passes)
			f.failSends(0, tc.err)
			f.finishTurn(0, "provider-turn-101", domain.TurnStateCompleted)
			states := []domain.TurnState{domain.TurnStateCompleted}
			for range waiting {
				states = append(states, domain.TurnStateFailed)
			}
			f.awaitTurns(states...)
			f.afterFailedSend(0, domain.ReviewConversationOwner(f.reviewID()))
			for _, run := range waiting {
				f.wantRun(run.ID, domain.ReviewRunFailed, domain.ReviewFailureLaunchFailed)
			}
		})
	}
}

// undeliveredError is a send a driver knows did not arrive, without it being a
// refusal an ordinary chat would report.
type undeliveredError struct{}

func (undeliveredError) Error() string         { return "turn/start: codex app-server error -32600" }
func (undeliveredError) ChatUndelivered() bool { return true }

// No verdict can follow a task that never arrived, so its pass fails at once.
func TestUndeliveredQueuedReviewSendFailsItsPasses(t *testing.T) {
	for _, tc := range []struct {
		name     string
		err      error
		deferred bool
	}{
		{name: "turn start rejected", err: undeliveredError{}},
		{name: "agent fails before the prompt is sent", err: errors.New(`set ACP session option "model": internal error`), deferred: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewPassFixture(t)
			f.deferred = tc.deferred
			waiting := f.queuePasses(2)
			f.failSends(0, tc.err)
			f.finishTurn(0, "provider-turn-101", domain.TurnStateCompleted)
			f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateFailed, domain.TurnStateFailed)
			f.afterFailedSend(0, domain.ReviewConversationOwner(f.reviewID()))
			for _, run := range waiting {
				f.wantRun(run.ID, domain.ReviewRunFailed, domain.ReviewFailureLaunchFailed)
			}

			// A review queued now starts, and the failed tasks are never sent.
			f.prs.add(4)
			later := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerManual}).CreatedRuns[0]
			f.finishTurn(0, "provider-turn-102", domain.TurnStateCompleted)
			f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateFailed, domain.TurnStateFailed,
				domain.TurnStateCompleted, domain.TurnStateRunning)
			f.wantRun(later.ID, domain.ReviewRunRunning, "")
			sent := f.provider(0).sentTexts()
			if len(sent) != 3 || !strings.Contains(sent[2], later.ID) {
				t.Fatalf("sent = %q, want the first task, status and the later review", sent)
			}
			for _, run := range waiting {
				if strings.Contains(strings.Join(sent, "\n"), run.ID) {
					t.Errorf("the failed task for %s was sent", run.PRURL)
				}
			}
		})
	}
}

// A send that may have arrived can still bring a verdict, which a failed run rejects.
func TestUncertainQueuedReviewSendStillAcceptsItsVerdict(t *testing.T) {
	f := newReviewPassFixture(t)
	waiting := f.queuePasses(2)
	f.failSends(0, errors.New("connection reset before response"))
	f.finishTurn(0, "provider-turn-101", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateFailed, domain.TurnStateFailed)
	f.afterFailedSend(0, domain.ReviewConversationOwner(f.reviewID()))
	for _, run := range waiting {
		f.wantRun(run.ID, domain.ReviewRunRunning, "")
		f.submit(run.ID)
		f.wantRun(run.ID, domain.ReviewRunCompleted, "")
	}
}

func TestRefusedQueuedWorkerMessageLeavesReviewPassesRunning(t *testing.T) {
	ctx := context.Background()
	f := newReviewPassFixture(t)
	leader, folded := f.foldThirdPass()
	owner := domain.SessionConversationOwner(f.worker)
	if _, err := f.chat.Start(ctx, chatsvc.StartConfig{Owner: owner, SessionID: f.worker, ProjectID: testProject,
		Harness: domain.HarnessCodex, WorkspacePath: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"one", "two"} {
		if _, err := f.chat.SendForOwner(ctx, owner, ports.ChatUserMessage{Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := f.chat.Snapshot(ctx, f.worker)
	if err != nil {
		t.Fatal(err)
	}
	conversationID := snapshot.Conversation.ID
	f.awaitConversationTurns(conversationID, domain.TurnStateRunning, domain.TurnStateQueued)
	f.failSends(1, refusedError{msg: "provider declined the message"})
	f.finishTurn(1, "provider-turn-201", domain.TurnStateCompleted)
	f.awaitConversationTurns(conversationID, domain.TurnStateCompleted, domain.TurnStateFailed)
	f.afterFailedSend(1, owner)
	snapshot, err = f.chat.Snapshot(ctx, f.worker)
	if err != nil {
		t.Fatal(err)
	}
	if got := snapshot.Turns[1].ErrorMessage; got != "provider declined the message" {
		t.Errorf("refused message error = %q", got)
	}
	f.wantRun(leader.ID, domain.ReviewRunRunning, "")
	f.wantRun(folded.ID, domain.ReviewRunRunning, "")
}

// A worker's own chat folds queued messages the same way. Its turns ending must
// not touch the passes its reviewer is still working on.
func TestSharedWorkerChatTurnLeavesReviewPassesRunning(t *testing.T) {
	ctx := context.Background()
	f := newReviewPassFixture(t)
	leader, folded := f.foldThirdPass()
	owner := domain.SessionConversationOwner(f.worker)
	if _, err := f.chat.Start(ctx, chatsvc.StartConfig{Owner: owner, SessionID: f.worker, ProjectID: testProject,
		Harness: domain.HarnessCodex, WorkspacePath: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	for _, text := range []string{"one", "two", "three"} {
		if _, err := f.chat.SendForOwner(ctx, owner, ports.ChatUserMessage{Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	snapshot, err := f.chat.Snapshot(ctx, f.worker)
	if err != nil {
		t.Fatal(err)
	}
	conversationID := snapshot.Conversation.ID
	f.awaitConversationTurns(conversationID, domain.TurnStateRunning, domain.TurnStateQueued, domain.TurnStateQueued)
	f.finishTurn(1, "provider-turn-201", domain.TurnStateCompleted)
	f.awaitConversationTurns(conversationID, domain.TurnStateCompleted, domain.TurnStateRunning)
	f.finishTurn(1, "provider-turn-202", domain.TurnStateCompleted)
	f.awaitConversationTurns(conversationID, domain.TurnStateCompleted, domain.TurnStateCompleted)
	f.wantRun(leader.ID, domain.ReviewRunRunning, "")
	f.wantRun(folded.ID, domain.ReviewRunRunning, "")
}

// A new reviewer process is never sent the last one's tasks, so no verdict can follow.
func TestRestartedReviewerFailsThePassesItsLastProcessHad(t *testing.T) {
	for _, tc := range []struct {
		name                               string
		quit, reconnectFirst, submitLeader bool
	}{
		{name: "daemon and provider killed"},
		{name: "desktop quit", quit: true},
		{name: "provider killed after a reconnect", reconnectFirst: true},
		{name: "one verdict already given", submitLeader: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newReviewPassFixture(t)
			// A killed daemon leaves its turns open; a quit fails them on the way out.
			f.hostSurvives = !tc.quit
			first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
			f.awaitTurns(domain.TurnStateRunning)
			second := f.queueSecondPass()
			if tc.reconnectFirst {
				f.restartDaemon(false)
			}
			if tc.submitLeader {
				f.submit(first.Run.ID)
			}
			f.hostSurvives = false
			f.restartDaemon(tc.quit)
			f.awaitTurns(domain.TurnStateFailed, domain.TurnStateFailed)
			if tc.submitLeader {
				f.wantRun(first.Run.ID, domain.ReviewRunCompleted, "")
			} else {
				f.wantRun(first.Run.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
			}
			f.wantRun(second.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)

			f.prs.add(3)
			later := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerManual}).CreatedRuns
			f.awaitTurns(domain.TurnStateFailed, domain.TurnStateFailed, domain.TurnStateRunning)
			for _, run := range later {
				f.wantRun(run.ID, domain.ReviewRunRunning, "")
				f.submit(run.ID)
				f.wantRun(run.ID, domain.ReviewRunCompleted, "")
			}
		})
	}
}

// A reconnected reviewer is still doing its task, and its turns still settle its passes.
func TestReconnectedReviewerSettlesItsPasses(t *testing.T) {
	f := newReviewPassFixture(t)
	f.hostSurvives = true
	first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerAuto})
	f.awaitTurns(domain.TurnStateRunning)
	second := f.queueSecondPass()
	f.restartDaemon(false)
	f.awaitTurns(domain.TurnStateRunning, domain.TurnStateQueued)
	f.wantRun(first.Run.ID, domain.ReviewRunRunning, "")
	f.wantRun(second.ID, domain.ReviewRunRunning, "")

	f.finishTurn(1, "provider-turn-101", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateRunning)
	f.wantRun(first.Run.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
	f.wantRun(second.ID, domain.ReviewRunRunning, "")
	f.finishTurn(1, "provider-turn-201", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateCompleted, domain.TurnStateCompleted)
	f.wantRun(second.ID, domain.ReviewRunFailed, domain.ReviewFailureTurnEndedWithoutSubmit)
}

func TestReviewerIdleStopRequiresOwnerAndProviderConfirmation(t *testing.T) {
	ctx := context.Background()
	f := newReviewPassFixture(t)
	settledAt := time.Now().UTC().Truncate(time.Second)
	var elapsed atomic.Int64
	f.now = func() time.Time { return settledAt.Add(time.Duration(elapsed.Load())) }
	var providerReady atomic.Bool
	var stopCalls atomic.Int32
	stopErr := errors.New("provider shutdown unconfirmed")
	var retryCalls atomic.Int32
	f.stopIdleHost = func(context.Context, domain.SessionID) error {
		retryCalls.Add(1)
		return stopErr
	}
	var gone atomic.Bool
	f.idleHostGone = func(domain.SessionID) bool { return gone.Load() }
	f.configureProvider = func(provider *hostedReviewConversation) {
		provider.idleReady = providerReady.Load
		provider.idleStop = func() error {
			stopCalls.Add(1)
			return stopErr
		}
	}
	f.connect()

	first := f.trigger(reviewcore.TriggerOptions{Source: domain.ReviewTriggerManual})
	f.awaitTurns(domain.TurnStateRunning)
	f.submit(first.Run.ID)
	f.finishTurn(0, "provider-turn-101", domain.TurnStateCompleted)
	f.awaitTurns(domain.TurnStateCompleted)

	owner := domain.ReviewConversationOwner(f.reviewID())
	hostDir := filepath.Join(f.dataDir, "chat-hosts", "review-"+owner.ID)
	if err := os.MkdirAll(hostDir, 0700); err != nil {
		t.Fatal(err)
	}
	journal := filepath.Join(hostDir, "acp-prompt.journal")
	if err := os.WriteFile(journal, []byte("resume fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := f.chat.SendForOwner(ctx, owner, ports.ChatUserMessage{
		Text: f.provider(0).sentTexts()[0], Origin: domain.MessageOriginDaemon,
		ClientMessageID: reviewcore.BatchMessageID(first.Run.BatchID),
	}); err != nil {
		t.Fatal(err)
	}
	review, found, err := f.store.GetReviewByID(ctx, owner.ID)
	if err != nil || !found {
		t.Fatalf("read reviewer: found=%t err=%v", found, err)
	}

	elapsed.Store(int64(time.Hour))
	if err := f.engine.ApplyReviewerObservations(ctx, ports.ReviewerObservationPass{}); err != nil || stopCalls.Load() != 0 {
		t.Fatalf("provider work must block shutdown: stop calls=%d err=%v", stopCalls.Load(), err)
	}

	providerReady.Store(true)
	if claimed, err := f.store.ClaimReviewChatController(ctx, review.ID, review.ProviderConversationID, "other-generation", f.now()); err != nil || !claimed {
		t.Fatalf("replace durable owner: claimed=%t err=%v", claimed, err)
	}
	if err := f.engine.ApplyReviewerObservations(ctx, ports.ReviewerObservationPass{}); err != nil || stopCalls.Load() != 0 {
		t.Fatalf("uncertain ownership must block shutdown: stop calls=%d err=%v", stopCalls.Load(), err)
	}

	if claimed, err := f.store.ClaimReviewChatController(ctx, review.ID, review.ProviderConversationID, review.ControllerGeneration, f.now()); err != nil || !claimed {
		t.Fatalf("restore durable owner: claimed=%t err=%v", claimed, err)
	}
	if err := f.engine.ApplyReviewerObservations(ctx, ports.ReviewerObservationPass{}); !errors.Is(err, stopErr) || stopCalls.Load() != 1 {
		t.Fatalf("idle shutdown calls=%d err=%v, want one unconfirmed shutdown", stopCalls.Load(), err)
	}
	current, found, err := f.store.GetReviewByID(ctx, owner.ID)
	if err != nil || !found || current.ReviewerHandleID != review.ReviewerHandleID {
		t.Fatalf("unconfirmed shutdown lost the stored handle: found=%t err=%v", found, err)
	}
	if err := f.engine.ApplyReviewerObservations(ctx, ports.ReviewerObservationPass{}); !errors.Is(err, stopErr) || retryCalls.Load() == 0 {
		t.Fatalf("the next sweep must retry the uncertain shutdown: retry calls=%d err=%v", retryCalls.Load(), err)
	}
	controller, err := f.chat.ControllerForOwner(owner)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.provider(0).Close(); err != nil {
		t.Fatal(err)
	}
	controller.Wait()
	if err := f.engine.ArchiveReviewer(ctx, f.worker); !errors.Is(err, stopErr) {
		t.Fatalf("archive must retry the host stop before dropping the controller: %v", err)
	}
	current, found, err = f.store.GetReviewByID(ctx, owner.ID)
	if err != nil || !found || current.IsArchived || current.ReviewerHandleID != review.ReviewerHandleID {
		t.Fatalf("archive must retain the reviewer and its stop obligation after a refusal: found=%t err=%v", found, err)
	}
	gone.Store(true)
	if err := f.engine.ApplyReviewerObservations(ctx, ports.ReviewerObservationPass{}); err != nil {
		t.Fatal(err)
	}
	current, found, err = f.store.GetReviewByID(ctx, owner.ID)
	if err != nil || !found || current.ReviewerHandleID != "" || current.ProviderConversationID != review.ProviderConversationID {
		t.Fatalf("a later confirmed stop must clear only the handle: found=%t err=%v", found, err)
	}
	if payload, err := os.ReadFile(journal); err != nil || string(payload) != "resume fixture" {
		t.Fatalf("confirmed idle stop lost the kept reviewer's journal: %q, %v", payload, err)
	}
}
