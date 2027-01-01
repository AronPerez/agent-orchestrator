//go:build !windows

package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/cdc"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/service/report"
	subagentsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/subagent"
	sessionmanager "github.com/aoagents/agent-orchestrator/backend/internal/session_manager"
)

// hostProcesses are the pids the running host recorded: its own and its agent's.
type hostProcesses struct {
	Host       int    `json:"pid"`
	Agent      int    `json:"providerPid"`
	AgentStart string `json:"providerStart"`
}

func (s *startingTask) hostFolder() string {
	return filepath.Join(s.hostedChat.folder, "chat-hosts", string(s.session))
}

func (s *startingTask) hostProcesses() hostProcesses {
	s.t.Helper()
	b, err := os.ReadFile(filepath.Join(s.hostFolder(), "host.json"))
	if err != nil {
		s.t.Fatal(err)
	}
	var p hostProcesses
	if err := json.Unmarshal(b, &p); err != nil {
		s.t.Fatal(err)
	}
	if p.Host <= 1 || p.Agent <= 1 || p.AgentStart == "" {
		s.t.Fatalf("the host recorded %+v", p)
	}
	return p
}

func (s *startingTask) killHost() (agent int) {
	s.t.Helper()
	p := s.hostProcesses()
	s.t.Cleanup(func() { _ = syscall.Kill(-p.Agent, syscall.SIGKILL) })
	if err := syscall.Kill(p.Host, syscall.SIGKILL); err != nil {
		s.t.Fatal(err)
	}
	eventually(s.t, "the host still runs", func() bool { return processalive.Exited(p.Host) })
	return p.Agent
}

func (s *startingTask) killGroup(agent int) {
	s.t.Helper()
	_ = syscall.Kill(-agent, syscall.SIGKILL)
	eventually(s.t, "the agent still runs", func() bool { return errors.Is(syscall.Kill(-agent, 0), syscall.ESRCH) })
}

// killHostAndAgent ends the host first, so it cannot clean up after its agent. The
// next agent gets a folder of its own.
func (s *startingTask) killHostAndAgent() {
	s.t.Helper()
	s.killGroup(s.killHost())
	s.agent = s.t.TempDir()
}

// restartComputer makes every record of the host one of an earlier boot.
func (s *startingTask) restartComputer() {
	s.t.Helper()
	boot, _, _ := strings.Cut(s.hostProcesses().AgentStart, " ")
	source, _, _ := strings.Cut(boot, ":")
	files, err := os.ReadDir(s.hostFolder())
	if err != nil {
		s.t.Fatal(err)
	}
	for _, file := range files {
		path := filepath.Join(s.hostFolder(), file.Name())
		b, err := os.ReadFile(path)
		if err != nil || !strings.Contains(string(b), boot) {
			continue
		}
		earlier := strings.ReplaceAll(string(b), boot, source+":00000000-0000-0000-0000-000000000000")
		if err := os.WriteFile(path, []byte(earlier), 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
}

func (s *startingTask) statusOf(kind domain.ActivityKind) domain.ActivityStatus {
	_, rows := s.snapshot()
	for _, row := range rows {
		if row.Kind == kind {
			return row.Status
		}
	}
	return ""
}

func (s *startingTask) runCommand(inTurn bool) {
	s.t.Helper()
	s.spawn(ports.SpawnConfig{Prompt: "first"})
	s.waitUntilStarted()
	s.waitForArrival(1)
	if !inTurn {
		s.answerPrompt(1)
		s.waitForTurns(domain.TurnStateCompleted)
	}
	s.writeUpdate(runningCommand("call-1"))
	eventually(s.t, "the command never ran", func() bool {
		return s.statusOf(domain.ActivityKindCommand) == domain.ActivityStatusRunning && s.record().Activity.State == domain.ActivityActive
	})
}

func newTaskWithARunningCommand(t *testing.T, inTurn bool) *startingTask {
	t.Helper()
	s := newStartingTask(t, domain.HarnessQwen)
	s.runCommand(inTurn)
	return s
}

// newTaskWhoseAgentOutlivesItsHost runs the scripted agent below a shell that stays.
func newTaskWhoseAgentOutlivesItsHost(t *testing.T, prepare ...func(*startingTask)) *startingTask {
	t.Helper()
	s := newStartingTask(t, domain.HarnessQwen)
	for _, change := range prepare {
		change(s)
	}
	s.config.Launch = func(context.Context, LaunchConfig) (Launch, error) {
		return Launch{
			Command: "/bin/sh", Args: []string{"-c", `trap '' HUP; "$0" "-test.run=^TestScriptedAgent$"; exec sleep 600`, os.Args[0]},
			Env: map[string]string{"AO_TEST_SCRIPTED_AGENT": s.agent},
		}, nil
	}
	s.serve()
	s.runCommand(true)
	return s
}

func (s *startingTask) expectLost(when string, row domain.ActivityStatus, activity domain.ActivityState) {
	s.t.Helper()
	if got := s.statusOf(domain.ActivityKindCommand); got != row {
		s.t.Errorf("%s the command reads %s, want %s", when, got, row)
	}
	if got := s.record().Activity.State; got != activity {
		s.t.Errorf("%s the session reads %s, want %s", when, got, activity)
	}
}

func (s *startingTask) requireBlockedUntilTheComputerRestarts() {
	s.t.Helper()
	s.requireRefused()
	if _, err := s.manager.ResumeAgentWithMode(s.t.Context(), s.session); !errors.Is(err, sessionmanager.ErrRestartRequired) {
		s.t.Errorf("Resume = %v, want it refused until the computer restarts", err)
	}
}

func TestACommandWhoseHostAndAgentWereKilledWhileTheServiceWasStopped(t *testing.T) {
	for name, inTurn := range map[string]bool{"in a turn": true, "outside a turn": false} {
		t.Run(name, func(t *testing.T) {
			s := newTaskWithARunningCommand(t, inTurn)
			s.svc.StopAll(t.Context())
			s.killHostAndAgent()
			s.startAgain()
			s.expectLost("after the start", domain.ActivityStatusFailed, domain.ActivityExited)
			if got := s.manager.SessionStatusReadiness(s.record()); got != "ready" {
				t.Errorf("the session's status is %s, want it ready", got)
			}
			s.requireBlockedUntilTheComputerRestarts()

			s.svc.StopAll(t.Context())
			s.restartComputer()
			s.startAgain()
			s.expectLost("after a computer restart", domain.ActivityStatusFailed, domain.ActivityExited)
			s.resume()
		})
	}
}

func TestACommandWhoseHostAndAgentWereKilledWhileTheServiceRan(t *testing.T) {
	s := newTaskWithARunningCommand(t, true)
	s.killHostAndAgent()
	eventually(t, "the command was never closed", func() bool { return s.statusOf(domain.ActivityKindCommand) == domain.ActivityStatusFailed })
	s.expectLost("while the service runs", domain.ActivityStatusFailed, domain.ActivityExited)
	s.waitForTurns(domain.TurnStateFailed)
	s.requireBlockedUntilTheComputerRestarts()
}

// askAndQueue leaves an open question and a waiting message that carries a report.
func (s *startingTask) askAndQueue() (waiting string) {
	s.t.Helper()
	ctx := s.t.Context()
	s.write(map[string]any{"id": "ask-1", "method": "session/request_permission", "params": map[string]any{
		"sessionId": "provider-session",
		"toolCall":  map[string]any{"toolCallId": "call-2", "title": "Run checks", "kind": "execute"},
		"options":   []map[string]any{{"optionId": "yes", "name": "Allow", "kind": "allow_once"}},
	}})
	eventually(s.t, "the question never opened", func() bool { return s.record().Activity.State == domain.ActivityWaitingInput })
	s.say("second")
	s.waitForTurns(domain.TurnStateRunning, domain.TurnStateQueued)
	waiting = s.turns()[1].ID
	other := func(kind domain.SessionKind) domain.SessionID {
		rec, err := s.st.CreateSession(ctx, domain.SessionRecord{
			ProjectID: "project", Kind: kind, Harness: domain.HarnessCodex, Mode: domain.SessionModeChat,
			ProvisionState: domain.SessionProvisionFailed, Activity: domain.Activity{State: domain.ActivityIdle},
		})
		if err != nil {
			s.t.Fatal(err)
		}
		return rec.ID
	}
	other(domain.KindOrchestrator)
	now := time.Now().UTC()
	if _, err := s.st.CreateReport(ctx, domain.ReportRecord{
		ID: "report", SessionID: other(domain.KindWorker), ProjectID: "project", State: domain.ReportCheckpoint, Note: "tests pass",
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	}); err != nil {
		s.t.Fatal(err)
	}
	if claimed, err := s.st.ClaimPendingReportBatch(ctx, domain.ReportLane{ProjectID: "project"}, "claim", now); err != nil || len(claimed) != 1 {
		s.t.Fatalf("claimed %+v (%v)", claimed, err)
	}
	if n, err := s.st.AcknowledgeReportBatch(ctx, "project", "claim", now, waiting); err != nil || n != 1 {
		s.t.Fatalf("acknowledged %d (%v)", n, err)
	}
	return waiting
}

func (s *startingTask) requireCarriedReport(waiting string, givenBack bool) {
	s.t.Helper()
	rec, ok, err := s.st.GetReport(s.t.Context(), "report")
	if err != nil || !ok || (rec.DeliveryState == domain.ReportPending) != givenBack {
		s.t.Errorf("the report the message carried is %s (%v, %v), want it given back %v", rec.DeliveryState, ok, err, givenBack)
	}
	// This is also what gives back the one-time notes a message carried.
	if dropped, err := s.st.QueuedTurnDropped(s.t.Context(), waiting); err != nil || dropped != givenBack {
		s.t.Errorf("the message counts as never delivered %v (%v), want %v", dropped, err, givenBack)
	}
}

func TestAQuestionAndAWaitingMessageOfALostHostAreClosed(t *testing.T) {
	s := newTaskWithARunningCommand(t, true)
	waiting := s.askAndQueue()
	s.svc.StopAll(t.Context())
	s.killHostAndAgent()
	s.startAgain()
	s.expectLost("after the start", domain.ActivityStatusFailed, domain.ActivityExited)
	if got := s.statusOf(domain.ActivityKindApproval); got != domain.ActivityStatusFailed {
		t.Errorf("the question reads %s, want it closed", got)
	}
	s.waitForTurns(domain.TurnStateFailed, domain.TurnStateFailed)
	if got := s.turns()[1].ErrorMessage; got != domain.TurnErrorNeverDelivered {
		t.Errorf("the waiting message says %q, want never delivered", got)
	}
	s.requireCarriedReport(waiting, true)
}

// While the agent may still work, nothing is closed. The look goes on for a while.
func TestAnAgentThatOutlivesItsHostKeepsItsWork(t *testing.T) {
	t.Run("the service was stopped", func(t *testing.T) {
		s := newTaskWhoseAgentOutlivesItsHost(t)
		waiting := s.askAndQueue()
		s.svc.StopAll(t.Context())
		agent := s.killHost()
		s.startAgain()
		s.expectLost("after the start", domain.ActivityStatusRunning, domain.ActivityWaitingInput)
		if got := s.statusOf(domain.ActivityKindApproval); got != domain.ActivityStatusPending {
			t.Errorf("the question reads %s, want it left open", got)
		}
		s.waitForTurns(domain.TurnStateRunning, domain.TurnStateQueued)
		s.requireCarriedReport(waiting, false)
		s.requireBlockedUntilTheComputerRestarts()
		if err := syscall.Kill(agent, 0); err != nil {
			t.Fatalf("the agent was ended: %v", err)
		}

		s.killGroup(agent)
		s.waitForTurns(domain.TurnStateFailed, domain.TurnStateFailed)
		eventually(t, "the session never read exited", func() bool { return s.record().Activity.State == domain.ActivityExited })
	})
	t.Run("the service runs", func(t *testing.T) {
		s := newTaskWhoseAgentOutlivesItsHost(t)
		s.killHost()
		eventually(t, "the session never read exited", func() bool { return s.record().Activity.State == domain.ActivityExited })
		time.Sleep(1500 * time.Millisecond) // Past the first two looks.
		s.expectLost("without its host", domain.ActivityStatusRunning, domain.ActivityExited)
		s.waitForTurns(domain.TurnStateRunning)
	})
}

// storedReports files as the service does: once for each report's own ID.
type storedReports struct{ s *startingTask }

func (r storedReports) FileForSubagent(ctx context.Context, subagent domain.SessionRecord, rep report.SubagentReport) error {
	now := time.Now().UTC()
	_, err := r.s.st.CreateReport(ctx, domain.ReportRecord{
		ID: rep.ID, SessionID: subagent.ID, ProjectID: subagent.ProjectID, TargetSessionID: subagent.ParentSessionID, State: rep.State, Note: rep.Note,
		CreatedAt: now, AvailableAt: now, DeliveryState: domain.ReportPending, RepeatCount: 1,
	})
	return err
}

func TestAParentIsToldOnceOfASubagentKilledWithItsHost(t *testing.T) {
	s, subagent := newSubagentOf(t)
	s.spawn(subagent)
	s.waitUntilStarted()
	s.waitForArrival(1)
	s.svc.StopAll(t.Context())
	s.killHostAndAgent()
	for _, when := range []string{"after the start", "after another start"} {
		s.startAgain()
		s.waitForTurns(domain.TurnStateFailed)
		if got := s.record().Activity.State; got != domain.ActivityExited {
			t.Fatalf("%s the subagent reads %s, want exited", when, got)
		}
		if !s.svc.HasLiveChatController(subagent.ParentSessionID) {
			t.Fatalf("%s the parent, whose own agent lives, is not connected", when)
		}
		watcher := subagentsvc.New(subagentsvc.Deps{
			Store: s.st, Chat: s.svc, Sessions: s.manager, Reports: storedReports{s}, Logger: slog.New(slog.DiscardHandler),
			Now: func() time.Time { return time.Now().Add(time.Hour) }, // past the settle delay
		})
		for range 2 {
			watcher.Observe(cdc.Event{Type: cdc.EventSessionUpdated, SessionID: string(s.session), Payload: []byte(`{}`)})
			watcher.RunDue(t.Context())
		}
		reports, err := s.st.ListReportsBySession(t.Context(), s.session)
		if err != nil || len(reports) != 1 || !strings.Contains(reports[0].Note, "It ended without a result.") {
			t.Fatalf("%s the parent was told %+v (%v), want once", when, reports, err)
		}
		s.svc.StopAll(t.Context())
	}
}

// oneAccount is the account of every session that runs the scripted agent.
type oneAccount struct{}

func (oneAccount) SessionLaunchEnv(context.Context, domain.SessionID, domain.AgentHarness) (map[string]string, error) {
	return nil, nil
}
func (oneAccount) SessionLaunchEnvWith(context.Context, domain.SessionID, domain.AgentHarness, string) (map[string]string, error) {
	return nil, nil
}
func (oneAccount) BindSession(context.Context, domain.SessionID, domain.AgentHarness, string) error {
	return nil
}
func (oneAccount) CommitSession(context.Context, domain.SessionID, domain.AgentHarness, string) error {
	return nil
}
func (oneAccount) SessionAccountID(_ context.Context, _ domain.SessionID, harness domain.AgentHarness) (string, error) {
	if harness != domain.HarnessQwen {
		return "", nil
	}
	return "account", nil
}
func (oneAccount) ValidateAccount(context.Context, domain.AgentHarness, string) error { return nil }

// An account is removed only once no agent may still use it.
func TestAnAgentNotProvenGoneBlocksTheRemovalOfItsAccount(t *testing.T) {
	for name, proven := range map[string]bool{"proven gone": true, "no start recorded": false} {
		t.Run(name, func(t *testing.T) {
			s := newTaskWithARunningCommand(t, true)
			s.svc.StopAll(t.Context())
			s.killHostAndAgent()
			if !proven {
				path := filepath.Join(s.hostFolder(), "host.json")
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte(strings.Replace(string(b), `"providerStart"`, `"unknown"`, 1)), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			s.startAgain()
			s.manager.SetAgentAccounts(oneAccount{})
			if err := s.manager.ExitAgentsOnAccount(t.Context(), "account"); (err == nil) != proven {
				t.Fatalf("ExitAgentsOnAccount = %v, want it allowed %v", err, proven)
			}
		})
	}
}

// shareHost puts the chat of a stopped service on a host and agent that other
// chats may use too.
func (s *startingTask) shareHost() {
	s.t.Helper()
	ctx, folder := s.t.Context(), s.hostedChat.folder
	if err := persistenthost.Shutdown(ctx, folder, string(s.session)); err != nil {
		s.t.Fatal(err)
	}
	transport, err := persistenthost.ConnectOrStart(ctx, persistenthost.Config{
		SessionID: string(s.session), DataDir: folder, Workdir: folder, ShareCodex: true,
		Env: os.Environ(), Argv: []string{"/bin/sh", "-c", "exec sleep 600"},
	})
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = transport.Stdin.Close() })
}

// Removing an account deletes its folder, so an agent that outlived its host is
// ended first, though its session may read exited already. What it left open is
// closed then, long after the service stopped looking for its end.
func TestRemovingAnAccountEndsAnAgentThatOutlivesItsHost(t *testing.T) {
	for name, tc := range map[string]struct{ whileRunning, shared bool }{
		"the service runs":                            {whileRunning: true},
		"the service was stopped":                     {},
		"the service was stopped, the host is shared": {shared: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTaskWhoseAgentOutlivesItsHost(t, func(s *startingTask) {
				s.hostGone = func(domain.SessionID) bool { return false }
			})
			waiting := s.askAndQueue()
			if !tc.whileRunning {
				s.svc.StopAll(t.Context())
			}
			if tc.shared {
				s.shareHost()
			}
			agent := s.killHost()
			if tc.whileRunning {
				eventually(t, "the session never read exited", func() bool { return s.record().Activity.State == domain.ActivityExited })
			} else {
				s.startAgain()
				s.expectLost("before the removal", domain.ActivityStatusRunning, domain.ActivityWaitingInput)
			}
			mark := s.mark(resumeMarks)
			if err := errors.Join(os.MkdirAll(filepath.Dir(mark), 0o700), os.WriteFile(mark, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
			s.manager.SetAgentAccounts(oneAccount{})
			if err := s.manager.ExitAgentsOnAccount(t.Context(), "account"); err != nil {
				t.Fatalf("the first removal was refused: %v", err)
			}
			if _, err := os.Stat(mark); !tc.whileRunning && !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the agent would start again by itself: %v", err)
			}
			if !errors.Is(syscall.Kill(-agent, 0), syscall.ESRCH) {
				t.Fatal("the account would be removed while its agent runs")
			}
			s.expectLost("after the removal", domain.ActivityStatusFailed, domain.ActivityExited)
			if got := s.statusOf(domain.ActivityKindApproval); got != domain.ActivityStatusFailed {
				t.Errorf("the question reads %s, want it closed", got)
			}
			for i, turn := range s.turns() {
				if turn.State != domain.TurnStateFailed {
					t.Errorf("message %d reads %s, want failed", i+1, turn.State)
				}
			}
			s.requireCarriedReport(waiting, true)
			if _, err := s.manager.ResumeAgentWithMode(t.Context(), s.session); !errors.Is(err, ports.ErrChatRecoveryInconclusive) {
				t.Errorf("Resume = %v, want it refused, so no new work was closed", err)
			}
		})
	}
}

// What the refusal advises is true: a restart of the computer frees the account.
func TestAStoppedAgentNotProvenGoneKeepsItsAccountUntilAComputerRestart(t *testing.T) {
	s := newTaskWhoseAgentOutlivesItsHost(t)
	boot, _, _ := strings.Cut(s.hostProcesses().AgentStart, " ")
	agent := s.killHost()
	eventually(t, "the session never read exited", func() bool { return s.record().Activity.State == domain.ActivityExited })
	// Without the agent's start nobody can tell whose process it is.
	path := filepath.Join(s.hostFolder(), "host.json")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), s.hostProcesses().AgentStart, boot, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	s.manager.SetAgentAccounts(oneAccount{})
	if err := s.manager.ExitAgentsOnAccount(t.Context(), "account"); !errors.Is(err, ports.ErrAgentAccountStopUnproven) {
		t.Fatalf("ExitAgentsOnAccount = %v, want it refused for a stopped session", err)
	}
	if err := syscall.Kill(-agent, 0); err != nil {
		t.Fatalf("a process nobody can tell apart was ended: %v", err)
	}
	s.expectLost("while its agent may run", domain.ActivityStatusRunning, domain.ActivityExited)
	s.waitForTurns(domain.TurnStateRunning)
	s.killGroup(agent)
	s.restartComputer()
	if err := s.manager.ExitAgentsOnAccount(t.Context(), "account"); err != nil {
		t.Fatalf("after a restart of the computer: %v", err)
	}
}

// launch is a start of the service as the daemon does it, some time after now.
func (s *startingTask) launch(later time.Duration) {
	s.t.Helper()
	s.svc.StopAll(s.t.Context())
	s.later = later
	s.serve()
	written := func(folder string) time.Time {
		info, err := os.Stat(s.mark(folder))
		if err != nil {
			return time.Time{}
		}
		return info.ModTime()
	}
	resumeBefore, startBefore := written(resumeMarks), written(startMarks)
	if err := s.manager.NoteInterruptedWork(s.t.Context()); err != nil {
		s.t.Fatal(err)
	}
	for folder, before := range map[string]time.Time{resumeMarks: resumeBefore, startMarks: startBefore} {
		if written(folder).Equal(before) {
			continue
		}
		// A mark written now has the time of this start, not of the test.
		now := time.Now().Add(later)
		if err := os.Chtimes(s.mark(folder), now, now); err != nil {
			s.t.Fatal(err)
		}
	}
	if err := s.manager.Reconcile(s.t.Context()); err != nil {
		s.t.Fatal(err)
	}
}

// quit is the end of the app, which a restart of the computer brings too: it stops
// every agent. The stop of a killed one fails, as before.
func (s *startingTask) quit() {
	s.t.Helper()
	_ = s.manager.StopAgentsForQuit(s.t.Context())
	if err := s.svc.TerminateAll(s.t.Context()); err != nil {
		s.t.Fatal(err)
	}
}

func (s *startingTask) sweep() {
	s.t.Helper()
	if err := s.manager.ResumeAfterQuit(s.t.Context()); err != nil {
		s.t.Fatal(err)
	}
}

func (s *startingTask) mark(folder string) string {
	return filepath.Join(s.hostedChat.folder, folder, string(s.session))
}

func (s *startingTask) requireMark(folder string, want bool) {
	s.t.Helper()
	if _, err := os.Stat(s.mark(folder)); (err == nil) != want {
		s.t.Fatalf("the mark in %s: %v, want it there %v", folder, err, want)
	}
}

const (
	resumeMarks = "resume-after-quit"
	startMarks  = "start-after-restart"
)

// TestScriptedAgentWithHistory is the scripted agent, but one that can load its
// session: it replays the first message. An automatic resume starts no other.
func TestScriptedAgentWithHistory(t *testing.T) {
	if os.Getenv("AO_TEST_SCRIPTED_AGENT") == "" {
		return
	}
	service := os.Stdout
	written, agent, err := os.Pipe()
	if err != nil {
		os.Exit(1)
	}
	os.Stdout = agent
	go func() {
		loaded := false
		for lines := bufio.NewScanner(written); lines.Scan(); {
			line := strings.Replace(lines.Text(), `"agentCapabilities":{`, `"agentCapabilities":{"loadSession":true,`, 1)
			// The load is the first request with nothing to say in return.
			if !loaded && strings.HasSuffix(line, `"result":{}}`) {
				loaded = true
				_, _ = fmt.Fprintln(service, `{"jsonrpc":"2.0","method":"session/update","params":{"sessionId":"provider-session","update":`+
					`{"sessionUpdate":"user_message_chunk","messageId":"message-1","content":{"type":"text","text":"first"}}}}`)
			}
			_, _ = fmt.Fprintln(service, line)
		}
	}()
	TestScriptedAgent(t)
}

func (s *startingTask) nextAgentHasHistory() {
	s.config.Launch = func(context.Context, LaunchConfig) (Launch, error) {
		return Launch{
			Command: os.Args[0], Args: []string{"-test.run=^TestScriptedAgentWithHistory$"},
			Env: map[string]string{"AO_TEST_SCRIPTED_AGENT": s.agent},
		}, nil
	}
}

func (s *startingTask) requireAskedToGoOn(want int) {
	s.t.Helper()
	inbox, err := os.ReadFile(filepath.Join(s.agent, "inbox"))
	if got := strings.Count(string(inbox), "Pick up where you left off"); err != nil || got != want {
		s.t.Fatalf("the agent was asked %d times to go on, want %d (%v): %s", got, want, err, inbox)
	}
}

func TestAKilledAgentComesBackOnceTheComputerRestarted(t *testing.T) {
	s := newTaskWithARunningCommand(t, true)
	s.svc.StopAll(t.Context())
	s.killHostAndAgent()
	// Hours pass, and the app quits and starts again in between.
	for _, later := range []time.Duration{0, 3 * time.Hour} {
		s.launch(later)
		s.sweep()
		s.later += 2 * time.Hour
		s.sweep()
		s.expectLost("before the computer restarts", domain.ActivityStatusFailed, domain.ActivityExited)
		s.quit()
		s.requireMark(resumeMarks, true)
	}

	s.restartComputer()
	s.nextAgentHasHistory()
	s.launch(6 * time.Hour)
	s.sweep()
	eventually(t, "the agent never came back", func() bool { return s.record().Activity.State == domain.ActivityIdle })
	for range 3 {
		s.sweep()
	}
	s.waitForArrival(1)
	s.requireAskedToGoOn(1)
	s.requireMark(resumeMarks, false)
}

func TestAKilledAgentStaysStopped(t *testing.T) {
	for name, tc := range map[string]struct {
		first, restarted time.Duration
		ended            bool
	}{
		"a person ended it meanwhile":        {restarted: 2 * time.Hour, ended: true},
		"its turn is more than a day old":    {first: 20 * time.Hour, restarted: 25 * time.Hour},
		"the restart itself came a day late": {restarted: 25 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			s := newTaskWithARunningCommand(t, true)
			s.svc.StopAll(t.Context())
			s.killHostAndAgent()
			s.launch(tc.first)
			s.sweep()
			s.requireMark(resumeMarks, true)
			if tc.ended {
				if err := lifecycle.New(s.st, nil).MarkTerminated(t.Context(), s.session); err != nil {
					t.Fatal(err)
				}
				s.sweep()
				s.requireMark(resumeMarks, false)
			}
			s.quit()
			s.restartComputer()
			s.nextAgentHasHistory()
			s.launch(tc.restarted)
			s.sweep()
			s.requireMark(resumeMarks, false)
			if record := s.record(); record.Activity.State != domain.ActivityExited || record.IsTerminated != tc.ended || s.arrived() != 0 {
				t.Fatalf("the session changed: %s, terminated %v, %d messages", record.Activity.State, record.IsTerminated, s.arrived())
			}
		})
	}
}

func (s *startingTask) runOrchestrator(inTurn bool) {
	s.t.Helper()
	s.spawn(ports.SpawnConfig{ProjectID: "project", Kind: domain.KindOrchestrator, Prompt: "first"})
	s.waitUntilStarted()
	s.waitForArrival(1)
	want := domain.ActivityActive
	if !inTurn {
		s.answerPrompt(1)
		s.waitForTurns(domain.TurnStateCompleted)
		want = domain.ActivityIdle
	}
	eventually(s.t, "the orchestrator never got "+string(want), func() bool { return s.record().Activity.State == want })
}

// An orchestrator is started again however long the computer was off. Only a turn
// of the last day goes on.
func TestAKilledOrchestratorStartsOnceTheComputerRestarted(t *testing.T) {
	for name, tc := range map[string]struct {
		inTurn, ended bool
		off, tried    time.Duration
		asked         int
		stopped       bool
	}{
		"idle, off for hours":                    {off: 6 * time.Hour},
		"idle, off for three days":               {off: 72 * time.Hour},
		"in a turn, off for hours":               {inTurn: true, off: 6 * time.Hour, asked: 1},
		"in a turn, off for three days":          {inTurn: true, off: 72 * time.Hour},
		"in a turn, a person ended it meanwhile": {inTurn: true, ended: true, off: 6 * time.Hour, stopped: true},
		"idle, not up an hour after the restart": {off: 72 * time.Hour, tried: 61 * time.Minute, stopped: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := newStartingTask(t, domain.HarnessQwen)
			s.runOrchestrator(tc.inTurn)
			s.svc.StopAll(t.Context())
			s.killHostAndAgent()
			for _, later := range []time.Duration{0, 3 * time.Hour} {
				s.launch(later)
				s.later += 2 * time.Hour
				s.sweep()
				if got := s.record().Activity.State; got != domain.ActivityExited || s.arrived() != 0 {
					t.Fatalf("before the computer restarts the orchestrator reads %s, %d messages", got, s.arrived())
				}
				s.quit()
				s.requireMark(startMarks, true)
				s.requireMark(resumeMarks, tc.inTurn)
			}
			if tc.ended {
				if err := lifecycle.New(s.st, nil).MarkTerminated(t.Context(), s.session); err != nil {
					t.Fatal(err)
				}
			}

			s.restartComputer()
			s.nextAgentHasHistory()
			s.launch(5*time.Hour + tc.off)
			s.later += tc.tried
			s.sweep()
			if !tc.stopped {
				eventually(t, "the orchestrator never came back", func() bool { return s.record().Activity.State == domain.ActivityIdle })
			}
			s.sweep()
			s.requireMark(startMarks, false)
			s.requireMark(resumeMarks, false)
			if tc.stopped {
				if record := s.record(); record.Activity.State != domain.ActivityExited || record.IsTerminated != tc.ended || s.arrived() != 0 {
					t.Fatalf("the orchestrator changed: %s, terminated %v, %d messages", record.Activity.State, record.IsTerminated, s.arrived())
				}
				return
			}
			s.waitForArrival(tc.asked)
			s.requireAskedToGoOn(tc.asked)
		})
	}
}

// A quit still drops the marks of an agent that was not killed.
func TestAQuitDropsTheMarksOfAnAgentAPersonStopped(t *testing.T) {
	s := newStartingTask(t, domain.HarnessQwen)
	s.runOrchestrator(false)
	if _, err := s.manager.ExitAgent(t.Context(), s.session); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{resumeMarks, startMarks} {
		if err := os.MkdirAll(filepath.Dir(s.mark(folder)), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(s.mark(folder), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	s.quit()
	s.requireMark(resumeMarks, false)
	s.requireMark(startMarks, false)
}
