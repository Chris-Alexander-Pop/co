package main

import (
	"fmt"
	"strings"

	"github.com/Chris-Alexander-Pop/co/internal/config"
	"github.com/Chris-Alexander-Pop/co/internal/ui"
)

const (
	modeLocal   = "local"
	modeCompile = "compile"
	modeCache   = "cache"
)

// resolvePkgMode picks where AUR work runs. A flag overrides config.
// compile builds on the queue. cache builds here and uploads the seed.
// local leaves the work on this machine.
func resolvePkgMode(flag, configured string) (string, error) {
	mode, err := canonicalMode(flag)
	if err != nil {
		return "", err
	}
	if mode == "" {
		mode, err = canonicalMode(configured)
		if err != nil {
			return "", err
		}
	}
	if mode == "" {
		mode = modeCompile
	}
	return mode, nil
}

func canonicalMode(mode string) (string, error) {
	switch mode {
	case "", modeLocal, modeCompile, modeCache:
		return mode, nil
	case "compilation", "compilation-offload":
		return modeCompile, nil
	case "cache-offload":
		return modeCache, nil
	default:
		return "", fmt.Errorf("mode must be local, compile, or cache, got %q", mode)
	}
}

type aurOpts struct {
	Mode     string
	Fallback string
	Ignore   []string
	Rest     []string
}

func parseAurFlags(args []string) (aurOpts, error) {
	var opt aurOpts
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--mode" || a == "--fallback" || a == "--ignore":
			if i+1 >= len(args) {
				return aurOpts{}, fmt.Errorf("%s needs a value", a)
			}
			i++
			if err := opt.set(a, args[i]); err != nil {
				return aurOpts{}, err
			}
		case strings.HasPrefix(a, "--mode="), strings.HasPrefix(a, "--fallback="), strings.HasPrefix(a, "--ignore="):
			key, val, _ := strings.Cut(a, "=")
			if err := opt.set(key, val); err != nil {
				return aurOpts{}, err
			}
		default:
			opt.Rest = append(opt.Rest, a)
		}
	}
	if _, err := canonicalMode(opt.Mode); err != nil {
		return aurOpts{}, err
	}
	if opt.Fallback != "" {
		if _, err := canonicalFallback(opt.Fallback); err != nil {
			return aurOpts{}, err
		}
	}
	return opt, nil
}

func (opt *aurOpts) set(key, val string) error {
	switch key {
	case "--mode":
		opt.Mode = val
	case "--fallback":
		opt.Fallback = val
	case "--ignore":
		opt.Ignore = append(opt.Ignore, splitList(val)...)
	default:
		return fmt.Errorf("unknown flag %q", key)
	}
	return nil
}

func canonicalFallback(mode string) (string, error) {
	switch mode {
	case "local", "cancel":
		return mode, nil
	default:
		return "", fmt.Errorf("fallback must be local or cancel, got %q", mode)
	}
}

func splitList(val string) []string {
	var out []string
	for _, part := range strings.Split(val, ",") {
		part = strings.TrimSpace(part)
		if part != "" {
			out = append(out, part)
		}
	}
	return out
}

// invocation is the part of a yay or pacman command co will route.
// pass means the real binary runs unchanged.
type invocation struct {
	Kind    string // pass, upgrade, install
	AurOnly bool
	Ignore  []string
	Names   []string
}

func classifyInvocation(tool string, args []string) invocation {
	inv := invocation{Kind: "pass"}
	if tool != "yay" && tool != "pacman" {
		return inv
	}
	op := rune(0)
	sysupgrade := false
	opaque := false
	var names []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			names = append(names, args[i+1:]...)
			break
		}
		if a == "--noconfirm" || a == "--needed" || a == "--repo" {
			if a == "--repo" {
				opaque = true
			}
			continue
		}
		if a == "--aur" {
			inv.AurOnly = true
			continue
		}
		if a == "--help" || a == "--version" || a == "--show" || a == "--getpkgbuild" || a == "--print" || a == "--stats" {
			opaque = true
			continue
		}
		if key, ok := valueFlag(a); ok {
			if key == "--ignore" {
				val := strings.TrimPrefix(a, "--ignore=")
				if val == a {
					if i+1 >= len(args) {
						opaque = true
						break
					}
					i++
					val = args[i]
				}
				inv.Ignore = append(inv.Ignore, splitList(val)...)
				continue
			}
			if !strings.Contains(a, "=") {
				if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
					i++
				}
			}
			continue
		}
		if strings.HasPrefix(a, "--") {
			opaque = true
			continue
		}
		if strings.HasPrefix(a, "-") && len(a) > 1 {
			for _, c := range a[1:] {
				switch c {
				case 'S':
					op = 'S'
				case 'Q', 'R', 'U', 'D', 'F', 'T', 'V', 'h', 'Y', 'P', 'G':
					opaque = true
				case 'y':
					// refresh
				case 'u':
					sysupgrade = true
				case 'a':
					if tool == "yay" {
						inv.AurOnly = true
					} else {
						opaque = true
					}
				default:
					opaque = true
				}
			}
			continue
		}
		names = append(names, a)
	}
	inv.Names = names
	if opaque {
		return inv
	}
	switch {
	case op == 'S' && len(names) == 0 && (sysupgrade || inv.AurOnly):
		inv.Kind = "upgrade"
	case tool == "yay" && op == 'S' && len(names) > 0 && !sysupgrade:
		inv.Kind = "install"
	case tool == "yay" && op == 0 && len(names) > 0 && len(args) == len(names):
		inv.Kind = "install"
	case tool == "yay" && op == 0 && len(names) == 0:
		inv.Kind = "upgrade"
	case tool == "pacman" && op == 'S' && len(names) == 0 && sysupgrade:
		inv.Kind = "upgrade"
	}
	if tool == "pacman" && inv.Kind == "install" {
		inv.Kind = "pass"
	}
	return inv
}

// valueFlag reports long options that take a separate argument.
func valueFlag(a string) (string, bool) {
	keys := []string{
		"--ignore", "--overwrite", "--config", "--dbpath", "--root", "--arch",
		"--color", "--gpgdir", "--hookdir", "--logfile", "--print-format",
		"--sysroot", "--assume-installed", "--cachedir",
	}
	for _, key := range keys {
		if a == key || strings.HasPrefix(a, key+"=") {
			return key, true
		}
	}
	return "", false
}

func cmdPkg(args []string) error {
	opt, err := parseAurFlags(args)
	if err != nil {
		return err
	}
	if len(opt.Rest) == 0 {
		return fmt.Errorf("usage: co pkg [--mode local|compile|cache] yay|pacman [args...]")
	}
	tool := opt.Rest[0]
	if tool != "yay" && tool != "pacman" {
		return fmt.Errorf("usage: co pkg [--mode local|compile|cache] yay|pacman [args...]")
	}
	toolArgs := opt.Rest[1:]
	inv := classifyInvocation(tool, toolArgs)
	if len(opt.Ignore) > 0 {
		inv.Ignore = append(append([]string{}, opt.Ignore...), inv.Ignore...)
		toolArgs = appendIgnore(toolArgs, opt.Ignore)
	}
	// Queries and removes never need the queue config. An explicit local mode
	// runs the real binary even when that config is missing.
	flagMode, err := canonicalMode(opt.Mode)
	if err != nil {
		return err
	}
	if inv.Kind == "pass" || flagMode == modeLocal {
		return runLocal(tool, nil, toolArgs...)
	}
	cfg, err := load()
	if err != nil {
		return err
	}
	mode, err := resolvePkgMode(opt.Mode, cfg.PkgMode)
	if err != nil {
		return err
	}
	if mode == modeLocal {
		return runLocal(tool, nil, toolArgs...)
	}
	switch inv.Kind {
	case "upgrade":
		return pkgUpgrade(cfg, mode, opt.Fallback, tool, toolArgs, inv)
	case "install":
		return pkgInstall(cfg, mode, opt.Fallback, inv)
	default:
		return runLocal(tool, nil, toolArgs...)
	}
}

func pkgUpgrade(cfg *config.Config, mode, fallback, tool string, toolArgs []string, inv invocation) error {
	if !inv.AurOnly {
		ui.Step("repo sync")
		if err := runRepo(tool, toolArgs); err != nil {
			return err
		}
	}
	ui.Step("aur %s", modeLabel(mode))
	return cmdAurUpgrade(aurCall(mode, fallback, inv.Ignore, nil))
}

func pkgInstall(cfg *config.Config, mode, fallback string, inv invocation) error {
	ui.Step("aur %s", modeLabel(mode))
	return cmdAurInstall(cfg, aurCall(mode, fallback, inv.Ignore, inv.Names))
}

func aurCall(mode, fallback string, ignore, names []string) []string {
	args := []string{"--mode", mode}
	if fallback != "" {
		args = append(args, "--fallback", fallback)
	}
	if len(ignore) > 0 {
		args = append(args, "--ignore", strings.Join(ignore, ","))
	}
	return append(args, names...)
}

func appendIgnore(args, ignore []string) []string {
	if len(ignore) == 0 {
		return args
	}
	out := append([]string{}, args...)
	for _, name := range ignore {
		out = append(out, "--ignore", name)
	}
	return out
}

func runRepo(tool string, args []string) error {
	repo := append([]string{}, args...)
	if !hasSyncOp(repo) {
		repo = append([]string{"-Syu"}, repo...)
	}
	if tool == "pacman" {
		return runLocal("pacman", nil, repo...)
	}
	if !containsArg(repo, "--repo") {
		repo = append(repo, "--repo")
	}
	return runLocal("yay", nil, repo...)
}

func hasSyncOp(args []string) bool {
	for _, a := range args {
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsRune(a, 'S') {
			return true
		}
	}
	return false
}

func containsArg(args []string, want string) bool {
	for _, a := range args {
		if a == want {
			return true
		}
	}
	return false
}

func modeLabel(mode string) string {
	switch mode {
	case modeLocal:
		return "local"
	case modeCache:
		return "cache offload"
	default:
		return "compilation offload"
	}
}
