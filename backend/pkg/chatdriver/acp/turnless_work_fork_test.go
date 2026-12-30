package acp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/lifecycle"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	chatsvc "github.com/aoagents/agent-orchestrator/backend/internal/service/chat"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite/sqlitetest"
)

// turnlessChat is a chat whose agent process outlives the service. Each start
// is a service of its own, with the real driver, store and activity rules,
// attached to that process.
type turnlessChat struct {
	t       *testing.T
	st      *sqlite.Store
	session domain.SessionID
	folder  string
	config  Config
	svc     *chatsvc.Service
	host    net.Conn
	// agentStarted is when the agent process started.
	agentStarted time.Time
	// halfClosed is what the stand-in host does once the service has closed only
	// its sending side; nil is a connection that cannot do that.
	halfClosed func(host net.Conn)
	// connect replaces the stand-in host, which start sets up otherwise.
	connect func(context.Context, persistenthost.Config) (*persistenthost.Transport, error)
	// asked and answered are what the host sends again to a service that connects.
	asked    []map[string]any
	answered []map[string]any
	// prompt is the request id of the running turn.
	prompt json.RawMessage
	// hostGone is the service's proof that the agent process and its host are gone.
	hostGone func(domain.SessionID) bool
	// stopHost is how the service stops a host it is not connected to.
	stopHost func(context.Context, domain.SessionID) error
	// log takes the service's log, when a test reads it.
	log io.Writer
	// newSession makes the next start create the agent's session, not resume it.
	newSession bool
}

// testTurnlessChat runs a test on a fake clock.
func testTurnlessChat(t *testing.T, test func(t *testing.T)) {
	t.Helper()
	// Other tests copy the migrated database the first open builds, so build it
	// under the real clock.
	sqlitetest.MustOpen(t)
	synctest.Test(t, test)
}

func newTurnlessChat(t *testing.T, config Config) *turnlessChat {
	t.Helper()
	return newTurnlessChatOn(t, config, nil)
}

func newTurnlessChatOn(t *testing.T, config Config, connect func(context.Context, persistenthost.Config) (*persistenthost.Transport, error), project ...domain.ProjectID) *turnlessChat {
	t.Helper()
	st := sqlitetest.MustOpen(t)
	folder := t.TempDir()
	var projectID domain.ProjectID
	if len(project) != 0 {
		projectID = project[0]
		if err := st.UpsertProject(t.Context(), domain.ProjectRecord{ID: string(projectID), Path: folder, RegisteredAt: time.Now().UTC()}); err != nil {
			t.Fatal(err)
		}
	}
	config.Harness = domain.HarnessQwen
	config.Capabilities = turnlessCaps()
	if config.Launch == nil {
		config.Launch = func(context.Context, LaunchConfig) (Launch, error) { return Launch{Command: "fake"}, nil }
	}
	session, err := st.CreateSession(t.Context(), domain.SessionRecord{
		ProjectID: projectID,
		Kind:      domain.KindWorker, Harness: config.Harness, Mode: domain.SessionModeChat,
		Metadata:  domain.SessionMetadata{ProviderConversationID: "provider-session"},
		Activity:  domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now().UTC()},
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &turnlessChat{t: t, st: st, session: session.ID, folder: folder, config: config, agentStarted: time.Now(), connect: connect}
	c.start()
	t.Cleanup(func() { c.stop() })
	return c
}

func turnlessCaps() ports.ChatCapabilities {
	return ports.ChatCapabilities{
		ports.ChatCapabilityStreaming: true, ports.ChatCapabilityTools: true, ports.ChatCapabilityApprovals: true,
		ports.ChatCapabilityInterrupt: true, ports.ChatCapabilityResume: true,
	}
}

func (c *turnlessChat) start() {
	c.t.Helper()
	if err := c.tryStart(); err != nil {
		c.t.Fatalf("Start: %v", err)
	}
	for _, frame := range append(slices.Clone(c.asked), c.answered...) {
		c.send(frame)
	}
}

func (c *turnlessChat) tryStart() error {
	c.t.Helper()
	initialize, _ := json.Marshal(acpsdk.InitializeResponse{ProtocolVersion: acpsdk.ProtocolVersionNumber})
	setup, _ := json.Marshal(acpsdk.NewSessionResponse{SessionId: "provider-session"})
	daemon, host := net.Pipe()
	c.host = host
	go c.acceptAnswers(host)
	driver := New(c.config, slog.New(slog.DiscardHandler))
	driver.connectHost = func(context.Context, persistenthost.Config) (*persistenthost.Transport, error) {
		var stdin io.WriteCloser = daemon
		if c.halfClosed != nil {
			stdin = &halfClosingConn{Conn: daemon, halfClosed: func() { c.halfClosed(host) }}
		}
		return &persistenthost.Transport{
			Stdin: stdin, Stdout: daemon, Reconnected: true, StartedAt: c.agentStarted,
			ACPState: &persistenthost.ACPState{InitializeResult: initialize, SessionResult: setup, SessionID: "provider-session"},
		}, nil
	}
	if c.connect != nil {
		driver.connectHost = c.connect
	}
	log := slog.New(slog.DiscardHandler)
	if c.log != nil {
		log = slog.New(slog.NewTextHandler(c.log, nil))
	}
	c.svc = chatsvc.New(chatsvc.Options{
		Store: c.st, Sessions: c.st, Drivers: turnlessDrivers{driver}, Log: log,
		NewID: uuid.NewString, Activity: lifecycle.New(c.st, nil), ProviderHostGone: c.hostGone, StopProviderHost: c.stopHost,
		Reader: chatsvc.SnapshotReaderFunc(func(ctx context.Context, id string) (chatsvc.ConversationRows, error) {
			snapshot, err := c.st.LoadConversationSnapshot(ctx, id)
			return chatsvc.ConversationRows{
				Conversation: snapshot.Conversation, ActiveBranch: snapshot.ActiveBranch,
				Turns: snapshot.Turns, Messages: snapshot.Messages, Activities: snapshot.Activities,
			}, err
		}),
	})
	providerSession := "provider-session"
	if c.newSession {
		c.newSession, providerSession = false, ""
	}
	_, err := c.svc.Start(c.t.Context(), chatsvc.StartConfig{
		SessionID: c.session, Harness: c.config.Harness, WorkspacePath: c.folder, DataDir: c.folder,
		ProviderConversationID: providerSession,
	})
	return err
}

// acceptAnswers records the user's answers as the real host does.
func (c *turnlessChat) acceptAnswers(host net.Conn) {
	for lines := bufio.NewScanner(host); lines.Scan(); {
		var call struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		if json.Unmarshal(lines.Bytes(), &call) != nil {
			continue
		}
		if call.Method == acpsdk.AgentMethodSessionPrompt {
			c.prompt = call.ID
		}
		if call.Method != persistenthost.ACPInteractionCommandMethod {
			continue
		}
		eventID := fmt.Sprint("answer-to-", call.Params["requestId"])
		c.asked = slices.DeleteFunc(c.asked, func(frame map[string]any) bool { return frame["id"] == call.Params["requestId"] })
		call.Params["eventId"] = eventID
		c.answered = append(c.answered, map[string]any{"method": call.Method, "params": call.Params})
		_, _ = fmt.Fprintf(host, `{"jsonrpc":"2.0","id":%s,"result":{"eventId":%q}}`+"\n", call.ID, eventID)
	}
}

func (c *turnlessChat) request(id, method string, params map[string]any) {
	c.t.Helper()
	params["_meta"] = map[string]any{persistenthost.ACPRequestIDMetaKey: id}
	params["sessionId"] = "provider-session"
	frame := map[string]any{"id": id, "method": method, "params": params}
	c.asked = append(c.asked, frame)
	c.send(frame)
	c.expect(0, domain.ActivityWaitingInput, "after request "+id)
}

func (c *turnlessChat) askToRun(id, tool string) {
	c.t.Helper()
	c.request(id, "session/request_permission", map[string]any{
		"toolCall": map[string]any{"toolCallId": tool, "title": "Run checks", "kind": "execute"},
		"options": []map[string]any{
			{"optionId": "yes", "name": "Allow", "kind": "allow_once"},
			{"optionId": "no", "name": "Reject", "kind": "reject_once"},
		},
	})
}

func (c *turnlessChat) askQuestion(id string) {
	c.t.Helper()
	c.request(id, "elicitation/create", map[string]any{
		"mode": "form", "message": "Which branch?",
		"requestedSchema": map[string]any{"type": "object", "properties": map[string]any{}},
	})
}

func (c *turnlessChat) decide(id, option string) {
	c.t.Helper()
	if err := c.svc.Resolve(c.t.Context(), c.session, id, ports.ChatDecision{ID: option}); err != nil {
		c.t.Fatal(err)
	}
	synctest.Wait()
}

func (c *turnlessChat) answerQuestion(id string) {
	c.t.Helper()
	if err := c.svc.ResolveInput(c.t.Context(), c.session, id, ports.ChatInputResponse{
		Action: ports.ChatInputActionAccept, Content: map[string]any{},
	}); err != nil {
		c.t.Fatal(err)
	}
	synctest.Wait()
}

// turn runs a whole turn of the user's in which the agent sends update.
func (c *turnlessChat) turn(update acpsdk.SessionUpdate) {
	c.t.Helper()
	if _, err := c.svc.Send(c.t.Context(), c.session, ports.ChatUserMessage{
		Text: "Run the checks.", ClientMessageID: "message-1", Origin: domain.MessageOriginHuman,
	}); err != nil {
		c.t.Fatal(err)
	}
	synctest.Wait()
	c.update(update)
	c.send(map[string]any{"id": c.prompt, "result": map[string]any{"stopReason": "end_turn"}})
	c.expect(time.Second, domain.ActivityIdle, "after the turn")
}

func (c *turnlessChat) stop() {
	c.svc.StopAll(context.Background())
	_ = c.host.Close()
}

func (c *turnlessChat) restart() {
	c.t.Helper()
	c.stop()
	c.start()
}

func (c *turnlessChat) send(frame map[string]any) {
	c.t.Helper()
	frame["jsonrpc"] = "2.0"
	line, err := json.Marshal(frame)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.host.Write(append(line, '\n')); err != nil {
		c.t.Fatalf("write frame: %v", err)
	}
	synctest.Wait()
}

// sendAtStop has the host's last update reach each service that starts after this
// only once that service has been told to stop.
func (c *turnlessChat) sendAtStop(update acpsdk.SessionUpdate) {
	c.t.Helper()
	line, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": acpsdk.SessionNotification{SessionId: "provider-session", Update: update}})
	if err != nil {
		c.t.Fatal(err)
	}
	sent := false
	c.halfClosed = func(host net.Conn) {
		if !sent {
			sent = true
			_, _ = host.Write(append(line, '\n'))
		}
		_ = host.Close()
	}
}

func (c *turnlessChat) update(update acpsdk.SessionUpdate) {
	c.t.Helper()
	c.send(map[string]any{"method": "session/update", "params": acpsdk.SessionNotification{SessionId: "provider-session", Update: update}})
}

// setWaiting stores the state a failed turn or a needed sign-in leaves: the chat
// waits for the user, with no request to answer.
func (c *turnlessChat) setWaiting() {
	c.t.Helper()
	c.setState(domain.ActivityWaitingInput)
}

func (c *turnlessChat) setState(state domain.ActivityState) {
	c.t.Helper()
	rec := c.record()
	rec.Activity = domain.Activity{State: state, LastActivityAt: time.Now().UTC()}
	if err := c.st.UpdateSession(c.t.Context(), rec); err != nil {
		c.t.Fatal(err)
	}
}

func (c *turnlessChat) record() domain.SessionRecord {
	c.t.Helper()
	rec, found, err := c.st.GetSession(context.Background(), c.session)
	if err != nil || !found {
		c.t.Fatalf("read session: found=%v err=%v", found, err)
	}
	return rec
}

// report has the agent say that it is running or idle.
func (c *turnlessChat) report(state string) {
	c.t.Helper()
	c.send(map[string]any{"method": claudeSDKMessageMethod, "params": map[string]any{
		"sessionId": "provider-session",
		"message":   map[string]any{"type": "system", "subtype": "session_state_changed", "state": state},
	}})
}

// expectMessages compares the stored messages, outside any turn. A message that
// can still grow ends in "...".
func (c *turnlessChat) expectMessages(when string, want ...string) {
	c.t.Helper()
	messages, _ := (&hostedChat{turnlessChat: c}).snapshot()
	var got []string
	for _, message := range messages {
		text := message.Text
		if message.Streaming {
			text += "..."
		}
		if message.TurnID != "" {
			text += " in turn " + message.TurnID
		}
		got = append(got, text)
	}
	if !slices.Equal(got, want) {
		c.t.Fatalf("%s the messages are %q, want %q", when, got, want)
	}
}

// expect waits, then reads the chat's stored activity.
func (c *turnlessChat) expect(after time.Duration, want domain.ActivityState, when string) {
	c.t.Helper()
	time.Sleep(after)
	synctest.Wait()
	rec := c.record()
	if rec.Activity.State != want {
		c.t.Fatalf("%s the chat is %s, want %s", when, rec.Activity.State, want)
	}
}

// expectScopedItems checks that the stored items carry the branch's scope and
// not the agent's own ids, as in a real chat.
func (c *turnlessChat) expectScopedItems(want int) {
	c.t.Helper()
	conversation, err := c.st.ConversationForSession(context.Background(), c.session)
	if err != nil {
		c.t.Fatal(err)
	}
	snapshot, err := c.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		c.t.Fatal(err)
	}
	if len(snapshot.Activities) != want {
		c.t.Fatalf("stored items = %d, want %d", len(snapshot.Activities), want)
	}
	for _, item := range snapshot.Activities {
		if !strings.HasPrefix(item.ProviderItemID, "acp:") {
			c.t.Fatalf("stored item id = %q, want a scoped id", item.ProviderItemID)
		}
	}
}

type turnlessDrivers struct{ ports.ChatDriver }

func (d turnlessDrivers) Driver(domain.AgentHarness) (ports.ChatDriver, error) {
	return d.ChatDriver, nil
}
func (turnlessDrivers) SupportsChat(domain.AgentHarness) bool { return true }

func runningCommand(id string) acpsdk.SessionUpdate {
	return acpsdk.StartToolCall(acpsdk.ToolCallId(id), "run checks",
		acpsdk.WithStartKind(acpsdk.ToolKindExecute), acpsdk.WithStartStatus(acpsdk.ToolCallStatusInProgress))
}

func announcedCommand(id string) acpsdk.SessionUpdate {
	return acpsdk.StartToolCall(acpsdk.ToolCallId(id), "run checks",
		acpsdk.WithStartKind(acpsdk.ToolKindExecute), acpsdk.WithStartStatus(acpsdk.ToolCallStatusPending))
}

func commandProgress(id string) acpsdk.SessionUpdate {
	return acpsdk.UpdateToolCall(acpsdk.ToolCallId(id), acpsdk.WithUpdateStatus(acpsdk.ToolCallStatusInProgress))
}

func finishedCommand(id string) acpsdk.SessionUpdate {
	return acpsdk.UpdateToolCall(acpsdk.ToolCallId(id), acpsdk.WithUpdateStatus(acpsdk.ToolCallStatusCompleted))
}

// The agent worked with no turn running and stopped. Only the driver's own
// quiet wait ends that work, and a service restart used to take it along.
func TestTurnlessWorkEndsAfterARestart(t *testing.T) {
	for _, stoppedFor := range []time.Duration{2 * time.Second, 20 * time.Second} {
		t.Run(stoppedFor.String(), func(t *testing.T) {
			testTurnlessChat(t, func(t *testing.T) {
				chat := newTurnlessChat(t, Config{})
				chat.update(acpsdk.UpdateAgentMessageText("Looking at the results."))
				chat.expect(stoppedFor, domain.ActivityActive, "before the restart")
				chat.restart()
				chat.expect(5*time.Second, domain.ActivityActive, "just after the restart")
				chat.expect(providerCycleQuietWait, domain.ActivityIdle, "once the agent stayed quiet")
			})
		})
	}
}

// A command its agent process never finished reads running for good. It is not
// work of the process that took over.
func TestTurnlessWorkEndsWithACommandAnEarlierAgentLeft(t *testing.T) {
	testTurnlessChat(t, func(t *testing.T) {
		chat := newTurnlessChat(t, Config{})
		chat.update(runningCommand("call-1"))
		time.Sleep(time.Second)
		chat.agentStarted = time.Now()
		chat.restart()
		chat.update(acpsdk.UpdateAgentMessageText("Looking at the results."))
		chat.expect(20*time.Second, domain.ActivityActive, "20 s after new output")
		chat.expect(15*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
	})
}

func TestTurnlessWorkGoesOnAfterARestart(t *testing.T) {
	t.Run("more output", func(t *testing.T) {
		testTurnlessChat(t, func(t *testing.T) {
			chat := newTurnlessChat(t, Config{})
			chat.update(acpsdk.UpdateAgentMessageText("Looking at the results."))
			chat.restart()
			time.Sleep(20 * time.Second)
			chat.update(acpsdk.UpdateAgentMessageText("Still looking."))
			chat.expect(20*time.Second, domain.ActivityActive, "20 s after new output")
			chat.expect(15*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
		})
	})
	t.Run("commands running", func(t *testing.T) {
		testTurnlessChat(t, func(t *testing.T) {
			chat := newTurnlessChat(t, Config{})
			chat.update(runningCommand("call-1"))
			chat.update(runningCommand("call-2"))
			chat.expectScopedItems(2)
			chat.restart()
			chat.expect(5*time.Minute, domain.ActivityActive, "with both commands running")
			chat.update(finishedCommand("call-1"))
			chat.expect(5*time.Minute, domain.ActivityActive, "with one command running")
			chat.update(finishedCommand("call-2"))
			chat.expect(5*time.Second, domain.ActivityActive, "just after the last command")
			chat.expect(providerCycleQuietWait, domain.ActivityIdle, "once the agent stayed quiet")
		})
	})
	t.Run("waiting for the user", func(t *testing.T) {
		testTurnlessChat(t, func(t *testing.T) {
			chat := newTurnlessChat(t, Config{})
			chat.stop()
			chat.setWaiting()
			chat.start()
			chat.expect(5*time.Minute, domain.ActivityWaitingInput, "while the user has not answered")
		})
	})
	// Claude Code says itself when it stops, so quiet proves nothing.
	t.Run("agent that reports its own state", func(t *testing.T) {
		testTurnlessChat(t, func(t *testing.T) {
			chat := newTurnlessChat(t, Config{ReportsWorkState: true})
			chat.report("running")
			chat.restart()
			chat.expect(5*time.Minute, domain.ActivityActive, "while the agent has not stopped")
			chat.report("idle")
			chat.expect(0, domain.ActivityIdle, "once the agent said it stopped")
		})
	})
}

func namedText(id, text string) acpsdk.SessionUpdate {
	update := acpsdk.UpdateAgentMessageText(text)
	update.AgentMessageChunk.MessageId = &id
	return update
}

// A message written outside any turn ends with that work. A restart before then
// used to leave it unfinished for good.
func TestTurnlessMessageIsFinishedAfterARestart(t *testing.T) {
	leaveMessage := map[string]func(chat *turnlessChat){
		"cut off": func(chat *turnlessChat) {
			chat.update(acpsdk.UpdateAgentMessageText("The build passed."))
			chat.restart()
		},
		"saved during the stop": func(chat *turnlessChat) {
			chat.sendAtStop(acpsdk.UpdateAgentMessageText("The build passed."))
			chat.restart()
			if chat.config.ReportsWorkState {
				chat.report("running")
			}
			chat.restart()
		},
	}
	for name, leave := range leaveMessage {
		t.Run(name, func(t *testing.T) {
			t.Run("agent that goes quiet", func(t *testing.T) {
				testTurnlessChat(t, func(t *testing.T) {
					chat := newTurnlessChat(t, Config{})
					leave(chat)
					chat.expect(20*time.Second, domain.ActivityActive, "20 s after the restart")
					chat.expectMessages("20 s after the restart", "The build passed....")
					chat.expect(15*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
					chat.expectMessages("once the agent stayed quiet", "The build passed.")
				})
			})
			t.Run("agent that says it stopped", func(t *testing.T) {
				testTurnlessChat(t, func(t *testing.T) {
					chat := newTurnlessChat(t, Config{ReportsWorkState: true})
					chat.report("running")
					leave(chat)
					chat.update(acpsdk.SessionUpdate{UsageUpdate: &acpsdk.SessionUsageUpdate{Used: 10, Size: 100}})
					chat.expect(5*time.Minute, domain.ActivityActive, "while the agent has not stopped")
					chat.expectMessages("while the agent has not stopped", "The build passed....")
					chat.report("idle")
					chat.expect(0, domain.ActivityIdle, "once the agent said it stopped")
					chat.expectMessages("once the agent said it stopped", "The build passed.")
				})
			})
		})
	}
	t.Run("when the user's next turn starts", func(t *testing.T) {
		testTurnlessChat(t, func(t *testing.T) {
			chat := newTurnlessChat(t, Config{ReportsWorkState: true})
			chat.report("running")
			chat.update(acpsdk.UpdateAgentMessageText("The build passed."))
			chat.restart()
			if _, err := chat.svc.Send(t.Context(), chat.session, ports.ChatUserMessage{
				Text: "Thanks.", ClientMessageID: "message-1", Origin: domain.MessageOriginHuman,
			}); err != nil {
				t.Fatal(err)
			}
			synctest.Wait()
			messages, _ := (&hostedChat{turnlessChat: chat}).snapshot()
			if first := messages[0]; first.Text != "The build passed." || first.Streaming {
				t.Fatalf("the message is %q, still arriving %v", first.Text, first.Streaming)
			}
		})
	})
	t.Run("while a request waits for the user", func(t *testing.T) {
		testTurnlessChat(t, func(t *testing.T) {
			chat := newTurnlessChat(t, Config{})
			chat.update(acpsdk.UpdateAgentMessageText("May I run the checks?"))
			chat.send(map[string]any{"id": "permission-1", "method": "session/request_permission", "params": map[string]any{
				"sessionId": "provider-session",
				"toolCall":  map[string]any{"toolCallId": "call-1", "title": "Run checks", "kind": "execute"},
				"options":   []map[string]any{{"optionId": "allow", "name": "Allow", "kind": "allow_once"}},
			}})
			chat.restart()
			chat.expect(5*time.Minute, domain.ActivityWaitingInput, "while the user has not answered")
			chat.expectMessages("while the user has not answered", "May I run the checks?")
		})
	})
}

// The agent outlives the service, so it can go on with the message it was
// writing. That message keeps its text and stays open until the agent is done.
func TestTurnlessMessageGoesOnAfterARestart(t *testing.T) {
	for _, reports := range []bool{false, true} {
		t.Run(fmt.Sprintf("reports its state %v", reports), func(t *testing.T) {
			testTurnlessChat(t, func(t *testing.T) {
				chat := newTurnlessChat(t, Config{ReportsWorkState: reports})
				if reports {
					chat.report("running")
					chat.update(runningCommand("call-1")) // its idle ends the work, not this
				}
				chat.sendAtStop(namedText("message-1", " two"))
				chat.restart()
				chat.update(namedText("message-1", "One"))
				chat.restart()
				for _, more := range []string{" three", " four"} {
					time.Sleep(20 * time.Second)
					chat.update(namedText("message-1", more))
				}
				chat.expect(20*time.Second, domain.ActivityActive, "20 s after the last text")
				chat.expectMessages("20 s after the last text", "One two three four...")
				// Without its idle, quiet ends this work as it does without a restart.
				chat.expect(15*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
				chat.expectMessages("once the agent stayed quiet", "One two three four")
			})
		})
	}
}

// Finishing the message must not make a chat that is done read as working.
func TestTurnlessWorkThatEndedStaysEndedAfterARestart(t *testing.T) {
	testTurnlessChat(t, func(t *testing.T) {
		chat := newTurnlessChat(t, Config{ReportsWorkState: true})
		chat.report("running")
		chat.update(acpsdk.UpdateAgentMessageText("The build passed."))
		chat.report("idle")
		chat.restart()
		chat.expect(0, domain.ActivityIdle, "after the restart")
		chat.expect(5*time.Minute, domain.ActivityIdle, "long after the restart")
		chat.expectMessages("long after the restart", "The build passed.")
	})
}

// A chat can wait for the user with no request, after a failed turn or for a
// sign-in. A message an earlier restart left open must not end that wait.
func TestOldOpenMessageDoesNotEndAWaitForTheUser(t *testing.T) {
	testTurnlessChat(t, func(t *testing.T) {
		chat := newTurnlessChat(t, Config{})
		chat.update(acpsdk.UpdateAgentMessageText("The build passed."))
		chat.stop()
		chat.setWaiting()
		chat.start()
		chat.expect(5*time.Minute, domain.ActivityWaitingInput, "while the user has not answered")
	})
}

func namedThought(id, text string) acpsdk.SessionUpdate {
	update := acpsdk.UpdateAgentThoughtText(text)
	update.AgentThoughtChunk.MessageId = &id
	return update
}

// expectText compares the stored messages and reasoning outside any turn, in
// order. Text that can still grow ends in "...", and other text of an item that
// did not complete in its status.
func (c *turnlessChat) expectText(when string, want ...string) {
	c.t.Helper()
	messages, activities := (&hostedChat{turnlessChat: c}).snapshot()
	var got []string
	for _, message := range messages {
		if message.TurnID != "" {
			continue
		}
		text := message.Text
		if message.Streaming {
			text += "..."
		}
		got = append(got, text)
	}
	for _, activity := range activities {
		if activity.TurnID != "" || activity.Kind != domain.ActivityKindReasoning {
			continue
		}
		text := activity.StreamedText
		switch activity.Status {
		case domain.ActivityStatusRunning:
			text += "..."
		case domain.ActivityStatusCompleted:
		default:
			text += " (" + string(activity.Status) + ")"
		}
		got = append(got, text)
	}
	if !slices.Equal(got, want) {
		c.t.Fatalf("%s the text is %q, want %q", when, got, want)
	}
}

func eachAgent(t *testing.T, test func(t *testing.T, chat *turnlessChat)) {
	t.Helper()
	for _, reports := range []bool{false, true} {
		t.Run(fmt.Sprintf("reports its state %v", reports), func(t *testing.T) {
			testTurnlessChat(t, func(t *testing.T) {
				test(t, newTurnlessChat(t, Config{ReportsWorkState: reports}))
			})
		})
	}
}

// Reasoning written outside any turn ends with that work, as a message does.
func TestTurnlessReasoningIsFinishedAfterARestart(t *testing.T) {
	eachAgent(t, func(_ *testing.T, chat *turnlessChat) {
		if chat.config.ReportsWorkState {
			chat.report("running")
		}
		chat.update(acpsdk.UpdateAgentThoughtText("The build is next."))
		chat.restart()
		chat.expect(20*time.Second, domain.ActivityActive, "20 s after the restart")
		chat.expectText("20 s after the restart", "The build is next....")
		if chat.config.ReportsWorkState {
			chat.expect(5*time.Minute, domain.ActivityActive, "while the agent has not stopped")
			chat.expectText("while the agent has not stopped", "The build is next....")
			chat.report("idle")
		}
		chat.expect(15*time.Second, domain.ActivityIdle, "once the agent was done")
		chat.expectText("once the agent was done", "The build is next.")
	})
}

// The agent can go on with the reasoning it was at. Nothing of it may be lost,
// and it stays open until the agent is done.
func TestTurnlessReasoningGoesOnAfterARestart(t *testing.T) {
	eachRestart(t, func(_ *testing.T, chat *turnlessChat, maybeRestart func()) {
		chat.update(namedThought("thought-1", "One"))
		maybeRestart()
		for _, more := range []string{" two", " three"} {
			time.Sleep(20 * time.Second)
			chat.update(namedThought("thought-1", more))
		}
		chat.expect(20*time.Second, domain.ActivityActive, "20 s after the last text")
		chat.expectText("20 s after the last text", "One two three...")
		chat.expect(15*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
		chat.expectText("once the agent stayed quiet", "One two three")
		maybeRestart()
		chat.expect(5*time.Minute, domain.ActivityIdle, "after a later restart")
		chat.expectText("after a later restart", "One two three")
	})
}

// The service keeps only the start of very long reasoning and marks it as cut.
// Finishing it must not make that start look like all of it.
func TestLongTurnlessReasoningStaysMarkedAsCut(t *testing.T) {
	testTurnlessChat(t, func(t *testing.T) {
		chat := newTurnlessChat(t, Config{})
		chat.update(namedThought("thought-1", strings.Repeat("a", 40*1024)))
		chat.restart()
		stored := func() domain.ConversationActivity {
			_, activities := (&hostedChat{turnlessChat: chat}).snapshot()
			return activities[0]
		}
		before := stored()
		if !before.StreamedTextTruncated {
			t.Fatal("the reasoning is not cut, so this proves nothing")
		}
		chat.update(namedThought("thought-1", "the end"))
		chat.expect(35*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
		after := stored()
		if after.Status != domain.ActivityStatusCompleted || after.StreamedText != before.StreamedText || !after.StreamedTextTruncated {
			t.Fatalf("after the end: status %s, %d characters (before %d), marked as cut %v",
				after.Status, len(after.StreamedText), len(before.StreamedText), after.StreamedTextTruncated)
		}
	})
}

// An earlier restart left text open for good. A chat that is idle, or waits for
// the user with no request to answer, finishes it and reads the same throughout.
func TestOldOpenTextIsFinishedInAChatThatDoesNotWork(t *testing.T) {
	for _, state := range []domain.ActivityState{domain.ActivityIdle, domain.ActivityWaitingInput} {
		t.Run(string(state), func(t *testing.T) {
			eachAgent(t, func(t *testing.T, chat *turnlessChat) {
				chat.update(namedText("message-1", "The build passed."))
				chat.update(namedThought("thought-1", "Tests are next."))
				chat.stop()
				time.Sleep(time.Second)
				if state == domain.ActivityWaitingInput {
					// The turn that failed, or could not sign in, came after that text.
					chat.failedTurn()
				}
				chat.setState(state)
				before := chat.record().Activity
				for _, when := range []string{"after the first restart", "after a later restart"} {
					chat.start()
					for range 40 {
						chat.expect(time.Second, state, when)
					}
					chat.expectText(when, "The build passed.", "Tests are next.")
					if after := chat.record().Activity; after != before {
						t.Fatalf("%s the chat's activity is %+v, want it untouched: %+v", when, after, before)
					}
					chat.stop()
				}
			})
		})
	}
}

// failedTurn stores a turn of the user's that started and failed just now.
func (c *turnlessChat) failedTurn() {
	c.t.Helper()
	ctx, now := c.t.Context(), time.Now()
	conversation, err := c.st.ConversationForSession(ctx, c.session)
	if err != nil {
		c.t.Fatal(err)
	}
	if _, err := c.st.AppendUserMessage(ctx, conversation.ID, c.session, "earlier-service", domain.ConversationMessage{
		ID: "asked", Role: domain.MessageRoleUser, Origin: domain.MessageOriginHuman, Text: "Go on.", ClientMessageID: "asked",
	}, "failed-turn", now); err != nil {
		c.t.Fatal(err)
	}
	if err := c.st.BindTurnToProvider(ctx, "failed-turn", "failed-turn", now); err != nil {
		c.t.Fatal(err)
	}
	if err := c.st.SettleTurnByID(ctx, "failed-turn", domain.TurnStateFailed, "sign in again", now); err != nil {
		c.t.Fatal(err)
	}
}

// Text written after the last turn is over once an agent that goes quiet has.
// One that reports its own state has not said so yet, and the next turn ends it.
func TestOpenTextOfAWaitingChatEndsWithTheAgentsWork(t *testing.T) {
	eachAgent(t, func(t *testing.T, chat *turnlessChat) {
		chat.update(acpsdk.UpdateAgentMessageText("The build passed."))
		chat.stop()
		chat.setWaiting()
		chat.start()
		chat.expect(5*time.Minute, domain.ActivityWaitingInput, "while the user has not answered")
		if !chat.config.ReportsWorkState {
			chat.expectText("while the user has not answered", "The build passed.")
			return
		}
		chat.expectText("while the user has not answered", "The build passed....")
		if _, err := chat.svc.Send(t.Context(), chat.session, ports.ChatUserMessage{
			Text: "Thanks.", ClientMessageID: "message-1", Origin: domain.MessageOriginHuman,
		}); err != nil {
			t.Fatal(err)
		}
		synctest.Wait()
		chat.expectText("once the next turn started", "The build passed.")
	})
}

// The agent outlives the service, so it can also start to work again in a chat
// that did not read as working. Its text is kept and the chat follows it.
func TestAgentGoesOnInAChatWithOldOpenText(t *testing.T) {
	for _, state := range []domain.ActivityState{domain.ActivityIdle, domain.ActivityWaitingInput} {
		t.Run(string(state), func(t *testing.T) {
			eachAgent(t, func(_ *testing.T, chat *turnlessChat) {
				chat.update(namedText("message-1", "One"))
				chat.update(namedThought("thought-1", "Red"))
				chat.stop()
				chat.setState(state)
				chat.start()
				chat.expect(20*time.Second, state, "before the agent went on")
				if chat.config.ReportsWorkState {
					chat.report("running")
				}
				chat.update(namedText("message-1", " two"))
				chat.update(namedThought("thought-1", " green"))
				chat.expect(20*time.Second, domain.ActivityActive, "20 s after new text")
				chat.expectText("20 s after new text", "One two...", "Red green...")
				if chat.config.ReportsWorkState {
					chat.expect(5*time.Minute, domain.ActivityActive, "while the agent has not stopped")
					chat.report("idle")
				}
				chat.expect(15*time.Second, domain.ActivityIdle, "once the agent was done")
				chat.expectText("once the agent was done", "One two", "Red green")
			})
		})
	}
}

// Answering a request lets the agent go on, so the end of its work has to end
// that again, also when the service took over while the request was open.
func TestAnswerAfterARestartWithOpenTextEndsAgain(t *testing.T) {
	for name, restart := range map[string]func(chat *turnlessChat){
		"asked before the restart": func(chat *turnlessChat) {
			chat.askQuestion("request-1")
			chat.restart()
			time.Sleep(20 * time.Second)
		},
		"asked in a chat that was idle": func(chat *turnlessChat) {
			chat.stop()
			chat.setState(domain.ActivityIdle)
			chat.start()
			time.Sleep(20 * time.Second)
			chat.askQuestion("request-1")
		},
	} {
		t.Run(name, func(t *testing.T) {
			testTurnlessChat(t, func(t *testing.T) {
				chat := newTurnlessChat(t, Config{})
				chat.update(acpsdk.UpdateAgentThoughtText("Which branch is it?"))
				restart(chat)
				chat.answerQuestion("request-1")
				chat.expect(20*time.Second, domain.ActivityActive, "20 s after the answer")
				chat.expect(15*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
				chat.expectText("once the agent stayed quiet", "Which branch is it?")
			})
		})
	}
}

// An agent that reports its own state may work on quietly after the answer, so
// finishing the old text must not make the chat read as idle.
func TestAnswerWithOldOpenTextLeavesTheEndToAnAgentThatReportsIt(t *testing.T) {
	testTurnlessChat(t, func(t *testing.T) {
		chat := newTurnlessChat(t, Config{ReportsWorkState: true})
		chat.update(acpsdk.UpdateAgentThoughtText("Which branch is it?"))
		chat.stop()
		chat.setState(domain.ActivityIdle)
		chat.start()
		time.Sleep(10 * time.Second)
		chat.askQuestion("request-1")
		time.Sleep(10 * time.Second)
		chat.answerQuestion("request-1")
		for range 300 {
			chat.expect(time.Second, domain.ActivityActive, "while the agent has not said it is idle")
		}
		chat.expectText("while the agent has not said it is idle", "Which branch is it?")
		chat.report("idle")
		chat.expect(time.Second, domain.ActivityIdle, "once the agent said so")
	})
}

// A turn can end the work between the moment its last reasoning arrives and the
// moment that is added. Only the store has the text from before the restart, so
// completing the reasoning must leave the text to the store.
func TestLastReasoningAsATurnStartsKeepsTheStoredText(t *testing.T) {
	c := &conversation{
		messages: map[string]string{}, thoughts: map[string]string{}, proc: &process{},
		events: make(chan ports.ChatEvent, 4),
	}
	c.AdoptTurnlessWork(ports.ChatTurnlessWork{Reasoning: []string{"thought-1"}})
	c.mu.Lock()
	cycle := c.detachProviderCycleLocked()
	c.mu.Unlock()
	c.settleEndedCycle(cycle)
	_, late := c.appendItemText(cycle, itemThought, "thought-1", "", " two")
	c.emitSettledCycle(late)
	for range 2 {
		if event := <-c.events; event.ProviderItemID != "thought-1" || event.ActivityStatus != domain.ActivityStatusCompleted || event.Text != "" {
			t.Fatalf("event = %+v, want the reasoning completed without a text of its own", event)
		}
	}
}

// startNewAgent starts the service with a new agent process, which sends what it
// saved of the chat again as the service loads the session.
func (c *turnlessChat) startNewAgent(saved ...acpsdk.SessionUpdate) {
	c.t.Helper()
	c.connect = func(context.Context, persistenthost.Config) (*persistenthost.Transport, error) {
		daemon, agent := net.Pipe()
		go func() {
			for lines := bufio.NewScanner(agent); lines.Scan(); {
				var call struct {
					ID     json.RawMessage `json:"id"`
					Method string          `json:"method"`
				}
				if json.Unmarshal(lines.Bytes(), &call) != nil || call.ID == nil {
					continue
				}
				result := []byte("{}")
				switch call.Method {
				case acpsdk.AgentMethodInitialize:
					result, _ = json.Marshal(acpsdk.InitializeResponse{
						ProtocolVersion: acpsdk.ProtocolVersionNumber, AgentCapabilities: acpsdk.AgentCapabilities{LoadSession: true},
					})
				case acpsdk.AgentMethodSessionLoad:
					for _, update := range saved {
						params, _ := json.Marshal(acpsdk.SessionNotification{SessionId: "provider-session", Update: update})
						_, _ = fmt.Fprintf(agent, `{"jsonrpc":"2.0","method":"session/update","params":%s}`+"\n", params)
					}
				}
				_, _ = fmt.Fprintf(agent, `{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", call.ID, result)
			}
		}()
		return &persistenthost.Transport{Stdin: daemon, Stdout: daemon, StartedAt: time.Now()}, nil
	}
	c.start()
	synctest.Wait()
}

// A new agent process sends its saved text again in pieces, under the ids it had.
// What it sent is then the stored text, never an addition to it.
func TestNewAgentSendingItsTextAgainDoesNotRepeatIt(t *testing.T) {
	for name, tc := range map[string]struct {
		saved         []acpsdk.SessionUpdate
		message, idea string
	}{
		"whole": {
			saved: []acpsdk.SessionUpdate{
				namedText("message-1", "The build"), namedText("message-1", " passed."),
				namedThought("thought-1", "Tests are"), namedThought("thought-1", " next."),
			},
			message: "The build passed.", idea: "Tests are next.",
		},
		"a part": {
			saved: []acpsdk.SessionUpdate{
				namedText("message-1", "The"), namedText("message-1", " build"),
				namedThought("thought-1", "Tests"), namedThought("thought-1", " are"),
			},
			message: "The build", idea: "Tests are",
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachAgent(t, func(_ *testing.T, chat *turnlessChat) {
				chat.update(namedText("message-1", "The build passed."))
				chat.update(namedThought("thought-1", "Tests are next."))
				for _, when := range []string{"after the first new agent", "after a later one"} {
					chat.stop()
					chat.startNewAgent(tc.saved...)
					chat.expectText(when, tc.message, tc.idea+" (recovered)")
				}
			})
		})
	}
}

func TestNewAgentWithoutTheOldTextFinishesIt(t *testing.T) {
	eachAgent(t, func(_ *testing.T, chat *turnlessChat) {
		chat.update(namedText("message-1", "The build passed."))
		chat.update(namedThought("thought-1", "Tests are next."))
		chat.stop()
		chat.startNewAgent(namedText("message-0", "Hello."))
		chat.expectText("after the new agent started", "The build passed.", "Tests are next. (failed)")
	})
}

// eachRestart runs a test without a service restart and with one.
func eachRestart(t *testing.T, test func(t *testing.T, chat *turnlessChat, maybeRestart func())) {
	t.Helper()
	for _, restarts := range []bool{false, true} {
		t.Run(fmt.Sprintf("restart %v", restarts), func(t *testing.T) {
			t.Parallel()
			testTurnlessChat(t, func(t *testing.T) {
				chat := newTurnlessChat(t, Config{})
				test(t, chat, func() {
					if restarts {
						chat.restart()
					}
				})
			})
		})
	}
}

// Answering a request outside any turn makes the chat read as working. An agent
// that then has nothing to do sends nothing that would end that.
func TestAnsweredRequestEndsOnceTheAgentStaysQuiet(t *testing.T) {
	for name, answer := range map[string]func(chat *turnlessChat){
		"question": func(chat *turnlessChat) {
			chat.askQuestion("request-1")
			chat.answerQuestion("request-1")
		},
		"question just before earlier output goes quiet": func(chat *turnlessChat) {
			chat.update(acpsdk.UpdateAgentMessageText("One question."))
			chat.askQuestion("request-1")
			time.Sleep(providerCycleQuietWait - time.Second)
			chat.answerQuestion("request-1")
		},
		"refused command": func(chat *turnlessChat) {
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "no")
		},
		"refused command the agent had announced": func(chat *turnlessChat) {
			chat.update(announcedCommand("call-1"))
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "no")
		},
		"withdrawn request": func(chat *turnlessChat) {
			chat.askToRun("request-1", "call-1")
			chat.asked = nil
			chat.send(map[string]any{"method": "$/cancel_request", "params": map[string]any{"requestId": "request-1"}})
		},
		"request that timed out": func(chat *turnlessChat) {
			chat.askToRun("request-1", "call-1")
			time.Sleep(approvalWait)
			synctest.Wait()
			chat.asked = nil
		},
		"allowed command named only in the request that already ended": func(chat *turnlessChat) {
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "yes")
			chat.expect(5*time.Minute, domain.ActivityActive, "with the command running")
			chat.update(finishedCommand("call-1"))
		},
		"allowed command that already ended": func(chat *turnlessChat) {
			chat.update(announcedCommand("call-1"))
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "yes")
			chat.update(finishedCommand("call-1"))
		},
		"allowed command announced in an earlier turn that already ended": func(chat *turnlessChat) {
			chat.turn(announcedCommand("call-1"))
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "yes")
			time.Sleep(time.Second)
			chat.update(finishedCommand("call-1"))
		},
		"allowed command an earlier turn left running, never reported again": func(chat *turnlessChat) {
			chat.turn(runningCommand("call-1"))
			chat.update(commandProgress("call-1"))
			time.Sleep(time.Second)
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "yes")
			time.Sleep(time.Second)
			chat.update(acpsdk.UpdateAgentMessageText("All checks passed."))
		},
		"refused command announced in an earlier turn": func(chat *turnlessChat) {
			chat.turn(announcedCommand("call-1"))
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "no")
		},
		"allowed command the agent never reports before it goes on": func(chat *turnlessChat) {
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "yes")
			time.Sleep(time.Second)
			chat.update(acpsdk.UpdateAgentMessageText("All checks passed."))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			eachRestart(t, func(_ *testing.T, chat *turnlessChat, maybeRestart func()) {
				answer(chat)
				maybeRestart()
				chat.expect(20*time.Second, domain.ActivityActive, "20 s after the answer")
				chat.expect(15*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
				// The host sends the answer again to every service that connects.
				maybeRestart()
				chat.expect(0, domain.ActivityIdle, "after a later restart")
			})
		})
	}
}

func TestAllowedCommandKeepsTheChatWorking(t *testing.T) {
	for name, ask := range map[string]func(chat *turnlessChat){
		"announced before the request": func(chat *turnlessChat) {
			chat.update(announcedCommand("call-1"))
			chat.askToRun("request-1", "call-1")
		},
		"named only in the request": func(chat *turnlessChat) {
			chat.askToRun("request-1", "call-1")
		},
		"answered just before earlier output goes quiet": func(chat *turnlessChat) {
			chat.update(acpsdk.UpdateAgentMessageText("May I run the checks?"))
			chat.askToRun("request-1", "call-1")
			time.Sleep(providerCycleQuietWait - time.Second)
		},
		"announced in a turn that ended": func(chat *turnlessChat) {
			chat.turn(announcedCommand("call-1"))
			chat.askToRun("request-1", "call-1")
		},
	} {
		for _, when := range []string{"never", "before the answer", "after the answer"} {
			t.Run(name+", restart "+when, func(t *testing.T) {
				t.Parallel()
				testTurnlessChat(t, func(t *testing.T) {
					chat := newTurnlessChat(t, Config{})
					ask(chat)
					if when == "before the answer" {
						chat.restart()
					}
					chat.decide("request-1", "yes")
					if when == "after the answer" {
						chat.restart()
					}
					chat.expect(5*time.Minute, domain.ActivityActive, "with the command running")
					chat.update(finishedCommand("call-1"))
					chat.expect(5*time.Second, domain.ActivityActive, "just after the command")
					chat.expect(providerCycleQuietWait, domain.ActivityIdle, "once the agent stayed quiet")
				})
			})
		}
	}
	t.Run("announced in a turn that ended, then started", func(t *testing.T) {
		eachRestart(t, func(_ *testing.T, chat *turnlessChat, maybeRestart func()) {
			chat.turn(announcedCommand("call-1"))
			chat.askToRun("request-1", "call-1")
			chat.decide("request-1", "yes")
			time.Sleep(time.Second)
			chat.update(commandProgress("call-1"))
			maybeRestart()
			chat.expect(5*time.Minute, domain.ActivityActive, "with the command running")
			chat.update(finishedCommand("call-1"))
			chat.expect(providerCycleQuietWait+time.Second, domain.ActivityIdle, "once the agent stayed quiet")
		})
	})
	t.Run("another command than the one refused", func(t *testing.T) {
		eachRestart(t, func(_ *testing.T, chat *turnlessChat, maybeRestart func()) {
			chat.update(runningCommand("call-1"))
			chat.askToRun("request-1", "call-2")
			maybeRestart()
			chat.decide("request-1", "no")
			chat.expect(5*time.Minute, domain.ActivityActive, "with the first command running")
			chat.update(finishedCommand("call-1"))
			chat.expect(providerCycleQuietWait+time.Second, domain.ActivityIdle, "once the agent stayed quiet")
		})
	})
}

func TestAnswerKeepsTheChatWaitingForAnotherRequest(t *testing.T) {
	eachRestart(t, func(_ *testing.T, chat *turnlessChat, maybeRestart func()) {
		chat.askQuestion("request-1")
		chat.askQuestion("request-2")
		chat.answerQuestion("request-1")
		maybeRestart()
		chat.expect(5*time.Minute, domain.ActivityWaitingInput, "with one request open")
		chat.answerQuestion("request-2")
		chat.expect(20*time.Second, domain.ActivityActive, "20 s after the last answer")
		chat.expect(15*time.Second, domain.ActivityIdle, "once the agent stayed quiet")
	})
}

func TestAnswerDoesNotEndATurnThatStartedAfterIt(t *testing.T) {
	testTurnlessChat(t, func(t *testing.T) {
		chat := newTurnlessChat(t, Config{})
		chat.askQuestion("request-1")
		chat.answerQuestion("request-1")
		if _, err := chat.svc.Send(t.Context(), chat.session, ports.ChatUserMessage{
			Text: "Go on.", ClientMessageID: "message-1", Origin: domain.MessageOriginHuman,
		}); err != nil {
			t.Fatal(err)
		}
		chat.expect(5*time.Minute, domain.ActivityActive, "with the turn running")
	})
}

// The agent can report the command it was allowed at the moment the service
// starts the quiet wait: the update has entered the cycle, its tool is not stored.
func TestQuietWaitLetsACommandThatIsJustStartingRun(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &conversation{tools: map[string]*toolState{}, events: make(chan ports.ChatEvent, 4)}
		update := runningCommand("call-1")
		c.mu.Lock()
		cycle, _ := c.enterProviderCycleLocked(update)
		c.mu.Unlock()
		c.AdoptTurnlessWork(ports.ChatTurnlessWork{})
		c.mu.Lock()
		c.tools["call-1"] = newToolState(update.ToolCall)
		c.mu.Unlock()
		c.armProviderCycle(cycle, update)
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.cycle != cycle || len(c.events) != 0 {
			t.Fatal("the quiet wait ended work whose command still runs")
		}
	})
}
