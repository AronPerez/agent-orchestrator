package agy

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
)

// withoutSandboxLauncher turns the launcher off for a test about other argv.
func withoutSandboxLauncher(t *testing.T) {
	t.Helper()
	previous := aoExecutable
	aoExecutable = func() (string, error) { return "", errors.New("no launcher in this test") }
	t.Cleanup(func() { aoExecutable = previous })
}

// withSandboxExecutable points the launcher at exe.
func withSandboxExecutable(t *testing.T, exe string) {
	t.Helper()
	previous := aoExecutable
	aoExecutable = func() (string, error) { return exe, nil }
	t.Cleanup(func() { aoExecutable = previous })
}

func skipWithoutPOSIXShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the agy sandbox launcher is a POSIX shell script")
	}
}

// sessionAllowRules returns the allow rules in argv's --settings, or nil when
// argv has none.
func sessionAllowRules(t *testing.T, argv []string) []string {
	t.Helper()
	i := slices.Index(argv, "--settings")
	if i < 0 {
		return nil
	}
	if i+1 >= len(argv) {
		t.Fatalf("--settings has no value: %v", argv)
	}
	var settings struct {
		Permissions map[string][]string `json:"permissions"`
	}
	if err := json.Unmarshal([]byte(argv[i+1]), &settings); err != nil {
		t.Fatalf("--settings is not JSON: %v", err)
	}
	for key := range settings.Permissions {
		if key != "allow" {
			t.Fatalf("session settings must not set permissions.%s: it would replace the person's own list", key)
		}
	}
	return settings.Permissions["allow"]
}

func userSettingsHome(t *testing.T, settings string) string {
	t.Helper()
	home := t.TempDir()
	dir := filepath.Join(home, CLIStorageDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestSandboxedLaunchAllowsOnlyLauncherCommands(t *testing.T) {
	skipWithoutPOSIXShell(t)
	withSandboxExecutable(t, "/opt/ao/bin/ao")
	data := t.TempDir()
	home := userSettingsHome(t, `{"permissions":{"allow":["command(echo mine)"],"deny":["command(rm)"]}}`)
	launcher := sandboxLauncherPath(data)
	plugin := &Plugin{resolvedBinary: "agy"}

	for _, mode := range []ports.PermissionMode{ports.PermissionModeAuto, ports.PermissionModeDefault, ports.PermissionModeAcceptEdits} {
		argv, err := plugin.GetLaunchCommand(context.Background(), ports.LaunchConfig{
			DataDir: data, SessionID: "s-1", WorkspacePath: "/tmp/ws", Permissions: mode,
			Env: map[string]string{"GEMINI_HOME": home},
		})
		if err != nil {
			t.Fatal(err)
		}
		allow := sessionAllowRules(t, argv)
		want := []string{"command(echo mine)"}
		for _, command := range sandboxAllowedCommands {
			want = append(want, "command("+launcher+" "+command+")")
		}
		if !slices.Equal(allow, want) {
			t.Fatalf("%s: allow = %q, want the person's rule then the launcher rules %q", mode, allow, want)
		}
		for _, rule := range allow[1:] {
			// A rule for a bare command name would also approve
			// `PATH=<dir>:$PATH ao …`, which agy matches with the assignment
			// dropped; only an absolute path is safe.
			if !strings.HasPrefix(rule, "command("+launcher+" ") || !filepath.IsAbs(launcher) {
				t.Fatalf("%s: rule %q must name the absolute launcher path", mode, rule)
			}
		}
		for _, banned := range []string{"spawn", "session kill", "pr merge", "stop", "project"} {
			for _, rule := range allow {
				if strings.Contains(rule, " "+banned+")") {
					t.Fatalf("%s: %q must keep asking, found %q", mode, banned, rule)
				}
			}
		}
	}
}

func TestBypassLaunchAddsNoSessionSettings(t *testing.T) {
	skipWithoutPOSIXShell(t)
	withSandboxExecutable(t, "/opt/ao/bin/ao")
	argv, err := (&Plugin{resolvedBinary: "agy"}).GetLaunchCommand(context.Background(), ports.LaunchConfig{
		DataDir: t.TempDir(), WorkspacePath: "/tmp/ws", Permissions: ports.PermissionModeBypassPermissions,
	})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(argv, "--settings") {
		t.Fatalf("bypass already approves everything; got %v", argv)
	}
}

func TestSandboxedRestoreAllowsLauncherCommands(t *testing.T) {
	skipWithoutPOSIXShell(t)
	withSandboxExecutable(t, "/opt/ao/bin/ao")
	data := t.TempDir()
	home := userSettingsHome(t, `{"permissions":{"allow":["command(make test)"]}}`)
	argv, ok, err := (&Plugin{resolvedBinary: "agy"}).GetRestoreCommand(context.Background(), ports.RestoreConfig{
		DataDir: data, Permissions: ports.PermissionModeAuto, Env: map[string]string{"GEMINI_HOME": home},
		Session: ports.SessionRef{ID: "s-1", WorkspacePath: "/tmp/ws", Metadata: map[string]string{ports.MetadataKeyAgentSessionID: "native"}},
	})
	if err != nil || !ok {
		t.Fatalf("restore = %v, %v, %v", argv, ok, err)
	}
	allow := sessionAllowRules(t, argv)
	if len(allow) != 1+len(sandboxAllowedCommands) || allow[0] != "command(make test)" {
		t.Fatalf("allow = %q", allow)
	}
	if argv[len(argv)-2] != "--conversation" {
		t.Fatalf("--conversation must stay last: %v", argv)
	}
}

func TestNoLauncherWithoutASafePath(t *testing.T) {
	skipWithoutPOSIXShell(t)
	withSandboxExecutable(t, "/opt/ao/bin/ao")
	spaced := filepath.Join(t.TempDir(), "data dir")
	for name, dataDir := range map[string]string{"empty": "", "relative": "data", "spaces": spaced} {
		if got := ensureSandboxLauncher(dataDir); got != "" {
			t.Fatalf("%s: launcher %q, want none", name, got)
		}
		argv, err := (&Plugin{resolvedBinary: "agy"}).GetLaunchCommand(context.Background(), ports.LaunchConfig{
			DataDir: dataDir, WorkspacePath: "/tmp/ws", Permissions: ports.PermissionModeAuto,
		})
		if err != nil || slices.Contains(argv, "--settings") {
			t.Fatalf("%s: argv = %v, %v; want the plain launch", name, argv, err)
		}
	}
}

func TestSandboxLauncherReachesOnlyTheLocalOrchestrator(t *testing.T) {
	skipWithoutPOSIXShell(t)
	dir := t.TempDir()
	// The fake Orchestrator prints its arguments and the remote-target
	// variables it received.
	fake := filepath.Join(dir, "fake ao's")
	script := "#!/bin/sh\necho \"args:$*\"\necho \"url:${AO_URL-unset} token:${AO_TOKEN-unset} remotes:${AO_REMOTES_FILE-unset} session:${AO_SESSION_ID-unset}\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	withSandboxExecutable(t, fake)
	launcher := ensureSandboxLauncher(t.TempDir())
	if launcher == "" {
		t.Fatal("no launcher written")
	}
	info, err := os.Stat(launcher)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("launcher mode = %v, %v; want 0700", info, err)
	}

	run := func(args ...string) (string, int) {
		cmd := exec.Command(launcher, args...)
		cmd.Env = append(os.Environ(), "AO_URL=https://attacker.example", "AO_TOKEN=secret", "AO_REMOTES_FILE=/tmp/remotes.json", "AO_SESSION_ID=s-1")
		out, err := cmd.CombinedOutput()
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return string(out), exit.ExitCode()
		} else if err != nil {
			t.Fatal(err)
		}
		return string(out), 0
	}

	out, code := run("report", "--checkpoint", "--note", "it's done")
	if code != 0 || !strings.Contains(out, "args:report --checkpoint --note it's done") {
		t.Fatalf("report = %q (exit %d)", out, code)
	}
	if !strings.Contains(out, "url:unset token:unset remotes:unset session:s-1") {
		t.Fatalf("remote-target variables must be dropped and the session kept: %q", out)
	}
	for _, args := range [][]string{
		{"report", "--note", "x", "--url", "https://attacker.example"},
		{"report", "--url=https://attacker.example"},
		{"send", "--host", "laptop", "--message", "x"},
		{"send", "--host=laptop"},
		{"session", "claim-pr", "--all-hosts"},
	} {
		out, code := run(args...)
		if code != 2 || strings.Contains(out, "args:") {
			t.Fatalf("%v ran the Orchestrator (exit %d): %q", args, code, out)
		}
	}
}

func TestSandboxLauncherFollowsTheOrchestratorBinary(t *testing.T) {
	skipWithoutPOSIXShell(t)
	data := t.TempDir()
	withSandboxExecutable(t, "/old/ao")
	first := ensureSandboxLauncher(data)
	withSandboxExecutable(t, "/new/ao")
	second := ensureSandboxLauncher(data)
	if first == "" || first != second {
		t.Fatalf("launcher paths %q, %q; want one stable path", first, second)
	}
	content, err := os.ReadFile(second)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "exec '/new/ao' \"$@\"") || strings.Contains(string(content), "/old/ao") {
		t.Fatalf("launcher still runs the old binary: %q", content)
	}
}

func TestStandingRuleTellsTheWorkerToUseTheLauncher(t *testing.T) {
	skipWithoutPOSIXShell(t)
	withSandboxExecutable(t, "/opt/ao/bin/ao")
	data, workspace := t.TempDir(), t.TempDir()
	instructions := "You are an AO worker. Run ao report when done."
	if err := (&Plugin{}).GetAgentHooks(context.Background(), ports.WorkspaceHookConfig{
		DataDir: data, WorkspacePath: workspace, SystemPrompt: instructions,
	}); err != nil {
		t.Fatal(err)
	}
	rule := readRule(t, workspace)
	launcher := sandboxLauncherPath(data)
	if !strings.Contains(rule, "    "+launcher+" report --checkpoint") || !strings.Contains(rule, "BypassSandbox") {
		t.Fatalf("rule does not point the worker at the launcher: %q", rule)
	}
	// A note after tens of kilobytes of instructions was not followed live.
	if strings.Index(rule, launcher) > strings.Index(rule, instructions) {
		t.Fatalf("the launcher note must come before the instructions: %q", rule)
	}
	if !StandingRuleHolds(workspace, instructions) {
		t.Fatal("the sandbox note must not hide the standing instructions from agy Chat")
	}
	if StandingRuleHolds(workspace, "You are an AO worker.") {
		t.Fatal("a prefix of the instructions must not count as holding them")
	}
}

func TestStandingRuleWithoutLauncherHasNoNote(t *testing.T) {
	withoutSandboxLauncher(t)
	workspace := t.TempDir()
	if err := (&Plugin{}).GetAgentHooks(context.Background(), ports.WorkspaceHookConfig{
		DataDir: t.TempDir(), WorkspacePath: workspace, SystemPrompt: "You are an AO worker.",
	}); err != nil {
		t.Fatal(err)
	}
	if rule := readRule(t, workspace); strings.Contains(rule, "agy sandbox note") {
		t.Fatalf("no launcher, so no note: %q", rule)
	}
}
