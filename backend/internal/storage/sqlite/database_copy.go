package sqlite

import (
	"context"
	"database/sql"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"time"

	moderncsqlite "modernc.org/sqlite"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

func databaseCopyPath(dataDir string) string {
	return filepath.Join(dataDir, "backups", "ao-before-update.db")
}

// copyBeforeArtifactVersionsMove saves a copy of ao.db while its artifact
// versions are still keyed by path, before any migration or repair runs, so the
// copy is one the build that wrote it can open. Without the copy the database
// is not updated.
func copyBeforeArtifactVersionsMove(ctx context.Context, db *sql.DB, dataDir string) error {
	var byPath bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM pragma_table_info('session_artifact_versions') WHERE name = 'session_id')`).Scan(&byPath); err != nil {
		return errors.Errorf("inspect artifact versions: %w", err)
	}
	if !byPath {
		return nil
	}
	var hasVersions bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM session_artifact_versions)`).Scan(&hasVersions); err != nil {
		return errors.Errorf("inspect artifact versions: %w", err)
	}
	if !hasVersions {
		return nil
	}
	var bytes int64
	if err := db.QueryRowContext(ctx, `SELECT page_count * page_size FROM pragma_page_count(), pragma_page_size()`).Scan(&bytes); err != nil {
		return errors.Errorf("read database size: %w", err)
	}
	started := time.Now()
	target, err := copyDatabase(ctx, db, databaseCopyPath(dataDir))
	if err != nil {
		return errors.Errorf("could not save a copy of the database before updating it, so nothing was changed; "+
			"the copy goes to %s and needs about %d MB free: %w", target, bytes>>20+1, err)
	}
	if err := recordUpdateCopy(dataDir, target); err != nil {
		slog.Warn("update database copy will be retained without expiry tracking", "err", err)
	}
	slog.Info("saved a copy of the database before updating it", "path", target, "bytes", bytes, "duration", time.Since(started))
	return nil
}

func copyDatabase(ctx context.Context, db *sql.DB, target string) (string, error) {
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return target, err
	}
	if err := checkBackupDirectory(filepath.Dir(target)); err != nil {
		return target, err
	}
	file, err := os.CreateTemp(filepath.Dir(target), "ao-before-update-*.db.partial")
	if err != nil {
		return target, err
	}
	partial := file.Name()
	defer func() {
		for _, suffix := range []string{"", "-journal", "-wal", "-shm"} {
			_ = os.Remove(partial + suffix)
		}
	}()
	if err := file.Close(); err != nil {
		return target, err
	}
	conn, err := db.Conn(ctx)
	if err != nil {
		return target, err
	}
	defer func() { _ = conn.Close() }()
	if err := conn.Raw(func(raw any) error {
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
		if _, err := backup.Step(-1); err != nil {
			_ = backup.Finish()
			return err
		}
		return backup.Finish()
	}); err != nil {
		return target, err
	}
	file, err = os.OpenFile(partial, os.O_RDWR, 0)
	if err != nil {
		return target, err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return target, err
	}
	if err := os.Link(partial, target); errors.Is(err, os.ErrExist) {
		target = partial[:len(partial)-len(".partial")]
		if err := os.Link(partial, target); err != nil {
			return target, err
		}
	} else if err != nil {
		return target, err
	}
	if err := os.Remove(partial); err != nil {
		return target, err
	}
	return target, syncUpdateCopyDirectory(filepath.Dir(target))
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
