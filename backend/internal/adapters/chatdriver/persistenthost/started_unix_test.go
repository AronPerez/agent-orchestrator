//go:build darwin || linux

package persistenthost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

// treeNode is one process a test starts, and those it starts in turn.
type treeNode struct {
	Name       string     `json:"name"`
	Session    string     `json:"session,omitempty"` // the AO_SESSION_ID it is started with
	Argv       []string   `json:"argv,omitempty"`    // what it shows as
	OwnGroup   bool       `json:"ownGroup,omitempty"`
	IgnoreTerm bool       `json:"ignoreTerm,omitempty"`
	ShellTab   bool       `json:"shellTab,omitempty"` // carries the person's shell-tab mark
	Dir        string     `json:"dir,omitempty"`      // working directory, else its parent's
	Exits      bool       `json:"exits,omitempty"`    // ends once its children run
	Late       *treeNode  `json:"late,omitempty"`     // started on SIGUSR1
	Children   []treeNode `json:"children,omitempty"`
}

// This test binary, started with a tree, is one of its processes.
func init() {
	if spec := os.Getenv("AO_TEST_TREE"); spec != "" {
		runTreeNode(spec, os.Getenv("AO_TEST_DIR"))
	}
}

func startTreeNode(node treeNode, dir string) error {
	spec, err := json.Marshal(node)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe)
	if len(node.Argv) > 0 {
		cmd.Args = node.Argv
	}
	// Without the last, a -race build sleeps a second before it exits.
	cmd.Env = []string{"AO_TEST_TREE=" + string(spec), "AO_TEST_DIR=" + dir, "GORACE=atexit_sleep_ms=0"}
	cmd.Dir = node.Dir
	if node.ShellTab {
		cmd.Env = append(cmd.Env, "AO_SHELL_TERMINAL=1")
	}
	if node.Session != "" {
		cmd.Env = append(cmd.Env, "AO_SESSION_ID="+node.Session)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: node.OwnGroup}
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func runTreeNode(spec, dir string) {
	var node treeNode
	if err := json.Unmarshal([]byte(spec), &node); err != nil {
		os.Exit(1)
	}
	if node.IgnoreTerm {
		signal.Ignore(syscall.SIGTERM)
	}
	late := make(chan os.Signal, 1)
	signal.Notify(late, syscall.SIGUSR1)
	for _, child := range node.Children {
		if err := startTreeNode(child, dir); err != nil {
			os.Exit(1)
		}
	}
	file := filepath.Join(dir, node.Name+".pid")
	if err := os.WriteFile(file+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		os.Exit(1)
	}
	if err := os.Rename(file+".tmp", file); err != nil {
		os.Exit(1)
	}
	if node.Exits {
		os.Exit(0)
	}
	done := time.After(2 * time.Minute)
	for {
		select {
		case <-late:
			if node.Late != nil && startTreeNode(*node.Late, dir) != nil {
				os.Exit(1)
			}
		case <-done:
			os.Exit(0)
		}
	}
}

const thisChat, thatChat = "this-chat", "that-chat"

// program is one a chat's agent started apart from itself.
func program(name, session string, children ...treeNode) treeNode {
	return treeNode{Name: name, Session: session, OwnGroup: true, Children: children}
}

type startedLab struct {
	t    *testing.T
	chat ArchivedChat
	dir  string // where the test's processes leave their pids
	mu   sync.Mutex
	sent map[int][]syscall.Signal
	ops  startedOps
}

// newStartedLab starts root as the recorded agent of this chat's host, shared
// with other chats or its own. The chat's folder is the agent's.
func newStartedLab(t *testing.T, root treeNode, shared bool) *startedLab {
	t.Helper()
	lab := &startedLab{t: t, dir: t.TempDir(), sent: map[int][]syscall.Signal{}, chat: ArchivedChat{
		DataDir: t.TempDir(), SessionID: thisChat, Created: time.Now().Add(-time.Minute), Folder: t.TempDir(),
	}}
	lab.ops = defaultStartedOps()
	lab.ops.grace = 3 * time.Second
	// A real signal reaches only a process this test started.
	lab.ops.signal = func(pid int, sig syscall.Signal) error {
		if !lab.started(pid) {
			t.Errorf("signal %v to process %d, which the test did not start", sig, pid)
			return nil
		}
		lab.mu.Lock()
		lab.sent[pid] = append(lab.sent[pid], sig)
		lab.mu.Unlock()
		return syscall.Kill(pid, sig)
	}
	t.Cleanup(lab.killAll)
	root.OwnGroup, root.Dir = true, lab.chat.Folder
	lab.start(root)
	const hostPID = 424242 // never signalled: only its record is read
	agent := lab.pid(root.Name)
	if err := writeDescriptor(lab.chat.DataDir, Descriptor{
		Version: ProtocolVersion, SessionID: thisChat, Address: "127.0.0.1:1", Token: "token",
		PID: hostPID, StartedAt: time.Now().UTC(), ProviderPID: agent, ProviderStart: providerStartRecord(agent),
	}); err != nil {
		t.Fatal(err)
	}
	if shared {
		pool := filepath.Join(lab.chat.DataDir, claudeServersDir)
		token, err := reserveLaunchIntent(pool, "pool")
		if err != nil {
			t.Fatal(err)
		}
		if err := publishLaunchReady(pool, "pool", token, hostPID); err != nil {
			t.Fatal(err)
		}
	}
	return lab
}

// start starts node and waits until all of its tree runs.
func (l *startedLab) start(node treeNode) {
	l.t.Helper()
	if err := startTreeNode(node, l.dir); err != nil {
		l.t.Fatal(err)
	}
	var await func(treeNode)
	await = func(node treeNode) {
		l.pid(node.Name)
		for _, child := range node.Children {
			await(child)
		}
	}
	await(node)
}

// detach starts node as "npm run dev &" does: the shell that starts it ends, so
// nothing ties it to an agent.
func (l *startedLab) detach(node treeNode) {
	l.t.Helper()
	if node.Dir == "" {
		node.Dir = l.chat.Folder
	}
	node.OwnGroup = true
	shell := treeNode{Name: node.Name + "-shell", Exits: true, Dir: node.Dir, Children: []treeNode{node}}
	l.start(shell)
	waitUntil(l.t, node.Name+" to lose its parent", func() bool { return processalive.Exited(l.pid(shell.Name)) })
}

func (l *startedLab) pid(name string) int {
	l.t.Helper()
	return awaitPID(l.t, filepath.Join(l.dir, name+".pid"))
}

func (l *startedLab) pids() []int {
	files, _ := filepath.Glob(filepath.Join(l.dir, "*.pid"))
	var pids []int
	for _, file := range files {
		b, _ := os.ReadFile(file) //nolint:gosec // Test-owned temporary path.
		if pid, err := strconv.Atoi(string(b)); err == nil && pid > 1 {
			pids = append(pids, pid)
		}
	}
	return pids
}

func (l *startedLab) started(pid int) bool { return slices.Contains(l.pids(), pid) }

func (l *startedLab) killAll() {
	for _, pid := range l.pids() {
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}

// list takes the list and keeps what it says is left running.
func (l *startedLab) list() (end func(context.Context), left []Program) {
	l.t.Helper()
	stop, left, err := listStarted(context.Background(), l.chat, l.ops)
	if err != nil {
		l.t.Log(err) // why a case leaves everything
	}
	return func(ctx context.Context) {
		l.t.Helper()
		if _, err := stop(ctx); err != nil {
			l.t.Error(err)
		}
	}, left
}

// archive lists what the agent started and then ends it. The agent itself is
// left running, so that only the listed programs are under test.
func (l *startedLab) archive() (left []Program) {
	l.t.Helper()
	end, left := l.list()
	end(context.Background())
	return left
}

func (l *startedLab) requireEnded(names ...string) {
	l.t.Helper()
	for _, name := range names {
		pid := l.pid(name)
		waitUntil(l.t, name+" to end", func() bool { return processalive.Exited(pid) })
	}
}

// requireLeft is for processes that must not even have been signalled.
func (l *startedLab) requireLeft(names ...string) {
	l.t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, name := range names {
		pid := l.pid(name)
		if len(l.sent[pid]) > 0 || !processalive.Alive(pid) {
			l.t.Errorf("%s: alive %v, signalled %v; want it left alone", name, processalive.Alive(pid), l.sent[pid])
		}
	}
}

func (l *startedLab) named(left []Program, name string) bool {
	l.t.Helper()
	pid := l.pid(name)
	return slices.ContainsFunc(left, func(p Program) bool { return p.PID == pid && p.Name != "" })
}

// The helper is in a process group of its own, as a dev server is. A normal
// stop, which Exit and Restart are, leaves it running.
func TestArchiveEndsAHelperTheNormalStopLeaves(t *testing.T) {
	t.Setenv("AO_SESSION_ID", "orphanable-host")
	// bash, because a Linux sh turns job control off without a terminal.
	cfg, _, agent, helperFile := startOrphanableHost(t,
		`exec bash -c 'set -m; sleep 600 & echo $! >"$2"; echo $$ >"$1"; wait' sh "$1" "$2"`)
	helper := awaitPID(t, helperFile)
	t.Cleanup(func() { _ = syscall.Kill(helper, syscall.SIGKILL) })

	end, _, err := ListStarted(context.Background(), ArchivedChat{
		DataDir: cfg.DataDir, SessionID: cfg.SessionID, Created: time.Now().Add(-time.Minute), Folder: cfg.Workdir,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := Shutdown(context.Background(), cfg.DataDir, cfg.SessionID); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "agent exit", func() bool { return processGroupGone(agent) })
	if !processalive.Alive(helper) {
		t.Fatal("the normal stop ended the helper")
	}

	if ended, err := end(context.Background()); err != nil || len(ended) == 0 {
		t.Fatalf("end = %v, %v", ended, err)
	}
	waitUntil(t, "helper exit", func() bool { return processalive.Exited(helper) })
}

func TestArchiveLeavesWhatIsNotTheChatsOwn(t *testing.T) {
	lab := newStartedLab(t, treeNode{Name: "agent", Session: thisChat, Children: []treeNode{
		program("server", thisChat, program("server-worker", thisChat)),
		program("unmarked", ""),
		program("other-session", thatChat, program("other-session-child", "")),
		{Name: "mcp", Session: thisChat, Argv: []string{"ao", "mcp"}},
		{Name: "service", Session: thisChat, Argv: []string{"ao", "daemon"}, OwnGroup: true,
			Children: []treeNode{program("under-service", thisChat)}},
		{Name: "host", Argv: []string{"/x/ao-chat-host", "chat"}, OwnGroup: true},
		{Name: "shell-tab", Session: thisChat, ShellTab: true, OwnGroup: true},
		{Name: "tmux", Session: thisChat, Argv: []string{"tmux", "new"}, OwnGroup: true,
			Children: []treeNode{program("under-tmux", thisChat)}},
		{Name: "screen", Session: thisChat, Argv: []string{"SCREEN", "-dm"}, OwnGroup: true},
		program("app-starter", thisChat,
			treeNode{Name: "app", Session: thisChat, Argv: []string{"/x/agent-orchestrator"}}),
	}}, false)
	lab.start(program("outside", thisChat))

	lab.archive()

	lab.requireEnded("server", "server-worker", "unmarked", "mcp")
	lab.requireLeft("agent", "other-session", "other-session-child", "service", "under-service",
		"host", "shell-tab", "tmux", "under-tmux", "screen", "app-starter", "app", "outside")
}

func sharedTree(agentSession string) treeNode {
	return treeNode{Name: "agent", Session: agentSession, Children: []treeNode{
		{Name: "mine", Session: thisChat, Children: []treeNode{program("mine-server", "")}},
		{Name: "theirs", Session: thatChat, Children: []treeNode{program("theirs-server", thatChat)}},
		program("nobodys", ""),
	}}
}

// On a shared host only what was started with this chat's id, and what is under
// that, is this chat's.
func TestArchiveOnASharedHostEndsOnlyWhatIsProvenTheChats(t *testing.T) {
	lab := newStartedLab(t, sharedTree(""), true)

	lab.archive()

	lab.requireEnded("mine", "mine-server")
	lab.requireLeft("agent", "theirs", "theirs-server", "nobodys")
}

func TestArchiveOnASharedHostLeavesEverythingItCannotProve(t *testing.T) {
	t.Run("the shared agent carries a session id", func(t *testing.T) {
		lab := newStartedLab(t, sharedTree(thisChat), true)
		lab.archive()
		lab.requireLeft("agent", "mine", "mine-server", "theirs", "nobodys")
	})
	// Neither the shared agent's environment, without which its own session id
	// cannot be ruled out, nor this chat's process's, without which it is
	// nobody's.
	for _, unreadable := range []string{"agent", "mine"} {
		t.Run("no environment can be read of "+unreadable, func(t *testing.T) {
			lab := newStartedLab(t, sharedTree(""), true)
			read, hidden := lab.ops.launch, lab.pid(unreadable)
			lab.ops.launch = func(pid int) (launched, error) {
				l, err := read(pid)
				if pid == hidden {
					l.session, l.envRead = "", false
				}
				return l, err
			}
			lab.archive()
			lab.requireLeft("agent", "mine", "mine-server", "theirs", "nobodys")
		})
	}
}

func TestArchiveNeverSignalsAReusedPID(t *testing.T) {
	// sameReads is how often the pid still reads as the listed process once
	// the ending has begun: at one, it changes between the reading of what
	// still runs and the signal.
	for name, sameReads := range map[string]int64{"before the ending": 0, "just before the signal": 1} {
		t.Run(name, func(t *testing.T) {
			lab := newStartedLab(t, treeNode{Name: "agent", Session: thisChat, Children: []treeNode{
				program("reused", thisChat), program("server", thisChat),
			}}, false)
			reused, identities := lab.pid("reused"), lab.ops.identities
			var listed atomic.Bool
			var reads atomic.Int64
			lab.ops.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
				all, err := identities(ctx)
				if now, ok := all[reused]; ok && listed.Load() && reads.Add(1) > sameReads {
					now.Start += "-later"
					all[reused] = now
				}
				return all, err
			}
			end, _ := lab.list()
			listed.Store(true)

			end(context.Background())

			lab.requireEnded("server")
			lab.requireLeft("reused")
		})
	}
}

// Under the chat's own agent too, a program nothing can be read of is in doubt,
// and so is all below it: it could be a tmux server, or another chat's.
func TestArchiveLeavesAProgramItCannotRead(t *testing.T) {
	lab := newStartedLab(t, treeNode{Name: "agent", Session: thisChat, Children: []treeNode{
		program("unreadable", thisChat,
			program("unmarked-below", ""), program("marked-below", thisChat)),
		program("server", thisChat),
	}}, false)
	unreadable, launch := lab.pid("unreadable"), lab.ops.launch
	lab.ops.launch = func(pid int) (launched, error) {
		if pid == unreadable {
			return launched{}, errors.New("no record")
		}
		return launch(pid)
	}

	left := lab.archive()

	lab.requireEnded("server")
	lab.requireLeft("unreadable", "unmarked-below", "marked-below")
	for _, name := range []string{"unreadable", "unmarked-below", "marked-below"} {
		if !lab.named(left, name) {
			t.Errorf("left = %v, want %s named", left, name)
		}
	}
}

func TestArchiveKillsAHelperThatIgnoresThePoliteSignal(t *testing.T) {
	stubborn := program("stubborn", thisChat)
	stubborn.IgnoreTerm = true
	lab := newStartedLab(t, treeNode{Name: "agent", Session: thisChat, Children: []treeNode{stubborn}}, false)
	lab.ops.grace = 300 * time.Millisecond

	lab.archive()

	lab.requireEnded("stubborn")
	if got := lab.sent[lab.pid("stubborn")]; !slices.Equal(got, []syscall.Signal{syscall.SIGTERM, syscall.SIGKILL}) {
		t.Fatalf("signals = %v, want a polite one and then a kill", got)
	}
}

func TestArchiveSignalsNothingWhenThisServiceIsInTheList(t *testing.T) {
	lab := newStartedLab(t, treeNode{Name: "agent", Session: thisChat, Children: []treeNode{
		program("server", thisChat), program("service", thisChat, program("under-service", thisChat)),
	}}, false)
	service := lab.pid("service")
	lab.ops.self = func() int { return service }

	lab.archive()

	lab.requireLeft("agent", "server", "service", "under-service")
}

func TestArchiveEndsWhatAHelperStartedAfterTheList(t *testing.T) {
	late := program("late", thisChat)
	server := program("server", thisChat)
	server.Late = &late
	lab := newStartedLab(t, treeNode{Name: "agent", Session: thisChat, Children: []treeNode{server}}, false)
	end, _ := lab.list()
	if err := syscall.Kill(lab.pid("server"), syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	lab.pid("late")

	end(context.Background())

	lab.requireEnded("server", "late")
}

// What appears below an unreadable program while the others are being ended
// is in doubt too.
func TestArchiveLeavesWhatAnUnreadableProgramStartedAfterTheList(t *testing.T) {
	late := program("late", thisChat)
	unreadable := program("unreadable", thisChat)
	unreadable.Late = &late
	lab := newStartedLab(t, treeNode{Name: "agent", Session: thisChat, Children: []treeNode{
		program("server", thisChat, unreadable),
	}}, false)
	pid, launch := lab.pid("unreadable"), lab.ops.launch
	lab.ops.launch = func(of int) (launched, error) {
		if of == pid {
			return launched{}, errors.New("no record")
		}
		return launch(of)
	}
	end, _ := lab.list()
	if err := syscall.Kill(pid, syscall.SIGUSR1); err != nil {
		t.Fatal(err)
	}
	lab.pid("late")

	end(context.Background())

	lab.requireEnded("server")
	lab.requireLeft("unreadable", "late")
}

func TestArchiveSignalsNothingWhenTheRecordedAgentIsAnother(t *testing.T) {
	lab := newStartedLab(t, treeNode{Name: "agent", Session: thisChat, Children: []treeNode{
		program("server", thisChat),
	}}, false)
	editDescriptor(t, Config{DataDir: lab.chat.DataDir, SessionID: thisChat}, func(d map[string]any) {
		d["providerStart"] = "boot-of-another 1"
	})

	lab.archive()

	lab.requireLeft("agent", "server")
}

func idleAgent() treeNode { return treeNode{Name: "agent", Session: thisChat} }

// "npm run dev &": the shell has ended and the server is below no agent or host.
func TestArchiveEndsADetachedServerInTheChatsFolder(t *testing.T) {
	lab := newStartedLab(t, idleAgent(), false)
	sub := filepath.Join(lab.chat.Folder, "web")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	server := program("server", thisChat,
		program("server-worker", thisChat),
		program("unmarked-child", ""),
		program("other-child", thatChat),
		treeNode{Name: "tab-child", Session: thisChat, ShellTab: true, OwnGroup: true},
	)
	server.Dir = sub
	lab.detach(server)
	// The agent is gone too, as after an earlier Exit.
	if err := syscall.Kill(lab.pid("agent"), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}

	lab.archive()

	lab.requireEnded("server", "server-worker", "unmarked-child")
	lab.requireLeft("other-child", "tab-child")
}

func TestArchiveLeavesDetachedProgramsItCannotProve(t *testing.T) {
	lab := newStartedLab(t, idleAgent(), false)
	outside := program("outside-folder", thisChat)
	outside.Dir = t.TempDir()
	lab.detach(outside)
	lab.detach(treeNode{Name: "shell-tab", Session: thisChat, ShellTab: true})
	lab.detach(program("other-session", thatChat))
	lab.detach(program("no-session", ""))
	lab.detach(treeNode{Name: "tmux", Session: thisChat, Argv: []string{"tmux"}, Children: []treeNode{program("under-tmux", thisChat)}})
	lab.detach(treeNode{Name: "screen", Session: thisChat, Argv: []string{"SCREEN"}})
	lab.detach(treeNode{Name: "service", Session: thisChat, Argv: []string{"ao", "serve"}, Children: []treeNode{program("under-service", thisChat)}})
	lab.detach(treeNode{Name: "host", Session: thisChat, Argv: []string{"ao-chat-host"}, Children: []treeNode{program("under-host", thisChat)}})

	left := lab.archive()

	lab.requireLeft("outside-folder", "shell-tab", "other-session", "no-session",
		"tmux", "under-tmux", "screen", "service", "under-service", "host", "under-host")
	if !lab.named(left, "outside-folder") {
		t.Errorf("left = %v, want the program outside the folder named", left)
	}
}

func TestArchiveLeavesADetachedServerWithoutProof(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*startedLab)
		named  bool
	}{
		"no folder of its own":       {func(l *startedLab) { l.chat.Folder = "" }, true},
		"started before the session": {func(l *startedLab) { l.chat.Created = time.Now().Add(time.Hour) }, false},
		"another user's": {func(l *startedLab) {
			read, server := l.ops.launch, l.pid("server")
			l.ops.launch = func(pid int) (launched, error) {
				p, err := read(pid)
				if pid == server {
					p.uid++
				}
				return p, err
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newStartedLab(t, idleAgent(), false)
			lab.detach(program("server", thisChat))
			tc.change(lab)

			left := lab.archive()

			lab.requireLeft("server")
			if tc.named && !lab.named(left, "server") {
				t.Errorf("left = %v, want the server named", left)
			}
		})
	}
}

func TestArchiveNeverSignalsAReusedPIDOfADetachedServer(t *testing.T) {
	lab := newStartedLab(t, idleAgent(), false)
	lab.detach(program("reused", thisChat))
	lab.detach(program("server", thisChat))
	reused, identities := lab.pid("reused"), lab.ops.identities
	var listed atomic.Bool
	lab.ops.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
		all, err := identities(ctx)
		if now, ok := all[reused]; ok && listed.Load() {
			now.Start += "-later"
			all[reused] = now
		}
		return all, err
	}
	end, _ := lab.list()
	listed.Store(true)

	end(context.Background())

	lab.requireEnded("server")
	lab.requireLeft("reused")
}

// A lookup that fails or hangs ends nothing and holds the archive only briefly.
func TestArchiveDoesNotWaitForAFailedOrSlowLookup(t *testing.T) {
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	for name, identities := range map[string]func(context.Context) (map[int]procmem.Identity, error){
		"failed": func(context.Context) (map[int]procmem.Identity, error) { return nil, errors.New("no process table") },
		"slow": func(context.Context) (map[int]procmem.Identity, error) {
			select {
			case <-release:
			case <-time.After(8 * time.Second):
			}
			return nil, errors.New("answered too late")
		},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newStartedLab(t, idleAgent(), false)
			lab.ops.identities, lab.ops.budget = identities, 200*time.Millisecond
			began := time.Now()

			end, _, err := listStarted(context.Background(), lab.chat, lab.ops)
			ended, endErr := end(context.Background())

			if err == nil || endErr != nil || len(ended) != 0 || time.Since(began) > 5*time.Second {
				t.Fatalf("list = %v, end = %v %v after %v; want an error at once and nothing ended", err, ended, endErr, time.Since(began))
			}
		})
	}
}

// On a Linux desktop a program that loses its parent goes to the user's own
// "systemd --user" instead of process 1. No other process that adopts counts.
func TestArchiveTakesOnlyTheUsersOwnSystemdForALostParent(t *testing.T) {
	systemd := []string{"/usr/lib/systemd/systemd", "--user"}
	for name, tc := range map[string]struct {
		argv             []string
		uid              int
		underOne, ending bool
	}{
		"the user's own":      {argv: systemd, uid: os.Getuid(), underOne: true, ending: true},
		"another user's":      {argv: systemd, uid: os.Getuid() + 1, underOne: true},
		"not under process 1": {argv: systemd, uid: os.Getuid()},
		"another adopter":     {argv: []string{"/usr/bin/supervisord"}, uid: os.Getuid(), underOne: true},
	} {
		t.Run(name, func(t *testing.T) {
			lab := newStartedLab(t, idleAgent(), false)
			lab.start(treeNode{Name: "adopter"})
			lab.detach(program("server", thisChat))
			adopter, server := lab.pid("adopter"), lab.pid("server")
			identities, launch := lab.ops.identities, lab.ops.launch
			lab.ops.identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
				all, err := identities(ctx)
				if identity, ok := all[server]; ok {
					identity.PPID = adopter
					all[server] = identity
				}
				if identity, ok := all[adopter]; ok && tc.underOne {
					identity.PPID = 1
					all[adopter] = identity
				}
				return all, err
			}
			lab.ops.launch = func(pid int) (launched, error) {
				if pid == adopter {
					return launched{exe: tc.argv[0], argv: tc.argv, uid: tc.uid}, nil
				}
				return launch(pid)
			}

			lab.archive()

			if tc.ending {
				lab.requireEnded("server")
			} else {
				lab.requireLeft("server")
			}
		})
	}
}

// One folder lookup that hangs leaves that program, not the others.
func TestArchiveLeavesOnlyTheProgramWhoseFolderIsSlowToRead(t *testing.T) {
	lab := newStartedLab(t, idleAgent(), false)
	lab.detach(program("server", thisChat))
	lab.detach(program("watcher", thisChat))
	// Whichever folder is read first hangs, so the other is always read after it.
	// Both are answered here: a real read on a busy machine can take longer than
	// the short budget below.
	hung := 0
	lab.ops.workingDir = func(ctx context.Context, pid int) (string, error) {
		if hung == 0 {
			hung = pid
			<-ctx.Done()
			return "", ctx.Err()
		}
		return lab.chat.Folder, ctx.Err()
	}
	lab.ops.folderBudget = 100 * time.Millisecond

	left := lab.archive()

	slow, other := "server", "watcher"
	if hung == lab.pid(other) {
		slow, other = other, slow
	}
	lab.requireEnded(other)
	lab.requireLeft(slow)
	if !lab.named(left, slow) {
		t.Errorf("left = %v, want the slow one named", left)
	}
}
