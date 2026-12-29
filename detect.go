package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

// detection is one way of building a repository, named by the file it was
// found in.
type detection struct {
	source   string
	preBuild []string
	command  string
}

// An install task that only runs these prepares a build rather than being one.
var dependencyFetch = regexp.MustCompile(`^((bun|npm|pnpm|yarn) (install|i|ci)( --(frozen-lockfile|immutable))?|cargo fetch( --locked)?|composer install|go mod download|uv sync)$`)

// suggestConfig writes a config entry for the repository at root. The output is
// valid TOML, so it can be appended to the config file.
func suggestConfig(w io.Writer, root string) error {
	found, err := detect(root)
	if err != nil {
		return err
	}
	if len(found) == 0 {
		return fmt.Errorf("no known build setup found in %s", root)
	}
	best := found[0]

	path := root
	if home, err := os.UserHomeDir(); err == nil {
		if rest, ok := strings.CutPrefix(root, home+string(filepath.Separator)); ok {
			path = "~/" + rest
		}
	}
	data, err := toml.Marshal(Config{Projects: []Project{{
		Name:     filepath.Base(root),
		Path:     path,
		Command:  best.command,
		Branch:   defaultBranch(root),
		PreBuild: best.preBuild,
	}}})
	if err != nil {
		return fmt.Errorf("encoding config: %w", err)
	}

	fmt.Fprintf(w, "# Detected from %s\n", best.source)
	for _, other := range found[1:] {
		fmt.Fprintf(w, "# Also found %s: %s\n", other.source, strings.Join(append(other.preBuild, other.command), " && "))
	}
	if _, err := w.Write(data); err != nil {
		return fmt.Errorf("writing suggestion: %w", err)
	}
	return nil
}

// defaultBranch prefers the remote's default, so that running detect from a
// feature branch does not track it. It is empty on a detached HEAD.
func defaultBranch(root string) string {
	if ref, err := gitIn(root, "symbolic-ref", "--short", "refs/remotes/origin/HEAD"); err == nil {
		return strings.TrimPrefix(ref, "origin/")
	}
	branch, err := gitIn(root, "branch", "--show-current")
	if err != nil {
		return ""
	}
	return branch
}

// detect returns the ways to build the repository, best first: the project's
// own task runner, then the conventions of each language.
func detect(root string) ([]detection, error) {
	var found []detection
	for _, detector := range []func(string) (*detection, error){
		detectMise,
		taskRunner("justfile", "just", `(?m)^@?%s([ \t][^:\n]*)?:([^=]|$)`),
		taskRunner("Makefile", "make", `(?m)^%s[ \t]*:([^=]|$)`),
		taskRunner("Taskfile.yml", "task", `(?m)^  %s:`),
		detectGo,
		detectCargo,
		detectNode,
		detectPython,
		detectComposer,
	} {
		d, err := detector(root)
		if err != nil {
			return nil, err
		}
		if d == nil {
			continue
		}
		covered := slices.ContainsFunc(found, func(f detection) bool { return slices.Contains(f.preBuild, d.command) })
		if !covered {
			found = append(found, *d)
		}
	}
	return found, nil
}

// read returns nil data, without an error, for a file that does not exist.
func read(root, name string) ([]byte, error) {
	data, err := os.ReadFile(filepath.Join(root, name))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return data, err
}

func exists(root, name string) bool {
	_, err := os.Stat(filepath.Join(root, name))
	return err == nil
}

type miseTask struct {
	run, depends []string
}

func detectMise(root string) (*detection, error) {
	tasks := map[string]miseTask{}
	source := ""
	for _, name := range []string{"mise.toml", ".mise.toml"} {
		data, err := read(root, name)
		if err != nil {
			return nil, err
		}
		if data == nil {
			continue
		}
		var config struct {
			Tasks map[string]any `toml:"tasks"`
		}
		if err := toml.Unmarshal(data, &config); err != nil {
			return nil, fmt.Errorf("parsing %s: %w", name, err)
		}
		for task, definition := range config.Tasks {
			if table, ok := definition.(map[string]any); ok {
				tasks[task] = miseTask{run: stringList(table["run"]), depends: stringList(table["depends"])}
			} else {
				tasks[task] = miseTask{run: stringList(definition)}
			}
			source = name
		}
	}
	for _, dir := range []string{"mise-tasks", ".mise/tasks"} {
		for _, task := range []string{"install", "build"} {
			if exists(root, filepath.Join(dir, task)) {
				tasks[task] = miseTask{}
				source = dir
			}
		}
	}

	install, hasInstall := tasks["install"]
	build, hasBuild := tasks["build"]
	fetchOnly := len(install.run) > 0 && !slices.ContainsFunc(install.run, func(command string) bool {
		return !dependencyFetch.MatchString(command)
	})
	switch {
	case hasInstall && !fetchOnly:
		return &detection{source: source, command: "mise run install"}, nil
	case hasBuild:
		d := &detection{source: source, command: "mise run build"}
		if hasInstall && !slices.Contains(build.depends, "install") {
			d.preBuild = []string{"mise run install"}
		}
		return d, nil
	}
	return nil, nil
}

// stringList accepts the string or array forms mise allows.
func stringList(value any) []string {
	switch v := value.(type) {
	case string:
		return []string{v}
	case []any:
		var list []string
		for _, item := range v {
			if s, ok := item.(string); ok {
				list = append(list, s)
			}
		}
		return list
	}
	return nil
}

// taskRunner detects an install, else build, target in a task runner's file.
func taskRunner(file, program, pattern string) func(string) (*detection, error) {
	return func(root string) (*detection, error) {
		data, err := read(root, file)
		if err != nil {
			return nil, err
		}
		for _, target := range []string{"install", "build"} {
			if regexp.MustCompile(fmt.Sprintf(pattern, target)).Match(data) {
				return &detection{source: file, command: program + " " + target}, nil
			}
		}
		return nil, nil
	}
}

func detectGo(root string) (*detection, error) {
	if !exists(root, "go.mod") {
		return nil, nil
	}
	return &detection{source: "go.mod", command: "go install ./..."}, nil
}

func detectCargo(root string) (*detection, error) {
	data, err := read(root, "Cargo.toml")
	if data == nil {
		return nil, err
	}
	var manifest struct {
		Package map[string]any `toml:"package"`
		Bin     []any          `toml:"bin"`
	}
	if err := toml.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parsing Cargo.toml: %w", err)
	}
	command := "cargo build --release"
	if manifest.Package != nil && (len(manifest.Bin) > 0 || exists(root, "src/main.rs")) {
		command = "cargo install --path ."
		if exists(root, "Cargo.lock") {
			command += " --locked"
		}
	}
	return &detection{source: "Cargo.toml", command: command}, nil
}

// detectNode also covers a PHP app with a front end, such as Laravel, which
// needs both sets of dependencies.
func detectNode(root string) (*detection, error) {
	data, err := read(root, "package.json")
	if data == nil {
		return nil, err
	}
	var manifest struct {
		PackageManager string            `json:"packageManager"`
		Scripts        map[string]string `json:"scripts"`
	}
	if err := json.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parsing package.json: %w", err)
	}
	if manifest.Scripts["build"] == "" {
		return nil, nil
	}

	manager, locked := "npm", false
	for _, lock := range []struct{ file, manager string }{
		{"bun.lock", "bun"}, {"bun.lockb", "bun"}, {"pnpm-lock.yaml", "pnpm"}, {"yarn.lock", "yarn"}, {"package-lock.json", "npm"},
	} {
		if exists(root, lock.file) {
			manager, locked = lock.manager, true
			break
		}
	}
	if name, _, _ := strings.Cut(manifest.PackageManager, "@"); name != "" {
		manager = name
	}

	install := manager + " install"
	switch {
	case locked && manager == "npm":
		install = "npm ci"
	case locked && (manager == "bun" || manager == "pnpm"):
		install += " --frozen-lockfile"
	}
	d := &detection{source: "package.json", preBuild: []string{install}, command: manager + " run build"}
	if exists(root, "composer.json") {
		d.preBuild = append([]string{"composer install"}, d.preBuild...)
	}
	return d, nil
}

func detectPython(root string) (*detection, error) {
	data, err := read(root, "pyproject.toml")
	if data == nil {
		return nil, err
	}
	var manifest struct {
		Project struct {
			Scripts map[string]any `toml:"scripts"`
		} `toml:"project"`
	}
	if err := toml.Unmarshal(data, &manifest); err != nil {
		return nil, fmt.Errorf("parsing pyproject.toml: %w", err)
	}
	switch {
	case len(manifest.Project.Scripts) > 0:
		return &detection{source: "pyproject.toml", command: "uv tool install --reinstall ."}, nil
	case exists(root, "uv.lock"):
		return &detection{source: "pyproject.toml", command: "uv sync"}, nil
	}
	return nil, nil
}

func detectComposer(root string) (*detection, error) {
	if !exists(root, "composer.json") {
		return nil, nil
	}
	return &detection{source: "composer.json", command: "composer install"}, nil
}
