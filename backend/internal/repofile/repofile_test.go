package repofile_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var climbingPath = regexp.MustCompile(`"\.\.(?:(?:/|",\s*")\.\.)*["/]`)

var backend = filepath.Join("..", "..")

func TestTestsReadOutsideFilesThroughRepofile(t *testing.T) {
	err := filepath.WalkDir(backend, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "testdata" {
			return filepath.SkipDir
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(backend, path)
		if err != nil {
			return err
		}
		name = filepath.ToSlash(name)
		for _, climb := range climbingPath.FindAllString(string(source), -1) {
			if strings.Count(climb, "..") > strings.Count(name, "/") {
				t.Errorf("%s climbs out of backend/ with %s: read the file with repofile.Path", name, climb)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestEveryLinkPointsAtItsOwnName(t *testing.T) {
	err := filepath.WalkDir("testdata", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		target, err := os.Readlink(path)
		if err != nil {
			// A checkout without symlinks keeps the target as the text of a plain file.
			text, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			target = string(text)
		}
		name, err := filepath.Rel("testdata", path)
		if err != nil {
			return err
		}
		got := filepath.Join(filepath.Dir(path), filepath.FromSlash(target))
		if want := filepath.Join(backend, "..", name); got != want {
			t.Errorf("%s points at %q, want the repository file %s", filepath.ToSlash(path), target, filepath.ToSlash(name))
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
