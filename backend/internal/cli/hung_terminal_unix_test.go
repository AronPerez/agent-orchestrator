//go:build darwin || linux

package cli

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/runtime/conpty"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
	"github.com/aoagents/agent-orchestrator/backend/internal/ports"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/review"
)

// The service stopped during an import, after the agent had started, and then the
// agent's terminal hangs. A cancel that reports success has ended that agent.
func TestCancelOfAHungTerminalEndsTheImportedAgent(t *testing.T) {
	l := newImportLab(t)
	l.started = func() error { runtime.Goexit(); return nil } // The service stops here.
	svc, _ := l.daemon()
	stopped := make(chan struct{})
	go func() { defer close(stopped); _ = l.importMove(svc) }()
	<-stopped
	if err := syscall.Kill(l.host, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	svc, _ = l.daemon()
	l.requireGone(svc.CancelMoveHere(context.Background(), "m-1"))
}

// stubbornReviewer starts agents that ignore hangup and terminate. The n-th one
// writes its process number to the file n in dir.
type stubbornReviewer struct {
	dir     string
	started int
}

func (r *stubbornReviewer) Reviewer(domain.ReviewerHarness) (ports.Reviewer, bool) { return r, true }

func (r *stubbornReviewer) ReviewCommand(context.Context, ports.ReviewInvocation) (ports.ReviewCommandSpec, error) {
	r.started++
	return ports.ReviewCommandSpec{
		Argv: []string{"/bin/sh", "-c", stubbornAgent},
		Env:  map[string]string{"F": filepath.Join(r.dir, strconv.Itoa(r.started))},
	}, nil
}

func (*stubbornReviewer) ReviewMessage(context.Context, ports.ReviewInvocation) (string, error) {
	return "", nil
}

// A review with another model or effort replaces the reviewer's terminal. One
// that hangs must not leave its agent running beside the new one.
func TestReviewerReplacingAHungOneEndsItsAgent(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(daemon.Close)
	runFile := filepath.Join(dir, "running.json")
	writeRunFileFor(t, testConfig{runFile: runFile}, daemon)
	rt := conpty.New(conpty.Options{RunFilePath: runFile})
	t.Cleanup(func() { conpty.New(conpty.Options{}) })
	reviewer := &stubbornReviewer{dir: dir}
	launcher := review.NewLauncher(reviewer, rt, dir, review.WithRunFilePath(runFile),
		review.WithExecutable(func() (string, error) { return os.Args[0], nil }))
	start := func(launch string) (agent, host int) {
		t.Helper()
		result, err := launcher.Spawn(ctx, review.LaunchSpec{
			RunID: "run-1", BatchID: launch, ReviewSessionID: "review-1", LaunchID: launch,
			WorkerID: "mer-1", ProjectID: "mer", Harness: "test", WorkspacePath: dir,
		})
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(dir, strconv.Itoa(reviewer.started))
		waitFor(t, "the reviewer's agent to start", func() bool { agent = readPID(file); return agent != 0 })
		t.Cleanup(func() { _ = syscall.Kill(agent, syscall.SIGKILL) })
		roots, err := rt.ProcessRootPIDs(ctx, ports.RuntimeHandle{ID: result.HandleID})
		if err != nil || len(roots) != 1 {
			t.Fatalf("terminal host = %v, %v", roots, err)
		}
		t.Cleanup(func() { _ = syscall.Kill(roots[0], syscall.SIGKILL) })
		// Runs first. The agent's supervisor leads its group: left alone, it can
		// still report the agent's end into dir while dir is being removed.
		t.Cleanup(func() {
			supervisor, err := syscall.Getpgid(agent)
			if err != nil || supervisor <= 1 || supervisor == syscall.Getpgrp() {
				return
			}
			_ = syscall.Kill(-supervisor, syscall.SIGKILL)
			waitFor(t, "the reviewer's supervisor to end", func() bool { return !processalive.Alive(supervisor) })
		})
		return agent, roots[0]
	}
	old, host := start("launch-1")
	if err := syscall.Kill(host, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	replacement, _ := start("launch-2")
	if processalive.Alive(old) || !processalive.Alive(replacement) {
		t.Fatalf("the old reviewer's agent runs %t and the new one's %t, want only the new one", processalive.Alive(old), processalive.Alive(replacement))
	}
}
