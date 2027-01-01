package sqlite

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/daemonmeta"
	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/fspath"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/procmem"
)

const (
	hostUpdateRecordName = ".ao-update.json"
	hostUpdateStateName  = ".ao-update-state.json"
)

var hostReleaseName = regexp.MustCompile(`^\d{14}-\d+$`)

type hostUpdateRecord struct {
	DataDir         string         `json:"data_dir"`
	Release         string         `json:"release,omitempty"`
	Candidate       updateCopyFile `json:"candidate"`
	CandidateDigest string         `json:"candidate_digest,omitempty"`
	Build           string         `json:"build"`
	SelectedPath    string         `json:"selected_path,omitempty"`
	Selected        updateCopyFile `json:"selected,omitempty"`
	PreviousPath    string         `json:"previous_path,omitempty"`
	Previous        updateCopyFile `json:"previous,omitempty"`
	PreviousPID     int            `json:"previous_pid,omitempty"`
	PreviousBorn    time.Time      `json:"previous_started_at,omitempty"`
	Desktop         bool           `json:"desktop,omitempty"`
	LockUnsupported bool           `json:"lock_unsupported,omitempty"`
}

type hostUpdateState struct {
	PID           int                       `json:"pid"`
	PreparedOnly  bool                      `json:"prepared_only,omitempty"`
	Snapshot      updateCopyReceipt         `json:"snapshot"`
	Superseded    *updateCopyReceipt        `json:"superseded,omitempty"`
	Ledger        string                    `json:"source_ledger,omitempty"`
	Initial       map[string]updateCopyFile `json:"initial,omitempty"`
	BeforeWriter  bool                      `json:"before_writer,omitempty"`
	Failed        map[string]updateCopyFile `json:"failed,omitempty"`
	Ready         bool                      `json:"ready,omitempty"`
	Converted     string                    `json:"converted,omitempty"`
	Prepared      updateCopyFile            `json:"prepared,omitempty"`
	ConvertedFile updateCopyFile            `json:"converted_file,omitempty"`
	Restored      bool                      `json:"restored,omitempty"`
	// Moved holds, until the swap is recorded, the stamp each failed file had right after a
	// restore moved it aside, by suffix; "" is ao.db itself.
	Moved map[string]updateCopyFile `json:"moved,omitempty"`
}

// HostUpdateStartup tracks the selected candidate and its durable recovery state.
type HostUpdateStartup struct {
	release string
	record  hostUpdateRecord
	state   hostUpdateState
}

func hostRelease(executable string) (string, error) {
	path, err := filepath.EvalSymlinks(executable)
	if err != nil {
		return "", err
	}
	release := filepath.Dir(filepath.Dir(filepath.Dir(path)))
	if path != releaseExecutable(release) || !hostReleaseName.MatchString(filepath.Base(release)) || filepath.Base(filepath.Dir(release)) != "releases" {
		return "", nil
	}
	return release, nil
}

func releaseExecutable(release string) string {
	return filepath.Join(release, "resources", "daemon", "ao")
}

// PreviousHostExecutable verifies that the previous binary belongs to the same host installation.
func PreviousHostExecutable(executable, previousExecutable string) (string, error) {
	release, err := hostRelease(executable)
	if err != nil || release == "" {
		return "", err
	}
	previous, err := hostRelease(previousExecutable)
	if err != nil {
		return "", err
	}
	if previous == "" || previous == release || filepath.Dir(previous) != filepath.Dir(release) {
		return "", nil
	}
	return releaseExecutable(previous), nil
}

// SelectedHostExecutable finds the recognized previous release that the host still selects.
func SelectedHostExecutable(executable string) (string, error) {
	release, err := hostRelease(executable)
	if err != nil || release == "" {
		return "", err
	}
	selected, err := PreviousHostExecutable(executable, releaseExecutable(filepath.Join(filepath.Dir(filepath.Dir(release)), "current")))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return selected, err
}

// PreviouslyServingHostExecutable finds the verified predecessor recorded by a staged release.
func PreviouslyServingHostExecutable(executable, selectedExecutable string, pid int) (string, error) {
	selected, err := hostRelease(selectedExecutable)
	if err != nil || selected == "" {
		return "", err
	}
	var pending hostUpdateRecord
	if err := readHostUpdateFile(filepath.Join(selected, hostUpdateRecordName), &pending); err != nil {
		return "", err
	}
	if pending.PreviousPID != pid || pending.PreviousPath == "" {
		return "", nil
	}
	previous, err := PreviousHostExecutable(executable, releaseExecutable(pending.PreviousPath))
	if err != nil || previous == "" {
		return "", err
	}
	stamp, err := statUpdateCopyFile(previous)
	if err != nil || stamp != pending.Previous {
		return "", err
	}
	return previous, nil
}

// RecordHostUpdate prepares a release and reports whether the filesystem lacks file locking.
func RecordHostUpdate(executable, dataDir, previousExecutable string, previousPID int, desktop bool) (bool, error) {
	if !hostUpdateRestoreSupported {
		return false, errUpdateCopyIdentity
	}
	release, err := hostRelease(executable)
	if err != nil {
		return false, err
	}
	if release == "" {
		return false, errors.New("update candidate is not a managed host release")
	}
	data, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return false, errors.Errorf("locate update data directory: %w", err)
	}
	lockErr := datadirlock.CheckSupported(data)
	lockUnsupported := errors.Is(lockErr, datadirlock.ErrUnsupported)
	if lockErr != nil && !lockUnsupported {
		return false, errors.Errorf("cannot prepare host update before verifying data directory lock support: %w", lockErr)
	}
	candidate, err := statUpdateCopyFile(releaseExecutable(release))
	if err != nil {
		return false, err
	}
	record := hostUpdateRecord{DataDir: data, Release: release, Candidate: candidate, Build: daemonmeta.BuildIdentity(), Desktop: desktop, LockUnsupported: lockUnsupported}
	if record.Build == "" {
		return false, errors.New("cannot identify the host update build")
	}
	if previousExecutable != "" {
		if previousPID <= 1 {
			return false, errors.New("previous host process is unverified")
		}
		previous, err := PreviousHostExecutable(executable, previousExecutable)
		if err != nil {
			return false, err
		}
		if previous == "" {
			return false, errors.New("previous executable is not a different release from the same host")
		}
		record.PreviousPath = filepath.Dir(filepath.Dir(filepath.Dir(previous)))
		record.PreviousPID = previousPID
		record.PreviousBorn = hostUpdateProcessStart(previousPID)
		record.Previous, err = statUpdateCopyFile(previous)
		if err != nil {
			return false, err
		}
	}
	if !lockUnsupported {
		record.CandidateDigest, err = hostExecutableDigest(releaseExecutable(release))
		if err != nil {
			return false, err
		}
		if current, err := statUpdateCopyFile(releaseExecutable(release)); err != nil || current != candidate {
			return false, errors.Join(errors.New("host update candidate changed during preparation"), err)
		}
		previous, err := SelectedHostExecutable(executable)
		if err != nil {
			return false, err
		}
		if previous != "" {
			record.SelectedPath = filepath.Dir(filepath.Dir(filepath.Dir(previous)))
			record.Selected, err = statUpdateCopyFile(previous)
			if err != nil {
				return false, err
			}
		}
		update := HostUpdateStartup{release: release, state: hostUpdateState{PreparedOnly: true}}
		if err := writeHostUpdateFile(update.statePath(), update.state, false); err != nil {
			return false, err
		}
	}
	return lockUnsupported, writeHostUpdateFile(filepath.Join(release, hostUpdateRecordName), record, false)
}

func loadHostUpdate(executable, dataDir string, starting bool) (*HostUpdateStartup, error) {
	if !hostUpdateRestoreSupported {
		return nil, nil
	}
	release, err := hostRelease(executable)
	if err != nil || release == "" {
		return nil, err
	}
	update, err := readHostUpdate(release, starting)
	if err != nil || update == nil {
		return update, err
	}
	if err := update.matchesStartup(dataDir); err != nil {
		if starting && update.state.Ready {
			return nil, nil
		}
		return nil, err
	}
	return update, nil
}

func readHostUpdate(release string, starting bool) (*HostUpdateStartup, error) {
	update := &HostUpdateStartup{release: release}
	if err := readHostUpdateFile(filepath.Join(release, hostUpdateRecordName), &update.record); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if update.record.LockUnsupported {
		if starting {
			return nil, nil
		}
		return nil, errors.New("automatic recovery is unavailable for this update because the data folder does not support file locking")
	}
	if err := readHostUpdateFile(update.statePath(), &update.state); err != nil {
		return nil, err
	}
	return update, nil
}

func (s *HostUpdateStartup) matchesDataDirectory(dataDir string) error {
	data, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return err
	}
	if s.record.DataDir != data {
		return errors.New("host update belongs to a different data directory")
	}
	return nil
}

func (s *HostUpdateStartup) matchesStartup(dataDir string) error {
	if err := s.matchesDataDirectory(dataDir); err != nil {
		return err
	}
	candidate, err := statUpdateCopyFile(releaseExecutable(s.release))
	if err != nil {
		return err
	}
	if candidate != s.record.Candidate || s.record.Build == "" || s.record.Build != daemonmeta.BuildIdentity() {
		return errors.New("host update candidate executable changed")
	}
	return nil
}

func hostUpdateProcessStart(pid int) time.Time {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	identities, err := procmem.Identities(ctx)
	if err != nil {
		return time.Time{}
	}
	return identities[pid].StartedAt
}

func (r hostUpdateRecord) previousProcessExited() bool {
	if r.PreviousPID == 0 || processalive.Exited(r.PreviousPID) {
		return true
	}
	if r.PreviousBorn.IsZero() {
		return false
	}
	current := hostUpdateProcessStart(r.PreviousPID)
	return !current.IsZero() && !current.Equal(r.PreviousBorn)
}

// BeginHostUpdate claims an eligible startup attempt under the data directory lock.
func BeginHostUpdate(executable, dataDir string, lock *datadirlock.Lock) (*HostUpdateStartup, error) {
	update, err := loadHostUpdate(executable, dataDir, true)
	if err != nil || update == nil {
		return nil, err
	}
	if update.state.Ready {
		if lock != nil {
			update.pruneReadySnapshot()
		}
		return nil, nil
	}
	if update.state.Converted != "" || update.state.Restored {
		return nil, errors.New("host update recovery has already started")
	}
	if lock == nil {
		return nil, errors.New("cannot start the host update without the data directory lock")
	}
	selected, err := filepath.EvalSymlinks(filepath.Join(filepath.Dir(filepath.Dir(update.release)), "current"))
	if err != nil || selected != update.release {
		return nil, errors.Join(errors.New("host update is no longer the selected release"), err)
	}
	if update.state.PID == 0 && !update.record.previousProcessExited() {
		return nil, errors.New("could not verify the prior host process exited")
	}
	if update.state.PID != 0 && !processalive.Exited(update.state.PID) {
		return nil, errors.New("could not verify the previous host update process exited")
	}
	if update.state.PID == 0 {
		files, err := updateDatabaseFiles(update.record.DataDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, err
		}
		update.state.Initial = files
		update.state.BeforeWriter = true
	} else if len(update.state.Failed) != 0 {
		files, err := updateDatabaseFiles(update.record.DataDir)
		if err != nil || !maps.Equal(update.state.Failed, files) {
			return nil, errors.Join(errors.New("database changed after the previous startup attempt"), err)
		}
	}
	update.state.PID = os.Getpid()
	update.state.PreparedOnly = false
	update.state.Failed = nil
	if err := update.saveState(); err != nil {
		return nil, err
	}
	return update, nil
}

// ReadyToServe records that the candidate passed startup checks.
func (s *HostUpdateStartup) ReadyToServe() error {
	if s == nil {
		return nil
	}
	if err := readHostUpdateFile(s.statePath(), &s.state); err != nil {
		return err
	}
	if s.state.PID != os.Getpid() || s.state.Converted != "" || s.state.Restored {
		return errors.New("host update startup no longer owns the update attempt")
	}
	s.state.Ready = true
	if err := s.saveState(); err != nil {
		return err
	}
	s.pruneReadySnapshot()
	return nil
}

func (s *HostUpdateStartup) pruneReadySnapshot() {
	if err := s.pruneSupersededCopy(); err != nil {
		slog.Warn("could not prune the superseded update database copy", "err", err)
	}
}

// RecordFailure records the database generation left by an unsuccessful startup.
func (s *HostUpdateStartup) RecordFailure() error {
	if s == nil {
		return nil
	}
	if err := readHostUpdateFile(s.statePath(), &s.state); err != nil {
		return err
	}
	if s.state.Ready || s.state.PID != os.Getpid() {
		return nil
	}
	files, err := updateDatabaseFiles(s.record.DataDir)
	if err != nil {
		return err
	}
	if s.state.Snapshot.Name != "" && !s.state.Snapshot.SourceDB.sameFile(files[""]) {
		return errors.New("database was replaced during host update startup")
	}
	s.state.Failed = files
	return s.saveState()
}

func updateDatabaseFiles(dataDir string) (map[string]updateCopyFile, error) {
	path := filepath.Join(dataDir, "ao.db")
	files := make(map[string]updateCopyFile, 4)
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		stamp, err := statUpdateCopyFile(path + suffix)
		if suffix != "" && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		files[suffix] = stamp
	}
	return files, nil
}

func (s *HostUpdateStartup) statePath() string {
	return filepath.Join(s.release, hostUpdateStateName)
}

func (s *HostUpdateStartup) saveState() error {
	return writeHostUpdateFile(s.statePath(), s.state, true)
}

func (s *HostUpdateStartup) beforeOpeningWriter() error {
	if s == nil || !s.state.BeforeWriter {
		return nil
	}
	s.state.BeforeWriter = false
	return s.saveState()
}

// ledgerQuerier is a *sql.DB, or the *sql.Conn a caller already holds.
type ledgerQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func migrationLedgerDigest(ctx context.Context, db ledgerQuerier) (string, error) {
	var exists bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'goose_db_version')`).Scan(&exists); err != nil {
		return "", err
	}
	if !exists {
		return "no-ledger", nil
	}
	rows, err := db.QueryContext(ctx, `SELECT id, version_id, is_applied FROM goose_db_version ORDER BY id`)
	if err != nil {
		return "", err
	}
	defer func() { _ = rows.Close() }()
	digest := sha256.New()
	for rows.Next() {
		var id, version int64
		var applied bool
		if err := rows.Scan(&id, &version, &applied); err != nil {
			return "", err
		}
		_, _ = fmt.Fprintf(digest, "%d:%d:%t\n", id, version, applied)
	}
	return fmt.Sprintf("%x", digest.Sum(nil)), rows.Err()
}

func snapshotLedger(ctx context.Context, path string) (string, error) {
	uri := url.URL{Path: path}
	db, err := sql.Open("sqlite", "file:"+uri.EscapedPath()+"?mode=ro&immutable=1")
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	return migrationLedgerDigest(ctx, db)
}

func (s *HostUpdateStartup) snapshotPath() string {
	return filepath.Join(filepath.Dir(databaseCopyPath(s.record.DataDir)), s.state.Snapshot.Name)
}

func (s *HostUpdateStartup) verifySnapshot(ctx context.Context) error {
	name := s.state.Snapshot.Name
	if filepath.Base(name) != name || !strings.HasPrefix(name, "ao-before-update") || !strings.HasSuffix(name, ".db") {
		return errors.New("host update snapshot has an invalid file name")
	}
	path := s.snapshotPath()
	if err := checkBackupDirectory(filepath.Dir(path)); err != nil {
		return err
	}
	stamp, err := quietUpdateCopyFile(path)
	if err != nil {
		return err
	}
	if stamp != s.state.Snapshot.Copy {
		return errors.New("host update snapshot identity changed")
	}
	ledger, err := snapshotLedger(ctx, path)
	if err != nil {
		return err
	}
	if ledger != s.state.Ledger {
		return errors.New("host update snapshot migration ledger does not match the attempt")
	}
	return nil
}

func hostExecutableDigest(path string) (string, error) {
	stamp, err := statUpdateCopyFile(path)
	if err != nil {
		return "", err
	}
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer func() { _ = file.Close() }()
	opened, openErr := file.Stat()
	named, nameErr := os.Lstat(path)
	if err := errors.Join(openErr, nameErr); err != nil || !os.SameFile(opened, named) {
		return "", errors.Join(errors.New("host executable changed while opening it"), err)
	}
	hash := sha256.New()
	n, err := io.Copy(hash, file)
	if err != nil {
		return "", err
	}
	after, err := statUpdateCopyFile(path)
	if err != nil || after != stamp || n != stamp.Size {
		return "", errors.Join(errors.New("host executable changed while reading it"), err)
	}
	return fmt.Sprintf("%x", hash.Sum(nil)), nil
}

func readHostUpdateFile(path string, out any) error {
	stamp, err := statUpdateCopyFile(path)
	if err != nil {
		return err
	}
	const limit = 8 << 10
	if stamp.Size > limit {
		return errors.New("host update record is too large")
	}
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Mode().Perm() != 0o600 {
		return errors.New("host update record is not private")
	}
	named, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, named) {
		return errors.Join(errors.New("host update record changed while opening it"), err)
	}
	body, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return err
	}
	after, err := statUpdateCopyFile(path)
	if err != nil {
		return err
	}
	if stamp != after || int64(len(body)) != stamp.Size {
		return errors.New("host update record changed while reading it")
	}
	return json.Unmarshal(body, out)
}

func writeHostUpdateFile(path string, record any, replace bool) error {
	dir := filepath.Dir(path)
	file, err := os.CreateTemp(dir, ".ao-update-*.tmp")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	writeErr := json.NewEncoder(file).Encode(record)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	rename := fspath.RenameNoReplace
	if replace {
		rename = os.Rename
	}
	if err := rename(file.Name(), path); err != nil {
		return err
	}
	return syncUpdateCopyDirectory(dir)
}
