package telemetry

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/aoagents/agent-orchestrator/backend/internal/adapters/telemetry/policyauthority"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// forkDefaultFile records that the fork's opted-out default was applied. The
// desktop app writes the same file (frontend/src/main/telemetry-fork-default.ts).
const forkDefaultFile = "telemetry_fork_default"

// ApplyForkDefault is the fork's consent default: telemetry is off until the
// user turns it on. Upstream reads "no choice yet" as opted in, and the app
// used to write an enabled error-events policy by itself, so both switches are
// set to off once per data dir. A choice made after that is left alone.
func ApplyForkDefault(dataDir string) error {
	marker := filepath.Join(dataDir, forkDefaultFile)
	if _, err := os.Stat(marker); err == nil {
		return nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return errors.Errorf("check telemetry fork default: %w", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return errors.Errorf("create data dir for telemetry fork default: %w", err)
	}
	// The app accepts only this exact record shape and timestamp format.
	policy := fmt.Sprintf(`{"schema_version":1,"events_enabled":false,"consent_generation":%q,"updated_at":%q}`+"\n",
		uuid.NewString(), time.Now().UTC().Format("2006-01-02T15:04:05.000Z"))
	// The marker goes last, so an interrupted run is repeated.
	for _, file := range []struct{ name, content string }{
		{OptOutFile, "1\n"},
		{policyauthority.FileName, policy},
		{forkDefaultFile, "1\n"},
	} {
		if err := writeFileAtomic(filepath.Join(dataDir, file.name), []byte(file.content)); err != nil {
			return errors.Errorf("write telemetry fork default %s: %w", file.name, err)
		}
	}
	return nil
}
