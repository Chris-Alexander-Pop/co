// Package deps installs tools a remote command needs.
// The builder is Arch. Package names are Arch package names.
package deps

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
)

const (
	// RustupHome is the toolchain. It stays in the image, not on a volume.
	RustupHome = "/opt/rustup"
	// CargoHome is the cargo bin directory and registry.
	CargoHome = "/opt/cargo"
	// GoPath is where `go install` writes binaries. It is not the module cache.
	GoPath = "/var/cache/co/go"
	// GoCache is the shared Go build cache. Laptop stage sync and remote builds use it.
	GoCache = "/var/cache/co/snapshots/go/cache"
	// GoModCache is the shared module download cache.
	GoModCache = "/var/cache/co/snapshots/go/mod"
	// SnapshotRootDefault holds laptop target snapshots, the shared Go caches, and lock files.
	SnapshotRootDefault = "/var/cache/co/snapshots"
	// WorkRootDefault is the stable tree remote cargo compiles in. Its target stays here.
	WorkRootDefault = "/var/cache/co/work"
)

// SnapshotRoot is the snapshot tree. CO_SNAPSHOT_ROOT overrides it in tests.
func SnapshotRoot() string {
	if v := os.Getenv("CO_SNAPSHOT_ROOT"); v != "" {
		return v
	}
	return SnapshotRootDefault
}

// WorkRoot is the stable remote work tree. CO_WORK_ROOT overrides it in tests.
func WorkRoot() string {
	if v := os.Getenv("CO_WORK_ROOT"); v != "" {
		return v
	}
	return WorkRootDefault
}

// GoCacheDir is the Go build cache for this process. Tests point it at a temp snapshot root.
func GoCacheDir() string {
	if os.Getenv("CO_SNAPSHOT_ROOT") != "" {
		return filepath.Join(SnapshotRoot(), "go", "cache")
	}
	return GoCache
}

// GoModCacheDir is the module cache for this process.
func GoModCacheDir() string {
	if os.Getenv("CO_SNAPSHOT_ROOT") != "" {
		return filepath.Join(SnapshotRoot(), "go", "mod")
	}
	return GoModCache
}

// LockFile is the flock file for a named snapshot. The client passes the container path.
func LockFile(name string) string {
	return filepath.Join(SnapshotRootDefault, "locks", name)
}

// ServerLockFile is the same lock, under SnapshotRoot so tests do not touch the real volume.
func ServerLockFile(name string) string {
	return filepath.Join(SnapshotRoot(), "locks", name)
}

// TargetSnap is the container directory for one laptop target snapshot.
func TargetSnap(tag string) string {
	return filepath.Join(SnapshotRootDefault, "target", tag)
}

// TargetTagFile sits next to that directory and records which machine produced it.
func TargetTagFile(tag string) string {
	return filepath.Join(SnapshotRootDefault, "target", tag+".tag")
}

// CargoBin is where cargo install writes binaries.
func CargoBin() string {
	return filepath.Join(CargoHome, "bin")
}

// MergeEnv returns base with the keys in set replaced.
func MergeEnv(base []string, set map[string]string) []string {
	skip := map[string]bool{}
	for k := range set {
		skip[k] = true
	}
	out := make([]string, 0, len(base)+len(set))
	for _, e := range base {
		k, _, ok := strings.Cut(e, "=")
		if ok && skip[k] {
			continue
		}
		out = append(out, e)
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		out = append(out, k+"="+set[k])
	}
	return out
}

// RustEnv is the environment a rustup or cargo invocation should see.
func RustEnv() []string {
	path := os.Getenv("PATH")
	prefix := filepath.Join(CargoHome, "bin")
	if !strings.Contains(path, prefix) {
		path = prefix + string(os.PathListSeparator) + path
	}
	return MergeEnv(os.Environ(), map[string]string{
		"PATH":        path,
		"RUSTUP_HOME": RustupHome,
		"CARGO_HOME":  CargoHome,
	})
}

// toolPkg maps a binary name to the Arch package that provides it.
var toolPkg = map[string]string{
	"cargo":      "rustup",
	"rustc":      "rustup",
	"rustdoc":    "rustup",
	"rustup":     "rustup",
	"wasm-opt":   "binaryen",
	"protoc":     "protobuf",
	"pkg-config": "pkgconf",
	"nasm":       "nasm",
	"cmake":      "cmake",
	"go":         "go",
	"clang":      "clang",
	"clang++":    "clang",
	"cc":         "gcc",
	"gcc":        "gcc",
	"g++":        "gcc",
	"node":       "nodejs",
	"nodejs":     "nodejs",
	"npm":        "npm",
	"python":     "python",
	"python3":    "python",
	"make":       "make",
}

// pcPkg maps a pkg-config module name to an Arch package.
var pcPkg = map[string]string{
	"libudev":        "systemd",
	"libsystemd":     "systemd",
	"openssl":        "openssl",
	"libssl":         "openssl",
	"libcrypto":      "openssl",
	"alsa":           "alsa-lib",
	"vulkan":         "vulkan-headers",
	"x11":            "libx11",
	"freetype2":      "freetype2",
	"libpng":         "libpng",
	"wayland-client": "wayland",
	"xkbcommon":      "libxkbcommon",
	"dbus-1":         "dbus",
}

// linkPkg maps an -l name to an Arch package.
var linkPkg = map[string]string{
	"ssl":    "openssl",
	"crypto": "openssl",
	"udev":   "systemd",
	"z":      "zlib",
	"bz2":    "bzip2",
	"lzma":   "xz",
	"stdc++": "gcc-libs",
	"clang":  "clang",
}

var linkSkip = map[string]bool{
	"m": true, "c": true, "dl": true, "rt": true, "pthread": true,
	"gcc": true, "gcc_s": true,
}

var notAPackage = map[string]bool{
	"sh": true, "bash": true, "sudo": true, "echo": true, "true": true, "false": true,
}

var (
	reNotFound = regexp.MustCompile(`([A-Za-z0-9+_.-]+): command not found`)
	rePkg      = regexp.MustCompile(`(?:No package '|Package ')([^']+)' not found`)
	reLink     = regexp.MustCompile(`cannot find -l([A-Za-z0-9_+\-]+)`)
)

// Mentioned returns tool names referenced by a command line.
func Mentioned(argv []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, field := range strings.Fields(strings.Join(argv, " ")) {
		base := filepath.Base(strings.Trim(field, "'\"`;|&"))
		if _, ok := toolPkg[base]; !ok || seen[base] {
			continue
		}
		seen[base] = true
		out = append(out, base)
	}
	return out
}

// MissingPackages reads a failed build log and returns Arch packages that
// would satisfy the missing commands, pkg-config modules, and libraries.
func MissingPackages(log string) []string {
	seen := map[string]bool{}
	var out []string
	add := func(pkg string) {
		if pkg == "" || seen[pkg] {
			return
		}
		seen[pkg] = true
		out = append(out, pkg)
	}
	for _, m := range reNotFound.FindAllStringSubmatch(log, -1) {
		name := m[1]
		if notAPackage[name] {
			continue
		}
		if pkg, ok := toolPkg[name]; ok {
			add(pkg)
			continue
		}
		add(name)
	}
	for _, m := range rePkg.FindAllStringSubmatch(log, -1) {
		name := m[1]
		if pkg, ok := pcPkg[name]; ok {
			add(pkg)
			continue
		}
		add(name)
	}
	for _, m := range reLink.FindAllStringSubmatch(log, -1) {
		name := m[1]
		if linkSkip[name] {
			continue
		}
		if pkg, ok := linkPkg[name]; ok {
			add(pkg)
			continue
		}
		add(name)
	}
	if strings.Contains(log, "libclang") {
		add("clang")
	}
	return out
}

var pacmanMu sync.Mutex

// WithPacman runs fn while holding the builder's pacman lock.
// makepkg prep, pacman -U, and Install all take it so two package jobs
// cannot write the database at the same time. The compile itself stays outside.
func WithPacman(fn func() error) error {
	pacmanMu.Lock()
	defer pacmanMu.Unlock()
	return fn()
}

// Install asks pacman for pkgs. Concurrent callers wait, because pacman
// locks the database.
func Install(pkgs []string, logf func(string)) error {
	if len(pkgs) == 0 {
		return nil
	}
	return WithPacman(func() error {
		return run(pacmanArgs(pkgs), logf)
	})
}

func pacmanArgs(pkgs []string) []string {
	args := []string{"pacman", "-S", "--needed", "--noconfirm"}
	return append(args, pkgs...)
}
