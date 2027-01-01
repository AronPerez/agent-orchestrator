package sqlite

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/aoagents/agent-orchestrator/backend/internal/errors"
)

const (
	updateCopyWindow = 7 * 24 * time.Hour

	updateCopyReceiptLimit = 4096
	// Kept free by listOlderCopies for the fields Healthy and Closed fill in later.
	updateCopyReceiptReserve = 512
)

var (
	errUpdateCopyIdentity = errors.New("update database copy file identity unavailable")
	errUpdateCopyMismatch = errors.New("the file is not the one recorded for this update")
)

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
	Name         string              `json:"name"`
	Attempt      string              `json:"attempt,omitempty"`
	Copy         updateCopyFile      `json:"copy"`
	SourceDB     updateCopyFile      `json:"source_db"`
	RetryBuild   string              `json:"retry_build,omitempty"`
	RetryLedger  string              `json:"retry_ledger,omitempty"`
	RetryWAL     updateCopyFile      `json:"retry_wal,omitzero"`
	CaptureReady bool                `json:"capture_ready,omitempty"`
	Superseded   updateCopyReference `json:"superseded,omitzero"`
	// OlderCopies names copies that only an expired window may remove. No list means unknown, not none.
	OlderCopies  []updateCopyReference `json:"older_copies,omitempty"`
	Build        string                `json:"build"`
	FirstHealthy time.Time             `json:"first_healthy"`
	StoppedAt    time.Time             `json:"stopped_at"`
	StoppedDB    updateCopyFile        `json:"stopped_db"`
	Handoff      string                `json:"handoff"`
}

type updateCopyReference struct {
	Name string         `json:"name"`
	Copy updateCopyFile `json:"copy"`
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
		return nil, keptUpdateCopyError(startup.dir, err)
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
		return 0, keptUpdateCopyError(s.dir, err)
	}
	if receipt.Attempt != "" && !resolvedUpdateCopy(filepath.Dir(s.dbPath), receipt) {
		return 0, nil
	}
	copyPath := filepath.Join(s.dir, receipt.Name)
	db, err := statUpdateCopyFile(s.dbPath)
	if err != nil {
		return 0, keptUpdateCopyError(copyPath, err)
	}
	if !receipt.SourceDB.sameFile(db) {
		reportKeptUpdateCopy(copyPath, errors.New("the database is not the one it was copied from"))
		return 0, nil
	}
	copyFile, err := quietUpdateCopyFile(copyPath)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errUpdateCopyIdentity) {
		reportKeptUpdateCopy(copyPath, err)
		return 0, nil
	}
	if err != nil {
		return 0, keptUpdateCopyError(copyPath, err)
	}
	if copyFile != receipt.Copy {
		reportKeptUpdateCopy(copyPath, errUpdateCopyMismatch)
		return 0, nil
	}
	previous := s.previous
	first := now
	if previous.Copy == receipt.Copy && previous.Build == s.build && previous.StoppedDB == s.before &&
		s.before.sameFile(db) && !previous.FirstHealthy.IsZero() && !previous.StoppedAt.Before(previous.FirstHealthy) && !now.Before(previous.StoppedAt) {
		first = previous.FirstHealthy
	}
	receipt.FirstHealthy = first
	receipt.Build = s.build
	if receipt.Attempt == "" && receipt.RetryBuild == s.build {
		receipt.CaptureReady = true
	}
	if err := writeUpdateCopyReceipt(s.dir, receipt); err != nil {
		return 0, err
	}
	if receipt.Attempt == "" && receipt.CaptureReady && receipt.Superseded.Name != "" {
		if err := removeSupersededUpdateCopy(s.dir, receipt, receipt.Superseded); err != nil {
			return 0, err
		}
	}
	if now.Sub(first) >= updateCopyWindow {
		freed, left, err := removeOlderUpdateCopies(s.dir, receipt)
		if err != nil {
			receipt.Superseded, receipt.OlderCopies = updateCopyReference{}, left
			s.healthy = receipt
			return freed, errors.Join(err, writeUpdateCopyReceipt(s.dir, receipt))
		}
		if err := removeUpdateCopyFile(copyPath, copyFile); err != nil {
			return freed, keptUpdateCopyError(copyPath, err)
		}
		return freed + copyFile.Size, removeUpdateCopyReceipt(s.dir)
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
	if err != nil || !reflect.DeepEqual(receipt, s.healthy) {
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

func newUpdateCopyReceipt(dataDir, path string) (updateCopyReceipt, error) {
	dir := filepath.Dir(databaseCopyPath(dataDir))
	if err := checkBackupDirectory(dir); err != nil {
		return updateCopyReceipt{}, err
	}
	copyFile, err := quietUpdateCopyFile(path)
	if err != nil {
		return updateCopyReceipt{}, err
	}
	db, err := statUpdateCopyFile(filepath.Join(dataDir, "ao.db"))
	if err != nil {
		return updateCopyReceipt{}, err
	}
	return updateCopyReceipt{Name: filepath.Base(path), Copy: copyFile, SourceDB: db}, nil
}

func (r updateCopyReceipt) identifies(other updateCopyReceipt) bool {
	return r.Name == other.Name && r.Attempt == other.Attempt && r.Copy == other.Copy && r.SourceDB == other.SourceDB
}

// listOlderCopies makes the new record r name every copy that the record it replaces named.
func (r *updateCopyReceipt) listOlderCopies(dir string, older updateCopyReceipt) {
	for _, ref := range append(slices.Clone(older.OlderCopies), older.Superseded, updateCopyReference{Name: older.Name, Copy: older.Copy}) {
		if ref.Name == "" || ref.Name == r.Name || ref.Name == r.Superseded.Name {
			continue
		}
		path := filepath.Join(dir, ref.Name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if !older.SourceDB.sameFile(r.SourceDB) {
			slog.Warn("an older update database copy stays without expiry tracking", "path", path, "reason", "the database was replaced since")
			continue
		}
		listed := *r
		listed.OlderCopies = append(slices.Clone(r.OlderCopies), ref)
		if body, err := json.Marshal(listed); err != nil || len(body) > updateCopyReceiptLimit-updateCopyReceiptReserve {
			slog.Warn("an older update database copy stays without expiry tracking", "path", path, "reason", "the record is full", "err", err)
			continue
		}
		r.OlderCopies = listed.OlderCopies
	}
}

func (s *HostUpdateStartup) checkSnapshotSpace(bytes int64) error {
	dir := filepath.Dir(databaseCopyPath(s.record.DataDir))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := checkBackupDirectory(dir); err != nil {
		return err
	}
	free, err := updateCopyFreeSpace(dir)
	if err != nil {
		return err
	}
	// Available space already excludes the previous copy, which stays in place during capture.
	if bytes <= free {
		return nil
	}
	var retained int64
	if older, err := readUpdateCopyReceipt(dir); err == nil {
		if file, err := quietUpdateCopyFile(filepath.Join(dir, older.Name)); err == nil && file == older.Copy {
			retained = file.Size
		}
	}
	return errors.Errorf("not enough free space for the %d-byte update snapshot: %d bytes free while keeping the %d-byte previous tracked snapshot", bytes, free, retained)
}

func (s *HostUpdateStartup) trackSnapshot() error {
	dir := filepath.Dir(s.snapshotPath())
	current, err := readUpdateCopyReceipt(dir)
	if err == nil && current.identifies(s.state.Snapshot) {
		return nil
	}
	if err == nil && (s.state.Superseded == nil || !current.identifies(*s.state.Superseded)) {
		return errors.New("another update snapshot receipt was published")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Errorf("read the previous update snapshot receipt: %w", err)
	}
	receipt := s.state.Snapshot
	if err == nil {
		receipt.listOlderCopies(dir, current)
	}
	if err := writeUpdateCopyReceipt(dir, receipt); err != nil {
		return errors.Errorf("save host update snapshot receipt: %w", err)
	}
	return nil
}

func resolvedUpdateCopy(dataDir string, receipt updateCopyReceipt) bool {
	release := receipt.Attempt
	if release == "" {
		return false
	}
	if path, err := hostRelease(releaseExecutable(release)); err != nil || path != release {
		return false
	}
	data, err := filepath.EvalSymlinks(dataDir)
	if err != nil {
		return false
	}
	var record hostUpdateRecord
	if err := readHostUpdateFile(filepath.Join(release, hostUpdateRecordName), &record); err != nil || record.DataDir != data {
		return false
	}
	binary, err := statUpdateCopyFile(releaseExecutable(release))
	if err != nil || binary != record.Candidate {
		return false
	}
	var state hostUpdateState
	if err := readHostUpdateFile(filepath.Join(release, hostUpdateStateName), &state); err != nil {
		return false
	}
	return state.Ready && !state.Restored && state.Converted == "" && receipt.identifies(state.Snapshot)
}

func (s *HostUpdateStartup) pruneSupersededCopy() error {
	older := s.state.Superseded
	if !s.state.Ready || older == nil || older.Attempt == "" || older.Attempt != s.record.PreviousPath ||
		older.Attempt == s.release || older.Name == s.state.Snapshot.Name || older.Copy.sameFile(s.state.Snapshot.Copy) {
		return nil
	}
	dir := filepath.Dir(s.snapshotPath())
	current, err := readUpdateCopyReceipt(dir)
	if err != nil || !current.identifies(s.state.Snapshot) {
		return err
	}
	if err := s.verifySnapshot(context.Background()); err != nil {
		return err
	}
	previousBinary, err := statUpdateCopyFile(releaseExecutable(older.Attempt))
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errUpdateCopyIdentity) {
		return nil
	}
	if err != nil {
		return err
	}
	if previousBinary != s.record.Previous || !resolvedUpdateCopy(s.record.DataDir, *older) {
		return nil
	}
	return removeSupersededUpdateCopy(dir, current, updateCopyReference{Name: older.Name, Copy: older.Copy})
}

func removeSupersededUpdateCopy(dir string, current updateCopyReceipt, older updateCopyReference) error {
	if !validUpdateCopyName(older.Name) || older.Name == current.Name || older.Copy.sameFile(current.Copy) {
		return nil
	}
	path := filepath.Join(dir, older.Name)
	stamp, err := quietUpdateCopyFile(path)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errUpdateCopyIdentity) {
		reportKeptUpdateCopy(path, err)
		return nil
	}
	if err != nil {
		return keptUpdateCopyError(path, err)
	}
	if stamp != older.Copy {
		reportKeptUpdateCopy(path, errUpdateCopyMismatch)
		return nil
	}
	if err := removeUpdateCopyFile(path, stamp); err != nil && !errors.Is(err, os.ErrNotExist) {
		return keptUpdateCopyError(path, err)
	}
	return syncUpdateCopyDirectory(dir)
}

// removeOlderUpdateCopies returns the bytes freed and the copies an error left in place.
func removeOlderUpdateCopies(dir string, receipt updateCopyReceipt) (freed int64, left []updateCopyReference, failed error) {
	older := slices.Clone(receipt.OlderCopies)
	if !receipt.CaptureReady && receipt.Superseded.Name != "" {
		older = append(older, receipt.Superseded)
	}
	for _, ref := range older {
		path := filepath.Join(dir, ref.Name)
		stamp, err := statUpdateCopyFile(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil && stamp != ref.Copy {
			slog.Warn("kept a file that is not the update database copy recorded under its name", "path", path)
			continue
		}
		if err == nil {
			err = removeSupersededUpdateCopy(dir, receipt, ref)
		}
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			freed += ref.Copy.Size
			continue
		}
		left = append(left, ref)
		failed = errors.Join(failed, errors.Errorf("older update database copy %s was not removed: %w", path, cmp.Or(err, errUpdateCopyIdentity)))
	}
	return freed, left, failed
}

// keptUpdateCopyError names the kept copy on Windows. macOS and Linux keep the messages they had.
func keptUpdateCopyError(path string, reason error) error {
	if runtime.GOOS != "windows" {
		return reason
	}
	return errors.Errorf("kept %s: %w", path, reason)
}

// reportKeptUpdateCopy logs a refusal that macOS and Linux make silently.
func reportKeptUpdateCopy(path string, reason error) {
	if runtime.GOOS != "windows" || errors.Is(reason, os.ErrNotExist) {
		return
	}
	slog.Warn("kept an update database copy that could not be verified", "path", path, "reason", reason)
}

func validUpdateCopyName(name string) bool {
	return filepath.Base(name) == name && strings.HasSuffix(name, ".db") &&
		(name == "ao-before-update.db" || strings.HasPrefix(name, "ao-before-update-"))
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
	body, err := io.ReadAll(io.LimitReader(file, updateCopyReceiptLimit))
	if err != nil {
		return receipt, err
	}
	if err := json.Unmarshal(body, &receipt); err != nil {
		return receipt, err
	}
	if !validUpdateCopyName(receipt.Name) {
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
	// Windows cannot flush a directory opened for reading.
	if !updateCopyIdentitySupported || runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	return errors.Join(dir.Sync(), dir.Close())
}
