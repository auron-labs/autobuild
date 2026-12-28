package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/spf13/cobra"
)

const serviceName = "autobuild"

// User services do not inherit the shell PATH. Mise shims resolve the tool
// versions from each project's own mise.toml.
const unitTemplate = `[Unit]
Description=autobuild daemon

[Service]
ExecStart=%s daemon run
Environment=PATH=%%h/.local/share/mise/shims:%%h/.local/bin:/usr/local/bin:/usr/bin:/bin
Restart=on-failure

[Install]
WantedBy=default.target
`

func unitPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("locating config dir: %w", err)
	}
	return filepath.Join(dir, "systemd", "user", serviceName+".service"), nil
}

// systemctl runs systemctl --user with the terminal attached. A non-zero exit
// from systemctl is passed through as this process's exit code, since it has
// already explained itself (and `status` uses the code to report state).
func systemctl(args ...string) error {
	cmd := exec.Command("systemctl", append([]string{"--user"}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		os.Exit(exitErr.ExitCode())
	}
	return err
}

func installService() error {
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("locating executable: %w", err)
	}
	path, err := unitPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(path, fmt.Appendf(nil, unitTemplate, exe), 0o644); err != nil {
		return fmt.Errorf("writing unit: %w", err)
	}
	if err := systemctl("daemon-reload"); err != nil {
		return err
	}
	return systemctl("enable", "--now", serviceName)
}

func uninstallService() error {
	path, err := unitPath()
	if err != nil {
		return err
	}
	if _, err := os.Stat(path); err != nil {
		return fmt.Errorf("service is not installed: %w", err)
	}
	if err := systemctl("disable", "--now", serviceName); err != nil {
		return err
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return systemctl("daemon-reload")
}

func newServiceCmds() []*cobra.Command {
	simple := func(use, short string, run func() error) *cobra.Command {
		return &cobra.Command{
			Use:   use,
			Short: short,
			Args:  cobra.NoArgs,
			RunE:  func(*cobra.Command, []string) error { return run() },
		}
	}
	ctl := func(verb string) func() error {
		return func() error { return systemctl(verb, serviceName) }
	}
	return []*cobra.Command{
		simple("install", "Install the systemd user service and start it", installService),
		simple("uninstall", "Stop and remove the systemd user service", uninstallService),
		simple("start", "Start the service", ctl("start")),
		simple("stop", "Stop the service", ctl("stop")),
		simple("status", "Show the service status", ctl("status")),
	}
}
