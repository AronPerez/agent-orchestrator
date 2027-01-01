package codexappserver

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

func TestCodexReconnectStatesPlanModeOnTheNextTurn(t *testing.T) {
	d, srv := newTestDriver(t)
	srv.replyError("initialize", -32600, "Already initialized")
	proc, err := d.spawn(context.Background(), "codex", "/tmp/ws", nil)
	if err != nil {
		t.Fatal(err)
	}
	d.persistent = true
	d.connectHost = func(_ context.Context, _ persistenthost.Config) (*persistenthost.Transport, error) {
		return &persistenthost.Transport{Stdin: proc.stdin, Stdout: proc.stdout, Reconnected: true, NextRequestID: 41}, nil
	}
	resumed, err := d.Resume(context.Background(), ports.ChatResumeConfig{
		SessionID: "plan-reconnect", ProviderConversationID: "thread-1", DataDir: t.TempDir(), WorkspacePath: t.TempDir(), Model: "gpt-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if _, err := resumed.SendTurn(context.Background(), ports.ChatUserMessage{Text: "Implement the plan", Settings: ports.ChatTurnSettings{Model: "gpt-test", Plan: false}}); err != nil {
		t.Fatal(err)
	}
	request := srv.awaitFrame(func(f frame) bool { return f.Method == "turn/start" })
	var params struct {
		CollaborationMode *struct {
			Mode string `json:"mode"`
		} `json:"collaborationMode"`
	}
	if err := json.Unmarshal(request.Params, &params); err != nil {
		t.Fatal(err)
	}
	if params.CollaborationMode == nil || params.CollaborationMode.Mode != "default" {
		t.Fatalf("Plan=false after reconnect did not clear sticky plan mode: collaborationMode=%s", request.Params)
	}
}

func TestCodexReconnectLeavesAFastTierTheThreadMayStillBeOn(t *testing.T) {
	for _, tt := range []struct {
		name, config string
		wantNull     bool
	}{
		{"no configured tier", `{"config":{}}`, true},
		{"the user's configured tier", `{"config":{"service_tier":"fast"}}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, srv := newTestDriver(t)
			srv.replyError("initialize", -32600, "Already initialized")
			srv.respondTo("config/read", tt.config)
			proc, err := d.spawn(context.Background(), "codex", "/tmp/ws", nil)
			if err != nil {
				t.Fatal(err)
			}
			d.persistent = true
			d.connectHost = func(_ context.Context, _ persistenthost.Config) (*persistenthost.Transport, error) {
				return &persistenthost.Transport{Stdin: proc.stdin, Stdout: proc.stdout, Reconnected: true, NextRequestID: 41}, nil
			}
			resumed, err := d.Resume(context.Background(), ports.ChatResumeConfig{
				SessionID: "fast-reconnect", ProviderConversationID: "thread-1", DataDir: t.TempDir(), WorkspacePath: t.TempDir(), Model: "gpt-test",
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resumed.Close() }()
			if _, err := resumed.SendTurn(context.Background(), ports.ChatUserMessage{Text: "not fast", Settings: ports.ChatTurnSettings{Model: "gpt-test"}}); err != nil {
				t.Fatal(err)
			}
			request := srv.awaitFrame(func(f frame) bool { return f.Method == "turn/start" })
			var params map[string]json.RawMessage
			if err := json.Unmarshal(request.Params, &params); err != nil {
				t.Fatal(err)
			}
			tier, sent := params["serviceTier"]
			if tt.wantNull && (!sent || string(tier) != "null") {
				t.Fatalf("Fast off after reconnect sent serviceTier=%s (sent %v), want an explicit null", tier, sent)
			}
			if !tt.wantNull && sent {
				t.Fatalf("serviceTier = %s, want it left to the user's config", tier)
			}
		})
	}
}

func TestCodexReconnectStatesTheEffortTheMenuShows(t *testing.T) {
	for _, tt := range []struct{ name, saved, config, want string }{
		{"no configured effort", "gpt-test", `{"config":{}}`, "medium"},
		{"the user's configured effort", "gpt-test", `{"config":{"model_reasoning_effort":"low"}}`, "low"},
		{"no saved model", "", `{"config":{}}`, "medium"},
		{"no saved model, a configured one", "", `{"config":{"model":"gpt-test","model_reasoning_effort":"high"}}`, "high"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, srv := newTestDriver(t)
			srv.replyError("initialize", -32600, "Already initialized")
			srv.respondTo("config/read", tt.config)
			srv.respondTo("model/list", `{"data":[{"id":"gpt-test","isDefault":true,"defaultReasoningEffort":"medium","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"},{"reasoningEffort":"high"}]}]}`)
			proc, err := d.spawn(context.Background(), "codex", "/tmp/ws", nil)
			if err != nil {
				t.Fatal(err)
			}
			d.persistent = true
			d.connectHost = func(_ context.Context, _ persistenthost.Config) (*persistenthost.Transport, error) {
				return &persistenthost.Transport{Stdin: proc.stdin, Stdout: proc.stdout, Reconnected: true, NextRequestID: 41}, nil
			}
			resumed, err := d.Resume(context.Background(), ports.ChatResumeConfig{
				SessionID: "effort-reconnect", ProviderConversationID: "thread-1", DataDir: t.TempDir(), WorkspacePath: t.TempDir(), Model: tt.saved,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resumed.Close() }()
			if _, err := resumed.SendTurn(context.Background(), ports.ChatUserMessage{Text: "after clearing", Settings: ports.ChatTurnSettings{Model: tt.saved}}); err != nil {
				t.Fatal(err)
			}
			request := srv.awaitFrame(func(f frame) bool { return f.Method == "turn/start" })
			if got := turnEffort(t, request.Params); got != tt.want {
				t.Errorf("turn/start runs at effort %q, want %q: %s", got, tt.want, request.Params)
			}
			models, err := resumed.(ports.ChatModelLister).ListModels(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if models[0].DefaultEffort != tt.want {
				t.Errorf("menu shows %q, want %q", models[0].DefaultEffort, tt.want)
			}
		})
	}
}

func TestCodexReconnectRetriesAFailedConfigReadAFewTimes(t *testing.T) {
	for _, tt := range []struct {
		name         string
		failingTurns int
		want         string
		reads        int // one of them is the service tier's
	}{
		{name: "one failed read", failingTurns: 1, want: "low", reads: 3},
		{name: "a config that never reads", failingTurns: 9, want: "medium", reads: 4},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d, srv := newTestDriver(t)
			srv.replyError("initialize", -32600, "Already initialized")
			srv.replyError("config/read", -32000, "busy")
			srv.respondTo("config/read", `{"config":{"model_reasoning_effort":"low"}}`)
			srv.respondTo("model/list", `{"data":[{"id":"gpt-test","isDefault":true,"defaultReasoningEffort":"medium","supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"medium"}]}]}`)
			proc, err := d.spawn(context.Background(), "codex", "/tmp/ws", nil)
			if err != nil {
				t.Fatal(err)
			}
			d.persistent = true
			d.connectHost = func(_ context.Context, _ persistenthost.Config) (*persistenthost.Transport, error) {
				return &persistenthost.Transport{Stdin: proc.stdin, Stdout: proc.stdout, Reconnected: true, NextRequestID: 41}, nil
			}
			resumed, err := d.Resume(context.Background(), ports.ChatResumeConfig{
				SessionID: "effort-retry", ProviderConversationID: "thread-1", DataDir: t.TempDir(), WorkspacePath: t.TempDir(), Model: "gpt-test",
			})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resumed.Close() }()
			var last frame
			for i := range 5 {
				if i == tt.failingTurns {
					srv.mu.Lock()
					delete(srv.failures, "config/read")
					srv.mu.Unlock()
				}
				text := "turn " + strconv.Itoa(i)
				if _, err := resumed.SendTurn(context.Background(), ports.ChatUserMessage{Text: text, Settings: ports.ChatTurnSettings{Model: "gpt-test"}}); err != nil {
					t.Fatal(err)
				}
				last = srv.awaitFrame(func(f frame) bool { return f.Method == "turn/start" && strings.Contains(string(f.Params), text) })
			}
			if got := turnEffort(t, last.Params); got != tt.want {
				t.Errorf("turn/start runs at effort %q, want %q: %s", got, tt.want, last.Params)
			}
			srv.mu.Lock()
			reads := 0
			for _, f := range srv.seen {
				if f.Method == "config/read" {
					reads++
				}
			}
			srv.mu.Unlock()
			if reads != tt.reads {
				t.Errorf("config/read asked %d times in 5 turns, want %d", reads, tt.reads)
			}
		})
	}
}

func TestCodexColdResumeStatesPlanModeOnTheNextTurn(t *testing.T) {
	d, srv := newTestDriver(t)
	srv.respondTo("thread/resume", `{"thread":{"id":"thread-1"},"model":"gpt-test","reasoningEffort":"low"}`)
	resumed, err := d.Resume(context.Background(), ports.ChatResumeConfig{
		SessionID: "cold-plan", ProviderConversationID: "thread-1", WorkspacePath: t.TempDir(), DataDir: t.TempDir(), Model: "gpt-test",
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resumed.Close() }()
	if _, err := resumed.SendTurn(context.Background(), ports.ChatUserMessage{Text: "Implement the plan", Settings: ports.ChatTurnSettings{Model: "gpt-test", Plan: false}}); err != nil {
		t.Fatal(err)
	}
	request := srv.awaitFrame(func(f frame) bool { return f.Method == "turn/start" })
	var params struct {
		CollaborationMode *struct {
			Mode string `json:"mode"`
		} `json:"collaborationMode"`
	}
	if err := json.Unmarshal(request.Params, &params); err != nil {
		t.Fatal(err)
	}
	if params.CollaborationMode == nil || params.CollaborationMode.Mode != "default" {
		t.Fatalf("Plan=false after a cold resume did not clear a persisted plan mode: %s", request.Params)
	}
}
