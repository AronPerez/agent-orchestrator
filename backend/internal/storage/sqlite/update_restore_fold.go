package sqlite

import (
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path/filepath"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

// Folding the failed database's log into it in place can stop half way, which blocks both
// versions. So a clone of the failed files is folded and swapped in. Until that swap is recorded,
// ao.db-wal is a folder, so SQLite cannot open ao.db without its log, and the files moved aside
// have names SQLite does not read. SQLite itself cannot hold the failed database alone here, as
// closing that connection would fold the log into it, so holdFailedDatabase takes its lock.

// restoreStep lets a test stop the process between two steps.
var restoreStep = func(string) {}

func (s *HostUpdateStartup) foldDir() string {
	return filepath.Join(filepath.Dir(s.snapshotPath()), "ao-folding-"+filepath.Base(s.release))
}

// foldClone folds a clone of the failed files in the fold folder. False means they cannot be
// cloned here. The live files are neither opened nor changed.
func (s *HostUpdateStartup) foldClone(ctx context.Context, path string, files map[string]updateCopyFile) (bool, error) {
	dir := s.foldDir()
	if err := os.Mkdir(dir, 0o700); err != nil {
		return false, err
	}
	clone := filepath.Join(dir, "ao.db")
	for suffix, file := range files {
		if suffix == "-shm" { // SQLite rebuilds it
			continue
		}
		err := cloneDatabaseFile(path+suffix, clone+suffix)
		if err == nil {
			var made updateCopyFile
			if made, err = statUpdateCopyFile(clone + suffix); err == nil && made.Size != file.Size {
				err = errors.New("the clone does not have the size of the file")
			}
		}
		if err != nil {
			slog.Info("database clone not used; copying instead", "reason", err)
			return false, os.RemoveAll(dir)
		}
	}
	restoreStep("cloned")
	if err := foldDatabase(ctx, clone); err != nil {
		return false, errors.Join(err, os.RemoveAll(dir))
	}
	restoreStep("folded")
	return true, nil
}

// foldDatabase folds path's log or journal into it and leaves it in rollback journal mode.
// Exclusive locking keeps SQLite from making an index file, which folding in place does not.
func foldDatabase(ctx context.Context, path string) error {
	uri := url.URL{Path: path}
	db, err := sql.Open("sqlite", "file:"+uri.EscapedPath()+"?mode=rw&_pragma=busy_timeout(0)&_pragma=locking_mode(EXCLUSIVE)")
	if err != nil {
		return err
	}
	db.SetMaxOpenConns(1)
	var mode string
	err = db.QueryRowContext(ctx, `PRAGMA journal_mode=DELETE`).Scan(&mode)
	if err = errors.Join(err, db.Close()); err != nil || mode != "delete" {
		return errors.Join(errors.New("could not fold a clone of the failed database"), err)
	}
	if _, err := quietUpdateCopyFile(path); err != nil {
		return errors.Errorf("SQLite left files beside the folded clone: %w", err)
	}
	file, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

// roomToRecordMoves fails, while nothing is moved yet, when the stamps could not be saved
// after: a move that is not recorded leaves its retry refused.
func (s *HostUpdateStartup) roomToRecordMoves() error {
	if free, err := updateCopyFreeSpace(s.release); err != nil || free < 1<<20 {
		return errors.Join(errors.New("less than 1 MiB is free to record the restore in"), err)
	}
	return s.saveState()
}

// aside is where the fold folder holds a failed file that was moved out of the way.
func (s *HostUpdateStartup) aside(suffix string) string {
	if suffix == "" {
		return filepath.Join(s.foldDir(), "ao.db")
	}
	return filepath.Join(s.foldDir(), "aside"+suffix)
}

// noteMoved saves the stamp a failed file has right after the rename that moved it aside.
// Only with it can a retry tell that rename from a change made since, so a retry after a
// stop between the two is refused.
func (s *HostUpdateStartup) noteMoved(suffix string, was updateCopyFile) error {
	now, err := statUpdateCopyFile(s.aside(suffix))
	if err != nil || !sameExchangedDatabase(now, was) {
		return errors.Join(errors.New("failed database changed while it was moved aside"), err)
	}
	if s.state.Moved == nil {
		s.state.Moved = map[string]updateCopyFile{}
	}
	s.state.Moved[suffix] = now
	return s.saveState()
}

// notePutBack saves the stamp a failed file has right after the rename that put it back.
func (s *HostUpdateStartup) notePutBack(path, suffix string) error {
	now, err := statUpdateCopyFile(path + suffix)
	if err != nil || !sameExchangedDatabase(now, s.state.Moved[suffix]) {
		return errors.Join(errors.New("failed database changed while it was put back"), err)
	}
	s.state.Failed[suffix] = now
	delete(s.state.Moved, suffix)
	return s.saveState()
}

// swapFoldedClone moves the log and journal aside and exchanges ao.db with the folded clone.
// ao.db-wal stays a folder until unblockDatabase.
func (s *HostUpdateStartup) swapFoldedClone(path string, files map[string]updateCopyFile) (updateCopyFile, error) {
	var none updateCopyFile
	dir := s.foldDir()
	current, err := updateDatabaseFiles(s.record.DataDir)
	if err != nil || !maps.Equal(current, files) {
		return none, errors.Join(errors.New("database changed while a clone of it was folded"), err)
	}
	s.state.Moved = nil
	if err := s.roomToRecordMoves(); err != nil {
		return none, err
	}
	// The journal goes first: SQLite plays a hot one back before it looks for the log.
	for _, suffix := range []string{"-journal", "-wal"} {
		_, exists := files[suffix]
		switch {
		case exists: // exchange it for a folder in one step, so the path is never free
			if err := os.Mkdir(s.aside(suffix), 0o700); err != nil {
				return none, err
			}
			if err := exchangeHostDatabases(path+suffix, s.aside(suffix)); err != nil {
				return none, err
			}
			restoreStep("renamed " + suffix)
			if err := s.noteMoved(suffix, files[suffix]); err != nil {
				return none, err
			}
		case suffix == "-wal":
			if err := os.Mkdir(path+suffix, 0o700); err != nil {
				return none, err
			}
		}
		restoreStep("aside " + suffix)
	}
	if _, exists := files["-shm"]; exists {
		if err := os.Rename(path+"-shm", s.aside("-shm")); err != nil {
			return none, err
		}
		restoreStep("renamed -shm")
		if err := s.noteMoved("-shm", files["-shm"]); err != nil {
			return none, err
		}
	}
	restoreStep("aside -shm")
	syncBoth := func() error {
		return errors.Join(syncUpdateCopyDirectory(s.record.DataDir), syncUpdateCopyDirectory(dir))
	}
	if err := syncBoth(); err != nil {
		return none, err
	}
	if err := exchangeHostDatabases(path, s.aside("")); err != nil {
		return none, err
	}
	restoreStep("renamed ao.db")
	folded, err := statUpdateCopyFile(path)
	if err != nil {
		return none, err
	}
	s.state.ConvertedFile = folded
	if err := s.noteMoved("", files[""]); err != nil {
		return none, err
	}
	restoreStep("swapped")
	if err := syncBoth(); err != nil {
		return none, err
	}
	// A writer that already had the failed files open would have changed them under the fold.
	for suffix := range files {
		if now, err := statUpdateCopyFile(s.aside(suffix)); err != nil || now != s.state.Moved[suffix] {
			return none, errors.Join(errors.New("failed database changed while a clone of it was swapped in"), err)
		}
	}
	return folded, nil
}

// unblockDatabase removes the folders that stood in for ao.db's log and journal.
func unblockDatabase(path string) error {
	if err := errors.Join(removeFolder(path+"-wal"), removeFolder(path+"-journal")); err != nil {
		return err
	}
	return syncUpdateCopyDirectory(filepath.Dir(path))
}

// removeFolder removes path only when it is an empty folder.
func removeFolder(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) || err == nil && !info.IsDir() {
		return nil
	}
	if err != nil {
		return err
	}
	return os.Remove(path)
}

// retireFailedDatabase marks the parked failed database as using a rollback journal, so that a
// program that opened it and has read nothing is refused its first write; in log mode it would
// write into the log beside the restored database. Call it while ao.db-wal is still a folder.
// Close what it returns last: closing it drops holdFailedDatabase's lock.
func (s *HostUpdateStartup) retireFailedDatabase() (*os.File, error) {
	parked := s.aside("")
	now, err := statUpdateCopyFile(parked)
	if errors.Is(err, os.ErrNotExist) || err == nil && !now.sameFile(s.state.Failed[""]) {
		return nil, nil // the failed database was not folded on a clone
	}
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(parked, os.O_WRONLY, 0)
	if err != nil {
		return nil, err
	}
	_, err = file.WriteAt([]byte{1, 1}, 18) // the header's write and read format versions
	if err = errors.Join(err, file.Sync()); err != nil {
		return nil, errors.Join(errors.New("could not mark the failed database"), err, file.Close())
	}
	return file, nil
}

// asThisRestoreLeftIt reports whether every failed file is exactly as a stopped restore left it:
// in place with the stamp the failed update left, or aside with the stamp its move gave it, and
// nothing new at ao.db's other names.
func (s *HostUpdateStartup) asThisRestoreLeftIt(path string) bool {
	for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
		at := path + suffix
		want, failed := s.state.Failed[suffix]
		moved, aside := s.state.Moved[suffix]
		if aside {
			at, want = s.aside(suffix), moved
		}
		if failed || aside {
			if now, err := statUpdateCopyFile(at); err != nil || now != want {
				return false
			}
		}
		switch {
		case aside && suffix == "": // the folded clone is at ao.db
			if now, err := statUpdateCopyFile(path); err != nil || now != s.state.ConvertedFile {
				return false
			}
		case aside || !failed: // nothing, or the folder that blocks an open
			info, err := os.Lstat(path + suffix)
			if !errors.Is(err, os.ErrNotExist) && (err != nil || !info.IsDir()) {
				return false
			}
		}
	}
	return true
}

// undoFold puts the failed files back when an earlier try stopped before it recorded its swap:
// only then is there a fold folder and no recorded converted database. It refuses unless
// every file is as that try left it.
func (s *HostUpdateStartup) undoFold(path string) error {
	dir := s.foldDir()
	if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	// Decided before anything moves, as a rename changes a file's change time. The files go
	// back either way, so that ao.db is never left without its log; only a clean undo saves
	// their new stamps.
	unchanged := s.asThisRestoreLeftIt(path)
	if unchanged {
		if err := s.roomToRecordMoves(); err != nil {
			return err
		}
	}
	if file, err := statUpdateCopyFile(s.aside("")); err == nil && file.sameFile(s.state.Failed[""]) {
		if err := exchangeHostDatabases(path, s.aside("")); err != nil {
			return err
		}
		restoreStep("undo renamed ao.db")
		if unchanged {
			if err := s.notePutBack(path, ""); err != nil {
				return err
			}
		}
	}
	restoreStep("undo swapped")
	// The journal comes back last, once no folder is left at the log's path.
	for _, suffix := range []string{"-shm", "-wal", "-journal"} {
		if suffix == "-journal" {
			if err := removeFolder(path + "-wal"); err != nil {
				return err
			}
		}
		aside := s.aside(suffix)
		file, err := statUpdateCopyFile(aside)
		if err != nil || !file.sameFile(s.state.Failed[suffix]) {
			continue // never moved
		}
		info, err := os.Lstat(path + suffix)
		switch {
		case err == nil && info.IsDir():
			err = exchangeHostDatabases(path+suffix, aside)
		case errors.Is(err, os.ErrNotExist) || suffix == "-shm": // -shm is only a cache
			err = os.Rename(aside, path+suffix)
		default:
			return errors.Join(errors.Errorf("ao.db%s appeared while the failed one was aside", suffix), err)
		}
		if err != nil {
			return err
		}
		restoreStep("undo renamed " + suffix)
		if unchanged {
			if err := s.notePutBack(path, suffix); err != nil {
				return err
			}
		}
		restoreStep("undo " + suffix)
	}
	if err := unblockDatabase(path); err != nil {
		return err
	}
	current, err := updateDatabaseFiles(s.record.DataDir)
	if !unchanged || err != nil || !maps.Equal(current, s.state.Failed) {
		return errors.Join(errors.New("database generation after an interrupted restore is unverified or changed"), err)
	}
	restoreStep("undo saved")
	return os.RemoveAll(dir)
}
