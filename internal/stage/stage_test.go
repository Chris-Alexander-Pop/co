package stage

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestTransientRsyncResumesDroppedStreams(t *testing.T) {
	for _, code := range []int{10, 12, 30, 35, 255} {
		if !transientRsync(exitCode(t, code)) {
			t.Fatalf("exit %d should resume", code)
		}
	}
	for _, code := range []int{11, 23, 24} {
		if transientRsync(exitCode(t, code)) {
			t.Fatalf("exit %d should stay failed", code)
		}
	}
}

func exitCode(t *testing.T, code int) error {
	t.Helper()
	cmd := exec.Command("sh", "-c", fmt.Sprintf("exit %d", code))
	err := cmd.Run()
	if err == nil {
		t.Fatalf("exit %d returned nil", code)
	}
	return err
}

func TestTargetTagChangesWithRustcAndPath(t *testing.T) {
	a := TargetTag("machine", "/proj", "1.100.0 x86_64-unknown-linux-gnu")
	b := TargetTag("machine", "/proj", "1.100.0 x86_64-unknown-linux-gnu")
	if a != b {
		t.Fatalf("tag is not stable: %s %s", a, b)
	}
	if len(a) != 32 {
		t.Fatalf("tag length %d", len(a))
	}
	if TargetTag("other", "/proj", "1.100.0 x86_64-unknown-linux-gnu") == a {
		t.Fatal("machine id did not change the tag")
	}
	if TargetTag("machine", "/other", "1.100.0 x86_64-unknown-linux-gnu") == a {
		t.Fatal("path did not change the tag")
	}
	if TargetTag("machine", "/proj", "1.91.0 x86_64-unknown-linux-gnu") == a {
		t.Fatal("rustc did not change the tag")
	}
	key := ProjectKey("/proj")
	if key == a {
		t.Fatal("project key and target tag collided")
	}
}

func TestRustcIdentity(t *testing.T) {
	got := RustcIdentity("release: 1.100.0\nhost: x86_64-unknown-linux-gnu\n")
	if got != "1.100.0 x86_64-unknown-linux-gnu" {
		t.Fatalf("%q", got)
	}
}

func TestDecide(t *testing.T) {
	cases := []struct {
		tool, mode, check, env string
		args                   []string
		want                   string
	}{
		{"cargo", "stage", "remote", "", []string{"metadata", "--format-version", "1"}, Pass},
		{"cargo", "stage", "remote", "", []string{"fmt"}, Pass},
		{"cargo", "stage", "remote", "", []string{"tree"}, Pass},
		{"cargo", "stage", "remote", "remote", []string{"fmt"}, Pass},
		{"cargo", "stage", "remote", "", []string{"check", "-p", "x"}, Remote},
		{"cargo", "stage", "remote", "", []string{"--offline", "build"}, Stage},
		{"cargo", "stage", "remote", "", []string{"+nightly", "test"}, Stage},
		{"cargo", "local", "remote", "local", []string{"build"}, Local},
		{"cargo", "stage", "local", "", []string{"check"}, Local},
		{"go", "stage", "remote", "", []string{"env", "GOCACHE"}, Pass},
		{"go", "stage", "remote", "", []string{"build", "./..."}, Stage},
		{"go", "stage", "remote", "remote", []string{"test"}, Remote},
	}
	for _, tc := range cases {
		got, err := Decide(tc.tool, tc.args, tc.mode, tc.check, tc.env)
		if err != nil {
			t.Fatalf("%s %v: %v", tc.tool, tc.args, err)
		}
		if got != tc.want {
			t.Fatalf("%s %v: got %s want %s", tc.tool, tc.args, got, tc.want)
		}
	}
	if _, err := Decide("rustc", nil, "stage", "remote", ""); err == nil {
		t.Fatal("rustc was accepted")
	}
	if _, err := Decide("cargo", []string{"build"}, "stage", "remote", "sideways"); err == nil {
		t.Fatal("bad CO_MODE was accepted")
	}
}

func TestPublishKeepsLocalWhenPushFails(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "keep"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := Publish(func() error { return os.ErrPermission }, func() error {
		return os.RemoveAll(dir)
	})
	if err == nil {
		t.Fatal("push failure was ignored")
	}
	if _, err := os.Stat(filepath.Join(dir, "keep")); err != nil {
		t.Fatal("local cache was deleted after a failed push")
	}
	if err := Publish(func() error { return nil }, func() error { return os.RemoveAll(dir) }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("local cache survived a successful push")
	}
}

func TestPruneTargetKeepsBinaries(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "target")
	if err := os.MkdirAll(filepath.Join(dir, "debug", "incremental"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "debug", "app"), []byte("bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "debug", "lib.rlib"), []byte("lib"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "debug", "incremental", "big"), []byte("cache"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := PruneTarget(dir); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "debug", "app"))
	if err != nil || string(got) != "bin" {
		t.Fatalf("binary %q err %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "debug", "incremental")); !os.IsNotExist(err) {
		t.Fatal("incremental cache was kept")
	}
	if _, err := os.Stat(filepath.Join(dir, "debug", "lib.rlib")); !os.IsNotExist(err) {
		t.Fatal("rlib was kept")
	}
}

func TestLookupSkipsWrapper(t *testing.T) {
	prev := rustupWhich
	t.Cleanup(func() { rustupWhich = prev })
	rustupWhich = func(string) (string, error) { return "", os.ErrNotExist }
	root := t.TempDir()
	wrapDir := filepath.Join(root, "wrap")
	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(wrapDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec co exec cargo \"$@\"\n"
	if err := os.WriteFile(filepath.Join(wrapDir, "cargo"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "cargo"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{wrapDir, realDir}, string(os.PathListSeparator)))
	got, err := Lookup("cargo")
	if err != nil {
		t.Fatal(err)
	}
	if got != filepath.Join(realDir, "cargo") {
		t.Fatalf("lookup %s", got)
	}
}

func TestCargoBinaryUsesParkedCompiler(t *testing.T) {
	root := t.TempDir()
	tc := filepath.Join(root, "1.100.0-x86_64-unknown-linux-gnu", "bin")
	park := filepath.Join(root, "park")
	if err := os.MkdirAll(tc, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(park, "cargo", "1.100.0-x86_64-unknown-linux-gnu", "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := "#!/bin/sh\nexec co exec cargo \"$@\"\n"
	if err := os.WriteFile(filepath.Join(tc, "cargo"), []byte(wrapper), 0o755); err != nil {
		t.Fatal(err)
	}
	parked := filepath.Join(park, "cargo", "1.100.0-x86_64-unknown-linux-gnu", "bin", "cargo")
	if err := os.WriteFile(parked, []byte{0x7f, 'E', 'L', 'F', '\n'}, 0o755); err != nil {
		t.Fatal(err)
	}
	prevWhich, prevDir := rustupWhich, realBinDir
	t.Cleanup(func() {
		rustupWhich = prevWhich
		realBinDir = prevDir
	})
	rustupWhich = func(string) (string, error) { return filepath.Join(tc, "cargo"), nil }
	realBinDir = func() (string, error) { return park, nil }
	got, err := CargoBinary("")
	if err != nil {
		t.Fatal(err)
	}
	if got != parked {
		t.Fatalf("cargo binary %s", got)
	}
}

func TestRemoveTreeChmodsModuleDirs(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "mod", "example.com", "pkg@v1.0.0", ".github")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "go.yaml")
	if err := os.WriteFile(file, []byte("name: test\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filepath.Dir(dir), 0o555); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(filepath.Join(root, "mod")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "mod")); !os.IsNotExist(err) {
		t.Fatalf("mod still present: %v", err)
	}
}
