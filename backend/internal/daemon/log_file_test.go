package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aoagents/agent-orchestrator/backend/internal/datadirlock"
)

func TestDesktopLogCapturesWhilePredecessorIsStillOpen(t *testing.T) {
	state := t.TempDir()
	path := filepath.Join(state, "desktop-daemon.log")
	predecessor, output := io.Pipe()
	defer func() { _ = predecessor.Close() }()
	done := make(chan struct{})
	go func() {
		defer close(done)
		DrainDesktopLog(t.Context(), state, predecessor, io.Discard)
	}()
	defer func() {
		_ = output.Close()
		<-done
	}()
	if _, err := io.WriteString(output, "predecessor output\n"); err != nil {
		t.Fatal(err)
	}

	var diagnostics bytes.Buffer
	DrainDesktopLog(t.Context(), state, strings.NewReader("replacement startup\n"), &diagnostics)
	if got := readLog(t, path); !strings.Contains(got, "replacement startup\n") {
		t.Fatalf("replacement output missing: %q, diagnostics: %s", got, &diagnostics)
	}
}

func TestDesktopLogPreservesLegacyPairAndKeepsStartupMarkerAcrossRestart(t *testing.T) {
	state := t.TempDir()
	path := filepath.Join(state, daemonLogName)
	legacy := make(map[string]string)
	for name, tail := range map[string]string{path: "newest active\n", path + ".1": "newest backup\n"} {
		legacy[name] = strings.Repeat("x", int(maxDaemonLogBytes)+1) + tail
		if err := os.WriteFile(name, []byte(legacy[name]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	oldWriter, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = oldWriter.Close() }()
	var diagnostics bytes.Buffer
	const marker = "startup stderr marker\n"
	DrainDesktopLog(t.Context(), state, strings.NewReader(marker), &diagnostics)
	const late = "legacy writer still live\n"
	if _, err := oldWriter.WriteString(late); err != nil {
		t.Fatal(err)
	}
	DrainDesktopLog(t.Context(), state, strings.NewReader("second boot\n"), &diagnostics)
	legacy[path] += late
	for name, want := range legacy {
		if got := readLog(t, name); got != want {
			t.Fatalf("legacy %s changed: got %d bytes, want %d", filepath.Base(name), len(got), len(want))
		}
	}
	capture := filepath.Join(state, "desktop-daemon.log")
	if got := readLog(t, capture); got != marker+"second boot\n" {
		t.Fatalf("after restart: %q", got)
	}

	oversized := strings.Repeat("z", int(maxDaemonLogBytes)) + "raw tail"
	DrainDesktopLog(t.Context(), state, strings.NewReader(oversized), &diagnostics)
	if got := readLog(t, capture); !strings.HasSuffix(got, "raw tail") {
		t.Fatal("oversized raw write lost its tail")
	}
	for _, name := range []string{capture, capture + ".1"} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() > maxDaemonLogBytes {
			t.Fatalf("%s size = %d, exceeds %d", filepath.Base(name), info.Size(), maxDaemonLogBytes)
		}
	}
	if diagnostics.Len() > 0 {
		t.Fatalf("unexpected diagnostics: %s", &diagnostics)
	}
	for name, want := range legacy {
		if got := readLog(t, name); got != want {
			t.Fatalf("legacy %s changed during rotation: got %d bytes, want %d", filepath.Base(name), len(got), len(want))
		}
	}
}

func TestDesktopLogDrainsAfterOpenFailure(t *testing.T) {
	path := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	input := strings.NewReader("daemon output")
	var diagnostics bytes.Buffer
	DrainDesktopLog(t.Context(), path, input, &diagnostics)
	if input.Len() != 0 || !strings.Contains(diagnostics.String(), "desktop daemon log capture failed") {
		t.Fatalf("bytes left = %d, diagnostics = %q", input.Len(), &diagnostics)
	}
}

func TestDesktopLogAppendsWithoutLocking(t *testing.T) {
	state := t.TempDir()
	path := filepath.Join(state, desktopDaemonLogName)
	prefix := strings.Repeat("x", int(maxDaemonLogBytes))
	unchanged := map[string]string{
		path + ".1":                              "existing desktop backup\n",
		filepath.Join(state, daemonLogName):      "legacy active\n",
		filepath.Join(state, daemonLogName+".1"): "legacy backup\n",
	}
	identities := make(map[string]os.FileInfo)
	for name, value := range unchanged {
		if err := os.WriteFile(name, []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, []byte(prefix), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{path, path + ".1", filepath.Join(state, daemonLogName), filepath.Join(state, daemonLogName+".1")} {
		info, err := os.Stat(name)
		if err != nil {
			t.Fatal(err)
		}
		identities[name] = info
	}

	const recordSize = 256
	var inputs [2]strings.Builder
	want := make(map[string]bool)
	for writer := range inputs {
		for line := 0; line < 256; line++ {
			label := fmt.Sprintf("startup-%d-record-%03d", writer, line)
			record := label + strings.Repeat(".", recordSize-len(label)-1) + "\n"
			inputs[writer].WriteString(record)
			want[record] = true
		}
	}
	unsupported := func(context.Context, string, []byte) error {
		return fmt.Errorf("fixture lock: %w", datadirlock.ErrUnsupported)
	}
	ready := make(chan struct{}, len(inputs))
	start := make(chan struct{})
	done := make(chan string, len(inputs))
	for i := range inputs {
		go func(raw string) {
			var diagnostics bytes.Buffer
			first := true
			drainDesktopLog(t.Context(), path, strings.NewReader(raw), &diagnostics, func(ctx context.Context, name string, chunk []byte) error {
				if first {
					first = false
					ready <- struct{}{}
					<-start
				}
				return unsupported(ctx, name, chunk)
			})
			done <- diagnostics.String()
		}(inputs[i].String())
	}
	for range inputs {
		<-ready
	}
	close(start)
	for range inputs {
		if warning := <-done; strings.Count(warning, "size limit is off") != 1 || strings.Contains(warning, "capture failed") {
			t.Fatalf("expected one limit warning, got %q", warning)
		}
	}
	var restart bytes.Buffer
	const restartMarker = "restart stderr marker\n"
	drainDesktopLog(t.Context(), path, strings.NewReader(restartMarker), &restart, unsupported)
	if warning := restart.String(); strings.Count(warning, "size limit is off") != 1 || strings.Contains(warning, "capture failed") {
		t.Fatalf("expected one restart warning, got %q", warning)
	}

	capture := readLog(t, path)
	if !strings.HasPrefix(capture, prefix) || !strings.HasSuffix(capture, restartMarker) {
		t.Fatal("append-only capture changed existing bytes or lost restart output")
	}
	records := capture[len(prefix) : len(capture)-len(restartMarker)]
	if len(records) != len(want)*recordSize {
		t.Fatalf("appended bytes = %d, want %d", len(records), len(want)*recordSize)
	}
	for record := range strings.SplitAfterSeq(records, "\n") {
		if record == "" {
			continue
		}
		if !want[record] {
			t.Fatalf("unexpected or duplicate record %q", record)
		}
		delete(want, record)
	}
	for name, value := range unchanged {
		if got := readLog(t, name); got != value {
			t.Fatalf("unexpected change to %s", filepath.Base(name))
		}
	}
	for name, before := range identities {
		after, err := os.Stat(name)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("capture replaced %s", filepath.Base(name))
		}
	}
}

func TestDesktopLogContentionDoesNotEnableAppendOnly(t *testing.T) {
	path := filepath.Join(t.TempDir(), desktopDaemonLogName)
	var diagnostics bytes.Buffer
	attempts := 0
	drainDesktopLog(t.Context(), path, strings.NewReader(strings.Repeat("x", 32<<10)+"after contention\n"), &diagnostics, func(ctx context.Context, name string, chunk []byte) error {
		attempts++
		if attempts == 1 {
			return datadirlock.ErrLocked
		}
		return writeDesktopLogChunk(ctx, name, chunk)
	})
	if got := readLog(t, path); got != "after contention\n" {
		t.Fatalf("unexpected capture after lock contention: %q", got)
	}
	if got := diagnostics.String(); strings.Count(got, "capture failed") != 1 || strings.Contains(got, "size limit is off") {
		t.Fatalf("unexpected lock warning: %q", got)
	}
}

func TestDesktopLogRestoresLimitWhenLockingResumes(t *testing.T) {
	const marker = "before locking resumed\n"
	const next = "startup with locking\n"
	for _, name := range []string{desktopDaemonLogName, desktopDaemonLogName + ".1"} {
		t.Run(name, func(t *testing.T) {
			state := t.TempDir()
			legacy := filepath.Join(state, daemonLogName)
			if err := os.WriteFile(legacy, []byte("retired output\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			oversized := filepath.Join(state, name)
			drainDesktopLog(t.Context(), oversized, strings.NewReader("oldest"+strings.Repeat("x", int(maxDaemonLogBytes))+marker), io.Discard, func(context.Context, string, []byte) error {
				return datadirlock.ErrUnsupported
			})
			if info, err := os.Stat(oversized); err != nil || info.Size() <= maxDaemonLogBytes {
				t.Fatalf("fixture did not create an oversized log: %v", err)
			}
			var diagnostics bytes.Buffer
			DrainDesktopLog(t.Context(), state, strings.NewReader(next), &diagnostics)
			active := filepath.Join(state, desktopDaemonLogName)
			if got := readLog(t, active); got != next {
				t.Fatalf("unexpected active output: %q", got)
			}
			backup := readLog(t, active+".1")
			if len(backup) != int(maxDaemonLogBytes) || !strings.HasSuffix(backup, marker) || strings.Contains(backup, "oldest") {
				t.Fatalf("backup has %d bytes, retained newest marker: %t", len(backup), strings.HasSuffix(backup, marker))
			}
			if got := readLog(t, legacy); got != "retired output\n" {
				t.Fatalf("retired log changed: %q", got)
			}
			if diagnostics.Len() != 0 {
				t.Fatalf("unexpected diagnostics: %s", &diagnostics)
			}
		})
	}
}

func readLog(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// The desktop app keeps only a small in-memory copy of the daemon's stderr, so
// a field failure was undiagnosable after a restart (#6200). The daemon's own
// log must land in its data dir and survive the process.
func TestNewLoggerPersistsToDataDir(t *testing.T) {
	dataDir := t.TempDir()
	log, openFile := newDaemonLogger()
	log.Info("waiting for another AO process to release the data dir")
	openFile(dataDir)
	log.Error("reconcile: live pass failed, skipping", "sessionID", "mer-1")

	got := readLog(t, filepath.Join(dataDir, daemonLogName))
	if !strings.Contains(got, "reconcile: live pass failed, skipping") || !strings.Contains(got, "sessionID=mer-1") {
		t.Fatalf("daemon.log = %q, want the logged record", got)
	}
	// Before the data-dir lock, a predecessor may still rotate daemon.log.
	if strings.Contains(got, "waiting for another AO process") {
		t.Fatalf("daemon.log = %q, want nothing logged before the file was opened", got)
	}
}

func TestStructuredLoggerLeavesDesktopRawLogAlone(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	state := filepath.Join(home, ".ao")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}
	raw := filepath.Join(state, daemonLogName)
	if err := os.WriteFile(raw, []byte("legacy raw startup marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataDirs := []string{state}
	alias := filepath.Join(home, "state-alias")
	if err := os.Symlink(state, alias); err == nil {
		dataDirs = append(dataDirs, alias)
	}
	for _, dir := range dataDirs {
		log, openFile := newDaemonLogger()
		openFile(dir)
		log.Info("side-by-side structured output", "dataDir", filepath.Base(dir))
	}
	if got := readLog(t, raw); got != "legacy raw startup marker\n" {
		t.Fatalf("desktop raw log changed: %q", got)
	}
	structured := readLog(t, filepath.Join(state, "daemon-structured.log"))
	if got := strings.Count(structured, "side-by-side structured output"); got != len(dataDirs) {
		t.Fatalf("structured records = %d, want %d", got, len(dataDirs))
	}
}

func TestRotatingLogFileBoundsAnOversizedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), daemonLogName)
	file, err := openRotatingLogFile(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []string{"aaaaaaaaaaaaaaaaaaaa\n", "bbbbbbbbbbbbbbbbbbbb\n"} {
		if n, err := file.Write([]byte(record)); err != nil || n != len(record) {
			t.Fatalf("Write = %d, %v; want %d, nil", n, err, len(record))
		}
	}
	if got := readLog(t, path); got != "bbbbbbbbb\n" {
		t.Fatalf("daemon.log = %q, want the newest record cut to the cap", got)
	}
	if got := readLog(t, path+".1"); got != "aaaaaaaaa\n" {
		t.Fatalf("daemon.log.1 = %q, want the earlier record cut to the cap", got)
	}
}

func TestRotatingLogFileAppendsAcrossOpens(t *testing.T) {
	path := filepath.Join(t.TempDir(), daemonLogName)
	for _, line := range []string{"first boot\n", "second boot\n"} {
		file, err := openRotatingLogFile(path, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
		_ = file.file.Close()
	}
	if got := readLog(t, path); got != "first boot\nsecond boot\n" {
		t.Fatalf("daemon.log = %q, want both boots appended", got)
	}
}

func TestRotatingLogFileKeepsOnePreviousFileWithinCap(t *testing.T) {
	path := filepath.Join(t.TempDir(), daemonLogName)
	file, err := openRotatingLogFile(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range []string{"aaaaaaaa\n", "bbbbbbbb\n", "cccccccc\n"} {
		if _, err := file.Write([]byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if got := readLog(t, path); got != "cccccccc\n" {
		t.Fatalf("daemon.log = %q, want only the newest record", got)
	}
	if got := readLog(t, path+".1"); got != "bbbbbbbb\n" {
		t.Fatalf("daemon.log.1 = %q, want the record before the last rotation", got)
	}
	if _, err := os.Stat(path + ".2"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("daemon.log.2 exists (err=%v); rotation must keep a single previous file", err)
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func TestTeeLogWriterKeepsEachCopyWhenTheOtherFails(t *testing.T) {
	var file bytes.Buffer
	if _, err := (teeLogWriter{stderr: failingWriter{}, file: &file}).Write([]byte("kept\n")); err != nil {
		t.Fatalf("dead stderr failed the write: %v", err)
	}
	if file.String() != "kept\n" {
		t.Fatalf("file copy = %q, want it written despite a dead stderr", file.String())
	}

	var stderr bytes.Buffer
	if _, err := (teeLogWriter{stderr: &stderr, file: failingWriter{}}).Write([]byte("kept\n")); err != nil {
		t.Fatalf("failing file failed the write: %v", err)
	}
	if stderr.String() != "kept\n" {
		t.Fatalf("stderr copy = %q, want it written despite a failing file", stderr.String())
	}
}
