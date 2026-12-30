package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// hookNames cover commits, pulls, and branch switches.
var hookNames = []string{"post-commit", "post-merge", "post-checkout"}

const (
	notifyCommand = "autobuild notify"
	// The hook must not fail `git checkout` when the daemon is down.
	hookLine = notifyCommand + " || true"
	// For hooks that also have to work without autobuild: hk.pkl is usually
	// committed, and the global hooks run in every repository.
	optionalHookLine = "if command -v autobuild >/dev/null; then " + hookLine + "; fi"
)

var shellShebang = regexp.MustCompile(`^#!.*\b(sh|bash|zsh|dash)\b`)

// installHooks makes the repository at root report new commits, through hk when
// it manages the repository and through git hook scripts otherwise.
func installHooks(w io.Writer, root string) error {
	dir, err := gitIn(root, "rev-parse", "--git-path", "hooks")
	if err != nil {
		return err
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}

	done, err := installHkHooks(w, root, dir)
	if err != nil {
		return err
	}
	var failures []error
	for _, name := range hookNames {
		if slices.Contains(done, name) {
			fmt.Fprintf(w, "%s: runs %q through hk.pkl\n", name, notifyCommand)
			continue
		}
		path := filepath.Join(dir, name)
		if err := addToHookScript(path); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", name, err))
			continue
		}
		fmt.Fprintf(w, "%s: runs %q from %s\n", name, notifyCommand, path)
	}
	return errors.Join(failures...)
}

// addToHookScript creates the hook, or adds the notification to an existing
// shell script directly after its shebang, ahead of any exec or exit.
func addToHookScript(path string) error {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		return os.WriteFile(path, []byte("#!/bin/sh\n"+hookLine+"\n"), 0o755)
	}
	if err != nil {
		return err
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	// Git skips a hook that is not executable, and enabling it would also enable
	// whatever it already contains.
	if info.Mode()&0o111 == 0 {
		return fmt.Errorf("%s exists but is not executable", path)
	}
	if strings.Contains(string(data), notifyCommand) {
		return nil
	}
	shebang, rest, _ := strings.Cut(string(data), "\n")
	if !shellShebang.MatchString(shebang) {
		return fmt.Errorf("%s is not a shell script; add %q to it yourself", path, notifyCommand)
	}
	return os.WriteFile(path, []byte(shebang+"\n"+hookLine+"\n"+rest), info.Mode())
}

// installHkHooks adds the hooks to hk.pkl and returns the ones hk now runs.
// Where that is not possible it leaves hk.pkl untouched, says why, and returns
// none, so that plain hook scripts are used instead.
func installHkHooks(w io.Writer, root, hooksDir string) ([]string, error) {
	path := filepath.Join(root, "hk.pkl")
	original, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if _, err := exec.LookPath("hk"); err != nil {
		fmt.Fprintln(w, "hk.pkl found, but hk is not installed")
		return nil, nil //nolint:nilerr // The caller falls back to plain hook scripts.
	}

	// hk refuses to install over hooks it did not write, so those stay scripts.
	var candidates []string
	for _, name := range hookNames {
		script, err := os.ReadFile(filepath.Join(hooksDir, name))
		if errors.Is(err, fs.ErrNotExist) || (err == nil && strings.Contains(string(script), "hk run")) {
			candidates = append(candidates, name)
		} else if err != nil {
			return nil, err
		}
	}
	updated, added := addToHkConfig(string(original), candidates)
	if len(added) == 0 {
		if len(candidates) > 0 {
			fmt.Fprintln(w, "could not add to hk.pkl automatically")
		}
		return nil, nil
	}

	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(updated), info.Mode()); err != nil {
		return nil, err
	}
	install := []string{"install"}
	// Keep running hk through mise if the existing hooks do.
	if script, err := os.ReadFile(filepath.Join(hooksDir, "pre-commit")); err == nil && strings.Contains(string(script), "mise x") {
		install = append(install, "--mise")
	}
	for _, args := range [][]string{{"validate"}, install} {
		cmd := exec.Command("hk", args...)
		cmd.Dir = root
		out, err := cmd.CombinedOutput()
		if err == nil {
			continue
		}
		fmt.Fprintf(w, "hk %s failed, leaving hk.pkl unchanged: %v\n%s", args[0], err, out)
		if err := os.WriteFile(path, original, info.Mode()); err != nil {
			return nil, fmt.Errorf("restoring hk.pkl: %w", err)
		}
		return nil, nil
	}
	return added, nil
}

// addToHkConfig adds a notify step for each hook, and returns the new config
// with the hooks that have one. It only edits the conventional `pkl format`
// layout; a hook defined any other way is left out.
func addToHkConfig(config string, hooks []string) (string, []string) {
	opening := regexp.MustCompile(`(?m)^hooks[ \t]*\{[ \t]*\n`)
	if !opening.MatchString(config) {
		return config, nil
	}
	step := func(indent string) string {
		return indent + "[\"autobuild\"] {\n" + indent + "  check = \"" + optionalHookLine + "\"\n" + indent + "}\n"
	}
	insert := func(at int, text string) {
		config = config[:at] + text + config[at:]
	}

	var added []string
	var entries strings.Builder
	for _, name := range hooks {
		key := `["` + name + `"]`
		if !strings.Contains(config, key) {
			entries.WriteString("  " + key + " {\n    steps {\n" + step("      ") + "    }\n  }\n\n")
			added = append(added, name)
			continue
		}

		header := regexp.MustCompile(`(?m)^([ \t]*)` + regexp.QuoteMeta(key) + `[ \t]*\{[ \t]*\n`).FindStringSubmatchIndex(config)
		if header == nil {
			continue
		}
		indent, start := config[header[2]:header[3]], header[1]
		end := strings.Index(config[start:], "\n"+indent+"}")
		if end < 0 {
			continue
		}
		block := config[start : start+end+1]
		steps := regexp.MustCompile(`(?m)^[ \t]*steps[ \t]*\{[ \t]*\n`).FindStringIndex(block)
		switch {
		case strings.Contains(block, notifyCommand):
		case steps != nil:
			insert(start+steps[1], step(indent+"    "))
		case !strings.Contains(block, "steps"):
			insert(start, indent+"  steps {\n"+step(indent+"    ")+indent+"  }\n")
		default:
			continue
		}
		added = append(added, name)
	}
	insert(opening.FindStringIndex(config)[1], entries.String())
	return config, added
}
