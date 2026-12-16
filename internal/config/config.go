package config

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Chris-Alexander-Pop/co/internal/stage"
	"gopkg.in/yaml.v3"
)

const (
	dirName  = "co"
	fileName = "config.yaml"
)

type Config struct {
	URL      string `yaml:"url"`
	Token    string `yaml:"token"`
	Fallback string `yaml:"fallback"`
	// PkgMode is where AUR builds run: local, compile, or cache.
	// Empty means compile. yay/pacman wrappers and `co aur` use it.
	PkgMode string `yaml:"pkg_mode"`
	Jobs    int    `yaml:"jobs"`
	// SSH is the host rsync uses to reach the builder. Empty means deploy.
	SSH string `yaml:"ssh"`
	// Container is the co-queue container on that host. Empty means deploy-co-1.
	Container string `yaml:"container"`
	// Mode is how cargo build/test and go build/test run: cloud, cache, or local.
	// Empty means cloud. stage and remote still load, as cache and cloud.
	Mode string `yaml:"mode"`
	// Check is how cargo check runs. Empty means cloud, so rust-analyzer does not refill target/.
	Check string `yaml:"check"`
}

func Path() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".config", dirName, fileName), nil
}

func Load() (*Config, error) {
	path, err := Path()
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var c Config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := c.normalize(); err != nil {
		return nil, err
	}
	if c.URL == "" || c.Token == "" {
		return nil, fmt.Errorf("%s needs url and token", path)
	}
	return &c, nil
}

func (c *Config) normalize() error {
	if c.Fallback == "" {
		c.Fallback = "local"
	}
	if c.Fallback != "local" && c.Fallback != "cancel" {
		return fmt.Errorf("fallback must be local or cancel, got %q", c.Fallback)
	}
	if c.PkgMode == "" {
		c.PkgMode = "compile"
	}
	switch c.PkgMode {
	case "local", "compile", "cache":
	default:
		return fmt.Errorf("pkg_mode must be local, compile, or cache, got %q", c.PkgMode)
	}
	if c.Jobs <= 0 {
		c.Jobs = 8
	}
	if c.SSH == "" {
		c.SSH = "deploy"
	}
	if c.Container == "" {
		c.Container = "deploy-co-1"
	}
	if c.Mode == "" {
		c.Mode = stage.Cloud
	}
	mode, err := stage.Canonical(c.Mode)
	if err != nil {
		return err
	}
	c.Mode = mode
	if c.Check == "" {
		c.Check = stage.Cloud
	}
	check, err := stage.Canonical(c.Check)
	if err != nil {
		return err
	}
	c.Check = check
	return nil
}
