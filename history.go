package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Run results.
const (
	resultRunning     = "running"
	resultSucceeded   = "succeeded"
	resultFailed      = "failed"
	resultCancelled   = "cancelled"   // the daemon shut down mid-build
	resultInterrupted = "interrupted" // the daemon died mid-build
)

// Run is one build of one project.
type Run struct {
	ID       int       `json:"id"`
	Project  string    `json:"project"`
	Trigger  string    `json:"trigger"`
	Commit   string    `json:"commit,omitempty"`
	Started  time.Time `json:"started"`
	Finished time.Time `json:"finished"` // zero while running and when interrupted
	Result   string    `json:"result"`
	// Stage and Command are the step in progress, or the one that failed.
	Stage   string `json:"stage,omitempty"`
	Command string `json:"command,omitempty"`
	Error   string `json:"error,omitempty"`
	// Log holds the run's full command output.
	Log string `json:"log,omitempty"`
}

const maxRuns = 50

// History persists recent runs and owns their log files, so both survive a
// daemon restart.
type History struct {
	path   string
	logDir string
	mu     sync.Mutex
	runs   []Run // oldest first
}

// openHistory fails only if the state directory cannot be created. An
// unreadable history file is replaced.
func openHistory(dir string) (*History, error) {
	h := &History{path: filepath.Join(dir, "runs.json"), logDir: filepath.Join(dir, "logs")}
	if err := os.MkdirAll(h.logDir, 0o700); err != nil {
		return nil, fmt.Errorf("creating state directory: %w", err)
	}
	data, err := os.ReadFile(h.path)
	if errors.Is(err, os.ErrNotExist) {
		return h, nil
	}
	if err == nil {
		err = json.Unmarshal(data, &h.runs)
	}
	if err != nil {
		slog.Warn("ignoring unreadable run history", "path", h.path, "err", err)
		h.runs = nil
		return h, nil
	}
	for i := range h.runs {
		if r := &h.runs[i]; r.Result == resultRunning {
			r.Result = resultInterrupted
			slog.Warn("previous build was interrupted", "project", r.Project, "run", r.ID, "log", r.Log)
		}
	}
	h.save()
	return h, nil
}

// Start assigns the run its ID, records it, and returns its open log file. If
// the file cannot be created the output goes to the daemon's stderr instead.
func (h *History) Start(run *Run) *os.File {
	h.mu.Lock()
	defer h.mu.Unlock()
	run.ID = 1
	if n := len(h.runs); n > 0 {
		run.ID = h.runs[n-1].ID + 1
	}

	path := filepath.Join(h.logDir, fmt.Sprintf("%d.log", run.ID))
	out, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_RDWR, 0o600)
	if err != nil {
		logError(run.Project, "creating run log", err, "path", path)
		out = os.Stderr
	} else {
		run.Log = path
	}

	h.runs = append(h.runs, *run)
	for len(h.runs) > maxRuns {
		i := slices.IndexFunc(h.runs, func(r Run) bool { return r.Result != resultRunning })
		if i < 0 {
			break
		}
		if log := h.runs[i].Log; log != "" {
			if err := os.Remove(log); err != nil && !errors.Is(err, os.ErrNotExist) {
				slog.Warn("removing old run log", "path", log, "err", err)
			}
		}
		h.runs = slices.Delete(h.runs, i, i+1)
	}
	h.save()
	return out
}

// Update records the current state of a started run.
func (h *History) Update(run Run) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if i := slices.IndexFunc(h.runs, func(r Run) bool { return r.ID == run.ID }); i >= 0 {
		h.runs[i] = run
		h.save()
	}
}

// Runs returns the recorded runs, newest first.
func (h *History) Runs() []Run {
	h.mu.Lock()
	defer h.mu.Unlock()
	runs := slices.Clone(h.runs)
	slices.Reverse(runs)
	return runs
}

// save is called with mu held. A failure is reported but does not stop builds.
func (h *History) save() {
	data, err := json.Marshal(h.runs)
	if err == nil {
		err = writeFileAtomic(h.path, data, 0o600)
	}
	if err != nil {
		logError("", "saving run history", err, "path", h.path)
	}
}
