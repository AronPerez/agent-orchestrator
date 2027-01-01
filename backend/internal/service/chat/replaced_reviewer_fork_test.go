package chat_test

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/store"
)

// replacedReviewer is a lost reviewer, not proven gone, under the review engine.
type replacedReviewer struct {
	*unprovenReviewer
	engine *review.Engine
	folder string
	// terminalOnly is set once the reviewer's agent no longer works in a chat.
	terminalOnly bool
}

func newReplacedReviewer(t *testing.T, run domain.ReviewRunStatus) *replacedReviewer {
	t.Helper()
	return newUnprovenReviewer(t).underEngine(t, run)
}

// underEngine gives the reviewer a pass in the state run and an engine over both.
func (lost *unprovenReviewer) underEngine(t *testing.T, run domain.ReviewRunStatus) *replacedReviewer {
	t.Helper()
	r := &replacedReviewer{unprovenReviewer: lost, folder: t.TempDir()}
	ctx, now := t.Context(), time.Now().UTC()
	if ok, err := r.st.SetSessionReviewerConfig(ctx, testSession, domain.ReviewerCodex, domain.AgentConfig{}, now); err != nil || !ok {
		t.Fatalf("choose the reviewer: ok=%v err=%v", ok, err)
	}
	pr := domain.PullRequest{URL: "https://example.com/pull/1", SessionID: testSession, Number: 1, HeadSHA: "abc123", UpdatedAt: now, ObservedAt: now}
	if err := r.st.WriteSCMObservation(ctx, pr, nil, nil, nil, nil, ports.ReviewWritePreserve); err != nil {
		t.Fatal(err)
	}
	pass := domain.ReviewRun{ID: "pass-1", ReviewID: lostReview, SessionID: testSession, BatchID: "batch-1", Harness: domain.ReviewerCodex,
		PRURL: pr.URL, TargetSHA: pr.HeadSHA, Status: run, CreatedAt: now}
	if run == domain.ReviewRunCompleted {
		pass.Verdict = domain.VerdictApproved
	}
	if err := r.st.InsertReviewRun(ctx, pass); err != nil {
		t.Fatal(err)
	}
	r.engine = review.New(review.Deps{
		Store: r.st, Sessions: workerSessions{r}, PRs: r.st, Projects: r.st,
		Launcher: review.NewLauncher(codexReviewers{}, reviewerTerminals{}, r.folder, review.WithReviewerChat(engineChats{r: r})),
	})
	return r
}

// chat reads the reviewer's whole chat.
func (r *replacedReviewer) chat() store.ConversationSnapshot {
	r.t.Helper()
	conversation, err := r.st.ConversationForReview(context.Background(), lostReview)
	if err != nil {
		r.t.Fatal(err)
	}
	chat, err := r.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return chat
}

// ask leaves a question of the reviewer's running turn unanswered.
func (r *replacedReviewer) ask() {
	r.t.Helper()
	chat := r.chat()
	if err := r.st.UpsertActivity(context.Background(), chat.Conversation.ID, chat.Turns[0].ProviderTurnID, domain.ConversationActivity{
		ID: "question", ProviderItemID: "question", RequestID: "question", Kind: domain.ActivityKindUserInput,
		Status: domain.ActivityStatusPending, Summary: "Which one?", Detail: []byte("{}"),
	}, time.Now().UTC()); err != nil {
		r.t.Fatal(err)
	}
	r.wantQuestion(domain.ActivityStatusPending)
}

// wantQuestion checks the question ask left, which belongs to the first turn.
func (r *replacedReviewer) wantQuestion(want domain.ActivityStatus) {
	r.t.Helper()
	chat := r.chat()
	for _, activity := range chat.Activities {
		if activity.RequestID != "question" {
			continue
		}
		if activity.Status != want || activity.TurnID != chat.Turns[0].ID {
			r.t.Fatalf("the question = %+v, want it %s in turn %s", activity, want, chat.Turns[0].ID)
		}
		return
	}
	r.t.Fatal("the question is not in the chat")
}

// newChat asks for a review in a chat, which starts a new agent for it.
func (r *replacedReviewer) newChat() error {
	r.terminalOnly = false
	result, err := r.engine.TriggerWithOptions(context.Background(), testSession, review.TriggerOptions{
		Harness: domain.ReviewerCodex, InterfaceMode: domain.ReviewerInterfaceChat, Rerun: true,
	})
	if err == nil && !result.Created {
		return errors.New("no review was created")
	}
	return err
}

// workerSessions reads the worker with the kind and folder a review needs.
type workerSessions struct{ r *replacedReviewer }

func (w workerSessions) GetSession(ctx context.Context, id domain.SessionID) (domain.SessionRecord, bool, error) {
	worker, found, err := w.r.st.GetSession(ctx, id)
	worker.Kind, worker.Metadata.WorkspacePath = domain.KindWorker, w.r.folder
	return worker, found, err
}

type codexReviewers struct{}

func (codexReviewers) Reviewer(domain.ReviewerHarness) (ports.Reviewer, bool) {
	return codexReviewer{}, true
}

type codexReviewer struct{ ports.Reviewer }

func (codexReviewer) ReviewChatHarness() domain.AgentHarness { return domain.HarnessCodex }
func (codexReviewer) ReviewCommand(context.Context, ports.ReviewInvocation) (ports.ReviewCommandSpec, error) {
	return ports.ReviewCommandSpec{Argv: []string{os.Args[0]}}, nil
}

func (codexReviewer) ReviewMessage(context.Context, ports.ReviewInvocation) (string, error) {
	return "Review the change.", nil
}

// engineChats gives the review engine its reviewers' chats, as the daemon does.
type engineChats struct {
	review.ReviewerChatController
	r *replacedReviewer
}

func (c engineChats) SupportsReviewChat(domain.AgentHarness) bool { return !c.r.terminalOnly }
func (engineChats) PreflightReviewChat(context.Context, domain.AgentHarness, string) error {
	return nil
}

func (c engineChats) RestoreReviewChat(ctx context.Context, start review.ReviewerChatStart) (string, error) {
	started, err := c.r.svc.StartChat(ctx, chatsvc.StartConfig{
		Owner: domain.ReviewConversationOwner(start.ReviewID), SessionID: start.WorkerID, ProjectID: start.ProjectID, Harness: start.Harness,
		WorkspacePath: start.WorkspacePath, ProviderConversationID: start.ProviderConversationID, ReconnectOnly: start.ReconnectOnly,
	})
	if err != nil {
		return "", err
	}
	return started.ProviderConversationID, nil
}

func (c engineChats) SendReviewChat(ctx context.Context, id, message, _ string) error {
	_, err := c.r.svc.SendForOwner(ctx, domain.ReviewConversationOwner(id), ports.ChatUserMessage{Text: message})
	return err
}

func (c engineChats) ReviewChatAlive(id string) bool {
	return c.r.svc.HasLiveControllerForOwner(domain.ReviewConversationOwner(id))
}

func (c engineChats) StopReviewChat(ctx context.Context, id string) error {
	return c.r.svc.StopForOwner(ctx, domain.ReviewConversationOwner(id))
}

func (c engineChats) EndReviewChat(ctx context.Context, id string) error {
	return c.r.svc.EndReviewChat(ctx, id)
}

// reviewerTerminals are terminals that always start and stay alive.
type reviewerTerminals struct{}

func (reviewerTerminals) Create(_ context.Context, cfg ports.RuntimeConfig) (ports.RuntimeHandle, error) {
	return ports.RuntimeHandle{ID: string(cfg.SessionID)}, nil
}
func (reviewerTerminals) Destroy(context.Context, ports.RuntimeHandle) error           { return nil }
func (reviewerTerminals) Interrupt(context.Context, ports.RuntimeHandle) error         { return nil }
func (reviewerTerminals) SendInput(context.Context, ports.RuntimeHandle, string) error { return nil }
func (reviewerTerminals) IsChildAlive(context.Context, ports.RuntimeHandle) (bool, error) {
	return true, nil
}
func (reviewerTerminals) IsExactSupervisedProcessAlive(context.Context, ports.RuntimeHandle, ports.SupervisedProcessRef) (bool, error) {
	return true, nil
}
func (reviewerTerminals) HasSupervisedProcessRecord(context.Context, ports.RuntimeHandle) (bool, error) {
	return true, nil
}
func (reviewerTerminals) SendMessage(context.Context, ports.RuntimeHandle, string) error { return nil }
func (reviewerTerminals) GetOutput(context.Context, ports.RuntimeHandle, int) (string, error) {
	return "", nil
}

// replacements are the ways a chat reviewer is given up for another one, or for none.
var replacements = map[string]struct {
	// run is the state of the reviewer's pass before that.
	run domain.ReviewRunStatus
	act func(r *replacedReviewer) error
	// archived is set when the review then has no reviewer.
	archived bool
}{
	"a review with other settings replaces it": {run: domain.ReviewRunFailed, act: func(r *replacedReviewer) error {
		r.fail = true
		defer func() { r.fail = false }()
		if _, err := r.engine.TriggerWithOptions(context.Background(), testSession, review.TriggerOptions{Config: domain.AgentConfig{Model: "another-model"}}); err == nil {
			return errors.New("the new reviewer started")
		}
		return nil
	}},
	"its agent moved to a terminal and nothing is new": {run: domain.ReviewRunCompleted, act: func(r *replacedReviewer) error {
		r.terminalOnly = true
		result, err := r.engine.TriggerWithOptions(context.Background(), testSession, review.TriggerOptions{})
		if err == nil && result.Created {
			return errors.New("a review was created")
		}
		return err
	}},
	"its agent moved to a terminal and the service starts": {run: domain.ReviewRunRunning, act: func(r *replacedReviewer) error {
		r.terminalOnly = true
		return r.engine.RecoverChatReviewers(context.Background())
	}},
	"its agent moved to a terminal and it is restored": {run: domain.ReviewRunFailed, act: func(r *replacedReviewer) error {
		r.terminalOnly = true
		_, err := r.engine.RestoreReviewer(context.Background(), testSession)
		return err
	}},
	"it is archived": {run: domain.ReviewRunFailed, archived: true, act: func(r *replacedReviewer) error {
		return r.engine.ArchiveReviewer(context.Background(), testSession)
	}},
	"it was asked for one review only": {run: domain.ReviewRunFailed, archived: true, act: func(r *replacedReviewer) error {
		if _, err := r.st.SetSessionReviewerConfig(context.Background(), testSession, domain.ReviewerCopilot, domain.AgentConfig{}, time.Now().UTC()); err != nil {
			return err
		}
		_, err := r.engine.List(context.Background(), testSession)
		return err
	}},
}

// A reviewer that is given up while its agent may still work keeps its turn
// until the agent is proven gone or a new one works in its chat.
func TestAReplacedReviewerKeepsItsTurnUntilItsAgentIsGone(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	for name, tc := range replacements {
		for end, finish := range map[string]struct {
			do   func(r *replacedReviewer) error
			want []domain.TurnState
		}{
			"its agent is gone":   {do: func(r *replacedReviewer) error { r.proven.Store(true); return nil }, want: []domain.TurnState{failed}},
			"a new agent started": {do: (*replacedReviewer).newChat, want: []domain.TurnState{failed, running}},
		} {
			t.Run(name+", then "+end, func(t *testing.T) {
				r := newReplacedReviewer(t, tc.run)
				r.ask()

				if err := tc.act(r); err != nil {
					t.Fatal(err)
				}
				row, _, err := r.st.GetReviewByID(t.Context(), lostReview)
				if err != nil || row.ControllerGeneration != "" || row.IsArchived != tc.archived {
					t.Fatalf("the review = %+v, %v, want no owner of its chat and archived %v", row, err, tc.archived)
				}
				r.awaitLooks(5)
				r.await(running)
				r.wantQuestion(domain.ActivityStatusPending)

				if err := finish.do(r); err != nil {
					t.Fatal(err)
				}

				r.await(finish.want...)
				r.wantQuestion(domain.ActivityStatusFailed)
				r.awaitNoLooks()
				r.await(finish.want...)
			})
		}
	}
}

// The open turn of such a reviewer keeps nobody from going on.
func TestAReplacedReviewerWithAnOpenTurnRefusesNothing(t *testing.T) {
	for name, tc := range replacements {
		for action, do := range map[string]func(r *replacedReviewer) error{
			"review": (*replacedReviewer).newChat,
			"cancel": func(r *replacedReviewer) error {
				_, err := r.engine.Cancel(context.Background(), testSession)
				return err
			},
			"restore": func(r *replacedReviewer) error {
				_, err := r.engine.RestoreReviewer(context.Background(), testSession)
				return err
			},
			"delete": func(r *replacedReviewer) error {
				ctx := context.Background()
				if _, err := r.engine.TerminateReviewer(ctx, testSession, ""); err != nil {
					return err
				}
				worker, _, err := r.st.GetSession(ctx, testSession)
				if err != nil {
					return err
				}
				worker.IsTerminated = true
				if err := r.st.UpdateSession(ctx, worker); err != nil {
					return err
				}
				deleted, err := r.st.DeleteTerminatedSession(ctx, testSession)
				if err == nil && !deleted {
					return errors.New("the session was not deleted")
				}
				return err
			},
		} {
			t.Run(name+", "+action, func(t *testing.T) {
				r := newReplacedReviewer(t, tc.run)
				if err := tc.act(r); err != nil {
					t.Fatal(err)
				}
				r.await(domain.TurnStateRunning)
				if err := do(r); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

// A service start finds a reviewer that was given up before it, although the
// recovery no longer brings that reviewer back.
func TestAServiceStartFindsAReplacedReviewer(t *testing.T) {
	const running, failed = domain.TurnStateRunning, domain.TurnStateFailed
	for name, tc := range replacements {
		for host, gone := range map[string]bool{"its agent is gone": true, "its agent may still work": false} {
			t.Run(name+", "+host, func(t *testing.T) {
				r := newReplacedReviewer(t, tc.run)
				if err := tc.act(r); err != nil {
					t.Fatal(err)
				}
				r.restart()
				r.fail = true
				_ = r.engine.RecoverChatReviewers(t.Context())
				r.fail = false
				r.await(running)
				r.proven.Store(gone)
				stops := r.stops.Load()

				if err := r.svc.LookForReleasedReviewers(t.Context()); err != nil {
					t.Fatal(err)
				}

				if !gone {
					r.awaitLooks(5)
					r.await(running)
					r.proven.Store(true)
				}
				r.await(failed)
				r.awaitNoLooks()
				if got := r.stops.Load(); got != stops {
					t.Fatalf("hosts told to stop by the start = %d, want none", got-stops)
				}
			})
		}
	}
}

// A reviewer that starts in the chat before the service start gets to it is left alone.
func TestAServiceStartLeavesAReviewerThatStartedMeanwhile(t *testing.T) {
	r := newReplacedReviewer(t, domain.ReviewRunFailed)
	if err := r.engine.ArchiveReviewer(t.Context(), testSession); err != nil {
		t.Fatal(err)
	}
	r.restart()
	r.onReleasedList = func() {
		if err := r.newChat(); err != nil {
			t.Error(err)
		}
	}
	warnings := r.warnings()
	if err := r.svc.LookForReleasedReviewers(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.await(domain.TurnStateFailed, domain.TurnStateRunning)
	r.awaitNoLooks()
	if r.warnings() != warnings {
		t.Fatalf("the service looks for a connected reviewer; log:\n%s", r.log)
	}
}
