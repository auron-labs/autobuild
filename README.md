# autobuild

[![CI](https://github.com/auron-labs/autobuild/actions/workflows/ci.yml/badge.svg)](https://github.com/auron-labs/autobuild/actions/workflows/ci.yml)
[![Latest release](https://img.shields.io/github/v/release/auron-labs/autobuild)](https://github.com/auron-labs/autobuild/releases/latest)

autobuild keeps the tools you build from source up to date. Commit, pull, or
switch branches in a project, and it rebuilds that project in the background,
using whatever build command you give it.

It suits programs you work on and use every day: finish a change, commit it, and
the installed version catches up without you running the build yourself.

## Install

autobuild runs on Linux (x86-64 and ARM64) and needs Git. The background service
uses systemd.

Install it with [bin](https://github.com/aaronflorey/bin), which picks the right
release for your machine:

```sh
bin install github.com/auron-labs/autobuild
```

Or download the archive for your machine from the
[latest release](https://github.com/auron-labs/autobuild/releases/latest) and
put `autobuild` somewhere on your `PATH`, such as `~/.local/bin`.

## Get started

1. Go to a project you want rebuilt, and let autobuild suggest how to build it:

   ```sh
   cd ~/Code/my-tool
   mkdir -p ~/.config/autobuild
   autobuild detect >> ~/.config/autobuild/config.toml
   ```

2. Open `~/.config/autobuild/config.toml` and check the suggestion. It looks
   something like this:

   ```toml
   [[project]]
   name = 'my-tool'
   path = '~/Code/my-tool'
   command = 'mise run install'
   branch = 'main'
   ```

3. Start the background service. It also starts by itself when you next log in:

   ```sh
   autobuild daemon install
   ```

4. Still in the project, add the Git hooks that tell autobuild about new commits:

   ```sh
   autobuild hook
   ```

Now make a commit, and see what happened:

```sh
autobuild status
```

To add another project, repeat steps 1, 2, and 4. The service notices changes to
the config file within a few seconds, so there is nothing to restart.

### Set up the hooks once for every repository

Instead of repeating step 4 in each project, you can run this once:

```sh
autobuild hook --global
```

Every repository then tells autobuild about new commits and runs its own hooks
as before. autobuild still only builds the projects in your config file.

This uses Git's global `core.hooksPath` setting. If you already use that setting
for something else, autobuild leaves it alone and tells you. A repository that
sets its own `core.hooksPath`, as Husky does, ignores the global one, so
autobuild warns you about any project where you still need step 4.

To undo it, run `git config --global --unset core.hooksPath`.

## Configure your projects

Each project is a `[[project]]` entry in `~/.config/autobuild/config.toml`:

```toml
[[project]]
name = "my-tool"
path = "~/Code/my-tool"
branch = "main"
pre_build = ["mise run generate"]
command = "mise run install"
post_build = ["notify-send 'my-tool is ready'"]
```

| Setting | Required | What it does |
| --- | --- | --- |
| `name` | yes | What you call the project in commands such as `autobuild build my-tool`. Must be unique. |
| `path` | yes | The root of the repository. Starts with `/` or `~/`. |
| `command` | yes | The command that builds the project. |
| `branch` | no | Only rebuild for commits on this branch. Leave it out to rebuild on any branch. |
| `pre_build` | no | Commands to run first. If one fails, the build stops. |
| `post_build` | no | Commands to run after a successful build. |

Commands run in the project's directory with `sh`.

If you save a mistake in the config file, autobuild logs the problem and carries
on with the last version that worked.

`autobuild detect` recognises mise tasks, justfiles, Makefiles, Taskfiles, and
Go, Rust, Node.js, Python, and PHP projects. When it finds more than one way to
build a project, it suggests the best match and lists the others as comments.

## Build on demand

```sh
autobuild build my-tool   # build one project now, whatever branch it is on
autobuild build --all     # build every project that is out of date
```

`--all` skips projects that are already built at their current commit, and
projects that are on a branch you don't track. It is a quick way to catch up
after setting up a new machine.

Two builds of the same project never run at once. If you commit several times
during a build, autobuild builds once more when it finishes, with the latest
code.

## See what happened

`autobuild status` shows what is building now, followed by the latest builds,
how long they took, and which step failed. Add `-n 30` to see more, or
`--watch` to keep it on screen and update it every second until you press Ctrl+C.

The full output of the last 50 builds is kept in
`~/.local/state/autobuild/logs`, in a file named after the build's ID. Follow a
running build with:

```sh
tail -f ~/.local/state/autobuild/logs/42.log
```

## Manage the service

```sh
autobuild daemon status      # is it running?
autobuild daemon stop
autobuild daemon start
autobuild daemon uninstall   # stop it and remove the service
```

After updating autobuild, restart the service to use the new version:

```sh
systemctl --user restart autobuild
```

If you would rather not use systemd, `autobuild daemon run` runs autobuild in
the foreground. Stop it with Ctrl+C.

## Troubleshooting

**A commit didn't start a build.** Check that `autobuild daemon status` says the
service is running. Then look at what it did with the commit:

```sh
journalctl --user -u autobuild -e
```

- `repository not registered` means no project in the config file has this
  repository's path.
- `branch not tracked` means the commit was on a branch other than the project's
  `branch`.
- If there is nothing about the commit, run `autobuild hook` in the repository
  again. It is safe to repeat.

**A build works in the terminal but fails in autobuild.** The service doesn't
load your shell's configuration, so it may not find the same programs. It looks
in mise's shims, `~/.local/bin`, `/usr/local/bin`, `/usr/bin`, and `/bin`. To
add more places, run `systemctl --user edit autobuild`, set the full list, and
restart the service:

```ini
[Service]
Environment=PATH=%h/go/bin:%h/.cargo/bin:%h/.local/share/mise/shims:%h/.local/bin:/usr/local/bin:/usr/bin:/bin
```

**`autobuild hook` couldn't change a hook.** An existing hook that isn't a shell
script is left alone. Add `autobuild notify` to it yourself. A hook that isn't
executable is also left alone; make it executable with `chmod +x` if you want it
to run.

**Another tool won't install its Git hooks.** After `autobuild hook --global`,
some tools, such as pre-commit, refuse to install because `core.hooksPath` is
set. Hide the setting while you install, and the hooks will run as usual:

```sh
GIT_CONFIG_GLOBAL=/dev/null pre-commit install
```

Git LFS may say that a hook already exists. You can ignore that, because
autobuild's hooks run the Git LFS ones. Don't use `git lfs update --force`, which
overwrites them; if you did, run `autobuild hook --global` again.

**`connecting to daemon (is it running?)`** The service is stopped. Start it with
`autobuild daemon start`.

## More detail

- **Hooks.** `autobuild hook` sets up `post-commit`, `post-merge`, and
  `post-checkout`. If the repository uses [hk](https://hk.jdx.dev) and hk is
  installed, the hooks go in `hk.pkl`, which you can commit: they do nothing for
  people who don't have autobuild. Otherwise they are added to the repository's
  Git hooks, next to anything already there. `autobuild hook --global` writes its
  hooks to `~/.config/autobuild/hooks`. They run every kind of hook a repository
  has except `push-to-checkout`.
- **Files.** Next to the config file, `autobuild.lock` records the last commit
  built for each project. Delete it to make `autobuild build --all` rebuild
  everything. Build history is in `~/.local/state/autobuild`, or
  `$XDG_STATE_HOME/autobuild` if you set that.
- **Error reporting.** autobuild sends nothing anywhere by default. To report
  failed builds and errors in the service to your own
  [Sentry](https://sentry.io) project, run `systemctl --user edit autobuild`, add
  the lines below, and restart the service. Reports include the project's name
  but not the build's output.

  ```ini
  [Service]
  Environment=SENTRY_DSN=https://key@host/1
  ```

Run `autobuild --help`, or add `--help` to any command, for every option.

## Development

The tools and tasks are defined in `mise.toml`, so all you need is
[mise](https://mise.jdx.dev):

```sh
mise run setup     # download modules and install the Git hooks
mise run test
mise run check     # every lint and format check; `mise run fix` applies fixes
mise run build     # builds bin/autobuild
mise run install   # builds and installs to ~/.local/bin
```

Commits follow [Conventional Commits](https://www.conventionalcommits.org).
release-please keeps a release pull request open on `main`. Merging it publishes
the next version through
[release-actions](https://github.com/auron-labs/release-actions).

## License

[MIT](LICENSE)
