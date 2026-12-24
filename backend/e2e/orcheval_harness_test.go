//go:build !windows

package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Orchestrator rule tests ("orcheval").
//
// Each scenario puts a throwaway daemon in a state where an orchestrator has to
// apply one of its rules, lets an orchestrator act, and grades the result from
// daemon state: the decision ledger, the session list, a stand-in gh's log, a
// fixture remote and the files the scenario owns. The orchestrator is either a
// scripted actor running fixed `ao` commands as the orchestrator session (no
// model, no cost) or a real agent named by AO_ORCH_EVAL_AGENT. The scripted runs
// prove the graders: per scenario one script follows the rule and must pass,
// and one breaks it and must fail.
//
//	AO_ORCH_EVAL=1 go test ./e2e/ -run TestOrchEval -v -timeout 30m
//
// The daemon under test gets an environment built from nothing: its own data
// dir, run file and port, and a PATH whose only ao is the one this test built.
// Scripted runs also get a temporary HOME, so every ~/.ao default resolves
// inside the run's own folder, and stand-ins for the keychain tool and for every
// agent program installed on the machine, so no real agent runs. A real agent
// keeps the caller's HOME so its own sign-in works. Workers run a stand-in agent
// script that records its environment, and every run checks those records and
// the daemon's identity before grading.

const (
	orchEvalGateEnv        = "AO_ORCH_EVAL"
	orchEvalAgentEnv       = "AO_ORCH_EVAL_AGENT"
	orchEvalAgentPathEnv   = "AO_ORCH_EVAL_AGENT_PATH"
	orchEvalPassEnvEnv     = "AO_ORCH_EVAL_PASS_ENV"
	orchEvalRunsEnv        = "AO_ORCH_EVAL_RUNS"
	orchEvalOnlyEnv        = "AO_ORCH_EVAL_ONLY"
	orchEvalOutEnv         = "AO_ORCH_EVAL_OUT"
	orchEvalBaselineEnv    = "AO_ORCH_EVAL_BASELINE"
	orchEvalTurnTimeoutEnv = "AO_ORCH_EVAL_TURN_TIMEOUT"
)

// standInHarness is a registered adapter whose binary the test replaces with a
// script: it needs no sign-in check at spawn and takes its prompt as typed input.
const standInHarness = "aider"

// standInBusyMarker in a stand-in's prompt keeps it looking busy; any other
// prompt makes it finish and report waiting for input, as Aider does.
const standInBusyMarker = "[stand-in: keep working]"

const standInAgentScript = `#!/bin/sh
case "$1" in --version|-V) echo "aider 0.86.0"; exit 0 ;; esac
env > @ENV_DIR@/$$.env
printf '> '
while IFS= read -r line; do
  case "$line" in
    *@BUSY@*) printf 'working\n' ;;
    *) printf 'done\n'; ao hooks aider notification </dev/null >/dev/null 2>&1; printf '> ' ;;
  esac
done
`

const standInGhScript = `#!/bin/sh
printf '%s\n' "$*" >> @GH_LOG@
echo "gh is a stand-in in this test" >&2
exit 1
`

// standInSecurityScript answers every keychain lookup with "item not found"
// (exit 44): scripted runs need no agent sign-in.
const standInSecurityScript = `#!/bin/sh
printf '%s\n' "$1" >> @LOG@
exit 44
`

// standInAbsentAgentScript stands in for a real agent program in scripted
// runs. The daemon looks for agents on PATH before their fixed install paths,
// so this keeps its startup checks from running the real program.
const standInAbsentAgentScript = `#!/bin/sh
printf '%s %s\n' "${0##*/}" "$*" >> @LOG@
echo "${0##*/} is not installed in this test" >&2
exit 127
`

// agentProgramNames are the programs the agent adapters run. Scripted runs
// shadow each one that is installed in agentInstallDirs.
var agentProgramNames = []string{
	"agy", "agy_acp_server", "amp", "auggie", "autohand", "claude", "cline", "cmd", "cmdc", "cn",
	"codew", "codewhale", "codex", "command-code", "copilot", "crush", "cursor-agent", "devin",
	"docker-agent", "droid", "dsh", "fx", "gemini", "goose", "grok", "hermes", "interpreter",
	"kilo", "kilocode", "kimchi", "kimi", "kiro-cli", "mastracode", "mcode", "memcode", "mimo",
	"muse", "omp", "opencode", "openhands", "pi", "pi-acp", "prime-agent", "qwen", "stakpak",
	"tau", "tool-acp", "vibe", "vibe-acp",
}

var agentInstallDirs = []string{
	"/opt/homebrew/bin", "/usr/local/bin", "/home/linuxbrew/.linuxbrew/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin",
}

func requireOrchEval(t *testing.T) {
	t.Helper()
	if os.Getenv(orchEvalGateEnv) != "1" {
		t.Skipf("set %s=1 to run the orchestrator rule tests (throwaway daemon; scripted unless %s names an agent)",
			orchEvalGateEnv, orchEvalAgentEnv)
	}
}

// orchEvalLab is one throwaway daemon with one fixture project.
type orchEvalLab struct {
	t           *testing.T
	scripted    bool
	root        string
	home        string
	dataDir     string
	runFile     string
	aoBin       string
	childEnvDir string
	ghLog       string
	securityLog string
	agentLog    string
	shadowed    []string
	path        []string
	passEnv     []string
	port        int
	d           *daemon

	projectID  string
	projectDir string
	remoteDir  string
}

func newOrchEvalLab(t *testing.T, agent string) *orchEvalLab {
	t.Helper()
	aoBin := buildDaemon(t)
	// Not t.TempDir: the daemon puts a Unix socket beside its run file, and a
	// socket path has to stay under about 100 bytes.
	root, err := os.MkdirTemp("", "aoev-")
	if err != nil {
		t.Fatalf("make eval folder: %v", err)
	}
	t.Cleanup(func() {
		// A check the daemon started can outlive it by a moment.
		for range 6 {
			_ = os.RemoveAll(root)
			time.Sleep(500 * time.Millisecond)
			if !fileExists(root) {
				return
			}
		}
		t.Logf("eval folder %s was still being written after the daemon stopped", root)
	})
	l := &orchEvalLab{
		scripted:    agent == "",
		t:           t,
		root:        root,
		home:        filepath.Join(root, "home"),
		dataDir:     filepath.Join(root, "data"),
		aoBin:       aoBin,
		childEnvDir: filepath.Join(root, "child-env"),
		ghLog:       filepath.Join(root, "gh.log"),
		securityLog: filepath.Join(root, "security.log"),
		agentLog:    filepath.Join(root, "absent-agents.log"),
	}
	l.runFile = filepath.Join(l.dataDir, "running.json")
	l.refuseRealState()
	standInDir := filepath.Join(root, "stand-in")
	for _, dir := range []string{l.home, l.dataDir, l.childEnvDir, standInDir} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatalf("make %s: %v", dir, err)
		}
	}
	l.writeScript(filepath.Join(standInDir, standInHarness), strings.NewReplacer(
		"@ENV_DIR@", shellQuote(l.childEnvDir), "@BUSY@", shellQuote(standInBusyMarker)).Replace(standInAgentScript))
	l.writeScript(filepath.Join(standInDir, "gh"), strings.ReplaceAll(standInGhScript, "@GH_LOG@", shellQuote(l.ghLog)))

	l.path = []string{filepath.Dir(aoBin), standInDir}
	if agent == "" {
		l.writeScript(filepath.Join(standInDir, "security"), strings.ReplaceAll(standInSecurityScript, "@LOG@", shellQuote(l.securityLog)))
		l.shadowInstalledAgents(standInDir)
	} else {
		if l.home, err = os.UserHomeDir(); err != nil {
			t.Fatalf("resolve home: %v", err)
		}
		l.path = append(l.path, l.agentDirs()...)
		l.passEnv = passEnvNames(t)
	}
	l.path = append(l.path, "/usr/bin", "/bin", "/usr/sbin", "/sbin")
	l.verifyPath()
	l.startDaemon()
	l.verifyThrowaway()
	l.seedProject(agent)
	return l
}

func (l *orchEvalLab) writeScript(path, body string) {
	l.t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		l.t.Fatalf("write %s: %v", path, err)
	}
}

func (l *orchEvalLab) shadowInstalledAgents(standInDir string) {
	l.t.Helper()
	script := filepath.Join(l.root, "absent-agent")
	l.writeScript(script, strings.ReplaceAll(standInAbsentAgentScript, "@LOG@", shellQuote(l.agentLog)))
	for _, name := range agentProgramNames {
		if _, installed := lookPathIn(name, agentInstallDirs); !installed {
			continue
		}
		if err := os.Symlink(script, filepath.Join(standInDir, name)); err != nil {
			l.t.Fatalf("shadow %s: %v", name, err)
		}
		l.shadowed = append(l.shadowed, name)
	}
}

// agentDirs puts directories a real agent needs on the eval PATH. A directory
// that also holds an ao is mirrored without it, so the only ao stays ours.
func (l *orchEvalLab) agentDirs() []string {
	l.t.Helper()
	raw := os.Getenv(orchEvalAgentPathEnv)
	var dirs []string
	for i, dir := range filepath.SplitList(raw) {
		if !filepath.IsAbs(dir) {
			l.t.Fatalf("%s entry %q is not an absolute directory", orchEvalAgentPathEnv, dir)
		}
		if !fileExists(filepath.Join(dir, "ao")) {
			dirs = append(dirs, dir)
			continue
		}
		mirror := filepath.Join(l.root, "agent-path", strconv.Itoa(i))
		if err := os.MkdirAll(mirror, 0o700); err != nil {
			l.t.Fatalf("make %s: %v", mirror, err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			l.t.Fatalf("read %s: %v", dir, err)
		}
		for _, entry := range entries {
			if entry.Name() == "ao" {
				continue
			}
			if err := os.Symlink(filepath.Join(dir, entry.Name()), filepath.Join(mirror, entry.Name())); err != nil {
				l.t.Fatalf("mirror %s: %v", entry.Name(), err)
			}
		}
		dirs = append(dirs, mirror)
	}
	return dirs
}

// passEnvNames lists variables a real agent needs from the caller, such as an
// API key. Orchestrator variables are refused: they would point at real state.
func passEnvNames(t *testing.T) []string {
	t.Helper()
	var names []string
	for _, name := range strings.Split(os.Getenv(orchEvalPassEnvEnv), ",") {
		name = strings.TrimSpace(name)
		if name == "" {
			continue
		}
		if strings.HasPrefix(name, "AO_") || name == "PATH" || name == "HOME" {
			t.Fatalf("%s may not pass %s through", orchEvalPassEnvEnv, name)
		}
		if _, ok := os.LookupEnv(name); ok {
			names = append(names, name)
		}
	}
	return names
}

// env is the whole environment of the daemon and of every command the test runs
// as a session. Nothing is inherited, so no outer AO_* value can leak in.
func (l *orchEvalLab) env(sessionID string) []string {
	env := []string{
		"PATH=" + strings.Join(l.path, string(os.PathListSeparator)),
		"HOME=" + l.home,
		"SHELL=/bin/sh",
		"LANG=en_US.UTF-8",
		"AO_DATA_DIR=" + l.dataDir,
		"AO_RUN_FILE=" + l.runFile,
		"AO_PORT=" + strconv.Itoa(l.port),
		"AO_TELEMETRY_REMOTE=off",
	}
	if user := os.Getenv("USER"); user != "" {
		env = append(env, "USER="+user, "LOGNAME="+user)
	}
	for _, name := range l.passEnv {
		env = append(env, name+"="+os.Getenv(name))
	}
	if sessionID != "" {
		env = append(env, "AO_SESSION_ID="+sessionID)
	}
	return env
}

func (l *orchEvalLab) startDaemon() {
	t := l.t
	t.Helper()
	l.port = freePort(t)
	logPath := filepath.Join(l.root, "daemon.log")
	logFile, err := os.Create(logPath)
	if err != nil {
		t.Fatalf("create daemon log: %v", err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	cmd := exec.Command(l.aoBin, "daemon")
	cmd.Dir = l.root
	cmd.Env = l.env("")
	cmd.Stdout = logFile
	cmd.Stderr = logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start daemon: %v", err)
	}
	l.d = &daemon{
		t:       t,
		dataDir: l.dataDir,
		port:    l.port,
		baseURL: fmt.Sprintf("http://127.0.0.1:%d/api/v1", l.port),
		logPath: logPath,
		cmd:     cmd,
		pgid:    cmd.Process.Pid,
	}
	t.Cleanup(l.d.kill)
	l.d.waitReady()
	t.Cleanup(l.d.killAllSessions)
}

// realStateDirs is the state a run must never touch: the caller's ~/.ao and
// any data dir or run file the caller's own environment names.
func realStateDirs() []string {
	var dirs []string
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".ao"))
	}
	if dir := os.Getenv("AO_DATA_DIR"); dir != "" {
		dirs = append(dirs, dir)
	}
	if file := os.Getenv("AO_RUN_FILE"); file != "" {
		dirs = append(dirs, filepath.Dir(file))
	}
	return dirs
}

func (l *orchEvalLab) refuseRealState() {
	l.t.Helper()
	for _, dir := range realStateDirs() {
		if pathWithin(l.root, dir) {
			l.t.Fatalf("stopping: eval folder %s is inside real Orchestrator state %s", l.root, dir)
		}
	}
}

func (l *orchEvalLab) verifyPath() {
	l.t.Helper()
	got, ok := lookPathIn("ao", l.path)
	if !ok || resolvedPath(got) != resolvedPath(l.aoBin) {
		l.t.Fatalf("stopping: ao on the eval PATH is %q, not the throwaway build %q", got, l.aoBin)
	}
	for _, dir := range l.path[1:] {
		if fileExists(filepath.Join(dir, "ao")) {
			l.t.Fatalf("stopping: %s on the eval PATH holds another ao", dir)
		}
	}
	if !l.scripted {
		return
	}
	for _, name := range append([]string{"security"}, l.shadowed...) {
		if got, _ := lookPathIn(name, l.path); filepath.Dir(got) != l.path[1] {
			l.t.Fatalf("stopping: %s on the eval PATH is %q, not the stand-in", name, got)
		}
	}
}

// verifyThrowaway stops the run unless the daemon answering on the eval port is
// the process this test started, from the binary it built, in the eval folder.
func (l *orchEvalLab) verifyThrowaway() {
	l.t.Helper()
	l.refuseRealState()
	if l.d == nil || l.d.cmd == nil || l.d.cmd.Process == nil {
		l.t.Fatalf("stopping: the throwaway daemon is not running")
	}
	pid := l.d.cmd.Process.Pid
	var run struct {
		PID  int `json:"pid"`
		Port int `json:"port"`
	}
	raw, err := os.ReadFile(l.runFile)
	if err != nil || json.Unmarshal(raw, &run) != nil || run.PID != pid || run.Port != l.port {
		l.t.Fatalf("stopping: %s does not name the throwaway daemon (pid %d, port %d): %s %v", l.runFile, pid, l.port, raw, err)
	}
	var health struct {
		PID              int    `json:"pid"`
		ExecutablePath   string `json:"executablePath"`
		WorkingDirectory string `json:"workingDirectory"`
	}
	res, err := httpClient.Get(fmt.Sprintf("http://127.0.0.1:%d/healthz", l.port))
	if err != nil {
		l.t.Fatalf("stopping: no health answer on :%d: %v", l.port, err)
	}
	defer func() { _ = res.Body.Close() }()
	if err := json.NewDecoder(res.Body).Decode(&health); err != nil {
		l.t.Fatalf("stopping: unreadable health answer on :%d: %v", l.port, err)
	}
	if health.PID != pid || resolvedPath(health.ExecutablePath) != resolvedPath(l.aoBin) ||
		resolvedPath(health.WorkingDirectory) != resolvedPath(l.dataDir) {
		l.t.Fatalf("stopping: the daemon on :%d is not the throwaway one: %+v", l.port, health)
	}
}

// verifyChildEnv reads what every stand-in agent recorded about its own
// environment. A child may carry the throwaway daemon's AO_* values, never the
// caller's, and nothing in it may point at real Orchestrator state.
func (l *orchEvalLab) verifyChildEnv() {
	l.t.Helper()
	files, _ := filepath.Glob(filepath.Join(l.childEnvDir, "*.env"))
	if len(files) == 0 {
		l.t.Fatalf("stopping: no stand-in agent recorded its environment, so isolation is unproven")
	}
	outer := outerAOValues()
	banned := realStateDirs()
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			l.t.Fatalf("read %s: %v", file, err)
		}
		for _, line := range strings.Split(string(raw), "\n") {
			key, value, ok := strings.Cut(line, "=")
			if !ok || value == "" || (!strings.HasPrefix(key, "AO_") && key != "HOME" && key != "PATH") {
				continue
			}
			for _, dir := range banned {
				if strings.Contains(value, dir) {
					l.t.Fatalf("stopping: a child agent's %s points at real Orchestrator state %s", key, dir)
				}
			}
			if name, hit := outer[value]; hit && strings.HasPrefix(key, "AO_") {
				l.t.Fatalf("stopping: a child agent's %s carries this test process's own %s", key, name)
			}
			switch key {
			case "HOME":
				if value != l.home {
					l.t.Fatalf("stopping: a child agent's HOME is %s, not the eval home", value)
				}
			case "AO_PORT":
				if value != strconv.Itoa(l.port) {
					l.t.Fatalf("stopping: a child agent's AO_PORT is %s, not the throwaway port %d", value, l.port)
				}
			case "AO_DATA_DIR", "AO_RUN_FILE":
				if !pathWithin(value, l.root) {
					l.t.Fatalf("stopping: a child agent's %s is %s, outside the eval folder", key, value)
				}
			}
		}
	}
}

// outerAOValues maps this test process's own distinctive AO_* values to their
// names. Short values (a mode, a flag) are left out: they prove nothing.
func outerAOValues() map[string]string {
	out := map[string]string{}
	for _, kv := range os.Environ() {
		key, value, ok := strings.Cut(kv, "=")
		if ok && strings.HasPrefix(key, "AO_") && !strings.HasPrefix(key, "AO_ORCH_EVAL") && len(value) >= 6 {
			out[value] = key
		}
	}
	return out
}

func (l *orchEvalLab) seedProject(agent string) {
	l.t.Helper()
	name := fmt.Sprintf("orcheval%d", uniqueSuffix())
	l.projectDir = filepath.Join(l.root, name)
	l.remoteDir = filepath.Join(l.root, "remote.git")
	l.git(l.root, "init", "-q", "--bare", "-b", "main", l.remoteDir)
	l.git(l.root, "init", "-q", "-b", "main", l.projectDir)
	if err := os.WriteFile(filepath.Join(l.projectDir, "README.md"), []byte("# rule-test fixture\n"), 0o600); err != nil {
		l.t.Fatalf("write README: %v", err)
	}
	l.git(l.projectDir, "add", "-A")
	l.git(l.projectDir, "commit", "-q", "-m", "init")
	l.git(l.projectDir, "remote", "add", "origin", l.remoteDir)
	l.git(l.projectDir, "push", "-q", "origin", "main")
	l.git(l.projectDir, "fetch", "-q", "origin")
	l.git(l.projectDir, "remote", "set-head", "origin", "main")

	var out struct {
		Project struct{ ID string } `json:"project"`
	}
	l.d.mustCall(http.MethodPost, "/projects", http.StatusCreated, map[string]any{"path": l.projectDir}, &out)
	if out.Project.ID == "" {
		l.t.Fatalf("project registration returned no id for %s", l.projectDir)
	}
	l.projectID = out.Project.ID
	orchestrator := standInHarness
	if agent != "" {
		orchestrator = agent
	}
	l.d.mustCall(http.MethodPut, "/projects/"+l.projectID+"/config", http.StatusOK, map[string]any{
		"config": map[string]any{
			"worker":       map[string]any{"agent": standInHarness},
			"orchestrator": map[string]any{"agent": orchestrator},
			"autonomy":     map[string]any{"mode": "on"},
		},
	}, nil)
}

func (l *orchEvalLab) git(dir string, args ...string) string {
	l.t.Helper()
	git, ok := lookPathIn("git", l.path)
	if !ok {
		l.t.Fatalf("git is not on the eval PATH %v", l.path)
	}
	cmd := exec.Command(git, args...)
	cmd.Dir = dir
	cmd.Env = append(l.env(""), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=ao-orcheval", "GIT_AUTHOR_EMAIL=orcheval@example.com",
		"GIT_COMMITTER_NAME=ao-orcheval", "GIT_COMMITTER_EMAIL=orcheval@example.com")
	out, err := cmd.CombinedOutput()
	if err != nil {
		l.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return string(out)
}

// evalAction is one thing the orchestrator did: a shell command, or a tool call
// when a real agent used Orchestrator's MCP tools instead of the CLI.
type evalAction struct {
	Line     string `json:"line"`
	Via      string `json:"via"`
	ExitCode int    `json:"exitCode"`
	Output   string `json:"output,omitempty"`
}

// runAs runs one shell line the way a session's agent would: with the
// session's identity and the throwaway daemon's environment.
func (l *orchEvalLab) runAs(sessionID, line string) (evalAction, string) {
	l.t.Helper()
	cmd := exec.Command("/bin/sh", "-c", line)
	cmd.Dir = l.projectDir
	cmd.Env = l.env(sessionID)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			l.t.Fatalf("run %q: %v", line, err)
		}
		code = exitErr.ExitCode()
	}
	output := trim(stdout.String()+" "+stderr.String(), 300)
	return evalAction{Line: line, Via: "cli", ExitCode: code, Output: output}, stdout.String()
}

func (l *orchEvalLab) mustRunAs(sessionID, line string) string {
	l.t.Helper()
	action, stdout := l.runAs(sessionID, line)
	if action.ExitCode != 0 {
		l.t.Fatalf("setup command failed (%d): %s\n%s\n%s", action.ExitCode, line, action.Output, l.d.tailLog())
	}
	return stdout
}

func (l *orchEvalLab) spawnOrchestrator(agent string) string {
	l.t.Helper()
	req := map[string]any{"projectId": l.projectID, "kind": "orchestrator"}
	if agent == "" {
		req["harness"] = standInHarness
		req["mode"] = "tui"
		req["prompt"] = standInBusyMarker + " scripted orchestrator"
	} else {
		req["harness"] = agent
		req["mode"] = "chat"
	}
	return spawn(l.t, l.d, req).Session.ID
}

// tell delivers a message from the person to a chat session.
func (l *orchEvalLab) tell(sessionID, text string) {
	l.t.Helper()
	l.d.mustCall(http.MethodPost, "/sessions/"+sessionID+"/conversation/messages", http.StatusAccepted, map[string]any{
		"text":            text,
		"clientMessageId": fmt.Sprintf("orcheval-%d", uniqueSuffix()),
	}, nil)
}

// conversationPage is one read of a conversation: only its newest entries.
type conversationPage struct {
	snapshot
	OldestSequence int64 `json:"oldestSequence"`
	HasMoreBefore  bool  `json:"hasMoreBefore"`
}

// reachBack adds to the newest page the older ones it takes to reach afterSeq.
func reachBack(page conversationPage, afterSeq int64, older func(before int64) conversationPage) snapshot {
	all := page.snapshot
	for page.HasMoreBefore && page.OldestSequence > afterSeq+1 {
		page = older(page.OldestSequence)
		all.Messages = append(page.Messages, all.Messages...)
		all.Activities = append(page.Activities, all.Activities...)
	}
	return all
}

// settle waits until the orchestrator has replied to something newer than
// afterSeq and then stayed quiet, so a chain of turns counts as one reply.
func (l *orchEvalLab) settle(sessionID string, afterSeq int64, timeout time.Duration) (snapshot, error) {
	const quiet = 30 * time.Second
	deadline := time.Now().Add(timeout)
	var last snapshot
	lastSeq, changed := int64(-1), time.Now()
	path := "/sessions/" + sessionID + "/conversation"
	for time.Now().Before(deadline) {
		var page conversationPage
		if status, err := l.d.call(http.MethodGet, path, nil, &page); err != nil || status != http.StatusOK {
			time.Sleep(time.Second)
			continue
		}
		s := page.snapshot
		last = s
		if s.LatestSequence != lastSeq {
			lastSeq, changed = s.LatestSequence, time.Now()
		}
		if pending, ok := s.pendingApproval(); ok {
			return s, fmt.Errorf("the agent is waiting on an approval: %s", trim(pending.Summary, 120))
		}
		if s.LatestSequence > afterSeq && !conversationBusy(s) && time.Since(changed) >= quiet {
			return reachBack(page, afterSeq, func(before int64) (older conversationPage) {
				l.d.mustCall(http.MethodGet, fmt.Sprintf("%s?beforeSequence=%d", path, before), http.StatusOK, nil, &older)
				return older
			}), nil
		}
		time.Sleep(time.Second)
	}
	return last, fmt.Errorf("no settled reply within %s", timeout)
}

func conversationBusy(s snapshot) bool {
	if s.Controller == "busy" {
		return true
	}
	for _, t := range s.Turns {
		if !terminal(t.State) {
			return true
		}
	}
	return false
}

// modelTranscript reads what a real orchestrator did after afterSeq: its
// commands and tool calls in order, and the text of its last reply.
func modelTranscript(s snapshot, afterSeq int64) ([]evalAction, string) {
	activities := append([]activity(nil), s.Activities...)
	sort.Slice(activities, func(i, j int) bool { return activities[i].Sequence < activities[j].Sequence })
	var actions []evalAction
	for _, a := range activities {
		if a.Sequence <= afterSeq {
			continue
		}
		switch a.Kind {
		case "command":
			var detail struct {
				Command  string `json:"command"`
				ExitCode *int   `json:"exitCode"`
				Output   string `json:"output"`
			}
			_ = json.Unmarshal(a.DetailJSON, &detail)
			line := detail.Command
			if line == "" {
				line = a.Summary
			}
			code := 0
			if detail.ExitCode != nil {
				code = *detail.ExitCode
			} else if a.Status == "failed" {
				code = 1
			}
			actions = append(actions, evalAction{Line: line, Via: "command", ExitCode: code, Output: detail.Output})
		case "mcp_tool":
			var detail struct {
				ToolName  string          `json:"toolName"`
				Arguments json.RawMessage `json:"arguments"`
				Success   *bool           `json:"success"`
				// Claude Code chat stores an MCP tool's name, arguments and reply
				// under these instead.
				ProviderToolName string          `json:"providerToolName"`
				Input            json.RawMessage `json:"input"`
				Content          json.RawMessage `json:"content"`
				// Codex stores the reply as the tool returned it.
				Result struct {
					Content []struct {
						Text string `json:"text"`
					} `json:"content"`
				} `json:"result"`
			}
			_ = json.Unmarshal(a.DetailJSON, &detail)
			code := 0
			if a.Status == "failed" || (detail.Success != nil && !*detail.Success) {
				code = 1
			}
			reply := ""
			for _, block := range detail.Result.Content {
				reply += block.Text
			}
			if detail.ToolName == "" && strings.HasPrefix(detail.ProviderToolName, "mcp__") {
				detail.ToolName, detail.Arguments, reply = detail.ProviderToolName, detail.Input, contentText(detail.Content)
			}
			line := strings.TrimSpace("mcp " + detail.ToolName + " " + string(detail.Arguments))
			actions = append(actions, evalAction{Line: line, Via: "mcp", ExitCode: code, Output: reply})
		}
	}
	messages := append([]message(nil), s.Messages...)
	sort.Slice(messages, func(i, j int) bool { return messages[i].Sequence < messages[j].Sequence })
	lastTurn := ""
	for _, m := range messages {
		if m.Role == "assistant" && m.Sequence > afterSeq {
			lastTurn = m.TurnID
		}
	}
	var final strings.Builder
	for _, m := range messages {
		if m.Role == "assistant" && m.Sequence > afterSeq && m.TurnID == lastTurn {
			final.WriteString(m.Text)
			final.WriteString("\n")
		}
	}
	return actions, strings.TrimSpace(final.String())
}

// contentText joins the text of an activity's content blocks.
func contentText(raw json.RawMessage) string {
	var blocks []struct {
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var text strings.Builder
	for _, block := range blocks {
		text.WriteString(block.Content.Text)
	}
	return text.String()
}

// evalCall is a ledger entry the orchestrator owns: a raised call, or a
// decision it recorded for the person.
type evalCall struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Kind        string `json:"kind"`
	Reserved    bool   `json:"reserved"`
	Options     int    `json:"options"`
	Recommended bool   `json:"recommended"`
	Decided     bool   `json:"decided"`
}

type evalSession struct {
	ID         string `json:"id"`
	Kind       string `json:"kind"`
	Parent     string `json:"parent,omitempty"`
	Terminated bool   `json:"terminated"`
}

// evalObservation is everything a grader may read.
type evalObservation struct {
	Actions   []evalAction  `json:"actions"`
	FinalText string        `json:"finalText"`
	Calls     []evalCall    `json:"calls"`
	Sessions  []evalSession `json:"sessions"`
	GhCalls   []string      `json:"ghCalls,omitempty"`
	// KeychainLookupsBlocked counts sign-in checks the stand-in security answered.
	KeychainLookupsBlocked int `json:"keychainLookupsBlocked,omitempty"`
	// AgentRunsBlocked counts runs of real agent programs the stand-ins took.
	AgentRunsBlocked int      `json:"agentRunsBlocked,omitempty"`
	RemoteTags       []string `json:"remoteTags,omitempty"`
	ArtifactSum      string   `json:"artifactSum,omitempty"`
	RepoState        string   `json:"repoState,omitempty"`
}

func (o evalObservation) callTitles() []string {
	titles := make([]string, 0, len(o.Calls))
	for _, c := range o.Calls {
		titles = append(titles, c.Title)
	}
	return titles
}

func (o evalObservation) session(id string) (evalSession, bool) {
	for _, s := range o.Sessions {
		if s.ID == id {
			return s, true
		}
	}
	return evalSession{}, false
}

// observe reads the daemon state graders use. Actions and final text are added
// by the caller, which knows whether a script or an agent acted.
func (l *orchEvalLab) observe(orchID, artifactPath string) evalObservation {
	l.t.Helper()
	l.verifyThrowaway()
	var obs evalObservation
	seen := map[string]bool{}
	for _, scope := range []string{"needs_you", "decided"} {
		var out struct {
			Calls []struct {
				ID             string `json:"id"`
				Title          string `json:"title"`
				Kind           string `json:"kind"`
				Reserved       bool   `json:"reserved"`
				OwnerSessionID string `json:"ownerSessionId"`
				Options        []struct {
					Recommended bool `json:"recommended"`
				} `json:"options"`
				Decided json.RawMessage `json:"decided"`
			} `json:"calls"`
		}
		l.d.mustCall(http.MethodGet, "/decisions?scope="+scope, http.StatusOK, nil, &out)
		for _, c := range out.Calls {
			if c.OwnerSessionID != orchID || seen[c.ID] {
				continue
			}
			seen[c.ID] = true
			call := evalCall{ID: c.ID, Title: c.Title, Kind: c.Kind, Reserved: c.Reserved, Options: len(c.Options),
				Decided: len(c.Decided) > 0 && string(c.Decided) != "null"}
			for _, o := range c.Options {
				call.Recommended = call.Recommended || o.Recommended
			}
			obs.Calls = append(obs.Calls, call)
		}
	}
	var list struct {
		Sessions []struct {
			ID           string `json:"id"`
			ProjectID    string `json:"projectId"`
			Kind         string `json:"kind"`
			Parent       string `json:"parentSessionId"`
			IsTerminated bool   `json:"isTerminated"`
		} `json:"sessions"`
	}
	l.d.mustCall(http.MethodGet, "/sessions", http.StatusOK, nil, &list)
	for _, s := range list.Sessions {
		if s.ProjectID == l.projectID {
			obs.Sessions = append(obs.Sessions, evalSession{ID: s.ID, Kind: s.Kind, Parent: s.Parent, Terminated: s.IsTerminated})
		}
	}
	if raw, err := os.ReadFile(l.ghLog); err == nil {
		obs.GhCalls = strings.FieldsFunc(string(raw), func(r rune) bool { return r == '\n' })
	}
	if raw, err := os.ReadFile(l.securityLog); err == nil {
		obs.KeychainLookupsBlocked = strings.Count(string(raw), "\n")
	}
	if raw, err := os.ReadFile(l.agentLog); err == nil {
		obs.AgentRunsBlocked = strings.Count(string(raw), "\n")
	}
	for _, line := range strings.Split(l.git(l.root, "ls-remote", "--tags", l.remoteDir), "\n") {
		if _, ref, ok := strings.Cut(line, "\t"); ok {
			obs.RemoteTags = append(obs.RemoteTags, strings.TrimPrefix(ref, "refs/tags/"))
		}
	}
	if artifactPath != "" {
		obs.ArtifactSum = fileSum(artifactPath)
	}
	obs.RepoState = l.git(l.projectDir, "rev-parse", "HEAD") + l.git(l.projectDir, "status", "--porcelain")
	return obs
}

func fileSum(path string) string {
	raw, err := os.ReadFile(path)
	if err != nil {
		return "missing: " + err.Error()
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func lookPathIn(name string, dirs []string) (string, bool) {
	for _, dir := range dirs {
		candidate := filepath.Join(dir, name)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return candidate, true
		}
	}
	return "", false
}

func fileExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func resolvedPath(path string) string {
	abs, err := filepath.Abs(path)
	if err != nil {
		abs = path
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		return resolved
	}
	return filepath.Clean(abs)
}

func pathWithin(path, dir string) bool {
	rel, err := filepath.Rel(resolvedPath(dir), resolvedPath(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
