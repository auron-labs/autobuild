# autobuild

A small daemon that rebuilds local projects when git hooks report new commits. Git hooks talk to it over a Unix socket.

## Install

```sh
go install .
```

## Configure

`~/.config/autobuild/config.toml`:

```toml
[[project]]
name = "nominal"
path = "~/Code/nominal"
branch = "main"                       # optional; empty tracks every branch
pre_build = ["mise run generate"]     # optional; a failure stops the build
command = "mise run install"          # runs with `sh -c` in the project directory
post_build = ["notify-send built"]    # optional; runs only after a successful build
```

Builds of one project never overlap. Commits that arrive during a build collapse into a single follow-up build. Failures, with the tail of the command output, are written to the daemon log (`journalctl --user -u autobuild`).

## Hooks

Add the same hook to each repository (`post-commit`, `post-merge`, and `post-checkout` cover commits, pulls, and branch switches):

```sh
#!/bin/sh
autobuild notify
```

`autobuild notify` reports the repository root and current branch. Repositories that are not in the config are ignored, so the hook can also live in a global `core.hooksPath`.

## Commands

| Command | Purpose |
| --- | --- |
| `autobuild daemon [-c config]` | Run the daemon |
| `autobuild notify` | Report the current repository to the daemon (for hooks) |
| `autobuild build <name>` | Build now, regardless of branch |
| `autobuild build --all` | Build every project on its tracked branch that is not built at its current commit |

The socket defaults to `$XDG_RUNTIME_DIR/autobuild.sock`; override with `--socket`.

## Lockfile

After each successful build the daemon records the project's commit in `autobuild.lock`, next to the config file. `autobuild build --all` uses it to skip projects already built at their checked-out commit, so it also brings a fresh machine up to date. Deleting the lockfile makes the next `--all` rebuild everything.

## systemd user service

`~/.config/systemd/user/autobuild.service`:

```ini
[Unit]
Description=autobuild daemon

[Service]
ExecStart=%h/go/bin/autobuild daemon
# User services do not inherit the shell PATH. Mise shims resolve the tool
# versions from each project's own mise.toml.
Environment=PATH=%h/.local/share/mise/shims:%h/.local/bin:/usr/local/bin:/usr/bin:/bin
Restart=on-failure

[Install]
WantedBy=default.target
```

```sh
systemctl --user enable --now autobuild
```
