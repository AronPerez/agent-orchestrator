package acp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	acpsdk "github.com/coder/acp-go-sdk"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// The scripted agent refuses every call that names refusedModel, and asks for a
// sign-in on every call that names signInModel.
const (
	refusedModel = "model-refused"
	signInModel  = "model-signed-out"
)

// TestScriptedAgent is an agent process that writes the lines a test appends to
// its outbox, and records the lines it is sent in its inbox. It leaves the end of
// a turn to the test.
func TestScriptedAgent(t *testing.T) {
	folder := os.Getenv("AO_TEST_SCRIPTED_AGENT")
	if folder == "" {
		return
	}
	go func() {
		written := 0
		for ; ; time.Sleep(5 * time.Millisecond) {
			outbox, _ := os.ReadFile(filepath.Join(folder, "outbox"))
			end := bytes.LastIndexByte(outbox, '\n') + 1
			if end > written {
				_, _ = os.Stdout.Write(outbox[written:end])
				written = end
			}
		}
	}()
	if os.WriteFile(filepath.Join(folder, "pid"), []byte(strconv.Itoa(os.Getpid())), 0o600) != nil {
		os.Exit(1)
	}
	inbox, err := os.OpenFile(filepath.Join(folder, "inbox"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		os.Exit(1)
	}
	lines := bufio.NewScanner(os.Stdin)
	for lines.Scan() {
		_, _ = fmt.Fprintln(inbox, lines.Text())
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(lines.Bytes(), &request) != nil || request.Method == "" || len(request.ID) == 0 ||
			request.Method == acpsdk.AgentMethodSessionPrompt {
			continue
		}
		if strings.Contains(lines.Text(), refusedModel) {
			_, _ = fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32602,"message":"no such model"}}`+"\n", request.ID)
			continue
		}
		if strings.Contains(lines.Text(), signInModel) {
			_, _ = fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32000,"message":"Authentication required"}}`+"\n", request.ID)
			continue
		}
		result := `{}`
		switch request.Method {
		case acpsdk.AgentMethodInitialize:
			result = `{"protocolVersion":1,"agentCapabilities":{"sessionCapabilities":{"resume":{}}},"authMethods":[]}`
		case acpsdk.AgentMethodSessionNew:
			if _, err := os.Stat(filepath.Join(folder, "hold-new")); err == nil {
				continue
			}
			result = `{"sessionId":"provider-session"}`
		case "session/resume":
			if _, err := os.Stat(filepath.Join(folder, "hold-resume")); err == nil {
				continue
			}
		}
		_, _ = fmt.Fprintf(os.Stdout, `{"jsonrpc":"2.0","id":%s,"result":%s}`+"\n", request.ID, result)
	}
	os.Exit(0)
}

const holdReader = "Checking."

// hostedChat is a turn-less chat on a real host process with a scripted agent.
// Its service stops reading at holdReader until the test releases it.
type hostedChat struct {
	*turnlessChat
	agent   string
	held    chan struct{}
	release chan struct{}
}

func newHostedChat(t *testing.T) *hostedChat {
	t.Helper()
	h := &hostedChat{agent: t.TempDir(), held: make(chan struct{}, 1), release: make(chan struct{})}
	h.turnlessChat = newTurnlessChatOn(t, Config{
		Launch: func(context.Context, LaunchConfig) (Launch, error) {
			return Launch{
				Command: os.Args[0], Args: []string{"-test.run=^TestScriptedAgent$"},
				Env: map[string]string{"AO_TEST_SCRIPTED_AGENT": h.agent},
			}, nil
		},
		AgentNotice: func(text string, _ map[string]any) bool {
			if text == holdReader {
				h.held <- struct{}{}
				<-h.release
			}
			return false
		},
	}, persistenthost.ConnectOrStart)
	t.Cleanup(func() { _ = persistenthost.Shutdown(context.Background(), h.folder, string(h.session)) })
	return h
}

func (h *hostedChat) write(frame map[string]any) {
	h.t.Helper()
	frame["jsonrpc"] = "2.0"
	line, err := json.Marshal(frame)
	if err != nil {
		h.t.Fatal(err)
	}
	outbox, err := os.OpenFile(filepath.Join(h.agent, "outbox"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		h.t.Fatal(err)
	}
	defer func() { _ = outbox.Close() }()
	if _, err := outbox.Write(append(line, '\n')); err != nil {
		h.t.Fatal(err)
	}
}

func (h *hostedChat) writeUpdate(update acpsdk.SessionUpdate) {
	h.t.Helper()
	h.write(map[string]any{"method": "session/update", "params": acpsdk.SessionNotification{SessionId: "provider-session", Update: update}})
}

// restartWithUnread restarts the service at the moment the host has written
// unread to it and it has not read that yet.
func (h *hostedChat) restartWithUnread(unread func()) {
	h.t.Helper()
	h.writeUpdate(acpsdk.UpdateAgentMessageText(holdReader))
	select {
	case <-h.held:
	case <-time.After(10 * time.Second):
		h.t.Fatal("the service did not read the agent's output")
	}
	unread()
	time.Sleep(200 * time.Millisecond) // the agent's write reaches the socket
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		h.svc.StopAll(context.Background())
	}()
	time.Sleep(20 * time.Millisecond) // the stop is under way
	close(h.release)
	<-stopped
	h.start()
}

func (h *hostedChat) snapshot() ([]domain.ConversationMessage, []domain.ConversationActivity) {
	h.t.Helper()
	conversation, err := h.st.ConversationForSession(context.Background(), h.session)
	if err != nil {
		h.t.Fatal(err)
	}
	snapshot, err := h.st.LoadConversationSnapshot(context.Background(), conversation.ID)
	if err != nil {
		h.t.Fatal(err)
	}
	return snapshot.Messages, snapshot.Activities
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !ok(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal(what)
		}
	}
}

// The host wrote the end of a command to the service, which was told to stop
// before it read it. The host does not send it again, so the service has to
// read what is already on its way before it lets go.
func TestStopKeepsAnUpdateTheHostAlreadySent(t *testing.T) {
	chat := newHostedChat(t)
	chat.writeUpdate(runningCommand("call-1"))
	chat.restartWithUnread(func() { chat.writeUpdate(finishedCommand("call-1")) })

	var last string
	eventually(t, "the command's end was lost in the restart", func() bool {
		_, items := chat.snapshot()
		for _, item := range items {
			if strings.HasSuffix(item.ProviderItemID, "call-1") {
				last = string(item.Status)
			}
		}
		return last == string(domain.ActivityStatusCompleted)
	})
}

// An approval that arrives while the service stops cannot be answered any more.
// The agent must not read that as a no: the next service asks.
func TestStopLeavesAnUnreadApprovalToTheNextStart(t *testing.T) {
	chat := newHostedChat(t)
	chat.restartWithUnread(func() {
		chat.write(map[string]any{"id": "permission-1", "method": "session/request_permission", "params": map[string]any{
			"sessionId": "provider-session",
			"toolCall":  map[string]any{"toolCallId": "call-1", "title": "Run checks", "kind": "execute"},
			"options": []map[string]any{
				{"optionId": "allow", "name": "Allow", "kind": "allow_once"},
				{"optionId": "reject", "name": "Reject", "kind": "reject_once"},
			},
		}})
	})

	var request string
	eventually(t, "the approval was not asked again after the restart", func() bool {
		_, items := chat.snapshot()
		for _, item := range items {
			if item.Kind == domain.ActivityKindApproval && item.Status == domain.ActivityStatusPending {
				request = item.RequestID
			}
		}
		return request != ""
	})
	_, items := chat.snapshot()
	asked := 0
	for _, item := range items {
		if item.Kind == domain.ActivityKindApproval {
			asked++
		}
	}
	if asked != 1 {
		t.Fatalf("approvals in the chat = %d, want 1", asked)
	}
	if err := chat.svc.Resolve(t.Context(), chat.session, request, ports.ChatDecision{ID: "allow"}); err != nil {
		t.Fatal(err)
	}
	answers := func() []string {
		inbox, _ := os.ReadFile(filepath.Join(chat.agent, "inbox"))
		var found []string
		for line := range strings.Lines(string(inbox)) {
			if strings.Contains(line, `"outcome"`) {
				found = append(found, line)
			}
		}
		return found
	}
	eventually(t, "the agent got no answer", func() bool { return len(answers()) > 0 })
	if got := answers(); len(got) != 1 || !strings.Contains(got[0], `"allow"`) {
		t.Fatalf("answers the agent got = %q, want only the user's", got)
	}
}

// halfClosingConn is a connection that can close only its sending side.
type halfClosingConn struct {
	net.Conn
	halfClosed func()
	closed     atomic.Bool
}

func (c *halfClosingConn) CloseWrite() error {
	if c.closed.CompareAndSwap(false, true) {
		go c.halfClosed()
	}
	return nil
}

func (c *halfClosingConn) Write(p []byte) (int, error) {
	if c.closed.Load() {
		return 0, io.ErrClosedPipe
	}
	return c.Conn.Write(p)
}

// Output that starts new work while the service stops is work of its own,
// outside any turn, not more text for the last message.
func TestStopSavesLateOutputOutsideATurn(t *testing.T) {
	testTurnlessChat(t, func(t *testing.T) {
		chat := newTurnlessChat(t, Config{})
		chat.update(acpsdk.UpdateAgentMessageText("The checks passed."))
		chat.expect(providerCycleQuietWait+time.Second, domain.ActivityIdle, "once the agent stayed quiet")
		late := make(chan string, 2)
		chat.halfClosed = func(host net.Conn) {
			line, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": acpsdk.SessionNotification{
				SessionId: "provider-session", Update: acpsdk.UpdateAgentMessageText(<-late),
			}})
			_, _ = host.Write(append(line, '\n'))
			_ = host.Close()
		}
		chat.restart() // onto a connection that can half-close
		for _, text := range []string{"The build finished too.", "So did the upload."} {
			late <- text
			chat.restart()
		}
		late <- "Bye." // for the stop that ends the test

		messages, _ := (&hostedChat{turnlessChat: chat}).snapshot()
		var texts []string
		for _, message := range messages {
			if message.TurnID != "" {
				t.Errorf("message %q is in turn %q, want none", message.Text, message.TurnID)
			}
			texts = append(texts, message.Text)
		}
		if got := strings.Join(texts, "|"); got != "The checks passed.|The build finished too.|So did the upload." {
			t.Fatalf("messages = %q", got)
		}
		chat.expect(providerCycleQuietWait+time.Second, domain.ActivityIdle, "once the agent stayed quiet again")
	})
}

func TestStopWaitsBrieflyOrNotAtAll(t *testing.T) {
	for _, tc := range []struct {
		name       string
		halfClosed func(net.Conn)
		want       time.Duration
	}{
		{"a host that never lets go", func(net.Conn) {}, 500 * time.Millisecond},
		{"a connection that cannot close one side", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testTurnlessChat(t, func(t *testing.T) {
				chat := newTurnlessChat(t, Config{})
				chat.halfClosed = tc.halfClosed
				chat.restart()
				began := time.Now()
				chat.svc.StopAll(t.Context())
				if took := time.Since(began); took != tc.want {
					t.Fatalf("the stop took %v, want %v", took, tc.want)
				}
			})
		})
	}
}

// The driver closes its connection as soon as the host has ended it, so the
// stop that follows finds it closed. That is no failure to report.
func TestStopOfAConnectionTheHostEndedIsNoError(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = listener.Close() }()
	conn, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	stop := persistentStop(newGatedReader(conn, true), conn)
	for range 2 {
		if err := stop(); err != nil {
			t.Fatalf("stop: %v", err)
		}
	}
}

// A busy agent can leave far more than one update unread. Text is saved in
// batches, so its backlog can pass the driver's buffer within the stop's limit;
// each command is a save of its own, so its backlog stays below that buffer.
func TestStopKeepsABacklogTheHostAlreadySent(t *testing.T) {
	t.Run("text", func(t *testing.T) {
		chat := newHostedChat(t)
		want := holdReader
		chat.restartWithUnread(func() {
			for i := range 2 * eventBuffer {
				text := fmt.Sprintf(" %d", i)
				want += text
				chat.writeUpdate(acpsdk.UpdateAgentMessageText(text))
			}
		})
		eventually(t, "text was lost in the restart", func() bool {
			got := ""
			messages, _ := chat.snapshot()
			for _, message := range messages {
				got += message.Text
			}
			return got == want
		})
	})
	t.Run("commands", func(t *testing.T) {
		const commands = 300
		chat := newHostedChat(t)
		chat.restartWithUnread(func() {
			for i := range commands {
				chat.writeUpdate(runningCommand(fmt.Sprintf("call-%d", i)))
			}
		})
		eventually(t, "commands were lost in the restart", func() bool {
			_, items := chat.snapshot()
			return len(items) == commands
		})
	})
}
