package sqlite

import (
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	moderncsqlite "modernc.org/sqlite"

	"github.com/aoagents/agent-orchestrator/backend/internal/daemonmeta"
	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
	"github.com/aoagents/agent-orchestrator/backend/internal/fspath"
)

const updateCopyStageLockName = ".ao-update-copy.lock"

const copyProgressLogInterval = 10 * time.Second

// Replaced in tests.
var (
	cloneDatabaseFile          = platformCloneDatabaseFile
	cloneSupported             = platformCloneSupported // false skips the clone attempt
	cloneFileSystem            = platformCloneFileSystem
	cloneFreeSpace             = updateCopyFreeSpace
	backupStepPages      int32 = 16384       // 64 MB at 4 KiB pages
	copyProgressInterval       = time.Second // minimum gap between progress reports
)

type readOnlySnapshotKey struct{}

// withReadOnlySnapshot marks copies made under ctx as reading a database whose
// files must stay as they are, because a host rollback compares them.
func withReadOnlySnapshot(ctx context.Context) context.Context {
	return context.WithValue(ctx, readOnlySnapshotKey{}, true)
}

func databaseCopyPath(dataDir string) string {
	return filepath.Join(dataDir, "backups", "ao-before-update.db")
}

func legacyArtifactCopyNeeded(ctx context.Context, db *sql.DB) (bool, error) {
	var byPath bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pragma_table_info('session_artifact_versions') WHERE name = 'session_id')`).Scan(&byPath); err != nil {
		return false, errors.Errorf("inspect artifact versions: %w", err)
	}
	if !byPath {
		return false, nil
	}
	var hasVersions bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM session_artifact_versions)`).Scan(&hasVersions); err != nil {
		return false, errors.Errorf("inspect artifact versions: %w", err)
	}
	return hasVersions, nil
}

func (s *HostUpdateStartup) snapshotBeforeOpeningWriter(ctx context.Context, dataDir string, allowNewerSchema bool) error {
	db, err := sql.Open("sqlite", databaseURI(dataDir)+readOnlyPragmas)
	if err != nil {
		return err
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	if !allowNewerSchema {
		if err := refuseNewerSchema(db, filepath.Join(dataDir, "ao.db")); err != nil {
			return err
		}
	}
	return copyBeforeMigration(withReadOnlySnapshot(ctx), db, dataDir, true, true, s)
}

func copyBeforeMigration(ctx context.Context, db *sql.DB, dataDir string, recoverLegacyStage, locked bool, update *HostUpdateStartup) error {
	if update != nil {
		if update.state.PID != os.Getpid() || update.state.Ready {
			return errors.New("host update snapshot requires an owned startup attempt")
		}
		if update.state.Snapshot.Name != "" {
			current, err := statUpdateCopyFile(filepath.Join(dataDir, "ao.db"))
			if err != nil {
				return err
			}
			if !update.state.Snapshot.SourceDB.sameFile(current) {
				return errors.New("database identity changed since the host update snapshot")
			}
			if err := update.verifySnapshot(ctx); err != nil {
				return err
			}
			return update.trackSnapshot()
		}
	}
	var bytes int64
	if err := db.QueryRowContext(ctx, `SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&bytes); err != nil {
		return errors.Errorf("read database size: %w", err)
	}
	if update != nil {
		if err := update.checkSnapshotSpace(bytes); err != nil {
			return err
		}
	}
	var retry updateCopyReceipt
	if update == nil && updateCopyIdentitySupported {
		// The copy may checkpoint the WAL. Doing it first, where possible, keeps the
		// source stamp below valid afterwards, which retry tracking depends on.
		_ = checkpointLiveWAL(ctx, db, dataDir)
		retry = pendingCopySource(ctx, db, dataDir)
		snapshot, exact := verifiedPendingCopy(ctx, dataDir, retry)
		if exact {
			return nil
		}
		if locked && snapshot.Name != "" {
			slog.Warn("retaining the original database recovery copy for this retry; later writes are absent",
				"path", filepath.Join(filepath.Dir(databaseCopyPath(dataDir)), snapshot.Name),
				"copy_modified_at", time.Unix(0, snapshot.Copy.Modified))
			return nil
		}
	}
	started := time.Now()
	slog.Info("saving a copy of the database before updating it", "bytes", bytes)
	reportUpdateCopy(ctx, UpdateCopyProgress{})
	var method string
	copyCtx := withUpdateCopyProgress(ctx, func(p UpdateCopyProgress) {
		method = p.Method
		reportUpdateCopy(ctx, p)
	})
	target, err := copyDatabaseFrom(copyCtx, db, databaseCopyPath(dataDir), recoverLegacyStage, dataDir)
	if err != nil {
		return errors.Errorf("could not save a copy of the database before updating it, so nothing was changed; "+
			"the copy goes to %s and needs about %d MB free: %w", target, bytes>>20+1, err)
	}
	if update != nil {
		update.state.Snapshot, err = newUpdateCopyReceipt(dataDir, target)
		if err != nil {
			return err
		}
		update.state.Snapshot.Attempt = update.release
		update.state.Ledger, err = migrationLedgerDigest(ctx, db)
		if err != nil {
			return err
		}
		if err := update.verifySnapshot(ctx); err != nil {
			return err
		}
		previous, err := readUpdateCopyReceipt(filepath.Dir(target))
		if err == nil {
			previous.OlderCopies = nil
			update.state.Superseded = &previous
		}
		if err := update.saveState(); err != nil {
			return errors.Errorf("bind host update snapshot to its startup attempt: %w", err)
		}
		if err := update.trackSnapshot(); err != nil {
			return err
		}
	} else if updateCopyIdentitySupported {
		if err := trackPendingCopy(ctx, dataDir, target, retry); err != nil {
			slog.Warn("update database copy will be retained without expiry tracking", "err", keptUpdateCopyError(target, err))
		}
	}
	if update == nil || update.record.PreviousPath == "" {
		slog.Info("automatic host rollback is unavailable for this database copy", "path", target)
	}
	slog.Info("saved a copy of the database before updating it", "path", target, "bytes", bytes, "method", method, "duration", time.Since(started))
	return nil
}

func pendingCopySource(ctx context.Context, db *sql.DB, dataDir string) updateCopyReceipt {
	build := daemonmeta.BuildIdentity()
	if build == "" {
		return updateCopyReceipt{}
	}
	dbFile, err := statUpdateCopyFile(filepath.Join(dataDir, "ao.db"))
	if err != nil {
		return updateCopyReceipt{}
	}
	source := updateCopyReceipt{SourceDB: dbFile, RetryBuild: build}
	ledger, err := migrationLedgerDigest(ctx, db)
	if err != nil {
		return source
	}
	files, err := updateDatabaseFiles(dataDir)
	if err != nil || files["-journal"].Inode != 0 || files[""] != dbFile {
		return source
	}
	source.RetryLedger = ledger
	source.RetryWAL = committedCopyWAL(files["-wal"])
	return source
}

func committedCopyWAL(wal updateCopyFile) updateCopyFile {
	if wal.Size == 0 {
		return updateCopyFile{}
	}
	return wal
}

func verifiedPendingCopy(ctx context.Context, dataDir string, source updateCopyReceipt) (updateCopyReceipt, bool) {
	if source.RetryBuild == "" {
		return updateCopyReceipt{}, false
	}
	dir := filepath.Dir(databaseCopyPath(dataDir))
	receipt, err := readUpdateCopyReceipt(dir)
	if err != nil || receipt.Attempt != "" || receipt.CaptureReady || !receipt.FirstHealthy.IsZero() ||
		receipt.RetryBuild != source.RetryBuild || receipt.RetryLedger == "" || !receipt.SourceDB.sameFile(source.SourceDB) {
		return updateCopyReceipt{}, false
	}
	path := filepath.Join(dir, receipt.Name)
	stamp, err := quietUpdateCopyFile(path)
	if err != nil || stamp != receipt.Copy {
		return updateCopyReceipt{}, false
	}
	ledger, err := snapshotLedger(ctx, path)
	if err != nil || ledger != receipt.RetryLedger {
		return updateCopyReceipt{}, false
	}
	current, err := statUpdateCopyFile(filepath.Join(dataDir, "ao.db"))
	if err != nil || !source.SourceDB.sameFile(current) {
		return updateCopyReceipt{}, false
	}
	exact := current == source.SourceDB && receipt.SourceDB == source.SourceDB &&
		receipt.RetryLedger == source.RetryLedger && receipt.RetryWAL == source.RetryWAL
	if !exact && strings.HasSuffix(source.RetryBuild, "-dirty") {
		return updateCopyReceipt{}, false
	}
	return receipt, exact
}

func trackPendingCopy(ctx context.Context, dataDir, path string, source updateCopyReceipt) error {
	receipt, err := newUpdateCopyReceipt(dataDir, path)
	if err != nil {
		return err
	}
	files, err := updateDatabaseFiles(dataDir)
	if err == nil && source.RetryLedger != "" && files["-journal"].Inode == 0 && receipt.SourceDB == source.SourceDB &&
		files[""] == source.SourceDB && committedCopyWAL(files["-wal"]) == source.RetryWAL {
		receipt.RetryBuild = source.RetryBuild
		receipt.RetryLedger = source.RetryLedger
		receipt.RetryWAL = source.RetryWAL
	}
	dir := filepath.Dir(path)
	older, err := readUpdateCopyReceipt(dir)
	if err != nil {
		return writeUpdateCopyReceipt(dir, receipt)
	}
	if receipt.RetryBuild != "" && receipt.RetryLedger != "" && older.Attempt == "" && older.CaptureReady && older.SourceDB.sameFile(receipt.SourceDB) {
		ledger, err := snapshotLedger(ctx, path)
		if err != nil || ledger != receipt.RetryLedger {
			return errors.Join(errors.New("replacement snapshot migration ledger does not match its source"), err)
		}
		receipt.Superseded = updateCopyReference{Name: older.Name, Copy: older.Copy}
	}
	receipt.listOlderCopies(dir, older)
	return writeUpdateCopyReceipt(dir, receipt)
}

// copyDatabaseFrom copies db's database to target. liveDataDir is the data dir whose
// ao.db db is connected to, which allows a clone, or "" to always use the backup API.
func copyDatabaseFrom(ctx context.Context, db *sql.DB, target string, recoverLegacyStage bool, liveDataDir string) (string, error) {
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return target, err
	}
	recoverLegacyStage = recoverLegacyStage && checkBackupDirectory(dir) == nil
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return target, err
	}
	target = filepath.Join(dir, filepath.Base(target))
	lock, err := datadirlock.AcquireNamed(ctx, dir, updateCopyStageLockName, 0)
	if err != nil && !errors.Is(err, datadirlock.ErrUnsupported) {
		return target, err
	}
	defer func() { _ = lock.Release() }()
	if lock != nil {
		if recoverLegacyStage {
			if err := removeUpdateCopyStage(target + ".partial"); err != nil {
				return target, err
			}
		}
		name := lock.PreviousHandoff()
		if filepath.Base(name) == name && strings.HasPrefix(name, "ao-before-update-") && strings.HasSuffix(name, ".db.partial") {
			if err := lock.RecordHandoff(name); err != nil {
				return target, err
			}
			if err := removeUpdateCopyStage(filepath.Join(dir, name)); err != nil {
				return target, err
			}
		}
	}
	file, err := os.CreateTemp(dir, "ao-before-update-*.db.partial")
	if err != nil {
		return target, err
	}
	partial := file.Name()
	defer func() { _ = removeUpdateCopyStage(partial) }()
	if err := file.Close(); err != nil {
		return target, err
	}
	if lock != nil {
		if err := lock.RecordHandoff(filepath.Base(partial)); err != nil {
			return target, err
		}
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return target, err
	}
	defer func() { _ = conn.Close() }()
	finished := UpdateCopyProgress{Method: "clone", Finished: true}
	cloned := false
	if liveDataDir != "" && cloneSupported && cloneFileSystem(filepath.Join(liveDataDir, "ao.db")) {
		if err := cloneLiveDatabase(ctx, conn, liveDataDir, partial); err != nil {
			slog.Info("database clone not used; copying instead", "reason", err)
			if err := recreateUpdateCopyStage(partial); err != nil {
				return target, err
			}
		} else {
			cloned = true
		}
	}
	if !cloned {
		pages, err := backupDatabase(ctx, conn, partial)
		if err != nil {
			return target, err
		}
		finished = UpdateCopyProgress{Method: "copy", Done: pages, Total: pages, Finished: true}
	}
	file, err = os.OpenFile(partial, os.O_RDWR, 0)
	if err != nil {
		return target, err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return target, err
	}
	target, err = publishUpdateCopy(partial, target, fspath.RenameNoReplace)
	if err != nil {
		return target, err
	}
	err = syncUpdateCopyDirectory(dir)
	if err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) {
		return target, err
	}
	reportUpdateCopy(ctx, finished)
	return target, nil
}

// backupDatabase copies conn's database into partial through SQLite, reporting
// progress to ctx, and returns the number of pages copied.
func backupDatabase(ctx context.Context, conn *sql.Conn, partial string) (pages int64, err error) {
	err = conn.Raw(func(raw any) error {
		if wrapped, ok := raw.(*timestampConn); ok {
			raw = wrapped.sqliteConn
		}
		source, ok := raw.(interface {
			NewBackup(string) (*moderncsqlite.Backup, error)
		})
		if !ok {
			return errors.New("sqlite driver cannot copy a database")
		}
		uri := url.URL{Path: partial}
		backup, err := source.NewBackup("file:" + uri.EscapedPath())
		if err != nil {
			return err
		}
		if err := stepBackup(ctx, backup); err != nil {
			_ = backup.Finish()
			return err
		}
		pages = int64(backup.PageCount())
		if err := backup.Finish(); err != nil {
			return err
		}
		reportUpdateCopy(ctx, UpdateCopyProgress{Method: "copy", Done: pages, Total: pages})
		return nil
	})
	return pages, err
}

// stepBackup copies every page, reporting progress between steps.
func stepBackup(ctx context.Context, backup *moderncsqlite.Backup) error {
	var reported time.Time
	logged := time.Now()
	pages, remaining := backupStepPages, math.MaxInt
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := backup.Step(pages)
		if err != nil || !more {
			return err
		}
		left := backup.Remaining()
		if left >= remaining {
			if pages < 0 {
				return errors.New("database copy made no progress")
			}
			// Another connection wrote between steps, so SQLite started again. Copy the
			// rest in one step: it reads one snapshot, so a write cannot make SQLite
			// start again inside it. Nothing is reported until that step ends.
			pages = -1
			continue
		}
		remaining = left
		total := int64(backup.PageCount())
		done := total - int64(left)
		if time.Since(reported) >= copyProgressInterval {
			reported = time.Now()
			reportUpdateCopy(ctx, UpdateCopyProgress{Method: "copy", Done: done, Total: total})
		}
		if time.Since(logged) >= copyProgressLogInterval {
			logged = time.Now()
			slog.Info("database copy progress", "percent", done*100/total)
		}
	}
}

// cloneLiveDatabase replaces partial with a file system clone of liveDataDir's
// ao.db, with the rows of a cloned WAL folded in. Any error, including doubt about
// rows the clone could miss, means the caller must copy through SQLite instead.
func cloneLiveDatabase(ctx context.Context, conn *sql.Conn, liveDataDir, partial string) error {
	// A checkpoint that fails or is blocked leaves rows in the WAL, which
	// clonableDatabaseFiles refuses.
	checkpointErr := checkpointLiveWAL(ctx, conn, liveDataDir)
	live, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = live.Rollback() }()
	// This read, not BEGIN, takes SQLite's read lock. Until it ends, SQLite moves no row
	// into ao.db that the WAL does not still hold, and restarts the WAL only if ao.db
	// already had all its rows and can get no more. So the two clones fit together in
	// either order, even when another connection writes between them.
	var bytes int64
	if err := live.QueryRowContext(ctx, `SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&bytes); err != nil {
		return err
	}
	before, err := clonableDatabaseFiles(ctx, liveDataDir)
	if err != nil {
		if checkpointErr != nil {
			return errors.Errorf("%w (checkpoint refused: %w)", err, checkpointErr)
		}
		return err
	}
	if err := checkFullCopyFits(filepath.Dir(partial), bytes); err != nil {
		return err
	}
	if err := os.Remove(partial); err != nil {
		return err
	}
	for _, suffix := range []string{"", "-wal"} {
		source, ok := before[suffix]
		if !ok {
			continue
		}
		if err := cloneWholeFile(filepath.Join(liveDataDir, "ao.db"+suffix), partial+suffix, source.Size); err != nil {
			return err
		}
	}
	after, err := clonableDatabaseFiles(ctx, liveDataDir)
	if err != nil {
		return err
	}
	if !maps.Equal(after, before) {
		return errors.New("database changed while cloning it")
	}
	if _, ok := before["-wal"]; ok {
		if err := foldClonedWAL(ctx, partial); err != nil {
			return errors.Errorf("fold the cloned write-ahead log into the clone: %w", err)
		}
	}
	info, err := os.Lstat(partial)
	if err != nil {
		return err
	}
	if info.Size() != bytes {
		return errors.New("cloned database size does not match its source")
	}
	want, err := migrationLedgerDigest(ctx, live)
	if err != nil {
		return err
	}
	got, err := snapshotLedger(ctx, partial)
	if err != nil {
		return err
	}
	if got != want {
		return errors.New("cloned database migration ledger does not match its source")
	}
	return nil
}

func cloneWholeFile(source, target string, size int64) error {
	if err := cloneDatabaseFile(source, target); err != nil {
		return err
	}
	if err := os.Chmod(target, 0o600); err != nil {
		return err
	}
	info, err := os.Lstat(target)
	if err != nil {
		return err
	}
	if info.Size() != size {
		return errors.Errorf("the clone of %s does not have its size", filepath.Base(source))
	}
	return nil
}

// foldClonedWAL moves the rows of the WAL beside the clone at path into it. SQLite
// deletes a WAL only after all its rows moved, so one that is left means they did not.
func foldClonedWAL(ctx context.Context, path string) error {
	uri := url.URL{Path: path}
	db, err := sql.Open("sqlite", "file:"+uri.EscapedPath()+"?mode=rw")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	_, err = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	if err := errors.Join(err, db.Close()); err != nil {
		return err
	}
	if _, err := quietUpdateCopyFile(path); err != nil {
		return errors.Errorf("the clone is not one finished file: %w", err)
	}
	return nil
}

// checkpointLiveWAL moves the rows in dataDir's WAL into ao.db. It leaves an empty
// WAL alone: SQLite would still truncate it, and a host rollback reads the new
// file times as a change. For the same reason a read-only snapshot never runs it.
func checkpointLiveWAL(ctx context.Context, db interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}, dataDir string) error {
	if ctx.Value(readOnlySnapshotKey{}) != nil {
		return nil
	}
	wal, err := os.Stat(filepath.Join(dataDir, "ao.db-wal"))
	if err != nil || wal.Size() == 0 {
		return nil //nolint:nilerr // clonableDatabaseFiles decides whether the files can be cloned
	}
	_, err = db.ExecContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`)
	return err
}

// checkFullCopyFits keeps a clone, which takes no space at first, from letting an
// update start where a full copy would have been refused.
func checkFullCopyFits(dir string, bytes int64) error {
	free, err := cloneFreeSpace(dir)
	if err != nil {
		return errors.Errorf("could not read the free space: %w", err)
	}
	if free < bytes {
		return errors.Errorf("a full copy would not fit: it needs %d bytes and %d are free", bytes, free)
	}
	return checkCloneFileSizeLimit(bytes)
}

// clonableDatabaseFiles identifies dataDir's ao.db and, when it holds rows, the WAL
// that must be cloned with it. Only a read-only snapshot may have one: the data
// directory lock keeps writers away from it between the two clones.
func clonableDatabaseFiles(ctx context.Context, dataDir string) (map[string]updateCopyFile, error) {
	files, err := updateDatabaseFiles(dataDir)
	if err != nil {
		return nil, err
	}
	if _, ok := files["-journal"]; ok {
		return nil, errors.New("database has a rollback journal")
	}
	clonable := map[string]updateCopyFile{"": files[""]}
	if wal := files["-wal"]; wal.Size != 0 {
		if ctx.Value(readOnlySnapshotKey{}) == nil {
			return nil, errors.New("the write-ahead log still holds changes")
		}
		clonable["-wal"] = wal
	}
	return clonable, nil
}

func recreateUpdateCopyStage(partial string) error {
	if err := removeUpdateCopyStage(partial); err != nil {
		return err
	}
	file, err := os.OpenFile(partial, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	return file.Close()
}

func removeUpdateCopyStage(path string) error {
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		staged := path + suffix
		info, err := os.Lstat(staged)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			if err := os.Remove(staged); err != nil {
				return err
			}
		}
	}
	return nil
}

func publishUpdateCopy(partial, target string, renameNoReplace func(string, string) error) (string, error) {
	err := renameNoReplace(partial, target)
	if errors.Is(err, os.ErrExist) {
		target = strings.TrimSuffix(partial, ".partial")
		err = renameNoReplace(partial, target)
	}
	if err == nil {
		return target, nil
	}
	// The fallback replaces only the placeholder this attempt created exclusively.
	reservation, reserveErr := os.CreateTemp(filepath.Dir(target), "ao-before-update-*.db")
	if reserveErr != nil {
		return target, errors.Join(err, reserveErr)
	}
	target = reservation.Name()
	if closeErr := reservation.Close(); closeErr != nil {
		_ = os.Remove(target)
		return target, closeErr
	}
	if renameErr := os.Rename(partial, target); renameErr != nil {
		_ = os.Remove(target)
		return target, errors.Join(err, renameErr)
	}
	return target, nil
}

func checkBackupDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("update backup directory is not a directory")
	}
	return nil
}
