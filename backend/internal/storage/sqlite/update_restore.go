package sqlite

import (
	"context"
	"database/sql"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/processalive"
	"github.com/aoagents/agent-orchestrator/backend/internal/runfile"
)

// HostUpdateRecovery identifies the selected predecessor and any preserved converted database.
type HostUpdateRecovery struct {
	PreviousExecutable string `json:"previous_executable"`
	ConvertedDatabase  string `json:"converted_database"`
}

// RestoreHostUpdate recovers a verified failed attempt under the installer and data directory locks.
func RestoreHostUpdate(ctx context.Context, executable, dataDir, runFile string, expectedPID int, installer bool) (HostUpdateRecovery, error) {
	var result HostUpdateRecovery
	release, err := hostRelease(executable)
	if err != nil || release == "" {
		return result, errors.Join(errors.New("host update candidate release is unavailable"), err)
	}
	host := filepath.Dir(filepath.Dir(release))
	installation, err := lockHostInstallation(filepath.Join(host, ".install.lock"), installer)
	if err != nil {
		return result, err
	}
	defer func() { _ = installation.Close() }()
	guard, err := datadirlock.Acquire(ctx, dataDir, 0)
	if err != nil {
		return result, err
	}
	defer func() { _ = guard.Release() }()
	update, err := loadHostUpdate(executable, dataDir, false)
	if err != nil || update == nil {
		return result, errors.Join(errors.New("no verified host update record"), err)
	}
	previous := update.record.PreviousPath
	if previous == "" {
		return result, errors.New("no prior ready host release was verified for this update")
	}
	if update.state.Ready || update.record.Desktop == installer {
		return result, errors.New("host update is not eligible for recovery by this starter")
	}
	if !installer && expectedPID <= 1 {
		return result, errors.New("desktop recovery requires an exact candidate child process")
	}
	if filepath.Dir(previous) != filepath.Dir(release) || !hostReleaseName.MatchString(filepath.Base(previous)) {
		return result, errors.New("prior release path is outside the recorded host")
	}
	prior := releaseExecutable(previous)
	priorFile, err := statUpdateCopyFile(prior)
	if err != nil || priorFile != update.record.Previous {
		return result, errors.Join(errors.New("prior verified executable changed or is unavailable"), err)
	}
	current := filepath.Join(host, "current")
	selected, err := filepath.EvalSymlinks(current)
	if err != nil {
		return result, err
	}
	if update.state.Restored && selected == previous {
		return HostUpdateRecovery{PreviousExecutable: prior, ConvertedDatabase: update.state.Converted}, nil
	}
	if selected != release {
		return result, errors.New("another host release is now selected")
	}
	if !update.candidateExited(expectedPID, installer) {
		return result, errors.New("the exact candidate process has not been verified to exit")
	}
	if _, err := os.Lstat(runFile); err == nil {
		info, err := runfile.Read(runFile)
		if err != nil || info == nil || !processalive.Exited(info.PID) {
			return result, errors.Join(errors.New("could not rule out a live daemon through the run file"), err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	if update.state.PreparedOnly || update.unchangedBeforeWriter() {
		if update.state.PreparedOnly && !update.record.previousProcessExited() {
			return result, errors.New("could not verify the prior host process exited")
		}
		if update.state.PreparedOnly {
			update.state.PID = expectedPID
			update.state.PreparedOnly = false
		}
		update.state.Restored = true
		if err := update.saveState(); err != nil {
			return result, err
		}
	} else if !update.state.Restored || update.state.Converted != "" {
		if update.state.Snapshot.Name == "" {
			return result, errors.New("no verified pre-update snapshot or unchanged database generation")
		}
		if err := update.verifySnapshot(ctx); err != nil {
			return result, errors.Errorf("verify recovery snapshot at %s: %w", update.snapshotPath(), err)
		}
		if err := update.restoreDatabase(ctx); err != nil {
			return result, errors.Errorf("host update recovery stopped; live database %s, snapshot %s, converted database %s: %w",
				filepath.Join(dataDir, "ao.db"), update.snapshotPath(), update.state.Converted, err)
		}
	}
	if err := selectPriorHostRelease(current, previous); err != nil {
		return result, errors.Errorf("database restored from %s; converted database retained at %s; could not select prior release %s: %w",
			update.snapshotPath(), update.state.Converted, previous, err)
	}
	return HostUpdateRecovery{PreviousExecutable: prior, ConvertedDatabase: update.state.Converted}, nil
}

func (s *HostUpdateStartup) candidateExited(expectedPID int, installer bool) bool {
	if s.state.PreparedOnly && s.state.PID == 0 {
		return expectedPID > 1 && processalive.Exited(expectedPID) || expectedPID == 0 && installer
	}
	if s.state.PID == 0 && s.state.Restored && s.state.Converted == "" {
		return expectedPID == 0 && installer
	}
	return (expectedPID == 0 || expectedPID == s.state.PID) && processalive.Exited(s.state.PID)
}

func (s *HostUpdateStartup) unchangedBeforeWriter() bool {
	if !s.state.BeforeWriter || s.state.Initial[""].Inode == 0 || s.state.Converted != "" {
		return false
	}
	files, err := updateDatabaseFiles(s.record.DataDir)
	if err != nil || len(s.state.Failed) != 0 && !maps.Equal(files, s.state.Failed) {
		return false
	}
	initial := s.state.Initial
	// Read-only SQLite may leave shared memory and an empty WAL, which hold no committed data.
	return files[""] == initial[""] && files["-journal"] == initial["-journal"] &&
		(files["-wal"] == initial["-wal"] || initial["-wal"].Inode == 0 && files["-wal"].Size == 0)
}

func (s *HostUpdateStartup) restoreDatabase(ctx context.Context) error {
	path := filepath.Join(s.record.DataDir, "ao.db")
	if s.state.Restored {
		return s.verifyExchangedDatabases(path)
	}
	if s.state.Converted != "" {
		if err := s.verifyExchangedDatabases(path); err == nil {
			return s.finishDatabaseExchange(path)
		}
		return s.resumeDatabaseExchange(ctx, path)
	}
	files, err := updateDatabaseFiles(s.record.DataDir)
	if err != nil || len(s.state.Failed) == 0 || !maps.Equal(files, s.state.Failed) {
		return errors.Join(errors.New("database generation after candidate failure is unverified or changed"), err)
	}
	dir, err := os.MkdirTemp(filepath.Dir(s.snapshotPath()), "ao-after-failed-update-")
	if err != nil {
		return err
	}
	if err := syncUpdateCopyDirectory(filepath.Dir(dir)); err != nil {
		return err
	}
	uri := url.URL{Path: s.snapshotPath()}
	backup, err := sql.Open("sqlite", "file:"+uri.EscapedPath()+"?mode=ro&immutable=1")
	if err != nil {
		return err
	}
	defer func() { _ = backup.Close() }()
	staged, err := copyDatabase(ctx, backup, filepath.Join(dir, "ao.db"), false)
	if err != nil {
		return err
	}
	stagedFile, err := quietUpdateCopyFile(staged)
	if err != nil {
		return err
	}
	before, err := snapshotLedger(ctx, staged)
	if err != nil || before != s.state.Ledger {
		return errors.Join(errors.New("staged database does not match the original migration ledger"), err)
	}
	guard, err := lockFailedSQLite(ctx, path, files)
	if err != nil {
		return err
	}
	defer func() { _ = guard.Close() }()
	convertedFiles, err := updateDatabaseFiles(s.record.DataDir)
	if err != nil {
		return err
	}
	converted := convertedFiles[""]
	if !converted.sameFile(files[""]) {
		return errors.New("converted database identity changed during journal recovery")
	}
	for _, suffix := range []string{"-journal", "-wal", "-shm"} {
		if remaining, exists := convertedFiles[suffix]; exists {
			return errors.Errorf("SQLite retained ao.db%s (%d bytes) while holding the converted database exclusively", suffix, remaining.Size)
		}
	}
	s.state.Converted = staged
	s.state.Prepared = stagedFile
	s.state.ConvertedFile = converted
	if err := s.saveState(); err != nil {
		return err
	}
	if err := exchangeHostDatabases(path, staged); err != nil {
		return err
	}
	return s.finishDatabaseExchange(path)
}

func (s *HostUpdateStartup) resumeDatabaseExchange(ctx context.Context, path string) error {
	if err := s.checkConvertedPath(); err != nil {
		return err
	}
	staged, err := quietUpdateCopyFile(s.state.Converted)
	if err != nil || staged != s.state.Prepared {
		return errors.Join(errors.New("interrupted restore's prepared database changed"), err)
	}
	live, err := quietUpdateCopyFile(path)
	if err != nil || live != s.state.ConvertedFile {
		return errors.Join(errors.New("interrupted restore's live database changed"), err)
	}
	guard, err := lockFailedSQLite(ctx, path, map[string]updateCopyFile{"": live})
	if err != nil {
		return err
	}
	defer func() { _ = guard.Close() }()
	if err := exchangeHostDatabases(path, s.state.Converted); err != nil {
		return err
	}
	return s.finishDatabaseExchange(path)
}

func (s *HostUpdateStartup) finishDatabaseExchange(path string) error {
	if err := errors.Join(syncUpdateCopyDirectory(s.record.DataDir), syncUpdateCopyDirectory(filepath.Dir(s.state.Converted))); err != nil {
		return err
	}
	if err := s.verifyExchangedDatabases(path); err != nil {
		return err
	}
	s.state.Restored = true
	return s.saveState()
}

func (s *HostUpdateStartup) verifyExchangedDatabases(path string) error {
	if err := s.checkConvertedPath(); err != nil {
		return err
	}
	old, liveErr := quietUpdateCopyFile(path)
	converted, asideErr := quietUpdateCopyFile(s.state.Converted)
	if liveErr != nil || asideErr != nil || !sameExchangedDatabase(old, s.state.Prepared) || !sameExchangedDatabase(converted, s.state.ConvertedFile) {
		return errors.Join(errors.New("restored and converted database identities do not match the recovery record"), liveErr, asideErr)
	}
	return nil
}

func (s *HostUpdateStartup) checkConvertedPath() error {
	archive := filepath.Dir(s.state.Converted)
	if filepath.Base(s.state.Converted) != "ao.db" || !strings.HasPrefix(filepath.Base(archive), "ao-after-failed-update-") ||
		filepath.Dir(archive) != filepath.Dir(databaseCopyPath(s.record.DataDir)) {
		return errors.New("converted database path is outside this update's backup directory")
	}
	return checkBackupDirectory(archive)
}

func sameExchangedDatabase(current, recorded updateCopyFile) bool {
	return current.sameFile(recorded) && current.Size == recorded.Size && current.Modified == recorded.Modified
}

func lockFailedSQLite(ctx context.Context, path string, expected map[string]updateCopyFile) (*sql.DB, error) {
	uri := url.URL{Path: path}
	dsn := "file:" + uri.EscapedPath() + "?mode=rw&_pragma=busy_timeout(0)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	var mode string
	if err := db.QueryRowContext(ctx, `PRAGMA locking_mode=EXCLUSIVE`).Scan(&mode); err != nil || mode != "exclusive" {
		_ = db.Close()
		return nil, errors.Join(errors.New("could not hold SQLite exclusively for update recovery"), err)
	}
	if _, err := db.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		_ = db.Close()
		return nil, err
	}
	files, err := updateDatabaseFiles(filepath.Dir(path))
	if err != nil {
		_ = db.Close()
		return nil, err
	}
	if files[""] != expected[""] || changedSQLiteJournal(expected["-wal"], files["-wal"]) || changedSQLiteJournal(expected["-journal"], files["-journal"]) {
		_ = db.Close()
		return nil, errors.New("converted database changed while taking the SQLite lock")
	}
	if _, err := db.ExecContext(ctx, `ROLLBACK`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode=DELETE`).Scan(&mode); err != nil || mode != "delete" {
		_ = db.Close()
		return nil, errors.Join(errors.New("could not fold the converted database journal into the main file"), err)
	}
	folded, err := statUpdateCopyFile(path)
	if err := errors.Join(err, db.Close()); err != nil {
		return nil, err
	}
	if err := verifyFoldedDatabase(path, folded); err != nil {
		return nil, err
	}
	db, err = sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, `BEGIN EXCLUSIVE`); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := db.QueryRowContext(ctx, `PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "delete" {
		_ = db.Close()
		return nil, errors.Join(errors.New("converted database journal mode changed before exchange"), err)
	}
	if err := verifyFoldedDatabase(path, folded); err != nil {
		_ = db.Close()
		return nil, err
	}
	return db, nil
}

func verifyFoldedDatabase(path string, expected updateCopyFile) error {
	current, err := quietUpdateCopyFile(path)
	if err != nil || current != expected {
		return errors.Join(errors.New("converted database or sidecars changed while reacquiring the SQLite lock"), err)
	}
	return nil
}

func changedSQLiteJournal(expected, current updateCopyFile) bool {
	return expected != current && (expected.Inode != 0 || current.Size != 0)
}

func selectPriorHostRelease(current, previous string) error {
	dir, err := os.MkdirTemp(filepath.Dir(current), ".ao-restore-")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(dir) }()
	link := filepath.Join(dir, "current")
	if err := os.Symlink(previous, link); err != nil {
		return err
	}
	defer func() { _ = os.Remove(link) }()
	if err := os.Rename(link, current); err != nil {
		return err
	}
	if err := syncUpdateCopyDirectory(filepath.Dir(current)); err != nil {
		return errors.Errorf("sync prior host release selection: %w", err)
	}
	return nil
}
