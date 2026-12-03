package agy

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// quotaOK is `agy -p /usage --output-format json` from agy 1.5.21, with the
// group descriptions shortened.
const quotaOK = `{"conversation_id":"","status":"SUCCESS","response":"Gemini Models\tWeekly Limit Remaining\t92%\t2026-12-08T23:45:34Z\nGemini Models\tFive Hour Limit Remaining\t90%\t2026-12-03T04:14:18Z\nClaude and GPT models\tWeekly Limit Remaining\t100%\t1970-01-01T00:00:00Z\nClaude and GPT models\tFive Hour Limit Remaining\t100%\t1970-01-01T00:00:00Z\n","num_turns":0,"command":{"name":"usage","data":{"groups":[
{"name":"Gemini Models","buckets":[
{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.92,"reset_time":"2026-12-08T23:45:34Z"},
{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.9,"reset_time":"2026-12-03T04:14:18Z"}]},
{"name":"Claude and GPT models","buckets":[
{"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},
{"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}]}]}}}`

var quotaNow = time.Date(2026, 12, 2, 23, 0, 0, 0, time.UTC)

// quotaFixture is a fake agy that records how it was run.
type quotaFixture struct {
	auth    *authProbeFixture
	quota   *Quota
	records string
}

// newQuotaFixture installs a signed-in macOS sign-in probe and a fake agy that
// prints version and then runs usageScript for the quota check.
func newQuotaFixture(t *testing.T, version, usageScript string) *quotaFixture {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the fake agy is a shell script")
	}
	auth := newAuthProbeFixture(t)
	auth.keychainHit = true
	auth.install(t)
	records := t.TempDir()
	binary := filepath.Join(t.TempDir(), "agy")
	script := "#!/bin/sh\n" +
		"if [ \"$1\" = --version ]; then echo '" + version + "'; exit 0; fi\n" +
		"echo run >> '" + records + "/runs'\n" +
		"env > '" + records + "/env'\n" +
		"pwd -P > '" + records + "/cwd'\n" +
		"printf '%s\\n' \"$@\" > '" + records + "/args'\n" +
		usageScript + "\n"
	if err := os.WriteFile(binary, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return &quotaFixture{auth: auth, records: records, quota: &Quota{
		Binary: func(context.Context) (string, error) { return binary, nil },
		Dir:    filepath.Join(t.TempDir(), "agy-quota"),
		now:    func() time.Time { return quotaNow },
	}}
}

func printing(stdout string) string {
	return "cat <<'AO_EOF'\n" + stdout + "\nAO_EOF"
}

func (f *quotaFixture) read(t *testing.T) domain.ProviderLimits {
	t.Helper()
	return f.quota.ReadLimits(context.Background())
}

func (f *quotaFixture) record(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.records, name))
	if err != nil {
		return ""
	}
	return string(data)
}

func (f *quotaFixture) runs(t *testing.T) int {
	t.Helper()
	return strings.Count(f.record(t, "runs"), "run")
}

func TestQuotaReportsEveryBucketAsALimitWindow(t *testing.T) {
	got := newQuotaFixture(t, "1.5.21", printing(quotaOK)).read(t)

	if got.State != domain.ProviderLimitsOK || got.Harness != domain.HarnessAgy || got.Problem != "" {
		t.Fatalf("state = %q harness = %q problem = %q", got.State, got.Harness, got.Problem)
	}
	if got.FetchedAt == nil || !got.FetchedAt.Equal(quotaNow) {
		t.Fatalf("fetchedAt = %v", got.FetchedAt)
	}
	want := []struct {
		id, label string
		used      float64
		minutes   int
		resets    string
	}{
		{"gemini-5h", "Gemini · Session (5h)", 10, 300, "2026-12-03T04:14:18Z"},
		{"gemini-weekly", "Gemini · Weekly", 8, 10080, "2026-12-08T23:45:34Z"},
		{"3p-5h", "Claude & GPT · Session (5h)", 0, 300, ""},
		{"3p-weekly", "Claude & GPT · Weekly", 0, 10080, ""},
	}
	if len(got.Windows) != len(want) {
		t.Fatalf("windows = %+v", got.Windows)
	}
	for i, w := range want {
		window := got.Windows[i]
		resets := ""
		if window.ResetsAt != nil {
			resets = window.ResetsAt.UTC().Format(time.RFC3339)
		}
		if window.ID != w.id || window.Label != w.label || window.DurationMinutes != w.minutes || resets != w.resets ||
			window.UsedPercent < w.used-0.001 || window.UsedPercent > w.used+0.001 {
			t.Errorf("window %d = %+v (resets %q), want %+v", i, window, resets, w)
		}
	}
}

func TestQuotaRunsAgyWhereItCannotOpenABrowserOrActAsASession(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "someone-elses-session")
	t.Setenv("AO_DATA_DIR", "/nowhere")
	f := newQuotaFixture(t, "1.5.21", printing(quotaOK))
	f.quota.Env = func(context.Context) map[string]string { return map[string]string{"GEMINI_API_KEY": ""} }
	f.read(t)

	wantArgs := "--log-file\n" + os.DevNull + "\n-p\n/usage\n--output-format\njson\n--print-timeout\n15s\n"
	if got := f.record(t, "args"); got != wantArgs {
		t.Errorf("args = %q, want %q", got, wantArgs)
	}
	env := "\n" + f.record(t, "env")
	if strings.Contains(env, "\nAO_") {
		t.Errorf("the probe inherited AO_ variables")
	}
	// agy treats an SSH session as having no browser, and a stub covers an
	// opener it runs anyway.
	if !strings.Contains(env, "\nSSH_CONNECTION=127.0.0.1") || !strings.Contains(env, "\nSSH_CLIENT=127.0.0.1") {
		t.Errorf("the probe is not marked as an SSH session")
	}
	if !strings.Contains(env, "\nGEMINI_API_KEY=\n") {
		t.Errorf("the caller's overrides did not reach the probe")
	}
	stubs := filepath.Join(f.quota.Dir, "bin")
	if !strings.Contains(env, "\nPATH="+stubs+string(os.PathListSeparator)) {
		t.Errorf("the browser stubs do not lead PATH")
	}
	for _, name := range []string{"open", "xdg-open", "x-www-browser", "www-browser", "wslview", "sensible-browser"} {
		info, err := os.Stat(filepath.Join(stubs, name))
		if err != nil || info.Mode()&0o100 == 0 {
			t.Errorf("stub %s missing or not executable: %v", name, err)
		}
	}
	wantDir, err := filepath.EvalSymlinks(filepath.Join(f.quota.Dir, "work"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(f.record(t, "cwd")); got != wantDir {
		t.Errorf("cwd = %q, want %q", got, wantDir)
	}
}

func TestQuotaNeverRunsACLIThatWouldSendUsageToTheModel(t *testing.T) {
	for _, version := range []string{"1.1.10", "1.0.9", "not a version"} {
		f := newQuotaFixture(t, version, printing(quotaOK))
		if got := f.read(t); got.State != domain.ProviderLimitsUpdateRequired {
			t.Errorf("version %q: state = %q", version, got.State)
		}
		if f.runs(t) != 0 {
			t.Errorf("version %q: the quota command ran", version)
		}
	}
	if got := newQuotaFixture(t, "1.1.11", printing(quotaOK)).read(t); got.State != domain.ProviderLimitsOK {
		t.Errorf("version 1.1.11: state = %q", got.State)
	}
}

// A missing Keychain entry does not prove a signed-out agy: it can hold its
// sign-in in a file. agy itself answers then.
func TestQuotaAsksAgyWhenTheSignInCannotBeConfirmedLocally(t *testing.T) {
	f := newQuotaFixture(t, "1.5.21", printing(quotaOK))
	f.auth.keychainHit = false
	if got := f.read(t); got.State != domain.ProviderLimitsOK || len(got.Windows) != 4 {
		t.Fatalf("file-backed sign-in: %+v", got)
	}
	// Google Cloud hosts sign in from the metadata server, with no file.
	f.auth.env[adcAuthEnv] = "1"
	if got := f.read(t); got.State != domain.ProviderLimitsOK || f.runs(t) != 2 {
		t.Fatalf("credentials without a file: %+v", got)
	}
}

func TestQuotaDoesNotRunWithKnownBrokenCredentials(t *testing.T) {
	f := newQuotaFixture(t, "1.5.21", printing(quotaOK))
	f.auth.env[adcAuthEnv] = "1"
	f.auth.env["GOOGLE_APPLICATION_CREDENTIALS"] = filepath.Join(f.auth.home, "missing.json")
	if got := f.read(t); got.State != domain.ProviderLimitsSignedOut || f.runs(t) != 0 {
		t.Fatalf("%+v after %d runs", got, f.runs(t))
	}
}

func TestQuotaStopsAtTheSignInPromptAndWaitsBeforeAskingAgain(t *testing.T) {
	f := newQuotaFixture(t, "1.5.21", "echo 'Authentication required. Please visit the URL to log in:' >&2\necho '  https://accounts.google.com/o/oauth2/auth?x=1' >&2\nsleep 60")
	start := time.Now()
	got := f.read(t)

	if elapsed := time.Since(start); elapsed > 10*time.Second {
		t.Fatalf("waited %s for a sign-in nobody can finish", elapsed)
	}
	if got.State != domain.ProviderLimitsSignedOut || got.RetryAfter < 30*time.Minute {
		t.Fatalf("state = %q retryAfter = %s", got.State, got.RetryAfter)
	}
	if strings.Contains(got.Problem, "http") {
		t.Errorf("problem carries the sign-in link: %q", got.Problem)
	}
}

func TestQuotaNeverRunsAgainAfterARunThatSpentATurn(t *testing.T) {
	for name, stdout := range map[string]string{
		"turns":        `{"status":"SUCCESS","num_turns":1,"conversation_id":""}`,
		"conversation": `{"status":"SUCCESS","num_turns":0,"conversation_id":"abc"}`,
	} {
		got := newQuotaFixture(t, "1.5.21", printing(stdout)).read(t)
		if got.State != domain.ProviderLimitsUnsupported || !got.Stop || len(got.Windows) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestQuotaReportsAnAPIKeySignInAsHavingNoQuota(t *testing.T) {
	got := newQuotaFixture(t, "1.5.21", "echo 'You are using a Gemini API key, which has no account quota. See usage in AI Studio.' >&2\nexit 2").read(t)
	if got.State != domain.ProviderLimitsAPIKey {
		t.Fatalf("state = %q problem = %q", got.State, got.Problem)
	}
}

func TestQuotaReportsOtherFailuresWithoutLimits(t *testing.T) {
	for name, script := range map[string]string{
		"exit":       "echo 'quota service unavailable' >&2\nexit 1",
		"status":     printing(`{"status":"ERROR","error":"quota service unavailable","num_turns":0}`),
		"not json":   "echo nonsense",
		"other name": printing(`{"status":"SUCCESS","num_turns":0,"command":{"name":"help","data":{}}}`),
	} {
		got := newQuotaFixture(t, "1.5.21", script).read(t)
		if got.State != domain.ProviderLimitsUnavailable || got.Stop || len(got.Windows) != 0 || got.FetchedAt != nil || got.Problem == "" {
			t.Errorf("%s: %+v", name, got)
		}
	}
}

func TestQuotaNeverDrawsAValueAgyDidNotReport(t *testing.T) {
	// A zero remaining_fraction may be left out of the JSON; the text row then
	// settles it. A bucket with no value in either, or one marked disabled, has
	// no bar at all.
	stdout := `{"status":"SUCCESS","num_turns":0,"response":"Gemini Models\tFive Hour Limit Remaining\t0%\t2026-12-03T04:14:18Z\nGemini Models\tWeekly Limit Remaining\tDisabled\t\n","command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[
{"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","reset_time":"2026-12-03T04:14:18Z"},
{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly"},
{"id":"gemini-daily","name":"Daily Limit Remaining","window":"daily","remaining_fraction":0,"disabled":true}]}]}}}`
	got := newQuotaFixture(t, "1.5.21", printing(stdout)).read(t)

	if got.State != domain.ProviderLimitsOK || len(got.Windows) != 1 {
		t.Fatalf("%+v", got)
	}
	if got.Windows[0].ID != "gemini-5h" || got.Windows[0].UsedPercent != 100 {
		t.Fatalf("window = %+v", got.Windows[0])
	}
}

func TestQuotaWithoutAgyOrOnWindowsRunsNothing(t *testing.T) {
	f := newQuotaFixture(t, "1.5.21", printing(quotaOK))
	f.auth.goos = "windows"
	authGOOS = "windows"
	if got := f.read(t); got.State != domain.ProviderLimitsUnsupported || got.Stop {
		t.Errorf("windows: %+v", got)
	}
	if f.runs(t) != 0 {
		t.Errorf("windows: the quota command ran")
	}
	authGOOS = "darwin"
	f.quota.Binary = func(context.Context) (string, error) { return "", ports.ErrAgentBinaryNotFound }
	if got := f.read(t); got.State != domain.ProviderLimitsNotInstalled {
		t.Errorf("not installed: %+v", got)
	}
}

func TestQuotaShowsAnExhaustedBucketAsFullUntilItsReset(t *testing.T) {
	stdout := `{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Gemini Models","buckets":[
{"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0,"reset_time":"2026-12-08T23:45:34Z"}]}]}}}`
	got := newQuotaFixture(t, "1.5.21", printing(stdout)).read(t)

	if got.State != domain.ProviderLimitsOK || len(got.Windows) != 1 {
		t.Fatalf("%+v", got)
	}
	window := got.Windows[0]
	if window.UsedPercent != 100 || window.ResetsAt == nil || !window.ResetsAt.Equal(time.Date(2026, 12, 8, 23, 45, 34, 0, time.UTC)) {
		t.Fatalf("window = %+v", window)
	}
}

// No enterprise report has been captured, so nothing is assumed about its names.
func TestQuotaKeepsTheNamesOfBucketsItDoesNotKnow(t *testing.T) {
	stdout := `{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{"groups":[{"name":"Enterprise pool","buckets":[
{"id":"org-monthly","name":"Monthly Spend","window":"monthly","remaining_fraction":0.25}]}]}}}`
	got := newQuotaFixture(t, "1.5.21", printing(stdout)).read(t)

	want := domain.AgentAccountLimitWindow{ID: "org-monthly", Label: "Enterprise pool · Monthly Spend", UsedPercent: 75}
	if got.State != domain.ProviderLimitsOK || len(got.Windows) != 1 || got.Windows[0] != want {
		t.Fatalf("%+v", got)
	}
}

func TestQuotaWithNoBucketsReportsNoWindows(t *testing.T) {
	got := newQuotaFixture(t, "1.5.21", printing(`{"status":"SUCCESS","num_turns":0,"command":{"name":"usage","data":{}}}`)).read(t)

	if got.State != domain.ProviderLimitsOK || got.Windows == nil || len(got.Windows) != 0 {
		t.Fatalf("%+v", got)
	}
}

func TestQuotaRunsForAnApplicationDefaultCredentialsSignIn(t *testing.T) {
	f := newQuotaFixture(t, "1.5.21", printing(quotaOK))
	f.auth.keychainHit = false
	f.auth.env[adcAuthEnv] = "1"
	writeGcloudADC(t, f.auth.home)

	if got := f.read(t); got.State != domain.ProviderLimitsOK || f.runs(t) != 1 {
		t.Fatalf("%+v", got)
	}
}
