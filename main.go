// Command autobuild rebuilds local projects when git hooks report new commits.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/spf13/cobra"
)

// version is set by the release build.
var version = "dev"

func main() {
	if err := newRootCmd().Execute(); err != nil {
		os.Exit(1)
	}
}

func newRootCmd() *cobra.Command {
	var socket string
	root := &cobra.Command{
		Use:          "autobuild",
		Short:        "Rebuild projects when git hooks report new commits",
		Version:      version,
		SilenceUsage: true,
	}
	root.PersistentFlags().StringVar(&socket, "socket", "", "daemon socket (default $XDG_RUNTIME_DIR/autobuild.sock)")

	var configPath string
	daemon := &cobra.Command{
		Use:   "daemon",
		Short: "Run or manage the build daemon",
	}
	run := &cobra.Command{
		Use:   "run",
		Short: "Run the build daemon in the foreground",
		Args:  cobra.NoArgs,
		RunE: func(_ *cobra.Command, _ []string) error {
			sock, err := socketPath(socket)
			if err != nil {
				return err
			}
			if configPath == "" {
				dir, err := configDir()
				if err != nil {
					return err
				}
				configPath = filepath.Join(dir, "config.toml")
			}
			return runDaemon(configPath, sock)
		},
	}
	run.Flags().StringVarP(&configPath, "config", "c", "", "config file (default ~/.config/autobuild/config.toml)")

	daemon.AddCommand(run)
	daemon.AddCommand(newServiceCmds()...)

	notify := &cobra.Command{
		Use:   "notify",
		Short: "Report the current repository and branch to the daemon (for git hooks)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if os.Getenv(notifiedEnv) != "" {
				return nil
			}
			root, err := git("rev-parse", "--show-toplevel")
			if err != nil {
				return err
			}
			branch, err := git("branch", "--show-current")
			if err != nil {
				return err
			}
			_, err = send(cmd.Context(), socket, Request{Path: root, Branch: branch})
			return err
		},
	}

	var all bool
	rebuild := &cobra.Command{
		Use:   "build <name> | --all",
		Short: "Build a project now, regardless of branch, or every project not built at its current commit",
		Args:  cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if all == (len(args) == 1) {
				return errors.New("pass a project name or --all")
			}
			if !all {
				resp, err := send(cmd.Context(), socket, Request{Name: args[0]})
				if err != nil {
					return err
				}
				fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", args[0], resp.Status)
				return nil
			}
			resp, err := send(cmd.Context(), socket, Request{All: true})
			if err != nil {
				return err
			}
			for _, name := range slices.Sorted(maps.Keys(resp.Projects)) {
				fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", name, resp.Projects[name])
			}
			return nil
		},
	}
	rebuild.Flags().BoolVar(&all, "all", false, "build every project on its tracked branch that is not built at its current commit")

	var limit int
	var watch bool
	status := &cobra.Command{
		Use:   "status",
		Short: "Show what the daemon is building and its recent runs",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if watch {
				return watchStatus(cmd.Context(), cmd.OutOrStdout(), socket, limit)
			}
			resp, err := send(cmd.Context(), socket, Request{Status: true})
			if err != nil {
				return err
			}
			return printStatus(cmd.OutOrStdout(), resp, limit)
		},
	}
	status.Flags().IntVarP(&limit, "limit", "n", 10, "number of finished runs to show")
	status.Flags().BoolVar(&watch, "watch", false, "keep the status on screen and update it every second")

	detect := &cobra.Command{
		Use:   "detect",
		Short: "Suggest a config entry for the current repository",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			root, err := git("rev-parse", "--show-toplevel")
			if err != nil {
				return err
			}
			return suggestConfig(cmd.OutOrStdout(), root)
		},
	}

	var global bool
	hook := &cobra.Command{
		Use:   "hook",
		Short: "Add git hooks that notify the daemon to the current repository, or to all of them",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if global {
				dir, err := configDir()
				if err != nil {
					return err
				}
				return installGlobalHooks(cmd.OutOrStdout(), dir)
			}
			root, err := git("rev-parse", "--show-toplevel")
			if err != nil {
				return err
			}
			return installHooks(cmd.OutOrStdout(), root)
		},
	}
	hook.Flags().BoolVar(&global, "global", false, "set git's global core.hooksPath to hooks that notify the daemon, then run each repository's own")

	root.AddCommand(daemon, notify, rebuild, status, detect, hook)
	return root
}

func socketPath(flag string) (string, error) {
	if flag != "" {
		return flag, nil
	}
	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		return "", errors.New("XDG_RUNTIME_DIR is not set; pass --socket")
	}
	return filepath.Join(runtimeDir, "autobuild.sock"), nil
}

const configPollInterval = 2 * time.Second

func runDaemon(configPath, sock string) (err error) {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	// The SDK reads SENTRY_DSN itself and does nothing without it.
	if err := sentry.Init(sentry.ClientOptions{}); err != nil {
		slog.Warn("error reporting disabled", "err", err)
	}
	defer func() {
		if err != nil {
			sentry.CaptureException(err)
		}
		sentry.Flush(sentryFlushTimeout)
	}()
	defer reportPanic()

	// Read before loading, so an edit made in between is still picked up.
	loaded, err := os.ReadFile(configPath)
	if err != nil {
		return fmt.Errorf("reading config: %w", err)
	}
	cfg, err := LoadConfig(configPath)
	if err != nil {
		return err
	}
	stateDir, err := stateDir()
	if err != nil {
		return err
	}
	history, err := openHistory(stateDir)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// A previous daemon that was killed leaves its socket file behind.
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing stale socket: %w", err)
	}
	ln, err := new(net.ListenConfig).Listen(ctx, "unix", sock)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", sock, err)
	}

	slog.Info("daemon started", "socket", sock, "config", configPath, "state", stateDir, "projects", len(cfg.Projects))
	logProjects(cfg.Projects)
	daemon := NewDaemon(cfg, history)
	go func() {
		defer reportPanic()
		daemon.watchConfig(ctx, configPath, loaded, configPollInterval)
	}()
	if err := daemon.Serve(ctx, ln); err != nil {
		return err
	}
	slog.Info("daemon stopped")
	return nil
}

func configDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locating config: %w", err)
	}
	return filepath.Join(dir, "autobuild"), nil
}

func stateDir() (string, error) {
	if dir := os.Getenv("XDG_STATE_HOME"); dir != "" {
		return filepath.Join(dir, "autobuild"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locating state directory: %w", err)
	}
	return filepath.Join(home, ".local", "state", "autobuild"), nil
}

func send(ctx context.Context, socket string, req Request) (Response, error) {
	sock, err := socketPath(socket)
	if err != nil {
		return Response{}, err
	}
	conn, err := new(net.Dialer).DialContext(ctx, "unix", sock)
	if err != nil {
		return Response{}, fmt.Errorf("connecting to daemon (is it running?): %w", err)
	}
	defer conn.Close()

	if err := json.NewEncoder(conn).Encode(req); err != nil {
		return Response{}, fmt.Errorf("sending request: %w", err)
	}
	var resp Response
	if err := json.NewDecoder(conn).Decode(&resp); err != nil {
		return Response{}, fmt.Errorf("reading response: %w", err)
	}
	if resp.Error != "" {
		return Response{}, errors.New(resp.Error)
	}
	return resp, nil
}

func git(args ...string) (string, error) {
	return gitIn(".", args...)
}

func gitIn(dir string, args ...string) (string, error) {
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			err = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(exitErr.Stderr)))
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}
