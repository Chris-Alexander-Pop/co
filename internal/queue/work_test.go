package queue

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSyncKeepsTarget(t *testing.T) {
	src := t.TempDir()
	dst := t.TempDir()
	if err := os.WriteFile(filepath.Join(src, "main.go"), []byte("package main"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dst, "target", "debug"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "target", "debug", "keep"), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, "old.go"), []byte("o"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := syncIntoWork(src, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "target", "debug", "keep")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "main.go")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "old.go")); !os.IsNotExist(err) {
		t.Fatal("stale file was kept")
	}
}

func TestStableWorkSurvivesRelease(t *testing.T) {
	t.Setenv("CO_WORK_ROOT", t.TempDir())
	t.Setenv("CO_SNAPSHOT_ROOT", t.TempDir())
	var calls int
	q, err := New(t.TempDir(), func(job *Job, dir string, _ func(string)) error {
		calls++
		if filepath.Base(filepath.Dir(dir)) != filepath.Base(os.Getenv("CO_WORK_ROOT")) && filepath.Dir(dir) != os.Getenv("CO_WORK_ROOT") {
			// dir is <work>/<key>
		}
		if filepath.Dir(dir) != os.Getenv("CO_WORK_ROOT") {
			t.Errorf("compiled in %s, want under %s", dir, os.Getenv("CO_WORK_ROOT"))
		}
		keep := filepath.Join(dir, "target", "debug", "keep")
		if calls == 2 {
			if _, err := os.Stat(keep); err != nil {
				t.Errorf("target was not kept for the second build: %v", err)
			}
		}
		if err := os.MkdirAll(filepath.Dir(keep), 0o755); err != nil {
			return err
		}
		return os.WriteFile(keep, []byte("x"), 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	key := "0123456789abcdef"
	first, err := q.SubmitCommandProject("demo", 1, []string{"cargo", "build"}, key, packFile(t, "main.go", "package main\n"))
	if err != nil {
		t.Fatal(err)
	}
	waitStatus(t, q, first.ID, StatusSucceeded)
	work := filepath.Join(os.Getenv("CO_WORK_ROOT"), key, "target", "debug", "keep")
	if _, err := os.Stat(work); err != nil {
		t.Fatalf("work target deleted with the job: %v", err)
	}
	if _, err := os.Stat(q.SrcDir(first.ID)); !os.IsNotExist(err) {
		t.Fatal("uploaded tree was kept")
	}
	second, err := q.SubmitCommandProject("demo", 1, []string{"cargo", "build"}, key, packFile(t, "main.go", "package main\nfunc main() {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if second.Reused {
		t.Fatal("changed tree was reused")
	}
	waitStatus(t, q, second.ID, StatusSucceeded)
	if calls != 2 {
		t.Fatalf("runs %d", calls)
	}
}

func TestBadProjectKey(t *testing.T) {
	q, err := newQueue(t.TempDir(), func(*Job, string, func(string)) error { return nil }, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.SubmitCommandProject("demo", 1, []string{"cargo", "build"}, "../etc", packFile(t, "a.txt", "a")); err == nil {
		t.Fatal("bad project key was accepted")
	}
}
