package acp

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/cdc"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	browsersvc "github.com/aoagents/agent-orchestrator/backend/internal/service/browser"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	subagentsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/subagent"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// Where a test kills the service while a task starts.
const (
	beforeTheAgent = "before the agent starts"
	beforeTheQueue = "before the queue is sent"
	beforeReady    = "before the start is stored as finished"
)

// startingTask is a task on a real host whose service is killed while it starts, and
// started again the way the daemon does it.
type startingTask struct {
	*hostedChat
	link    *hostLink
	manager *sessionmanager.Manager
	folder  string
	killAt  string
	killed  chan struct{}
	// failSettle fails the next write that ends an interrupted start.
	failSettle   bool
	failMoveHold bool
	// sleeps lets the service put an idle session to sleep. Off, as it is by default.
	sleeps bool
	// later is how far the service's clock is ahead.
	later time.Duration
}

// reach ends the calling goroutine where the service is killed.
func (s *startingTask) reach(point string) {
	if s.killAt == point {
		s.killed <- struct{}{}
		<-s.t.Context().Done()
		runtime.Goexit()
	}
}

type startStore struct {
	*sqlite.Store
	task *startingTask
}

func (s startStore) SetSessionProvisionState(ctx context.Context, id domain.SessionID, state domain.SessionProvisionState, message string, now time.Time) (bool, error) {
	if state == domain.SessionProvisionReady {
		s.task.reach(beforeReady)
	}
	if s.task.failSettle && state != domain.SessionProvisionProvisioning {
		s.task.failSettle = false
		return false, errors.New("the disk is busy")
	}
	return s.Store.SetSessionProvisionState(ctx, id, state, message, now)
}

// ClaimQueuedBatch keeps the queue from an agent that already runs, as a prepared task's does.
func (s startStore) ClaimQueuedBatch(ctx context.Context, conversationID string, dispatch bool, limit int, now time.Time) ([]domain.QueuedTurn, error) {
	if dispatch && s.task.killAt == beforeTheQueue {
		return nil, errors.New("the service is being killed")
	}
	s.task.reach(beforeClaim)
	return s.Store.ClaimQueuedBatch(ctx, conversationID, dispatch, limit, now)
}

type startLauncher struct {
	*chatsvc.Service
	task *startingTask
}

func (l startLauncher) HoldChatForMove(ctx context.Context, id domain.SessionID, stopTurn bool, keep func([]domain.SessionTransferMessage) error) error {
	if l.task.failMoveHold {
		return errors.New("hold failed")
	}
	return l.Service.HoldChatForMove(ctx, id, stopTurn, keep)
}

func (l startLauncher) StartChat(ctx context.Context, cfg sessionmanager.ChatStart) (sessionmanager.ChatStarted, error) {
	l.task.reach(beforeTheAgent)
	return l.Service.StartChat(ctx, cfg)
}

func (l startLauncher) DrainChatQueue(ctx context.Context, id domain.SessionID) error {
	l.task.reach(beforeTheQueue)
	return l.DrainQueued(ctx, id)
}

func (l startLauncher) QueueChatPrompt(ctx context.Context, id domain.SessionID, text string, sender ports.PromptSender) (string, error) {
	turn, err := l.QueueUserMessage(ctx, id, ports.ChatUserMessage{
		Text: text, Content: sender.Content, SenderSessionID: string(sender.SessionID), SpawnOpeningPrompt: true, Origin: domain.MessageOriginHuman,
	})
	return turn.ID, err
}

type startRuntime struct{}

func (startRuntime) Create(context.Context, ports.RuntimeConfig) (ports.RuntimeHandle, error) {
	return ports.RuntimeHandle{}, nil
}
func (startRuntime) Destroy(context.Context, ports.RuntimeHandle) error { return nil }
func (startRuntime) GetOutput(context.Context, ports.RuntimeHandle, int) (string, error) {
	return "", nil
}
func (startRuntime) IsAlive(context.Context, ports.RuntimeHandle) (bool, error) { return false, nil }
func (startRuntime) ProbeFencedRuntime(context.Context, ports.FencedRuntimeRef) ports.FencedProbeResult {
	return ports.FencedProbeResult{}
}

type startWorkspace struct {
	ports.Workspace
	ports.WorkspaceTransfer
	path string
}

func (startWorkspace) CheckTransfer(_ context.Context, info ports.WorkspaceInfo) (string, error) {
	return info.Branch, nil
}
func (startWorkspace) StashUncommitted(context.Context, ports.WorkspaceInfo) (string, error) {
	return "", nil
}
func (startWorkspace) BundleTransfer(context.Context, ports.WorkspaceInfo, string, string, string) (string, bool, bool, error) {
	return "1111111111111111111111111111111111111111", false, false, nil
}
func (startWorkspace) RevParse(context.Context, string, string) (string, error) {
	return "1111111111111111111111111111111111111111", nil
}

func (w startWorkspace) Create(_ context.Context, cfg ports.WorkspaceConfig) (ports.WorkspaceInfo, error) {
	return ports.WorkspaceInfo{Path: w.path, Branch: cfg.Branch, SessionID: cfg.SessionID, ProjectID: cfg.ProjectID}, nil
}
func (w startWorkspace) Restore(ctx context.Context, cfg ports.WorkspaceConfig) (ports.WorkspaceInfo, error) {
	return w.Create(ctx, cfg)
}
func (startWorkspace) Destroy(context.Context, ports.WorkspaceInfo) error        { return nil }
func (startWorkspace) ForceDestroy(context.Context, ports.WorkspaceInfo) error   { return nil }
func (startWorkspace) Exists(context.Context, ports.WorkspaceInfo) (bool, error) { return true, nil }
func (startWorkspace) AddExclude(context.Context, ports.WorkspaceInfo, ...string) error {
	return nil
}

type agentPort = ports.Agent

type startAgent struct{ agentPort }

func (startAgent) Agent(domain.AgentHarness) (ports.Agent, bool) { return startAgent{}, true }
func (startAgent) GetLaunchCommand(context.Context, ports.LaunchConfig) ([]string, error) {
	return []string{"agent"}, nil
}
func (startAgent) GetAgentHooks(context.Context, ports.WorkspaceHookConfig) error { return nil }

func newStartingTask(t *testing.T, harness domain.AgentHarness) *startingTask {
	t.Helper()
	chat := &hostedChat{agent: t.TempDir(), turnlessChat: &turnlessChat{t: t, st: sqlitetest.MustOpen(t), folder: t.TempDir()}}
	chat.config = Config{
		Harness: harness, Capabilities: turnlessCaps(),
		Launch: func(context.Context, LaunchConfig) (Launch, error) {
			return Launch{
				Command: os.Args[0], Args: []string{"-test.run=^TestScriptedAgent$"},
				Env: map[string]string{"AO_TEST_SCRIPTED_AGENT": chat.agent},
			}, nil
		},
		Probe: func(context.Context) error { return nil },
		SessionPreamble: func(LaunchConfig) []acpsdk.ContentBlock {
			return []acpsdk.ContentBlock{acpsdk.TextBlock(standingText)}
		},
		PromptErrorFailure: func(err error, _ bool) error {
			if limit := RequestErrorUsageLimit(err); limit != "" {
				return errors.New(limit)
			}
			return nil
		},
	}
	chat.hostGone = func(id domain.SessionID) bool { return persistenthost.Gone(chat.folder, string(id)) }
	s := &startingTask{hostedChat: chat, link: linkHost(chat), folder: t.TempDir(), killed: make(chan struct{}, 1)}
	if err := s.st.UpsertProject(t.Context(), domain.ProjectRecord{
		ID: "project", Path: s.folder, RegisteredAt: time.Now(),
		Config: domain.ProjectConfig{Worker: domain.RoleOverride{Harness: harness}},
	}); err != nil {
		t.Fatal(err)
	}
	s.serve()
	return s
}

// serve is one run of the service, before it recovers what the last one left.
func (s *startingTask) serve() {
	log := slog.New(slog.DiscardHandler)
	driver := New(s.config, log)
	driver.connectHost = s.connect
	store := startStore{s.st, s}
	stopHost := func(ctx context.Context, id domain.SessionID) error {
		return persistenthost.Shutdown(ctx, s.hostedChat.folder, string(id))
	}
	svc := chatsvc.New(chatsvc.Options{
		Store: store, Sessions: s.st, Drivers: turnlessDrivers{driver}, Log: log, NewID: uuid.NewString,
		Activity: lifecycle.New(s.st, nil), ProviderHostGone: s.hostGone, StopProviderHost: stopHost,
		HibernationEnabled: func() bool { return s.sleeps },
		KilledWithAgent:    func(id domain.SessionID) bool { return persistenthost.KilledWithAgent(s.hostedChat.folder, string(id)) },
		Reader: chatsvc.SnapshotReaderFunc(func(ctx context.Context, id string) (chatsvc.ConversationRows, error) {
			snapshot, err := s.st.LoadConversationSnapshot(ctx, id)
			return chatsvc.ConversationRows{
				Conversation: snapshot.Conversation, ActiveBranch: snapshot.ActiveBranch,
				Turns: snapshot.Turns, Messages: snapshot.Messages, Activities: snapshot.Activities,
			}, err
		}),
	})
	manager := sessionmanager.New(sessionmanager.Deps{
		Runtime: startRuntime{}, Agents: startAgent{}, Workspace: startWorkspace{path: s.folder}, Store: store,
		Chat: startLauncher{svc, s}, Lifecycle: lifecycle.New(s.st, nil), DataDir: s.hostedChat.folder,
		BrowserCapabilities: browsersvc.NewAuthority(), BackgroundContext: s.t.Context(), Logger: log, ReconcileWorkers: 1,
		LookPath: func(string) (string, error) { return "/bin/true", nil },
		Clock:    func() time.Time { return time.Now().Add(s.later) },
	})
	s.svc, s.manager = svc, manager
	s.t.Cleanup(func() {
		svc.StopAll(context.Background())
		_ = manager.WaitBackgroundWorkers(context.Background())
		sessions, _ := s.st.ListAllSessions(context.Background())
		for _, session := range sessions {
			_ = stopHost(context.Background(), session.ID)
		}
	})
}

func (s *startingTask) spawn(cfg ports.SpawnConfig) {
	s.t.Helper()
	cfg.RequestedMode, cfg.Harness = domain.SessionModeChat, s.config.Harness
	if cfg.Kind == "" {
		cfg.ProjectID, cfg.Kind, cfg.Async = "project", domain.KindWorker, true
	}
	session, _, _, err := s.manager.Spawn(s.t.Context(), cfg)
	if err != nil {
		s.t.Fatal(err)
	}
	s.session = session.ID
}

// kill waits for the service to get where it is killed, then takes its connections.
func (s *startingTask) kill() {
	s.t.Helper()
	select {
	case <-s.killed:
	case <-time.After(10 * time.Second):
		s.t.Fatalf("the start never got %s", s.killAt)
	}
	s.svc.StopAll(context.Background())
	s.killAt = ""
	s.link.set(false, false)
}

func (s *startingTask) startAgain() {
	s.t.Helper()
	s.serve()
	if err := s.manager.Reconcile(s.t.Context()); err != nil {
		s.t.Fatal(err)
	}
}

// spawnAndKill is a task whose service is killed at a point of its start, and whether
// the first message was lost on its way to the agent.
func (s *startingTask) spawnAndKill(at string, lost bool, cfg ports.SpawnConfig) {
	s.t.Helper()
	s.killAt = at
	s.link.set(lost, false)
	s.spawn(cfg)
	if at == beforeReady && lost {
		eventually(s.t, "the service never sent the first message", func() bool { return s.link.lostPrompts() == 1 })
	} else if at == beforeReady {
		s.waitForArrival(1)
	}
}

func (s *startingTask) arrived() int {
	if _, err := os.Stat(filepath.Join(s.agent, "inbox")); err != nil {
		return 0
	}
	return len(s.prompts())
}

func (s *startingTask) waitForArrival(nth int) {
	s.t.Helper()
	eventually(s.t, "the message never arrived", func() bool { return s.arrived() == nth })
}

func (s *startingTask) stopHost() {
	s.t.Helper()
	if err := persistenthost.Shutdown(s.t.Context(), s.hostedChat.folder, string(s.session)); err != nil {
		s.t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(s.agent, "outbox"))
}

func (s *startingTask) requireStart(want domain.SessionProvisionState) {
	s.t.Helper()
	record := s.record()
	if record.ProvisionState != want || (record.ProvisionError == "") != (want == domain.SessionProvisionReady) {
		s.t.Fatalf("the start is %s (%q), want %s", record.ProvisionState, record.ProvisionError, want)
	}
	if want == domain.SessionProvisionReady && slices.ContainsFunc(record.ProvisionSteps, func(step domain.SessionProvisionStep) bool {
		return step.Status != domain.SessionProvisionStepDone
	}) {
		s.t.Fatalf("a finished start shows an unfinished step: %+v", record.ProvisionSteps)
	}
}

func (s *startingTask) requireRefused() {
	s.t.Helper()
	if _, err := s.svc.Send(s.t.Context(), s.session, ports.ChatUserMessage{Text: "too early", Origin: domain.MessageOriginHuman}); !errors.Is(err, chatsvc.ErrNoController) {
		s.t.Fatalf("Send = %v, want it refused", err)
	}
}

func (s *startingTask) resume() {
	s.t.Helper()
	if _, err := s.manager.ResumeAgentWithMode(s.t.Context(), s.session); err != nil {
		s.t.Fatal(err)
	}
	s.waitUntilStarted()
}

func (s *startingTask) requireFirstMessageOnceWithItsPicture() {
	s.t.Helper()
	s.waitForArrival(1)
	inbox, err := os.ReadFile(filepath.Join(s.agent, "inbox"))
	if err != nil {
		s.t.Fatal(err)
	}
	if !strings.Contains(string(inbox), ".png") {
		s.t.Fatal("the first message arrived without its picture")
	}
	s.answerPrompt(1)
	s.waitForTurns(domain.TurnStateCompleted)
	if got := s.arrived(); got != 1 {
		s.t.Fatalf("the agent got %d messages, want the first one once", got)
	}
}

func picture() []ports.SpawnAttachment {
	return []ports.SpawnAttachment{{Ext: ".png", OriginalName: "shot.png", Data: []byte("\x89PNG\r\n\x1a\n")}}
}

// The agent runs and never got the first message. The start is over, the message reads
// as failed, and the next one arrives with the standing instructions.
func TestAStartKilledWithItsFirstMessageOnTheWayTakesTheNextOne(t *testing.T) {
	for name, tc := range map[string]struct {
		attachments []ports.SpawnAttachment
		failSettle  bool
	}{
		"text":      {},
		"a picture": {attachments: picture()},
		"the first attempt to end the start failed": {failSettle: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStartingTask(t, domain.HarnessQwen)
			s.spawnAndKill(beforeReady, true, ports.SpawnConfig{Prompt: "first", Attachments: tc.attachments})
			s.kill()
			s.failSettle = tc.failSettle
			s.startAgain()
			s.requireStart(domain.SessionProvisionReady)
			s.waitForTurns(domain.TurnStateFailed)
			if got := s.arrived(); got != 0 {
				t.Fatalf("the agent got %d messages, want none: nothing is sent again by itself", got)
			}
			s.say("next")
			s.waitForArrival(1)
			s.waitForTurns(domain.TurnStateFailed, domain.TurnStateRunning)
			if got := s.instructed(); !slices.Equal(got, []bool{true}) {
				t.Fatalf("the messages brought the instructions: %v", got)
			}
		})
	}
}

// The agent is at the first message, so the next service takes the turn over.
func TestAStartKilledAfterItsFirstMessageArrivedGoesOn(t *testing.T) {
	s := newStartingTask(t, domain.HarnessQwen)
	s.spawnAndKill(beforeReady, false, ports.SpawnConfig{Prompt: "first"})
	s.kill()
	s.startAgain()
	s.requireStart(domain.SessionProvisionReady)
	s.waitForTurns(domain.TurnStateRunning)
	s.answerPrompt(1)
	s.waitForTurns(domain.TurnStateCompleted)
	if got := s.arrived(); got != 1 {
		t.Fatalf("the agent got %d messages, want the first one once", got)
	}
}

// A second message waits for the first turn to end. After a lost one it waits for the
// user's next message, as behind any turn that failed.
func TestAMessageQueuedBehindAnInterruptedStartGoesOutOnce(t *testing.T) {
	for name, lost := range map[string]bool{"the first message was lost": true, "the first message arrived": false} {
		t.Run(name, func(t *testing.T) {
			s := newStartingTask(t, domain.HarnessQwen)
			s.spawnAndKill(beforeReady, lost, ports.SpawnConfig{Prompt: "first"})
			s.say("second")
			s.kill()
			s.startAgain()
			s.requireStart(domain.SessionProvisionReady)
			arrived := s.arrived()
			if lost {
				s.waitForTurns(domain.TurnStateFailed, domain.TurnStateQueued)
				s.say("third")
			} else {
				s.waitForTurns(domain.TurnStateRunning, domain.TurnStateQueued)
				s.answerPrompt(1)
			}
			s.waitForArrival(arrived + 1)
			inbox, err := os.ReadFile(filepath.Join(s.agent, "inbox"))
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Count(string(inbox), "message second"); got != 1 {
				t.Fatalf("the second message arrived %d times, want once", got)
			}
		})
	}
}

// Startup starts no agent. The session is stopped like any other whose agent is gone.
func TestAStartKilledTogetherWithItsHostIsAStoppedSession(t *testing.T) {
	for name, lost := range map[string]bool{"the first message was lost": true, "the first message arrived": false} {
		t.Run(name, func(t *testing.T) {
			s := newStartingTask(t, domain.HarnessQwen)
			s.spawnAndKill(beforeReady, lost, ports.SpawnConfig{Prompt: "first"})
			s.kill()
			s.stopHost()
			s.startAgain()
			s.requireStart(domain.SessionProvisionReady)
			s.waitForTurns(domain.TurnStateFailed)
			if got := s.record().Activity.State; got != domain.ActivityExited {
				t.Fatalf("the agent reads %s, want exited", got)
			}
			s.requireRefused()
			arrived := s.arrived()
			s.resume()
			if got := s.arrived(); got != arrived {
				t.Fatal("the first message was sent again")
			}
			s.say("next")
			s.waitForArrival(arrived + 1)
		})
	}
}

// Nothing was handed to an agent, so the start did fail, and Retry sends the first
// message once. A killed Retry leaves the same start again.
func TestAStartKilledBeforeItsFirstMessageLeftIsRetried(t *testing.T) {
	for _, at := range []string{beforeTheAgent, beforeTheQueue} {
		t.Run(at, func(t *testing.T) {
			s := newStartingTask(t, domain.HarnessQwen)
			s.spawnAndKill(at, false, ports.SpawnConfig{Prompt: "first", Attachments: picture()})
			s.kill()
			s.startAgain()
			s.requireStart(domain.SessionProvisionFailed)
			s.waitForTurns(domain.TurnStateQueued)

			s.killAt = beforeTheQueue
			go func() { _, _ = s.manager.ResumeAgentWithMode(s.t.Context(), s.session) }()
			s.kill()
			if s.record().Metadata.ProviderConversationID == "" {
				t.Fatal("the retry has no agent")
			}
			s.startAgain()
			s.requireStart(domain.SessionProvisionFailed)
			s.waitForTurns(domain.TurnStateQueued)
			s.requireRefused()

			s.resume()
			s.requireFirstMessageOnceWithItsPicture()
		})
	}
}

// A finished turn can be an earlier attempt's, so it is no proof that this start sent
// anything. Retry takes the agent back and sends nothing again.
func TestAStartKilledAfterItsFirstTurnEndedIsRetriedWithoutSendingItAgain(t *testing.T) {
	s := newStartingTask(t, domain.HarnessQwen)
	s.spawnAndKill(beforeReady, false, ports.SpawnConfig{Prompt: "first"})
	s.answerPrompt(1)
	s.waitForTurns(domain.TurnStateCompleted)
	s.kill()
	s.startAgain()
	s.requireStart(domain.SessionProvisionFailed)
	s.waitForTurns(domain.TurnStateCompleted)
	s.resume()
	s.say("next")
	s.waitForArrival(2)
	s.waitForTurns(domain.TurnStateCompleted, domain.TurnStateRunning)
}

// prepare starts a task's agent before the task is sent.
func (s *startingTask) prepare() domain.TaskPreparationToken {
	s.t.Helper()
	project, found, err := s.st.GetProject(s.t.Context(), "project")
	if err != nil || !found {
		s.t.Fatal(found, err)
	}
	token, err := s.manager.PrepareTaskWorkspace(s.t.Context(), project)
	if err != nil {
		s.t.Fatal(err)
	}
	s.session = domain.SessionID(token)
	s.manager.StartTaskAgent(token, ports.SpawnConfig{ProjectID: "project", Kind: domain.KindWorker, Harness: s.config.Harness, RequestedMode: domain.SessionModeChat})
	eventually(s.t, "the prepared agent never started", func() bool {
		return s.svc.HasLiveChatController(s.session) && s.record().Metadata.ProviderConversationID != ""
	})
	return token
}

// A prepared task's agent runs before the task is sent, so an agent alone does not say
// that the start got anywhere.
func TestAPreparedTaskKilledWhileItStarts(t *testing.T) {
	t.Run("its agent has the message", func(t *testing.T) {
		s := newStartingTask(t, domain.HarnessClaudeCode)
		s.spawnAndKill(beforeReady, false, ports.SpawnConfig{Prompt: "first", TaskPreparation: s.prepare(), Attachments: picture()})
		s.kill()
		s.startAgain()
		s.requireStart(domain.SessionProvisionReady)
		s.waitForTurns(domain.TurnStateRunning)
		s.answerPrompt(1)
		s.waitForTurns(domain.TurnStateCompleted)
	})
	t.Run("its agent does not have the message yet", func(t *testing.T) {
		s := newStartingTask(t, domain.HarnessClaudeCode)
		s.spawnAndKill(beforeTheQueue, false, ports.SpawnConfig{Prompt: "first", TaskPreparation: s.prepare(), Attachments: picture()})
		s.kill()
		if s.record().Metadata.ProviderConversationID == "" {
			t.Fatal("the prepared task has no agent")
		}
		s.startAgain()
		s.requireStart(domain.SessionProvisionFailed)
		s.waitForTurns(domain.TurnStateQueued)
		s.resume()
		s.requireFirstMessageOnceWithItsPicture()
	})
	t.Run("nobody sent it yet", func(t *testing.T) {
		s := newStartingTask(t, domain.HarnessClaudeCode)
		s.prepare()
		s.svc.StopAll(context.Background())
		s.startAgain()
		if _, found, err := s.st.GetSession(t.Context(), s.session); err != nil || found {
			t.Fatalf("the unsent preparation is still there: %v %v", found, err)
		}
	})
}

// A start the user ended stays ended.
func TestAnEndedStartIsLeftAlone(t *testing.T) {
	s := newStartingTask(t, domain.HarnessQwen)
	s.spawnAndKill(beforeReady, true, ports.SpawnConfig{Prompt: "first"})
	s.kill()
	if err := lifecycle.New(s.st, nil).MarkTerminated(t.Context(), s.session); err != nil {
		t.Fatal(err)
	}
	s.startAgain()
	if record := s.record(); !record.IsTerminated || record.ProvisionState != domain.SessionProvisionProvisioning {
		t.Fatalf("the ended start changed: terminated %v, %s", record.IsTerminated, record.ProvisionState)
	}
}

// parentHears is what the watcher tells the session that started this one, apart from
// the results of finished turns.
type parentHears struct {
	t     *testing.T
	notes []string
}

func (p *parentHears) FileForSubagent(_ context.Context, _ domain.SessionRecord, r report.SubagentReport) error {
	if r.Silent {
		p.t.Errorf("kept from the parent: %+v", r)
	}
	if r.State != domain.ReportDone {
		p.notes = append(p.notes, r.Note)
	}
	return nil
}

func (s *startingTask) requireParentHears(state, note string) {
	s.t.Helper()
	heard := &parentHears{t: s.t}
	watcher := subagentsvc.New(subagentsvc.Deps{
		Store: s.st, Chat: s.svc, Sessions: s.manager, Reports: heard, Logger: slog.New(slog.DiscardHandler),
		Now: func() time.Time { return time.Now().Add(time.Hour) }, // past the settle delay
	})
	watcher.Observe(cdc.Event{Type: cdc.EventSessionUpdated, SessionID: string(s.session), Payload: []byte(`{}`)})
	watcher.RunDue(s.t.Context())
	if (note == "") != (len(heard.notes) == 0) || len(heard.notes) > 1 || (note != "" && !strings.Contains(heard.notes[0], note)) {
		s.t.Fatalf("the parent hears %q, want %q", heard.notes, note)
	}
	if result, err := watcher.Result(s.t.Context(), s.session, ""); err != nil || result.State != state {
		s.t.Fatalf("the parent reads %+v (%v), want %s", result, err, state)
	}
}

// newSubagentOf returns a task with a parent that finished its own turn, and how to start its subagent.
func newSubagentOf(t *testing.T) (*startingTask, ports.SpawnConfig) {
	t.Helper()
	s := newStartingTask(t, domain.HarnessQwen)
	s.spawn(ports.SpawnConfig{Prompt: "parent"})
	parent := s.session
	s.waitForArrival(1)
	s.answerPrompt(1)
	s.waitForTurns(domain.TurnStateCompleted)
	s.waitUntilStarted()
	s.agent = t.TempDir()
	return s, ports.SpawnConfig{Kind: domain.KindSubagent, ParentSessionID: parent, SenderSessionID: parent, Prompt: "first"}
}

func (s *startingTask) waitUntilStarted() {
	s.t.Helper()
	eventually(s.t, "the start was never finished", func() bool { return s.record().ProvisionState == domain.SessionProvisionReady })
}

// A subagent has no Retry. Its parent hears once why nothing came of it, and nothing
// while it works.
func TestASubagentKilledWhileItStarts(t *testing.T) {
	for name, tc := range map[string]struct {
		at    string
		lost  bool
		start domain.SessionProvisionState
		turn  domain.TurnState
		state string
		note  string
	}{
		"its first message was lost": {at: beforeReady, lost: true, start: domain.SessionProvisionReady, turn: domain.TurnStateFailed, state: "failed", note: "It ended without a result."},
		"its first message arrived":  {at: beforeReady, start: domain.SessionProvisionReady, turn: domain.TurnStateRunning, state: "working"},
		"nothing was sent":           {at: beforeTheQueue, start: domain.SessionProvisionFailed, turn: domain.TurnStateQueued, state: "failed", note: "It could not start:"},
	} {
		t.Run(name, func(t *testing.T) {
			s, subagent := newSubagentOf(t)
			s.spawnAndKill(tc.at, tc.lost, subagent)
			s.kill()
			s.startAgain()
			s.requireStart(tc.start)
			s.waitForTurns(tc.turn)
			s.requireParentHears(tc.state, tc.note)
		})
	}
}

// The parent of a subagent that started long ago hears of a failed turn as well. A
// refused sign-in is not the end: the app sends that message again after the sign-in.
func TestAParentHearsOfItsSubagentsFailedTurn(t *testing.T) {
	const failed = "It ended without a result."
	for name, tc := range map[string]struct {
		refusal  map[string]any
		activity domain.ActivityState
		state    string
		note     string
	}{
		"lost in a restart": {activity: domain.ActivityWaitingInput, state: "failed", note: failed},
		"refused":           {refusal: map[string]any{"code": -32603, "message": "the model is overloaded"}, activity: domain.ActivityWaitingInput, state: "failed", note: failed},
		"usage limit":       {refusal: map[string]any{"code": -32603, "message": "5-hour usage limit reached"}, activity: domain.ActivityIdle, state: "failed", note: failed},
		"signed out":        {refusal: map[string]any{"code": -32000, "message": "Authentication required"}, activity: domain.ActivityWaitingInput, state: "needs_input"},
	} {
		t.Run(name, func(t *testing.T) {
			s, subagent := newSubagentOf(t)
			s.spawn(subagent)
			s.waitForArrival(1)
			s.answerPrompt(1)
			s.waitForTurns(domain.TurnStateCompleted)
			s.waitUntilStarted()
			second := func() {
				if _, err := s.svc.Send(t.Context(), s.session, ports.ChatUserMessage{
					Text: "second", SenderSessionID: string(subagent.ParentSessionID), Origin: domain.MessageOriginAutomation,
				}); err != nil {
					t.Fatal(err)
				}
			}
			if tc.refusal == nil {
				lost := s.link.lostPrompts()
				s.link.set(true, false)
				second()
				eventually(t, "the service never sent the second message", func() bool { return s.link.lostPrompts() == lost+1 })
				s.svc.StopAll(context.Background())
				s.link.set(false, false)
				s.startAgain()
			} else {
				second()
				s.waitForArrival(2)
				s.write(map[string]any{"id": s.prompts()[1], "error": tc.refusal})
			}
			s.waitForTurns(domain.TurnStateCompleted, domain.TurnStateFailed)
			eventually(t, "the subagent never read "+string(tc.activity), func() bool { return s.record().Activity.State == tc.activity })
			s.requireParentHears(tc.state, tc.note)
		})
	}
}
