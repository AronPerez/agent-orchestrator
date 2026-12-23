//go:build !windows

package persistenthost

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strconv"
	"syscall"
	"testing"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

func killHost(t *testing.T, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "chat host exit", func() bool { return processalive.Exited(pid) })
}

func TestOnlyHostExitedForAKilledHost(t *testing.T) {
	ctx := context.Background()
	cfg, _, d, _ := startFencedHost(t, "exited-host")
	killHost(t, d.PID)

	gone := Shutdown(ctx, cfg.DataDir, cfg.SessionID)
	if pid, only := OnlyHostExited(gone); !only || pid != d.PID || !errors.Is(gone, ErrOwnershipInconclusive) {
		t.Fatalf("Shutdown = %v (only host exited %v, pid %d), want host %d reported exited", gone, only, pid, d.PID)
	}
	// Resume stays blocked, before and after a stop attempt.
	if _, err := ConnectOrStart(ctx, cfg); !errors.Is(err, ErrOwnershipInconclusive) {
		t.Fatalf("ConnectOrStart = %v, want the killed host to stay fenced", err)
	}
	if len(launchRecords(t, cfg)) == 0 {
		t.Fatal("reporting the host exited removed its launch records")
	}

	other := errors.New("disk full")
	for name, tc := range map[string]struct {
		err  error
		only bool
	}{
		"nothing":                 {},
		"another failure":         {err: other},
		"joined to another":       {err: errors.Join(gone, other)},
		"another joined to it":    {err: errors.Join(other, gone)},
		"twice":                   {err: errors.Join(gone, gone), only: true},
		"plain inconclusive host": {err: ErrOwnershipInconclusive},
	} {
		if _, only := OnlyHostExited(tc.err); only != tc.only {
			t.Errorf("%s: only host exited = %v, want %v", name, only, tc.only)
		}
	}

	// A second record naming a running process, then a lock naming one.
	token, err := reserveLaunchIntent(cfg.DataDir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := publishLaunchReady(cfg.DataDir, cfg.SessionID, token, os.Getpid()); err != nil {
		t.Fatal(err)
	}
	// Records are probed in map order, so ask often enough to meet both orders.
	for range 40 {
		err := Shutdown(ctx, cfg.DataDir, cfg.SessionID)
		if _, only := OnlyHostExited(err); only || !errors.Is(err, ErrOwnershipInconclusive) {
			t.Fatalf("with a second, live record: Shutdown = %v, want it refused", err)
		}
	}
	clearLaunchIntent(cfg.DataDir, cfg.SessionID, token)
	lock, err := lockPath(cfg.DataDir, cfg.SessionID)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(lock, []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		t.Fatal(err)
	}
	err = Shutdown(ctx, cfg.DataDir, cfg.SessionID)
	if _, only := OnlyHostExited(err); err == nil || only {
		t.Fatalf("with a live lock holder: Shutdown = %v, want it refused", err)
	}
}

func TestRunningHostIsNotReportedExited(t *testing.T) {
	for name, hang := range map[string]func(t *testing.T, cfg Config, d Descriptor){
		"frozen": func(t *testing.T, _ Config, d Descriptor) {
			if err := syscall.Kill(d.PID, syscall.SIGSTOP); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = syscall.Kill(d.PID, syscall.SIGCONT) })
		},
		"will not stop": func(t *testing.T, cfg Config, d Descriptor) {
			d.Token = "not-its-token"
			b, err := json.Marshal(d)
			if err != nil {
				t.Fatal(err)
			}
			path, err := descriptorPath(cfg.DataDir, cfg.SessionID)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, b, 0o600); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, _, d, _ := startFencedHost(t, "running-host")
			hang(t, cfg, d)
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			err := Shutdown(ctx, cfg.DataDir, cfg.SessionID)
			if _, only := OnlyHostExited(err); err == nil || only {
				t.Fatalf("Shutdown = %v, want a failure that is not an exited host", err)
			}
		})
	}
}
