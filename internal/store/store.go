// Package store keeps sites.yaml: changes are validated as a whole,
// written atomically and committed to a git repository in the state
// directory, so there is a history and an easy undo.
package store

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nebuloss/ozone/internal/model"
)

// FileName is sites.yaml's name in the state directory.
const FileName = "sites.yaml"

// Store is the state directory's sites.yaml.
type Store struct {
	dir string
	mu  sync.Mutex
	git bool
}

// Open opens dir, making it a git repository if git is installed and it
// isn't one yet. The current sites.yaml must be valid.
func Open(dir string) (*Store, error) {
	s := &Store{dir: dir}
	if _, err := s.Load(); err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("git"); err == nil {
		s.git = true
		if _, err := os.Stat(filepath.Join(dir, ".git")); errors.Is(err, os.ErrNotExist) {
			if _, err := s.run("init", "-q", "-b", "main"); err != nil {
				return nil, err
			}
			// Keys stay out of the history.
			if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("/pki/\n/password\n"), 0o644); err != nil {
				return nil, err
			}
			if err := s.commit("Start the history", "ozonectl", ".gitignore", FileName); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

func (s *Store) path() string { return filepath.Join(s.dir, FileName) }

// Load reads and validates sites.yaml.
func (s *Store) Load() (*model.Config, error) {
	f, err := os.Open(s.path())
	if err != nil {
		return nil, err
	}
	defer f.Close()
	c, err := model.Parse(f)
	if err != nil {
		return nil, fmt.Errorf("%s:\n%w", s.path(), err)
	}
	return c, nil
}

// Update applies change to the current config. The result must validate;
// it is then written and committed with msg as the commit message.
// Comments in a hand-edited file are not kept: the file is rewritten from
// the parsed config.
func (s *Store) Update(msg, author string, change func(*model.Config) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, err := s.Load()
	if err != nil {
		return err
	}
	if err := change(c); err != nil {
		return err
	}
	out, err := c.Marshal()
	if err != nil {
		return err
	}
	// Parse what will be written, so it is exactly what the next Load sees.
	if _, err := model.Parse(bytes.NewReader(out)); err != nil {
		return err
	}
	if err := writeFile(s.path(), out); err != nil {
		return err
	}
	if s.git {
		return s.commit(msg, author, FileName)
	}
	return nil
}

// Change is one entry of the history.
type Change struct {
	Hash    string
	When    time.Time
	Author  string
	Message string
}

// History returns the last n changes, newest first. Without git it is
// empty.
func (s *Store) History(n int) ([]Change, error) {
	if !s.git {
		return nil, nil
	}
	out, err := s.run("log", fmt.Sprintf("-n%d", n), "--format=%h%x1f%aI%x1f%an%x1f%s", "--", FileName)
	if err != nil {
		return nil, err
	}
	var changes []Change
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		f := strings.Split(line, "\x1f")
		if len(f) != 4 {
			continue
		}
		when, _ := time.Parse(time.RFC3339, f[1])
		changes = append(changes, Change{Hash: f[0], When: when, Author: f[2], Message: f[3]})
	}
	return changes, nil
}

// Revert restores sites.yaml as it was before change hash, as a new
// change.
func (s *Store) Revert(hash, author string) error {
	if !s.git {
		return errors.New("no history: git is not installed")
	}
	if !validHash(hash) {
		return fmt.Errorf("bad change id %q", hash)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	old, err := s.run("show", hash+"^:"+FileName)
	if err != nil {
		return fmt.Errorf("no version before %s", hash)
	}
	if _, err := model.Parse(strings.NewReader(old)); err != nil {
		return fmt.Errorf("the version before %s no longer validates: %w", hash, err)
	}
	if err := writeFile(s.path(), []byte(old)); err != nil {
		return err
	}
	subject, _ := s.run("log", "-n1", "--format=%s", hash)
	return s.commit("Undo: "+strings.TrimSpace(subject), author, FileName)
}

func validHash(h string) bool {
	if len(h) < 4 || len(h) > 40 {
		return false
	}
	for _, r := range h {
		if !strings.ContainsRune("0123456789abcdef", r) {
			return false
		}
	}
	return true
}

func (s *Store) commit(msg, author string, files ...string) error {
	if _, err := s.run(append([]string{"add", "--"}, files...)...); err != nil {
		return err
	}
	if out, _ := s.run("status", "--porcelain", "--", FileName, ".gitignore"); strings.TrimSpace(out) == "" {
		return nil // nothing changed
	}
	who := author + " <" + author + "@ozonectl>"
	_, err := s.run("-c", "user.name="+author, "-c", "user.email="+author+"@ozonectl",
		"commit", "-q", "--author", who, "-m", msg)
	return err
}

func (s *Store) run(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = s.dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

func writeFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".sites.yaml.*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
