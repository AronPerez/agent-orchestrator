package persistenthost

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"time"
)

type providerInput struct{ bytes.Buffer }

func (*providerInput) Close() error { return nil }

// deafConn is a service that ends: it still has a line on the way to the host and
// takes nothing more from it.
type deafConn struct{ net.Conn }

func (deafConn) Write([]byte) (int, error) { return 0, errors.New("the service is gone") }

// The service ends while the host has a whole line of it in hand. A failed write lets
// the next service attach before that line is handled. The next one is told what the
// host has by then, so the agent may not get the line after that.
func TestHostDropsALineOfAServiceItReplaced(t *testing.T) {
	const (
		prompt  = `{"jsonrpc":"2.0","id":1,"method":"session/prompt","params":{"prompt":[{"type":"text","text":"Run the checks."}]}}`
		steer   = `{"jsonrpc":"2.0","id":2,"method":"session/prompt","params":{"_meta":{"` + ACPSteerPromptMetaKey + `":true},"prompt":[{"type":"text","text":"Also lint."}]}}`
		command = `{"jsonrpc":"2.0","id":3,"method":"` + ACPInteractionCommandMethod + `","params":{"requestId":"%s","kind":"approval","decision":{"id":"yes"}}}`
		cancel  = `{"jsonrpc":"2.0","method":"session/cancel","params":{"sessionId":"s"}}`
	)
	ask := `{"jsonrpc":"2.0","id":"ask-1","method":"session/request_permission","params":{"sessionId":"s"}}`
	answer := func(string) string {
		return `{"jsonrpc":"2.0","id":"ask-1","result":{"outcome":{"outcome":"selected","optionId":"yes"}}}`
	}
	line := func(text string) func(string) string { return func(string) string { return text } }

	for name, tc := range map[string]struct {
		raw     bool
		running bool // a prompt is running, and asks for permission
		held    func(requestID string) string
	}{
		"a message":              {held: line(prompt)},
		"a message, no protocol": {raw: true, held: line(prompt)},
		"a steer":                {running: true, held: line(steer)},
		"a stop":                 {running: true, held: line(cancel)},
		"an answer to a request": {running: true, held: answer},
		"a decision to keep": {running: true, held: func(requestID string) string {
			return string(bytes.ReplaceAll([]byte(command), []byte("%s"), []byte(requestID)))
		}},
	} {
		for _, replaced := range []bool{true, false} {
			t.Run(name+map[bool]string{true: ", replaced", false: ", not replaced"}[replaced], func(t *testing.T) {
				h := &host{ctx: t.Context(), token: "token", pendingRequests: map[string]*pendingRequest{}, shutdown: make(chan struct{})}
				h.cond = sync.NewCond(&h.mu)
				input := &providerInput{}
				h.stdin = input
				if !tc.raw {
					h.acp = newTestACPRelay(t)
				}
				requestID := ""
				if tc.running {
					relayClientFrame(t, h.acp, []byte(prompt+"\n"), 0)
					relayProviderFrame(t, h.acp, []byte(ask+"\n"), 0, false)
					for _, request := range h.acp.serverRequests {
						requestID = request.requestID
					}
				}

				old, oldEnd := net.Pipe()
				oldDone := make(chan struct{})
				go func() { defer close(oldDone); h.handle(old) }()
				attachTo(t, oldEnd)
				go func() { _, _ = io.Copy(io.Discard, oldEnd) }()
				h.mu.Lock()
				if h.client == nil {
					t.Fatal("the first service is not attached")
				}

				// The next service waits for the lock first, then the line does.
				next, nextEnd := net.Pipe()
				states := make(chan *ACPState, 1)
				if replaced {
					go h.handle(next)
					go func() { states <- attachTo(t, nextEnd) }()
					time.Sleep(50 * time.Millisecond)
				}
				if _, err := io.WriteString(oldEnd, tc.held(requestID)+"\n"); err != nil {
					t.Fatal(err)
				}
				time.Sleep(50 * time.Millisecond)
				h.client = deafConn{h.client}
				h.deliverProviderFrameLocked([]byte(`{"jsonrpc":"2.0","method":"session/update"}`+"\n"), true)
				if h.client != nil {
					t.Fatal("the failed write kept the first service attached")
				}
				h.mu.Unlock()

				select {
				case <-oldDone:
				case <-time.After(5 * time.Second):
					t.Fatal("the host still reads from the first service")
				}
				h.mu.Lock()
				got, kept := input.String(), 0
				if h.acp != nil {
					kept = len(h.acp.commands)
				}
				h.mu.Unlock()
				if !replaced {
					// Nobody was told anything yet, so the line still counts.
					if got == "" && kept == 0 {
						t.Fatal("the host lost a line that was on its way")
					}
					return
				}
				state := <-states
				if got != "" || kept != 0 {
					t.Fatalf("the agent got %q and the host kept %d decisions, after the next service attached", got, kept)
				}
				if state != nil && !state.FencesReplacedController {
					t.Fatal("the next service was not told that the first one is fenced")
				}
				if state != nil && state.ActivePrompt != tc.running {
					t.Fatalf("the next service was told a prompt runs: %v, want %v", state.ActivePrompt, tc.running)
				}
				if tc.running {
					h.mu.Lock()
					defer h.mu.Unlock()
					if len(h.acp.serverRequests) != 1 {
						t.Fatal("the permission is not open any more, and the next service was told it is")
					}
				}
				_ = nextEnd.Close()
			})
		}
	}
}

// attachTo attaches to the host at the other end of conn and reads on.
func attachTo(t *testing.T, conn net.Conn) *ACPState {
	t.Helper()
	if err := json.NewEncoder(conn).Encode(hello{Version: ProtocolVersion, Token: "token", Action: "attach"}); err != nil {
		t.Error(err)
		return nil
	}
	decoder := json.NewDecoder(conn)
	var response helloResponse
	if err := decoder.Decode(&response); err != nil || !response.OK {
		t.Errorf("attach: %v, %+v", err, response)
		return nil
	}
	go func() { _, _ = io.Copy(io.Discard, conn) }()
	return response.ACPState
}

// The next service gives an agent its standing instructions with the first prompt of
// a session, so the host has to say whether that prompt ever came.
func TestHostSaysWhetherASessionStillAwaitsItsFirstPrompt(t *testing.T) {
	relay := newTestACPRelay(t)
	next := 0
	call := func(method, params, result string) {
		t.Helper()
		next++
		frame, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": next, "method": method, "params": json.RawMessage(params)})
		if err != nil {
			t.Fatal(err)
		}
		sent := relayClientFrame(t, relay, append(frame, '\n'), 1)
		if result != "" {
			relayProviderFrame(t, relay, []byte(`{"jsonrpc":"2.0","id":`+frameID(t, sent)+`,`+result+"}\n"), 1, true)
		}
	}
	expect := func(when string, want bool) {
		t.Helper()
		if got := relay.snapshot().AwaitsFirstPrompt; got != want {
			t.Fatalf("%s: awaits its first prompt = %v, want %v", when, got, want)
		}
	}
	expect("no session", false)
	call("session/new", `{}`, `"error":{"code":-32603,"message":"no"}`)
	expect("a session that was refused", false)
	call("session/new", `{}`, `"result":{"sessionId":"one"}`)
	expect("a new session", true)
	call("session/load", `{"sessionId":"one"}`, `"result":{}`)
	expect("the same session loaded again", true)
	call("session/load", `{"sessionId":"child","_meta":{"`+ACPChildSessionMetaKey+`":true}}`, `"result":{}`)
	expect("a subagent's session loaded", true)
	call("session/prompt", `{"sessionId":"one","prompt":[]}`, "")
	expect("a prompt", false)
	call("session/load", `{"sessionId":"one"}`, `"result":{}`)
	expect("the prompted session loaded again", false)
	call("session/new", `{}`, `"result":{"sessionId":"two"}`)
	expect("another new session", true)
	call("session/resume", `{"sessionId":"old"}`, `"result":{}`)
	expect("an older session resumed", false)
	call("session/new", `{}`, `"result":{"sessionId":"three"}`)
	call("session/fork", `{"sessionId":"three"}`, `"result":{"sessionId":"four"}`)
	expect("a copy of a session", false)
}
