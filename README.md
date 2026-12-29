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

Builds of one project never overlap. Commits that arrive during a build collapse into a single follow-up build. See [Status and logs](#status-and-logs) for what each build did.

The daemon picks up changes to this file within a few seconds; no restart is needed. If an edit is invalid, it logs why and keeps the previous config. Running builds finish with the settings they started with.

`autobuild detect`, run inside a repository, prints a suggested entry based on its mise tasks, justfile, Makefile, Taskfile, or language manifest. Check it, then append it to the config:

```sh
autobuild detect >> ~/.config/autobuild/config.toml
```

## Hooks

Run this inside each repository:

```sh
autobuild hook
```

It makes `post-commit`, `post-merge`, and `post-checkout` run `autobuild notify`, covering commits, pulls, and branch switches. It is safe to run again.

- If the repository has an `hk.pkl` and `hk` is installed, the step is added there and `hk install` is run.
- Otherwise the git hook script is created, or the line is added to an existing shell script. This also applies to a hook that something other than hk already owns, and when `hk.pkl` cannot be edited automatically.

`autobuild notify` reports the repository root and current branch. Repositories that are not in the config are ignored, so the hook can also live in a global `core.hooksPath`.

## Commands

| Command | Purpose |
| --- | --- |
| `autobuild daemon run [-c config]` | Run the daemon in the foreground |
| `autobuild daemon install\|uninstall\|start\|stop\|status` | Manage the systemd user service |
| `autobuild hook` | Add the git hooks to the current repository |
| `autobuild notify` | Report the current repository to the daemon (for hooks) |
| `autobuild build <name>` | Build now, regardless of branch |
| `autobuild build --all` | Build every project on its tracked branch that is not built at its current commit |
| `autobuild detect` | Suggest a config entry for the current repository |
| `autobuild status [-n 10]` | Show what is building, what is queued, and recent runs |

The socket defaults to `$XDG_RUNTIME_DIR/autobuild.sock`; override with `--socket`.

## Status and logs

`autobuild status` shows each running build with its current step, then recent runs with their result, duration, and failed step. (`autobuild daemon status` shows the state of the systemd service.)

State lives in `$XDG_STATE_HOME/autobuild` (default `~/.local/state/autobuild`):

- `runs.json`: the last 50 runs.
- `logs/<ID>.log`: the full command output of each of those runs, written as the build runs, so `tail -f` follows it.

The daemon logs triggers, builds, steps, and failures (with the tail of the command output) to stderr; for the service, read them with `journalctl --user -u autobuild`.

### Sentry

Set `SENTRY_DSN` to report daemon errors and failed builds. Command output is not sent. For the service, run `systemctl --user edit autobuild`, add the following, then `systemctl --user restart autobuild`:

```ini
[Service]
Environment=SENTRY_DSN=https://key@host/1
```

## Lockfile

After each successful build the daemon records the project's commit in `autobuild.lock`, next to the config file. `autobuild build --all` uses it to skip projects already built at their checked-out commit, so it also brings a fresh machine up to date. Deleting the lockfile makes the next `--all` rebuild everything.

## systemd user service

```sh
autobuild daemon install     # writes ~/.config/systemd/user/autobuild.service, enables and starts it
autobuild daemon start
autobuild daemon stop
autobuild daemon status
autobuild daemon uninstall   # stops, disables, and removes the unit
```

The unit runs the binary that `install` was invoked from. After rebuilding with `go install .`, run `systemctl --user restart autobuild`.
