package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"

	"github.com/Chris-Alexander-Pop/co/internal/client"
	"github.com/Chris-Alexander-Pop/co/internal/config"
	"github.com/Chris-Alexander-Pop/co/internal/deps"
	"github.com/Chris-Alexander-Pop/co/internal/stage"
	"github.com/Chris-Alexander-Pop/co/internal/ui"
)

func cmdExec(args []string) error {
	if len(args) < 1 {
		return fmt.Errorf("usage: co exec cargo|go [args...]")
	}
	tool := args[0]
	toolArgs := args[1:]
	cfg, err := load()
	if err != nil {
		return err
	}
	action, err := stage.Decide(tool, toolArgs, cfg.Mode, cfg.Check, execMode())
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
	switch action {
	case stage.Pass:
		return runReal(abs, tool, toolArgs)
	case stage.Local:
		err := runReal(abs, tool, toolArgs)
		return errors.Join(err, discardCaches(abs, tool))
	case stage.Cloud:
		return runRemote(cfg, abs, tool, toolArgs)
	case stage.Cache:
		return runStaged(cfg, abs, tool, toolArgs)
	default:
		return fmt.Errorf("unknown mode %q", action)
	}
}

// execMode is CO, then CO_MODE. CO=local compiles here and deletes the cache.
// CO=cache syncs it. CO=cloud, and an empty value, use the config.
func execMode() string {
	if v := os.Getenv("CO"); v != "" {
		return v
	}
	return os.Getenv("CO_MODE")
}

func runReal(wd, tool string, args []string) error {
	bin, args, err := realTool(tool, args)
	if err != nil {
		return err
	}
	env := prependDir(os.Environ(), filepath.Dir(bin))
	return runArgv(wd, append([]string{bin}, args...), env)
}

// realTool resolves the compiler. A leading +toolchain is rustup's selector,
// so it is applied here and not passed through to the compiler binary.
func realTool(tool string, args []string) (string, []string, error) {
	if tool != "cargo" {
		bin, err := stage.Lookup(tool)
		return bin, args, err
	}
	toolchain, rest := splitPlus(args)
	bin, err := stage.CargoBinary(toolchain)
	if err != nil {
		bin, err = stage.Lookup(tool)
		if err != nil {
			return "", nil, err
		}
	}
	return bin, rest, nil
}

func splitPlus(args []string) (string, []string) {
	if len(args) == 0 || !strings.HasPrefix(args[0], "+") || strings.Contains(args[0][1:], "/") {
		return "", args
	}
	return args[0][1:], args[1:]
}

func prependDir(env []string, dir string) []string {
	out := make([]string, 0, len(env)+1)
	found := false
	for _, e := range env {
		k, v, ok := strings.Cut(e, "=")
		if ok && k == "PATH" {
			out = append(out, "PATH="+dir+string(os.PathListSeparator)+v)
			found = true
			continue
		}
		out = append(out, e)
	}
	if !found {
		out = append(out, "PATH="+dir)
	}
	return out
}

func runRemote(cfg *config.Config, wd, tool string, args []string) error {
	cli := client.New(cfg.URL, cfg.Token)
	if err := cli.Healthy(); err != nil {
		ui.Info("builder unreachable, compiling here")
		return runReal(wd, tool, args)
	}
	ui.Step("remote %s", tool)
	return runOnBuilder(cli, cfg, wd, append([]string{tool}, args...), stage.ProjectKey(wd), false)
}

func runStaged(cfg *config.Config, wd, tool string, args []string) error {
	syncer := stage.Rsync{SSH: cfg.SSH, Container: cfg.Container}
	if err := syncer.Probe(); err != nil {
		ui.Info("builder unreachable, compiling here")
		return runReal(wd, tool, args)
	}
	unlock, err := lockAll(syncer, lockNames(tool, wd)...)
	if err != nil {
		ui.Info("cache lock failed, compiling here and keeping the local cache")
		return runReal(wd, tool, args)
	}
	defer unlock()
	skipTarget := false
	if err := pullCaches(syncer, wd, tool, &skipTarget); err != nil {
		ui.Info("cache pull failed, compiling here and keeping the local cache")
		unlock()
		return runReal(wd, tool, args)
	}
	runErr := runReal(wd, tool, args)
	pubErr := pushCaches(syncer, wd, tool, skipTarget)
	return errors.Join(runErr, pubErr)
}

func lockNames(tool, wd string) []string {
	switch tool {
	case "cargo":
		return []string{"cargo", "target-" + mustTag(wd)}
	case "go":
		return []string{"go"}
	default:
		return nil
	}
}

func mustTag(wd string) string {
	id, rustc, err := targetIdentity(wd)
	if err != nil {
		return "unknown"
	}
	return stage.TargetTag(id, wd, rustc)
}

func targetIdentity(wd string) (machine, rustc string, err error) {
	machine, err = stage.MachineID()
	if err != nil {
		return "", "", err
	}
	rustc, err = stage.RustcVersion()
	if err != nil {
		return "", "", err
	}
	return machine, rustc, nil
}

func lockAll(syncer stage.Rsync, names ...string) (func(), error) {
	var held []func()
	var once sync.Once
	unlock := func() {
		once.Do(func() {
			for i := len(held) - 1; i >= 0; i-- {
				held[i]()
			}
		})
	}
	for _, name := range names {
		u, err := syncer.Lock(name)
		if err != nil {
			unlock()
			return nil, err
		}
		held = append(held, u)
	}
	return unlock, nil
}

func pullCaches(syncer stage.Rsync, wd, tool string, skipTarget *bool) error {
	switch tool {
	case "cargo":
		if err := pullCargo(syncer); err != nil {
			return err
		}
		return pullTarget(syncer, wd, skipTarget)
	case "go":
		return pullGo(syncer)
	default:
		return fmt.Errorf("no cache for %s", tool)
	}
}

// discardCaches removes the local compile cache after CO=local. Nothing is uploaded.
func discardCaches(wd, tool string) error {
	switch tool {
	case "cargo":
		home, err := cargoHome()
		if err != nil {
			return err
		}
		if err := stage.RemoveTree(filepath.Join(home, "registry")); err != nil {
			return err
		}
		if err := stage.RemoveTree(filepath.Join(home, "git")); err != nil {
			return err
		}
		return stage.PruneTarget(filepath.Join(wd, "target"))
	case "go":
		cache, mod := goCacheDirs()
		if err := stage.RemoveTree(cache); err != nil {
			return err
		}
		return stage.RemoveTree(mod)
	default:
		return nil
	}
}

func pushCaches(syncer stage.Rsync, wd, tool string, skipTarget bool) error {
	switch tool {
	case "cargo":
		if err := pushCargo(syncer); err != nil {
			return err
		}
		if skipTarget {
			ui.Info("target snapshot is for a different machine, leaving the local target in place")
			return nil
		}
		return pushTarget(syncer, wd)
	case "go":
		return pushGo(syncer)
	default:
		return nil
	}
}

func pullCargo(syncer stage.Rsync) error {
	home, err := cargoHome()
	if err != nil {
		return err
	}
	if err := syncer.Pull("pull cargo registry", filepath.Join(deps.CargoHome, "registry"), filepath.Join(home, "registry")); err != nil {
		return err
	}
	return syncer.Pull("pull cargo git", filepath.Join(deps.CargoHome, "git"), filepath.Join(home, "git"))
}

func pushCargo(syncer stage.Rsync) error {
	home, err := cargoHome()
	if err != nil {
		return err
	}
	if err := stage.Publish(
		func() error {
			return syncer.Push("push cargo registry", filepath.Join(home, "registry"), filepath.Join(deps.CargoHome, "registry"))
		},
		func() error { return stage.RemoveTree(filepath.Join(home, "registry")) },
	); err != nil {
		return err
	}
	return stage.Publish(
		func() error {
			return syncer.Push("push cargo git", filepath.Join(home, "git"), filepath.Join(deps.CargoHome, "git"))
		},
		func() error { return stage.RemoveTree(filepath.Join(home, "git")) },
	)
}

func pullTarget(syncer stage.Rsync, wd string, skip *bool) error {
	id, rustc, err := targetIdentity(wd)
	if err != nil {
		return err
	}
	tag := stage.TargetTag(id, wd, rustc)
	want := stage.TagText(id, wd, rustc)
	got, err := syncer.Read(deps.TargetTagFile(tag))
	if err == nil && string(got) != want {
		ui.Info("target snapshot tag does not match this machine")
		*skip = true
		return nil
	}
	return syncer.Pull("pull target", deps.TargetSnap(tag), filepath.Join(wd, "target"))
}

func pushTarget(syncer stage.Rsync, wd string) error {
	id, rustc, err := targetIdentity(wd)
	if err != nil {
		return err
	}
	tag := stage.TargetTag(id, wd, rustc)
	local := filepath.Join(wd, "target")
	if _, err := os.Stat(local); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if err := syncer.Write(deps.TargetTagFile(tag), []byte(stage.TagText(id, wd, rustc))); err != nil {
		return err
	}
	return stage.Publish(
		func() error { return syncer.Push("push target", local, deps.TargetSnap(tag)) },
		func() error { return stage.PruneTarget(local) },
	)
}

func pullGo(syncer stage.Rsync) error {
	cache, mod := goCacheDirs()
	if err := syncer.Pull("pull go cache", deps.GoCache, cache); err != nil {
		return err
	}
	return syncer.Pull("pull go modules", deps.GoModCache, mod)
}

func pushGo(syncer stage.Rsync) error {
	cache, mod := goCacheDirs()
	if err := stage.Publish(
		func() error { return syncer.Push("push go cache", cache, deps.GoCache) },
		func() error { return stage.RemoveTree(cache) },
	); err != nil {
		return err
	}
	return stage.Publish(
		func() error { return syncer.Push("push go modules", mod, deps.GoModCache) },
		func() error { return stage.RemoveTree(mod) },
	)
}

func cargoHome() (string, error) {
	if v := os.Getenv("CARGO_HOME"); v != "" {
		return v, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".cargo"), nil
}

func goCacheDirs() (cache, mod string) {
	cache = goEnv("GOCACHE")
	mod = goEnv("GOMODCACHE")
	home, _ := os.UserHomeDir()
	if cache == "" {
		base := os.Getenv("XDG_CACHE_HOME")
		if base == "" {
			base = filepath.Join(home, ".cache")
		}
		cache = filepath.Join(base, "go-build")
	}
	if mod == "" {
		mod = filepath.Join(home, "go", "pkg", "mod")
	}
	return cache, mod
}

func goEnv(key string) string {
	bin, err := stage.Lookup("go")
	if err != nil {
		return ""
	}
	out, err := exec.Command(bin, "env", key).Output()
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(out))
	if s == "off" {
		return ""
	}
	return s
}
