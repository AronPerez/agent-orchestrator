package swarm

import (
	"cmp"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

// These read a stored failure as the app's swarm-failure.ts does, and
// testdata/failure_lines.json holds both to the same words. A change to one is a
// change to the other.
var (
	// A worker is named by its session, one that never started by its queued task.
	workerFailed   = regexp.MustCompile(`^(worker|backlog task) (\S+) failed: ([\s\S]+)$`)
	failureCode    = regexp.MustCompile(` \((?:auth_required|provider_key_missing|model_unavailable)\)$`)
	stalledPrompt  = regexp.MustCompile(`^ACP session/prompt: \{.*"message":"provider stopped responding: no ACP output for (\d+)m0s(?: and no answer to the cancel)?; failing the stalled prompt"`)
	signInRefused  = regexp.MustCompile(`^chat driver requires authentication\b[\s\S]* \(auth_required\)$`)
	settingRefused = regexp.MustCompile(`^The agent refused the (effort|model|permission) setting "([^\n]*)"\. Choose another one in the chat's settings,`)
	neverStarted   = regexp.MustCompile(`^Launch did not complete; not retried, .* Cause: ([\s\S]+)$`)
	protocolError  = regexp.MustCompile(`^ACP [\w/]+: \{`)
	// machineText is text for a developer: the service's and the protocol's own
	// words, JSON, the id of a session, a turn or an event, or a code.
	machineText = regexp.MustCompile(`\bACP\b|\bchat driver requires authentication\b|^session failed to start:` +
		`|^(?i:Parse error|Invalid (?:request|params)|Method not found)\b` +
		`|\{\s*"` +
		`|(?i:\bsession [\w-]+-\d+\b|\b[\da-f]{8}-[\da-f]{4}-|\b[\da-f]{16,}\b)` +
		`|(?i:\b[a-z]+_\w+|-32\d{3}\b|\b(?:error|status|code|HTTP):? \d+|\([45]\d\d\))`)
	// sentence starts as one does, with more than one word where words have capitals.
	sentence = regexp.MustCompile(`^(?:\p{Lu}\S* |\p{Lo})[^\n]+`)
	// serviceWords are the failures the service words itself for people.
	serviceWords = regexp.MustCompile(`^(?:the (?:agent(?:'s turn)?|task|team request)|a queued worker) `)
	sentenceEnd  = regexp.MustCompile(`[.!?…]$`)
	nodeNoise    = regexp.MustCompile("^\\(node:\\d+\\)|^\\(Use `node --trace-")
	cancelled    = regexp.MustCompile(`(?i)^request cancell?ed$`)
	idBoundary   = regexp.MustCompile(`[^\w-]+`)
)

// plainFailure is a failure in plain words: after the name of the worker it
// failed on, and without one.
type plainFailure struct {
	named, bare string
	// own says bare is the error's own sentence, not one about a worker.
	own bool
}

// failureLine is why a swarm failed in plain words, naming the worker it failed
// on, or nothing when the stored reason has none.
func failureLine(swarm domain.Swarm) string {
	match := workerFailed.FindStringSubmatch(swarm.Reason)
	if match == nil {
		if failure := readFailure(swarm.Reason, false, swarm.Workers); failure.own {
			return failure.bare
		}
		return ""
	}
	refused, id := match[1] == "backlog task", match[2]
	failure := readFailure(match[3], refused, swarm.Workers)
	at := slices.IndexFunc(swarm.Workers, func(worker domain.SwarmWorker) bool {
		if refused {
			return string(worker.BacklogTaskID) == id
		}
		return string(worker.SessionID) == id
	})
	if failure.named == "" || at < 0 {
		return failure.bare
	}
	worker := swarm.Workers[at]
	// The service names a worker by its id when it has no better name.
	if worker.Name == "" || worker.Name == string(worker.SessionID) {
		return failure.bare
	}
	return worker.Name + ": " + failure.named
}

// readFailure is what a stored failure says, empty for text only a developer
// can use. refused is a start that was refused, whose cause need not be a
// sentence.
func readFailure(stored string, refused bool, workers []domain.SwarmWorker) plainFailure {
	stored = strings.TrimSpace(stored)
	if signInRefused.MatchString(stored) {
		return plainFailure{named: "sign-in refused. Open its chat to log in.", bare: "Sign-in refused. Open its chat to log in."}
	}
	text := failureCode.ReplaceAllString(stored, "")
	if match := stalledPrompt.FindStringSubmatch(text); match != nil {
		minutes := match[1] + " minutes"
		if match[1] == "1" {
			minutes = "1 minute"
		}
		return plainFailure{
			named: fmt.Sprintf("stopped responding. Nothing came from it for %s.", minutes),
			bare:  fmt.Sprintf("Stopped responding: nothing from it for %s.", minutes),
		}
	}
	if match := settingRefused.FindStringSubmatch(text); match != nil {
		return plainFailure{
			named: fmt.Sprintf("the agent refused the %s setting “%s”.", match[1], match[2]),
			bare:  fmt.Sprintf("The agent refused the %s setting “%s”. Choose another one in its chat.", match[1], match[2]),
		}
	}
	if protocolError.MatchString(text) {
		text = protocolSentence(text)
	}
	if text == "" || machineText.MatchString(text) || holdsWorkerID(text, workers) {
		return plainFailure{}
	}
	if match := neverStarted.FindStringSubmatch(text); match != nil {
		cause := ended(match[1])
		return plainFailure{named: "didn't start. " + cause, bare: cause + " Not retried: it may already have its task."}
	}
	if refused {
		return plainFailure{named: "didn't start. " + ended(text), bare: text}
	}
	if !sentence.MatchString(text) && !serviceWords.MatchString(text) {
		return plainFailure{}
	}
	return plainFailure{named: text, bare: text, own: true}
}

func ended(text string) string {
	if sentenceEnd.MatchString(text) {
		return text
	}
	return text + "."
}

// holdsWorkerID reports an id of one of these workers in text.
func holdsWorkerID(text string, workers []domain.SwarmWorker) bool {
	return slices.ContainsFunc(idBoundary.Split(text, -1), func(word string) bool {
		return word != "" && slices.ContainsFunc(workers, func(worker domain.SwarmWorker) bool {
			return word == string(worker.SessionID) || word == string(worker.BacklogTaskID)
		})
	})
}

// protocolSentence is the one sentence in an agent's protocol error, as the
// app's formatTurnFailure finds it, or nothing.
func protocolSentence(text string) string {
	_, text, _ = strings.Cut(text, ": ")
	decoder := json.NewDecoder(strings.NewReader(text))
	var reply map[string]any
	if decoder.Decode(&reply) != nil {
		return ""
	}
	said := func(from map[string]any, field string) string {
		value, _ := from[field].(string)
		return strings.TrimSpace(value)
	}
	data, _ := reply["data"].(map[string]any)
	message, code := said(reply, "message"), reply["code"]
	if code == -32800.0 || cancelled.MatchString(message) ||
		code == -32603.0 && len(data) == 1 && strings.Contains(strings.ToLower(said(data, "error")), "context canceled") {
		return ""
	}
	message = strings.TrimSpace(strings.TrimPrefix(message, "Internal error:"))
	if message == "Internal error" || message == "Request failed" {
		message = ""
	}
	message = cmp.Or(message, said(data, "details"), said(data, "message"), said(data, "error"))
	if message == "" {
		var lines []string
		for line := range strings.Lines(strings.TrimPrefix(strings.TrimSpace(text[decoder.InputOffset():]), ":")) {
			if line = strings.TrimSpace(line); line != "" && !nodeNoise.MatchString(line) {
				lines = append(lines, line)
			}
		}
		message = strings.TrimSpace(strings.TrimSuffix(strings.Join(lines, "\n"), ":"))
	}
	if strings.Contains(message, "\n") || !sentence.MatchString(message) {
		return ""
	}
	return message
}
