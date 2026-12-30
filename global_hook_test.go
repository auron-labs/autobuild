package main

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeScripts writes executable shell scripts.
func writeScripts(t *testing.T, dir string, scripts map[string]string) {
	t.Helper()
	for name, body := range scripts {
		writeFiles(t, dir, map[string]string{name: "#!/bin/sh\n" + body + "\n"})
		if err := os.Chmod(filepath.Join(dir, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
}

// globalHookRepo returns a repository with the global hooks in effect, and the
// file that stand-ins for autobuild and git-lfs append their arguments to.
func globalHookRepo(t *testing.T) (dir, log string) {
	t.Helper()
	dir, bin := gitRepo(t), t.TempDir()
	log = filepath.Join(bin, "log")
	writeScripts(t, bin, map[string]string{
		"autobuild": `echo "autobuild-$1" >> ` + log,
		"git-lfs":   `echo "lfs-$1-$2" >> ` + log,
	})
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if err := installGlobalHooks(io.Discard, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	return dir, log
}

func commit(dir string) error {
	_, err := gitIn(dir, "-c", "user.name=t", "-c", "user.email=t@t", "commit", "--allow-empty", "-m", "next")
	return err
}

func TestGlobalHooksNotifyThenRunRepositoryHooks(t *testing.T) {
	dir, log := globalHookRepo(t)
	hooks := filepath.Join(dir, ".git", "hooks")
	writeScripts(t, hooks, map[string]string{
		"post-commit": `echo "repo-notified=$AUTOBUILD_NOTIFIED" >> ` + log,
		"commit-msg":  `echo "msg=$(cat "$1")" >> ` + log,
	})

	if err := commit(dir); err != nil {
		t.Fatal(err)
	}
	if got, want := lines(t, log), []string{"msg=next", "autobuild-notify", "repo-notified=1"}; !slices.Equal(got, want) {
		t.Fatalf("ran %q, want %q", got, want)
	}

	writeScripts(t, hooks, map[string]string{"pre-commit": "exit 1"})
	if err := commit(dir); err == nil {
		t.Fatal("a failing pre-commit hook in the repository did not stop the commit")
	}
}

func TestGlobalHooksRunLFSHooks(t *testing.T) {
	dir, log := globalHookRepo(t)
	remote := t.TempDir()
	if _, err := gitIn(remote, "init", "--bare"); err != nil {
		t.Fatal(err)
	}
	push := func(branch string) {
		t.Helper()
		if _, err := gitIn(dir, "push", remote, "main:"+branch); err != nil {
			t.Fatal(err)
		}
	}

	push("without-lfs")
	if got := lines(t, log); got != nil {
		t.Fatalf("ran %q in a repository that does not use LFS", got)
	}
	if err := os.Mkdir(filepath.Join(dir, ".git", "lfs"), 0o700); err != nil {
		t.Fatal(err)
	}
	push("with-lfs")
	if got, want := lines(t, log), []string{"lfs-pre-push-" + remote}; !slices.Equal(got, want) {
		t.Fatalf("ran %q, want %q", got, want)
	}
}

func TestInstallGlobalHooksKeepsExistingHooksPath(t *testing.T) {
	gitRepo(t)
	if _, err := gitIn("/", "config", "--global", "core.hooksPath", "/other/hooks"); err != nil {
		t.Fatal(err)
	}

	err := installGlobalHooks(io.Discard, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "/other/hooks") {
		t.Fatalf("installGlobalHooks error = %v, want one naming /other/hooks", err)
	}
	if got, err := hooksPathIn("/"); got != "/other/hooks" {
		t.Fatalf("core.hooksPath = %q, %v; want it unchanged", got, err)
	}
}

func TestInstallGlobalHooksWarnsAboutProjectsWithOwnHooksPath(t *testing.T) {
	husky, plain := gitRepo(t), gitRepo(t)
	if _, err := gitIn(husky, "config", "core.hooksPath", ".husky/_"); err != nil {
		t.Fatal(err)
	}
	configDir := t.TempDir()
	writeFiles(t, configDir, map[string]string{"config.toml": "[[project]]\nname='with-husky'\npath='" + husky + "'\ncommand='true'\n" +
		"[[project]]\nname='plain'\npath='" + plain + "'\ncommand='true'\n"})

	var out strings.Builder
	for range 2 { // Its own hooksPath from the first run is not a conflict.
		out.Reset()
		if err := installGlobalHooks(&out, configDir); err != nil {
			t.Fatal(err)
		}
	}
	if got := out.String(); strings.Count(got, "warning:") != 1 || !strings.Contains(got, "with-husky sets its own core.hooksPath (.husky/_)") {
		t.Fatalf("output = %q, want one warning, about with-husky", got)
	}
}

func TestNotifySkippedAfterGlobalHook(t *testing.T) {
	t.Chdir(gitRepo(t))
	notify := func() error {
		root := newRootCmd()
		root.SetArgs([]string{"notify", "--socket", filepath.Join(t.TempDir(), "none.sock")})
		root.SetErr(io.Discard)
		return root.Execute()
	}
	if err := notify(); err == nil {
		t.Fatal("notify did not try to reach the daemon")
	}
	t.Setenv("AUTOBUILD_NOTIFIED", "1")
	if err := notify(); err != nil {
		t.Fatalf("notify = %v, want it skipped", err)
	}
}
