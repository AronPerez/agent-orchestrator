package agy

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	aoprocess "github.com/aoagents/agent-orchestrator/backend/internal/process"
	"github.com/aoagents/agent-orchestrator/backend/internal/providerkeys"
)

// minimumQuotaVersion is the first agy that answers `-p /usage` itself. An
// older one sends it to the model as a prompt, which spends quota.
var minimumQuotaVersion = [3]int{1, 1, 11}

const (
	// A signed-in check answers in a few seconds.
	quotaTimeout      = 20 * time.Second
	quotaPrintTimeout = "15s"
	// agy prints this when its saved sign-in does not work, then waits a
	// minute for a browser sign-in that nobody here can finish.
	quotaSignInPrompt = "Authentication required"
	quotaSignInRetry  = 30 * time.Minute
	quotaStderrLimit  = 8 << 10
)

// browserOpeners are the commands a CLI opens a link with on macOS and Linux.
var browserOpeners = []string{"open", "xdg-open", "x-www-browser", "www-browser", "wslview", "sensible-browser"}

// Quota reads the usage limits of Agy's sign-in from Agy's own `/usage`
// command, which answers without a model turn. AO never reads the token.
type Quota struct {
	Binary func(context.Context) (string, error)
	// Dir is an AO-owned folder for the empty working directory and the
	// browser stubs of a check.
	Dir string
	// Env returns variables to override for the check, as for any other agy
	// work done outside a session.
	Env func(context.Context) map[string]string
	now func() time.Time
}

// quotaOutput is `agy -p /usage --output-format json`.
type quotaOutput struct {
	ConversationID string `json:"conversation_id"`
	Status         string `json:"status"`
	Response       string `json:"response"`
	Error          string `json:"error"`
	NumTurns       int    `json:"num_turns"`
	Command        struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Name    string        `json:"name"`
				Buckets []quotaBucket `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

type quotaBucket struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Window    string   `json:"window"`
	Remaining *float64 `json:"remaining_fraction"`
	ResetTime string   `json:"reset_time"`
	Disabled  bool     `json:"disabled"`
}

// ReadLimits asks Agy for its sign-in's quota. It never lets Agy start a
// browser sign-in or send a prompt to a model.
func (q *Quota) ReadLimits(ctx context.Context) domain.ProviderLimits {
	// The browser is suppressed by an SSH-session marker and PATH stubs;
	// neither is known to stop Agy's browser on Windows.
	if authGOOS == "windows" {
		return quotaState(domain.ProviderLimitsUnsupported, "")
	}
	binary, err := q.Binary(ctx)
	if errors.Is(err, ports.ErrAgentBinaryNotFound) {
		return quotaState(domain.ProviderLimitsNotInstalled, "")
	}
	if err != nil {
		return quotaState(domain.ProviderLimitsUnavailable, err.Error())
	}
	version, err := CLIVersion(ctx, binary)
	if err != nil {
		return quotaState(domain.ProviderLimitsUnavailable, err.Error())
	}
	if !versionAtLeast(version, minimumQuotaVersion) {
		return quotaState(domain.ProviderLimitsUpdateRequired, "")
	}
	// Only credentials known to be broken skip the check. A missing Keychain
	// entry does not prove a signed-out agy (it can keep its sign-in in a file,
	// or take it from a Google Cloud host), and the check cannot open a
	// browser, so agy answers for itself.
	status, err := localAuthStatus(ctx, binary)
	if err != nil {
		return quotaState(domain.ProviderLimitsUnavailable, err.Error())
	}
	if status == ports.AgentAuthStatusUnauthorized {
		return quotaState(domain.ProviderLimitsSignedOut, "")
	}
	return q.run(ctx, binary)
}

func (q *Quota) run(ctx context.Context, binary string) domain.ProviderLimits {
	work, stubs, err := q.prepare()
	if err != nil {
		return quotaState(domain.ProviderLimitsUnavailable, err.Error())
	}
	var overrides map[string]string
	if q.Env != nil {
		overrides = q.Env(ctx)
	}
	ctx, cancel := context.WithTimeout(ctx, quotaTimeout)
	defer cancel()
	cmd := aoprocess.CommandContext(ctx, binary, "--log-file", os.DevNull, "-p", "/usage", "--output-format", "json", "--print-timeout", quotaPrintTimeout)
	aoprocess.ConfigureTreeCancellation(cmd)
	cmd.WaitDelay = time.Second
	cmd.Dir = work
	cmd.Env = quotaEnv(stubs, overrides)
	var stdout bytes.Buffer
	stderr := &signInWatch{found: cancel}
	cmd.Stdout, cmd.Stderr = &stdout, stderr
	runErr := cmd.Run()

	var out quotaOutput
	parseErr := json.Unmarshal(bytes.TrimSpace(stdout.Bytes()), &out)
	// Checked first: a run that reached a model must never be repeated.
	if out.NumTurns > 0 || out.ConversationID != "" {
		limits := quotaState(domain.ProviderLimitsUnsupported, "agy ran /usage as a prompt")
		limits.Stop = true
		return limits
	}
	if stderr.prompted {
		limits := quotaState(domain.ProviderLimitsSignedOut, "")
		limits.RetryAfter = quotaSignInRetry
		return limits
	}
	message := stderr.text()
	var exit *exec.ExitError
	if errors.As(runErr, &exit) && exit.ExitCode() == 2 && (strings.Contains(message, "API key") || strings.Contains(message, "AI Studio")) {
		return quotaState(domain.ProviderLimitsAPIKey, "")
	}
	switch {
	case ctx.Err() != nil:
		return quotaState(domain.ProviderLimitsUnavailable, ctx.Err().Error())
	case parseErr == nil && out.Error != "":
		return quotaState(domain.ProviderLimitsUnavailable, out.Error)
	case runErr != nil:
		return quotaState(domain.ProviderLimitsUnavailable, firstLine(message, runErr.Error()))
	case parseErr != nil:
		return quotaState(domain.ProviderLimitsUnavailable, "agy returned an unreadable usage report")
	case out.Status != "SUCCESS" || out.Command.Name != "usage":
		return quotaState(domain.ProviderLimitsUnavailable, "agy did not return a usage report")
	}
	now := time.Now
	if q.now != nil {
		now = q.now
	}
	at := now().UTC()
	limits := quotaState(domain.ProviderLimitsOK, "")
	limits.Windows, limits.FetchedAt = quotaWindows(out, at), &at
	return limits
}

// prepare makes the empty working folder and the stubs that take the place of
// every command that would open a browser.
func (q *Quota) prepare() (work, stubs string, err error) {
	work, stubs = filepath.Join(q.Dir, "work"), filepath.Join(q.Dir, "bin")
	for _, dir := range []string{work, stubs} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", "", errors.Errorf("prepare agy quota folder: %w", err)
		}
	}
	for _, name := range browserOpeners {
		path := filepath.Join(stubs, name)
		if err := os.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil { //nolint:gosec // must be executable.
			return "", "", errors.Errorf("prepare agy quota folder: %w", err)
		}
	}
	return work, stubs, nil
}

// quotaEnv is the daemon's environment without AO's session variables, so the
// CLI's hooks cannot act as a session, and marked as an SSH session, which
// makes agy print a sign-in link instead of opening a browser. agy still uses
// an unlocked Keychain sign-in there.
func quotaEnv(stubs string, overrides map[string]string) []string {
	env := slices.DeleteFunc(os.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "AO_") })
	set := map[string]string{
		"SSH_CONNECTION": "127.0.0.1 1 127.0.0.1 22",
		"SSH_CLIENT":     "127.0.0.1 1 22",
		"PATH":           stubs + string(os.PathListSeparator) + os.Getenv("PATH"),
	}
	for name, value := range overrides {
		if _, reserved := set[name]; !reserved {
			set[name] = value
		}
	}
	return providerkeys.EnvList(env, set)
}

// quotaWindows turns each reported bucket into a limit window, in each group's
// shortest-window-first order. A bucket without a value is left out: an unknown
// limit is never drawn as empty or full.
func quotaWindows(out quotaOutput, now time.Time) []domain.AgentAccountLimitWindow {
	// Agy reports a short and a long window per group.
	windows := make([]domain.AgentAccountLimitWindow, 0, 2*len(out.Command.Data.Groups))
	for _, group := range out.Command.Data.Groups {
		var members []domain.AgentAccountLimitWindow
		for _, bucket := range group.Buckets {
			used, ok := quotaUsed(bucket, group.Name, out.Response)
			if !ok || bucket.Disabled {
				continue
			}
			window := domain.AgentAccountLimitWindow{ID: bucket.ID, UsedPercent: used}
			name := bucket.Name
			switch bucket.Window {
			case "5h":
				name, window.DurationMinutes = "Session (5h)", 5*60
			case "weekly":
				name, window.DurationMinutes = "Weekly", 7*24*60
			}
			window.Label = quotaGroupName(bucket.ID, group.Name) + " · " + name
			// An untouched bucket reports a reset at the Unix epoch.
			if reset, err := time.Parse(time.RFC3339, bucket.ResetTime); err == nil && reset.After(now) {
				window.ResetsAt = &reset
			}
			members = append(members, window)
		}
		slices.SortStableFunc(members, func(a, b domain.AgentAccountLimitWindow) int { return a.DurationMinutes - b.DurationMinutes })
		windows = append(windows, members...)
	}
	return windows
}

func quotaGroupName(bucketID, group string) string {
	switch {
	case strings.HasPrefix(bucketID, "gemini-"):
		return "Gemini"
	case strings.HasPrefix(bucketID, "3p-"):
		return "Claude & GPT"
	}
	return group
}

var quotaPercent = regexp.MustCompile(`^(\d+(?:\.\d+)?)%$`)

// quotaUsed is the consumed share of a bucket. JSON may leave out a remaining
// fraction of zero, so the report's own text row (group, bucket, percent
// remaining, reset) settles a missing one.
func quotaUsed(bucket quotaBucket, group, response string) (float64, bool) {
	if bucket.Remaining != nil {
		return min(max((1-*bucket.Remaining)*100, 0), 100), true
	}
	for _, line := range strings.Split(response, "\n") {
		fields := strings.Split(line, "\t")
		if len(fields) < 3 || fields[0] != group || fields[1] != bucket.Name {
			continue
		}
		if match := quotaPercent.FindStringSubmatch(strings.TrimSpace(fields[2])); match != nil {
			remaining, err := strconv.ParseFloat(match[1], 64)
			return min(max(100-remaining, 0), 100), err == nil
		}
	}
	return 0, false
}

func quotaState(state domain.ProviderLimitsState, problem string) domain.ProviderLimits {
	return domain.ProviderLimits{Harness: domain.HarnessAgy, State: state, Problem: problem, Windows: []domain.AgentAccountLimitWindow{}}
}

// firstLine is the first non-empty line of message, or fallback.
func firstLine(message, fallback string) string {
	for _, line := range strings.Split(message, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return fallback
}

// signInWatch keeps the start of stderr and reports agy's sign-in prompt as
// soon as it is printed. exec copies stderr on one goroutine, and the fields
// are read only after Wait.
type signInWatch struct {
	buf      bytes.Buffer
	found    func()
	prompted bool
}

func (w *signInWatch) Write(p []byte) (int, error) {
	if room := quotaStderrLimit - w.buf.Len(); room > 0 {
		w.buf.Write(p[:min(room, len(p))])
	}
	if !w.prompted && bytes.Contains(w.buf.Bytes(), []byte(quotaSignInPrompt)) {
		w.prompted = true
		w.found()
	}
	return len(p), nil
}

func (w *signInWatch) text() string { return w.buf.String() }
