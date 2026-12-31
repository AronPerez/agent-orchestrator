//go:build !race

package sqlite

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsUpdateCopyIdentity(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "copy.db")
	if err := os.WriteFile(path, []byte("copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	first, err := statUpdateCopyFile(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("identity: %+v", first)
	if again, err := statUpdateCopyFile(path); err != nil || again != first {
		t.Fatalf("unchanged file: %+v, %v, want %+v", again, err, first)
	}
	if first.Size != 4 || time.Since(time.Unix(0, first.Modified)).Abs() > time.Hour || time.Since(time.Unix(0, first.Changed)).Abs() > time.Hour {
		t.Fatalf("size or times are wrong: %+v", first)
	}
	renamed := filepath.Join(dir, "renamed.db")
	time.Sleep(50 * time.Millisecond) // Longer than one tick of the clock behind NTFS times.
	if err := os.Rename(path, renamed); err != nil {
		t.Fatal(err)
	}
	if moved, err := statUpdateCopyFile(renamed); err != nil || !moved.sameFile(first) || moved.Changed == first.Changed {
		t.Fatalf("a rename must keep the file ID and move the change time: %+v, %v", moved, err)
	}
	if _, err := statUpdateCopyFile(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	if err := os.WriteFile(path, []byte("copy"), 0o600); err != nil {
		t.Fatal(err)
	}
	if other, err := statUpdateCopyFile(path); err != nil || other.sameFile(first) {
		t.Fatalf("a new file has the identity of the first: %+v, %v", other, err)
	}

	refused := func(name, path string) {
		t.Helper()
		_, err := statUpdateCopyFile(path)
		if !errors.Is(err, errUpdateCopyIdentity) || errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s: err = %v, want a refused identity", name, err)
		}
		t.Logf("%s: %v", name, err)
	}
	refused("folder", dir)
	junction := filepath.Join(dir, "junction")
	makeJunction(t, junction, t.TempDir())
	refused("junction", junction)
	link := filepath.Join(dir, "link.db")
	if err := os.Symlink(renamed, link); err != nil {
		t.Logf("symbolic links are unavailable: %v", err)
	} else {
		refused("symbolic link", link)
	}
	share := `\\localhost\` + strings.Replace(renamed, ":", "$", 1)
	if _, err := os.Stat(share); err != nil {
		t.Logf("the administrative share is unavailable: %v", err)
	} else {
		refused("network share", share)
	}
	if err := os.Link(renamed, filepath.Join(dir, "second.db")); err != nil {
		t.Fatal(err)
	}
	refused("second hard link", renamed)
}

func TestWindowsUpdateCopyVolume(t *testing.T) {
	const local = `\\?\Volume{26a21bda-a627-11d7-9931-806e6f6e6963}`
	for _, tc := range []struct{ name, fileSystem, path, want string }{
		{"local NTFS", "NTFS", local + `\data\ao.db`, local},
		{"FAT32", "FAT32", local + `\data\ao.db`, ""},
		{"exFAT", "exFAT", local + `\data\ao.db`, ""},
		{"ReFS", "ReFS", local + `\data\ao.db`, ""},
		{"network path", "NTFS", `\\?\UNC\server\share\ao.db`, ""},
		{"no path", "NTFS", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			volume, err := localNTFSVolume(tc.fileSystem, tc.path)
			if volume != tc.want || (err == nil) != (tc.want != "") || err != nil && !errors.Is(err, errUpdateCopyIdentity) {
				t.Fatalf("volume = %q, %v, want %q", volume, err, tc.want)
			}
		})
	}
}

func TestWindowsUpdateCopyFreeSpace(t *testing.T) {
	if free, err := updateCopyFreeSpace(t.TempDir()); err != nil || free <= 0 {
		t.Fatalf("free = %d, %v", free, err)
	}
	if free, err := updateCopyFreeSpace(filepath.Join(t.TempDir(), "missing")); err == nil || free != 0 {
		t.Fatalf("missing folder: free = %d, %v", free, err)
	}
}

func TestWindowsUpdateCopyRemoval(t *testing.T) {
	const build = "fixture build"
	replaceFile := func(t *testing.T, path string) {
		t.Helper()
		body, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path+".new", body, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, dbPath, copyPath string)
		reason  string
	}{
		{name: "verified copy"},
		{"more than one link", func(t *testing.T, _, copyPath string) {
			if err := os.Link(copyPath, copyPath+".link"); err != nil {
				t.Fatal(err)
			}
		}, "2 hard links"},
		{"another file under its name", func(t *testing.T, _, copyPath string) { replaceFile(t, copyPath) }, errUpdateCopyMismatch.Error()},
		{"copy of another database", func(t *testing.T, dbPath, _ string) { replaceFile(t, dbPath) }, "the database is not the one it was copied from"},
		{"free space unreadable", func(t *testing.T, _, _ string) {
			original := getDiskFreeSpaceEx
			t.Cleanup(func() { getDiskFreeSpaceEx = original })
			getDiskFreeSpaceEx = func(*uint16, *uint64, *uint64, *uint64) error { return windows.ERROR_PATH_NOT_FOUND }
		}, "the free space could not be read"},
		{"open in another program", func(t *testing.T, _, copyPath string) {
			name, err := windows.UTF16PtrFromString(copyPath)
			if err != nil {
				t.Fatal(err)
			}
			handle, err := windows.CreateFile(name, windows.GENERIC_READ,
				windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = windows.CloseHandle(handle) })
		}, "it could not be opened alone"},
		{"backups folder is a junction", func(t *testing.T, _, copyPath string) {
			backups := filepath.Dir(copyPath)
			if err := os.Rename(backups, backups+"-moved"); err != nil {
				t.Fatal(err)
			}
			makeJunction(t, backups, backups+"-moved")
		}, "update backup directory is not a directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := filepath.Join(dir, "ao.db")
			db := openRawDatabase(t, dbPath)
			mustExec(t, db, `CREATE TABLE fixture(value TEXT); INSERT INTO fixture VALUES ('original')`)
			published, err := copyDatabase(t.Context(), db, databaseCopyPath(dir), false)
			if err != nil {
				t.Fatal(err)
			}
			if err := trackPendingCopy(t.Context(), dir, published, updateCopyReceipt{}); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			copyPath := databaseCopyPath(dir)
			installed := time.Now().UTC()
			first, err := BeginUpdateCopyStartup(dir, build, "")
			if err != nil {
				t.Fatal(err)
			}
			if removed, err := first.Healthy(installed); err != nil || removed != 0 {
				t.Fatalf("first healthy start removed %d bytes, %v", removed, err)
			}
			var handoff string
			if err := first.Closed(installed, func(token string) error { handoff = token; return nil }); err != nil || handoff == "" {
				t.Fatalf("clean stop was not recorded: %q, %v", handoff, err)
			}
			if tc.prepare != nil {
				tc.prepare(t, dbPath, copyPath)
			}
			var logged bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			var removed int64
			second, err := BeginUpdateCopyStartup(dir, build, handoff)
			if err == nil {
				removed, err = second.Healthy(installed.Add(updateCopyWindow))
			}
			_, statErr := os.Stat(copyPath)
			if tc.reason == "" {
				if err != nil || removed == 0 || !errors.Is(statErr, os.ErrNotExist) || logged.Len() != 0 {
					t.Fatalf("expired copy: removed %d bytes, %v, stat %v, log %q", removed, err, statErr, logged.String())
				}
				return
			}
			explained := logged.String()
			if err != nil {
				explained += err.Error()
			}
			if removed != 0 || statErr != nil || !strings.Contains(explained, tc.reason) {
				t.Fatalf("refusal: removed %d bytes, stat %v, explained %q, want %q", removed, statErr, explained, tc.reason)
			}
			if strings.Count(explained, "kept ") != 1 || !strings.Contains(explained, "backups") {
				t.Fatalf("one line must name what was kept: %q", explained)
			}
			t.Logf("kept: %s", strings.TrimSpace(explained))
		})
	}
}

func makeJunction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.CommandContext(t.Context(), "cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v\n%s", err, out)
	}
}
