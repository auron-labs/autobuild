package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/spf13/cobra"
)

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
		SilenceUsage: true,
	}
	root.PersistentFlags().StringVar(&socket, "socket", "", "daemon socket (default $XDG_RUNTIME_DIR/autobuild.sock)")

	var configPath string
	daemon := &cobra.Command{
		Use:   "daemon",
		Short: "Run the build daemon",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			sock, err := socketPath(socket)
			if err != nil {
				return err
			}
			if configPath == "" {
				dir, err := os.UserConfigDir()
				if err != nil {
					return fmt.Errorf("locating config: %w", err)
				}
				configPath = filepath.Join(dir, "autobuild", "config.toml")
			}
			return runDaemon(configPath, sock)
		},
	}
	daemon.Flags().StringVarP(&configPath, "config", "c", "", "config file (default ~/.config/autobuild/config.toml)")

	notify := &cobra.Command{
		Use:   "notify",
		Short: "Report the current repository and branch to the daemon (for git hooks)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			root, err := git("rev-parse", "--show-toplevel")
			if err != nil {
				return err
			}
			branch, err := git("branch", "--show-current")
			if err != nil {
				return err
			}
			_, err = send(socket, Request{Path: root, Branch: branch})
			return err
		},
	}

	rebuild := &cobra.Command{
		Use:   "build <name>",
		Short: "Build a project now, regardless of branch",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			resp, err := send(socket, Request{Name: args[0]})
			if err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s: %s\n", args[0], resp.Status)
			return nil
		},
	}

	root.AddCommand(daemon, notify, rebuild)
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

func runDaemon(configPath, sock string) error {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	cfg, err := LoadConfig(configPath)
	if err != nil {
		return err
	}

	// A previous daemon that was killed leaves its socket file behind.
	if err := os.Remove(sock); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("removing stale socket: %w", err)
	}
	ln, err := net.Listen("unix", sock)
	if err != nil {
		return fmt.Errorf("listening on %s: %w", sock, err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	slog.Info("daemon started", "socket", sock, "projects", len(cfg.Projects))
	return NewDaemon(cfg).Serve(ctx, ln)
}

func send(socket string, req Request) (Response, error) {
	sock, err := socketPath(socket)
	if err != nil {
		return Response{}, err
	}
	conn, err := net.Dial("unix", sock)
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
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}
