//go:build !race && (darwin || linux)

package sqlite

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestUpdateDatabaseRefusesMigrationWhenCopyCannotFit(t *testing.T) {
	const fixtureEnv = "AO_TEST_UPDATE_COPY_CAPACITY_FIXTURE"
	const ownership = ".ao-test-update-copy-capacity-owner"
	if nonce := os.Getenv(fixtureEnv); nonce != "" {
		fixture, err := os.Getwd()
		if err != nil {
			t.Fatal(err)
		}
		if marker, err := os.ReadFile(ownership); err != nil || string(marker) != nonce {
			t.Fatal("capacity test does not own the fixture directory")
		}
		signal.Ignore(unix.SIGXFSZ)
		const fileLimit = 128 << 10
		if err := unix.Setrlimit(unix.RLIMIT_FSIZE, &unix.Rlimit{Cur: fileLimit, Max: fileLimit}); err != nil {
			t.Fatal(err)
		}
		if store, err := Open(fixture); err == nil {
			_ = store.Close()
			t.Fatal("upgrade succeeded with insufficient backup file capacity")
		} else if !strings.Contains(err.Error(), "nothing was changed") || !strings.Contains(err.Error(), "MB free") {
			t.Fatalf("upgrade failed outside the backup gate: %v", err)
		}
		return
	}
	dataDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dataDir, ownership), []byte(dataDir), 0o600); err != nil {
		t.Fatal(err)
	}
	db := openMigratedDatabaseCopyAt(t, dataDir, artifactVersionsByIDMigration(t)-1, pragmas)
	seedArtifactVersionsByPath(t, db)
	versions := queryLines(t, db, versionsByPath)
	const ledger = `SELECT version_id, is_applied FROM goose_db_version ORDER BY id`
	migrations := queryLines(t, db, ledger)
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestUpdateDatabaseRefusesMigrationWhenCopyCannotFit$")
	cmd.Dir = dataDir
	cmd.Env = append(os.Environ(), fixtureEnv+"="+dataDir)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("capacity-limited fixture: %v\n%s", err, output)
	}
	if _, err := os.Stat(databaseCopyPath(dataDir)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a failed copy was published: %v", err)
	}
	db = openRawDatabase(t, filepath.Join(dataDir, "ao.db"))
	if !slices.Equal(queryLines(t, db, versionsByPath), versions) || !slices.Equal(queryLines(t, db, ledger), migrations) {
		t.Fatal("the database changed despite the failed backup")
	}
}
