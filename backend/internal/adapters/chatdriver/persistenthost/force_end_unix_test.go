//go:build !windows

package persistenthost

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

// hang freezes a host this test started, so it answers no stop.
func hang(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
}

func requireNormalStopFails(t *testing.T, cfg Config) {
	t.Helper()
	if err := Shutdown(context.Background(), cfg.DataDir, cfg.SessionID); err == nil {
		t.Fatal("the normal stop passed, want it unconfirmed")
	}
}

func TestForceEndEndsAHungHostAndEverythingUnderIt(t *testing.T) {
	for name, script := range map[string]string{
		"agent ignores the normal stop": `trap '' TERM HUP INT; echo $$ >"$1"; while :; do sleep 1; done`,
		// bash, because a Linux sh turns job control off without a terminal.
		"tool in its own process group": `exec bash -c 'set -m; sleep 600 & echo $! >"$2"; echo $$ >"$1"; wait' sh "$1" "$2"`,
	} {
		t.Run(name, func(t *testing.T) {
			cfg, d, agent, helperFile := startOrphanableHost(t, script)
			helper := 0
			if name == "tool in its own process group" {
				helper = awaitPID(t, helperFile)
				t.Cleanup(func() { _ = syscall.Kill(helper, syscall.SIGKILL) })
				if pgid, err := syscall.Getpgid(helper); err != nil || pgid == agent {
					t.Fatalf("helper group = %d (%v), want one of its own", pgid, err)
				}
			}
			hang(t, d.PID)
			requireNormalStopFails(t, cfg)

			if err := ForceEnd(context.Background(), cfg.DataDir, cfg.SessionID); err != nil || HasLeftovers(cfg.DataDir, cfg.SessionID) {
				t.Fatalf("ForceEnd = %v with leftovers %v; want everything gone", err, HasLeftovers(cfg.DataDir, cfg.SessionID))
			}
			waitUntil(t, "host exit", func() bool { return processalive.Exited(d.PID) })
			if !processGroupGone(agent) {
				t.Fatalf("agent group %d is still running", agent)
			}
			if helper != 0 && !processalive.Exited(helper) {
				t.Fatalf("tool %d is still running", helper)
			}
			// The old conversation is not resumed until the computer restarts, also
			// after the next service start clears the records of ended sessions.
			requireResumeRefused(t, cfg)
			requireStopPasses(t, cfg, d.PID)
			if err := Reconcile(context.Background(), cfg.DataDir, nil); err != nil {
				t.Fatal(err)
			}
			requireResumeRefused(t, cfg)
		})
	}
}

// A pid that went to another process is never signalled.
func TestForceEndNeverSignalsAReusedPID(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	killHost(t, d.PID)
	if err := syscall.Kill(-agent, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "agent exit", func() bool { return processGroupGone(agent) })
	time.Sleep(3 * time.Second) // past the start-time slack
	stranger := func() int {
		cmd := exec.Command("sleep", "600")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		return cmd.Process.Pid
	}
	asHost, asAgent := stranger(), stranger()
	editDescriptor(t, cfg, func(descriptor map[string]any) {
		descriptor["pid"], descriptor["providerPid"] = asHost, asAgent
	})

	if err := ForceEnd(context.Background(), cfg.DataDir, cfg.SessionID); err != nil {
		t.Fatalf("ForceEnd = %v, want nothing of ours left", err)
	}
	if !processalive.Alive(asHost) || !processalive.Alive(asAgent) {
		t.Fatal("a stranger holding a reused pid was signalled")
	}
}

// endsAllBut kills what a forced end asks to, but not pid.
func endsAllBut(pid int) proctree.Hooks {
	hooks := proctree.DefaultHooks()
	kill := hooks.Kill
	hooks.Kill = func(target int) error {
		if target == pid {
			return nil
		}
		return kill(target)
	}
	hooks.Freeze, hooks.Resume, hooks.Wait = nil, nil, 100*time.Millisecond
	return hooks
}

func requireListed(t *testing.T, cfg Config, want ...int) {
	t.Helper()
	listed, err := readLeftovers(cfg.DataDir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	pids := make([]int, 0, len(listed))
	for _, p := range listed {
		pids = append(pids, p.PID)
	}
	slices.Sort(pids)
	slices.Sort(want)
	if !slices.Equal(pids, want) {
		t.Fatalf("listed %v, want %v", pids, want)
	}
}

// What a try cannot end stays listed on disk, and is ended before anything
// counts as gone, also after the host has no record.
func TestForceEndKeepsWhatItCouldNotEnd(t *testing.T) {
	cfg, d, _, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	hang(t, d.PID)

	if err := forceEnd(context.Background(), cfg.DataDir, cfg.SessionID, endsAllBut(d.PID)); err == nil {
		t.Fatal("forceEnd passed with the host still running")
	}
	requireListed(t, cfg, d.PID) // shortened to what is not confirmed gone
	path := leftoversFile(t, cfg)
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("list mode = %v (%v), want readable by the user only", info.Mode(), err)
	}
	var listed []map[string]any
	if b, err := os.ReadFile(path); err != nil || json.Unmarshal(b, &listed) != nil {
		t.Fatalf("read the list: %v", err)
	}
	if keys := slices.Sorted(maps.Keys(listed[0])); !slices.Equal(keys, []string{"pid", "start"}) {
		t.Fatalf("listed fields = %v, want pid and start only", keys)
	}

	descriptor, err := descriptorPath(cfg.DataDir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(descriptor); err != nil {
		t.Fatal(err)
	}
	if err := forceEnd(context.Background(), cfg.DataDir, cfg.SessionID, endsAllBut(d.PID)); err == nil {
		t.Fatal("the next try passed with the host still running")
	}
	if err := ForceEnd(context.Background(), cfg.DataDir, cfg.SessionID); err != nil || HasLeftovers(cfg.DataDir, cfg.SessionID) {
		t.Fatalf("last try = %v with leftovers %v; want the list finished", err, HasLeftovers(cfg.DataDir, cfg.SessionID))
	}
	waitUntil(t, "host exit", func() bool { return processalive.Exited(d.PID) })
}

// A service that dies during the first kill has already listed everything.
func TestForceEndListsEverythingBeforeTheFirstKill(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	hooks := endsAllBut(0)
	hooks.Kill = func(int) error { panic("the service died") }
	func() {
		defer func() { _ = recover() }()
		_ = forceEnd(context.Background(), cfg.DataDir, cfg.SessionID, hooks)
		t.Fatal("nothing was killed")
	}()
	requireListed(t, cfg, d.PID, agent)
}

func leftoversFile(t *testing.T, cfg Config) string {
	t.Helper()
	dir, err := hostDir(cfg.DataDir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	found, err := filepath.Glob(filepath.Join(dir, leftoversPrefix+"*"))
	if err != nil || len(found) != 1 {
		t.Fatalf("lists = %v (%v), want one", found, err)
	}
	return found[0]
}

// A list that cannot be read refuses until the computer restarts, which ended
// whatever it named.
func TestForceEndListsLastOneBoot(t *testing.T) {
	cfg := Config{DataDir: t.TempDir(), SessionID: "chat"}
	save := func() string {
		if err := SaveLeftovers(cfg.DataDir, cfg.SessionID, []proctree.Process{{PID: 4242, Start: "then"}}); err != nil {
			t.Fatal(err)
		}
		return leftoversFile(t, cfg)
	}
	path := save()
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !HasLeftovers(cfg.DataDir, cfg.SessionID) {
		t.Fatal("an unreadable list counts as nothing left")
	}
	if err := ForceEnd(context.Background(), cfg.DataDir, cfg.SessionID); err == nil {
		t.Fatal("ForceEnd passed over an unreadable list")
	}

	earlier := filepath.Join(filepath.Dir(path), leftoversPrefix+"0000000000000000.json")
	if err := os.Rename(path, earlier); err != nil {
		t.Fatal(err)
	}
	if HasLeftovers(cfg.DataDir, cfg.SessionID) {
		t.Fatal("a list from an earlier boot still counts")
	}
	if _, err := os.Stat(earlier); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the earlier boot's list was kept: %v", err)
	}

	path = save()
	if err := os.Truncate(path, 0); err != nil {
		t.Fatal(err)
	}
	if HasLeftovers(cfg.DataDir, cfg.SessionID) {
		t.Fatal("an empty list still counts")
	}
}

// A refused chat archives once the computer has restarted, as the refusal says.
func TestForceEndRefusalEndsWithTheNextBoot(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	hang(t, d.PID)
	requireNormalStopFails(t, cfg)
	if err := forceEnd(context.Background(), cfg.DataDir, cfg.SessionID, endsAllBut(d.PID)); err == nil {
		t.Fatal("forceEnd passed with the host still running")
	}

	// The restart: its processes are gone and every record is from before it.
	killHost(t, d.PID)
	_ = syscall.Kill(-agent, syscall.SIGKILL)
	editDescriptor(t, cfg, func(descriptor map[string]any) {
		descriptor["providerStart"] = earlierBoot(t) + " 1"
	})
	path := leftoversFile(t, cfg)
	if err := os.Rename(path, filepath.Join(filepath.Dir(path), leftoversPrefix+"0000000000000000.json")); err != nil {
		t.Fatal(err)
	}
	requireStopPasses(t, cfg, d.PID)
	if HasLeftovers(cfg.DataDir, cfg.SessionID) {
		t.Fatal("the list outlived the restart")
	}
}

// A process the agent lost as a child is still in its group.
func TestForceEndEndsAProcessTheAgentLost(t *testing.T) {
	cfg, d, agent, helperFile := startOrphanableHost(t, `sh -c 'sleep 600 >/dev/null 2>&1 & echo $!' >"$2"; echo $$ >"$1"; exec sleep 600`)
	lost := awaitPID(t, helperFile)
	t.Cleanup(func() { _ = syscall.Kill(lost, syscall.SIGKILL) })
	hang(t, d.PID)
	if err := ForceEnd(context.Background(), cfg.DataDir, cfg.SessionID); err != nil {
		t.Fatal(err)
	}
	if !processGroupGone(agent) || !processalive.Exited(lost) {
		t.Fatalf("lost process %d of agent %d is still running", lost, agent)
	}
}

// With its leader gone the group cannot be proven to be ours: nothing in it is
// signalled, and the chat is not counted as ended.
func TestForceEndRefusesWhenTheAgentsGroupIsNotEmpty(t *testing.T) {
	cfg, d, agent, helperFile := startOrphanableHost(t, `sleep 600 >/dev/null 2>&1 & echo $! >"$2"; echo $$ >"$1"; wait`)
	member := awaitPID(t, helperFile)
	t.Cleanup(func() { _ = syscall.Kill(member, syscall.SIGKILL) })
	killHost(t, d.PID)
	if err := syscall.Kill(agent, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "leader exit", func() bool { return processalive.Exited(agent) })
	if err := ForceEnd(context.Background(), cfg.DataDir, cfg.SessionID); err == nil {
		t.Fatal("ForceEnd passed with the agent's group still running")
	}
	if !processalive.Alive(member) {
		t.Fatal("a process not proven to be ours was signalled")
	}
}

func TestForceEndRefusesWithNothingRecorded(t *testing.T) {
	if err := ForceEnd(context.Background(), t.TempDir(), "never-started"); err == nil {
		t.Fatal("ForceEnd passed with no process to prove anything about")
	}
}

func TestForceEndRefusesAKilledHostWithNoRecordOfItsAgent(t *testing.T) {
	cfg, d, agent, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	killHost(t, d.PID)
	editDescriptor(t, cfg, func(descriptor map[string]any) {
		delete(descriptor, "providerPid")
		delete(descriptor, "providerStart")
	})
	if err := ForceEnd(context.Background(), cfg.DataDir, cfg.SessionID); err == nil {
		t.Fatal("ForceEnd passed for an agent it cannot find")
	}
	if !processalive.Alive(agent) {
		t.Fatal("an unrecorded agent was signalled")
	}
}

// Never signal this service itself, even if it shows up under a host.
func TestForceEndRefusesATreeHoldingThisProcess(t *testing.T) {
	cfg, d, _, _ := startOrphanableHost(t, `echo $$ >"$1"; exec sleep 600`)
	hooks := proctree.DefaultHooks()
	read := hooks.Identities
	hooks.Identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
		identities, err := read(ctx)
		own := identities[os.Getpid()]
		own.PPID = d.PID
		identities[os.Getpid()] = own
		return identities, err
	}
	var signalled []int
	record := func(pid int) error { signalled = append(signalled, pid); return nil }
	hooks.Kill, hooks.Freeze, hooks.Resume = record, nil, nil
	if err := forceEnd(context.Background(), cfg.DataDir, cfg.SessionID, hooks); err == nil || len(signalled) != 0 {
		t.Fatalf("forceEnd = %v, signalled %v; want a refusal that signals nothing", err, signalled)
	}
}

// sharedPool starts a healthy shared host for the chats ids and returns how to
// ask it something through the last of them.
func sharedPool(t *testing.T, ids ...string) (cfg Config, host, agent int, asks func()) {
	t.Helper()
	cfg = Config{
		ShareCodex: true, DataDir: t.TempDir(), Workdir: t.TempDir(),
		Env:  append(os.Environ(), "AO_CHAT_HOST_PROVIDER_HELPER=1"),
		Argv: []string{os.Args[0], "-test.run=TestProviderHelper"},
	}
	var last *Transport
	for _, id := range ids {
		cfg.SessionID = id
		transport, err := ConnectOrStart(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = transport.Stdin.Close() })
		last = transport
	}
	d := awaitDescriptor(t, cfg.DataDir, ids[0])
	host, agent = d.PID, d.ProviderPID
	t.Cleanup(func() {
		_ = syscall.Kill(-agent, syscall.SIGKILL)
		_ = syscall.Kill(host, syscall.SIGKILL)
	})
	next := int64(0)
	return cfg, host, agent, func() {
		t.Helper()
		next++
		if got := requestProviderPID(t, last, next, "pid"); got != agent {
			t.Fatalf("answered by %d, want the shared agent %d", got, agent)
		}
	}
}

func TestForceEndRefusesAProcessOtherChatsUse(t *testing.T) {
	cfg, host, agent, asks := sharedPool(t, "leaving", "staying")

	if err := ForceEnd(context.Background(), cfg.DataDir, "leaving"); !errors.Is(err, ErrSharedHost) {
		t.Fatalf("ForceEnd = %v, want ErrSharedHost", err)
	}
	if !processalive.Alive(host) || !processalive.Alive(agent) {
		t.Fatal("a shared process was ended")
	}
	asks() // the other chat still works
}

// A chat that joins before the host is stopped is seen, and the host runs on.
func TestForceEndRefusesAChatThatJoinedMeanwhile(t *testing.T) {
	cfg, _, _, asks := sharedPool(t, "alone")
	hooks := proctree.DefaultHooks()
	freeze := hooks.Freeze
	hooks.Freeze = func(pid int) error {
		d := awaitDescriptor(t, cfg.DataDir, "alone")
		dir := filepath.Join(cfg.DataDir, "chat-hosts", "joiner")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "host.lock"), []byte(strconv.Itoa(d.PID)), 0o600); err != nil {
			t.Fatal(err)
		}
		return freeze(pid)
	}

	if err := forceEnd(context.Background(), cfg.DataDir, "alone", hooks); !errors.Is(err, ErrSharedHost) {
		t.Fatalf("forceEnd = %v, want ErrSharedHost", err)
	}
	asks() // it was let run again
}

func TestForceEndEndsASharedHostThatOnlyThisChatUses(t *testing.T) {
	cfg, host, agent, _ := sharedPool(t, "alone")
	hang(t, host)

	if err := ForceEnd(context.Background(), cfg.DataDir, "alone"); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "host exit", func() bool { return processalive.Exited(host) })
	if !processGroupGone(agent) {
		t.Fatalf("agent group %d is still running", agent)
	}
	requireResumeRefused(t, cfg)
}

// Without a stop signal nobody can be held off joining a shared host.
func TestForceEndRefusesASharedHostThatCannotBeStopped(t *testing.T) {
	cfg, host, agent, asks := sharedPool(t, "alone")
	hooks := proctree.DefaultHooks()
	hooks.Freeze = nil

	if err := forceEnd(context.Background(), cfg.DataDir, "alone", hooks); !errors.Is(err, ErrSharedHost) {
		t.Fatalf("forceEnd = %v, want ErrSharedHost", err)
	}
	if !processalive.Alive(host) || !processalive.Alive(agent) {
		t.Fatal("the shared process was ended")
	}
	asks()
}

// An empty or unreadable record may be another chat's: the host is not ended
// for it, and runs on.
func TestForceEndRefusesWhenAnotherChatCannotBeRuledOut(t *testing.T) {
	cfg, host, _, asks := sharedPool(t, "alone")
	record := filepath.Join(cfg.DataDir, "chat-hosts", "other")
	for name, file := range map[string]string{"empty lock": "host.lock", "half a record": "host.json"} {
		for _, when := range []string{"before the host is stopped", "while it is being stopped"} {
			t.Run(name+" "+when, func(t *testing.T) {
				write := func() {
					if err := os.MkdirAll(record, 0o700); err != nil {
						t.Fatal(err)
					}
					content := map[string]string{"host.lock": "", "host.json": "{"}[file]
					if err := os.WriteFile(filepath.Join(record, file), []byte(content), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				t.Cleanup(func() { _ = os.RemoveAll(record) })
				hooks := proctree.DefaultHooks()
				if freeze := hooks.Freeze; when == "while it is being stopped" {
					hooks.Freeze = func(pid int) error { write(); return freeze(pid) }
				} else {
					write()
				}
				if err := forceEnd(context.Background(), cfg.DataDir, "alone", hooks); !errors.Is(err, ErrSharedHost) {
					t.Fatalf("forceEnd = %v, want ErrSharedHost", err)
				}
				if !processalive.Alive(host) {
					t.Fatal("the shared host was ended")
				}
				asks()
			})
		}
	}
}

// A file last written before the host process started cannot name it, so one
// left by an old crash does not keep every host from being ended.
func TestForceEndIgnoresWhatWasWrittenBeforeTheHostStarted(t *testing.T) {
	for name, tc := range map[string]struct{ file, content string }{
		"an empty lock":                  {"host.lock", ""},
		"half a record":                  {"host.json", "{"},
		"a lock naming the reused pid":   {"host.lock", "%d"},
		"a record naming the reused pid": {"host.json", `{"pid":%d}`},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, host, _, _ := sharedPool(t, "alone")
			record := filepath.Join(cfg.DataDir, "chat-hosts", "other")
			if err := os.MkdirAll(record, 0o700); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(record, tc.file)
			if err := os.WriteFile(path, []byte(strings.Replace(tc.content, "%d", strconv.Itoa(host), 1)), 0o600); err != nil {
				t.Fatal(err)
			}
			old := time.Now().Add(-time.Hour)
			if err := os.Chtimes(path, old, old); err != nil {
				t.Fatal(err)
			}
			if err := ForceEnd(context.Background(), cfg.DataDir, "alone"); err != nil {
				t.Fatal(err)
			}
			waitUntil(t, "host exit", func() bool { return processalive.Exited(host) })
		})
	}
}

// A chat joins a shared host after the host started, so another chat's file can
// be older than this chat's record and still be a live one.
func TestForceEndCountsWhatWasWrittenBeforeThisChatJoined(t *testing.T) {
	cfg, host, _, asks := sharedPool(t, "alone")
	d := awaitDescriptor(t, cfg.DataDir, "alone")
	d.StartedAt = time.Now().Add(time.Hour)
	if err := writeDescriptor(cfg.DataDir, d); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(cfg.DataDir, "chat-hosts", "other")
	if err := os.MkdirAll(record, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(record, "host.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ForceEnd(context.Background(), cfg.DataDir, "alone"); !errors.Is(err, ErrSharedHost) {
		t.Fatalf("ForceEnd = %v, want ErrSharedHost", err)
	}
	if !processalive.Alive(host) {
		t.Fatal("the shared host was ended")
	}
	asks()
}

// Whatever stops a forced end after the host was frozen, the host runs again.
func TestForceEndLetsAStoppedHostRunAgain(t *testing.T) {
	for name, spoil := range map[string]func(*proctree.Hooks, context.CancelFunc){
		"the request is cancelled": func(hooks *proctree.Hooks, cancel context.CancelFunc) {
			freeze := hooks.Freeze
			hooks.Freeze = func(pid int) error { cancel(); return freeze(pid) }
		},
		"processes can no longer be read": func(hooks *proctree.Hooks, _ context.CancelFunc) {
			read, freeze, frozen := hooks.Identities, hooks.Freeze, false
			hooks.Freeze = func(pid int) error { frozen = true; return freeze(pid) }
			hooks.Identities = func(ctx context.Context) (map[int]procmem.Identity, error) {
				if frozen {
					return nil, errors.New("no process list")
				}
				return read(ctx)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _, _, asks := sharedPool(t, "alone")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			hooks := proctree.DefaultHooks()
			spoil(&hooks, cancel)
			if err := forceEnd(ctx, cfg.DataDir, "alone", hooks); err == nil {
				t.Fatal("forceEnd passed")
			}
			asks()
		})
	}
}
