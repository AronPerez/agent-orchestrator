// Package repofile lets a test read a file outside backend/ without a stale cached pass.
package repofile

import (
	"os"
	"path/filepath"
	"testing"
)

// Path returns the file at a repository path; that path needs a link under testdata.
func Path(t testing.TB, name string) string {
	t.Helper()
	backend := "."
	for range 16 {
		if _, err := os.Stat(filepath.Join(backend, "go.mod")); err == nil {
			break
		}
		backend = filepath.Join(backend, "..")
	}
	// go test ignores files outside backend/; looking at the link puts its target in the cache key.
	link := filepath.Join(backend, "internal", "repofile", "testdata", filepath.FromSlash(name))
	if _, err := os.Lstat(link); err != nil {
		t.Fatalf("add the link backend/internal/repofile/testdata/%s first: %v", name, err)
	}
	return filepath.Join(backend, "..", filepath.FromSlash(name))
}
