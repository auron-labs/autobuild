package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
)

type Config struct {
	Projects []Project `toml:"project"`
	// LockPath is the lockfile beside the config file.
	LockPath string `toml:"-"`
}

type Project struct {
	Name string `toml:"name"`
	// Path is the repository root. It is resolved to a physical path on load so
	// it compares equal to `git rev-parse --show-toplevel`.
	Path    string `toml:"path"`
	Command string `toml:"command"`
	// Branch limits hook-triggered builds to this branch; empty means any.
	Branch    string   `toml:"branch,omitempty"`
	PreBuild  []string `toml:"pre_build,omitempty"`
	PostBuild []string `toml:"post_build,omitempty"`
}

func LoadConfig(path string) (*Config, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("opening config: %w", err)
	}
	defer f.Close()

	cfg := Config{LockPath: filepath.Join(filepath.Dir(path), "autobuild.lock")}
	if err := toml.NewDecoder(f).DisallowUnknownFields().Decode(&cfg); err != nil {
		var strict *toml.StrictMissingError
		if errors.As(err, &strict) {
			return nil, fmt.Errorf("parsing %s:\n%s", path, strict.String())
		}
		return nil, fmt.Errorf("parsing %s: %w", path, err)
	}
	if err := cfg.normalize(); err != nil {
		return nil, fmt.Errorf("invalid config %s: %w", path, err)
	}
	return &cfg, nil
}

func (c *Config) normalize() error {
	seen := map[string]bool{}
	for i := range c.Projects {
		p := &c.Projects[i]
		switch {
		case p.Name == "":
			return fmt.Errorf("project #%d: name is required", i+1)
		case seen[p.Name]:
			return fmt.Errorf("project %q: duplicate name", p.Name)
		case p.Path == "":
			return fmt.Errorf("project %q: path is required", p.Name)
		case p.Command == "":
			return fmt.Errorf("project %q: command is required", p.Name)
		}
		seen[p.Name] = true

		path, err := expandHome(p.Path)
		if err != nil {
			return fmt.Errorf("project %q: %w", p.Name, err)
		}
		if !filepath.IsAbs(path) {
			return fmt.Errorf("project %q: path %q must be absolute", p.Name, p.Path)
		}
		if p.Path, err = filepath.EvalSymlinks(path); err != nil {
			return fmt.Errorf("project %q: resolving path: %w", p.Name, err)
		}
	}
	return nil
}

func expandHome(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("expanding %q: %w", path, err)
	}
	return filepath.Join(home, path[1:]), nil
}
