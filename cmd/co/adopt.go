package main

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/Chris-Alexander-Pop/co/internal/stage"
	"github.com/Chris-Alexander-Pop/co/internal/ui"
)

func cmdCache(args []string) error {
	if len(args) != 1 || args[0] != "adopt" {
		return fmt.Errorf("usage: co cache adopt")
	}
	return cmdAdopt()
}

// cmdAdopt uploads the caches that are already on this machine and deletes them
// after each upload succeeds. A failed upload leaves that cache here.
func cmdAdopt() error {
	cfg, err := load()
	if err != nil {
		return err
	}
	wd, err := os.Getwd()
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(wd)
	if err != nil {
		return err
	}
	syncer := stage.Rsync{SSH: cfg.SSH, Container: cfg.Container}
	if err := syncer.Probe(); err != nil {
		return err
	}
	ui.Step("adopt cargo registry")
	if err := adoptLocked(syncer, "cargo", func() error { return pushCargo(syncer) }); err != nil {
		return err
	}
	ui.Step("adopt go cache")
	if err := adoptLocked(syncer, "go", func() error { return pushGo(syncer) }); err != nil {
		return err
	}
	target := filepath.Join(abs, "target")
	if _, err := os.Stat(target); err != nil {
		if os.IsNotExist(err) {
			ui.Info("no target/ in %s", abs)
			return nil
		}
		return err
	}
	ui.Step("adopt target")
	return adoptLocked(syncer, "target-"+mustTag(abs), func() error {
		return pushTarget(syncer, abs)
	})
}

func adoptLocked(syncer stage.Rsync, name string, fn func() error) error {
	unlock, err := syncer.Lock(name)
	if err != nil {
		return err
	}
	defer unlock()
	return fn()
}
