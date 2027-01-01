package daemon

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/storage/sqlite"
)

// A clone reports only its start and end, and the app drops a status older than 15 s.
func TestStartupStatusStaysDuringASilentClone(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, path := testStartupStatus(t)
		s.now = time.Now
		s.reportCopy(sqlite.UpdateCopyProgress{})
		for silent := range 10 * 60 { // seconds on the fake clock
			time.Sleep(time.Second)
			got := readStartupStatus(t, path)
			updatedAt, err := time.Parse(time.RFC3339, got["updatedAt"].(string))
			if err != nil {
				t.Fatal(err)
			}
			_, percent := got["percent"]
			if age := time.Since(updatedAt); age > 15*time.Second || percent || got["phase"] != "database_backup" {
				t.Fatalf("after %d s of a clone the status is %s old: %v", silent+1, age, got)
			}
		}
		s.reportCopy(sqlite.UpdateCopyProgress{Method: "clone", Finished: true})
		requireNoStartupStatus(t, path, "once the clone finished")
	})
}
