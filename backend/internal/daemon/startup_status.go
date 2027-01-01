package daemon

import (
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/hookutil"
	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// startupHeartbeat is well inside the 15 seconds after which the app ignores a status.
const startupHeartbeat = 5 * time.Second

const lockWaitPhase = "lock_wait"

// startupStatus is starting.json beside the run file. It tells the desktop app
// why a daemon that has not opened its port yet is still starting.
type startupStatus struct {
	path string // "" disables it
	pid  int
	now  func() time.Time
	log  *slog.Logger // nil disables logging

	mu        sync.Mutex         // held for every write and removal of the file
	current   *startupStatusFile // nil unless a lock wait or a copy runs
	heartbeat *time.Timer

	// Set by the first failure of each kind, so reports that arrive every
	// second do not repeat the line.
	writeFailed  bool
	removeFailed bool
}

type startupStatusFile struct {
	PID       int    `json:"pid"`
	Phase     string `json:"phase"`
	Percent   *int64 `json:"percent,omitempty"`
	UpdatedAt string `json:"updatedAt"`
}

func newStartupStatus(runFilePath string, log *slog.Logger) *startupStatus {
	s := &startupStatus{pid: os.Getpid(), now: time.Now, log: log}
	if runFilePath != "" {
		s.path = filepath.Join(filepath.Dir(runFilePath), "starting.json")
	}
	return s
}

// reportCopy records the progress of the pre-update database copy. A finished
// copy removes the file, so the app stops saying a backup runs while migrations
// do. A status file must never fail startup, so a failure is only logged, once.
func (s *startupStatus) reportCopy(p sqlite.UpdateCopyProgress) {
	if s == nil || s.path == "" {
		return
	}
	if p.Finished {
		s.clear()
		return
	}
	status := &startupStatusFile{PID: s.pid, Phase: "database_backup"}
	if p.Total > 0 {
		// 99 at most: the copy is still being saved, and a finished one removes the file.
		percent := min(max(p.Done*100/p.Total, 0), 99)
		status.Percent = &percent
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = status
	s.writeCurrent()
}

// reportLockWait says that this process waits for another one to release the data dir.
func (s *startupStatus) reportLockWait() {
	if s == nil || s.path == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = &startupStatusFile{PID: s.pid, Phase: lockWaitPhase}
	s.writeCurrent()
}

// writeCurrent also schedules the next heartbeat. The caller holds s.mu.
func (s *startupStatus) writeCurrent() {
	s.current.UpdatedAt = s.now().UTC().Format(time.RFC3339)
	data, err := json.Marshal(s.current)
	switch {
	case err != nil:
	case s.current.Phase == lockWaitPhase:
		err = s.writeLockWait(data)
	default:
		// No sync: it would slow the copy, and a file lost in a crash is stale anyway.
		err = hookutil.AtomicWriteFileNoSync(s.path, data, 0o600)
	}
	if err != nil {
		s.warnOnce(&s.writeFailed, "could not write the startup status file", err)
	}
	if s.heartbeat == nil {
		s.heartbeat = time.AfterFunc(startupHeartbeat, s.beat)
	} else {
		s.heartbeat.Reset(startupHeartbeat)
	}
}

// writeLockWait never replaces another process's backup status. It overwrites in place at
// one length, so a concurrent reader gets complete text, at most with the time mixed.
func (s *startupStatus) writeLockWait(data []byte) error {
	data = fmt.Appendf(nil, "%-128s", data)
	file, err := os.OpenFile(s.path, os.O_RDWR, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return s.createLockWait(data)
	}
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	old, err := io.ReadAll(file)
	if err != nil {
		return err
	}
	var status startupStatusFile
	if json.Unmarshal(old, &status) != nil || status.Phase != lockWaitPhase {
		return nil
	}
	_, err = file.WriteAt(data, 0)
	return err
}

// createLockWait links the file into place: unlike a rename, that fails if one appeared meanwhile.
func (s *startupStatus) createLockWait(data []byte) error {
	tmp := fmt.Sprintf("%s.%d", s.path, s.pid)
	defer func() { _ = os.Remove(tmp) }()
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	if err := os.Link(tmp, s.path); !errors.Is(err, fs.ErrExist) {
		return err
	}
	return nil
}

func (s *startupStatus) beat() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current != nil {
		s.writeCurrent()
	}
}

// clear ends the heartbeat and removes the status file if this process wrote it.
func (s *startupStatus) clear() {
	if s == nil || s.path == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.current = nil // a heartbeat that fires from here on writes nothing
	s.removeFile(func(pid int) bool { return pid == s.pid })
}

// clearLeftover removes the status file of a process that has exited. The lock alone
// is not proof: a daemon with another data dir can share the run file's folder.
func (s *startupStatus) clearLeftover(lock *datadirlock.Lock) {
	if s == nil || s.path == "" || lock == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.removeFile(processalive.Exited)
}

func (s *startupStatus) removeFile(writtenBy func(pid int) bool) {
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var status startupStatusFile
	if json.Unmarshal(data, &status) != nil || !writtenBy(status.PID) {
		return
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.warnOnce(&s.removeFailed, "could not remove the startup status file", err)
	}
}

func (s *startupStatus) warnOnce(logged *bool, msg string, err error) {
	if *logged || s.log == nil {
		return
	}
	*logged = true
	s.log.Warn(msg, "path", s.path, "err", err)
}
