package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func writeFiles(t *testing.T, dir string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestDetect(t *testing.T) {
	tests := []struct {
		name    string
		files   map[string]string
		command string // empty means nothing detected
		pre     []string
	}{
		{
			name:    "mise install task beats the language default",
			files:   map[string]string{"mise.toml": "[tasks.install]\nrun = 'go build -o ~/.local/bin/x .'\n[tasks.build]\nrun = 'go build'", "go.mod": "module x"},
			command: "mise run install",
		},
		{
			name:    "mise install that only fetches dependencies precedes build",
			files:   map[string]string{"mise.toml": "[tasks.install]\nrun = 'bun install'\n[tasks.build]\nrun = 'bun run build'"},
			command: "mise run build", pre: []string{"mise run install"},
		},
		{
			name:    "mise build that already depends on install",
			files:   map[string]string{"mise.toml": "[tasks.install]\nrun = ['cargo fetch --locked']\n[tasks.build]\ndepends = ['install']\nrun = 'cargo build'"},
			command: "mise run build",
		},
		{
			name:    "mise file task",
			files:   map[string]string{".mise/tasks/install": "#!/bin/sh", "go.mod": "module x"},
			command: "mise run install",
		},
		{
			name:    "make variable is not a target",
			files:   map[string]string{"Makefile": "install := 1\nbuild: deps\n\tcc x.c"},
			command: "make build",
		},
		{
			name:    "just recipe with a parameter",
			files:   map[string]string{"justfile": "install prefix='/usr':\n\tcp x {{prefix}}"},
			command: "just install",
		},
		{
			name:    "rust binary",
			files:   map[string]string{"Cargo.toml": "[package]\nname='x'", "src/main.rs": "", "Cargo.lock": ""},
			command: "cargo install --path . --locked",
		},
		{
			name:    "rust workspace",
			files:   map[string]string{"Cargo.toml": "[workspace]\nmembers=['a']"},
			command: "cargo build --release",
		},
		{
			name:    "node with a lockfile",
			files:   map[string]string{"package.json": `{"scripts":{"build":"vite build"}}`, "pnpm-lock.yaml": ""},
			command: "pnpm run build", pre: []string{"pnpm install --frozen-lockfile"},
		},
		{
			name:    "laravel installs both dependency sets",
			files:   map[string]string{"package.json": `{"scripts":{"build":"vite build"}}`, "package-lock.json": "{}", "composer.json": "{}"},
			command: "npm run build", pre: []string{"composer install", "npm ci"},
		},
		{
			name:    "python command line tool",
			files:   map[string]string{"pyproject.toml": "[project.scripts]\nx = 'x:main'"},
			command: "uv tool install --reinstall .",
		},
		{
			name:  "node without a build script",
			files: map[string]string{"package.json": `{"scripts":{"test":"vitest"}}`},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			writeFiles(t, dir, tc.files)
			found, err := detect(dir)
			if err != nil {
				t.Fatal(err)
			}
			var best detection
			if len(found) > 0 {
				best = found[0]
			}
			if best.command != tc.command || !slices.Equal(best.preBuild, tc.pre) {
				t.Fatalf("detect = %+v, want command %q after %q", found, tc.command, tc.pre)
			}
		})
	}
}

func TestSuggestedConfigLoads(t *testing.T) {
	dir := gitRepo(t)
	writeFiles(t, dir, map[string]string{"go.mod": "module x", "Makefile": "build:\n"})
	if _, err := gitIn(dir, "switch", "-c", "feature"); err != nil {
		t.Fatal(err)
	}
	if _, err := gitIn(dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main"); err != nil {
		t.Fatal(err)
	}

	var out strings.Builder
	if err := suggestConfig(&out, dir); err != nil {
		t.Fatal(err)
	}
	got := loadConfig(t, out.String()).Projects
	if len(got) != 1 || got[0].Path != dir || got[0].Command != "make build" || got[0].Branch != "main" {
		t.Fatalf("loaded %+v from:\n%s", got, out.String())
	}
	if !strings.Contains(out.String(), "# Also found go.mod: go install ./...") {
		t.Fatalf("alternative not listed:\n%s", out.String())
	}
}
