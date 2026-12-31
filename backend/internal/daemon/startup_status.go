package daemon

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/agent/hookutil"
	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// startupStatus is starting.json beside the run file. It tells the desktop app
// why a daemon that has not opened its port yet is still starting.
type startupStatus struct {
	path string // "" disables it
	pid  int
	now  func() time.Time
}

type startupStatusFile struct {
	PID       int    `json:"pid"`
	Phase     string `json:"phase"`
	Percent   *int64 `json:"percent,omitempty"`
	UpdatedAt string `json:"updatedAt"`
}

func newStartupStatus(runFilePath string) *startupStatus {
	s := &startupStatus{pid: os.Getpid(), now: time.Now}
	if runFilePath != "" {
		s.path = filepath.Join(filepath.Dir(runFilePath), "starting.json")
	}
	return s
}

// reportCopy records the progress of the pre-update database copy. A finished
// copy removes the file, so the app stops saying a backup runs while migrations
// do. Write errors are ignored: a status file must never fail startup.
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
		percent := min(max(p.Done*100/p.Total, 0), 100)
		status.Percent = &percent
	}
	data, err := json.Marshal(status)
	if err != nil {
		return
	}
	_ = hookutil.AtomicWriteFile(s.path, data, 0o600)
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
	_ = os.Remove(s.path)
}
