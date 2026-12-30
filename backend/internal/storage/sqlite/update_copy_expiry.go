package sqlite

import (
	"crypto/rand"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const updateCopyWindow = 7 * 24 * time.Hour

var errUpdateCopyIdentity = errors.New("update database copy file identity unavailable")

type updateCopyFile struct {
	Device   string `json:"device"`
	Inode    uint64 `json:"inode"`
	Size     int64  `json:"size"`
	Modified int64  `json:"modified"`
	Changed  int64  `json:"changed"`
}

func (f updateCopyFile) sameFile(other updateCopyFile) bool {
	return f.Inode != 0 && f.Inode == other.Inode && f.Device == other.Device
}

type updateCopyReceipt struct {
	Name         string         `json:"name"`
	Copy         updateCopyFile `json:"copy"`
	SourceDB     updateCopyFile `json:"source_db"`
	Build        string         `json:"build"`
	FirstHealthy time.Time      `json:"first_healthy"`
	StoppedAt    time.Time      `json:"stopped_at"`
	StoppedDB    updateCopyFile `json:"stopped_db"`
	Handoff      string         `json:"handoff"`
}

// UpdateCopyStartup tracks rollback-copy continuity while the daemon owns the data directory.
type UpdateCopyStartup struct {
	dir      string
	dbPath   string
	build    string
	before   updateCopyFile
	previous updateCopyReceipt
	healthy  updateCopyReceipt
}

// BeginUpdateCopyStartup consumes the previous shutdown receipt before SQLite opens.
func BeginUpdateCopyStartup(dataDir, build, handoff string) (*UpdateCopyStartup, error) {
	startup := &UpdateCopyStartup{
		dir: filepath.Dir(databaseCopyPath(dataDir)), dbPath: filepath.Join(dataDir, "ao.db"), build: build,
	}
	if !updateCopyIdentitySupported {
		return startup, nil
	}
	previous, err := readUpdateCopyReceipt(startup.dir)
	if errors.Is(err, os.ErrNotExist) {
		return startup, nil
	}
	if err != nil {
		return nil, err
	}
	if handoff != "" && handoff == previous.Handoff {
		startup.before, _ = quietUpdateCopyFile(startup.dbPath)
		startup.previous = previous
	}
	previous.StoppedAt = time.Time{}
	previous.StoppedDB = updateCopyFile{}
	previous.Handoff = ""
	return startup, writeUpdateCopyReceipt(startup.dir, previous)
}

// HasTrackedCopy reports whether a known build needs to verify health for tracking.
func (s *UpdateCopyStartup) HasTrackedCopy() bool {
	if s == nil || s.build == "" || !updateCopyIdentitySupported {
		return false
	}
	_, err := os.Lstat(updateCopyReceiptPath(s.dir))
	return err == nil
}

// Healthy records readiness and returns the byte count if the copy expired.
func (s *UpdateCopyStartup) Healthy(now time.Time) (int64, error) {
	if s == nil || s.build == "" || !updateCopyIdentitySupported {
		return 0, nil
	}
	receipt, err := readUpdateCopyReceipt(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	db, err := statUpdateCopyFile(s.dbPath)
	if err != nil || !receipt.SourceDB.sameFile(db) {
		return 0, err
	}
	copyPath := filepath.Join(s.dir, receipt.Name)
	copyFile, err := quietUpdateCopyFile(copyPath)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errUpdateCopyIdentity) {
		return 0, nil
	}
	if err != nil || copyFile != receipt.Copy {
		return 0, err
	}
	previous := s.previous
	first := now
	if previous.Copy == receipt.Copy && previous.Build == s.build && previous.StoppedDB == s.before &&
		s.before.sameFile(db) && !previous.FirstHealthy.IsZero() && !previous.StoppedAt.Before(previous.FirstHealthy) && !now.Before(previous.StoppedAt) {
		first = previous.FirstHealthy
	}
	if now.Sub(first) >= updateCopyWindow {
		if err := os.Remove(copyPath); err != nil {
			return 0, err
		}
		return copyFile.Size, removeUpdateCopyReceipt(s.dir)
	}
	receipt.FirstHealthy = first
	receipt.Build = s.build
	if err := writeUpdateCopyReceipt(s.dir, receipt); err != nil {
		return 0, err
	}
	s.healthy = receipt
	return 0, nil
}

// Closed records continuity evidence after the daemon closes its SQLite pools cleanly.
func (s *UpdateCopyStartup) Closed(now time.Time, recordHandoff func(string) error) error {
	if s == nil || s.healthy.FirstHealthy.IsZero() || now.Before(s.healthy.FirstHealthy) {
		return nil
	}
	db, err := quietUpdateCopyFile(s.dbPath)
	if err != nil || !s.healthy.SourceDB.sameFile(db) {
		return err
	}
	receipt, err := readUpdateCopyReceipt(s.dir)
	if err != nil || receipt != s.healthy {
		return err
	}
	receipt.StoppedAt = now
	receipt.StoppedDB = db
	receipt.Handoff = rand.Text()
	if err := recordHandoff(receipt.Handoff); err != nil {
		return err
	}
	return writeUpdateCopyReceipt(s.dir, receipt)
}

func quietUpdateCopyFile(path string) (updateCopyFile, error) {
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			return updateCopyFile{}, errUpdateCopyIdentity
		}
	}
	return statUpdateCopyFile(path)
}

func recordUpdateCopy(dataDir, path string) error {
	if !updateCopyIdentitySupported {
		return nil
	}
	dir := filepath.Dir(databaseCopyPath(dataDir))
	if err := checkBackupDirectory(dir); err != nil {
		return err
	}
	copyFile, err := quietUpdateCopyFile(path)
	if err != nil {
		return err
	}
	db, err := statUpdateCopyFile(filepath.Join(dataDir, "ao.db"))
	if err != nil {
		return err
	}
	return writeUpdateCopyReceipt(dir, updateCopyReceipt{Name: filepath.Base(path), Copy: copyFile, SourceDB: db})
}

func updateCopyReceiptPath(dir string) string {
	return filepath.Join(dir, ".ao-before-update.json")
}

func readUpdateCopyReceipt(dir string) (updateCopyReceipt, error) {
	var receipt updateCopyReceipt
	if err := checkBackupDirectory(dir); err != nil {
		return receipt, err
	}
	path := updateCopyReceiptPath(dir)
	if _, err := statUpdateCopyFile(path); err != nil {
		return receipt, err
	}
	file, err := os.Open(path)
	if err != nil {
		return receipt, err
	}
	defer func() { _ = file.Close() }()
	body, err := io.ReadAll(io.LimitReader(file, 4096))
	if err != nil {
		return receipt, err
	}
	if err := json.Unmarshal(body, &receipt); err != nil {
		return receipt, err
	}
	if filepath.Base(receipt.Name) != receipt.Name || !strings.HasSuffix(receipt.Name, ".db") ||
		(receipt.Name != "ao-before-update.db" && !strings.HasPrefix(receipt.Name, "ao-before-update-")) {
		return receipt, errors.New("invalid update database copy name")
	}
	return receipt, nil
}

func writeUpdateCopyReceipt(dir string, receipt updateCopyReceipt) error {
	if err := checkBackupDirectory(dir); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".ao-before-update-*.json")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()
	writeErr := json.NewEncoder(file).Encode(receipt)
	if writeErr == nil {
		writeErr = file.Sync()
	}
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), updateCopyReceiptPath(dir)); err != nil {
		return err
	}
	return syncUpdateCopyDirectory(dir)
}

func removeUpdateCopyReceipt(dir string) error {
	if err := os.Remove(updateCopyReceiptPath(dir)); err != nil {
		return err
	}
	return syncUpdateCopyDirectory(dir)
}

func syncUpdateCopyDirectory(path string) error {
	if !updateCopyIdentitySupported {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
