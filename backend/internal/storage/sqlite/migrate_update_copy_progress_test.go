//go:build !race

package sqlite

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/daemonmeta"
)

func openReporting(t *testing.T, dataDir string) []UpdateCopyProgress {
	t.Helper()
	var reports []UpdateCopyProgress
	store, err := (*HostUpdateStartup)(nil).OpenStoreReporting(dataDir, false, nil,
		func(p UpdateCopyProgress) { reports = append(reports, p) })
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	return reports
}

func TestOpenReportsTheUpdateCopyBeforeMigrating(t *testing.T) {
	dataDir := t.TempDir()
	version := artifactVersionsByIDMigration(t)
	db := openMigratedDatabaseCopyAt(t, dataDir, version-1, pragmas)
	seedArtifactVersionsByPath(t, db)
	ledger, err := migrationLedgerDigest(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	wantMethod := cloneMethod()
	logs := captureLogs(t)
	reports := openReporting(t, dataDir)
	if len(reports) < 2 || reports[0] != (UpdateCopyProgress{}) {
		t.Fatalf("reports = %+v, want an empty one first", reports)
	}
	if last := reports[len(reports)-1]; !last.Finished || last.Method != wantMethod {
		t.Fatalf("last report = %+v, want a finished %q", last, wantMethod)
	}
	before, after, ok := strings.Cut(logs.String(), "saving a copy of the database before updating it")
	if !ok || strings.Contains(before, "saved a copy") || !strings.Contains(after, "saved a copy") || !strings.Contains(after, "method="+wantMethod) {
		t.Fatalf("copy log lines are missing or out of order:\n%s", logs)
	}
	copies, err := filepath.Glob(filepath.Join(dataDir, "backups", "ao-before-update*.db"))
	if err != nil || len(copies) != 1 {
		t.Fatalf("copies = %v, %v; want one", copies, err)
	}
	if got, err := snapshotLedger(t.Context(), copies[0]); err != nil || got != ledger {
		t.Fatalf("copy ledger = %q, %v; want the one before the migration, %q", got, err, ledger)
	}
	var applied bool
	if err := openRawDatabase(t, filepath.Join(dataDir, "ao.db")).QueryRowContext(t.Context(),
		`SELECT EXISTS (SELECT 1 FROM goose_db_version WHERE version_id = ? AND is_applied = 1)`, version).Scan(&applied); err != nil || !applied {
		t.Fatalf("migration %d applied = %t, %v", version, applied, err)
	}
}

func TestOpenWithoutPendingMigrationReportsNothing(t *testing.T) {
	dataDir := t.TempDir()
	openReporting(t, dataDir)
	if reports := openReporting(t, dataDir); len(reports) != 0 {
		t.Fatalf("reports = %+v, want none", reports)
	}
}

func TestUpdateCopyKeepsRetryTrackingWhenTheWALHadRows(t *testing.T) {
	if !updateCopyIdentitySupported {
		t.Skip("requires host update file identity")
	}
	if daemonmeta.BuildIdentity() == "" {
		t.Skip("requires a stamped test binary for exact build identity")
	}
	dataDir := t.TempDir()
	db := openMigratedDatabaseCopyAt(t, dataDir, artifactVersionsByIDMigration(t)-1, pragmas+"&_pragma=wal_autocheckpoint(0)")
	seedArtifactVersionsByPath(t, db)
	requireRowsInWAL(t, dataDir)
	ledger, err := migrationLedgerDigest(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	if err := migrateWithUpdateCopyContext(context.Background(), db, dataDir, nil, nil); err != nil {
		t.Fatal(err)
	}
	receipt, err := readUpdateCopyReceipt(filepath.Dir(databaseCopyPath(dataDir)))
	if err != nil {
		t.Fatal(err)
	}
	if receipt.RetryBuild != daemonmeta.BuildIdentity() || receipt.RetryLedger != ledger {
		t.Fatalf("the copy is not tracked for a retry: %+v", receipt)
	}
}
