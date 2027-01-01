//go:build !race

package sqlite

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pressly/goose/v3"

	"github.com/aoagents/agent-orchestrator/backend/internal/daemonmeta"
	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
	"github.com/aoagents/agent-orchestrator/backend/internal/domain"
)

func artifactVersionsByIDMigration(t *testing.T) int64 {
	t.Helper()
	for version, name := range shippedMigrations {
		if strings.HasSuffix(name, "_artifact_versions_by_artifact_id.sql") {
			return version
		}
	}
	t.Fatal("migration not found")
	return 0
}

func queryLines(t *testing.T, db *sql.DB, query string) []string {
	t.Helper()
	rows, err := db.Query(query)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for rows.Next() {
		values := make([]sql.NullString, len(columns))
		targets := make([]any, len(columns))
		for i := range values {
			targets[i] = &values[i]
		}
		if err := rows.Scan(targets...); err != nil {
			t.Fatal(err)
		}
		out = append(out, fmt.Sprint(values))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

const (
	versionsByPath = `SELECT session_id, path, version, sha256, size, content_type, mtime, CAST(created_at AS TEXT), source, harness, restored_from
		FROM session_artifact_versions ORDER BY 1, 2, 3`
	versionsByArtifact = `SELECT a.session_id, a.path, v.version, v.sha256, v.size, v.content_type, v.mtime, CAST(v.created_at AS TEXT), v.source, v.harness, v.restored_from
		FROM session_artifact_versions AS v JOIN session_artifacts AS a ON a.id = v.artifact_id ORDER BY 1, 2, 3`
	allArtifacts = `SELECT id, session_id, path, CAST(registered_at AS TEXT), file_dev, file_ino, file_birth, file_generation, file_mtime, previous_paths, CAST(created_at AS TEXT)
		FROM session_artifacts ORDER BY 1`
	schemaOfVersions = `SELECT name, sql FROM sqlite_schema WHERE type = 'table' AND name LIKE 'session_artifact%' ORDER BY name`
)

func seedArtifactVersionsByPath(t *testing.T, db *sql.DB) {
	t.Helper()
	mustExec(t, db, `INSERT INTO projects (id, path, registered_at) VALUES ('web', '/tmp/web', CURRENT_TIMESTAMP)`)
	for i, session := range []string{"web-1", "web-2"} {
		mustExec(t, db, `INSERT INTO sessions (id, project_id, kind, num, created_at, updated_at, activity_last_at)
			VALUES (?, 'web', 'worker', ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`, session, i+1)
	}
	mustExec(t, db, `INSERT INTO session_artifacts (id, session_id, path, registered_at, file_dev, file_ino, file_birth, previous_paths, created_at) VALUES
		('id-report', 'web-1', 'report.html', '2026-12-01 10:00:00+00:00', 1, 2, 3, '["draft.html"]', '2026-12-01 09:00:00+00:00'),
		('id-nofile', 'web-1', 'gone.html', '2026-12-01 10:00:00+00:00', 0, 0, 0, '[]', '2026-12-01 09:00:00+00:00'),
		('id-other', 'web-2', 'report.html', NULL, 1, 9, 9, '[]', '2026-12-01 09:00:00+00:00')`)
	version := func(session, path string, n int, sha, at, source string, restored int) {
		mustExec(t, db, `INSERT INTO session_artifact_versions (session_id, path, version, sha256, size, content_type, mtime, created_at, source, harness, restored_from)
			VALUES (?, ?, ?, ?, ?, 'text/html', ?, ?, ?, 'codex', ?)`, session, path, n, sha, n, n, at, source, restored)
	}
	for n := 11; n <= 60; n++ {
		version("web-1", "report.html", n, fmt.Sprintf("sha-%d", n%7), "2026-12-02 10:00:00+00:00", "agent", 0)
	}
	version("web-1", "report.html", 61, "sha-1", "2026-12-03 10:00:00+00:00", "user", 15)
	version("web-1", "untracked.md", 2, "sha-1", "2026-12-05 10:00:00+00:00", "user", 1)
	version("web-1", "untracked.md", 1, "sha-u", "2026-12-04 10:00:00+00:00", "agent", 0)
	version("web-2", "report.html", 1, "sha-1", "2026-12-02 10:00:00+00:00", "agent", 0)
}

func requireSoundDatabase(t *testing.T, db *sql.DB) {
	t.Helper()
	if problems := queryLines(t, db, `PRAGMA foreign_key_check`); len(problems) != 0 {
		t.Fatalf("foreign key problems: %v", problems)
	}
	var integrity string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity = %q, %v", integrity, err)
	}
}

func TestArtifactVersionsMoveToArtifactIDsAndBack(t *testing.T) {
	version := artifactVersionsByIDMigration(t)
	db := openMigratedDatabaseCopy(t, version-1)
	seedArtifactVersionsByPath(t, db)
	versions, artifacts := queryLines(t, db, versionsByPath), queryLines(t, db, allArtifacts)

	upTo(t, db, version)
	if got := queryLines(t, db, versionsByArtifact); !slices.Equal(got, versions) {
		t.Fatalf("versions after the move = %v, want %v", got, versions)
	}
	after := queryLines(t, db, allArtifacts)
	if len(after) != len(artifacts)+1 {
		t.Fatalf("artifacts after the move = %v", after)
	}
	for _, artifact := range artifacts {
		if !slices.Contains(after, artifact) {
			t.Fatalf("artifact %s changed: %v", artifact, after)
		}
	}
	var id, createdAt string
	if err := db.QueryRow(`SELECT id, CAST(created_at AS TEXT) FROM session_artifacts WHERE session_id = 'web-1' AND path = 'untracked.md'`).Scan(&id, &createdAt); err != nil {
		t.Fatal(err)
	}
	if len(id) != 36 || createdAt != "2026-12-04 10:00:00+00:00" {
		t.Fatalf("artifact made for versions without one = %q created %q", id, createdAt)
	}
	requireSoundDatabase(t, db)

	downTo(t, db, version-1)
	if got := queryLines(t, db, versionsByPath); !slices.Equal(got, versions) {
		t.Fatalf("versions after going back = %v, want %v", got, versions)
	}
	requireSoundDatabase(t, db)
}

func TestArtifactVersionsMoveRollsBackAndRetriesAfterAFailure(t *testing.T) {
	version := artifactVersionsByIDMigration(t)
	db := openMigratedDatabaseCopy(t, version-1)
	seedArtifactVersionsByPath(t, db)
	versions, artifacts, schema := queryLines(t, db, versionsByPath), queryLines(t, db, allArtifacts), queryLines(t, db, schemaOfVersions)
	// Taking the new index's name fails the last statement, after every row moved.
	mustExec(t, db, `CREATE TABLE idx_session_artifact_versions_sha_block (sha256 TEXT)`)
	mustExec(t, db, `DROP INDEX idx_session_artifact_versions_sha`)
	mustExec(t, db, `CREATE INDEX idx_session_artifact_versions_sha ON idx_session_artifact_versions_sha_block (sha256)`)

	gooseMu.Lock()
	err := goose.UpTo(db, "migrations", version)
	gooseMu.Unlock()
	if err == nil {
		t.Fatal("the move went through despite the taken index name")
	}
	if got := queryLines(t, db, versionsByPath); !slices.Equal(got, versions) {
		t.Fatalf("versions after a failed move = %v", got)
	}
	if got := queryLines(t, db, allArtifacts); !slices.Equal(got, artifacts) {
		t.Fatalf("artifacts after a failed move = %v", got)
	}

	mustExec(t, db, `DROP TABLE idx_session_artifact_versions_sha_block`)
	mustExec(t, db, `CREATE INDEX idx_session_artifact_versions_sha ON session_artifact_versions(session_id, sha256)`)
	if got := queryLines(t, db, schemaOfVersions); !slices.Equal(got, schema) {
		t.Fatalf("schema after a failed move = %v, want %v", got, schema)
	}
	upTo(t, db, version)
	if got := queryLines(t, db, versionsByArtifact); !slices.Equal(got, versions) {
		t.Fatalf("versions after the retry = %v", got)
	}
}

func openRawDatabase(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", databaseURI(filepath.Dir(path))+pragmas)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestOpenCopiesTheDatabaseBeforeArtifactVersionsMove(t *testing.T) {
	version := artifactVersionsByIDMigration(t)
	dataDir := t.TempDir()
	db := openMigratedDatabaseCopyAt(t, dataDir, version-1, pragmas)
	seedArtifactVersionsByPath(t, db)
	versions, artifacts := queryLines(t, db, versionsByPath), queryLines(t, db, allArtifacts)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	legacy := databaseCopyPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	stagingDir := filepath.Dir(legacy)
	stages := []string{"ao-before-update-owned.db.partial", "ao-before-update-owned.db.partial-wal", "ao-before-update-untracked.db.partial", "ao-before-update.db.partial"}
	for _, name := range stages {
		if err := os.WriteFile(filepath.Join(stagingDir, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	stageLock, err := datadirlock.AcquireNamed(t.Context(), stagingDir, updateCopyStageLockName, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := stageLock.RecordHandoff(stages[0]); err != nil {
		_ = stageLock.Release()
		t.Fatal(err)
	}
	if store, err := Open(dataDir); !errors.Is(err, datadirlock.ErrLocked) {
		if store != nil {
			_ = store.Close()
		}
		_ = stageLock.Release()
		t.Fatalf("migration with an active copy writer returned %v", err)
	}
	if err := stageLock.Release(); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second start has nothing to move and makes no copy
		store, err := Open(dataDir)
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
	}
	if body, err := os.ReadFile(legacy); err != nil || string(body) != "stale" {
		t.Fatalf("legacy copy was replaced: %q, %v", body, err)
	}
	for _, name := range stages[:2] {
		if _, err := os.Lstat(filepath.Join(stagingDir, name)); !os.IsNotExist(err) {
			t.Fatalf("owned staging file survived retry: %s, %v", name, err)
		}
	}
	for _, name := range stages[2:] {
		if body, err := os.ReadFile(filepath.Join(stagingDir, name)); err != nil || string(body) != name {
			t.Fatalf("untracked file changed: %s, %v", name, err)
		}
	}
	copies, err := filepath.Glob(filepath.Join(filepath.Dir(legacy), "ao-before-update-*.db"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("new copies = %v, %v; want one", copies, err)
	}
	target := copies[0]
	if info, err := os.Stat(target); err != nil || (runtime.GOOS != "windows" && info.Mode().Perm() != 0o600) {
		t.Fatalf("copy = %v, %v; want it private", info, err)
	}

	restored := t.TempDir()
	body, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(restored, "ao.db"), body, 0o600); err != nil {
		t.Fatal(err)
	}
	old := openRawDatabase(t, filepath.Join(restored, "ao.db"))
	var applied int64
	if err := old.QueryRow(`SELECT MAX(version_id) FROM goose_db_version`).Scan(&applied); err != nil || applied >= version {
		t.Fatalf("the copy has migration %d applied, %v; an older build would refuse it", applied, err)
	}
	if !slices.Equal(queryLines(t, old, versionsByPath), versions) || !slices.Equal(queryLines(t, old, allArtifacts), artifacts) {
		t.Fatal("the copy differs from the database it was made from")
	}
	requireSoundDatabase(t, old)
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(restored)
	if err != nil {
		t.Fatalf("update a restored copy: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if got := queryLines(t, openRawDatabase(t, filepath.Join(restored, "ao.db")), versionsByArtifact); !slices.Equal(got, versions) {
		t.Fatalf("versions after updating a restored copy = %v", got)
	}
}

func TestUpdateCopyPublishesWithoutExclusiveRenameSupport(t *testing.T) {
	dir := t.TempDir()
	legacy := filepath.Join(dir, "ao-before-update.db")
	partial := filepath.Join(dir, "ao-before-update-fixture.db.partial")
	if err := os.WriteFile(legacy, []byte("legacy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(partial, []byte("backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	path, err := publishUpdateCopy(partial, legacy, func(_, _ string) error { return errors.ErrUnsupported })
	if err != nil {
		t.Fatal(err)
	}
	if path == legacy || filepath.Dir(path) != dir {
		t.Fatalf("fallback reused the legacy path or left the backup directory: %s", path)
	}
	for name, want := range map[string]string{legacy: "legacy", path: "backup"} {
		if body, err := os.ReadFile(name); err != nil || string(body) != want {
			t.Fatalf("%s = %q, %v; want %q", name, body, err, want)
		}
	}
	if _, err := os.Stat(partial); !os.IsNotExist(err) {
		t.Fatalf("staging file survived publication: %v", err)
	}
}

func TestOpenCopiesIntoRelocatedBackupDirectory(t *testing.T) {
	dataDir := t.TempDir()
	backupDir := t.TempDir()
	db := openMigratedDatabaseCopyAt(t, dataDir, artifactVersionsByIDMigration(t)-1, pragmas)
	seedArtifactVersionsByPath(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(backupDir, filepath.Dir(databaseCopyPath(dataDir))); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("directory symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(backupDir, "ao-before-update.db")); err != nil {
		t.Fatalf("copy at the relocated destination: %v", err)
	}
	if _, err := os.Stat(updateCopyReceiptPath(backupDir)); !os.IsNotExist(err) {
		t.Fatalf("relocated copy was enrolled in expiry: %v", err)
	}
}

func TestOpenUnderLockReclaimsPreviousBuildStaging(t *testing.T) {
	dataDir := t.TempDir()
	db := openMigratedDatabaseCopyAt(t, dataDir, artifactVersionsByIDMigration(t)-1, pragmas)
	seedArtifactVersionsByPath(t, db)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	legacy := databaseCopyPath(dataDir)
	if err := os.MkdirAll(filepath.Dir(legacy), 0o700); err != nil {
		t.Fatal(err)
	}
	ownedStaging := []string{legacy + ".partial", legacy + ".partial-journal"}
	untracked := filepath.Join(filepath.Dir(legacy), "ao-before-update-untracked.db.partial")
	for _, path := range append(ownedStaging, legacy, untracked) {
		if err := os.WriteFile(path, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	lock, err := datadirlock.Acquire(t.Context(), dataDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	store, err := OpenWithDataDirLock(dataDir, false, lock)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range ownedStaging {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("reserved staging survived the retry: %v", err)
		}
	}
	for _, path := range []string{legacy, untracked} {
		if body, err := os.ReadFile(path); err != nil || string(body) != "fixture" {
			t.Fatalf("existing copy changed: %q, %v", body, err)
		}
	}
}

func TestTrackedUpdateCopyExpiry(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("durable file identity unavailable on this platform")
	}
	const build = "fixture 1"
	start := time.Now().UTC()
	for _, tc := range []struct {
		name       string
		age        time.Duration
		interrupt  bool
		otherBuild bool
		olderLock  bool
		replace    bool
		managed    bool
		unfinished bool
		expires    bool
	}{
		{name: "just protected", age: 7*24*time.Hour - time.Second},
		{name: "at cutoff", age: 7 * 24 * time.Hour, expires: true},
		{name: "past cutoff", age: 8 * 24 * time.Hour, expires: true},
		{name: "unclean stop", age: 8 * 24 * time.Hour, interrupt: true},
		{name: "intervening build", age: 8 * 24 * time.Hour, otherBuild: true},
		{name: "older build leaves SQLite unchanged", age: 8 * 24 * time.Hour, olderLock: true},
		{name: "replacement copy", age: 8 * 24 * time.Hour, replace: true},
		{name: "finished managed update", age: 8 * 24 * time.Hour, managed: true, expires: true},
		{name: "unfinished managed update", age: 8 * 24 * time.Hour, managed: true, unfinished: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.managed && !tc.unfinished && !hostUpdateRestoreSupported {
				t.Skip("managed updates cannot finish on this platform")
			}
			dataDir := t.TempDir()
			db := openMigratedDatabaseCopyAt(t, dataDir, artifactVersionsByIDMigration(t)-1, pragmas)
			seedArtifactVersionsByPath(t, db)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			var update *HostUpdateStartup
			if tc.managed {
				data, err := filepath.EvalSymlinks(dataDir)
				if err != nil {
					t.Fatal(err)
				}
				release := filepath.Join(data, "releases", "20261231000000-1")
				binary := releaseExecutable(release)
				if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(binary, []byte("fixture executable"), 0o700); err != nil {
					t.Fatal(err)
				}
				stamp, err := statUpdateCopyFile(binary)
				if err != nil {
					t.Fatal(err)
				}
				update = &HostUpdateStartup{
					release: release,
					record:  hostUpdateRecord{DataDir: data, Candidate: stamp},
					state:   hostUpdateState{PID: os.Getpid()},
				}
				if err := writeHostUpdateFile(filepath.Join(release, hostUpdateRecordName), update.record, false); err != nil {
					t.Fatal(err)
				}
			}
			boot := func(build string, now time.Time, wantBytes int64, clean bool) {
				t.Helper()
				lock, err := datadirlock.Acquire(t.Context(), dataDir, 0)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = lock.Release() }()
				startup, err := BeginUpdateCopyStartup(dataDir, build, lock.PreviousHandoff())
				if err != nil {
					t.Fatal(err)
				}
				store, err := update.OpenStore(dataDir, false, lock)
				if err != nil {
					t.Fatal(err)
				}
				defer func() {
					if store != nil {
						_ = store.Close()
					}
				}()
				if !tc.unfinished {
					if err := update.ReadyToServe(); err != nil {
						t.Fatal(err)
					}
				}
				bytes, err := startup.Healthy(now)
				if err != nil || bytes != wantBytes {
					t.Fatalf("healthy removed %d bytes, %v, want %d", bytes, err, wantBytes)
				}
				if err := store.Close(); err != nil {
					t.Fatal(err)
				}
				store = nil
				if clean {
					if err := startup.Closed(now, lock.RecordHandoff); err != nil {
						t.Fatal(err)
					}
				}
			}
			boot(build, start, 0, !tc.interrupt)
			copyPath := databaseCopyPath(dataDir)
			copyInfo, err := os.Stat(copyPath)
			if err != nil {
				t.Fatal(err)
			}
			if tc.otherBuild {
				boot("fixture older build", start.Add(time.Hour), 0, true)
			}
			if tc.olderLock {
				lock, err := datadirlock.Acquire(t.Context(), dataDir, 0)
				if err != nil {
					t.Fatal(err)
				}
				if err := lock.Release(); err != nil {
					t.Fatal(err)
				}
			}
			if tc.replace {
				body, err := os.ReadFile(copyPath)
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(copyPath+".fixture", body, 0o600); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(copyPath+".fixture", copyPath); err != nil {
					t.Fatal(err)
				}
			}
			var wantBytes int64
			if tc.expires {
				wantBytes = copyInfo.Size()
			}
			boot(build, start.Add(tc.age), wantBytes, true)
			if _, err := os.Stat(copyPath); tc.expires && !os.IsNotExist(err) || !tc.expires && err != nil {
				t.Fatalf("expired = %v, copy stat: %v", tc.expires, err)
			}
			if tc.otherBuild || tc.olderLock || tc.interrupt {
				boot(build, start.Add(tc.age+7*24*time.Hour), copyInfo.Size(), true)
			}
		})
	}
}

func TestProtectedUpdateCopyRollsBackWithConversationHistory(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("durable file identity unavailable on this platform")
	}
	dataDir := t.TempDir()
	version := artifactVersionsByIDMigration(t)
	db := openMigratedDatabaseCopyAt(t, dataDir, version-1, pragmas)
	seedArtifactVersionsByPath(t, db)
	mustExec(t, db, `UPDATE sessions SET session_mode = 'chat' WHERE id = 'web-1'`)
	mustExec(t, db, `INSERT INTO conversations (id, scope, project_id, session_id, current_session_id, latest_sequence, created_at, updated_at)
		VALUES ('fixture-conversation', 'session', 'web', 'web-1', 'web-1', 2, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	mustExec(t, db, `INSERT INTO conversation_turns (id, conversation_id, handled_by_session_id, provider_turn_id, state, requested_at)
		VALUES ('fixture-turn', 'fixture-conversation', 'web-1', 'provider-turn', 'completed', CURRENT_TIMESTAMP)`)
	mustExec(t, db, `INSERT INTO conversation_messages (id, conversation_id, turn_id, sequence, role, origin, text, created_at, updated_at) VALUES
		('fixture-prompt', 'fixture-conversation', 'fixture-turn', 1, 'user', 'human', 'fixture rollback prompt', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP),
		('fixture-answer', 'fixture-conversation', 'fixture-turn', 2, 'assistant', 'provider', 'fixture rollback answer', CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	oldVersions := queryLines(t, db, versionsByPath)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	const build = "fixture-upgrade"
	start := time.Now().UTC()
	upgrade := func(now time.Time, want int64, check func(*Store)) {
		t.Helper()
		lock, err := datadirlock.Acquire(t.Context(), dataDir, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = lock.Release() }()
		startup, err := BeginUpdateCopyStartup(dataDir, build, lock.PreviousHandoff())
		if err != nil {
			t.Fatal(err)
		}
		store, err := OpenWithDataDirLock(dataDir, false, lock)
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if store != nil {
				_ = store.Close()
			}
		}()
		if bytes, err := startup.Healthy(now); err != nil || bytes != want {
			t.Fatalf("healthy removed %d bytes, %v, want %d", bytes, err, want)
		}
		if check != nil {
			check(store)
		}
		if err := store.Close(); err != nil {
			t.Fatal(err)
		}
		store = nil
		if err := startup.Closed(now, lock.RecordHandoff); err != nil {
			t.Fatal(err)
		}
	}
	upgrade(start, 0, nil)
	upgrade(start.Add(6*24*time.Hour), 0, nil)
	copyPath := databaseCopyPath(dataDir)
	body, err := os.ReadFile(copyPath)
	if err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dataDir, "ao.db")
	if err := os.Rename(dbPath, filepath.Join(t.TempDir(), "migrated.db")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dbPath, body, 0o600); err != nil {
		t.Fatal(err)
	}
	old := openRawDatabase(t, dbPath)
	if got := queryLines(t, old, versionsByPath); !slices.Equal(got, oldVersions) {
		t.Fatalf("rollback artifact history = %v", got)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	secondStart := start.Add(8 * 24 * time.Hour)
	upgrade(secondStart, 0, func(store *Store) {
		checkRestoredUpdateCopyConversation(t, store)
	})
	tracked, err := readUpdateCopyReceipt(filepath.Dir(copyPath))
	if err != nil || tracked.Name == filepath.Base(copyPath) || !tracked.FirstHealthy.Equal(secondStart) {
		t.Fatalf("re-upgrade receipt = %+v, %v", tracked, err)
	}
	upgrade(secondStart.Add(7*24*time.Hour), tracked.Copy.Size, nil)
	if saved, err := os.ReadFile(copyPath); err != nil || !slices.Equal(saved, body) {
		t.Fatalf("original rollback copy changed, %v", err)
	}
}

func checkRestoredUpdateCopyConversation(t *testing.T, store *Store) {
	t.Helper()
	ctx := t.Context()
	if _, found, err := store.GetSession(ctx, "web-1"); err != nil || !found {
		t.Fatalf("restored session found = %v, %v", found, err)
	}
	for range 2 {
		if err := store.AppendImportedUserMessage(ctx, "fixture-conversation", "provider-turn", domain.ConversationMessage{ID: "fixture-duplicate", Text: "fixture rollback prompt"}, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	messages, err := store.ConversationMessages(ctx, "fixture-conversation")
	if err != nil || len(messages) != 2 || messages[0].ID != "fixture-prompt" || messages[1].ID != "fixture-answer" {
		t.Fatalf("restored conversation = %+v, %v", messages, err)
	}
	hits, err := store.SearchConversationMessages(ctx, "rollback answer")
	if err != nil || len(hits) != 1 || hits[0].MessageID != "fixture-answer" {
		t.Fatalf("restored search = %+v, %v", hits, err)
	}
}

func TestOpenChangesNothingWhenTheDatabaseCopyFails(t *testing.T) {
	version := artifactVersionsByIDMigration(t)
	dataDir := t.TempDir()
	// Several migrations are pending: none of them may run.
	db := openMigratedDatabaseCopyAt(t, dataDir, 20261220000000000, pragmas)
	seedArtifactVersionsByPath(t, db)
	before := append(queryLines(t, db, versionsByPath), queryLines(t, db, `SELECT version_id, is_applied FROM goose_db_version ORDER BY id`)...)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	blocker := filepath.Dir(databaseCopyPath(dataDir))
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if store, err := Open(dataDir); err == nil {
		_ = store.Close()
		t.Fatal("the database was updated without a copy")
	} else if !strings.Contains(err.Error(), "nothing was changed") {
		t.Fatalf("err = %v", err)
	}
	db = openRawDatabase(t, filepath.Join(dataDir, "ao.db"))
	after := append(queryLines(t, db, versionsByPath), queryLines(t, db, `SELECT version_id, is_applied FROM goose_db_version ORDER BY id`)...)
	if !slices.Equal(after, before) {
		t.Fatal("a failed copy changed the database")
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}
	store, err := Open(dataDir)
	if err != nil {
		t.Fatalf("open once the copy can be made: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	var applied int64
	if err := openRawDatabase(t, filepath.Join(dataDir, "ao.db")).QueryRow(`SELECT MAX(version_id) FROM goose_db_version`).Scan(&applied); err != nil || applied < version {
		t.Fatalf("applied = %d, %v", applied, err)
	}
}

func TestHostUpdateRestoreKeepsConvertedDatabase(t *testing.T) {
	if !hostUpdateRestoreSupported {
		t.Skip("durable file identity unavailable on this platform")
	}
	dataDir := t.TempDir()
	path := filepath.Join(dataDir, "ao.db")
	db := openRawDatabase(t, path)
	mustExec(t, db, `CREATE TABLE fixture (value TEXT); INSERT INTO fixture VALUES ('before update')`)
	backup, err := copyDatabase(t.Context(), db, databaseCopyPath(dataDir), false)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, db, `UPDATE fixture SET value = 'after migration'`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	files, err := updateDatabaseFiles(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(t.TempDir(), "20260101000000-1")
	if err := os.Mkdir(release, 0o700); err != nil {
		t.Fatal(err)
	}
	update := &HostUpdateStartup{
		release: release, record: hostUpdateRecord{DataDir: dataDir},
		state: hostUpdateState{Snapshot: updateCopyReceipt{Name: filepath.Base(backup)}, Ledger: "no-ledger", Failed: files},
	}
	if err := update.restoreDatabase(t.Context()); err != nil {
		t.Fatalf("restore failed update: %v", err)
	}
	update.state.Restored = false
	if err := update.saveState(); err != nil {
		t.Fatal(err)
	}
	restarted := &HostUpdateStartup{release: release, record: update.record}
	if err := readHostUpdateFile(restarted.statePath(), &restarted.state); err != nil {
		t.Fatal(err)
	}
	if err := restarted.restoreDatabase(t.Context()); err != nil {
		t.Fatalf("resume after exchange before the restored marker: %v", err)
	}
	if !restarted.state.Restored {
		t.Fatal("recovery did not complete its durable marker")
	}
	for file, want := range map[string]string{path: "before update", update.state.Converted: "after migration", backup: "before update"} {
		uri := url.URL{Path: file}
		reader, err := sql.Open("sqlite", "file:"+uri.EscapedPath()+"?mode=ro&immutable=1")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = reader.Close() })
		var got string
		if err := reader.QueryRow(`SELECT value FROM fixture`).Scan(&got); err != nil || got != want {
			t.Fatalf("%s: got %q, %v, want %q", file, got, err, want)
		}
	}
}

func TestManagedUpdateSnapshotRetention(t *testing.T) {
	if !hostUpdateRestoreSupported {
		t.Skip("durable file identity unavailable on this platform")
	}
	for _, scenario := range []string{"second ready", "second receipt fails", "second restored", "cleanup interrupted", "prior unresolved", "prior restore in progress"} {
		t.Run(scenario, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dataDir := filepath.Join(root, "data")
			if err := os.Mkdir(dataDir, 0o700); err != nil {
				t.Fatal(err)
			}
			dbPath := filepath.Join(dataDir, "ao.db")
			db := openRawDatabase(t, dbPath)
			mustExec(t, db, `CREATE TABLE fixture(value TEXT); INSERT INTO fixture VALUES ('before first')`)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			lock, err := datadirlock.Acquire(t.Context(), dataDir, 0)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Release() }()

			newAttempt := func(name string) *HostUpdateStartup {
				release := filepath.Join(root, "releases", name)
				binary := releaseExecutable(release)
				if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(binary, []byte("fixture executable"), 0o700); err != nil {
					t.Fatal(err)
				}
				stamp, err := statUpdateCopyFile(binary)
				if err != nil {
					t.Fatal(err)
				}
				return &HostUpdateStartup{
					release: release,
					record:  hostUpdateRecord{DataDir: dataDir, Candidate: stamp},
					state:   hostUpdateState{PID: os.Getpid()},
				}
			}
			first := newAttempt("20261230000000-1")
			if err := writeHostUpdateFile(filepath.Join(first.release, hostUpdateRecordName), first.record, false); err != nil {
				t.Fatal(err)
			}
			if err := first.snapshotBeforeOpeningWriter(t.Context(), dataDir, false); err != nil {
				t.Fatal(err)
			}
			switch scenario {
			case "prior unresolved":
			case "prior restore in progress":
				first.state.Converted = "fixture restore in progress"
				if err := first.saveState(); err != nil {
					t.Fatal(err)
				}
			default:
				if err := first.ReadyToServe(); err != nil {
					t.Fatal(err)
				}
			}
			db = openRawDatabase(t, dbPath)
			mustExec(t, db, `UPDATE fixture SET value = 'before second'`)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			untracked := filepath.Join(filepath.Dir(first.snapshotPath()), "ao-before-update-untracked.db")
			if err := os.WriteFile(untracked, []byte("untracked"), 0o600); err != nil {
				t.Fatal(err)
			}
			second := newAttempt("20261231000000-2")
			second.record.PreviousPath, second.record.Previous = first.release, first.record.Candidate
			if scenario == "second receipt fails" {
				if err := os.Mkdir(second.statePath(), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := second.snapshotBeforeOpeningWriter(t.Context(), dataDir, false); err == nil {
					t.Fatal("published a tracking receipt despite failing to save the attempt")
				}
				current, err := readUpdateCopyReceipt(filepath.Dir(first.snapshotPath()))
				if err != nil || !current.identifies(first.state.Snapshot) {
					t.Fatalf("first receipt was replaced: %v", err)
				}
				if err := first.verifySnapshot(t.Context()); err != nil {
					t.Fatal(err)
				}
				return
			}
			if err := second.snapshotBeforeOpeningWriter(t.Context(), dataDir, false); err != nil {
				t.Fatal(err)
			}
			if err := first.verifySnapshot(t.Context()); err != nil {
				t.Fatalf("previous snapshot unavailable before second readiness: %v", err)
			}
			switch scenario {
			case "second restored":
				db = openRawDatabase(t, dbPath)
				mustExec(t, db, `UPDATE fixture SET value = 'after second'`)
				if err := db.Close(); err != nil {
					t.Fatal(err)
				}
				if err := second.RecordFailure(); err != nil {
					t.Fatal(err)
				}
				if err := second.restoreDatabase(t.Context()); err != nil {
					t.Fatal(err)
				}
				var got string
				if err := openRawDatabase(t, dbPath).QueryRow(`SELECT value FROM fixture`).Scan(&got); err != nil || got != "before second" {
					t.Fatalf("restored wrong snapshot: %q, %v", got, err)
				}
			case "cleanup interrupted":
				second.state.Ready = true
				if err := second.saveState(); err != nil {
					t.Fatal(err)
				}
				retry := &HostUpdateStartup{release: second.release, record: second.record}
				if err := readHostUpdateFile(retry.statePath(), &retry.state); err != nil {
					t.Fatal(err)
				}
				for range 2 {
					if err := retry.pruneSupersededCopy(); err != nil {
						t.Fatal(err)
					}
				}
			default:
				if err := second.ReadyToServe(); err != nil {
					t.Fatal(err)
				}
			}
			_, err = os.Lstat(first.snapshotPath())
			if scenario == "second ready" || scenario == "cleanup interrupted" {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("resolved previous snapshot was not removed: %v", err)
				}
			} else if err != nil {
				t.Fatalf("protected previous snapshot was removed: %v", err)
			}
			if err := second.verifySnapshot(t.Context()); err != nil {
				t.Fatal(err)
			}
			if content, err := os.ReadFile(untracked); err != nil || string(content) != "untracked" {
				t.Fatalf("untracked snapshot changed: %v", err)
			}
		})
	}
}

func TestCompletedHostUpdatePermitsOrdinaryStartup(t *testing.T) {
	if !hostUpdateRestoreSupported {
		t.Skip("requires host update file identity")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(root, "releases", "20261231000000-1")
	binary := releaseExecutable(release)
	if err := os.MkdirAll(filepath.Dir(binary), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(binary, []byte("changed executable"), 0o700); err != nil {
		t.Fatal(err)
	}
	record := hostUpdateRecord{DataDir: filepath.Join(root, "previous-data"), Build: "prior build"}
	if err := writeHostUpdateFile(filepath.Join(release, hostUpdateRecordName), record, false); err != nil {
		t.Fatal(err)
	}
	state := &HostUpdateStartup{release: release, state: hostUpdateState{Ready: true}}
	if err := state.saveState(); err != nil {
		t.Fatal(err)
	}
	if update, err := BeginHostUpdate(binary, root, nil); update != nil || err != nil {
		t.Fatalf("completed attempt blocks ordinary startup: %v", err)
	}
	if _, err := loadHostUpdate(binary, root, false); err == nil {
		t.Fatal("recovery accepted mismatched completed attempt")
	}
	state.state.Ready = false
	if err := state.saveState(); err != nil {
		t.Fatal(err)
	}
	if _, err := BeginHostUpdate(binary, root, nil); err == nil {
		t.Fatal("pending attempt accepted another data directory")
	}
}

func TestHostUpdatePreviousProcessIdentity(t *testing.T) {
	pid := os.Getpid()
	start := hostUpdateProcessStart(pid)
	if start.IsZero() {
		t.Skip("current process birth time unavailable")
	}
	record := hostUpdateRecord{PreviousPID: pid, PreviousBorn: start}
	if record.previousProcessExited() {
		t.Fatal("verified live previous process was treated as exited")
	}
	record.PreviousBorn = start.Add(-time.Hour)
	if !record.previousProcessExited() {
		t.Fatal("reused PID blocked upgrade")
	}
}

func TestHostUpdatePreWriterOnlyAllowsEmptyWAL(t *testing.T) {
	if !hostUpdateRestoreSupported {
		t.Skip("requires host update file identity")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "ao.db")
	if err := os.WriteFile(path, []byte("unchanged database"), 0o600); err != nil {
		t.Fatal(err)
	}
	initial, err := updateDatabaseFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	update := &HostUpdateStartup{
		record: hostUpdateRecord{DataDir: dir},
		state:  hostUpdateState{BeforeWriter: true, Initial: initial},
	}
	write := func(wal string) {
		t.Helper()
		if err := os.WriteFile(path+"-wal", []byte(wal), 0o600); err != nil {
			t.Fatal(err)
		}
		files, err := updateDatabaseFiles(dir)
		if err != nil {
			t.Fatal(err)
		}
		update.state.Failed = files
	}
	write("")
	if !update.unchangedBeforeWriter() {
		t.Fatal("an empty WAL prevented release-only recovery")
	}
	update.state.Failed = nil
	if !update.unchangedBeforeWriter() {
		t.Fatal("interruption before recording failure prevented release-only recovery")
	}
	update.state.BeforeWriter = false
	if update.unchangedBeforeWriter() {
		t.Fatal("possible writer startup allowed release-only recovery")
	}
	update.state.BeforeWriter = true
	write("nonempty WAL")
	if update.unchangedBeforeWriter() {
		t.Fatal("an unverified WAL allowed release-only recovery")
	}
	update.state.Failed = nil
	if update.unchangedBeforeWriter() {
		t.Fatal("interruption with an unverified WAL allowed release-only recovery")
	}
}

func TestHostUpdateExitBeforeStartupReceipt(t *testing.T) {
	update := &HostUpdateStartup{state: hostUpdateState{PreparedOnly: true}}
	if !update.candidateExited(0, true) {
		t.Fatal("installer stopped its service before a startup receipt could be written")
	}
	if update.candidateExited(0, false) || update.candidateExited(os.Getpid(), false) {
		t.Fatal("unverified desktop candidate exit allowed recovery")
	}
	update.state.PreparedOnly = false
	if update.candidateExited(0, true) {
		t.Fatal("an incomplete existing startup receipt allowed recovery")
	}
}

func TestStoppedSelectedHostRecoversBeforeWriter(t *testing.T) {
	if !hostUpdateRestoreSupported {
		t.Skip("requires host update file identity")
	}
	if daemonmeta.BuildIdentity() == "" {
		t.Skip("fixture requires an exact build stamp")
	}
	for _, scenario := range []string{"stopped predecessor", "missing candidate", "nonexecutable candidate"} {
		t.Run(scenario, func(t *testing.T) {
			testPreparedHostRecovery(t, scenario)
		})
	}
}

func testPreparedHostRecovery(t *testing.T, scenario string) {
	t.Helper()
	host, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dataDir := t.TempDir()
	previous := filepath.Join(host, "releases", "20260101000000-101")
	candidate := filepath.Join(host, "releases", "20260101000001-102")
	for _, release := range []string{previous, candidate} {
		exe := releaseExecutable(release)
		if err := os.MkdirAll(filepath.Dir(exe), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(exe, []byte("#!/bin/sh\nexit 19\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	current := filepath.Join(host, "current")
	if err := os.Symlink(previous, current); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(host, ".install.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dbPath := filepath.Join(dataDir, "ao.db")
	db := openRawDatabase(t, dbPath)
	mustExec(t, db, `CREATE TABLE fixture (value TEXT); INSERT INTO fixture VALUES ('old data')`)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	exe := releaseExecutable(candidate)
	if unsupported, err := RecordHostUpdate(exe, dataDir, "", 0, true); err != nil || unsupported {
		t.Fatalf("prepare with stopped previous release: unsupported=%t err=%v", unsupported, err)
	}
	if err := os.Remove(current); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(candidate, current); err != nil {
		t.Fatal(err)
	}
	runFile := filepath.Join(dataDir, "running.json")
	var recovery HostUpdateRecovery
	switch scenario {
	case "stopped predecessor":
		child := exec.CommandContext(t.Context(), exe)
		if err := child.Run(); child.ProcessState == nil || child.ProcessState.ExitCode() != 19 {
			t.Fatalf("candidate did not exit before writer startup: %v", err)
		}
		recovery, err = RestoreHostUpdate(t.Context(), exe, dataDir, runFile, child.Process.Pid, false)
	default:
		helper := filepath.Join(host, "packaged-ao")
		if err := os.WriteFile(helper, []byte("#!/bin/sh\nexit 19\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		if scenario == "missing candidate" {
			if err := os.Remove(exe); err != nil {
				t.Fatal(err)
			}
		} else if err := os.Chmod(exe, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := RestorePreparedHostUpdate(t.Context(), helper, candidate, dataDir, runFile, os.Getpid(), false); err == nil {
			t.Fatal("a live candidate was eligible for release-only recovery")
		}
		recovery, err = RestorePreparedHostUpdate(t.Context(), helper, candidate, dataDir, runFile, 0, false)
	}
	if err != nil || recovery.PreviousExecutable != releaseExecutable(previous) || recovery.ConvertedDatabase != "" {
		t.Fatalf("release-only recovery: %+v, %v", recovery, err)
	}
	selected, err := filepath.EvalSymlinks(current)
	if err != nil || selected != previous {
		t.Fatalf("current release = %q, %v", selected, err)
	}
	after, err := os.ReadFile(dbPath)
	if err != nil || !slices.Equal(before, after) {
		t.Fatalf("release-only recovery touched the SQLite file: %v", err)
	}
}

func TestHostUpdateRecoversAbruptWriterExit(t *testing.T) {
	const fixtureEnv = "AO_TEST_ABRUPT_HOST_UPDATE_ROOT"
	if root := os.Getenv(fixtureEnv); root != "" {
		runAbruptHostWriter(t, root)
		return
	}
	if !hostUpdateRestoreSupported {
		t.Skip("requires host update file identity")
	}
	if daemonmeta.BuildIdentity() == "" {
		t.Skip("fixture requires an exact build stamp")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	candidate := filepath.Join(root, "releases", "20260102000000-102")
	previous := filepath.Join(root, "releases", "20260101000000-101")
	for _, release := range []string{previous, candidate} {
		if err := os.MkdirAll(filepath.Dir(releaseExecutable(release)), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prior := releaseExecutable(previous)
	if err := os.WriteFile(prior, []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	source, err := os.Open(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.Close() }()
	exe := releaseExecutable(candidate)
	binary, err := os.OpenFile(exe, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o700)
	if err != nil {
		t.Fatal(err)
	}
	_, copyErr := io.Copy(binary, source)
	if err := errors.Join(copyErr, binary.Close()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".install.lock"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(root, "data")
	if err := os.Mkdir(dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	db := openMigratedDatabaseCopyAt(t, dataDir, artifactVersionsByIDMigration(t)-1, pragmas)
	mustExec(t, db, `CREATE TABLE recovery_fixture (value TEXT); INSERT INTO recovery_fixture VALUES ('before update')`)
	oldLedger, err := migrationLedgerDigest(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	previousChild := exec.CommandContext(t.Context(), prior)
	if err := previousChild.Run(); err != nil {
		t.Fatal(err)
	}
	if unsupported, err := RecordHostUpdate(exe, dataDir, prior, previousChild.Process.Pid, true); err != nil || unsupported {
		t.Fatalf("prepare fixture update: unsupported=%t err=%v", unsupported, err)
	}
	current := filepath.Join(root, "current")
	if err := os.Symlink(candidate, current); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	var output strings.Builder
	child := exec.CommandContext(ctx, exe, "-test.run=^TestHostUpdateRecoversAbruptWriterExit$")
	child.Env = append(os.Environ(), fixtureEnv+"="+root)
	child.Stdout, child.Stderr = &output, &output
	stdin, err := child.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = stdin.Close() }()
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if child.ProcessState == nil {
			_ = child.Process.Kill()
			_ = child.Wait()
		}
	}()
	for {
		if _, err := os.Stat(filepath.Join(root, "committed")); err == nil {
			break
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			_ = child.Wait()
			t.Fatalf("candidate never committed before readiness: %v\n%s", ctx.Err(), output.String())
		case <-time.After(10 * time.Millisecond):
		}
	}
	runFile := filepath.Join(dataDir, "running.json")
	if _, err := RestoreHostUpdate(t.Context(), exe, dataDir, runFile, child.Process.Pid, false); err == nil {
		t.Fatal("recovery accepted the live candidate")
	}
	if err := child.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := child.Wait(); err == nil || child.ProcessState.ExitCode() != -1 {
		t.Fatalf("expected abrupt candidate death: %v", err)
	}
	var state hostUpdateState
	if err := readHostUpdateFile(filepath.Join(candidate, hostUpdateStateName), &state); err != nil {
		t.Fatal(err)
	}
	if state.BeforeWriter || state.Ready || len(state.Failed) != 0 || state.Snapshot.Name == "" || state.PID != child.Process.Pid {
		t.Fatalf("fixture did not stop in the expected startup phase: %+v", state)
	}
	if _, err := RestorePreparedHostUpdate(t.Context(), source.Name(), candidate, dataDir, runFile, child.Process.Pid, false); err == nil {
		t.Fatal("release-only recovery accepted a candidate that opened the writer")
	}
	recovery, err := RestoreHostUpdate(t.Context(), exe, dataDir, runFile, child.Process.Pid, false)
	if err != nil || recovery.PreviousExecutable != prior || recovery.ConvertedDatabase == "" {
		t.Fatalf("abrupt writer recovery: %+v, %v", recovery, err)
	}
	if selected, err := filepath.EvalSymlinks(current); err != nil || selected != previous {
		t.Fatalf("prior release was not selected: %q, %v", selected, err)
	}
	db = openRawDatabase(t, filepath.Join(dataDir, "ao.db"))
	if restored, err := migrationLedgerDigest(t.Context(), db); err != nil || restored != oldLedger {
		t.Fatalf("prior migration ledger was not restored: %q, %v", restored, err)
	}
	converted, err := sql.Open("sqlite", "file:"+(&url.URL{Path: recovery.ConvertedDatabase}).EscapedPath()+"?mode=ro&immutable=1")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = converted.Close() }()
	var value string
	if err := converted.QueryRow(`SELECT value FROM recovery_fixture`).Scan(&value); err != nil || value != "committed by candidate" {
		t.Fatalf("converted data was not retained: %q, %v", value, err)
	}
}

func runAbruptHostWriter(t *testing.T, root string) {
	t.Helper()
	dataDir := filepath.Join(root, "data")
	lock, err := datadirlock.Acquire(t.Context(), dataDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Release() }()
	update, err := BeginHostUpdate(os.Args[0], dataDir, lock)
	if err != nil || update == nil {
		t.Fatalf("begin update: %v", err)
	}
	store, err := update.OpenStore(dataDir, false, lock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = store.Close() }()
	db := openRawDatabase(t, filepath.Join(dataDir, "ao.db"))
	mustExec(t, db, `UPDATE recovery_fixture SET value = 'committed by candidate'`)
	if err := os.WriteFile(filepath.Join(root, "committed"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, os.Stdin)
}

func TestUnmanagedRetryReusesOnlyTheSameDatabaseGeneration(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	dir := t.TempDir()
	db := openRawDatabase(t, filepath.Join(dir, "ao.db"))
	mustExec(t, db, `CREATE TABLE fixture(value TEXT); INSERT INTO fixture VALUES ('original')`)
	files, err := updateDatabaseFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	source := updateCopyReceipt{
		SourceDB: files[""], RetryBuild: "fixture build", RetryLedger: "no-ledger", RetryWAL: committedCopyWAL(files["-wal"]),
	}
	path, err := copyDatabase(t.Context(), db, databaseCopyPath(dir), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := trackPendingCopy(t.Context(), dir, path, source); err != nil {
		t.Fatal(err)
	}
	original, exact := verifiedPendingCopy(t.Context(), dir, source)
	if !exact {
		t.Fatal("matching retry could not reuse its snapshot")
	}
	dirtySource, dirtyReceipt := source, original
	dirtySource.RetryBuild += "-dirty"
	dirtyReceipt.RetryBuild = dirtySource.RetryBuild
	if err := writeUpdateCopyReceipt(filepath.Dir(path), dirtyReceipt); err != nil {
		t.Fatal(err)
	}
	if _, exact := verifiedPendingCopy(t.Context(), dir, dirtySource); !exact {
		t.Fatal("matching dirty build could not reuse its exact snapshot")
	}
	mustExec(t, db, `UPDATE fixture SET value = 'changed'`)
	files, err = updateDatabaseFiles(dir)
	if err != nil {
		t.Fatal(err)
	}
	source.SourceDB, source.RetryWAL = files[""], committedCopyWAL(files["-wal"])
	dirtySource.SourceDB, dirtySource.RetryWAL = source.SourceDB, source.RetryWAL
	if receipt, exact := verifiedPendingCopy(t.Context(), dir, dirtySource); receipt.Name != "" || exact {
		t.Fatalf("a dirty build accepted an older snapshot: %q, exact %t", receipt.Name, exact)
	}
	if err := writeUpdateCopyReceipt(filepath.Dir(path), original); err != nil {
		t.Fatal(err)
	}
	receipt, exact := verifiedPendingCopy(t.Context(), dir, source)
	if receipt.Name != filepath.Base(path) || exact {
		t.Fatalf("changed database generation must keep only the original recovery point: %q, exact %t", receipt.Name, exact)
	}
	for _, control := range []struct {
		name   string
		change func(*updateCopyReceipt)
	}{
		{"ready", func(r *updateCopyReceipt) { r.CaptureReady = true }},
		{"different build", func(r *updateCopyReceipt) { r.RetryBuild = "another build" }},
		{"different database", func(r *updateCopyReceipt) { r.SourceDB.Inode++ }},
		{"mismatched ledger", func(r *updateCopyReceipt) { r.RetryLedger = "different ledger" }},
		{"mismatched copy", func(r *updateCopyReceipt) { r.Copy.Inode++ }},
	} {
		t.Run(control.name, func(t *testing.T) {
			changed := receipt
			control.change(&changed)
			if err := writeUpdateCopyReceipt(filepath.Dir(path), changed); err != nil {
				t.Fatal(err)
			}
			if verified, exact := verifiedPendingCopy(t.Context(), dir, source); verified.Name != "" || exact {
				t.Fatalf("unverified retry was accepted: %q, exact %t", verified.Name, exact)
			}
		})
	}
}

func TestUnmanagedFailedMigrationRetryKeepsOneSnapshot(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	if daemonmeta.BuildIdentity() == "" {
		t.Skip("requires a stamped test binary for exact build identity")
	}
	ctx := t.Context()
	dir := t.TempDir()
	db := openMigratedDatabaseCopyAt(t, dir, 20261224224125409, pragmas)
	seedArtifactVersionsByPath(t, db)
	mustExec(t, db, `CREATE TABLE idx_session_artifact_versions_sha_block (sha256 TEXT);
DROP INDEX idx_session_artifact_versions_sha;
CREATE INDEX idx_session_artifact_versions_sha ON idx_session_artifact_versions_sha_block (sha256)`)
	columns, err := timestampColumns(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepareTimestampProgress(ctx, db, columns); err != nil {
		t.Fatal(err)
	}
	triggers, err := timestampProgressTriggerDefinitions(ctx, db)
	if err != nil || len(triggers) == 0 {
		t.Fatalf("fixture must have timestamp progress triggers: %d, %v", len(triggers), err)
	}
	originalLedger, err := migrationLedgerDigest(ctx, db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	runFailedMigration := func() {
		t.Helper()
		if store, err := Open(dir); err == nil {
			_ = store.Close()
			t.Fatal("the migration succeeded despite the index collision")
		} else if !strings.Contains(err.Error(), "index idx_session_artifact_versions_sha already exists") {
			t.Fatalf("the open failed outside the migration fixture: %v", err)
		}
	}
	runFailedMigration()
	copyDir := filepath.Dir(databaseCopyPath(dir))
	first, err := readUpdateCopyReceipt(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	if first.RetryBuild != daemonmeta.BuildIdentity() || first.RetryLedger != originalLedger {
		t.Fatalf("first snapshot was not bound to the original migration ledger: %+v", first)
	}
	currentLedger, err := snapshotLedger(ctx, filepath.Join(dir, "ao.db"))
	if err != nil || currentLedger == originalLedger {
		t.Fatalf("the first open must commit an earlier migration: ledger %q, %v", currentLedger, err)
	}
	for attempt := range 3 {
		runFailedMigration()
		if strings.HasSuffix(daemonmeta.BuildIdentity(), "-dirty") {
			current := requireRecordedCopies(t, copyDir, attempt+2)
			if oldest := (updateCopyReference{Name: first.Name, Copy: first.Copy}); current.OlderCopies[0] != oldest {
				t.Fatalf("dirty retry %d lost the original snapshot: %+v", attempt+1, current)
			}
			continue
		}
		copies, err := filepath.Glob(filepath.Join(copyDir, "ao-before-update*.db"))
		if err != nil || len(copies) != 1 || filepath.Base(copies[0]) != first.Name {
			t.Fatalf("retry %d did not retain exactly the original snapshot: %v, %v", attempt+1, copies, err)
		}
		current, err := readUpdateCopyReceipt(copyDir)
		if err != nil || !reflect.DeepEqual(current, first) {
			t.Fatalf("retry %d changed the original snapshot receipt: %+v, %v", attempt+1, current, err)
		}
		stamp, err := quietUpdateCopyFile(copies[0])
		if err != nil || stamp != first.Copy {
			t.Fatalf("retry %d changed the original snapshot file: %+v, %v", attempt+1, stamp, err)
		}
	}
}

func requireRecordedCopies(t *testing.T, copyDir string, want int) updateCopyReceipt {
	t.Helper()
	copies, err := filepath.Glob(filepath.Join(copyDir, "ao-before-update*.db"))
	if err != nil || len(copies) != want {
		t.Fatalf("copies = %v, %v; want %d", copies, err, want)
	}
	receipt, err := readUpdateCopyReceipt(copyDir)
	if err != nil {
		t.Fatal(err)
	}
	recorded := map[string]updateCopyFile{receipt.Name: receipt.Copy, receipt.Superseded.Name: receipt.Superseded.Copy}
	for _, older := range receipt.OlderCopies {
		recorded[older.Name] = older.Copy
	}
	for _, path := range copies {
		if stamp, err := statUpdateCopyFile(path); err != nil || stamp != recorded[filepath.Base(path)] {
			t.Fatalf("%s is not in the record %+v: %v", filepath.Base(path), receipt, err)
		}
	}
	return receipt
}

type olderCopiesFixture struct {
	dir, copyDir string
	db           *sql.DB
	handoff      string
	start        time.Time
}

func newOlderCopiesFixture(t *testing.T) *olderCopiesFixture {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db := openRawDatabase(t, filepath.Join(dir, "ao.db"))
	mustExec(t, db, `CREATE TABLE fixture(value TEXT)`)
	return &olderCopiesFixture{dir: dir, copyDir: filepath.Dir(databaseCopyPath(dir)), db: db, start: time.Now().UTC()}
}

func (f *olderCopiesFixture) update(t *testing.T, build string) string {
	t.Helper()
	mustExec(t, f.db, `INSERT INTO fixture VALUES ('changed')`)
	files, err := updateDatabaseFiles(f.dir)
	if err != nil {
		t.Fatal(err)
	}
	path, err := copyDatabase(t.Context(), f.db, databaseCopyPath(f.dir), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := trackPendingCopy(t.Context(), f.dir, path, updateCopyReceipt{
		SourceDB: files[""], RetryBuild: build, RetryLedger: "no-ledger", RetryWAL: committedCopyWAL(files["-wal"]),
	}); err != nil {
		t.Fatal(err)
	}
	return path
}

func (f *olderCopiesFixture) markReady(t *testing.T) {
	t.Helper()
	receipt, err := readUpdateCopyReceipt(f.copyDir)
	if err != nil {
		t.Fatal(err)
	}
	receipt.CaptureReady = true
	if err := writeUpdateCopyReceipt(f.copyDir, receipt); err != nil {
		t.Fatal(err)
	}
}

func (f *olderCopiesFixture) healthy(t *testing.T, build string, after time.Duration) (int64, error) {
	t.Helper()
	if err := f.db.Close(); err != nil {
		t.Fatal(err)
	}
	startup, err := BeginUpdateCopyStartup(f.dir, build, f.handoff)
	if err != nil {
		t.Fatal(err)
	}
	bytes, healthyErr := startup.Healthy(f.start.Add(after))
	if err := startup.Closed(f.start.Add(after), func(token string) error { f.handoff = token; return nil }); err != nil {
		t.Fatal(err)
	}
	return bytes, healthyErr
}

func TestOlderUpdateCopiesStayRecordedUntilTheWindowEnds(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	requireHealthy := func(t *testing.T, f *olderCopiesFixture, build string, after time.Duration) int64 {
		t.Helper()
		bytes, err := f.healthy(t, build, after)
		if err != nil {
			t.Fatal(err)
		}
		return bytes
	}
	requireExpired := func(t *testing.T, f *olderCopiesFixture, left ...string) {
		t.Helper()
		copies, err := filepath.Glob(filepath.Join(f.copyDir, "ao-before-update*.db"))
		slices.Sort(copies)
		slices.Sort(left)
		if err != nil || !slices.Equal(copies, left) {
			t.Fatalf("copies after the window = %v, %v; want %v", copies, err, left)
		}
		if _, err := readUpdateCopyReceipt(f.copyDir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("record after the window: %v", err)
		}
	}

	t.Run("dirty retries", func(t *testing.T) {
		f := newOlderCopiesFixture(t)
		for copies := 1; copies <= 4; copies++ {
			f.update(t, "one-dirty")
			requireRecordedCopies(t, f.copyDir, copies)
		}
		requireHealthy(t, f, "clean", 0)
		requireHealthy(t, f, "clean", updateCopyWindow-time.Second)
		receipt := requireRecordedCopies(t, f.copyDir, 4)
		want := receipt.Copy.Size
		for _, older := range receipt.OlderCopies {
			want += older.Copy.Size
		}
		if bytes := requireHealthy(t, f, "clean", updateCopyWindow); bytes != want {
			t.Fatalf("removed %d bytes, want %d", bytes, want)
		}
		requireExpired(t, f)
	})

	t.Run("second dirty update retries", func(t *testing.T) {
		f := newOlderCopiesFixture(t)
		f.update(t, "one-dirty")
		beforeSecond := f.update(t, "two-dirty")
		f.update(t, "two-dirty")
		receipt := requireRecordedCopies(t, f.copyDir, 3)
		if !slices.ContainsFunc(receipt.OlderCopies, func(r updateCopyReference) bool { return r.Name == filepath.Base(beforeSecond) }) {
			t.Fatalf("the copy from just before the second update is not listed: %+v", receipt)
		}
	})

	t.Run("clean update after an unfinished one", func(t *testing.T) {
		f := newOlderCopiesFixture(t)
		f.update(t, "one")
		f.update(t, "two")
		requireHealthy(t, f, "two", 0)
		requireRecordedCopies(t, f.copyDir, 2)
		requireHealthy(t, f, "two", updateCopyWindow)
		requireExpired(t, f)
	})

	t.Run("superseded copy of an update that never got ready", func(t *testing.T) {
		f := newOlderCopiesFixture(t)
		f.update(t, "one")
		f.markReady(t)
		f.update(t, "two-dirty")
		if receipt := requireRecordedCopies(t, f.copyDir, 2); receipt.Superseded.Name == "" || receipt.OlderCopies != nil {
			t.Fatalf("a ready copy belongs in superseded: %+v", receipt)
		}
		requireHealthy(t, f, "clean", 0)
		requireHealthy(t, f, "clean", updateCopyWindow)
		requireExpired(t, f)
	})

	for name, listedInUse := range map[string]bool{"superseded copy in use": false, "superseded and listed copies in use": true} {
		t.Run(name, func(t *testing.T) {
			f := newOlderCopiesFixture(t)
			listed := f.update(t, "unfinished")
			superseded := f.update(t, "one")
			f.markReady(t)
			f.update(t, "two")
			inUse := []string{superseded}
			if listedInUse {
				inUse = append(inUse, listed)
			}
			for _, path := range inUse {
				if err := os.WriteFile(path+"-wal", nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			requireHealthy(t, f, "two", 0)
			if receipt := requireRecordedCopies(t, f.copyDir, 3); !receipt.CaptureReady || receipt.Superseded.Name != filepath.Base(superseded) {
				t.Fatalf("fixture needs a ready record with a superseded copy: %+v", receipt)
			}
			if _, err := f.healthy(t, "two", updateCopyWindow); err == nil {
				t.Error("no error for a copy that could not be removed")
			}
			requireRecordedCopies(t, f.copyDir, 1+len(inUse))
			for _, path := range inUse {
				if err := os.Remove(path + "-wal"); err != nil {
					t.Fatal(err)
				}
			}
			requireHealthy(t, f, "two", updateCopyWindow+time.Minute)
			requireExpired(t, f)
		})
	}

	t.Run("replaced file", func(t *testing.T) {
		f := newOlderCopiesFixture(t)
		replaced := f.update(t, "one-dirty")
		f.update(t, "one-dirty")
		if err := os.WriteFile(replaced+".fixture", []byte("another file"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(replaced+".fixture", replaced); err != nil {
			t.Fatal(err)
		}
		requireHealthy(t, f, "clean", 0)
		requireHealthy(t, f, "clean", updateCopyWindow)
		requireExpired(t, f, replaced)
		if body, err := os.ReadFile(replaced); err != nil || string(body) != "another file" {
			t.Fatalf("replaced file = %q, %v", body, err)
		}
	})

	t.Run("list dropped by an older version", func(t *testing.T) {
		f := newOlderCopiesFixture(t)
		first, second := f.update(t, "one-dirty"), f.update(t, "one-dirty")
		f.update(t, "one-dirty")
		body, err := os.ReadFile(updateCopyReceiptPath(f.copyDir))
		if err != nil {
			t.Fatal(err)
		}
		var record map[string]json.RawMessage
		if err := json.Unmarshal(body, &record); err != nil {
			t.Fatal(err)
		}
		if record["older_copies"] == nil {
			t.Fatalf("record has no list: %s", body)
		}
		delete(record, "older_copies")
		if body, err = json.Marshal(record); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(updateCopyReceiptPath(f.copyDir), body, 0o600); err != nil {
			t.Fatal(err)
		}
		requireHealthy(t, f, "clean", 0)
		requireHealthy(t, f, "clean", updateCopyWindow)
		requireExpired(t, f, first, second)
	})

	t.Run("failed removal", func(t *testing.T) {
		f := newOlderCopiesFixture(t)
		inUse := f.update(t, "one-dirty")
		f.update(t, "one-dirty")
		f.update(t, "one-dirty")
		if err := os.WriteFile(inUse+"-wal", nil, 0o600); err != nil {
			t.Fatal(err)
		}
		requireHealthy(t, f, "clean", 0)
		if bytes, err := f.healthy(t, "clean", updateCopyWindow); err == nil || bytes == 0 {
			t.Fatalf("removed %d bytes, %v; want the free copy gone and an error for the other", bytes, err)
		}
		if receipt := requireRecordedCopies(t, f.copyDir, 2); len(receipt.OlderCopies) != 1 || receipt.OlderCopies[0].Name != filepath.Base(inUse) {
			t.Fatalf("record does not name exactly what is left: %+v", receipt)
		}
		if err := os.Remove(inUse + "-wal"); err != nil {
			t.Fatal(err)
		}
		requireHealthy(t, f, "clean", updateCopyWindow+time.Minute)
		requireExpired(t, f)
	})

	t.Run("full record", func(t *testing.T) {
		f := newOlderCopiesFixture(t)
		logs := captureLogs(t)
		const copies = 30
		for range copies {
			f.update(t, strings.Repeat("a", 40)+"-dirty")
		}
		requireHealthy(t, f, strings.Repeat("b", 40), 0)
		info, err := os.Stat(updateCopyReceiptPath(f.copyDir))
		if err != nil || info.Size() > updateCopyReceiptLimit {
			t.Fatalf("record size = %v, %v", info, err)
		}
		receipt, err := readUpdateCopyReceipt(f.copyDir)
		if err != nil || receipt.Handoff == "" {
			t.Fatalf("full record = %+v, %v", receipt, err)
		}
		found, err := filepath.Glob(filepath.Join(f.copyDir, "ao-before-update*.db"))
		if err != nil || len(found) != copies {
			t.Fatalf("copies on disk = %d, %v; want %d", len(found), err, copies)
		}
		untracked := 0
		for _, path := range found {
			listed := slices.ContainsFunc(receipt.OlderCopies, func(r updateCopyReference) bool { return r.Name == filepath.Base(path) })
			if !listed && filepath.Base(path) != receipt.Name {
				untracked++
				if !strings.Contains(logs.String(), path) {
					t.Fatalf("%s is neither listed nor logged", path)
				}
			}
		}
		if untracked == 0 || len(receipt.OlderCopies) < 8 {
			t.Fatalf("listed %d, untracked %d", len(receipt.OlderCopies), untracked)
		}
	})

	t.Run("host update", func(t *testing.T) {
		if !hostUpdateRestoreSupported {
			t.Skip("durable file identity unavailable on this platform")
		}
		f := newOlderCopiesFixture(t)
		f.update(t, "one-dirty")
		f.update(t, "one-dirty")
		if err := f.db.Close(); err != nil {
			t.Fatal(err)
		}
		release := filepath.Join(f.dir, "releases", "20261231000000-1")
		if err := os.MkdirAll(release, 0o700); err != nil {
			t.Fatal(err)
		}
		update := &HostUpdateStartup{release: release, record: hostUpdateRecord{DataDir: f.dir}, state: hostUpdateState{PID: os.Getpid()}}
		for range 2 {
			if err := update.snapshotBeforeOpeningWriter(t.Context(), f.dir, false); err != nil {
				t.Fatal(err)
			}
			if receipt := requireRecordedCopies(t, f.copyDir, 3); receipt.Attempt != release || len(receipt.OlderCopies) != 2 {
				t.Fatalf("host update record = %+v", receipt)
			}
		}
		if state, err := os.ReadFile(update.statePath()); err != nil || strings.Contains(string(state), "older_copies") {
			t.Fatalf("the host update state carries the list: %s, %v", state, err)
		}
	})
}

func TestUnmanagedUpdatePrunesOnlyHealthyTrackedSnapshot(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	for _, scenario := range []string{"healthy", "intermediate healthy", "intermediate only", "pending", "legacy", "replaced"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			db := openRawDatabase(t, filepath.Join(dir, "ao.db"))
			mustExec(t, db, `CREATE TABLE fixture(value TEXT); INSERT INTO fixture VALUES ('original')`)
			capture := func(build string) string {
				t.Helper()
				files, err := updateDatabaseFiles(dir)
				if err != nil {
					t.Fatal(err)
				}
				source := updateCopyReceipt{SourceDB: files[""], RetryBuild: build, RetryLedger: "no-ledger", RetryWAL: committedCopyWAL(files["-wal"])}
				path, err := copyDatabase(t.Context(), db, databaseCopyPath(dir), false)
				if err != nil {
					t.Fatal(err)
				}
				if err := trackPendingCopy(t.Context(), dir, path, source); err != nil {
					t.Fatal(err)
				}
				return path
			}
			oldBuild := "old build"
			if scenario == "legacy" {
				oldBuild = ""
			}
			older := capture(oldBuild)
			now := time.Now()
			healthy := func(build string) {
				t.Helper()
				receipt, err := BeginUpdateCopyStartup(dir, build, "")
				if err != nil {
					t.Fatal(err)
				}
				if _, err := receipt.Healthy(now); err != nil {
					t.Fatal(err)
				}
			}
			if scenario != "pending" && scenario != "intermediate only" {
				healthy("old build")
			}
			if scenario == "intermediate healthy" || scenario == "intermediate only" {
				healthy("intermediate build")
			}
			newer := capture("new build")
			if _, err := os.Stat(older); err != nil {
				t.Fatalf("previous copy unavailable before readiness: %v", err)
			}
			if scenario == "replaced" {
				if err := os.WriteFile(older, []byte("changed"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			for range 2 {
				healthy("new build")
			}
			_, err := os.Stat(older)
			prunesOlder := scenario == "healthy" || scenario == "intermediate healthy"
			if prunesOlder && !os.IsNotExist(err) || !prunesOlder && err != nil {
				t.Fatalf("unexpected previous copy status after readiness: %v", err)
			}
			if _, err := os.Stat(newer); err != nil {
				t.Fatalf("new snapshot unavailable: %v", err)
			}
		})
	}
}

func TestOpenCopiesExistingDatabasesWithPendingMigrations(t *testing.T) {
	for name, version := range map[string]int64{"new database": 0, "current database": embeddedHead(t), "before artifacts": 180, "no versions yet": artifactVersionsByIDMigration(t) - 1} {
		t.Run(name, func(t *testing.T) {
			dataDir := t.TempDir()
			if version != 0 {
				if err := openMigratedDatabaseCopyAt(t, dataDir, version, pragmas).Close(); err != nil {
					t.Fatal(err)
				}
			}
			store, err := Open(dataDir)
			if err != nil {
				t.Fatal(err)
			}
			if err := store.Close(); err != nil {
				t.Fatal(err)
			}
			_, err = os.Stat(databaseCopyPath(dataDir))
			if version == 0 || version == embeddedHead(t) {
				if !os.IsNotExist(err) {
					t.Fatalf("unexpected database copy: %v", err)
				}
			} else if err != nil {
				t.Fatalf("missing database copy: %v", err)
			}
		})
	}
}

// Versions older than artifact rows get their artifacts from an earlier
// migration of the same update.
func TestOpenMovesVersionsOlderThanArtifactRows(t *testing.T) {
	dataDir := t.TempDir()
	db := openMigratedDatabaseCopyAt(t, dataDir, 200, pragmas)
	mustExec(t, db, `INSERT INTO projects (id, path, registered_at) VALUES ('web', '/tmp/web', CURRENT_TIMESTAMP)`)
	mustExec(t, db, `INSERT INTO sessions (id, project_id, kind, num, created_at, updated_at, activity_last_at)
		VALUES ('web-1', 'web', 'worker', 1, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`)
	mustExec(t, db, `INSERT INTO session_artifact_versions (session_id, path, version, sha256, size, content_type, mtime, created_at)
		VALUES ('web-1', 'a.html', 3, 'sha-a', 1, 'text/html', 1, '2026-10-01 10:00:00+00:00')`)
	versions := queryLines(t, db, versionsByPath)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(dataDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	after := openRawDatabase(t, filepath.Join(dataDir, "ao.db"))
	if got := queryLines(t, after, versionsByArtifact); !slices.Equal(got, versions) {
		t.Fatalf("versions = %v, want %v", got, versions)
	}
	requireSoundDatabase(t, after)
	if _, err := os.Stat(databaseCopyPath(dataDir)); err != nil {
		t.Fatal(err)
	}
}
