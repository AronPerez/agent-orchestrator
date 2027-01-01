//go:build darwin || linux

package cli

// What the tests with a real terminal host share. This file, the import lab and
// the hung terminal tests use nothing newer than those last tests, so that they
// also build against the code before and fail there.

import (
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

const (
	savingAgentEnv  = "AO_TEST_SAVING_AGENT"
	leavingAgentEnv = "AO_TEST_LEAVING_AGENT"
)

// Started by a terminal session, this binary is the real terminal host or the
// real supervisor, or an agent that needs time to save when it is told to end, or
// one that leaves its supervisor's process group.
func init() {
	if len(os.Args) < 2 {
		return
	}
	switch os.Args[1] {
	case "pty-host", "agent-process":
		if err := Execute(); err != nil {
			PrintError(os.Stderr, err)
			os.Exit(ExitCode(err))
		}
		os.Exit(0)
	case savingAgentEnv:
		told := make(chan os.Signal, 8)
		signal.Notify(told, syscall.SIGHUP, syscall.SIGTERM)
		agentStarted()
		<-told
		time.Sleep(100 * time.Millisecond)
		_ = os.WriteFile(os.Getenv("F")+".saved", nil, 0o600)
		os.Exit(0)
	case leavingAgentEnv:
		var err error
		if os.Args[2] == "session" {
			_, err = syscall.Setsid()
		} else {
			err = syscall.Setpgid(0, 0)
		}
		if err == nil && os.Args[2] == "foreground" {
			signal.Ignore(syscall.SIGTTOU)
			err = unix.IoctlSetPointerInt(0, unix.TIOCSPGRP, os.Getpid())
			signal.Reset(syscall.SIGTTOU)
		}
		if err != nil {
			os.Exit(1)
		}
		agentStarted()
		time.Sleep(time.Minute)
		os.Exit(0)
	}
}

func agentStarted() {
	f := os.Getenv("F")
	_ = os.WriteFile(f+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o600)
	_ = os.Rename(f+".tmp", f)
}

const (
	agentRuns       = `echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; exec sleep 60`
	stubbornAgent   = `trap "" HUP TERM; ` + agentRuns
	terminatedAgent = `trap "" HUP; ` + agentRuns
	readingAgent    = `trap "" HUP; echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; cat > /dev/null; exit 3`
	crashingAgent   = `echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; n=0; while [ ! -e "$F.crash" ] && [ $n -lt 3000 ]; do sleep 0.02; n=$((n+1)); done; exit 3`
	// It goes on after a terminate, and says that it heard of it.
	busyAgent = `trap "" HUP; trap ': > "$F.told"' TERM; echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; n=0; while [ $n -lt 3000 ]; do sleep 0.02; n=$((n+1)); done`
	// Its command stays in its process group and is never told by the agent.
	agentWithCommand = `sleep 60 & echo $! > "$F.command"; echo $$ > "$F.tmp"; mv "$F.tmp" "$F"; wait`
)

func readPID(path string) int {
	data, _ := os.ReadFile(path)
	pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
	return pid
}

func waitFor(t *testing.T, what string, done func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !done(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}
