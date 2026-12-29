package main

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"

	"github.com/pelletier/go-toml/v2"
)

// Lock records the commit each project last built successfully, so a full
// rebuild can skip projects that are already current.
type Lock struct {
	path    string
	mu      sync.Mutex
	commits map[string]string
}

type lockFile struct {
	Commits map[string]string `toml:"commits"`
}

// loadLock never fails: a missing or unreadable lockfile only means projects
// are rebuilt once and the file is rewritten.
func loadLock(path string) *Lock {
	l := &Lock{path: path, commits: map[string]string{}}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return l
	}
	if err != nil {
		slog.Warn("ignoring unreadable lockfile", "path", path, "err", err)
		return l
	}
	var f lockFile
	if err := toml.Unmarshal(data, &f); err != nil {
		slog.Warn("ignoring malformed lockfile", "path", path, "err", err)
		return l
	}
	if f.Commits != nil {
		l.commits = f.Commits
	}
	return l
}

func (l *Lock) Commit(name string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.commits[name]
}

// Set records a build and writes the lockfile atomically.
func (l *Lock) Set(name, commit string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.commits[name] = commit
	data, err := toml.Marshal(lockFile{Commits: l.commits})
	if err != nil {
		return fmt.Errorf("encoding lockfile: %w", err)
	}
	if err := writeFileAtomic(l.path, data, 0o644); err != nil {
		return fmt.Errorf("writing lockfile: %w", err)
	}
	return nil
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
