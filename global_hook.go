package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// notifiedEnv tells `autobuild notify` in a repository's own hook that the
// global hook has already reported the same event, which would build it twice.
const notifiedEnv = "AUTOBUILD_NOTIFIED"

// forwardedHooks is every hook Git looks up in core.hooksPath, because setting
// that makes Git ignore the ones in the repository. push-to-checkout is left
// out: its mere presence replaces Git's own handling of such a push.
var forwardedHooks = []string{
	"applypatch-msg", "pre-applypatch", "post-applypatch",
	"pre-commit", "pre-merge-commit", "prepare-commit-msg", "commit-msg", "post-commit",
	"pre-rebase", "post-checkout", "post-merge", "post-rewrite", "pre-push",
	"pre-receive", "update", "proc-receive", "post-receive", "post-update",
	"reference-transaction", "post-index-change", "pre-auto-gc", "sendemail-validate",
	"p4-changelist", "p4-prepare-changelist", "p4-post-changelist", "p4-pre-submit",
}

// lfsHooks are the ones Git LFS installs in repositories that use it.
var lfsHooks = []string{"pre-push", "post-checkout", "post-commit", "post-merge"}

// installGlobalHooks points Git's global core.hooksPath at hooks that notify the
// daemon and then run the repository's own. It leaves a core.hooksPath that is
// already in use alone, and warns about projects the global one does not reach.
func installGlobalHooks(w io.Writer, configDir string) error {
	dir := filepath.Join(configDir, "hooks")
	// Read outside any repository, so that a repository's own setting is not
	// mistaken for a global one.
	current, err := hooksPathIn("/")
	if err != nil {
		return err
	}
	if current != "" && current != dir {
		return fmt.Errorf("core.hooksPath is already set to %s, and replacing it would disable the hooks there; "+
			"unset it and try again, or run `autobuild hook` in a repository to add to those hooks instead", current)
	}

	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, name := range forwardedHooks {
		if err := writeFileAtomic(filepath.Join(dir, name), []byte(globalHookScript(name)), 0o755); err != nil {
			return err
		}
	}
	if _, err := gitIn("/", "config", "--global", "core.hooksPath", dir); err != nil {
		return err
	}
	fmt.Fprintf(w, "every repository: runs %q, then its own hooks, from %s\n", notifyCommand, dir)

	cfg, err := LoadConfig(filepath.Join(configDir, "config.toml"))
	if err != nil {
		fmt.Fprintf(w, "warning: could not check whether your projects set their own core.hooksPath: %v\n", err)
		return nil
	}
	for _, p := range cfg.Projects {
		path, err := hooksPathIn(p.Path)
		if err != nil {
			fmt.Fprintf(w, "warning: %s: could not check core.hooksPath: %v\n", p.Name, err)
		} else if path != dir {
			fmt.Fprintf(w, "warning: %s sets its own core.hooksPath (%s), so the global hooks do not run there; run `autobuild hook` in %s\n", p.Name, path, p.Path)
		}
	}
	return nil
}

// hooksPathIn returns the core.hooksPath that applies in dir, or "" if none does.
func hooksPathIn(dir string) (string, error) {
	return gitIn(dir, "config", "--get", "--type=path", "--default", "", "core.hooksPath")
}

func globalHookScript(name string) string {
	var script strings.Builder
	script.WriteString("#!/bin/sh\n# Written by `autobuild hook --global`, which overwrites any changes.\n")
	if slices.Contains(hookNames, name) {
		script.WriteString(optionalHookLine + "\nexport " + notifiedEnv + "=1\n")
	}
	// `git rev-parse --git-path hooks` would return this directory. There is no
	// repository yet when `git init` triggers reference-transaction.
	script.WriteString("dir=$(git rev-parse --git-common-dir 2>/dev/null) || exit 0\n" +
		"hook=$dir/hooks/" + name + "\n" +
		"[ -x \"$hook\" ] && exec \"$hook\" \"$@\"\n")
	if slices.Contains(lfsHooks, name) {
		script.WriteString("# Git LFS cannot install its hooks while core.hooksPath is set. Without them, a\n" +
			"# push leaves out the LFS objects.\n" +
			"[ -d \"$dir/lfs\" ] && exec git lfs " + name + " \"$@\"\n")
	}
	script.WriteString("exit 0\n")
	return script.String()
}
