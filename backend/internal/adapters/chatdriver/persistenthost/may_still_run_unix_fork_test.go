//go:build !windows

package persistenthost

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/proctree"
)

func expectMayStillRun(t *testing.T, cfg Config, want bool) {
	t.Helper()
	if got, _ := MayStillRun(cfg.DataDir, cfg.SessionID); got != want {
		t.Fatalf("MayStillRun = %v, want %v", got, want)
	}
}

func writeHostFile(t *testing.T, cfg Config, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(cfg.DataDir, "chat-hosts", cfg.SessionID, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// recordedBeforeRestart makes cfg's own records ones of an earlier boot.
func recordedBeforeRestart(t *testing.T, cfg Config) {
	t.Helper()
	editDescriptor(t, cfg, func(d map[string]any) {
		if d["providerStart"] != nil {
			d["providerStart"] = earlierBoot(t) + " 1"
		}
	})
	for _, path := range launchRecords(t, cfg) {
		record := map[string]any{}
		if err := readLaunchJSON(path, &record); err != nil {
			t.Fatal(err)
		}
		record["bootId"] = earlierBoot(t)
		b, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAnAgentMayRunUntilItIsProvenGone(t *testing.T) {
	t.Run("nothing was ever started here", func(t *testing.T) {
		expectMayStillRun(t, Config{DataDir: t.TempDir(), SessionID: "never"}, false)
	})
	t.Run("the chat was stopped", func(t *testing.T) {
		cfg, _, _, _ := startOrphanableHost(t, outlivesItsHost)
		expectMayStillRun(t, cfg, true)
		if err := Shutdown(context.Background(), cfg.DataDir, cfg.SessionID); err != nil {
			t.Fatal(err)
		}
		expectMayStillRun(t, cfg, false)
	})
	t.Run("the host was killed, later its agent", func(t *testing.T) {
		cfg, d, agent, _ := startOrphanableHost(t, outlivesItsHost)
		killHost(t, d.PID)
		expectMayStillRun(t, cfg, true)
		if !processalive.Alive(agent) {
			t.Fatal("the look ended the agent")
		}
		killGroup(t, agent)
		expectMayStillRun(t, cfg, false)
	})
	t.Run("a stop ends what a killed host left", func(t *testing.T) {
		cfg, d, _, _ := startOrphanableHost(t, outlivesItsHost)
		killHost(t, d.PID)
		requireStopPasses(t, cfg, d.PID)
		expectMayStillRun(t, cfg, false)
	})
	t.Run("a shared host was killed, later its agent", func(t *testing.T) {
		cfg, agent := startSharedSessions(t)
		expectMayStillRun(t, cfg, true)
		killGroup(t, agent)
		expectMayStillRun(t, cfg, false)
	})
	t.Run("a forced end left a process", func(t *testing.T) {
		cfg, d, agent, _ := startOrphanableHost(t, outlivesItsHost)
		killHost(t, d.PID)
		killGroup(t, agent)
		if err := SaveLeftovers(cfg.DataDir, cfg.SessionID, []proctree.Process{{PID: os.Getpid(), Start: "now"}}); err != nil {
			t.Fatal(err)
		}
		expectMayStillRun(t, cfg, true)
	})
}

// The advice to restart the computer holds: no whole record from before counts.
func TestNoAgentRunsFromBeforeAComputerRestart(t *testing.T) {
	forgetAgent := func(t *testing.T, cfg Config) {
		editDescriptor(t, cfg, func(d map[string]any) {
			delete(d, "providerPid")
			delete(d, "providerStart")
			delete(d, "hostStart")
		})
	}
	for name, older := range map[string]bool{"own host": false, "own host of an older build": true} {
		t.Run(name, func(t *testing.T) {
			cfg, d, _, _ := startOrphanableHost(t, outlivesItsHost)
			killHost(t, d.PID)
			if older {
				forgetAgent(t, cfg)
			}
			expectMayStillRun(t, cfg, true)
			recordedBeforeRestart(t, cfg)
			expectMayStillRun(t, cfg, false)
		})
	}
	t.Run("shared host whose number another process has", func(t *testing.T) {
		cfg, _ := startSharedSessions(t)
		editDescriptor(t, cfg, func(d map[string]any) { d["pid"] = os.Getpid() })
		writeHostFile(t, cfg, "host.lock", strconv.Itoa(os.Getpid()))
		expectMayStillRun(t, cfg, true)
		recordedBeforeRestart(t, cfg)
		(&sharedChats{t: t, dataDir: cfg.DataDir}).hostsFromAnEarlierBoot()
		expectMayStillRun(t, cfg, false)
	})
}

// A damaged record names no agent. It blocks nothing by itself and hides nothing
// that another record names.
func TestADamagedRecordHidesNoAgent(t *testing.T) {
	damageLaunch := func(t *testing.T, cfg Config) {
		for _, path := range launchRecords(t, cfg) {
			writeHostFile(t, cfg, filepath.Base(path), "{")
		}
	}
	damageHalf := func(t *testing.T, cfg Config, hosts bool) {
		for _, path := range launchRecords(t, cfg) {
			if strings.HasSuffix(path, launchReadySuffix) == hosts {
				writeHostFile(t, cfg, filepath.Base(path), "")
			}
		}
	}
	exited := exec.Command("true")
	if err := exited.Run(); err != nil {
		t.Fatal(err)
	}
	gone := exited.Process.Pid
	// launchNow records a launch of this boot.
	launchNow := func(t *testing.T, cfg Config, token string, launcher, hostPID int) {
		boot, err := currentBootIdentity()
		if err != nil {
			t.Fatal(err)
		}
		intent, _ := json.Marshal(launchIntent{Token: token, ParentPID: launcher, BootID: boot})
		writeHostFile(t, cfg, launchIntentPrefix+token+launchIntentSuffix, string(intent))
		if hostPID != 0 {
			ready, _ := json.Marshal(launchReady{Token: token, HostPID: hostPID, BootID: boot})
			writeHostFile(t, cfg, launchIntentPrefix+token+launchReadySuffix, string(ready))
		}
	}
	first, last := strings.Repeat("0", 64), strings.Repeat("f", 64)
	for name, tc := range map[string]struct {
		running, beforeRestart bool
		change                 func(*testing.T, Config)
		want                   bool
	}{
		"host.json, its host runs": {running: true, want: true, change: func(t *testing.T, cfg Config) { writeHostFile(t, cfg, "host.json", "{") }},
		"host.json and one launch record, its host runs": {running: true, want: true, change: func(t *testing.T, cfg Config) {
			writeHostFile(t, cfg, "host.json", "{")
			damageHalf(t, cfg, false)
		}},
		"host.json, before a restart": {beforeRestart: true, change: func(t *testing.T, cfg Config) { writeHostFile(t, cfg, "host.json", "") }},
		"host.json cannot be read": {beforeRestart: true, want: true, change: func(t *testing.T, cfg Config) {
			path := filepath.Join(cfg.DataDir, "chat-hosts", cfg.SessionID, "host.json")
			if err := errors.Join(os.Remove(path), os.Mkdir(path, 0o700)); err != nil {
				t.Fatal(err)
			}
		}},
		"launch records, same boot":        {want: true, change: damageLaunch},
		"launch records, before a restart": {beforeRestart: true, change: damageLaunch},
		"launch records beside a host launched since": {beforeRestart: true, want: true, change: func(t *testing.T, cfg Config) {
			damageLaunch(t, cfg)
			launchNow(t, cfg, first, os.Getpid(), os.Getpid())
			launchNow(t, cfg, last, os.Getpid(), os.Getpid())
		}},
		"none, a launch since has no host yet":            {beforeRestart: true, want: true, change: func(t *testing.T, cfg Config) { launchNow(t, cfg, last, os.Getpid(), 0) }},
		"none, a launch since ended before it had a host": {beforeRestart: true, change: func(t *testing.T, cfg Config) { launchNow(t, cfg, last, gone, 0) }},
		"none, the host of a launch since was killed": {beforeRestart: true, want: true, change: func(t *testing.T, cfg Config) {
			launchNow(t, cfg, last, gone, gone)
		}},
		"the host's half of a launch record, before a restart": {beforeRestart: true, change: func(t *testing.T, cfg Config) { damageHalf(t, cfg, true) }},
		"the host's half of a launch since": {beforeRestart: true, want: true, change: func(t *testing.T, cfg Config) {
			launchNow(t, cfg, last, gone, gone)
			damageHalf(t, cfg, true)
		}},
		"the launcher's half of a launch since, its host runs": {beforeRestart: true, want: true, change: func(t *testing.T, cfg Config) {
			launchNow(t, cfg, last, gone, os.Getpid())
			damageHalf(t, cfg, false)
		}},
		"a launch record cannot be read": {beforeRestart: true, want: true, change: func(t *testing.T, cfg Config) {
			if err := os.Mkdir(filepath.Join(cfg.DataDir, "chat-hosts", cfg.SessionID, launchIntentPrefix+last+launchReadySuffix), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		"none, the process that took the lock since is gone": {beforeRestart: true, change: func(t *testing.T, cfg Config) {
			damageLaunch(t, cfg)
			writeHostFile(t, cfg, "host.lock", strconv.Itoa(gone))
		}},
		"lock, same boot":        {want: true, change: func(t *testing.T, cfg Config) { writeHostFile(t, cfg, "host.lock", "") }},
		"lock, before a restart": {beforeRestart: true, change: func(t *testing.T, cfg Config) { writeHostFile(t, cfg, "host.lock", "") }},
		"none, another process has the lock since": {beforeRestart: true, want: true, change: func(t *testing.T, cfg Config) {
			writeHostFile(t, cfg, "host.lock", strconv.Itoa(os.Getpid()))
		}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, d, _, _ := startOrphanableHost(t, outlivesItsHost)
			if !tc.running {
				killHost(t, d.PID)
			}
			if tc.beforeRestart {
				recordedBeforeRestart(t, cfg)
			}
			tc.change(t, cfg)
			expectMayStillRun(t, cfg, tc.want)
		})
	}
}
