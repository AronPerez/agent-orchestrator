package persistenthost

import (
	"io/fs"
	"os"
	"strconv"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
)

// MayStillRun reports whether something of sessionID's chat may still run: its
// host, its agent or what a forced end left. A chat can read exited while its
// agent runs, because a lost host ends the connection alone. A damaged record
// names no agent, so by itself it is no reason; damaged reports one for the
// host. A record that cannot be read now, or names something alive, is one.
func MayStillRun(dataDir, sessionID string) (mayRun, damaged bool) {
	if _, err := hostDir(dataDir, sessionID); err != nil {
		return false, false // no chat host can be recorded there
	}
	if HasLeftovers(dataDir, sessionID) {
		return true, false
	}
	if KilledWithAgent(dataDir, sessionID) || Gone(dataDir, sessionID) {
		return false, false
	}
	d, err := readDescriptor(dataDir, sessionID)
	boot, _, _ := strings.Cut(d.ProviderStart, " ")
	current, _ := currentBootIdentity()
	if err == nil && !priorBootIdentity(boot, current) || readFailed(err) {
		return true, false
	}
	// No agent of this boot is recorded, but one may have been launched since.
	damaged = err != nil && !errors.Is(err, os.ErrNotExist)
	return launchMayRun(dataDir, sessionID) || lockMayRun(dataDir, sessionID, d.PID), damaged
}

// readFailed tells a record that could not be read, which may pass, from one
// that is absent or was read and is damaged.
func readFailed(err error) bool {
	var failed *fs.PathError
	return errors.As(err, &failed) && !errors.Is(err, os.ErrNotExist)
}

// launchMayRun reports a launch of this boot whose launcher or host runs, or
// whose agent is not proven gone. Each record is judged by itself, so a damaged
// one hides no other.
func launchMayRun(dataDir, sessionID string) bool {
	dir, _ := hostDir(dataDir, sessionID)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	current, bootErr := currentBootIdentity()
	for _, entry := range entries {
		token, _, _ := strings.Cut(strings.TrimPrefix(entry.Name(), launchIntentPrefix), ".")
		if !validLaunchToken(token) {
			continue
		}
		ready, readyErr := readLaunchReady(dataDir, sessionID, token)
		if readyErr == nil {
			if admittedHostOwnershipError(ready, processalive.Exited, currentBootIdentity, providerTreeDiesWithHost()) != nil {
				return true
			}
			continue
		}
		intent, intentErr := readLaunchIntent(dataDir, sessionID, token)
		if readFailed(readyErr) || readFailed(intentErr) {
			return true
		}
		// Without its second record, only the launcher's end shows that no host came of it.
		started := !errors.Is(readyErr, os.ErrNotExist) || !processalive.Exited(intent.ParentPID)
		if intentErr == nil && started && (bootErr != nil || !priorBootIdentity(intent.BootID, current)) {
			return true
		}
	}
	return false
}

// lockMayRun reports a lock held by a process other than before, the host whose
// record is from an earlier boot: its number may be another program's by now.
func lockMayRun(dataDir, sessionID string, before int) bool {
	path, _ := lockPath(dataDir, sessionID)
	b, err := os.ReadFile(path) //nolint:gosec // AO-owned path derived from validated session id.
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	return err == nil && pid > 0 && pid != before && !processalive.Exited(pid)
}
