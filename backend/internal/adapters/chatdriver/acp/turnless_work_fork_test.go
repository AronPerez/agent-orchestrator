package acp

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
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

func newTurnlessChatOn(t *testing.T, config Config, connect func(context.Context, persistenthost.Config) (*persistenthost.Transport, error)) *turnlessChat {
	t.Helper()
	st := sqlitetest.MustOpen(t)
	config.Harness = domain.HarnessQwen
	config.Capabilities = turnlessCaps()
	if config.Launch == nil {
		config.Launch = func(context.Context, LaunchConfig) (Launch, error) { return Launch{Command: "fake"}, nil }
	}
	session, err := st.CreateSession(t.Context(), domain.SessionRecord{
		Kind: domain.KindWorker, Harness: config.Harness, Mode: domain.SessionModeChat,
		Metadata:  domain.SessionMetadata{ProviderConversationID: "provider-session"},
		Activity:  domain.Activity{State: domain.ActivityIdle, LastActivityAt: time.Now().UTC()},
		CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := &turnlessChat{t: t, st: st, session: session.ID, folder: t.TempDir(), config: config, agentStarted: time.Now(), connect: connect}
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
	initialize, _ := json.Marshal(acpsdk.InitializeResponse{ProtocolVersion: acpsdk.ProtocolVersionNumber})
	setup, _ := json.Marshal(acpsdk.NewSessionResponse{SessionId: "provider-session"})
	daemon, host := net.Pipe()
	c.host = host
	go func() { _, _ = io.Copy(io.Discard, host) }()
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
	c.svc = chatsvc.New(chatsvc.Options{
		Store: c.st, Sessions: c.st, Drivers: turnlessDrivers{driver}, Log: slog.New(slog.DiscardHandler),
		NewID: uuid.NewString, Activity: lifecycle.New(c.st, nil),
		Reader: chatsvc.SnapshotReaderFunc(func(ctx context.Context, id string) (chatsvc.ConversationRows, error) {
			snapshot, err := c.st.LoadConversationSnapshot(ctx, id)
			return chatsvc.ConversationRows{
				Conversation: snapshot.Conversation, ActiveBranch: snapshot.ActiveBranch,
				Turns: snapshot.Turns, Messages: snapshot.Messages, Activities: snapshot.Activities,
			}, err
		}),
	})
	if _, err := c.svc.Start(c.t.Context(), chatsvc.StartConfig{
		SessionID: c.session, Harness: c.config.Harness, WorkspacePath: c.folder, DataDir: c.folder,
		ProviderConversationID: "provider-session",
	}); err != nil {
		c.t.Fatalf("Start: %v", err)
	}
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

func (c *turnlessChat) update(update acpsdk.SessionUpdate) {
	c.t.Helper()
	c.send(map[string]any{"method": "session/update", "params": acpsdk.SessionNotification{SessionId: "provider-session", Update: update}})
}

// expect waits, then reads the chat's stored activity.
func (c *turnlessChat) expect(after time.Duration, want domain.ActivityState, when string) {
	c.t.Helper()
	time.Sleep(after)
	synctest.Wait()
	rec, found, err := c.st.GetSession(context.Background(), c.session)
	if err != nil || !found {
		c.t.Fatalf("read session: found=%v err=%v", found, err)
	}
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
			rec, _, err := chat.st.GetSession(t.Context(), chat.session)
			if err != nil {
				t.Fatal(err)
			}
			rec.Activity = domain.Activity{State: domain.ActivityWaitingInput, LastActivityAt: time.Now().UTC()}
			if err := chat.st.UpdateSession(t.Context(), rec); err != nil {
				t.Fatal(err)
			}
			chat.start()
			chat.expect(5*time.Minute, domain.ActivityWaitingInput, "while the user has not answered")
		})
	})
	// Claude Code says itself when it stops, so quiet proves nothing.
	t.Run("agent that reports its own state", func(t *testing.T) {
		testTurnlessChat(t, func(t *testing.T) {
			chat := newTurnlessChat(t, Config{ReportsWorkState: true})
			report := func(state string) {
				chat.send(map[string]any{"method": claudeSDKMessageMethod, "params": map[string]any{
					"sessionId": "provider-session",
					"message":   map[string]any{"type": "system", "subtype": "session_state_changed", "state": state},
				}})
			}
			report("running")
			chat.restart()
			chat.expect(5*time.Minute, domain.ActivityActive, "while the agent has not stopped")
			report("idle")
			chat.expect(0, domain.ActivityIdle, "once the agent said it stopped")
		})
	})
}
