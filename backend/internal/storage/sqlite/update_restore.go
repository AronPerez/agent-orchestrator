package sqlite

import (
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/daemonmeta"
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
	release, err := hostRelease(executable)
	if err != nil || release == "" {
		return HostUpdateRecovery{}, errors.Join(errors.New("host update candidate release is unavailable"), err)
	}
	return restoreHostUpdate(ctx, release, "", dataDir, runFile, expectedPID, installer)
}

// RestorePreparedHostUpdate uses the separately packaged candidate to restore release selection only.
func RestorePreparedHostUpdate(ctx context.Context, helper, candidateRelease, dataDir, runFile string, expectedPID int, installer bool) (HostUpdateRecovery, error) {
	if helper == "" {
		return HostUpdateRecovery{}, errors.New("packaged recovery executable is missing")
	}
	release, err := filepath.EvalSymlinks(candidateRelease)
	if err != nil {
		return HostUpdateRecovery{}, err
	}
	if !hostReleaseName.MatchString(filepath.Base(release)) || filepath.Base(filepath.Dir(release)) != "releases" {
		return HostUpdateRecovery{}, errors.New("host update candidate is not a managed release")
	}
	return restoreHostUpdate(ctx, release, helper, dataDir, runFile, expectedPID, installer)
}

func restoreHostUpdate(ctx context.Context, release, helper, dataDir, runFile string, expectedPID int, installer bool) (HostUpdateRecovery, error) {
	var result HostUpdateRecovery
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
	update, err := readHostUpdate(release, false)
	if err != nil || update == nil {
		return result, errors.Join(errors.New("no verified host update record"), err)
	}
	if helper == "" {
		if err := update.matchesStartup(dataDir); err != nil {
			return result, err
		}
	} else if err := update.verifyPreparedRecoveryHelper(dataDir, helper); err != nil {
		return result, err
	}
	if update.state.Ready || update.record.Desktop == installer {
		return result, errors.New("host update is not eligible for recovery by this starter")
	}
	prepared := update.state.PreparedOnly && update.state.PID == 0 && update.state.Snapshot.Name == "" &&
		!update.state.BeforeWriter && !update.state.Restored && update.state.Converted == ""
	if update.state.PreparedOnly && !prepared {
		return result, errors.New("host update preparation state is inconsistent")
	}
	releaseOnly := prepared || update.unchangedBeforeWriter() || update.state.Restored && update.state.Converted == ""
	if helper != "" && !releaseOnly {
		return result, errors.New("the packaged recovery command requires an update that has not opened its writer")
	}
	noChild := helper != "" && !installer && expectedPID == 0 && update.state.PID == 0 && releaseOnly
	if !installer && expectedPID <= 1 && !noChild {
		return result, errors.New("desktop recovery requires an exact candidate child process")
	}
	previous, previousFile := update.record.PreviousPath, update.record.Previous
	if previous == "" && releaseOnly {
		previous, previousFile = update.record.SelectedPath, update.record.Selected
	}
	if previous == "" {
		return result, errors.New("no eligible prior host release was verified for this update")
	}
	if filepath.Dir(previous) != filepath.Dir(release) || !hostReleaseName.MatchString(filepath.Base(previous)) {
		return result, errors.New("prior release path is outside the recorded host")
	}
	prior := releaseExecutable(previous)
	priorFile, err := statUpdateCopyFile(prior)
	if err != nil || priorFile != previousFile {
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
	if !noChild && !update.candidateExited(expectedPID, installer) {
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
	if releaseOnly {
		if prepared && !update.record.previousProcessExited() {
			return result, errors.New("could not verify the prior host process exited")
		}
		if prepared {
			update.state.PID = expectedPID
			update.state.PreparedOnly = false
		}
		update.state.Restored = true
		if err := update.saveState(); err != nil {
			return result, err
		}
	} else {
		if update.state.Snapshot.Name == "" {
			return result, errors.New("no verified pre-update snapshot or unchanged database generation")
		}
		if err := update.verifySnapshot(ctx); err != nil {
			return result, errors.Errorf("verify recovery snapshot at %s: %w", update.snapshotPath(), err)
		}
		if len(update.state.Failed) == 0 && update.state.Converted == "" && !update.state.Restored {
			if err := update.recordAbruptExit(); err != nil {
				return result, err
			}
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

func (s *HostUpdateStartup) verifyPreparedRecoveryHelper(dataDir, helper string) error {
	if err := s.matchesDataDirectory(dataDir); err != nil {
		return err
	}
	if s.record.Release != s.release || s.record.Build == "" || s.record.Build != daemonmeta.BuildIdentity() {
		return errors.New("packaged recovery command does not match the prepared host update")
	}
	path, err := filepath.EvalSymlinks(helper)
	if err != nil {
		return err
	}
	digest, err := hostExecutableDigest(path)
	if err != nil || digest != s.record.CandidateDigest {
		return errors.Join(errors.New("packaged recovery executable does not match the prepared release"), err)
	}
	candidate, err := statUpdateCopyFile(releaseExecutable(s.release))
	if errors.Is(err, os.ErrNotExist) || err == nil && candidate == s.record.Candidate {
		return nil
	}
	if err == nil && sameExchangedDatabase(candidate, s.record.Candidate) {
		digest, err := hostExecutableDigest(releaseExecutable(s.release))
		if err == nil && digest == s.record.CandidateDigest {
			return nil
		}
	}
	return errors.Join(errors.New("prepared candidate executable was replaced"), err)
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

func (s *HostUpdateStartup) recordAbruptExit() error {
	source := s.state.Snapshot.SourceDB
	if s.state.BeforeWriter || s.state.Ready || s.state.PID <= 1 ||
		s.state.Snapshot.Attempt != s.release || !source.sameFile(s.state.Initial[""]) {
		return errors.New("the pre-ready exit is not bound to the snapshot's database and update attempt")
	}
	files, err := updateDatabaseFiles(s.record.DataDir)
	if err != nil || !source.sameFile(files[""]) {
		return errors.Join(errors.New("database identity changed since the failed update began"), err)
	}
	s.state.Failed = files
	return s.saveState()
}

// restoreClones keeps a cloned restore to macOS, even where database copies may clone
// elsewhere. Replaced in tests.
var restoreClones = runtime.GOOS == "darwin"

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
	if len(s.state.Failed) != 0 {
		if err := s.undoFold(path); err != nil {
			return err
		}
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
	started, staged, method := time.Now(), filepath.Join(dir, "ao.db"), "copy"
	if cloneSupported && restoreClones {
		if err := cloneSnapshot(s.snapshotPath(), staged); err != nil {
			slog.Info("database clone not used; copying instead", "reason", err)
		} else if err := syncUpdateCopyDirectory(dir); err != nil {
			return err
		} else {
			method = "clone"
		}
	}
	if method == "clone" {
		hold, err := holdFailedDatabase(path)
		if err != nil {
			return err
		}
		defer func() { _ = hold.Close() }()
		folds, err := s.foldClone(ctx, path, files)
		if err != nil {
			return err
		}
		if !folds {
			_ = hold.Close() // the copy takes SQLite's own lock
			if err := os.Remove(staged); err != nil {
				return err
			}
			method = "copy"
		}
	}
	if method == "copy" {
		staged, err = copyDatabaseFrom(ctx, backup, staged, false, "")
		if err != nil {
			return err
		}
	}
	stagedFile, err := quietUpdateCopyFile(staged)
	if err != nil {
		return err
	}
	made := []any{"method", method, "path", staged, "bytes", stagedFile.Size, "duration", time.Since(started)}
	if method == "clone" {
		// Said, not refused: this is the way out of a failed update.
		if err := checkFullCopyFits(dir, stagedFile.Size); err != nil {
			made = append(made, "note", err)
		}
	}
	slog.Info("made a working copy of the saved database", made...)
	before, err := snapshotLedger(ctx, staged)
	if err != nil || before != s.state.Ledger {
		return errors.Join(errors.New("staged database does not match the original migration ledger"), err)
	}
	if method == "clone" { // and so the failed database was folded on a clone too
		folded, err := s.swapFoldedClone(path, files)
		if err != nil {
			return err
		}
		s.state.Converted, s.state.Prepared, s.state.ConvertedFile, s.state.Moved = staged, stagedFile, folded, nil
		if err := s.saveState(); err != nil {
			return err
		}
		restoreStep("recorded")
		return s.resumeDatabaseExchange(ctx, path)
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

// target becomes ao.db: a descriptor of it closed later would drop SQLite's locks, so none stays open.
func cloneSnapshot(snapshot, target string) error {
	before, err := quietUpdateCopyFile(snapshot)
	if err != nil {
		return err
	}
	partial := target + ".partial"
	defer func() { _ = removeUpdateCopyStage(partial) }()
	if err := cloneDatabaseFile(snapshot, partial); err != nil {
		return err
	}
	file, err := os.OpenFile(partial, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	if err := errors.Join(file.Chmod(0o600), file.Sync(), file.Close()); err != nil {
		return err
	}
	clone, err := statUpdateCopyFile(partial)
	if err != nil {
		return err
	}
	if clone.Size != before.Size {
		return errors.New("the clone does not have the size of the snapshot")
	}
	if after, err := quietUpdateCopyFile(snapshot); err != nil || after != before {
		return errors.Join(errors.New("the snapshot changed while cloning it"), err)
	}
	return os.Rename(partial, target)
}

func (s *HostUpdateStartup) resumeDatabaseExchange(ctx context.Context, path string) error {
	if err := s.checkConvertedPath(); err != nil {
		return err
	}
	retired, err := s.retireFailedDatabase()
	if err != nil {
		return err
	}
	defer func() { _ = retired.Close() }()
	restoreStep("marked")
	if err := unblockDatabase(path); err != nil {
		return err
	}
	restoreStep("unblocked")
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
	restoreStep("exchanged")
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
	if err := s.saveState(); err != nil {
		return err
	}
	restoreStep("restored")
	// The failed files as they were; the converted database holds the same rows.
	if err := os.RemoveAll(s.foldDir()); err != nil {
		slog.Warn("could not remove the folding folder", "path", s.foldDir(), "err", err)
	}
	return nil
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
	if expected["-shm"].Inode != 0 {
		// Attach the crashed writer's WAL index before switching to exclusive locking.
		var schemaVersion int
		if err := db.QueryRowContext(ctx, `PRAGMA schema_version`).Scan(&schemaVersion); err != nil {
			_ = db.Close()
			return nil, err
		}
	}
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
