// Package acptest runs a chat driver built on package acp against a fake agent,
// to check what a saved effort the agent refuses does to the chat.
package acptest

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/persistenthost"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

const (
	fakeAgentEnv = "AO_TEST_ACP_EFFORT_AGENT"
	sessionID    = "effort-session"

	invalidParams  = -32602
	methodNotFound = -32601
	internalError  = -32603
)

// The fake agent's models. It offers the levels "low" and "high", and Agent.Levels.
// The ids carry a provider, which the OpenCode drivers require.
const (
	modelWithEffort    = "provider/model-a"
	modelWithoutEffort = "provider/model-b"
	modelEffortFails   = "provider/model-effort-fails"
	modelEffortUnknown = "provider/model-effort-unknown"
	modelCannotBeSet   = "provider/model-cannot-be-set"
	modelFailsAsEffort = "provider/model-fails-as-effort"
	modelNotListed     = "provider/model-not-listed"
)

// Agent is how the fake agent answers, as the real one was read to.
type Agent struct {
	// EffortID is the config option the agent publishes its levels under.
	EffortID string
	// NoEffortCode is its answer to an effort for a model without levels, 0 if
	// it takes one.
	NoEffortCode int
	// Levels are offered besides "low" and "high".
	Levels []string
	// UnknownLevelDetails, when set, makes an unknown level an internal error
	// with these details followed by the level, instead of invalid params.
	UnknownLevelDetails string
}

// Plugin is an installed, signed-in agent whose binary is this test binary.
type Plugin struct{}

// ResolveBinary returns the running test binary.
func (Plugin) ResolveBinary(context.Context) (string, error) { return os.Executable() }

// AuthStatus reports a signed-in agent.
func (Plugin) AuthStatus(context.Context) (ports.AgentAuthStatus, error) {
	return ports.AgentAuthStatusAuthorized, nil
}

// Main is a package's TestMain: the test binary is also the detached chat host
// and the agent it runs.
func Main(m *testing.M, agent Agent) {
	if len(os.Args) > 2 && os.Args[1] == "chat-host" {
		if err := persistenthost.RunCommand(context.Background(), os.Args[2:]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	if os.Getenv(fakeAgentEnv) != "" {
		serve(agent)
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// RequireRefusedEffortSkipped fails t unless messages go out, at start and after
// a resume, with a saved effort the agent refuses, while every other refused
// setting still stops the message.
func RequireRefusedEffortSkipped(t *testing.T, driver ports.ChatDriver, agent Agent) {
	t.Helper()
	t.Setenv(fakeAgentEnv, "1")

	for _, tc := range []struct {
		name, model, effort string
		inUse               string // the level the agent runs on, "" without the setting
	}{
		{"offered level", modelWithEffort, "high", "high"},
		{"level the model lacks", modelWithEffort, "max", "low"},
		{"model without levels", modelWithoutEffort, "high", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireStartAndResume(t, driver, agent, tc.model, tc.effort, tc.inUse)
		})
	}

	t.Run("refused model at start", func(t *testing.T) {
		ctx, dataDir := newSession(t)
		_, err := driver.Start(ctx, ports.ChatStartConfig{
			SessionID: sessionID, DataDir: dataDir, WorkspacePath: t.TempDir(), Model: modelNotListed,
		})
		if err == nil || !strings.Contains(err.Error(), `"model"`) {
			t.Fatalf("start = %v, want a failure naming the model", err)
		}
	})

	t.Run("model switched mid chat", func(t *testing.T) {
		ctx, conversation := start(t, driver)
		for _, step := range []struct{ model, inUse string }{
			{modelWithEffort, "high"},
			{modelWithoutEffort, ""},
			{modelWithEffort, "high"},
		} {
			deliver(ctx, t, conversation, step.model, ports.ChatTurnSettings{Model: step.model, Effort: "high"})
			requireEffort(ctx, t, conversation, agent, step.inUse)
		}
		// A level picked in the menu is still refused out loud.
		options, ok := conversation.(ports.ChatConfigOptionController)
		if !ok {
			t.Fatal("conversation has no config options")
		}
		if _, err := options.SetConfigOption(ctx, agent.EffortID, ports.ChatConfigOptionValue{Select: "max"}); err == nil {
			t.Fatal("picking a level the model lacks succeeded")
		}
	})

	type failure struct {
		name, want string
		settings   ports.ChatTurnSettings
	}
	effortNamed := `"` + agent.EffortID + `"`
	failures := []failure{
		{"refused model", "model setting", ports.ChatTurnSettings{Model: modelNotListed}},
		{"model the agent cannot set", `"model"`, ports.ChatTurnSettings{Model: modelCannotBeSet}},
		{"effort failed for another reason", effortNamed, ports.ChatTurnSettings{Model: modelEffortFails, Effort: "high"}},
	}
	// Only an agent that answers method not found for a model without levels has
	// that answer skipped.
	if agent.NoEffortCode != methodNotFound {
		failures = append(failures, failure{"effort setter not found", effortNamed, ports.ChatTurnSettings{Model: modelEffortUnknown, Effort: "high"}})
	}
	// The text that marks an unknown level means nothing on another setting.
	if agent.UnknownLevelDetails != "" {
		failures = append(failures, failure{"model refused like an unknown level", `"model"`, ports.ChatTurnSettings{Model: modelFailsAsEffort}})
	}
	for _, tc := range failures {
		t.Run(tc.name, func(t *testing.T) {
			ctx, conversation := start(t, driver)
			_, err := conversation.SendTurn(ctx, message(tc.settings))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("send = %v, want a failure with %q", err, tc.want)
			}
		})
	}
}

// RequireSavedEffort fails t unless a chat saved with effort, on a model that
// has levels, starts, resumes and delivers with the agent on inUse.
func RequireSavedEffort(t *testing.T, driver ports.ChatDriver, agent Agent, effort, inUse string) {
	t.Helper()
	t.Setenv(fakeAgentEnv, "1")
	requireStartAndResume(t, driver, agent, modelWithEffort, effort, inUse)
}

func requireStartAndResume(t *testing.T, driver ports.ChatDriver, agent Agent, model, effort, inUse string) {
	t.Helper()
	ctx, dataDir := newSession(t)
	workspace := t.TempDir()
	settings := ports.ChatTurnSettings{Model: model, Effort: effort}
	conversation, err := driver.Start(ctx, ports.ChatStartConfig{
		SessionID: sessionID, DataDir: dataDir, WorkspacePath: workspace, Model: model, Effort: effort,
	})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	deliver(ctx, t, conversation, "first message", settings)
	requireEffort(ctx, t, conversation, agent, inUse)

	native := conversation.ProviderConversationID()
	if err := persistenthost.Shutdown(ctx, dataDir, sessionID); err != nil {
		t.Fatal(err)
	}
	conversation, err = driver.Resume(ctx, ports.ChatResumeConfig{
		SessionID: sessionID, DataDir: dataDir, WorkspacePath: workspace, ProviderConversationID: native,
		Model: model, Effort: effort,
	})
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	deliver(ctx, t, conversation, "after resume", settings)
	requireEffort(ctx, t, conversation, agent, inUse)
}

func newSession(t *testing.T) (context.Context, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	dataDir := t.TempDir()
	t.Cleanup(func() { _ = persistenthost.Shutdown(context.Background(), dataDir, sessionID) })
	return ctx, dataDir
}

func start(t *testing.T, driver ports.ChatDriver) (context.Context, ports.ChatConversation) {
	t.Helper()
	ctx, dataDir := newSession(t)
	conversation, err := driver.Start(ctx, ports.ChatStartConfig{SessionID: sessionID, DataDir: dataDir, WorkspacePath: t.TempDir()})
	if err != nil {
		t.Fatalf("start: %v", err)
	}
	return ctx, conversation
}

func message(settings ports.ChatTurnSettings) ports.ChatUserMessage {
	return ports.ChatUserMessage{
		Text: "continue", ClientMessageID: uuid.NewString(), Origin: domain.MessageOriginHuman, Settings: settings,
	}
}

// deliver sends one message and waits for the agent's reply to end. A skipped
// setting adds no row to the chat.
func deliver(ctx context.Context, t *testing.T, conversation ports.ChatConversation, step string, settings ports.ChatTurnSettings) {
	t.Helper()
	ref, err := conversation.SendTurn(ctx, message(settings))
	if err != nil {
		t.Fatalf("%s: send: %v", step, err)
	}
	starter, ok := conversation.(ports.ChatDeferredTurnStarter)
	if !ok {
		t.Fatalf("%s: conversation cannot start a deferred turn", step)
	}
	if err := starter.StartDeferredTurn(ref.ProviderTurnID); err != nil {
		t.Fatalf("%s: start turn: %v", step, err)
	}
	completed := false
	for {
		select {
		case event, ok := <-conversation.Events():
			if !ok {
				t.Fatalf("%s: driver closed before the turn completed", step)
			}
			switch event.Kind {
			case ports.ChatEventActivityStarted, ports.ChatEventActivityCompleted:
				t.Fatalf("%s: the chat gained a row: %q", step, event.Summary)
			case ports.ChatEventTurnCompleted:
				if event.TurnState != domain.TurnStateCompleted {
					t.Fatalf("%s: turn = %+v", step, event)
				}
				if acknowledger, ok := conversation.(ports.ChatProviderEventAcknowledger); ok {
					if err := acknowledger.AcknowledgeProviderEvent(ctx, event.ProviderEventID); err != nil {
						t.Fatalf("%s: acknowledge: %v", step, err)
					}
				}
				completed = true
			case ports.ChatEventControllerState:
				if completed && event.ControllerState == ports.ChatControllerReady {
					return
				}
			}
		case <-ctx.Done():
			t.Fatalf("%s: %v", step, ctx.Err())
		}
	}
}

func requireEffort(ctx context.Context, t *testing.T, conversation ports.ChatConversation, agent Agent, want string) {
	t.Helper()
	controller, ok := conversation.(ports.ChatConfigOptionController)
	if !ok {
		t.Fatal("conversation has no config options")
	}
	options, err := controller.ListConfigOptions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, option := range options {
		if option.ID == agent.EffortID {
			got = option.Current.Select
		}
	}
	if got != want {
		t.Fatalf("effort in use = %q, want %q", got, want)
	}
}

// serve is the fake agent: ACP over stdio until stdin closes.
func serve(agent Agent) {
	models := []string{modelWithEffort, modelWithoutEffort, modelEffortFails, modelEffortUnknown, modelCannotBeSet, modelFailsAsEffort}
	levels := append([]string{"low", "high"}, agent.Levels...)
	model, effort := modelWithEffort, "low"
	choices := func(values []string) []map[string]string {
		out := make([]map[string]string, 0, len(values))
		for _, value := range values {
			out = append(out, map[string]string{"value": value, "name": value})
		}
		return out
	}
	configOptions := func() []any {
		options := []any{map[string]any{
			"type": "select", "id": "model", "name": "Model", "category": "model",
			"currentValue": model, "options": choices(models),
		}}
		if model != modelWithoutEffort {
			options = append(options, map[string]any{
				"type": "select", "id": agent.EffortID, "name": "Effort", "category": "thought_level",
				"currentValue": effort, "options": choices(levels),
			})
		}
		return options
	}
	details := "" // of the internal error being answered
	set := func(id, value string) int {
		switch {
		case id == "model" && value == modelFailsAsEffort:
			details = agent.UnknownLevelDetails + value
			return internalError
		case id == "model" && value == modelCannotBeSet:
			return methodNotFound
		case id == "model" && slices.Contains(models, value):
			model, effort = value, "low"
		case id != agent.EffortID:
			return invalidParams
		case model == modelWithoutEffort:
			return agent.NoEffortCode
		case model == modelEffortFails:
			details = "disk is full"
			return internalError
		case model == modelEffortUnknown:
			return methodNotFound
		case slices.Contains(levels, value):
			effort = value
		case agent.UnknownLevelDetails != "":
			details = agent.UnknownLevelDetails + value
			return internalError
		default:
			return invalidParams
		}
		return 0
	}
	in, out := json.NewDecoder(os.Stdin), json.NewEncoder(os.Stdout)
	for {
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				ConfigID string `json:"configId"`
				Value    any    `json:"value"`
			} `json:"params"`
		}
		if in.Decode(&request) != nil {
			return
		}
		if request.ID == nil {
			continue
		}
		result, code := map[string]any{}, 0
		details = ""
		switch request.Method {
		case "initialize":
			result["protocolVersion"] = 1
			result["agentCapabilities"] = map[string]any{"sessionCapabilities": map[string]any{"resume": map[string]any{}}}
		case "session/new", "session/resume":
			result["sessionId"] = "native-session"
			result["configOptions"] = configOptions()
		case "session/set_config_option":
			value, _ := request.Params.Value.(string)
			if code = set(request.Params.ConfigID, value); code == 0 {
				result["configOptions"] = configOptions()
			}
		case "session/prompt":
			_ = out.Encode(map[string]any{"jsonrpc": "2.0", "method": "session/update", "params": map[string]any{
				"sessionId": "native-session",
				"update": map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]string{"type": "text", "text": "done"},
				},
			}})
			result["stopReason"] = "end_turn"
		case "session/set_mode", "session/close":
		default:
			code = methodNotFound
		}
		reply := map[string]any{"jsonrpc": "2.0", "id": request.ID, "result": result}
		if code != 0 {
			delete(reply, "result")
			failure := map[string]any{"code": code, "message": "refused"}
			if details != "" {
				failure["data"] = map[string]any{"details": details}
			}
			reply["error"] = failure
		}
		if out.Encode(reply) != nil {
			return
		}
	}
}
