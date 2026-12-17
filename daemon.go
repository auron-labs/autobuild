package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net"
	"os/exec"
	"sync"
	"syscall"
	"time"
)

// Request asks the daemon to build a project. Hooks identify the repository by
// Path and Branch; a manual rebuild names the project and ignores the branch
// filter.
type Request struct {
	Name   string `json:"name,omitempty"`
	Path   string `json:"path,omitempty"`
	Branch string `json:"branch,omitempty"`
}

// Response statuses. Error is set instead when the request was invalid.
const (
	statusStarted = "started" // build began
	statusQueued  = "queued"  // a build is running; one more follows it
	statusIgnored = "ignored" // unregistered repository or non-matching branch
)

type Response struct {
	Status string `json:"status,omitempty"`
	Error  string `json:"error,omitempty"`
}

const maxOutputLog = 4096

type Daemon struct {
	projects []*projectState
	wg       sync.WaitGroup
}

// projectState serialises builds of one project: triggers that arrive while a
// build runs collapse into a single follow-up build.
type projectState struct {
	Project
	mu      sync.Mutex
	running bool
	pending bool
}

func NewDaemon(cfg *Config) *Daemon {
	d := &Daemon{}
	for _, p := range cfg.Projects {
		d.projects = append(d.projects, &projectState{Project: p})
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
				d.wg.Wait()
				return nil
			}
			return fmt.Errorf("accepting connection: %w", err)
		}
		go d.handleConn(ctx, conn)
	}
}

func (d *Daemon) handleConn(ctx context.Context, conn net.Conn) {
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(5 * time.Second))

	var req Request
	if err := json.NewDecoder(conn).Decode(&req); err != nil {
		slog.Error("decoding request", "remote", conn.RemoteAddr(), "err", err)
		return
	}
	if err := json.NewEncoder(conn).Encode(d.Handle(ctx, req)); err != nil {
		slog.Error("writing response", "request", req, "err", err)
	}
}

func (d *Daemon) Handle(ctx context.Context, req Request) Response {
	p := d.find(req)
	if p == nil {
		if req.Name != "" {
			return Response{Error: fmt.Sprintf("unknown project %q", req.Name)}
		}
		slog.Info("ignoring trigger: repository not registered", "path", req.Path)
		return Response{Status: statusIgnored}
	}
	if req.Name == "" && p.Branch != "" && p.Branch != req.Branch {
		slog.Info("ignoring trigger: branch not tracked", "project", p.Name, "branch", req.Branch, "tracked", p.Branch)
		return Response{Status: statusIgnored}
	}
	return Response{Status: d.enqueue(ctx, p)}
}

func (d *Daemon) find(req Request) *projectState {
	for _, p := range d.projects {
		if (req.Name != "" && p.Name == req.Name) || (req.Name == "" && p.Path == req.Path) {
			return p
		}
	}
	return nil
}

func (d *Daemon) enqueue(ctx context.Context, p *projectState) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.running {
		p.pending = true
		return statusQueued
	}
	p.running = true
	d.wg.Add(1)
	go func() {
		defer d.wg.Done()
		for {
			build(ctx, p)
			p.mu.Lock()
			if !p.pending || ctx.Err() != nil {
				p.running = false
				p.mu.Unlock()
				return
			}
			p.pending = false
			p.mu.Unlock()
		}
	}()
	return statusStarted
}

func build(ctx context.Context, p *projectState) {
	start := time.Now()
	if !runSteps(ctx, p, "pre_build", p.PreBuild) || !runSteps(ctx, p, "build", []string{p.Command}) {
		return
	}
	slog.Info("build succeeded", "project", p.Name, "duration", time.Since(start).Round(time.Millisecond))
	runSteps(ctx, p, "post_build", p.PostBuild)
}

// runSteps runs commands in order and stops at the first failure.
func runSteps(ctx context.Context, p *projectState, stage string, commands []string) bool {
	for _, command := range commands {
		out, err := runShell(ctx, p.Path, command)
		if err != nil {
			slog.Error("build step failed", "project", p.Name, "stage", stage, "command", command, "err", err, "output", out)
			return false
		}
	}
	return true
}

// runShell returns the tail of the combined output, which is all a failure log
// needs. The command runs in its own process group so cancellation reaches
// the build tools it spawns, not just the shell.
func runShell(ctx context.Context, dir, command string) (string, error) {
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	return string(out[max(0, len(out)-maxOutputLog):]), err
}
