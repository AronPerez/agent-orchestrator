package daemon

import (
	"encoding/json"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/hookutil"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// startupStatus is starting.json beside the run file. It tells the desktop app
// why a daemon that has not opened its port yet is still starting.
type startupStatus struct {
	path string // "" disables it
	pid  int
	now  func() time.Time
	log  *slog.Logger // nil disables logging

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
	status := startupStatusFile{PID: s.pid, Phase: "database_backup", UpdatedAt: s.now().UTC().Format(time.RFC3339)}
	if p.Total > 0 {
		// 99 at most: the copy is still being saved, and a finished one removes the file.
		percent := min(max(p.Done*100/p.Total, 0), 99)
		status.Percent = &percent
	}
	data, err := json.Marshal(status)
	if err == nil {
		// No sync: it would slow the copy, and a file lost in a crash is stale anyway.
		err = hookutil.AtomicWriteFileNoSync(s.path, data, 0o600)
	}
	if err != nil {
		s.warnOnce(&s.writeFailed, "could not write the startup status file", err)
	}
}

// clear removes the status file if this process wrote it.
func (s *startupStatus) clear() {
	if s == nil || s.path == "" {
		return
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		return
	}
	var status startupStatusFile
	if json.Unmarshal(data, &status) != nil || status.PID != s.pid {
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
