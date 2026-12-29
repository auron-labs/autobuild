package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestInstallHooksWritesAndExtendsScripts(t *testing.T) {
	dir := gitRepo(t)
	hooks := filepath.Join(dir, ".git", "hooks")
	existing := filepath.Join(hooks, "post-merge")
	writeFiles(t, hooks, map[string]string{"post-merge": "#!/usr/bin/env bash\necho merged\nexit 0\n"})
	if err := os.Chmod(existing, 0o755); err != nil {
		t.Fatal(err)
	}

	for range 2 {
		if err := installHooks(io.Discard, dir); err != nil {
			t.Fatal(err)
		}
	}

	for path, want := range map[string]string{
		filepath.Join(hooks, "post-commit"): "#!/bin/sh\nautobuild notify || true\n",
		existing:                            "#!/usr/bin/env bash\nautobuild notify || true\necho merged\nexit 0\n",
	} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", path, got, err, want)
		}
		if info, err := os.Stat(path); err != nil || info.Mode()&0o100 == 0 {
			t.Fatalf("%s is not executable: %v", path, err)
		}
	}
}

func TestInstallHooksLeavesNonShellHookAlone(t *testing.T) {
	dir := gitRepo(t)
	path := filepath.Join(dir, ".git", "hooks", "post-commit")
	const script = "#!/usr/bin/env python3\nprint()\n"
	writeFiles(t, dir, map[string]string{".git/hooks/post-commit": script})
	if err := os.Chmod(path, 0o755); err != nil {
		t.Fatal(err)
	}

	err := installHooks(io.Discard, dir)
	if err == nil || !strings.Contains(err.Error(), "not a shell script") {
		t.Fatalf("installHooks error = %v, want not a shell script", err)
	}
	if got, _ := os.ReadFile(path); string(got) != script {
		t.Fatalf("hook was modified: %q", got)
	}
	if _, err := os.Stat(filepath.Join(dir, ".git", "hooks", "post-merge")); err != nil {
		t.Fatalf("other hooks were not installed: %v", err)
	}
}

func TestAddToHkConfig(t *testing.T) {
	tests := []struct {
		name, config string
		added        []string
		steps        int // autobuild steps afterwards
	}{
		{"new hook", "hooks {\n  [\"pre-commit\"] {\n    steps = linters\n  }\n}\n", []string{"post-commit"}, 1},
		{"existing steps block", "hooks {\n  [\"post-commit\"] {\n    steps {\n      [\"x\"] {\n        check = \"x\"\n      }\n    }\n  }\n}\n", []string{"post-commit"}, 1},
		{"hook without steps", "hooks {\n  [\"post-commit\"] {\n    fail_fast = false\n  }\n}\n", []string{"post-commit"}, 1},
		{"assigned steps cannot be extended", "hooks {\n  [\"post-commit\"] {\n    steps = linters\n  }\n}\n", nil, 0},
		{"no hooks block", "amends \"x\"\n", nil, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, added := addToHkConfig(tc.config, []string{"post-commit"})
			if !slices.Equal(added, tc.added) || strings.Count(got, `["autobuild"]`) != tc.steps {
				t.Fatalf("added = %v, config:\n%s", added, got)
			}
			again, _ := addToHkConfig(got, []string{"post-commit"})
			if again != got {
				t.Fatalf("second run changed the config:\n%s", again)
			}
		})
	}
}

func TestConfigReload(t *testing.T) {
	dir := gitRepo(t)
	path := filepath.Join(t.TempDir(), "config.toml")
	config := func(name string) string {
		return "[[project]]\nname='" + name + "'\npath='" + dir + "'\ncommand='true'\n"
	}
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(config("old"))
	cfg, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	d := newDaemon(t, cfg)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go d.watchConfig(ctx, path, []byte(config("old")), 5*time.Millisecond)

	known := func(name string) bool { _, found := d.find(Request{Name: name}); return found }

	write("not toml [")
	time.Sleep(50 * time.Millisecond)
	if !known("old") {
		t.Fatal("invalid config replaced the loaded one")
	}
	write(config("new"))
	waitFor(t, func() bool { return known("new") && !known("old") })
}
