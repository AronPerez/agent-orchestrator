//go:build darwin || linux

package sqlite

import (
	"bufio"
	"bytes"
	"database/sql"
	"fmt"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const (
	leaveLogEnv     = "AO_TEST_LEAVE_A_LOG"
	leaveJournalEnv = "AO_TEST_LEAVE_A_JOURNAL"
	killAtEnv       = "AO_TEST_RESTORE_KILL_AT"
	killDataEnv     = "AO_TEST_RESTORE_DATA"
	killReleaseEnv  = "AO_TEST_RESTORE_RELEASE"
	outsideEnv      = "AO_TEST_OUTSIDE_PROGRAM"
)

// leaveLog leaves rows in dir's ao.db-wal that make ao.db grow when folded in, as an
// update that was killed does.
func leaveLog(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHostUpdateLeaveALog$")
	cmd.Env = append(os.Environ(), leaveLogEnv+"="+dir)
	if output, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != 7 {
		t.Fatalf("no log was left: %v\n%s", cmd.ProcessState, output)
	}
}

// TestHostUpdateLeaveALog is leaveLog's child.
func TestHostUpdateLeaveALog(t *testing.T) {
	dir := os.Getenv(leaveLogEnv)
	if dir == "" {
		return
	}
	db, err := sql.Open("sqlite", databaseURI(dir)+pragmas+"&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	execCloneTest(t, db, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 32)
		INSERT INTO t (v) SELECT randomblob(65536) FROM n`)
	os.Exit(7) // no Close, so nothing folds the log
}

// leaveJournal leaves a hot ao.db-journal: a transaction that had begun to write into ao.db.
func leaveJournal(t *testing.T, dir string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHostUpdateLeaveAJournal$")
	cmd.Env = append(os.Environ(), leaveJournalEnv+"="+dir)
	if output, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != 7 {
		t.Fatalf("no journal was left: %v\n%s", cmd.ProcessState, output)
	}
	if info, err := os.Stat(filepath.Join(dir, "ao.db-journal")); err != nil || info.Size() <= 512 {
		t.Fatalf("no journal was left: %v", err)
	}
}

// TestHostUpdateLeaveAJournal is leaveJournal's child.
func TestHostUpdateLeaveAJournal(t *testing.T) {
	dir := os.Getenv(leaveJournalEnv)
	if dir == "" {
		return
	}
	db, err := sql.Open("sqlite", databaseURI(dir)+"?_pragma=journal_mode(DELETE)&_pragma=cache_size(5)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	execCloneTest(t, db, `BEGIN`)
	execCloneTest(t, db, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM n WHERE i < 32)
		INSERT INTO t (v) SELECT randomblob(65536) FROM n`)
	os.Exit(7) // neither committed nor rolled back
}

// copyFiles copies ao.db with its log and journal, as files and folders, into a new folder.
func copyFiles(t *testing.T, path string) string {
	t.Helper()
	target := filepath.Join(t.TempDir(), "ao.db")
	for _, suffix := range []string{"", "-wal", "-journal"} {
		info, err := os.Lstat(path + suffix)
		switch {
		case err != nil:
			continue
		case info.IsDir():
			err = os.Mkdir(target+suffix, 0o700)
		default:
			err = copyDatabaseFile(path+suffix, target+suffix)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return target
}

// everyRow reads every row of every table of a copy of the database at path, the way any
// program would open it.
func everyRow(t *testing.T, path string) (string, error) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: copyFiles(t, path)}).EscapedPath()+"?mode=rw")
	if err != nil {
		return "", err
	}
	defer func() { _ = db.Close() }()
	query := func(text string) ([]string, error) {
		rows, err := db.QueryContext(t.Context(), text)
		if err != nil {
			return nil, err
		}
		defer func() { _ = rows.Close() }()
		columns, err := rows.Columns()
		if err != nil {
			return nil, err
		}
		var lines []string
		for rows.Next() {
			values := make([]any, len(columns))
			into := make([]any, len(columns))
			for i := range values {
				into[i] = &values[i]
			}
			if err := rows.Scan(into...); err != nil {
				return nil, err
			}
			lines = append(lines, fmt.Sprintf("%v", values))
		}
		return lines, rows.Err()
	}
	tables, err := query(`SELECT name FROM sqlite_master WHERE type = 'table' ORDER BY name`)
	if err != nil {
		return "", err
	}
	var all strings.Builder
	for _, table := range tables {
		name := strings.Trim(table, "[]")
		lines, err := query(`SELECT * FROM "` + name + `"`)
		if err != nil {
			return "", err
		}
		slices.Sort(lines)
		fmt.Fprintf(&all, "%s\n%s\n", name, strings.Join(lines, "\n"))
	}
	return all.String(), nil
}

func mustEveryRow(t *testing.T, path string) string {
	t.Helper()
	rows, err := everyRow(t, path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return rows
}

func savedUpdate(t *testing.T, data, release string) *HostUpdateStartup {
	t.Helper()
	update := &HostUpdateStartup{release: release, record: hostUpdateRecord{DataDir: data}}
	if err := readHostUpdateFile(update.statePath(), &update.state); err != nil {
		t.Fatal(err)
	}
	return update
}

// restoreKilledAt goes back in a child process that kills itself at the named step.
func restoreKilledAt(t *testing.T, update *HostUpdateStartup, step string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHostUpdateRestoreKilledChild$")
	cmd.Env = append(os.Environ(), killAtEnv+"="+step, killDataEnv+"="+update.record.DataDir, killReleaseEnv+"="+update.release)
	output, _ := cmd.CombinedOutput()
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("the child was not killed at %q: %v\n%s", step, cmd.ProcessState, output)
	}
}

// TestHostUpdateRestoreKilledChild is restoreKilledAt's child.
func TestHostUpdateRestoreKilledChild(t *testing.T) {
	at := os.Getenv(killAtEnv)
	if at == "" {
		return
	}
	setRestoreClone(t, snapshotClone())
	restoreStep = func(step string) {
		if step == at {
			_ = unix.Kill(os.Getpid(), unix.SIGKILL)
			select {}
		}
	}
	err := savedUpdate(t, os.Getenv(killDataEnv), os.Getenv(killReleaseEnv)).restoreDatabase(t.Context())
	t.Fatalf("never reached %q: %v", at, err)
}

func TestHostUpdateRestoreKilledAtEveryStepCanBeRetried(t *testing.T) {
	// What any program finds at ao.db after a kill at each step.
	const blocked, failed, restored = "cannot be opened", "the failed rows", "the saved rows"
	steps := []struct{ step, opens string }{
		{"cloned", failed},
		{"folded", failed},
		{"aside -journal", blocked}, // without a journal nothing has moved yet
		{"aside -wal", blocked},
		{"aside -shm", blocked},
		{"swapped", blocked},
		{"recorded", blocked},
		{"marked", blocked},
		{"unblocked", failed},
		{"exchanged", restored},
		{"restored", restored},
	}
	// The files each case has moved. A stop between one such rename and saving the file's new
	// stamp cannot be told from a change made since, so its retry is refused.
	moved := map[string][]string{"log": {"-wal", "-shm", "ao.db"}, "nothing": {"ao.db"}, "journal": {"-journal", "ao.db"}}
	for _, left := range []string{"log", "nothing", "journal"} {
		withLog := left == "log"
		kills := make([][]string, 0, len(steps)+4)
		for _, s := range steps {
			kills = append(kills, []string{s.step})
		}
		undo := []string{"undo swapped", "undo saved"}
		if withLog {
			undo = append(undo, "undo -wal", "undo -shm")
		}
		if left == "journal" {
			undo = append(undo, "undo -journal")
		}
		for _, second := range undo {
			kills = append(kills, []string{"swapped", second}) // killed again while retrying
		}
		for _, name := range moved[left] {
			kills = append(kills, []string{"renamed " + name}, []string{"swapped", "undo renamed " + name})
		}
		for _, kill := range kills {
			opens := ""
			if i := slices.IndexFunc(steps, func(s struct{ step, opens string }) bool { return len(kill) == 1 && s.step == kill[0] }); i >= 0 {
				opens = steps[i].opens
				if kill[0] == "aside -journal" && left != "journal" {
					opens = failed
				}
			}
			refused := strings.Contains(kill[len(kill)-1], "renamed ")
			if refused && len(kill) == 1 {
				opens = blocked
			}
			t.Run(fmt.Sprintf("left=%s/%s", left, strings.Join(kill, ", then ")), func(t *testing.T) {
				update := newFailedUpdate(t)
				data, path := update.record.DataDir, filepath.Join(update.record.DataDir, "ao.db")
				switch left {
				case "log":
					leaveLog(t, data)
				case "journal":
					leaveJournal(t, data)
				}
				update.state.Failed = databaseFiles(t, data)
				if err := update.saveState(); err != nil {
					t.Fatal(err)
				}
				failedFiles := maps.Clone(update.state.Failed)
				failedRows, savedRows := mustEveryRow(t, path), mustEveryRow(t, update.snapshotPath())
				if failedRows == savedRows {
					t.Fatal("the failed update changed nothing")
				}
				var log []byte
				if withLog {
					var err error
					if log, err = os.ReadFile(path + "-wal"); err != nil || len(log) == 0 {
						t.Fatalf("no log: %v", err)
					}
				}

				for _, step := range kill {
					restoreKilledAt(t, update, step)
					requireNoStrayLog(t, path, savedUpdate(t, data, update.release).state.Failed)
				}

				if opens != "" {
					rows, err := everyRow(t, path)
					switch {
					case opens == blocked && err == nil:
						t.Error("the unfinished database opened")
					case opens == failed && (err != nil || rows != failedRows):
						t.Errorf("want %s: %v", opens, err)
					case opens == restored && (err != nil || rows != savedRows):
						t.Errorf("want %s: %v", opens, err)
					}
					if opens == blocked && withLog {
						aside := filepath.Join(savedUpdate(t, data, update.release).foldDir(), "aside-wal")
						if kept, err := os.ReadFile(aside); err != nil || !bytes.Equal(kept, log) {
							t.Errorf("the log moved aside did not survive: %v", err)
						}
					}
				}

				setRestoreClone(t, snapshotClone())
				if refused {
					for range 2 {
						requireRefused(t, data, update.release)
					}
					requireFailedFilesBack(t, path, failedFiles, failedRows)
					return
				}
				retry := savedUpdate(t, data, update.release)
				if err := retry.restoreDatabase(t.Context()); err != nil {
					t.Fatalf("the retry: %v", err)
				}
				if rows := mustEveryRow(t, path); rows != savedRows {
					t.Error("ao.db does not have the rows of the saved database")
				}
				if rows := mustEveryRow(t, retry.state.Converted); rows != failedRows {
					t.Error("the converted database does not have every row of the failed one")
				}
				for _, kept := range []string{path, retry.state.Converted} {
					if _, err := quietUpdateCopyFile(kept); err != nil {
						t.Errorf("something is left beside %s: %v", kept, err)
					}
				}
			})
		}
	}
}

func requireRefused(t *testing.T, data, release string) {
	t.Helper()
	update := savedUpdate(t, data, release)
	err := update.restoreDatabase(t.Context())
	if err == nil || !strings.Contains(err.Error(), "unverified or changed") || update.state.Converted != "" {
		t.Fatalf("the retry was not refused: %v", err)
	}
}

// requireFailedFilesBack fails unless the failed database is where the failed update left it,
// with its log or journal and every row.
func requireFailedFilesBack(t *testing.T, path string, failed map[string]updateCopyFile, rows string) {
	t.Helper()
	for suffix, file := range failed {
		if now, err := statUpdateCopyFile(path + suffix); err != nil || !now.sameFile(file) {
			t.Errorf("ao.db%s was not put back: %v", suffix, err)
		}
	}
	if got := mustEveryRow(t, path); got != rows {
		t.Error("ao.db does not have every row of the failed database")
	}
}

// A change that moves only a file's change time is refused, wherever the stopped restore left
// the file, as it is when there is no fold folder.
func TestHostUpdateRestoreRefusesAFileWhoseChangeTimeMoved(t *testing.T) {
	aside := func(suffix string) func(*HostUpdateStartup) string {
		return func(u *HostUpdateStartup) string { return u.aside(suffix) }
	}
	live := func(suffix string) func(*HostUpdateStartup) string {
		return func(u *HostUpdateStartup) string { return filepath.Join(u.record.DataDir, "ao.db"+suffix) }
	}
	for _, tc := range []struct {
		name  string
		kills []string
		file  func(*HostUpdateStartup) string
	}{
		{"the log, aside", []string{"aside -wal"}, aside("-wal")},
		{"the database, not yet moved", []string{"aside -wal"}, live("")},
		{"the database, aside", []string{"swapped"}, aside("")},
		{"the folded clone", []string{"swapped"}, live("")},
		{"the log, put back", []string{"swapped", "undo -wal"}, live("-wal")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			update, failedRows, _ := failedUpdateOnDisk(t, true)
			data, path := update.record.DataDir, filepath.Join(update.record.DataDir, "ao.db")
			failedFiles := maps.Clone(update.state.Failed)
			for _, step := range tc.kills {
				restoreKilledAt(t, update, step)
			}
			touchChangeTime(t, tc.file(update))
			setRestoreClone(t, snapshotClone())
			for range 2 {
				requireRefused(t, data, update.release)
			}
			requireFailedFilesBack(t, path, failedFiles, failedRows)
		})
	}
}

// touchChangeTime changes nothing but the file's change time.
func touchChangeTime(t *testing.T, path string) {
	t.Helper()
	before, err := statUpdateCopyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 100 {
		info, err := os.Stat(path)
		if err == nil {
			err = os.Chmod(path, info.Mode().Perm())
		}
		if err != nil {
			t.Fatal(err)
		}
		now, err := statUpdateCopyFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if now.Changed != before.Changed {
			if !sameExchangedDatabase(now, before) {
				t.Fatalf("more than the change time changed: %+v, %+v", before, now)
			}
			return
		}
		time.Sleep(10 * time.Millisecond) // change times can be coarse
	}
	t.Fatal("the change time did not change")
}

// requireNoStrayLog fails when a log, its index or a journal sits beside a database other
// than the failed one it belongs to.
func requireNoStrayLog(t *testing.T, path string, failed map[string]updateCopyFile) {
	t.Helper()
	live, err := statUpdateCopyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		info, err := os.Lstat(path + suffix)
		if err == nil && !info.IsDir() && !sameExchangedDatabase(live, failed[""]) {
			t.Errorf("ao.db%s sits beside another database", suffix)
		}
	}
}

// failedUpdateOnDisk is a failed update with or without a log, with its state saved.
func failedUpdateOnDisk(t *testing.T, withLog bool) (update *HostUpdateStartup, failedRows, savedRows string) {
	t.Helper()
	update = newFailedUpdate(t)
	data := update.record.DataDir
	if withLog {
		leaveLog(t, data)
		update.state.Failed = databaseFiles(t, data)
	}
	if err := update.saveState(); err != nil {
		t.Fatal(err)
	}
	return update, mustEveryRow(t, filepath.Join(data, "ao.db")), mustEveryRow(t, update.snapshotPath())
}

func TestHostUpdateRestoreCanBeRetriedAfterAFoldFails(t *testing.T) {
	const childEnv = "AO_TEST_RESTORE_WITH_A_FAILING_FOLD"
	if os.Getenv(childEnv) == "" {
		// The file size limit is process-wide, so it is set in a child.
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		output, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		t.Logf("%s", output)
		return
	}
	signal.Ignore(unix.SIGXFSZ)
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	setLimit := func(size uint64) {
		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: size, Max: limit.Max}); err != nil {
			t.Fatal(err)
		}
	}
	for _, withLog := range []bool{true, false} {
		t.Run(fmt.Sprintf("log=%t", withLog), func(t *testing.T) {
			update, failedRows, savedRows := failedUpdateOnDisk(t, withLog)
			data, path := update.record.DataDir, filepath.Join(update.record.DataDir, "ao.db")
			setRestoreClone(t, snapshotClone())
			restoreStep = func(step string) {
				if step == "cloned" {
					setLimit(0) // folding the clone now fails on its first write
				}
			}
			err := update.restoreDatabase(t.Context())
			setLimit(limit.Cur)
			restoreStep = func(string) {}
			t.Logf("going back stopped with: %v", err)
			if err == nil || !strings.Contains(err.Error(), "could not fold") {
				t.Fatalf("the fold did not fail: %v", err)
			}
			if update.state.Converted != "" || !maps.Equal(databaseFiles(t, data), update.state.Failed) {
				t.Errorf("the live database was touched: %+v", update.state)
			}
			if _, err := os.Lstat(update.foldDir()); !os.IsNotExist(err) {
				t.Errorf("the half folded clone stayed: %v", err)
			}
			if err := update.restoreDatabase(t.Context()); err != nil {
				t.Fatalf("the retry: %v", err)
			}
			if mustEveryRow(t, path) != savedRows || mustEveryRow(t, update.state.Converted) != failedRows {
				t.Error("the retry did not keep every row")
			}
		})
	}
}

func TestHostUpdateRestoreCanBeRetriedWhenTheSwapCannotBeRecorded(t *testing.T) {
	// From "" nothing can be saved at all, and nothing may be moved then. From "swapped" the
	// files are aside and only the record of the swap fails.
	for _, from := range []string{"", "swapped"} {
		for _, withLog := range []bool{true, false} {
			t.Run(fmt.Sprintf("log=%t, unwritable from %q", withLog, from), func(t *testing.T) {
				update, failedRows, savedRows := failedUpdateOnDisk(t, withLog)
				data, path := update.record.DataDir, filepath.Join(update.record.DataDir, "ao.db")
				setRestoreClone(t, snapshotClone())
				unwritable := func(step string) {
					if step == from {
						if err := os.Chmod(update.release, 0o500); err != nil {
							t.Fatal(err)
						}
					}
				}
				restoreStep = unwritable
				t.Cleanup(func() { restoreStep = func(string) {}; _ = os.Chmod(update.release, 0o700) })
				unwritable("")
				err := update.restoreDatabase(t.Context())
				t.Logf("going back stopped with: %v", err)
				if err == nil {
					t.Skip("this user can write into a read-only folder")
				}
				restoreStep = func(string) {}
				if err := os.Chmod(update.release, 0o700); err != nil {
					t.Fatal(err)
				}
				if from == "" {
					if !maps.Equal(databaseFiles(t, data), update.state.Failed) {
						t.Error("files were moved although the move could not be recorded")
					}
				} else if info, err := os.Lstat(path + "-wal"); err != nil || !info.IsDir() {
					t.Errorf("nothing blocks the unrecorded database: %v", err)
				}
				retry := savedUpdate(t, data, update.release)
				if err := retry.restoreDatabase(t.Context()); err != nil {
					t.Fatalf("the retry: %v", err)
				}
				if mustEveryRow(t, path) != savedRows || mustEveryRow(t, retry.state.Converted) != failedRows {
					t.Error("the retry did not keep every row")
				}
			})
		}
	}
}

func TestHostUpdateRestoreStaysBlockedWhenTheFailedDatabaseCannotBeMarked(t *testing.T) {
	const childEnv = "AO_TEST_RESTORE_WITH_A_FAILING_MARK"
	if os.Getenv(childEnv) == "" {
		// The file size limit is process-wide, so it is set in a child.
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		return
	}
	var limit unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	setLimit := func(size uint64) {
		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: size, Max: limit.Max}); err != nil {
			t.Fatal(err)
		}
	}
	signal.Ignore(unix.SIGXFSZ)
	update, failedRows, savedRows := failedUpdateOnDisk(t, true)
	data, path := update.record.DataDir, filepath.Join(update.record.DataDir, "ao.db")
	setRestoreClone(t, snapshotClone())
	restoreStep = func(step string) {
		if step == "recorded" {
			setLimit(0) // the mark is the next write
		}
	}
	err := update.restoreDatabase(t.Context())
	setLimit(limit.Cur)
	restoreStep = func(string) {}
	t.Logf("going back stopped with: %v", err)
	if err == nil || !strings.Contains(err.Error(), "could not mark the failed database") {
		t.Fatalf("the mark did not fail: %v", err)
	}
	if info, err := os.Lstat(path + "-wal"); err != nil || !info.IsDir() {
		t.Errorf("nothing blocks the database: %v", err)
	}
	retry := savedUpdate(t, data, update.release)
	if err := retry.restoreDatabase(t.Context()); err != nil {
		t.Fatalf("the retry: %v", err)
	}
	if mustEveryRow(t, path) != savedRows || mustEveryRow(t, retry.state.Converted) != failedRows {
		t.Error("the retry did not keep every row")
	}
}

func TestHostUpdateRestoreCanBeRetriedAfterAFullDisk(t *testing.T) {
	const childEnv = "AO_TEST_RESTORE_ON_A_FULL_DISK"
	if os.Getenv(childEnv) == "" {
		// The size limit below holds for the whole process.
		cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.v", "-test.run=^"+t.Name()+"$")
		cmd.Env = append(os.Environ(), childEnv+"=1")
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, output)
		}
		return
	}
	update := newFailedUpdate(t, `CREATE TABLE big (v BLOB); INSERT INTO big VALUES (zeroblob(16777216))`)
	leaveLog(t, update.record.DataDir)
	update.state.Failed = databaseFiles(t, update.record.DataDir)
	if err := update.saveState(); err != nil {
		t.Fatal(err)
	}

	// A disk with room for the log but not for a copy: a size limit stops everything that is
	// written past it, and the clone, which takes no room, passes it.
	var unlimited unix.Rlimit
	if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &unlimited); err != nil {
		t.Fatal(err)
	}
	size := update.state.Snapshot.Copy.Size
	limit := func(bytes uint64) {
		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: bytes, Max: unlimited.Max}); err != nil {
			t.Fatal(err)
		}
	}
	signal.Ignore(unix.SIGXFSZ)
	setRestoreClone(t, func(source, target string) error {
		var now unix.Rlimit
		if err := unix.Getrlimit(unix.RLIMIT_FSIZE, &now); err != nil {
			return err
		}
		limit(unlimited.Cur)
		defer limit(now.Cur)
		return copyDatabaseFile(source, target)
	})
	previous := cloneFreeSpace
	cloneFreeSpace = func(string) (int64, error) { return size - 1, nil }
	limit(uint64(size / 2))
	first := update.restoreDatabase(t.Context())
	limit(unlimited.Cur)
	cloneFreeSpace = previous
	t.Logf("going back on a full disk stopped with: %v", first)
	if first == nil {
		t.Fatal("went back although nothing could be written")
	}
	if !maps.Equal(databaseFiles(t, update.record.DataDir), update.state.Failed) {
		t.Error("the stopped going-back changed the database files")
	}
	again := &HostUpdateStartup{release: update.release, record: update.record}
	if err := readHostUpdateFile(again.statePath(), &again.state); err != nil {
		t.Fatal(err)
	}
	if err := again.restoreDatabase(t.Context()); err != nil {
		t.Fatalf("going back is refused once there is room: %v", err)
	}
	requireCopiedRows(t, filepath.Join(update.record.DataDir, "ao.db"))
}

// TestHostUpdateOutsideProgram is another program with the database: its own process and
// connection, one statement for each line of input. It ends without closing the connection.
func TestHostUpdateOutsideProgram(t *testing.T) {
	path := os.Getenv(outsideEnv)
	if path == "" {
		return
	}
	db, err := sql.Open("sqlite", "file:"+(&url.URL{Path: path}).EscapedPath()+"?mode=rw&_pragma=busy_timeout(0)&_pragma=wal_autocheckpoint(0)")
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		reply := ""
		if _, err := db.ExecContext(t.Context(), in.Text()); err != nil {
			reply = err.Error()
		}
		fmt.Println("did " + reply)
	}
	os.Exit(0)
}

// openOutsideProgram starts one and returns what runs a statement in it, and what ends it.
func openOutsideProgram(t *testing.T, path string) (run func(string) error, end func()) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestHostUpdateOutsideProgram$")
	cmd.Env = append(os.Environ(), outsideEnv+"="+path)
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	end = sync.OnceFunc(func() {
		_ = in.Close()
		_ = cmd.Wait()
	})
	t.Cleanup(end)
	replies := bufio.NewScanner(out)
	return func(statement string) error {
		if _, err := fmt.Fprintln(in, statement); err != nil {
			return err
		}
		for replies.Scan() {
			if reply, ok := strings.CutPrefix(replies.Text(), "did "); ok {
				if reply == "" {
					return nil
				}
				return errors.New(reply)
			}
		}
		return errors.New("the outside program is gone")
	}, end
}

func TestHostUpdateRestoreStopsWhileAnotherProgramHasTheDatabaseOpen(t *testing.T) {
	const theirs = "theirs\n[outside]\n"
	write := []string{`CREATE TABLE theirs (v TEXT)`, `INSERT INTO theirs VALUES ('outside')`}
	for _, how := range []string{"only reading", "committed", "checkpointed", "uncommitted"} {
		t.Run(how, func(t *testing.T) {
			update, failedRows, _ := failedUpdateOnDisk(t, true)
			data, path := update.record.DataDir, filepath.Join(update.record.DataDir, "ao.db")
			other, _ := openOutsideProgram(t, path)
			must := func(statements ...string) {
				t.Helper()
				for _, statement := range statements {
					if err := other(statement); err != nil {
						t.Fatalf("%s: %v", statement, err)
					}
				}
			}
			must(`SELECT count(*) FROM t`)
			if how == "uncommitted" {
				must(`BEGIN IMMEDIATE`)
				must(write...)
			}
			update.state.Failed = databaseFiles(t, data) // as if it was open when the update failed
			if err := update.saveState(); err != nil {
				t.Fatal(err)
			}
			setRestoreClone(t, snapshotClone())
			restoreStep = func(step string) { t.Errorf("going back got as far as %q", step) }
			t.Cleanup(func() { restoreStep = func(string) {} })

			err := update.restoreDatabase(t.Context())
			t.Logf("going back stopped with: %v", err)
			if err == nil || !strings.Contains(err.Error(), "another program has the failed database open") {
				t.Fatalf("going back did not stop for the open database: %v", err)
			}
			if !maps.Equal(databaseFiles(t, data), update.state.Failed) {
				t.Error("the database files were changed")
			}
			if _, err := os.Lstat(update.foldDir()); !os.IsNotExist(err) {
				t.Errorf("a clone was made: %v", err)
			}
			switch how {
			case "only reading":
				if mustEveryRow(t, path) != failedRows {
					t.Error("our rows are not all in ao.db")
				}
				return
			case "uncommitted":
				must(`COMMIT`)
			case "committed":
				must(write...)
			case "checkpointed":
				must(write...)
				must(`PRAGMA wal_checkpoint(TRUNCATE)`)
			}
			if rows := mustEveryRow(t, path); strings.Replace(rows, theirs, "", 1) != failedRows || !strings.Contains(rows, theirs) {
				t.Error("their rows and ours are not all in ao.db")
			}
		})
	}
}

func TestHostUpdateRestoreNeverLeavesTheLogAway(t *testing.T) {
	for _, step := range []string{"aside -wal", "swapped"} {
		t.Run(step, func(t *testing.T) {
			update, _, _ := failedUpdateOnDisk(t, true)
			data, path := update.record.DataDir, filepath.Join(update.record.DataDir, "ao.db")
			failed := maps.Clone(update.state.Failed)
			setRestoreClone(t, snapshotClone())
			restoreKilledAt(t, update, step)
			log, err := os.OpenFile(filepath.Join(update.foldDir(), "aside-wal"), os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, err = log.Write(make([]byte, 64))
			if err := errors.Join(err, log.Close()); err != nil {
				t.Fatal(err)
			}
			if err := savedUpdate(t, data, update.release).restoreDatabase(t.Context()); err == nil {
				t.Fatal("a changed log was accepted")
			}
			for _, suffix := range []string{"", "-wal"} {
				if file, err := statUpdateCopyFile(path + suffix); err != nil || !file.sameFile(failed[suffix]) {
					t.Errorf("ao.db%s is not back: %v", suffix, err)
				}
			}
		})
	}
}
