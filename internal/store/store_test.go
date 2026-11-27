package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nebuloss/ozone/internal/model"
)

func openExample(t *testing.T) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	data, err := os.ReadFile("../../deploy/sites.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, FileName), data, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !s.git {
		t.Skip("git is not installed")
	}
	return s, dir
}

func TestUpdateCommits(t *testing.T) {
	s, dir := openExample(t)
	err := s.Update("Add wiki", "guillaume", func(c *model.Config) error {
		c.Sites = append(c.Sites, &model.Site{Name: "wiki.patapouf.club", Zone: "home", Upstream: "http://10.0.10.20:3000"})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	c, err := s.Load()
	if err != nil || len(c.Sites) != 6 {
		t.Fatalf("after update: %v, %d sites", err, len(c.Sites))
	}
	h, err := s.History(10)
	if err != nil || len(h) != 2 || h[0].Message != "Add wiki" || h[0].Author != "guillaume" {
		t.Fatalf("history: %+v %v", h, err)
	}
	if ig, _ := os.ReadFile(filepath.Join(dir, ".gitignore")); !strings.Contains(string(ig), "/pki/") {
		t.Error("pki not ignored")
	}

	// Undo brings the five sites back, as a new change.
	if err := s.Revert(h[0].Hash, "guillaume"); err != nil {
		t.Fatal(err)
	}
	c, _ = s.Load()
	if len(c.Sites) != 5 {
		t.Errorf("after undo: %d sites", len(c.Sites))
	}
	h, _ = s.History(10)
	if len(h) != 3 || h[0].Message != "Undo: Add wiki" {
		t.Errorf("history after undo: %+v", h)
	}
}

func TestInvalidUpdateChangesNothing(t *testing.T) {
	s, dir := openExample(t)
	before, _ := os.ReadFile(filepath.Join(dir, FileName))
	err := s.Update("Break it", "guillaume", func(c *model.Config) error {
		c.Sites[0].Zone = "nope"
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "unknown zone") {
		t.Fatalf("invalid update: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, FileName))
	if string(before) != string(after) {
		t.Error("an invalid update was written")
	}
	if h, _ := s.History(10); len(h) != 1 {
		t.Errorf("an invalid update was committed: %+v", h)
	}
}

func TestRevertChecks(t *testing.T) {
	s, _ := openExample(t)
	for _, bad := range []string{"", "xyz", "--all", "HEAD"} {
		if err := s.Revert(bad, "guillaume"); err == nil {
			t.Errorf("Revert(%q) accepted", bad)
		}
	}
	h, _ := s.History(1)
	if err := s.Revert(h[0].Hash, "guillaume"); err == nil {
		t.Error("reverted the first change, which has no earlier version")
	}
}

func TestOpenRejectsInvalidFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, FileName), []byte("sites: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir); err == nil {
		t.Error("opened an invalid sites.yaml")
	}
	if _, err := Open(t.TempDir()); err == nil {
		t.Error("opened a directory without sites.yaml")
	}
}
