package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// Request asks the daemon to build a project. Hooks identify the repository by
// Path and Branch; a manual rebuild names the project and ignores the branch
// filter.
//
// All asks for every project that is on its tracked branch and not yet built
// at its current commit. Status asks what the daemon is doing and has done.
type Request struct {
	Name   string `json:"name,omitempty"`
	Path   string `json:"path,omitempty"`
	Branch string `json:"branch,omitempty"`
	All    bool   `json:"all,omitempty"`
	Status bool   `json:"status,omitempty"`
}

// Response statuses. Error is set instead when the request was invalid.
const (
	statusStarted = "started" // build began
	statusQueued  = "queued"  // a build is running; one more follows it
	statusIgnored = "ignored" // unregistered repository or non-matching branch
	statusCurrent = "current" // already built at the checked-out commit
	statusUnknown = "unknown" // the repository's branch or commit could not be read
)

// What caused a run.
const (
	triggerHook   = "hook"
	triggerManual = "manual"
	triggerAll    = "all"
)

// Response carries Status for a single project, Projects (status by name) for
// an All request, or Runs and Queued for a Status request.
type Response struct {
	Status   string            `json:"status,omitempty"`
	Projects map[string]string `json:"projects,omitempty"`
	Runs     []Run             `json:"runs,omitempty"`   // newest first
	Queued   []string          `json:"queued,omitempty"` // projects with a follow-up build waiting
	Error    string            `json:"error,omitempty"`
}

const maxOutputLog = 4096

type Daemon struct {
	projects []*projectState
	lock     *Lock
	history  *History
	wg       sync.WaitGroup
}

// projectState serialises builds of one project: triggers that arrive while a
// build runs collapse into a single follow-up build.
type projectState struct {
	Project
	lock    *Lock
	mu      sync.Mutex
	running bool
	pending string // trigger of the queued follow-up build, empty if none
}

func NewDaemon(cfg *Config, history *History) *Daemon {
	d := &Daemon{lock: loadLock(cfg.LockPath), history: history}
	for _, p := range cfg.Projects {
		d.projects = append(d.projects, &projectState{Project: p, lock: d.lock})
	}
	return d
}

// Serve handles connections until ctx is cancelled, then waits for running
// builds to be stopped.
func (d *Daemon) Serve(ctx context.Context, ln net.Listener) error {
	defer context.AfterFunc(ctx, func() { ln.Close() })()
	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				slog.Info("shutting down, waiting for builds to stop")
				d.wg.Wait()
				return nil
			}
			return fmt.Errorf("accepting connection: %w", err)
		}
		go d.handleConn(ctx, conn)
	}
}

func (d *Daemon) handleConn(ctx context.Context, conn net.Conn) {
	defer reportPanic()
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))

	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		logError("", "decoding request", err, "remote", conn.RemoteAddr())
		return
	}
	if err := json.NewEncoder(conn).Encode(d.Handle(ctx, req)); err != nil {
		logError("", "writing response", err, "request", req)
	}
}

func (d *Daemon) Handle(ctx context.Context, req Request) Response {
	if req.Status {
		return d.status()
	}
	if req.All {
		return d.buildStale(ctx)
	}
	p := d.find(req)
	if p == nil {
		if req.Name != "" {
			slog.Warn("rejecting build: unknown project", "name", req.Name)
			return Response{Error: fmt.Sprintf("unknown project %q", req.Name)}
		}
		slog.Info("ignoring trigger: repository not registered", "path", req.Path)
		return Response{Status: statusIgnored}
	}
	if req.Name == "" && p.Branch != "" && p.Branch != req.Branch {
		slog.Info("ignoring trigger: branch not tracked", "project", p.Name, "branch", req.Branch, "tracked", p.Branch)
		return Response{Status: statusIgnored}
	}
	trigger := triggerHook
	if req.Name != "" {
		trigger = triggerManual
	}
	return Response{Status: d.enqueue(ctx, p, trigger)}
}

func (d *Daemon) status() Response {
	resp := Response{Runs: d.history.Runs()}
	for _, p := range d.projects {
		p.mu.Lock()
		if p.pending != "" {
			resp.Queued = append(resp.Queued, p.Name)
		}
		p.mu.Unlock()
	}
	return resp
}

func (d *Daemon) buildStale(ctx context.Context) Response {
	statuses := make(map[string]string, len(d.projects))
	for _, p := range d.projects {
		statuses[p.Name] = d.buildIfStale(ctx, p)
	}
	slog.Info("build all requested", "statuses", statuses)
	return Response{Projects: statuses}
}

func (d *Daemon) buildIfStale(ctx context.Context, p *projectState) string {
	branch, err := gitIn(p.Path, "branch", "--show-current")
	if err != nil {
		logError(p.Name, "reading branch", err)
		return statusUnknown
	}
	if p.Branch != "" && p.Branch != branch {
		return statusIgnored
	}
	commit, err := gitIn(p.Path, "rev-parse", "HEAD")
	if err != nil {
		logError(p.Name, "reading commit", err)
		return statusUnknown
	}
	if d.lock.Commit(p.Name) == commit {
		return statusCurrent
	}
	return d.enqueue(ctx, p, triggerAll)
}

func (d *Daemon) find(req Request) *projectState {
	for _, p := range d.projects {
		if (req.Name != "" && p.Name == req.Name) || (req.Name == "" && p.Path == req.Path) {
			return p
		}
	}
	return nil
}

func (d *Daemon) enqueue(ctx context.Context, p *projectState, trigger string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		p.pending = trigger
		slog.Info("build queued behind the running one", "project", p.Name, "trigger", trigger)
		return statusQueued
	}
	p.running = true
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		defer reportPanic()
		for {
			d.build(ctx, p, trigger)
			p.mu.Lock()
			trigger, p.pending = p.pending, ""
			if trigger == "" || ctx.Err() != nil {
				if trigger != "" {
					slog.Info("dropping queued build: shutting down", "project", p.Name)
				}
				p.running = false
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
		}
	}()
	return statusStarted
}

func (d *Daemon) build(ctx context.Context, p *projectState, trigger string) {
	// Read before building: commits that land mid-build trigger their own build.
	commit, err := gitIn(p.Path, "rev-parse", "HEAD")
	if err != nil {
		slog.Warn("build will not be recorded in the lockfile", "project", p.Name, "err", err)
	}
	run := Run{Project: p.Name, Trigger: trigger, Commit: commit, Started: time.Now(), Result: resultRunning}
	out := d.history.Start(&run)
	if out != os.Stderr {
		defer out.Close()
	}
	log := slog.With("project", p.Name, "run", run.ID)
	log.Info("build started", "trigger", trigger, "commit", commit, "log", run.Log)

	ok := d.runSteps(ctx, p, &run, out, "pre_build", p.PreBuild) &&
		d.runSteps(ctx, p, &run, out, "build", []string{p.Command})
	if ok {
		if commit != "" {
			if err := p.lock.Set(p.Name, commit); err != nil {
				logError(p.Name, "recording build", err)
			}
		}
		ok = d.runSteps(ctx, p, &run, out, "post_build", p.PostBuild)
	}

	run.Finished = time.Now()
	switch {
	case ok:
		run.Result, run.Stage, run.Command = resultSucceeded, "", ""
	case ctx.Err() != nil:
		run.Result = resultCancelled
	default:
		run.Result = resultFailed
	}
	d.history.Update(run)
	log.Info("build finished", "result", run.Result, "duration", run.Finished.Sub(run.Started).Round(time.Millisecond))
}

// runSteps runs commands in order and stops at the first failure.
func (d *Daemon) runSteps(ctx context.Context, p *projectState, run *Run, out *os.File, stage string, commands []string) bool {
	log := slog.With("project", p.Name, "run", run.ID, "stage", stage)
	for _, command := range commands {
		run.Stage, run.Command = stage, command
		d.history.Update(*run)
		log.Info("step started", "command", command)

		fmt.Fprintf(out, "==> %s: %s\n", stage, command)
		offset := fileSize(out)
		start := time.Now()
		err := runShell(ctx, p.Path, command, out)
		duration := time.Since(start).Round(time.Millisecond)
		if err == nil {
			log.Info("step succeeded", "command", command, "duration", duration)
			continue
		}

		run.Error = err.Error()
		output := outputTail(out, offset)
		fmt.Fprintf(out, "==> %s failed after %s: %v\n", stage, duration, err)
		if ctx.Err() != nil {
			log.Info("step cancelled", "command", command, "duration", duration)
		} else {
			logError(p.Name, "build step failed", err, "run", run.ID, "stage", stage, "command", command, "duration", duration, "output", output)
		}
		return false
	}
	return true
}

// runShell sends the command's output straight to out, so it can be followed
// while the build runs. The command runs in its own process group so
// cancellation reaches the build tools it spawns, not just the shell.
func runShell(ctx context.Context, dir, command string, out *os.File) error {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.Stdout, cmd.Stderr = out, out
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	return cmd.Run()
}

func fileSize(f *os.File) int64 {
	info, err := f.Stat()
	if err != nil {
		return 0
	}
	return info.Size()
}

// outputTail returns the end of what was written to f after offset, which is
// all a failure log needs. It is empty when f cannot be read back.
func outputTail(f *os.File, offset int64) string {
	size := fileSize(f)
	start := max(offset, size-maxOutputLog)
	if size <= start {
		return ""
	}
	buf := make([]byte, size-start)
	n, err := f.ReadAt(buf, start)
	if err != nil {
		slog.Warn("reading build output", "path", f.Name(), "err", err)
	}
	return string(buf[:n])
}
