package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/activitydispatch"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/claudecode"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/copilot"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/cursor"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/memcode"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/openinterpreter"
	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/chatdriver/commanddetail"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/pricing"
)

// sessionIDPattern bounds the AO_SESSION_ID we will place in a request path to
// the id alphabet the daemon issues. Validating the externally-set env value
// before it reaches the loopback URL keeps it from steering the request.
// Project ids may contain single dots (e.g. "acme.dev"), and session ids
// inherit them ("acme.dev-2"); dot runs and leading dots stay rejected so the
// id can never be "." or ".." in a request or file path.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]+(?:\.[A-Za-z0-9_-]+)*$`)

const (
	// hooksLogName is the file under AO_DATA_DIR where hook delivery failures
	// are appended. Agent hook runners swallow stderr, so without a durable
	// sink a dead activity feed (e.g. an unreachable daemon) stays invisible.
	hooksLogName = "hooks.log"
	// maxHooksLogBytes caps hooks.log: an append against a file already past
	// the cap truncates it first, so a persistently failing hook cannot grow
	// the file without bound.
	maxHooksLogBytes = 1 << 20
)

// setActivityAPIRequest mirrors the daemon's SetActivityRequest body for
// POST /api/v1/sessions/{id}/activity. The CLI keeps its own copy so it need
// not import httpd. Event carries the AO hook sub-command that produced the
// state; ToolName/ToolUseID are the tool-use correlation facts lifted from the
// native payload when present. AgentSessionID is a native resumable-session id
// lifted from the payload when present. All four are optional: an old daemon
// decodes the body leniently and simply ignores them.
type setActivityAPIRequest struct {
	ObservedAt                   time.Time                           `json:"observedAt,omitempty"`
	State                        string                              `json:"state,omitempty"`
	Event                        string                              `json:"event,omitempty"`
	ToolName                     string                              `json:"toolName,omitempty"`
	ToolUseID                    string                              `json:"toolUseId,omitempty"`
	SubagentID                   string                              `json:"subagentId,omitempty"`
	RunningSubagentIDs           *[]string                           `json:"runningSubagentIds,omitempty"`
	AgentSessionID               string                              `json:"agentSessionId,omitempty"`
	LatestUserPrompt             string                              `json:"latestUserPrompt,omitempty"`
	LatestAssistantUpdate        string                              `json:"latestAssistantUpdate,omitempty"`
	FinalAssistantMessage        string                              `json:"finalAssistantMessage,omitempty"`
	TurnUserRequest              string                              `json:"turnUserRequest,omitempty"`
	Harness                      string                              `json:"harness,omitempty"`
	ConversationCheckpointOrigin domain.ConversationCheckpointOrigin `json:"conversationCheckpointOrigin,omitempty"`
	CoordinationID               string                              `json:"coordinationId,omitempty"`
	ProviderTurnID               string                              `json:"providerTurnId,omitempty"`
	SubmissionID                 string                              `json:"submissionId,omitempty"`
	TranscriptPath               string                              `json:"transcriptPath,omitempty"`
	AgentCWD                     string                              `json:"agentCwd,omitempty"`
	LaunchID                     string                              `json:"launchId,omitempty"`
	Entrypoint                   string                              `json:"entrypoint,omitempty"`
	ProcessID                    int                                 `json:"processId,omitempty"`
	Usage                        *usageHookMetadata                  `json:"usage,omitempty"`
	// PRMayHaveChanged reports a finished shell command that probably changed
	// the session's PR (gh pr merge, git push), so the daemon re-reads it early.
	PRMayHaveChanged bool `json:"prMayHaveChanged,omitempty"`
	// CreatedPRs are the pull requests a finished shell command opened (`gh pr
	// create`, `glab mr create`), so the daemon attaches them to the session.
	CreatedPRs []string `json:"createdPRs,omitempty"`
}

type usageHookMetadata struct {
	Harness                string `json:"harness"`
	ProviderID             string `json:"providerId,omitempty"`
	TranscriptPath         string `json:"transcriptPath,omitempty"`
	ModelID                string `json:"modelId,omitempty"`
	SubagentID             string `json:"subagentId,omitempty"`
	SubagentTranscriptPath string `json:"subagentTranscriptPath,omitempty"`
}

// setReviewActivityAPIRequest mirrors POST /api/v1/reviews/{id}/activity.
// Reviewer hooks only persist reviewer-owned restore metadata for now; they do
// not feed worker lifecycle/tool-flight state.
type setReviewActivityAPIRequest struct {
	State          string `json:"state,omitempty"`
	Event          string `json:"event,omitempty"`
	AgentSessionID string `json:"agentSessionId,omitempty"`
	LaunchID       string `json:"launchId,omitempty"`
}

// maxActivityMetaLen caps the correlation fields lifted from a native hook
// payload before they go on the wire — they are ids/names, anything longer is
// garbage and gets dropped rather than truncated (a truncated id would never
// match its pre/post counterpart).
const maxActivityMetaLen = 256

const (
	maxHookInteractionLen = 16 << 10
	maxHookTranscriptPath = 4096
)

// activityMeta extracts the tool-use correlation facts from a native hook
// payload. The field names are shared vocabulary across agent CLIs that emit
// them (claude-code's PreToolUse/PostToolUse/PostToolUseFailure and
// PermissionRequest payloads); adapters whose payloads lack them yield empty
// strings and the signal degrades to today's state-only form.
func activityMeta(payload []byte) (toolName, toolUseID string) {
	payload = normalizeHookPayload(payload)
	var p struct {
		ToolName  string `json:"tool_name"`
		ToolUseID string `json:"tool_use_id"`
	}
	_ = json.Unmarshal(payload, &p)
	if len(p.ToolName) > maxActivityMetaLen {
		p.ToolName = ""
	}
	if len(p.ToolUseID) > maxActivityMetaLen {
		p.ToolUseID = ""
	}
	return p.ToolName, p.ToolUseID
}

// hookCommandMayChangePR reports whether a post-tool-use payload's shell
// command (`tool_input.command`, left raw so a string or argv both work)
// probably changed a pull request.
func hookCommandMayChangePR(payload []byte) bool {
	var p struct {
		ToolInput struct {
			Command json.RawMessage `json:"command"`
		} `json:"tool_input"`
	}
	return json.Unmarshal(normalizeHookPayload(payload), &p) == nil && domain.CommandMayChangePR(string(p.ToolInput.Command))
}

func hookIsInterrupt(payload []byte) bool {
	var p struct {
		IsInterrupt bool `json:"is_interrupt"`
	}
	return json.Unmarshal(normalizeHookPayload(payload), &p) == nil && p.IsInterrupt
}

// hookCreatedPRURLs returns the pull requests a post-tool-use payload's shell
// command opened, read from the tool result the payload carries
// (`tool_response`, or Cursor's `tool_output`). The event itself means the
// tool call finished; a result that names a non-zero exit code yields none.
func hookCreatedPRURLs(payload []byte) []string {
	var p struct {
		ToolInput struct {
			Command json.RawMessage `json:"command"`
		} `json:"tool_input"`
		ToolResponse json.RawMessage `json:"tool_response"`
		ToolOutput   json.RawMessage `json:"tool_output"`
	}
	if json.Unmarshal(normalizeHookPayload(payload), &p) != nil {
		return nil
	}
	var command string
	var argv []string
	if json.Unmarshal(p.ToolInput.Command, &command) != nil && json.Unmarshal(p.ToolInput.Command, &argv) == nil {
		command = strings.Join(argv, " ")
	}
	var output strings.Builder
	for _, raw := range []json.RawMessage{p.ToolResponse, p.ToolOutput} {
		var result any
		if json.Unmarshal(raw, &result) != nil {
			continue
		}
		// Some agents hand the result over as a JSON document in a string.
		if text, ok := result.(string); ok && strings.HasPrefix(strings.TrimSpace(text), "{") {
			var decoded any
			if json.Unmarshal([]byte(text), &decoded) == nil {
				result = decoded
			}
		}
		if !collectHookToolOutput(result, &output) {
			return nil
		}
	}
	return domain.CreatedPRURLs(commanddetail.UnwrapShell(command), output.String())
}

// collectHookToolOutput appends every string in a tool result to out, one per
// line, and reports false when the result names a non-zero exit code.
func collectHookToolOutput(value any, out *strings.Builder) bool {
	switch v := value.(type) {
	case string:
		out.WriteString(v)
		out.WriteByte('\n')
	case []any:
		for _, item := range v {
			if !collectHookToolOutput(item, out) {
				return false
			}
		}
	case map[string]any:
		for _, key := range slices.Sorted(maps.Keys(v)) {
			if code, ok := v[key].(float64); ok && code != 0 && (key == "exit_code" || key == "exitCode") {
				return false
			}
			if !collectHookToolOutput(v[key], out) {
				return false
			}
		}
	}
	return true
}

// kimiApprovalID reuses the existing opaque correlation slot for permission
// callbacks only. Kimi generates a fresh approval UUID, independent of the tool
// call; session/agent/turn scope also prevents reused IDs from matching a later
// approval. Hashing the unambiguous tuple keeps the wire key bounded. Incomplete
// payloads retain the ID-less compatibility path instead of guessing an ID.
func kimiApprovalID(payload []byte) string {
	var p struct {
		ID        string      `json:"id"`
		SessionID string      `json:"session_id"`
		AgentID   string      `json:"agent_id"`
		TurnID    json.Number `json:"turn_id"`
	}
	if json.Unmarshal(normalizeHookPayload(payload), &p) != nil {
		return ""
	}
	for _, value := range []string{p.ID, p.SessionID, p.AgentID} {
		if value == "" || len(value) > maxActivityMetaLen || domain.SanitizeControlChars(value) != value {
			return ""
		}
	}
	turn, err := p.TurnID.Int64()
	if err != nil || turn < 0 {
		return ""
	}
	key := p.SessionID + "\x00" + p.AgentID + "\x00" + strconv.FormatInt(turn, 10) + "\x00" + p.ID
	return fmt.Sprintf("kimi-approval:%x", sha256.Sum256([]byte(key)))
}

// claudeSubagentFacts keeps native child identity separate from the resumable
// main session id. A non-nil empty slice proves no children remain; nil means
// Claude could not supply a task-registry snapshot and must not clear children.
func claudeSubagentFacts(event string, payload []byte) (string, *[]string) {
	var p struct {
		AgentID         string          `json:"agent_id"`
		BackgroundTasks json.RawMessage `json:"background_tasks"`
	}
	if json.Unmarshal(normalizeHookPayload(payload), &p) != nil {
		return "", nil
	}
	id := validSubagentID(p.AgentID)
	if (event != "stop" && event != "subagent-stop") || len(p.BackgroundTasks) == 0 || p.BackgroundTasks[0] != '[' {
		return id, nil
	}
	var tasks []struct {
		ID   string `json:"id"`
		Type string `json:"type"`
	}
	if json.Unmarshal(p.BackgroundTasks, &tasks) != nil || len(tasks) > 128 {
		return id, nil
	}
	running := make([]string, 0, len(tasks))
	for _, task := range tasks {
		if task.Type != "subagent" {
			continue
		}
		childID := validSubagentID(task.ID)
		if childID == "" {
			return id, nil
		}
		running = append(running, childID)
	}
	return id, &running
}

func validSubagentID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > maxActivityMetaLen || domain.SanitizeControlChars(id) != id {
		return ""
	}
	return id
}

func codexSubagentID(event string, payload []byte) string {
	if event != "subagent-start" && event != "subagent-stop" && event != "user-prompt-submit" {
		return ""
	}
	var p struct {
		AgentID string `json:"agent_id"`
	}
	if json.Unmarshal(normalizeHookPayload(payload), &p) != nil {
		return ""
	}
	return validSubagentID(p.AgentID)
}

// Codex emits PostToolUse for spawn_agent before the new child's
// SubagentStart hook. The successful tool response carries a task path but
// not the child's native agent_id, so its tool_use_id is a provisional key.
func codexSpawnToolUseID(payload []byte) string {
	var p struct {
		ToolName     string `json:"tool_name"`
		ToolUseID    string `json:"tool_use_id"`
		AgentID      string `json:"agent_id"`
		ToolResponse string `json:"tool_response"`
	}
	if json.Unmarshal(normalizeHookPayload(payload), &p) != nil ||
		!isCodexSpawnToolName(p.ToolName) || p.AgentID != "" {
		return ""
	}
	id := validSubagentID(p.ToolUseID)
	if id == "" {
		return ""
	}
	var response struct {
		TaskName string `json:"task_name"`
	}
	if json.Unmarshal([]byte(p.ToolResponse), &response) != nil || response.TaskName == "" {
		return ""
	}
	return id
}

func isCodexSpawnToolName(name string) bool {
	return name == "spawn_agent" || name == "collaborationspawn_agent"
}

// normalizeHookPayload strips a leading UTF-8 BOM so payloads re-encoded by a
// hook wrapper (notably Windows PowerShell, whose pipeline writes UTF-16 text
// that surfaces to the child with a BOM prefix) still decode as JSON.
func normalizeHookPayload(payload []byte) []byte {
	return bytes.TrimPrefix(payload, []byte("\xef\xbb\xbf"))
}

// hookAgentSessionIDForHarness is shared by worker and reviewer hooks. Cline
// must not inherit generic task/conversation aliases when its parser rejects them.
func hookAgentSessionIDForHarness(agent string, payload []byte) string {
	if agent == "cline" {
		id, _ := activitydispatch.AgentSessionID(agent, payload)
		return id
	}
	if activitydispatch.SupportsHarness(domain.AgentHarness(agent)) {
		return hookAgentSessionID(payload)
	}
	return ""
}

// hookSessionIdentity returns the native session ID a hook reports, and
// whether the hook ran in a Droid Task subagent's own session and must be
// dropped: a child's events must not move the AO session's resume target or
// activity (a child's Stop is not the root going idle, nor its SessionEnd the
// root exiting). Only the child's SessionStart names its parent, in
// calling_session_id, so that start records the child's session ID under the
// AO session; later hooks carrying a recorded ID are dropped too. Without
// AO_DATA_DIR only the start itself can be recognized.
func hookSessionIdentity(agent, aoSessionID string, payload []byte) (id string, droidTaskChild bool) {
	if domain.AgentHarness(agent) != domain.HarnessDroid {
		return hookAgentSessionIDForHarness(agent, payload), false
	}
	id, callingSessionID := hookNativeIdentity(payload)
	if callingSessionID != "" {
		if id != "" {
			recordDroidTaskChild(aoSessionID, id)
		}
		return "", true
	}
	if id != "" && droidTaskChildRecorded(aoSessionID, id) {
		return "", true
	}
	return id, false
}

// droidTaskChildMarker is the marker file for one Task child of an AO session,
// named by a digest so any native ID is a safe file name.
func droidTaskChildMarker(aoSessionID, childID string) string {
	dataDir := strings.TrimSpace(os.Getenv("AO_DATA_DIR"))
	if dataDir == "" || !sessionIDPattern.MatchString(aoSessionID) {
		return ""
	}
	sum := sha256.Sum256([]byte(childID))
	return filepath.Join(dataDir, "hooks", aoSessionID, "droid-task-children", hex.EncodeToString(sum[:16]))
}

func recordDroidTaskChild(aoSessionID, childID string) {
	path := droidTaskChildMarker(aoSessionID, childID)
	if path == "" || os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0o600) //nolint:gosec // path is rooted in AO's own data dir
	if err == nil {
		_ = f.Close()
	}
}

func droidTaskChildRecorded(aoSessionID, childID string) bool {
	path := droidTaskChildMarker(aoSessionID, childID)
	if path == "" {
		return false
	}
	_, err := os.Stat(path)
	return err == nil
}

// hookAgentSessionID extracts the native resume handle shared by Agy, Copilot,
// Codex, Claude Code, Cline, and other hook payloads. It is independent of
// activity derivation because SessionStart is intentionally metadata-only for
// harnesses where process startup is not proof that a turn is active.
func hookAgentSessionID(payload []byte) string {
	id, _ := hookNativeIdentity(payload)
	return id
}

// hookNativeIdentity is hookAgentSessionID plus the parent session a Droid
// Task subagent names in calling_session_id, read in the same decode.
func hookNativeIdentity(payload []byte) (id, callingSessionID string) {
	payload = normalizeHookPayload(payload)
	var p struct {
		// Droid sets it only on a Task subagent's SessionStart.
		CallingSessionID    string `json:"calling_session_id"`
		SessionID           string `json:"session_id"`
		SessionIDCamel      string `json:"sessionId"`
		ConversationID      string `json:"conversation_id"`
		ConversationIDCamel string `json:"conversationId"`
		// Current Cline CLI hooks distinguish the durable CLI session from the
		// SDK's process-local task/conversation ID. --id resumes the root.
		SessionContext struct {
			RootSessionID string `json:"rootSessionId"`
		} `json:"sessionContext"`
		// Legacy hook producers expose only the task ID.
		TaskIDCamel string `json:"taskId"`
		TaskIDSnake string `json:"task_id"`
	}
	_ = json.Unmarshal(payload, &p)
	callingSessionID = strings.TrimSpace(p.CallingSessionID)
	id = strings.TrimSpace(p.SessionContext.RootSessionID)
	if id == "" {
		id = strings.TrimSpace(p.SessionID)
	}
	if id == "" {
		id = strings.TrimSpace(p.SessionIDCamel)
	}
	if id == "" {
		id = strings.TrimSpace(p.ConversationID)
	}
	if id == "" {
		id = strings.TrimSpace(p.ConversationIDCamel)
	}
	if id == "" {
		id = strings.TrimSpace(p.TaskIDCamel)
	}
	if id == "" {
		id = strings.TrimSpace(p.TaskIDSnake)
	}
	if len(id) > maxActivityMetaLen {
		id = ""
	}
	return id, callingSessionID
}

// hookAgentCWD extracts the working directory reported by this hook event.
func hookAgentCWD(payload []byte) string {
	var p struct {
		CWD      string `json:"cwd"`
		CWDCamel string `json:"currentWorkingDirectory"`
	}
	_ = json.Unmarshal(payload, &p)
	cwd := strings.TrimSpace(p.CWD)
	if cwd == "" {
		cwd = strings.TrimSpace(p.CWDCamel)
	}
	if len(cwd) > maxHookTranscriptPath {
		return ""
	}
	return cwd
}

// hookLaunchID extracts the runtime launch id a plugin embeds in its payload.
// It is a fallback for AO_RUNTIME_LAUNCH_ID when child-process env inheritance
// is trimmed by the agent runtime.
func hookLaunchID(payload []byte) string {
	payload = normalizeHookPayload(payload)
	var p struct {
		LaunchID      string `json:"launch_id"`
		LaunchIDCamel string `json:"launchId"`
	}
	_ = json.Unmarshal(payload, &p)
	id := strings.TrimSpace(p.LaunchID)
	if id == "" {
		id = strings.TrimSpace(p.LaunchIDCamel)
	}
	if len(id) > maxActivityMetaLen {
		return ""
	}
	return id
}

// hookUsageMetadata extracts provider-native usage metadata. It deliberately
// decodes separately from conversation facts because hook producers may emit
// a malformed field in one projection while the other remains useful.
func hookUsageMetadata(agent string, payload []byte) *usageHookMetadata {
	payload = normalizeHookPayload(payload)
	harness := domain.AgentHarness(agent)
	if harness != domain.HarnessClaudeCode && harness != domain.HarnessCodex && harness != domain.HarnessPi {
		return nil
	}
	var native struct {
		TranscriptPath         string `json:"transcript_path"`
		Model                  string `json:"model"`
		SubagentID             string `json:"agent_id"`
		SubagentTranscriptPath string `json:"agent_transcript_path"`
	}
	if json.Unmarshal(payload, &native) != nil {
		return nil
	}
	meta := &usageHookMetadata{
		Harness:                agent,
		TranscriptPath:         strings.TrimSpace(native.TranscriptPath),
		ModelID:                strings.TrimSpace(native.Model),
		SubagentID:             strings.TrimSpace(native.SubagentID),
		SubagentTranscriptPath: strings.TrimSpace(native.SubagentTranscriptPath),
	}
	if harness == domain.HarnessPi {
		meta.ModelID = ""
		meta.SubagentID = ""
		meta.SubagentTranscriptPath = ""
		if meta.TranscriptPath == "" {
			return nil
		}
		return meta
	}
	if meta.TranscriptPath == "" && meta.SubagentTranscriptPath == "" && meta.ModelID == "" {
		return nil
	}
	meta.ProviderID = claudeHookProviderHint(harness)
	return meta
}

func claudeHookProviderHint(harness domain.AgentHarness) string {
	if harness != domain.HarnessClaudeCode {
		return ""
	}
	return pricing.ClaudeRouteFromEnv(os.Getenv)
}

type hookConversationSnapshot struct {
	ProviderTurnID        string
	LatestUserPrompt      string
	LatestAssistantUpdate string
	FinalAssistantMessage string
	TurnUserRequest       string
	CheckpointOrigin      domain.ConversationCheckpointOrigin
	CoordinationID        string
	TranscriptPath        string
}

func hookConversationFacts(agent domain.AgentHarness, event string, payload []byte) hookConversationSnapshot {
	payload = normalizeHookPayload(payload)
	var p struct {
		Prompt               string `json:"prompt"`
		TurnID               string `json:"turn_id"`
		PromptID             string `json:"prompt_id"`
		UserPrompt           string `json:"user_prompt"`
		UserPromptCamel      string `json:"userPrompt"`
		LastAssistantMessage string `json:"last_assistant_message"`
		LastAssistantCamel   string `json:"lastAssistantMessage"`
		PromptResponse       string `json:"prompt_response"`
		PromptResponseCamel  string `json:"promptResponse"`
		TranscriptPath       string `json:"transcript_path"`
		TranscriptPathCamel  string `json:"transcriptPath"`
		SubagentID           string `json:"agent_id"`
	}
	decodeErr := json.Unmarshal(payload, &p)
	observedPrompt := firstHookValue(p.Prompt, p.UserPrompt, p.UserPromptCamel)
	coordinationPrompt := observedPrompt
	if agent == domain.HarnessClaudeCode {
		coordinationPrompt = normalizeClaudePastedPrompt(observedPrompt)
	}
	coordinationID, coordination := aoCoordinationFacts(coordinationPrompt)
	delivered, fromSession := domain.SessionDeliveryRequest(coordinationPrompt)
	var userPrompt, assistant, finalMessage, turnID string
	origin := domain.ConversationCheckpointOriginUnknown
	// Conversation checkpoints are trusted only at the main-turn boundaries that
	// own each fact. Several Claude payloads repeat prompt/assistant aliases on
	// unrelated events, and SubagentStop uses the same shape as the main Stop.
	// Treating those copies as current main-thread facts can permanently make an
	// otherwise healthy provider replay look incomplete.
	if strings.TrimSpace(p.SubagentID) == "" {
		if event == "user-prompt-submit" || event == "stop" {
			switch agent {
			case domain.HarnessCodex:
				turnID = strings.TrimSpace(p.TurnID)
			case domain.HarnessClaudeCode:
				// Queued submissions reuse the executing prompt's ID. Preserve it as
				// native evidence; only the adapter can resolve its actual ancestry.
				turnID = strings.TrimSpace(p.PromptID)
			}
			if len(turnID) > maxActivityMetaLen || domain.SanitizeControlChars(turnID) != turnID {
				turnID = ""
			}
		}
		switch event {
		case "user-prompt-submit":
			userPrompt = observedPrompt
			origin = domain.ConversationCheckpointOriginHuman
		case "stop":
			// Claude and Continue's Claude-compatible hooks report this field on
			// Stop. Similar-looking fields from Codex do not carry the same
			// main-turn guarantee and must not become hard replay checkpoints.
			if agent == domain.HarnessClaudeCode || agent == domain.HarnessContinue {
				assistant = p.LastAssistantMessage
			}
			finalMessage = firstHookValue(p.LastAssistantMessage, p.LastAssistantCamel, p.PromptResponse, p.PromptResponseCamel)
		}
	}
	// AO's own handoff request and continuation kickoff are coordination turns,
	// not the latest real user instruction. They remain in provider history but
	// must not overwrite deterministic user intent.
	if coordination {
		userPrompt = ""
		assistant = ""
		// A stop may repeat the prompt: a session's turn still keeps its reply for the terminal history.
		if !fromSession {
			finalMessage = ""
		}
		if event == "user-prompt-submit" || event == "stop" {
			origin = domain.ConversationCheckpointOriginCoordination
		}
	}
	// The terminal turn history takes a main turn's text from every agent, under
	// whichever name its hook uses, but only from a payload that decoded cleanly.
	turnRequest := userPrompt
	if fromSession && event == "user-prompt-submit" {
		turnRequest = delivered
	}
	if decodeErr != nil {
		turnRequest, finalMessage = "", ""
	}
	return hookConversationSnapshot{
		ProviderTurnID:        turnID,
		LatestUserPrompt:      capHookText(userPrompt, maxHookInteractionLen),
		LatestAssistantUpdate: capHookText(assistant, maxHookInteractionLen),
		FinalAssistantMessage: capHookText(finalMessage, maxHookInteractionLen),
		TurnUserRequest:       capHookText(turnRequest, maxHookInteractionLen),
		CheckpointOrigin:      origin,
		CoordinationID:        coordinationID,
		TranscriptPath:        capHookText(firstHookValue(p.TranscriptPath, p.TranscriptPathCamel), maxHookTranscriptPath),
	}
}

var claudePastedContentTag = regexp.MustCompile(`\n*(?:<pasted_content id="([A-Za-z0-9_-]+)">|</pasted_content(?: id="([A-Za-z0-9_-]+)")?>|(<pasted_content>))\n*`)

// Paste blocks can split an envelope anywhere, including its id. Remove paired
// Claude wrappers, allowing literal unmatched tags only inside a recognized report
// or a whole session delivery.
func normalizeClaudePastedPrompt(prompt string) string {
	tags := claudePastedContentTag.FindAllStringSubmatchIndex(prompt, -1)
	if len(tags) == 0 {
		return prompt
	}
	// Locate a report frame without deciding which tags are transport.
	// Prefer its transport boundaries, so literal body markup cannot consume
	// an outer opener or closer. Remaining body tags are paired afterwards.
	var preview strings.Builder
	offsets := make([]int, len(tags))
	start := 0
	for i, tag := range tags {
		preview.WriteString(prompt[start:tag[0]])
		offsets[i] = preview.Len()
		start = tag[1]
	}
	preview.WriteString(prompt[start:])
	stripped := preview.String()
	value := strings.TrimSpace(stripped)
	_, end := reportPrefixFacts(value)
	inBody := make([]bool, len(tags))
	bodyStart, bodyEnd := 0, 0
	if end != 0 {
		if strings.HasPrefix(value, `<ao-report-delivery id="`) {
			bodyStart = strings.Index(value, `">`) + len(`">`)
		}
		bodyEnd = strings.LastIndex(value[:end], `<ao-report-delivery-end id="`)
	} else if _, from, to, ok := wholeSessionDelivery(value); ok {
		bodyStart, bodyEnd, end = from, to, len(value)
	}
	if end != 0 {
		leading := strings.Index(stripped, value)
		for i, offset := range offsets {
			inBody[i] = offset-leading >= bodyStart && offset-leading <= bodyEnd
		}
	}
	paired := make([]bool, len(tags))
	matched := make([]bool, len(tags))
	for pass := 0; pass < 2; pass++ {
		if pass == 0 && end == 0 {
			continue
		}
		var open []int
		for index, tag := range tags {
			if matched[index] {
				continue
			}
			if tag[2] >= 0 || tag[6] >= 0 {
				open = append(open, index)
				continue
			}
			if pass == 0 && inBody[index] {
				// A bare body closer can be literal. An id closer can also
				// be literal when the transport closes later; a new opener
				// of that id instead marks the next separate paste block.
				deferCloser := tag[4] < 0
				if !deferCloser {
					id := prompt[tag[4]:tag[5]]
					for j := index + 1; j < len(tags); j++ {
						next := tags[j]
						if next[2] >= 0 && prompt[next[2]:next[3]] == id {
							break
						}
						if !inBody[j] && next[2] < 0 && next[6] < 0 &&
							(next[4] < 0 || prompt[next[4]:next[5]] == id) {
							deferCloser = true
							break
						}
					}
				}
				if deferCloser {
					continue
				}
			}
			match := -1
			for i := len(open) - 1; i >= 0; i-- {
				opener := tags[open[i]]
				if tag[4] < 0 || opener[2] >= 0 && prompt[opener[2]:opener[3]] == prompt[tag[4]:tag[5]] {
					if match < 0 {
						match = i
					}
					if pass != 0 || inBody[index] || !inBody[open[i]] {
						match = i
						break
					}
				}
			}
			if match >= 0 {
				opener := open[match]
				matched[opener], matched[index] = true, true
				// Bare openers are literal text, not Claude wrappers.
				if tags[opener][2] >= 0 {
					paired[opener], paired[index] = true, true
				}
				open = append(open[:match], open[match+1:]...)
			}
		}
	}
	var normalized strings.Builder
	start = 0
	unmatched := false
	for i, tag := range tags {
		unmatched = unmatched || !matched[i]
		if paired[i] {
			normalized.WriteString(prompt[start:tag[0]])
			start = tag[1]
		}
	}
	normalized.WriteString(prompt[start:])
	value = strings.TrimSpace(normalized.String())
	if unmatched {
		_, _, _, whole := wholeSessionDelivery(value)
		_, end := reportPrefixFacts(value)
		if !whole && (end == 0 || strings.Contains(value[end:], "<pasted_content") || strings.Contains(value[end:], "</pasted_content")) {
			return prompt
		}
	}
	return value
}

func firstHookValue(values ...string) string {
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return ""
}

func aoCoordinationFacts(value string) (string, bool) {
	value = strings.TrimSpace(value)
	// Intact reports can acknowledge delivery. Truncated ones carry only the
	// recovery turn id. A trailing human instruction remains the turn's request.
	if id, end := reportPrefixFacts(value); end != 0 {
		return id, strings.TrimSpace(value[end:]) == ""
	}
	// Paste markup inside a whole session delivery is what the sender wrote.
	if id, _, _, ok := wholeSessionDelivery(value); ok {
		return id, true
	}
	// Only Claude's validated wrappers were removed above. Other harnesses and
	// malformed wrappers must not gain the domain parser's tolerant PTY path.
	if strings.Contains(value, "<pasted_content") || strings.Contains(value, "</pasted_content") {
		return "", false
	}
	id, delivery := domain.CoordinationDeliveryID(value)
	return id, delivery || strings.HasPrefix(value, "<ao-handoff-request") ||
		strings.HasPrefix(value, "AO transferred the previous agent's context in hidden system instructions.")
}

// reportPrefixFacts prefers a verified checksum, but also recognizes a cut
// envelope ending in its matching footer. That yields only the truncated turn
// id, never the delivery id that would acknowledge an incomplete batch.
func reportPrefixFacts(value string) (string, int) {
	const reportPrefix = `<ao-report-delivery id="`
	const footerPrefix = `<ao-report-delivery-end id="`
	for searchFrom := 0; searchFrom < len(value); {
		footer := strings.Index(value[searchFrom:], footerPrefix)
		if footer < 0 {
			break
		}
		footer += searchFrom
		// A report may quote footer markup; only its verified checksum counts.
		searchFrom = footer + len(footerPrefix)
		if end := strings.Index(value[footer:], `"/>`); end >= 0 {
			end += footer + len(`"/>`)
			envelope := value[:end]
			// Literal paste markup in the body is report content. Require the
			// actual opening tag so tolerant domain unwrapping cannot accept
			// an unvalidated outer wrapper or a split id from another harness.
			if id, ok := domain.ReportDeliveryID(envelope); ok && strings.HasPrefix(envelope, reportPrefix+id+`">`) {
				return id, end
			}
			// Only an ending footer proves the truncated frame boundary.
			// Human-prefixed or unvalidated split headers remain human input.
			if end == len(value) {
				footerID, _, hasSum := strings.Cut(value[footer+len(footerPrefix):], `" sum="`)
				id, coordination := domain.CoordinationDeliveryID(envelope)
				if hasSum && coordination && id == domain.TruncatedReportDeliveryTurnID(footerID) &&
					(!strings.Contains(envelope, reportPrefix) || strings.HasPrefix(envelope, reportPrefix+footerID+`">`)) {
					return id, end
				}
			}
		}
	}
	return "", 0
}

func capHookText(value string, limit int) string {
	value = domain.SanitizeControlChars(strings.TrimSpace(value))
	if limit <= 0 || len(value) <= limit {
		return value
	}
	const marker = "\n[... truncated by AO ...]\n"
	budget := limit - len(marker)
	if budget <= 0 {
		return ""
	}
	head := budget / 2
	tail := budget - head
	return strings.ToValidUTF8(string([]byte(value)[:head])+marker+string([]byte(value)[len(value)-tail:]), "?")
}

type sessionStartHookOutput struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

type cursorPermissionHookOutput struct {
	Permission string `json:"permission"`
}

// claudePermissionHookOutput is Claude Code's PermissionRequest decision: the
// hook answers the prompt in place of a human.
type claudePermissionHookOutput struct {
	HookSpecificOutput struct {
		HookEventName string `json:"hookEventName"`
		Decision      struct {
			Behavior string `json:"behavior"`
			Message  string `json:"message,omitempty"`
		} `json:"decision"`
	} `json:"hookSpecificOutput"`
}

// claudePreToolUseDenyOutput is Claude Code's PreToolUse decision: the hook
// blocks the tool call and hands the reason back to the model.
type claudePreToolUseDenyOutput struct {
	HookSpecificOutput struct {
		HookEventName            string `json:"hookEventName"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

const artifactToolName = "Artifact"

// The nudge blocks only the first use, so the reason must say a retry works:
// otherwise an agent told to make a Claude artifact reads it as a ban.
const artifactNudgeReason = "Orchestrator does not show Claude artifacts. Write the deliverable as a file in the session artifact directory; " +
	"in a chat session, use html_render. This is a one-time reminder: if the user asked for a Claude artifact, " +
	"call Artifact again and it will be allowed."

// claimArtifactNudge reports whether this is the session's first Artifact tool
// use, by atomically creating a marker file under AO_DATA_DIR. Any failure
// reports false so the tool call is allowed.
func claimArtifactNudge(sessionID string) bool {
	dataDir := strings.TrimSpace(os.Getenv("AO_DATA_DIR"))
	if dataDir == "" {
		return false
	}
	dir := filepath.Join(dataDir, "hooks", sessionID)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false
	}
	f, err := os.OpenFile(filepath.Join(dir, "artifact-nudge"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return false
	}
	_ = f.Close()
	return true
}

// emitArtifactNudge denies the first Claude Code Artifact tool use in a session.
func (c *commandContext) emitArtifactNudge(agent, event, sessionID string, payload []byte) {
	if domain.AgentHarness(agent) != domain.HarnessClaudeCode || event != "pre-tool-use" {
		return
	}
	if toolName, _ := activityMeta(payload); toolName != artifactToolName || !claimArtifactNudge(sessionID) {
		return
	}
	var out claudePreToolUseDenyOutput
	out.HookSpecificOutput.HookEventName = "PreToolUse"
	out.HookSpecificOutput.PermissionDecision = "deny"
	out.HookSpecificOutput.PermissionDecisionReason = artifactNudgeReason
	if err := json.NewEncoder(c.deps.Out).Encode(out); err != nil {
		c.reportHookFailure(agent, event, sessionID, fmt.Errorf("write artifact nudge: %w", err))
	}
}

// claudePostToolUseOutput adds to a Claude Code PostToolUse or
// PostToolUseFailure result: SystemMessage is shown to the user in the
// session, AdditionalContext is handed to the model with the tool's result.
type claudePostToolUseOutput struct {
	SystemMessage      string `json:"systemMessage,omitempty"`
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

// Claude Code's built-in computer use, whose tools Claude Code names
// mcp__computer-use__<tool>.
const claudeComputerUseToolPrefix = "mcp__computer-use__"

// envDesktopApp mirrors sessionmanager.EnvDesktopApp: "1" on sessions whose
// daemon the Orchestrator desktop app started.
const envDesktopApp = "AO_DESKTOP_APP"

const computerUsePermissionNotice = "Computer use needs Orchestrator to have Accessibility and Screen Recording: macOS checks Orchestrator for " +
	"everything this session runs, not Claude. Grant them in Orchestrator under Settings > Computer use agents > Native computer use > Grant macOS permissions to Orchestrator, " +
	"then restart this session's agent if it still says not granted."

const computerUsePermissionContext = "This session runs inside Orchestrator, so macOS checks Orchestrator's permissions, not the Claude desktop app's " +
	"or a terminal's, for everything it runs. Ignore the advice to grant Claude: tell the user to grant Accessibility and Screen Recording to " +
	"Orchestrator in Orchestrator's Settings > Computer use agents > Native computer use > Grant macOS permissions to Orchestrator, and that if it still says not granted afterwards, " +
	"this session's agent needs a restart to see them."

// computerUsePermissionDenied reports whether a tool result is Claude Code's
// built-in computer use refusing because macOS has not granted Accessibility
// or Screen Recording ("macOS Accessibility permission(s) are still not
// granted"). Other refusals, such as the user declining access to one app,
// keep the tool's own explanation.
func computerUsePermissionDenied(payload []byte) bool {
	// Check the tool first: every Claude tool result passes through here, and
	// only computer use's needs its response read.
	if toolName, _ := activityMeta(payload); !strings.HasPrefix(toolName, claudeComputerUseToolPrefix) {
		return false
	}
	var p struct {
		ToolResponse json.RawMessage `json:"tool_response"`
		Error        string          `json:"error"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return false
	}
	for _, text := range []string{string(p.ToolResponse), p.Error} {
		lower := strings.ToLower(text)
		if strings.Contains(lower, "permission(s) are still not granted") &&
			(strings.Contains(lower, "accessibility") || strings.Contains(lower, "screen recording")) {
			return true
		}
	}
	return false
}

// emitComputerUsePermissionNotice answers a Claude Code computer-use result
// that macOS refused: the user sees where to grant the permissions, and the
// model is told to name Orchestrator, whose grants macOS checks for the
// session, instead of the Claude desktop app its own result names.
func (c *commandContext) emitComputerUsePermissionNotice(agent, event, sessionID string, payload []byte) {
	// Only under a desktop-started daemon does macOS check Orchestrator; under
	// one started from a terminal, Claude's own advice names the right app.
	if domain.AgentHarness(agent) != domain.HarnessClaudeCode || os.Getenv(envDesktopApp) != "1" {
		return
	}
	var hookEventName string
	switch event {
	case "post-tool-use":
		hookEventName = "PostToolUse"
	case "post-tool-use-failure":
		hookEventName = "PostToolUseFailure"
	default:
		return
	}
	if !computerUsePermissionDenied(payload) {
		return
	}
	var out claudePostToolUseOutput
	out.SystemMessage = computerUsePermissionNotice
	out.HookSpecificOutput.HookEventName = hookEventName
	out.HookSpecificOutput.AdditionalContext = computerUsePermissionContext
	if err := json.NewEncoder(c.deps.Out).Encode(out); err != nil {
		c.reportHookFailure(agent, event, sessionID, fmt.Errorf("write computer use permission notice: %w", err))
	}
}

const reviewerPermissionDenyMessage = "Orchestrator headless reviewer: no human can answer permission prompts. " +
	"Use only the allowlisted read commands (git diff/log/show/status, gh pr view/diff/checks, Read, Grep, Glob) " +
	"and the exact submit commands from the review task, fed by a quoted <<'" + ports.ReviewSubmitHeredocDelimiter + "' heredoc " +
	"or, in a read-only sandbox, by `printf '%s' '<text>' | ...`."

// reviewerPermissionDecision answers a Claude Code reviewer's PermissionRequest:
// allow the exact submit shapes (claudecode.ReviewerSubmitCommandAllowed, which
// checks the captured session against AO_REVIEW_WORKER_SESSION_ID), deny
// everything else so the session degrades into a denial the model can route
// around instead of an unanswered prompt.
func reviewerPermissionDecision(payload []byte, workerSessionID string) claudePermissionHookOutput {
	var p struct {
		ToolName  string `json:"tool_name"`
		ToolInput struct {
			Command string `json:"command"`
		} `json:"tool_input"`
	}
	_ = json.Unmarshal(payload, &p)
	var out claudePermissionHookOutput
	out.HookSpecificOutput.HookEventName = "PermissionRequest"
	out.HookSpecificOutput.Decision.Behavior = "deny"
	out.HookSpecificOutput.Decision.Message = reviewerPermissionDenyMessage
	if p.ToolName != "Bash" || !claudecode.ReviewerSubmitCommandAllowed(p.ToolInput.Command, workerSessionID) {
		return out
	}
	out.HookSpecificOutput.Decision.Behavior = "allow"
	out.HookSpecificOutput.Decision.Message = ""
	return out
}

// newHooksCommand builds the hidden `ao hooks <agent> <event>` command that
// agent CLIs invoke from their workspace-local hook config. It reads the native
// hook payload from stdin and the AO session id from AO_SESSION_ID, derives an
// activity state for the event, and reports it to the daemon.
//
// It is best-effort by design: a hook must never break the user's agent, so a
// non-AO session (no AO_SESSION_ID), an event that carries no activity signal,
// or an unreachable daemon all exit 0 rather than erroring.
func newHooksCommand(ctx *commandContext) *cobra.Command {
	return &cobra.Command{
		Use:    "hooks <agent> <event>",
		Short:  "Receive an agent hook callback (internal)",
		Hidden: true,
		Args:   cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return ctx.runHook(cmd.Context(), args[0], args[1])
		},
	}
}

// claudeHookDeadline bounds one `ao hooks claude-code` run. Claude Code kills
// a hook at claudecode.HookTimeoutSeconds and, for PreToolUse, warns that the
// hook didn't check the tool call. The generic CLI commandTimeout is longer,
// so without this a slow daemon holds every tool call until that kill (#9637).
// Reading stdin runs inside the deadline; the margin is for process start and
// exit only.
var claudeHookDeadline = time.Duration(claudecode.HookTimeoutSeconds)*time.Second - 5*time.Second

// claudeToolHookDeadline bounds the hooks Claude Code runs synchronously
// around every tool call. A slow daemon would otherwise hold each tool call for
// both hooks' full deadline; a lost activity update costs far less.
var claudeToolHookDeadline = 5 * time.Second

// claudeHookDeadlineFor returns the deadline for one Claude Code hook event.
func claudeHookDeadlineFor(event string) time.Duration {
	switch event {
	case "pre-tool-use", "post-tool-use", "post-tool-use-failure":
		return min(claudeToolHookDeadline, claudeHookDeadline)
	default:
		return claudeHookDeadline
	}
}

// activityBusyRetryDelay is the wait before resending an activity report the
// daemon refused with ACTIVITY_PROJECTION_BUSY. minActivityAttemptBudget is
// the time a resend needs left on the hook's deadline to be worth starting.
const (
	activityBusyRetryDelay   = time.Second
	minActivityAttemptBudget = 2 * time.Second
)

func (c *commandContext) runHook(ctx context.Context, agent, event string) error {
	// Before anything else, including reading stdin: a hook reports on a session
	// owned by the local daemon, so AO_URL is ignored and --url is refused.
	if err := c.pinToLocalDaemon("ao hooks"); err != nil {
		return err
	}
	if domain.AgentHarness(agent) == domain.HarnessClaudeCode {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, claudeHookDeadlineFor(event))
		defer cancel()
	}
	observedAt := c.deps.Now()
	if isAgyModernHookEvent(agent, event) {
		// AGY requires every modern hook handler to return a JSON object, even
		// when the command is running outside an AO-managed session.
		_, _ = fmt.Fprintln(c.deps.Out, "{}")
	}
	reviewSessionID := strings.TrimSpace(os.Getenv("AO_REVIEW_SESSION_ID"))
	if reviewSessionID != "" {
		if !sessionIDPattern.MatchString(reviewSessionID) {
			return nil
		}
		return c.runReviewHook(ctx, agent, event, reviewSessionID)
	}
	sessionID := strings.TrimSpace(os.Getenv("AO_SESSION_ID"))
	if !sessionIDPattern.MatchString(sessionID) {
		// Not an AO-managed session (unset/empty), or an id we won't put in a
		// request path. Return before reading stdin so a manual invocation
		// without a piped payload can't block on EOF.
		return nil
	}
	if agent == "agy" && event == "drain-later" {
		// The detached retry of the sandbox queue, started by an earlier hook.
		c.drainSandboxQueueLater(ctx, sessionID)
		return nil
	}
	if agent == "agy" {
		// agy runs this hook outside its sandbox: deliver the Orchestrator
		// commands the worker queued from inside it.
		c.drainSandboxQueue(ctx, sessionID)
	}
	if agent == "memcode" && strings.HasPrefix(event, "context-chunk-") {
		if err := memcode.EmitInstructionChunk(c.deps.Out, event); err != nil {
			c.reportHookFailure(agent, event, sessionID, err)
		}
		return nil
	}
	if agent == "memcode" && event == "session-start" {
		reportAfterRestore, err := memcode.EmitStartWitness(c.deps.Out)
		if err != nil {
			c.reportHookFailure(agent, event, sessionID, err)
			return nil
		}
		if os.Getenv("AO_MEMCODE_INTERACTIVE_RESTORE") == "1" && !reportAfterRestore {
			return nil
		}
	}
	if agent == "memcode" && event == "session-end" {
		return nil
	}
	var payload []byte
	if hookReadsStdin(agent, event) {
		var err error
		payload, err = c.readHookPayload(ctx)
		if err != nil {
			// Surface read errors for parity with the daemon-error path, but keep
			// the empty payload and exit 0: a failed hook must not break the
			// agent. The deriver tolerates an empty payload.
			c.reportHookFailure(agent, event, sessionID, fmt.Errorf("read stdin: %w", err))
		}
		select {
		case <-ctx.Done():
			// The hook deadline passed while reading stdin, already logged
			// above: nothing can be delivered in time.
			return nil
		default:
		}
	}
	if agent == string(domain.HarnessOpenInterpreter) && !openinterpreter.IsRootHook(payload) {
		return nil
	}
	if shouldEmitSessionStartContext(agent, event) {
		c.emitSessionStartContext(agent, event, sessionID)
	}
	c.emitArtifactNudge(agent, event, sessionID, payload)
	c.emitComputerUsePermissionNotice(agent, event, sessionID, payload)
	if isCursorPermissionHook(agent, event) {
		return c.runCursorPermissionHook(ctx, agent, event, sessionID, payload)
	}

	agentSessionID, droidTaskChild := hookSessionIdentity(agent, sessionID, payload)
	if droidTaskChild {
		return nil
	}
	state, hasActivity := activitydispatch.Derive(agent, event, payload)
	if agent == string(domain.HarnessAgy) && event == "stop" && !hasActivity {
		return nil
	}
	if agent == "memcode" && event == "session-start" {
		agentSessionID = os.Getenv("MEMCODE_SESSION_ID")
	}
	usage := hookUsageMetadata(agent, payload)
	var subagentID string
	var runningSubagentIDs *[]string
	if domain.AgentHarness(agent) == domain.HarnessClaudeCode {
		subagentID, runningSubagentIDs = claudeSubagentFacts(event, payload)
	} else if domain.AgentHarness(agent) == domain.HarnessCodex {
		subagentID = codexSubagentID(event, payload)
		if event == "post-tool-use" {
			if spawnID := codexSpawnToolUseID(payload); spawnID != "" {
				subagentID = spawnID
				event = "subagent-spawn"
			}
		}
	}
	prMayHaveChanged := (event == "post-tool-use" || (event == "post-tool-use-failure" && !hookIsInterrupt(payload))) && hookCommandMayChangePR(payload)
	var createdPRs []string
	if event == "post-tool-use" && prMayHaveChanged {
		createdPRs = hookCreatedPRURLs(payload)
	}
	if !hasActivity && agentSessionID == "" && usage == nil && subagentID == "" && !prMayHaveChanged {
		// Unknown agent, or an event carrying neither activity nor resumable
		// session metadata: report nothing.
		return nil
	}

	launchID := validLaunchID(os.Getenv("AO_RUNTIME_LAUNCH_ID"))
	if launchID == "" {
		launchID = validLaunchID(hookLaunchID(payload))
	}

	toolName, toolUseID := activityMeta(payload)
	if domain.AgentHarness(agent) == domain.HarnessKimi && (event == "permission-request" || event == "permission-resolved") {
		toolUseID = kimiApprovalID(payload)
	}
	if domain.AgentHarness(agent) == domain.HarnessCursor && event == "post-tool-use-failure" {
		if failureEvent, failureTool, ok := cursor.TerminalFailureCorrelation(payload); ok {
			event = failureEvent
			toolName = failureTool
		}
	}
	agentCWD := hookAgentCWD(payload)
	conversation := hookConversationSnapshot{}
	switch domain.AgentHarness(agent) {
	case domain.HarnessClaudeCode, domain.HarnessCodex, domain.HarnessContinue:
		conversation = hookConversationFacts(domain.AgentHarness(agent), event, payload)
	case domain.HarnessOpenCode, domain.HarnessGrok, domain.HarnessKilocode,
		domain.HarnessOMP, domain.HarnessPi, domain.HarnessTau,
		domain.HarnessAmp, domain.HarnessPrimeAgent, domain.HarnessMiniMaxCode:
		conversation = hookSemanticAcceptanceFacts(event, payload)
		if domain.AgentHarness(agent) == domain.HarnessPi {
			conversation.TranscriptPath = hookConversationFacts(domain.HarnessPi, event, payload).TranscriptPath
		}
	}
	// Every agent's turn text feeds the terminal turn history. It never becomes a replay checkpoint.
	history := hookConversationFacts(domain.AgentHarness(agent), event, payload)
	conversation.TurnUserRequest, conversation.FinalAssistantMessage = history.TurnUserRequest, history.FinalAssistantMessage
	if domain.AgentHarness(agent) == domain.HarnessCopilot && event == "stop" && conversation.FinalAssistantMessage == "" {
		// Copilot's stop hook names its event log instead of carrying the answer.
		conversation.FinalAssistantMessage = capHookText(copilot.FinalAssistantMessage(payload), maxHookInteractionLen)
	}
	if domain.AgentHarness(agent) == domain.HarnessMastraCode && event == "stop" && conversation.FinalAssistantMessage == "" {
		// Mastra's TUI Stop hook omits the answer. The daemon reads it from
		// native history; the hook only forwards a reply the payload carries.
		var reply struct {
			AssistantMessage string `json:"assistant_message"`
		}
		if json.Unmarshal(payload, &reply) == nil {
			conversation.FinalAssistantMessage = capHookText(strings.TrimSpace(reply.AssistantMessage), maxHookInteractionLen)
		}
	}
	path := "sessions/" + url.PathEscape(sessionID) + "/activity"
	req := setActivityAPIRequest{
		ObservedAt:                   observedAt,
		Event:                        event,
		ToolName:                     toolName,
		ToolUseID:                    toolUseID,
		SubagentID:                   subagentID,
		RunningSubagentIDs:           runningSubagentIDs,
		AgentSessionID:               agentSessionID,
		LatestUserPrompt:             conversation.LatestUserPrompt,
		LatestAssistantUpdate:        conversation.LatestAssistantUpdate,
		FinalAssistantMessage:        conversation.FinalAssistantMessage,
		TurnUserRequest:              conversation.TurnUserRequest,
		Harness:                      agent,
		ConversationCheckpointOrigin: conversation.CheckpointOrigin,
		CoordinationID:               conversation.CoordinationID,
		ProviderTurnID:               conversation.ProviderTurnID,
		TranscriptPath:               conversation.TranscriptPath,
		AgentCWD:                     agentCWD,
		LaunchID:                     launchID,
		Usage:                        usage,
		PRMayHaveChanged:             prMayHaveChanged,
		CreatedPRs:                   createdPRs,
	}
	if hasActivity {
		req.State = string(state)
	}
	if domain.AgentHarness(agent) == domain.HarnessClaudeCode {
		// Claude exports its process kind to hook children. It lets the daemon
		// tell AO's interactive runtime from a side `claude -p` in the same
		// worktree, which inherits this session's env and launch id (#6454).
		if entrypoint := strings.TrimSpace(os.Getenv("CLAUDE_CODE_ENTRYPOINT")); len(entrypoint) <= maxActivityMetaLen {
			req.Entrypoint = entrypoint
		}
		// Claude names the process running the hook. The daemon drops hooks
		// from a Claude process other than the session's terminal one.
		if pid, err := strconv.Atoi(strings.TrimSpace(os.Getenv("CLAUDE_PID"))); err == nil && pid > 1 {
			req.ProcessID = pid
		}
	}
	if domain.AgentHarness(agent) == domain.HarnessClaudeCode && event == "user-prompt-submit" &&
		launchID != "" && agentSessionID != "" && conversation.CheckpointOrigin != domain.ConversationCheckpointOriginUnknown {
		req.SubmissionID = uuid.NewString()
		output := sessionStartHookOutput{}
		output.HookSpecificOutput.HookEventName = "UserPromptSubmit"
		output.HookSpecificOutput.AdditionalContext = domain.NativeSubmissionContext(req.SubmissionID)
		if err := json.NewEncoder(c.deps.Out).Encode(output); err != nil {
			return fmt.Errorf("emit native submission correlation: %w", err)
		}
	}
	if err := c.postActivityHook(ctx, path, req); err != nil {
		// Surface the failure for diagnosis, but exit 0: a failed activity
		// report must not disrupt the agent.
		c.reportHookFailure(agent, event, sessionID, err)
	}
	return nil
}

// hookSemanticAcceptanceFacts extracts only AO's opaque delivery identity.
// OpenCode and Grok expose accepted prompt text, but ordinary prompt content is
// not part of their durable conversation-checkpoint contract.
func hookSemanticAcceptanceFacts(event string, payload []byte) hookConversationSnapshot {
	if event != "user-prompt-submit" {
		return hookConversationSnapshot{}
	}
	var p struct {
		Prompt string `json:"prompt"`
	}
	if json.Unmarshal(payload, &p) != nil {
		return hookConversationSnapshot{}
	}
	id, ok := domain.CoordinationDeliveryID(p.Prompt)
	if !ok {
		return hookConversationSnapshot{}
	}
	return hookConversationSnapshot{
		CheckpointOrigin: domain.ConversationCheckpointOriginCoordination,
		CoordinationID:   id,
	}
}

func (c *commandContext) postActivityHook(ctx context.Context, path string, req setActivityAPIRequest) error {
	// busy keeps the last ACTIVITY_PROJECTION_BUSY answer. The daemon can take
	// seconds to give it, so a resend may still end on the hook deadline; the
	// busy answer and its request id are then the failure worth logging.
	var busy error
	for attempt := 0; ; attempt++ {
		err := c.postJSON(ctx, path, req, nil)
		if err != nil && busy != nil && ctx.Err() != nil {
			return fmt.Errorf("%w (resend cut off by the hook deadline)", busy)
		}
		var response apiResponseError
		// Only this response guarantees the signal did not commit. Retrying
		// transport errors or generic 503s could duplicate an applied Stop.
		if attempt >= 3 || !errors.As(err, &response) || response.StatusCode != http.StatusServiceUnavailable ||
			response.ErrorBody.Code != "ACTIVITY_PROJECTION_BUSY" {
			return err
		}
		// Keep the busy error, with its request id, instead of starting a
		// resend the hook's deadline would cancel.
		if deadline, ok := ctx.Deadline(); ok && deadline.Sub(c.deps.Now()) < activityBusyRetryDelay+minActivityAttemptBudget {
			return err
		}
		busy = err
		timer := time.NewTimer(activityBusyRetryDelay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("%w (resend cut off by the hook deadline)", busy)
		case <-timer.C:
		}
	}
}

func isCursorPermissionHook(agent, event string) bool {
	if domain.AgentHarness(agent) != domain.HarnessCursor {
		return false
	}
	switch event {
	case "before-shell-execution", "before-mcp-execution":
		return true
	default:
		return false
	}
}

func (c *commandContext) runCursorPermissionHook(ctx context.Context, agent, event, sessionID string, payload []byte) error {
	mode := ports.PermissionMode(strings.TrimSpace(os.Getenv(cursor.EnvPermissionMode)))
	decision := cursor.EvaluatePermission(mode, event, payload)

	launchID := validLaunchID(os.Getenv("AO_RUNTIME_LAUNCH_ID"))
	if launchID == "" {
		launchID = validLaunchID(hookLaunchID(payload))
	}

	path := "sessions/" + url.PathEscape(sessionID) + "/activity"
	req := setActivityAPIRequest{
		State:          string(decision.State),
		Event:          event,
		ToolName:       cursor.HookToolName(event, payload),
		AgentSessionID: hookAgentSessionID(payload),
		LaunchID:       launchID,
	}
	if err := c.postActivityHook(ctx, path, req); err != nil {
		c.reportHookFailure(agent, event, sessionID, err)
		if decision.Permission == "ask" {
			return fmt.Errorf("persist blocked Cursor activity: %w", err)
		}
	}

	out := cursorPermissionHookOutput{Permission: decision.Permission}
	if err := json.NewEncoder(c.deps.Out).Encode(out); err != nil {
		c.reportHookFailure(agent, event, sessionID, fmt.Errorf("write permission response: %w", err))
	}
	return nil
}

func isAgyModernHookEvent(agent, event string) bool {
	if domain.AgentHarness(agent) != domain.HarnessAgy {
		return false
	}
	switch event {
	case "pre-invocation", "post-tool-use", "stop":
		return true
	default:
		return false
	}
}

func (c *commandContext) runReviewHook(ctx context.Context, agent, event, reviewSessionID string) error {
	var payload []byte
	if hookReadsStdin(agent, event) {
		var err error
		payload, err = c.readHookPayload(ctx)
		if err != nil {
			c.reportHookFailure(agent, event, reviewSessionID, fmt.Errorf("read stdin: %w", err))
		}
		select {
		case <-ctx.Done():
			// The hook deadline passed while reading stdin, already logged
			// above: nothing can be delivered in time.
			return nil
		default:
		}
	}
	if domain.AgentHarness(agent) == domain.HarnessClaudeCode && event == "permission-request" {
		// Answered here, so the reviewer never parks in blocked (#4810).
		out := reviewerPermissionDecision(payload, strings.TrimSpace(os.Getenv("AO_REVIEW_WORKER_SESSION_ID")))
		if err := json.NewEncoder(c.deps.Out).Encode(out); err != nil {
			c.reportHookFailure(agent, event, reviewSessionID, fmt.Errorf("write permission response: %w", err))
		}
		return nil
	}
	agentSessionID, droidTaskChild := hookSessionIdentity(agent, reviewSessionID, payload)
	if droidTaskChild {
		return nil
	}
	state, hasActivity := activitydispatch.Derive(agent, event, payload)
	if !hasActivity && agentSessionID == "" {
		return nil
	}
	launchID := validLaunchID(os.Getenv("AO_RUNTIME_LAUNCH_ID"))
	if launchID == "" {
		launchID = validLaunchID(hookLaunchID(payload))
	}
	path := "reviews/" + url.PathEscape(reviewSessionID) + "/activity"
	req := setReviewActivityAPIRequest{
		Event:          event,
		AgentSessionID: agentSessionID,
		LaunchID:       launchID,
	}
	if hasActivity {
		req.State = string(state)
	}
	if err := c.postJSON(ctx, path, req, nil); err != nil {
		c.reportHookFailure(agent, event, reviewSessionID, err)
	}
	return nil
}

// readHookPayload reads the hook's stdin to EOF. Under a hook deadline it stops
// waiting when the deadline expires, so a stdin the agent never closes cannot
// outlast it. The abandoned read ends when the hook process exits. It returns
// ctx's error once ctx is done, even after a complete read, so a caller that
// logs the error and then stops on ctx.Done never drops a hook silently.
func (c *commandContext) readHookPayload(ctx context.Context) ([]byte, error) {
	if _, ok := ctx.Deadline(); !ok {
		payload, err := io.ReadAll(c.deps.In)
		if err == nil {
			err = ctx.Err()
		}
		return payload, err
	}
	type result struct {
		payload []byte
		err     error
	}
	done := make(chan result, 1)
	go func() {
		payload, err := io.ReadAll(c.deps.In)
		done <- result{payload, err}
	}()
	select {
	case r := <-done:
		if r.err == nil {
			r.err = ctx.Err()
		}
		return r.payload, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// Aider's notification callback is synchronous and inherits the interactive
// PTY stdin, but its activity transition carries no payload. Reading stdin
// here would wait for the next user prompt and stall Aider's redraw.
func hookReadsStdin(agent, event string) bool {
	return agent != "aider" || event != "notification"
}

func validLaunchID(value string) string {
	value = strings.TrimSpace(value)
	if !sessionIDPattern.MatchString(value) {
		return ""
	}
	return value
}

// openHandsContextHookOutput is OpenHands' hook result shape: it reads
// additionalContext from the top level and ignores hookSpecificOutput.
type openHandsContextHookOutput struct {
	AdditionalContext string `json:"additionalContext"`
}

func shouldEmitSessionStartContext(agent, event string) bool {
	if agent == "gemini" {
		return event == "user-prompt-submit"
	}
	if agent == string(domain.HarnessOpenHands) {
		// OpenHands ignores SessionStart hook output and has no system-prompt
		// flag; UserPromptSubmit context is appended to each user message.
		return event == "user-prompt-submit"
	}
	if event != "session-start" {
		return false
	}
	switch agent {
	case "agy", "devin", "open-interpreter":
		return true
	default:
		return false
	}
}

func (c *commandContext) emitSessionStartContext(agent, event, sessionID string) {
	dataDir := strings.TrimSpace(os.Getenv("AO_DATA_DIR"))
	if dataDir == "" {
		return
	}
	path := filepath.Join(dataDir, "prompts", sessionID, "system.md")
	data, err := os.ReadFile(path) //nolint:gosec // sessionID is bounded by sessionIDPattern.
	if err != nil {
		c.reportHookFailure(agent, event, sessionID, fmt.Errorf("read system prompt: %w", err))
		return
	}
	prompt := strings.TrimSpace(string(data))
	if prompt == "" {
		return
	}
	var out any
	if agent == string(domain.HarnessOpenHands) {
		out = openHandsContextHookOutput{AdditionalContext: prompt}
	} else {
		var start sessionStartHookOutput
		start.HookSpecificOutput.HookEventName = "SessionStart"
		if agent == "gemini" {
			start.HookSpecificOutput.HookEventName = "BeforeAgent"
		}
		start.HookSpecificOutput.AdditionalContext = prompt
		out = start
	}
	if err := json.NewEncoder(c.deps.Out).Encode(out); err != nil {
		c.reportHookFailure(agent, event, sessionID, fmt.Errorf("write session-start context: %w", err))
	}
}

// reportHookFailure surfaces a hook delivery failure without breaking the
// agent: stderr for the agent's hook runner, plus a best-effort append to
// $AO_DATA_DIR/hooks.log so the failure can be diagnosed after the fact.
func (c *commandContext) reportHookFailure(agent, event, sessionID string, cause error) {
	msg := fmt.Sprintf("ao hooks %s %s: %v", agent, event, cause)
	if !errors.Is(cause, errDaemonNotRunning) {
		_, _ = fmt.Fprintln(c.deps.Err, msg)
	}
	dataDir := strings.TrimSpace(os.Getenv("AO_DATA_DIR"))
	if dataDir == "" {
		return
	}
	line := fmt.Sprintf("%s session=%s %s\n", time.Now().UTC().Format(time.RFC3339), sessionID, msg)
	appendHooksLog(dataDir, line)
}

// noteIgnoredRemoteTarget records an AO_URL that pinToLocalDaemon ignored, so
// an operator debugging a dead activity feed has one place that says so.
//
// hooks.log only, deliberately not stderr: an agent's hook runner swallows
// stderr, and `ao agent-process supervise` shares the user's terminal, where a
// line on every agent launch would be noise.
func noteIgnoredRemoteTarget(command, target string) {
	dataDir := strings.TrimSpace(os.Getenv("AO_DATA_DIR"))
	if dataDir == "" {
		return
	}
	appendHooksLog(dataDir, fmt.Sprintf("%s %s: AO_URL=%s ignored — daemon-local callback, reported to the local daemon\n",
		time.Now().UTC().Format(time.RFC3339), command, target))
}

// appendHooksLog appends one line to the hooks log, truncating first when the
// file has outgrown maxHooksLogBytes. Errors are dropped: this sink is itself
// best-effort and has nowhere better to report.
func appendHooksLog(dataDir, line string) {
	if err := os.MkdirAll(dataDir, 0o750); err != nil {
		return
	}
	path := filepath.Join(dataDir, hooksLogName)
	flags := os.O_APPEND | os.O_CREATE | os.O_WRONLY
	if info, err := os.Stat(path); err == nil && info.Size() > maxHooksLogBytes {
		flags = os.O_TRUNC | os.O_CREATE | os.O_WRONLY
	}
	f, err := os.OpenFile(path, flags, 0o600) //nolint:gosec // path is rooted in AO's own data dir
	if err != nil {
		return
	}
	defer func() { _ = f.Close() }()
	_, _ = f.WriteString(line)
}
