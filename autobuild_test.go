package main

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func loadConfig(t *testing.T, toml string) *Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatalf("LoadConfig: %v", err)
	}
	return cfg
}

func TestLoadConfigRejectsInvalid(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name, toml, want string
	}{
		{"missing command", "[[project]]\nname='a'\npath='" + dir + "'", "command is required"},
		{"relative path", "[[project]]\nname='a'\npath='rel'\ncommand='true'", "must be absolute"},
		{"missing directory", "[[project]]\nname='a'\npath='" + dir + "/nope'\ncommand='true'", "resolving path"},
		{"duplicate name", strings.Repeat("[[project]]\nname='a'\npath='"+dir+"'\ncommand='true'\n", 2), "duplicate name"},
		{"misspelled key", "[[project]]\nname='a'\npath='" + dir + "'\ncommand='true'\npost_buid=['x']", "post_buid"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config.toml")
			if err := os.WriteFile(path, []byte(tc.toml), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadConfig(path)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("LoadConfig error = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestLoadConfigResolvesSymlinkedPath(t *testing.T) {
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	want, _ := filepath.EvalSymlinks(target)

	cfg := loadConfig(t, "[[project]]\nname='a'\npath='"+link+"'\ncommand='true'")
	if got := cfg.Projects[0].Path; got != want {
		t.Fatalf("Path = %q, want %q", got, want)
	}
}

func newDaemon(t *testing.T, cfg *Config) *Daemon {
	t.Helper()
	history, err := openHistory(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return NewDaemon(cfg, history)
}

// lines returns the non-empty lines of a file, or nil if it does not exist.
func lines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return strings.Fields(string(data))
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for condition")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestHandleBuildFlow(t *testing.T) {
	tests := []struct {
		name      string
		pre, post string
		command   string
		req       Request
		want      []string // steps that ran, in order
		status    string
	}{
		{
			name: "runs pre, build, post in order",
			pre:  "echo pre >> steps", command: "echo build >> steps", post: "echo post >> steps",
			req:  Request{Path: "{dir}", Branch: "main"},
			want: []string{"pre", "build", "post"}, status: statusStarted,
		},
		{
			name: "failed pre-build hook skips build and post",
			pre:  "echo pre >> steps; exit 1", command: "echo build >> steps", post: "echo post >> steps",
			req:  Request{Path: "{dir}", Branch: "main"},
			want: []string{"pre"}, status: statusStarted,
		},
		{
			name: "failed build skips post-build hook",
			pre:  "echo pre >> steps", command: "echo build >> steps; exit 1", post: "echo post >> steps",
			req:  Request{Path: "{dir}", Branch: "main"},
			want: []string{"pre", "build"}, status: statusStarted,
		},
		{
			name:    "other branch is ignored",
			command: "echo build >> steps",
			req:     Request{Path: "{dir}", Branch: "wip"},
			want:    nil, status: statusIgnored,
		},
		{
			name:    "unregistered repository is ignored",
			command: "echo build >> steps",
			req:     Request{Path: "/somewhere/else", Branch: "main"},
			want:    nil, status: statusIgnored,
		},
		{
			name:    "manual build by name ignores branch",
			command: "echo build >> steps",
			req:     Request{Name: "app"},
			want:    []string{"build"}, status: statusStarted,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir, _ := filepath.EvalSymlinks(t.TempDir())
			toml := "[[project]]\nname='app'\nbranch='main'\npath='" + dir + "'\ncommand='" + tc.command + "'\n"
			if tc.pre != "" {
				toml += "pre_build=['" + tc.pre + "']\n"
			}
			if tc.post != "" {
				toml += "post_build=['" + tc.post + "']\n"
			}
			d := newDaemon(t, loadConfig(t, toml))
			req := tc.req
			if req.Path == "{dir}" {
				req.Path = dir
			}

			resp := d.Handle(t.Context(), req)
			if resp.Status != tc.status || resp.Error != "" {
				t.Fatalf("Handle = %+v, want status %q", resp, tc.status)
			}
			d.wg.Wait()

			got := lines(t, filepath.Join(dir, "steps"))
			if strings.Join(got, ",") != strings.Join(tc.want, ",") {
				t.Fatalf("steps = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHandleUnknownProjectName(t *testing.T) {
	d := newDaemon(t, &Config{})
	if resp := d.Handle(t.Context(), Request{Name: "nope"}); resp.Error == "" {
		t.Fatalf("Handle = %+v, want error", resp)
	}
}

func TestTriggersDuringBuildCollapseIntoOneRebuild(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	cfg := loadConfig(t, "[[project]]\nname='app'\npath='"+dir+"'\n"+
		"command='echo start >> starts; while [ ! -e release ]; do sleep 0.01; done'\n")
	d := newDaemon(t, cfg)
	req := Request{Name: "app"}

	if got := d.Handle(t.Context(), req).Status; got != statusStarted {
		t.Fatalf("first trigger = %q, want %q", got, statusStarted)
	}
	waitFor(t, func() bool { return len(lines(t, filepath.Join(dir, "starts"))) == 1 })
	for range 3 {
		if got := d.Handle(t.Context(), req).Status; got != statusQueued {
			t.Fatalf("trigger during build = %q, want %q", got, statusQueued)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d.wg.Wait()

	if n := len(lines(t, filepath.Join(dir, "starts"))); n != 2 {
		t.Fatalf("build ran %d times, want 2 (running build + one collapsed rebuild)", n)
	}
}

func TestShutdownStopsRunningBuild(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	cfg := loadConfig(t, "[[project]]\nname='app'\npath='"+dir+"'\ncommand='echo start >> starts; sleep 60'\n")
	d := newDaemon(t, cfg)

	ctx, cancel := context.WithCancel(t.Context())
	ln, err := new(net.ListenConfig).Listen(ctx, "unix", filepath.Join(t.TempDir(), "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- d.Serve(ctx, ln) }()

	d.Handle(ctx, Request{Name: "app"})
	waitFor(t, func() bool { return len(lines(t, filepath.Join(dir, "starts"))) == 1 })
	cancel()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not return after shutdown")
	}
}

func TestSocketRoundTrip(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	d := newDaemon(t, loadConfig(t, "[[project]]\nname='app'\nbranch='main'\npath='"+dir+"'\ncommand='echo build >> steps'\n"))

	sock := filepath.Join(t.TempDir(), "s.sock")
	ln, err := new(net.ListenConfig).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = d.Serve(t.Context(), ln) }()

	resp, err := send(t.Context(), sock, Request{Path: dir, Branch: "main"})
	if err != nil || resp.Status != statusStarted {
		t.Fatalf("send = %+v, %v; want status %q", resp, err, statusStarted)
	}
	waitFor(t, func() bool { return len(lines(t, filepath.Join(dir, "steps"))) == 1 })
	d.wg.Wait()

	if _, err := send(t.Context(), sock, Request{Name: "nope"}); err == nil || !strings.Contains(err.Error(), "unknown project") {
		t.Fatalf("send unknown name error = %v, want unknown project", err)
	}
}

// gitRepo creates a repository on branch main with one commit and returns its
// resolved path.
func gitRepo(t *testing.T) string {
	t.Helper()
	// Keep the developer's own settings out, above all a global core.hooksPath.
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "gitconfig"))
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	for _, args := range [][]string{
		{"init", "-b", "main"},
		{"-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "init"},
	} {
		if _, err := gitIn(dir, args...); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestBuildAllSkipsProjectsBuiltAtCurrentCommit(t *testing.T) {
	dir := gitRepo(t)
	cfg := loadConfig(t, "[[project]]\nname='app'\nbranch='main'\npath='"+dir+"'\ncommand='echo build >> steps'\n")

	run := func(wantStatus string) {
		t.Helper()
		d := newDaemon(t, cfg)
		if got := d.Handle(t.Context(), Request{All: true}).Projects["app"]; got != wantStatus {
			t.Fatalf("build --all status = %q, want %q", got, wantStatus)
		}
		d.wg.Wait()
	}

	run(statusStarted)
	run(statusCurrent) // a fresh daemon reads the lockfile written by the first
	if n := len(lines(t, filepath.Join(dir, "steps"))); n != 1 {
		t.Fatalf("build ran %d times, want 1", n)
	}

	if _, err := gitIn(dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "next"); err != nil {
		t.Fatal(err)
	}
	run(statusStarted)
	if n := len(lines(t, filepath.Join(dir, "steps"))); n != 2 {
		t.Fatalf("build ran %d times after a new commit, want 2", n)
	}
}

func TestBuildAllLeavesOffBranchAndFailedProjectsUnbuilt(t *testing.T) {
	onFeature, failing := gitRepo(t), gitRepo(t)
	if _, err := gitIn(onFeature, "switch", "-c", "wip"); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig(t, "[[project]]\nname='feature'\nbranch='main'\npath='"+onFeature+"'\ncommand='echo build >> steps'\n"+
		"[[project]]\nname='failing'\npath='"+failing+"'\ncommand='exit 1'\n")

	d := newDaemon(t, cfg)
	got := d.Handle(t.Context(), Request{All: true}).Projects
	d.wg.Wait()
	if got["feature"] != statusIgnored || got["failing"] != statusStarted {
		t.Fatalf("statuses = %v", got)
	}
	if n := len(lines(t, filepath.Join(onFeature, "steps"))); n != 0 {
		t.Fatalf("off-branch project built %d times, want 0", n)
	}

	d = newDaemon(t, cfg)
	if got := d.Handle(t.Context(), Request{All: true}).Projects["failing"]; got != statusStarted {
		t.Fatalf("failed build was recorded: status = %q, want %q", got, statusStarted)
	}
	d.wg.Wait()
}

func TestStatusReportsRunningThenFailedRun(t *testing.T) {
	dir := gitRepo(t)
	d := newDaemon(t, loadConfig(t, "[[project]]\nname='app'\npath='"+dir+"'\n"+
		"command='echo compiling; while [ ! -e release ]; do sleep 0.01; done; echo boom >&2; exit 3'\n"))

	d.Handle(t.Context(), Request{Name: "app"})
	waitFor(t, func() bool {
		runs := d.Handle(t.Context(), Request{Status: true}).Runs
		return len(runs) == 1 && runs[0].Stage == "build"
	})
	d.Handle(t.Context(), Request{Name: "app"})
	resp := d.Handle(t.Context(), Request{Status: true})
	if resp.Runs[0].Result != resultRunning || !slices.Equal(resp.Queued, []string{"app"}) {
		t.Fatalf("status during build = %+v, want a running run with app queued", resp)
	}

	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	d.wg.Wait()

	resp = d.Handle(t.Context(), Request{Status: true})
	if len(resp.Runs) != 2 || len(resp.Queued) != 0 {
		t.Fatalf("status after builds = %+v, want two runs and nothing queued", resp)
	}
	first := resp.Runs[1]
	if first.Result != resultFailed || first.Stage != "build" || first.Error != "exit status 3" || first.Trigger != triggerManual {
		t.Fatalf("first run = %+v, want a manual build failing with exit status 3", first)
	}
	output, err := os.ReadFile(first.Log)
	if err != nil || !strings.Contains(string(output), "compiling\nboom\n") {
		t.Fatalf("run log = %q, %v; want the command's stdout and stderr", output, err)
	}
}

func TestHistorySurvivesRestartAndIsBounded(t *testing.T) {
	dir := t.TempDir()
	h, err := openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	logs := make([]string, 0, maxRuns+1)
	for range maxRuns + 1 {
		run := Run{Project: "app", Result: resultRunning}
		_ = h.Start(&run).Close()
		logs = append(logs, run.Log)
		run.Result = resultSucceeded
		h.Update(run)
	}
	unfinished := Run{Project: "app", Result: resultRunning}
	_ = h.Start(&unfinished).Close()

	h, err = openHistory(dir)
	if err != nil {
		t.Fatal(err)
	}
	runs := h.Runs()
	if len(runs) != maxRuns || runs[0].ID != unfinished.ID || runs[0].Result != resultInterrupted {
		t.Fatalf("reloaded %d runs, newest %+v; want %d with the unfinished one interrupted", len(runs), runs[0], maxRuns)
	}
	if _, err := os.Stat(logs[0]); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("log of pruned run still exists: %v", err)
	}
}
