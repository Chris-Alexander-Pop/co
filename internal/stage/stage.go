// Package stage decides how a cargo or go invocation uses the builder caches.
package stage

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	// Pass runs the real binary and does not touch a cache.
	Pass = "pass"
	// Local compiles here, does not upload a cache, and deletes the local copy afterwards.
	Local = "local"
	// Cache pulls the cache down, compiles here, pushes it back, and deletes the local copy.
	Cache = "cache"
	// Cloud compiles on the builder. A target directory made there stays there.
	Cloud = "cloud"
)

// Decide picks pass, local, cache, or cloud.
// envMode (CO, or CO_MODE) overrides the configured mode and the check mode.
// metadata, fmt, tree, and go env stay pass even then: they do not use the cache.
func Decide(tool string, args []string, mode, check, envMode string) (string, error) {
	if tool != "cargo" && tool != "go" {
		return "", fmt.Errorf("co exec supports cargo and go, not %q", tool)
	}
	sub := subcommand(args)
	if passThrough(tool, sub) {
		return Pass, nil
	}
	if envMode != "" {
		return Canonical(envMode)
	}
	if tool == "cargo" && sub == "check" {
		return Canonical(check)
	}
	return Canonical(mode)
}

// Canonical maps a config or CO value onto local, cache, or cloud.
// stage is cache and remote is cloud, so an older config still loads.
func Canonical(mode string) (string, error) {
	switch mode {
	case Local:
		return Local, nil
	case Cache, "stage":
		return Cache, nil
	case Cloud, "remote":
		return Cloud, nil
	default:
		return "", fmt.Errorf("mode must be local, cloud, or cache, got %q", mode)
	}
}

// Valid reports whether mode is one of the three compile modes, including the old names.
func Valid(mode string) error {
	_, err := Canonical(mode)
	return err
}

// ProjectKey identifies a laptop project directory on the builder.
// The work tree path stays stable so remote incremental compilation hits.
func ProjectKey(abs string) string {
	sum := sha256.Sum256([]byte(abs))
	return hex.EncodeToString(sum[:16])
}

// TargetTag names the snapshot produced on this machine at abs with this rustc.
// A target built on the builder uses a different directory and is never fetched with this tag.
func TargetTag(machineID, abs, rustc string) string {
	sum := sha256.Sum256([]byte(machineID + "\n" + abs + "\n" + rustc))
	return hex.EncodeToString(sum[:16])
}

// RustcIdentity is the release and host lines from `rustc -vV`.
func RustcIdentity(output string) string {
	var release, host string
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "release:") {
			release = strings.TrimSpace(strings.TrimPrefix(line, "release:"))
		}
		if strings.HasPrefix(line, "host:") {
			host = strings.TrimSpace(strings.TrimPrefix(line, "host:"))
		}
	}
	return strings.TrimSpace(release + " " + host)
}

// TagText is the sidecar written next to a laptop target snapshot.
func TagText(machineID, abs, rustc string) string {
	return "machine=" + machineID + "\npath=" + abs + "\nrustc=" + rustc + "\n"
}

func passThrough(tool, sub string) bool {
	if sub == "" || sub == "help" || sub == "version" {
		return true
	}
	switch tool {
	case "cargo":
		switch sub {
		case "metadata", "fmt", "tree", "locate-project", "search", "login", "logout", "owner", "pkgid", "clean":
			return true
		}
	case "go":
		switch sub {
		case "env", "doc", "fmt", "list":
			return true
		}
	}
	return false
}

// valueFlags take a following argument. `--flag=value` does not.
var valueFlags = map[string]bool{
	"--color": true, "--config": true, "-Z": true, "--manifest-path": true,
	"--target-dir": true, "--message-format": true, "--target": true,
	"--explain": true, "-C": true,
}

func subcommand(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "" || a == "--" {
			continue
		}
		if strings.HasPrefix(a, "+") && !strings.Contains(a[1:], "/") {
			continue
		}
		if strings.HasPrefix(a, "-") {
			if valueFlags[a] && i+1 < len(args) {
				i++
			}
			continue
		}
		return a
	}
	return ""
}

// rustupWhich runs `rustup which`. Tests replace it.
var rustupWhich = defaultRustupWhich

// realBinDir is ~/.local/share/co/real, where the ensure script parks the
// compiler binaries after it has installed co wrappers in their place.
var realBinDir = defaultRealBinDir

// Lookup finds the real tool. Wrappers, mise shims, and rustup proxies are skipped.
// Cargo prefers the toolchain from `rustup which`, then the parked binary when that path is a co wrapper.
func Lookup(name string) (string, error) {
	if name == "cargo" {
		if p, err := CargoBinary(""); err == nil {
			return p, nil
		}
	}
	return lookupPath(name)
}

// CargoBinary is the compiler for toolchain (empty means rustup's default).
// A co wrapper at the toolchain path resolves to the parked real binary.
func CargoBinary(toolchain string) (string, error) {
	p, err := rustupWhich(toolchain)
	if err != nil {
		return "", err
	}
	if wrapperScript(p) {
		return parkedTool("cargo", installKey(p))
	}
	if !isExec(p) || isMiseShim(p) || isRustupProxy(p) {
		return "", fmt.Errorf("%s is not the cargo compiler", p)
	}
	return p, nil
}

func defaultRustupWhich(toolchain string) (string, error) {
	args := []string{"which"}
	if toolchain != "" {
		args = append(args, "--toolchain", toolchain)
	}
	args = append(args, "cargo")
	out, err := exec.Command("rustup", args...).Output()
	if err != nil {
		return "", err
	}
	p := strings.TrimSpace(string(out))
	if p == "" {
		return "", fmt.Errorf("rustup which returned an empty path")
	}
	return p, nil
}

func defaultRealBinDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "co", "real"), nil
}

// installKey is the toolchain or tool version that owns a .../<key>/bin/<tool> path.
func installKey(toolPath string) string {
	return filepath.Base(filepath.Dir(filepath.Dir(toolPath)))
}

// parkedTool is the real compiler kept outside the install bin directory.
// The bin directory's cargo/go name is the co wrapper, so the real file has to
// live somewhere prependDir can put first without also exposing that wrapper.
// The extra bin/ segment is load-bearing: go derives GOROOT from it, and cargo
// looks for rustc beside its own executable.
func parkedTool(tool, key string) (string, error) {
	dir, err := realBinDir()
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, tool, key, "bin", tool)
	if !isExec(p) || !isELF(p) || wrapperScript(p) {
		return "", fmt.Errorf("no real %s parked for %s", tool, key)
	}
	return p, nil
}

func isELF(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	var magic [4]byte
	if _, err := f.Read(magic[:]); err != nil {
		return false
	}
	return magic == [4]byte{0x7f, 'E', 'L', 'F'}
}

func lookupPath(name string) (string, error) {
	sawWrapper := false
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		if !isExec(candidate) || isMiseShim(candidate) || isRustupProxy(candidate) {
			continue
		}
		if wrapperScript(candidate) {
			sawWrapper = true
			if p, err := parkedTool(name, installKey(candidate)); err == nil {
				return p, nil
			}
			continue
		}
		return candidate, nil
	}
	if sawWrapper {
		return "", fmt.Errorf("%s wrapper has no parked compiler", name)
	}
	return "", fmt.Errorf("%s not found on PATH", name)
}

func isExec(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}

func isMiseShim(path string) bool {
	if strings.Contains(path, "/mise/shims/") {
		return true
	}
	target, err := os.Readlink(path)
	return err == nil && (target == "mise" || strings.HasSuffix(target, "/mise"))
}

func isRustupProxy(path string) bool {
	target, err := os.Readlink(path)
	return err == nil && (target == "rustup" || strings.HasSuffix(target, "/rustup"))
}

func wrapperScript(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	buf := make([]byte, 512)
	n, _ := f.Read(buf)
	text := string(buf[:n])
	return strings.Contains(text, "co exec") ||
		strings.Contains(text, "co' exec") ||
		strings.Contains(text, "co\" exec")
}

// RemoveTree deletes path. The Go module cache marks directories 0555, and
// os.RemoveAll then cannot unlink the files inside them.
func RemoveTree(path string) error {
	err := os.RemoveAll(path)
	if err == nil || os.IsNotExist(err) {
		return nil
	}
	walkErr := filepath.WalkDir(path, func(p string, d os.DirEntry, werr error) error {
		if werr != nil {
			if os.IsNotExist(werr) {
				return nil
			}
			return werr
		}
		if !d.IsDir() {
			return nil
		}
		if cErr := os.Chmod(p, 0o700); cErr != nil && !os.IsNotExist(cErr) {
			return cErr
		}
		return nil
	})
	if walkErr != nil && !os.IsNotExist(walkErr) {
		return errors.Join(err, walkErr)
	}
	return os.RemoveAll(path)
}

// Publish runs push, and runs remove only when push succeeds.
func Publish(push func() error, remove func() error) error {
	if err := push(); err != nil {
		return err
	}
	return remove()
}

// PruneTarget deletes a cargo target directory after parking the top-level
// debug and release binaries, then puts those binaries back.
func PruneTarget(dir string) error {
	if _, err := os.Stat(dir); err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	restore, err := parkBinaries(dir)
	if err != nil {
		return err
	}
	if err := RemoveTree(dir); err != nil {
		return err
	}
	return restore()
}

func parkBinaries(target string) (func() error, error) {
	tmp, err := os.MkdirTemp("", "co-target-bins-")
	if err != nil {
		return nil, err
	}
	for _, profile := range []string{"debug", "release"} {
		entries, err := os.ReadDir(filepath.Join(target, profile))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if strings.HasSuffix(name, ".d") || strings.HasSuffix(name, ".rlib") || strings.HasSuffix(name, ".rmeta") {
				continue
			}
			info, err := e.Info()
			if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
				continue
			}
			dest := filepath.Join(tmp, profile, name)
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				os.RemoveAll(tmp)
				return nil, err
			}
			if err := copyFile(filepath.Join(target, profile, name), dest, info.Mode()); err != nil {
				os.RemoveAll(tmp)
				return nil, err
			}
		}
	}
	return func() error {
		defer os.RemoveAll(tmp)
		return filepath.WalkDir(tmp, func(path string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, err := filepath.Rel(tmp, path)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			dest := filepath.Join(target, rel)
			if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
				return err
			}
			return copyFile(path, dest, info.Mode())
		})
	}, nil
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, mode.Perm())
	if err != nil {
		return err
	}
	if _, err := execCopy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// execCopy is io.Copy, kept local so this file does not need an extra import dance.
func execCopy(dst *os.File, src *os.File) (int64, error) {
	return dst.ReadFrom(src)
}

// MachineID reads /etc/machine-id.
func MachineID() (string, error) {
	b, err := os.ReadFile("/etc/machine-id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", fmt.Errorf("empty machine-id")
	}
	return id, nil
}

// RustcVersion runs rustc -vV. The mise toolchain's rustc wins over /usr/bin/rustc.
// Parked cargo does not live next to rustc, so the sibling of Lookup("cargo") is not used.
func RustcVersion() (string, error) {
	bin, err := rustcBinary()
	if err != nil {
		return "", err
	}
	out, err := exec.Command(bin, "-vV").Output()
	if err != nil {
		return "", fmt.Errorf("rustc -vV: %w", err)
	}
	id := RustcIdentity(string(out))
	if id == "" {
		return "", fmt.Errorf("rustc -vV did not report release and host")
	}
	return id, nil
}

func rustcBinary() (string, error) {
	out, err := exec.Command("rustup", "which", "rustc").Output()
	if err == nil {
		p := strings.TrimSpace(string(out))
		if p != "" && isExec(p) && isELF(p) && !wrapperScript(p) && !isMiseShim(p) && !isRustupProxy(p) {
			return p, nil
		}
	}
	return Lookup("rustc")
}
